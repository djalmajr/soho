package cli

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/peer"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// cmdSendHc is `soho send` on the native Core transport (SOH-629): a worker
// name resolves through the calling session's roster, the way wait and
// release resolve it, and the exact text goes through Core's send — never
// its --wait. A Core address (t… or <machine>/t…) is accepted as given, for
// messages between orchestrators. The refusals keep the legacy peer send's
// codes: an unknown name, a name outside the roster and a dead terminal
// exit 4 with nothing sent, a usage error exits 2. The assignment form
// (--assignment/--type) keeps the peer package's delivery, which already
// speaks the hc contract.
func cmdSendHc(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	for _, a := range argv {
		if a == "--assignment" || a == "--type" {
			return peer.CmdSend(argv, ctx, env, cwd)
		}
	}
	target, file := "", ""
	words := []string{}
	timeoutMS := 30000
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch a {
		case "--now":
			// Plain Core send never waits for the target's turn, so --now
			// changes nothing here.
		case "--file", "--timeout":
			if i+1 >= len(argv) || argv[i+1] == "" || strings.HasPrefix(argv[i+1], "--") {
				platform.Die("send: "+a+" expects a value", 2)
			}
			i++
			if a == "--file" {
				file = argv[i]
			} else {
				ms, ok := sendHcTimeoutMS(argv[i])
				if !ok {
					platform.Die("send: --timeout expects the wait in milliseconds or a duration such as 90s, 30m or 2h", 2)
				}
				timeoutMS = int(ms)
			}
		default:
			if strings.HasPrefix(a, "--") {
				platform.Die(fmt.Sprintf("send: unknown option '%s'", a), 2)
			}
			if target == "" {
				target = a
			} else {
				words = append(words, a)
			}
		}
	}
	if target == "" {
		platform.Die("usage: send <ref|name> <message…> | send <ref|name> --file <path> [--now] [--timeout MS]", 2)
	}
	body := strings.Join(words, " ")
	if file != "" {
		if len(words) != 0 {
			platform.Die("send: use either the message words or --file, not both", 2)
		}
		raw, err := platform.ReadTextFile(file)
		if err != nil {
			platform.Die(fmt.Sprintf("send: cannot read --file '%s'", file), 2)
		}
		body = strings.TrimRight(raw, "\n")
	}
	if body == "" {
		platform.Die("send: empty message (pass the message words or --file <path>)", 2)
	}
	machine, id, shown := "", "", target
	// A Core address needs no caller session: with no HC_TERMINAL_ID it is
	// sent as given, without resolving a state dir. A roster name still
	// needs the caller's session and dies on its resolution below.
	statelessAddress := false
	if env.Get("HC_TERMINAL_ID") == "" {
		if m, addrID, ok := hcCoreAddress(target); ok {
			machine, id, statelessAddress = m, addrID, true
		}
	}
	if !statelessAddress {
		if skill := core.StateInSkill(ctx, env, cwd); skill != "" {
			platform.Die(fmt.Sprintf("the state dir '%s' would be inside the soho skill ('%s'); run soho from the project's directory (nothing was sent)", core.StateRootPath(ctx, env, cwd), skill), 2)
		}
		core.CallerGate("send", ctx, env, cwd)
		sd := core.StateDirPath(ctx, env, cwd)
		if _, err := os.ReadFile(filepath.Join(sd, "agents.tsv")); err != nil && !os.IsNotExist(err) {
			platform.Die("send: worker registration is unreadable; nothing was sent", 4)
		}
		// A rostered worker reports through its report file, not by message:
		// refuse before any send, as the legacy send does.
		if caller := env.Get("HC_TERMINAL_ID"); caller != "" {
			for _, row := range core.RosterRows(sd) {
				parts := strings.Split(row, "\t")
				if len(parts) > 3 && parts[1] == caller && parts[3] != "" && parts[3] != "-" && parts[3] != "sub-orchestrator" {
					name := parts[0]
					if name == "" || name == "-" {
						name = "registered-worker"
					}
					platform.Die(fmt.Sprintf("send: '%s' is a worker of this team (role %s): a worker reports through its report file, not by message (nothing was sent)", name, parts[3]), 2)
				}
			}
		}
		if line := core.RosterLine(sd, target); line != "" {
			parts := strings.Split(line, "\t")
			if len(parts) > 1 {
				id = parts[1]
			}
			if id == "" || id == "-" {
				platform.Die(fmt.Sprintf("send: no agent named '%s' in this session's roster; nothing was sent", target), 4)
			}
			shown = id
		} else if m, addrID, ok := hcCoreAddress(target); ok {
			machine, id = m, addrID
		} else {
			platform.Die(fmt.Sprintf("send: no agent named '%s' in this session's roster; nothing was sent", target), 4)
		}
	}
	svc := backend.New(env)
	ctxTimeout, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	rep := svc.Runtime.Get(ctxTimeout, transport.Target{Machine: machine, ID: id}, transport.Call{Timeout: time.Duration(timeoutMS) * time.Millisecond})
	if rep.Err != nil {
		platform.Die(fmt.Sprintf("send: %s unavailable: %s; nothing was sent", shown, rep.Err.Error()), 4)
	}
	if rep.Value.State == "gone" || rep.Value.NativeState == "finished" {
		platform.Die(fmt.Sprintf("send: %s unavailable: terminal %s is gone; nothing was sent", shown, id), 4)
	}
	if rep.Value.PaneID != "" {
		id = rep.Value.PaneID
		if machine != "" {
			shown = machine + "/" + id
		} else {
			shown = id
		}
	}
	// Queue lifts the guard: the plain Core send types the text as one
	// argument (never through a shell, never --wait).
	srep := svc.Runtime.Send(ctxTimeout, transport.Target{Machine: machine, ID: id}, transport.Send{Text: body, Queue: true}, transport.Call{Timeout: time.Duration(timeoutMS) * time.Millisecond})
	if srep.Err != nil {
		switch srep.Err.Kind {
		case transport.FailureBlocked:
			platform.Die(fmt.Sprintf("send: %s is blocked on a prompt; nothing was sent", shown), 17)
		case transport.FailureBusy:
			platform.Die(fmt.Sprintf("send: %s is busy; nothing was sent", shown), 17)
		case transport.FailureNotFound:
			platform.Die(fmt.Sprintf("send: %s unavailable: %s; nothing was sent", shown, srep.Err.Error()), 4)
		default:
			platform.Die(fmt.Sprintf("send: %s unavailable: %s; nothing was sent", shown, srep.Err.Error()), 4)
		}
	}
	fmt.Fprintf(platform.Stdout, "sent to %s\n", shown)
	return 0
}

