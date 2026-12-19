// Command fakehc is the fake `hc` (herdr-core CLI) the tear roster host puts
// first on PATH so `soho` runs with SOHO_TRANSPORT=hc without a real core.
//
// It answers only the argv the stage-1 roster actions (spawn, release --close,
// roster observation) actually send, and fails loudly on anything else: a
// non-zero exit whose stderr names the exact argv, so an unplanned call —
// including an unknown flag on a planned command — shows up as a failure
// instead of a silent stand-in. Every launch is logged as one JSON line in
// $FAKEHC_LOG (the host points it under the trial directory).
//
// The planned argvs, each exactly as the soho client emits it (every launch
// goes through internal/hc's placeJSON, so the client's --json sits in the
// options region of each):
//
//   - connect --json: the JSON-RPC duplex channel. `hello` answers generation
//     1; `terminal.run` answers with the requested terminal name as the
//     address (the fake core "starts" the worker and keeps it live).
//   - get <addr> --json: one live, reported, idle terminal record carrying the
//     soho.session label — the record that resolves soho's session
//     (sessionFromGet) and decides startup readiness (readinessReply).
//   - read <addr> --lines N --json: one read record with empty screen text.
//   - ls --label soho.session=<id> --json: an empty terminals list, so no
//     terminal of another run leaks into a roster query; ls --json (the
//     machine-wide listing soho's Scope.All path sends) answers the same.
//   - kill <addr> --json: the finished record, exit 0; rm <addr> --json:
//     exit 3 (no record left), which is how Close reports a removed terminal.
//
// Anything else exits 65 with {"error":{"kind":"fakehc-unexpected",...}} on
// stderr, the shape the soho client decodes (internal/hc Error).
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const sessionLabel = "soho.session"

// session is the fixed soho session the fake core reports; soho only needs it
// to label terminals and to resolve its own session id.
const session = "tear-fake-session"

func main() {
	argv := os.Args[1:]
	logLaunch(argv)
	if len(argv) == 0 {
		unexpected(argv)
	}
	switch argv[0] {
	case "connect":
		os.Exit(connect(argv[1:]))
	case "get":
		os.Exit(get(argv[1:]))
	case "read":
		os.Exit(read(argv[1:]))
	case "ls":
		os.Exit(list(argv[1:]))
	case "kill":
		os.Exit(kill(argv[1:]))
	case "rm":
		// Exit 3 is "not found": Close reads it as the record already gone.
		// Only the planned single-target argv gets that answer; anything else
		// on rm is an unplanned call.
		if plannedTarget(argv[1:]) {
			notFound(argv)
		}
		unexpected(argv)
	default:
		unexpected(argv)
	}
}

// target reports whether a is a usable terminal address: non-empty and not a
// flag, so `get --json`, `get ""` and friends are never answered.
func target(a string) bool {
	return a != "" && !strings.HasPrefix(a, "-")
}

// decimal reports whether s is a canonical decimal number the way
// strconv.Itoa writes one (the --lines value soho sends): digits only, no
// sign, and no leading zero except "0" itself. "05" and "000" are not
// counts a supported caller emits, so they are unplanned argvs.
func decimal(s string) bool {
	if s == "" {
		return false
	}
	if s == "0" {
		return true
	}
	if s[0] == '0' {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	// soho's --lines is an int: a value past its range is not one
	// strconv.Itoa can write.
	_, err := strconv.Atoi(s)
	return err == nil
}

// sessionLabelValue reports whether v is a soho.session=<id> label value with
// a non-empty id.
func sessionLabelValue(v string) bool {
	prefix := sessionLabel + "="
	return strings.HasPrefix(v, prefix) && len(v) > len(prefix)
}

// logLaunch appends one JSON line per launch to $FAKEHC_LOG. A log that cannot
// be written is not fatal: the argv still reaches stderr on unexpected calls.
func logLaunch(argv []string) {
	path := os.Getenv("FAKEHC_LOG")
	if path == "" {
		return
	}
	line, err := json.Marshal(map[string]any{"argv": argv, "cwd": mustWd()})
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func mustWd() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// unexpected fails loudly: non-zero exit, stderr names the argv.
func unexpected(argv []string) {
	msg, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"kind":    "fakehc-unexpected",
			"message": "fakehc got an argv it does not answer: " + strings.Join(argv, " "),
			"hint":    "extend tear/host/fakehc only with an argv soho actually sends",
		},
	})
	fmt.Fprintln(os.Stderr, string(msg))
	os.Exit(65)
}

