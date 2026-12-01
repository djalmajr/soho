// Package workerexit is the private channel and process-lifetime building
// block for a graceful close of a native Core worker. A supervisor started as
// the terminal's main program owns the real CLI as a direct Go child. The
// controller talks to that supervisor over one private Unix socket in a short
// owned directory; the supervisor never interprets a client-supplied PID and
// signals only the child it started itself.
//
// Contracts for the integration slice:
//
//   - The launcher runs `<soho> --soho-worker-exit --root <absolute dir> --
//     <program> <argv...>`. Only the --root pair and the delimiter are control
//     inputs; the program and its argv reach exec.Command verbatim.
//   - The supervisor reads its own HC_TERMINAL_ID, generates a per-launch
//     nonce and publishes a versioned receipt before the controller may act.
//     ReadReceipt returns that exact identity; Send repeats it byte for
//     byte. Any difference is refused without a signal.
//   - On an exact request the supervisor calls Signal(syscall.SIGTERM) once
//     on its own exec.Cmd.Process and waits for that child. The supervisor's
//     exit status is the child's actual status (128+signal for a signaled
//     child), so an ordinary Core close keeps the CLI's termination status.
//   - The channel is a local convenience for the same OS user, not an
//     isolation boundary. Diagnostics are fixed and carry no terminal ID,
//     nonce, environment, stdin, prompt or credential.
//
// The public spawn, release, reopen and recovery paths are deliberately not
// wired here; the orchestrator owns that integration and the matching Core
// record checks. Pi keeps its separate pishutdown channel.
package workerexit

import (
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// Mode is the private argv[1] marker handled by cmd/soho before any
	// configuration, state or transport work. It is never a user command.
	Mode = "--soho-worker-exit"
	// Version is the only request and receipt version this package reads.
	Version = 1
	// ReceiptFile is the versioned, 0600 launch receipt inside the owned root.
	ReceiptFile = "bound-v1.json"
	// SocketFile is the private 0600 Unix socket inside the owned root.
	SocketFile = "request.sock"
	// LegacyCompletionFile is the versioned, bounded completion marker a
	// legacy Gemini supervisor publishes only after an accepted request, a
	// real child status and a trusted foreground-group drain.
	LegacyCompletionFile = "completion-v1.json"

	// MaxRequestBytes and MaxReceiptBytes bound every read from the channel.
	MaxRequestBytes = 4096
	MaxReceiptBytes = 4096
	// MaxRootBytes bounds the owned directory path so the socket name stays
	// short enough for every supported Unix host.
	MaxRootBytes = 88
	// DefaultTimeout bounds one controller request when the caller's context
	// carries no earlier deadline.
	DefaultTimeout = 3 * time.Second
	// RequestTimeout bounds one read from a controller by the supervisor.
	RequestTimeout = 2 * time.Second
)

// OpenCodeAdapter, CodexAdapter and LegacyGeminiAdapter are the private
// adapter identifiers carried in the wrapper argv. They are never public
// commands or user-facing flags. Legacy Gemini is only reachable through the
// private supervisor invocation; spawn, release and settings do not route it.
const (
	OpenCodeAdapter     = "opencode"
	CodexAdapter        = "codex"
	LegacyGeminiAdapter = "legacy-gemini"
)

// ValidAdapterArgs validates only the existing managed native option contract.
// Any server/remote/subcommand launch argument is refused before a terminal or
// a child is created: a managed worker must never connect to a shared or
// caller-supplied server. Tokens after the prompt delimiter are caller text,
// not flags, and are not inspected.
func ValidAdapterArgs(adapter string, args []string) error {
	switch adapter {
	case OpenCodeAdapter:
		auto := 0
		for _, arg := range args {
			switch arg {
			case "--standalone":
			case "--auto":
				auto++
			default:
				return ErrInvalid
			}
		}
		if auto > 1 {
			return ErrInvalid
		}
		return nil
	case CodexAdapter:
		for _, arg := range args {
			if arg == "--" {
				return nil
			}
			if arg == "--remote" || strings.HasPrefix(arg, "--remote=") ||
				arg == "--listen" || strings.HasPrefix(arg, "--listen=") {
				return ErrInvalid
			}
			switch arg {
			case "app-server", "resume", "exec", "serve", "mcp":
				return ErrInvalid
			}
		}
		return nil
	default:
		return ErrMalformed
	}
}

// Fixed, value-free errors. No caller data is ever interpolated into them.
var (
	ErrUnsupported = errors.New("workerexit: unsupported on this platform")
	ErrMalformed   = errors.New("workerexit: malformed invocation")
	ErrRoot        = errors.New("workerexit: root is not a short owned directory")
	ErrInvalid     = errors.New("workerexit: invalid request")
	ErrUnavailable = errors.New("workerexit: channel unavailable")
	ErrClosed      = errors.New("workerexit: channel closed")
)

// Identity is the exact binding a request must carry. SupervisorPID is the
// supervisor's own process, ChildPID the process it started.
type Identity struct {
	Terminal      string `json:"terminal"`
	Nonce         string `json:"nonce"`
	SupervisorPID int    `json:"supervisor_pid"`
	ChildPID      int    `json:"child_pid"`
}