// sendHcTimeoutMS reads --timeout with the legacy send grammar: a plain
// millisecond count (the JS Number() spellings 1e3, 12.0 and 0x10 included,
// through peer.ParsePositiveInt) or a duration such as 500ms, 2s, 30m or 2h
// (through core.ParseTimeoutMS). Zero and malformed values are refused, as
// the legacy parser refuses them.
func sendHcTimeoutMS(raw string) (int64, bool) {
	ms, ok := core.ParseTimeoutMS(raw)
	if ok && (ms <= 0 || ms > int64(math.MaxInt)) {
		ok = false // send keeps its positive minimum, and a plain number its int range
	}
	if !ok {
		// The JS Number() spellings (1e3, 12.0, 0x10) stay accepted as
		// plain milliseconds; a unit needs ParseTimeoutMS.
		n, ok2 := peer.ParsePositiveInt(raw)
		if !ok2 {
			return 0, false
		}
		ms = int64(n)
	}
	return ms, true
}

// hcCoreAddress reads a Core terminal address: <machine>/<id> or a bare
// t… id. A name that is not in the roster and not shaped like an address is
// no address at all; the caller refuses it as unknown.
func hcCoreAddress(target string) (machine, id string, ok bool) {
	if m, rest, found := strings.Cut(target, "/"); found {
		if m == "" || rest == "" || strings.Contains(rest, "/") {
			return "", "", false
		}
		return m, rest, true
	}
	if len(target) < 2 || target[0] != 't' {
		return "", "", false
	}
	for _, r := range target[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '-' && r != '_' {
			return "", "", false
		}
	}
	return "", target, true
}
