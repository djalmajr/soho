// Command fakehc is the fake `hc` (herdr-core CLI) the tear roster host puts
// first on PATH so `soho` runs with SOHO_TRANSPORT=hc without a real core.
//
// It answers only the argv the stage-1 roster actions (spawn, release --close,
// roster observation) actually send, and fails loudly on anything else: a
// non-zero exit whose stderr names the exact argv, so an unplanned call shows
// up as a failure instead of a silent stand-in. Every launch is logged as one
// JSON line in $FAKEHC_LOG (the host points it under the trial directory).
//
// The surfaces it answers, mirroring the soho client (internal/hc and
// internal/hcbackend):
//
//   - connect --json: the JSON-RPC duplex channel. `hello` answers generation
//     1; `terminal.run` answers with the requested terminal name as the
//     address (the fake core "starts" the worker and keeps it live).
//   - get <addr>: one live, reported, idle terminal record carrying the
//     soho.session label — the record that resolves soho's session
//     (sessionFromGet) and decides startup readiness (readinessReply).
//   - read <addr> --lines N: one read record with empty screen text.
//   - ls --label soho.session=<id>: an empty terminals list, so no terminal
//     of another run leaks into a roster query.
//   - kill <addr>: the finished record, exit 0; rm <addr>: exit 3 (no record
//     left), which is how Close reports a removed terminal.
//
// Anything else exits 65 with {"error":{"kind":"fakehc-unexpected",...}} on
// stderr, the shape the soho client decodes (internal/hc Error).
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const sessionLabel = "soho.session"

// session is the fixed soho session the fake core reports; soho only needs it
// to label terminals and to resolve its own session id.
const session = "tear-fake-session"

func main() {
	argv := os.Args[1:]
	logLaunch(argv)
	if len(argv) >= 1 && argv[0] == "connect" {
		os.Exit(connect(os.Args[1:]))
	}
	if len(argv) >= 1 && argv[0] == "get" {
		os.Exit(get(argv[1:]))
	}
	if len(argv) >= 1 && argv[0] == "read" {
		os.Exit(read(argv[1:]))
	}
	if len(argv) >= 1 && argv[0] == "ls" {
		os.Exit(list(argv[1:]))
	}
	if len(argv) >= 1 && argv[0] == "kill" {
		os.Exit(kill(argv[1:]))
	}
	if len(argv) >= 1 && argv[0] == "rm" {
		// Exit 3 is "not found": Close reads it as the record already gone.
		notFound(argv)
	}
	unexpected(argv)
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

// get answers `hc get <addr>` with one live terminal record.
func get(args []string) int {
	if len(args) == 0 || args[0] == "--json" {
		unexpected(append([]string{"get"}, args...))
	}
	fmt.Println(string(liveRecord(args[0])))
	return 0
}

// read answers `hc read <addr> --lines N` with the fake worker's screen: the
// pi ready footer (a bullet line naming the model), the screen SOH-779's
// readiness proof (internal/spawn/pi_ready.go) waits for.
func read(args []string) int {
	if len(args) == 0 || args[0] == "--json" {
		unexpected(append([]string{"read"}, args...))
	}
	fmt.Printf("{\"text\":\"fake pi worker\\nfake-model-tear \u2022 high\"}\n")
	return 0
}

// list answers `hc ls --label soho.session=<id>` with no terminals: the fake
// core keeps no cross-run state, so a roster query sees an empty session.
func list(args []string) int {
	for i, a := range args {
		if a == "--label" && i+1 < len(args) && !strings.HasPrefix(args[i+1], sessionLabel+"=") {
			unexpected(append([]string{"ls"}, args...))
		}
	}
	fmt.Println(`{"terminals":[]}`)
	return 0
}

// kill answers `hc kill <addr>` with the finished record, exit 0.
func kill(args []string) int {
	if len(args) == 0 || args[0] == "--json" {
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

// connect serves the JSON-RPC duplex channel `hc connect --json` opens:
// hello (generation 1) and terminal.run (the worker "starts" at its name).
func connect(args []string) int {
	for _, a := range args[1:] {
		if a != "--json" {
			unexpected(append([]string{"connect"}, args[1:]...))
		}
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