// Receipt is the versioned record a controller reads before making a request.
type Receipt struct {
	Version int `json:"version"`
	Identity
}

// Request is one bounded cooperative-exit request.
type Request struct {
	Version int `json:"version"`
	Identity
}

// Response is the only answer the supervisor writes. Reason is a fixed token
// from this package, never a copy of the input.
type Response struct {
	Version  int    `json:"version"`
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

// LegacyCompletion is the bounded artifact a legacy Gemini supervisor writes
// only after an exact accepted request, the real child status and a trusted
// group drain. Its presence, not a separate claim, is the completion proof a
// later public retry can read after a controller deadline. The identity is
// the already qualified launch identity; PGID is the still-live supervisor's
// own group and ExitCode is the actual child wait status, including 143.
type LegacyCompletion struct {
	Version int `json:"version"`
	Identity
	PGID     int `json:"pgid"`
	ExitCode int `json:"exit_code"`
}

// Launch is the parsed helper invocation: only the program and its argv are
// passed to exec.Command; the control-only arguments are consumed here.
type Launch struct {
	Root    string
	Program string
	Args    []string
}

// ParseArgs consumes exactly `--root <absolute directory> -- <program>
// <argv...>`. A missing delimiter, empty or relative root, over-long root or
// relative program is refused before any process or socket is created.
func ParseArgs(args []string) (Launch, error) {
	if len(args) < 4 || args[0] != "--root" || args[1] == "" || args[2] != "--" || args[3] == "" {
		return Launch{}, ErrMalformed
	}
	root := filepath.Clean(args[1])
	if !filepath.IsAbs(root) || len(root) > MaxRootBytes {
		return Launch{}, ErrMalformed
	}
	if !filepath.IsAbs(args[3]) {
		return Launch{}, ErrMalformed
	}
	return Launch{Root: root, Program: args[3], Args: append([]string(nil), args[4:]...)}, nil
}

// ValidTerminal reports whether s is a Core terminal name. It mirrors the
// shared native terminal-name rule without importing a transport package into
// this low-level helper.
func ValidTerminal(s string) bool {
	if len(s) < 1 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// ValidNonce reports whether s is the exact 32-character lowercase hex nonce
// this package generates.
func ValidNonce(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// ValidIdentity requires a well-formed terminal, nonce and two positive PIDs.
func ValidIdentity(id Identity) bool {
	return ValidTerminal(id.Terminal) && ValidNonce(id.Nonce) &&
		id.SupervisorPID > 0 && id.ChildPID > 0
}

// ValidLegacyTerminal accepts only the exact bounded wN:pN address a legacy
// Herdr pane reports in its own environment. It is deliberately separate
// from ValidTerminal: reusing the Core terminal rule here would let a Core
// address into the legacy private namespace.
func ValidLegacyTerminal(s string) bool {
	if len(s) < 5 || len(s) > 20 || s[0] != 'w' {
		return false
	}
	colon := strings.IndexByte(s, ':')
	if colon < 2 || colon > 9 || colon+2 >= len(s) || s[colon+1] != 'p' {
		return false
	}
	for _, part := range []string{s[1:colon], s[colon+2:]} {
		if len(part) < 1 || len(part) > 8 {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			return false
		}
	}
	return true
}

// ValidLegacyIdentity is the explicit legacy qualification for the private
// pane, nonce and both distinct positive PIDs. It does not reuse ValidIdentity
// because that function accepts only Core terminal names.
func ValidLegacyIdentity(id Identity) bool {
	return ValidLegacyTerminal(id.Terminal) && ValidNonce(id.Nonce) &&
		id.SupervisorPID > 0 && id.ChildPID > 0 && id.SupervisorPID != id.ChildPID
}

// ValidLegacyCompletion checks the completion artifact before a controller
// trusts it: the exact version, a well-formed identity where the supervisor
// and child are distinct positive PIDs, a positive PGID equal to the
// supervisor and an actual child exit status.
func ValidLegacyCompletion(c LegacyCompletion) bool {
	return c.Version == Version && ValidLegacyIdentity(c.Identity) &&
		c.PGID == c.SupervisorPID && c.PGID > 0 &&
		c.ExitCode >= 0 && c.ExitCode <= 255
}

// SameRequest reports whether a parsed request is exactly the expected
// binding, including the version. It never compares a PID the client could
// choose to signal: the supervisor always signals its own child.
func SameRequest(req Request, expected Identity) bool {
	return req.Version == Version && Identity(req.Identity) == expected
}

func decodeExact(data []byte, limit int, out any) error {
	if len(data) == 0 || len(data) > limit {
		return ErrInvalid
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(out); err != nil {
		return ErrInvalid
	}
	var extra any
	// A frame holds exactly one JSON value. A nil result means a second
	// value followed, and any other non-EOF result means the trailing bytes
	// were malformed. Trailing whitespace still decodes to EOF.
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	return nil
}

func encode(value any) []byte {
	body, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return append(body, '\n')
}

func describe(err error) string {
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrMalformed), errors.Is(err, ErrRoot):
		return err.Error()
	case errors.Is(err, ErrUnsupported):
		return ErrUnsupported.Error()
	default:
		return ErrUnavailable.Error()
	}
}