// notFound is hc's exit 3: the target names no terminal.
func notFound(argv []string) {
	msg, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"kind":    "not-found",
			"message": "fakehc: no terminal named by: " + strings.Join(argv, " "),
		},
	})
	fmt.Fprintln(os.Stderr, string(msg))
	os.Exit(3)
}

// liveRecord is the get record of a started worker: live, reported and idle,
// the shape readinessReply admits, labelled with the soho session, and
// carrying a genuine legacy pi argv (no managed -e asset): release --close
// verifies the Pi launch from this vector (internal/cli/release.go
// tryManagedPiClose): a legacy vector takes the ordinary close, a record
// without one is a permanent refusal.
func liveRecord(addr string) []byte {
	rec, err := json.Marshal(map[string]any{
		"address":  addr,
		"state":    "live",
		"reported": true,
		"status":   map[string]string{"state": "idle"},
		"labels":   map[string]string{sessionLabel: session},
		"argv":     []string{"pi", "--thinking", "xhigh", "--no-mcp"},
	})
	if err != nil {
		panic(err)
	}
	return rec
}

// plannedTarget reports whether args is exactly one target address plus the
// client's --json: the argv placeJSON produces for a single-target call
// (get, kill, rm).
func plannedTarget(args []string) bool {
	return len(args) == 2 && target(args[0]) && args[1] == "--json"
}

// get answers `hc get <addr> --json` with one live terminal record; every
// other get argv is unplanned.
func get(args []string) int {
	if !plannedTarget(args) {
		unexpected(append([]string{"get"}, args...))
	}
	fmt.Println(string(liveRecord(args[0])))
	return 0
}

// read answers `hc read <addr> --lines N --json` with the fake worker's
// screen: the pi ready footer (a bullet line naming the model), the screen
// SOH-779's readiness proof (internal/spawn/pi_ready.go) waits for; every
// other read argv is unplanned.
func read(args []string) int {
	if len(args) != 4 || !target(args[0]) || args[1] != "--lines" || !decimal(args[2]) || args[3] != "--json" {
		unexpected(append([]string{"read"}, args...))
	}
	fmt.Printf("{\"text\":\"fake pi worker\\nfake-model-tear \u2022 high\"}\n")
	return 0
}

// list answers the roster query `hc ls --label soho.session=<id> --json` and
// the machine-wide `hc ls --json` with no terminals: the fake core keeps no
// cross-run state, so a roster query sees an empty session; every other ls
// argv is unplanned.
func list(args []string) int {
	switch {
	case len(args) == 3 && args[0] == "--label" && args[2] == "--json" && sessionLabelValue(args[1]):
	case len(args) == 1 && args[0] == "--json":
	default:
		unexpected(append([]string{"ls"}, args...))
	}
	fmt.Println(`{"terminals":[]}`)
	return 0
}

// kill answers `hc kill <addr> --json` with the finished record, exit 0; every
// other kill argv is unplanned.
func kill(args []string) int {
	if !plannedTarget(args) {
		unexpected(append([]string{"kill"}, args...))
	}
	rec, err := json.Marshal(map[string]any{
		"address": args[0],
		"state":   "finished",
	})
	if err != nil {
		unexpected(append([]string{"kill"}, args...))
	}
	fmt.Println(string(rec))
	return 0
}

// connect serves the JSON-RPC duplex channel `hc connect --json` opens: hello
// (generation 1) and terminal.run (the worker "starts" at its name); every
// other connect argv is unplanned.
func connect(args []string) int {
	if len(args) != 1 || args[0] != "--json" {
		unexpected(append([]string{"connect"}, args...))
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	out := bufio.NewWriter(os.Stdout)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.Number    `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"fakehc: malformed request"}}`)
			out.Flush()
			continue
		}
		var reply string
		switch req.Method {
		case "hello":
			reply = `{"jsonrpc":"2.0","id":` + req.ID.String() + `,"result":{"generation":1}}`
		case "terminal.run":
			name, _ := req.Params["name"].(string)
			if name == "" {
				name = "fake-terminal"
			}
			res, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.Number(req.ID.String()),
				"result":  map[string]any{"address": name},
			})
			reply = string(res)
		default:
			fmt.Fprintf(os.Stderr, "fakehc: unexpected terminal.run-channel method %q\n", req.Method)
			reply = `{"jsonrpc":"2.0","id":` + req.ID.String() + `,"error":{"code":-32601,"message":"fakehc does not answer ` + req.Method + `"}}`
		}
		fmt.Fprintln(out, reply)
		out.Flush()
	}
	return 0
}
