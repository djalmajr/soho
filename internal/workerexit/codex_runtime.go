//go:build (darwin && !ios) || (linux && !android)

// Package workerexit's Codex adapter owns one private Codex app-server and one
// fresh foreground TUI for the lifetime of a single launch. It is a low-level
// building block for the worker-exit supervisor: no public spawn, release,
// reopen or recovery path is wired here.
//
// The adapter never joins a shared daemon. It starts the selected absolute
// Codex executable's own app-server on a unique short Unix endpoint inside an
// already-owned root, proves the endpoint is the rendezvous that exact child
// created, and only then launches the TUI with --remote pointing at that one
// endpoint. Both processes inherit the executor environment; neither the
// environment nor the endpoint is copied into config, a receipt or a log.
package workerexit

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CodexEndpointFile is the private, per-launch Unix endpoint leaf inside the
// owned root. Codex creates a symlink at this leaf to its own daemon rendezvous.
const CodexEndpointFile = "codex-remote.sock"

const (
	codexEndpointMax = 104
	// The ready/close bounds are deliberately generous for a real TUI and are
	// shortened in the synthetic tests through codexRuntime.
	codexReadyTimeout = 8 * time.Second
	codexPollInterval = 25 * time.Millisecond
	// codexCloseTimeout is the controller-side observation bound only. The
	// process owner never turns its expiry into a signal: the controller's
	// own deadline ends its request while the owner keeps awaiting children.
	codexCloseTimeout = 8 * time.Second
	codexReapTimeout  = 4 * time.Second
)

// Fixed, value-free errors. No option, path, environment value or server log
// is ever interpolated into these.
var (
	ErrCodexOption   = errors.New("workerexit: incompatible codex launch option")
	ErrCodexLaunch   = errors.New("workerexit: invalid codex launch")
	ErrCodexEndpoint = errors.New("workerexit: codex endpoint is not owned by this launch")
)

// CodexOptions is the typed set of caller-applicable options. Model becomes
// --model, Effort becomes the canonical -c reasoning-effort pair and the token
// slices are retained verbatim. ServerArgs carries every pre-delimiter token
// the owned app-server also accepts (the -c/--config key=value pairs in both
// spaced and long equals spellings, plus --enable/--disable FEATURE toggles)
// in the caller's order, alongside the TUI's copy in Extra. Both processes
// read the same config, so a flag the server consumes is never dropped by the
// wrapper. The adapter adds no seed thread, provider prompt, resume argument
// or shared-daemon flag of its own.
type CodexOptions struct {
	Model        string
	Effort       string
	Approval     []string
	Presentation []string
	Extra        []string
	ServerArgs   []string
}

// Args maps the typed options to exact TUI argv tokens, in a stable order.
func (o CodexOptions) Args() []string {
	args := make([]string, 0, 4+len(o.Approval)+len(o.Presentation)+len(o.Extra))
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "-c", `model_reasoning_effort="`+o.Effort+`"`)
	}
	args = append(args, o.Approval...)
	args = append(args, o.Presentation...)
	args = append(args, o.Extra...)
	return args
}

// codexRefusedToken marks launch options that would attach to a shared or
// already-remote Codex server, or that change the subcommand the adapter owns.
// A caller must filter these from its native args before building CodexOptions;
// the adapter refuses them instead of silently falling back to a daemon.
var codexRefusedToken = map[string]bool{
	"--remote": true, "--remote=true": true,
	"--listen": true, "app-server": true, "resume": true,
	"exec": true, "serve": true, "mcp": true,
}

// codexInvalidOptionToken is the typed-side counterpart of the backend's
// pre-delimiter refusal: a blank token, a shared/foreign server request or a
// subcommand that would replace the owned app-server. It is never applied to
// caller text after the prompt delimiter.
func codexInvalidOptionToken(token string) bool {
	return token == "" || codexRefusedToken[token] ||
		strings.HasPrefix(token, "--remote=") || strings.HasPrefix(token, "--listen=")
}

// Validate refuses an already-remote or otherwise incompatible option and any
// token that could inject a flag or a new line through a typed value. The
// optional "--" in Extra is the prompt delimiter: tokens after it are caller
// text, exactly as in ValidAdapterArgs, and are not inspected here.
func (o CodexOptions) Validate() error {
	if o.Model != "" && strings.HasPrefix(o.Model, "--") {
		return ErrCodexOption
	}
	if strings.ContainsAny(o.Model+o.Effort, "\x00\r\n\"") {
		return ErrCodexOption
	}
	for _, list := range [][]string{o.Approval, o.Presentation, o.ServerArgs} {
		for _, token := range list {
			if codexInvalidOptionToken(token) {
				return ErrCodexOption
			}
		}
	}
	for _, token := range o.Extra {
		if token == "--" {
			break
		}
		if codexInvalidOptionToken(token) {
			return ErrCodexOption
		}
	}
	return nil
}

// CodexLaunch is one typed launch request. Executable and Project are absolute
// paths chosen by the caller; Options carries the caller's applicable options.
type CodexLaunch struct {
	Executable string
	Project    string
	Options    CodexOptions
}

func (l CodexLaunch) validate() error {
	if !filepath.IsAbs(l.Executable) || l.Executable == "" ||
		!filepath.IsAbs(l.Project) || l.Project == "" {
		return ErrCodexLaunch
	}
	return l.Options.Validate()
}

// CodexStatus is the settled classification of one owned launch. A status is
// reported only after both owned children have been reaped.
type CodexStatus string

const (
	CodexNormal      CodexStatus = "normal"      // owned server exited normally; retired TUI reaped
	CodexAbnormal    CodexStatus = "abnormal"    // owned server exited with a non-zero status
	CodexIndependent CodexStatus = "independent" // TUI departed on its own before a request
	// CodexTimeout is retained for callers of the earlier API. The owner no
	// longer produces it: a controller deadline never ends an owned launch.
	CodexTimeout CodexStatus = "timeout"
	CodexNoReady CodexStatus = "no-ready" // endpoint never proved before the bound
	CodexRefused CodexStatus = "refused"  // launch, endpoint or channel could not be owned
)

// CodexResult carries the reaped statuses of both children. Code is the
// primary status: the server status for a normal/abnormal close, the TUI status
// for an independent exit and a fixed refusal status otherwise.
type CodexResult struct {
	Status     CodexStatus
	Code       int
	ServerCode int
	TUICode    int
	Requested  bool
}

// codexProc is the minimum lifetime surface the adapter needs from a child.
// Only one owner calls Wait and only that owner sends signals after launch.
type codexProc interface {
	PID() int
	Signal(os.Signal) error
	Wait() error
}

type execCodexProc struct{ cmd *exec.Cmd }

func (p *execCodexProc) PID() int                 { return p.cmd.Process.Pid }
func (p *execCodexProc) Signal(s os.Signal) error { return p.cmd.Process.Signal(s) }
func (p *execCodexProc) Wait() error              { return p.cmd.Wait() }

// codexStarter is the injection seam used by the synthetic tests. The real
// starter inherits the executor environment verbatim and maps stdio exactly:
// the server discards its logs, the TUI owns inherited stdin/stdout/stderr.
type codexStarter interface {
	Start(name string, argv []string, dir string, stdin io.Reader, stdout, stderr io.Writer) (codexProc, error)
}

type execCodexStarter struct{}

func (execCodexStarter) Start(_ string, argv []string, dir string, stdin io.Reader, stdout, stderr io.Writer) (codexProc, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execCodexProc{cmd: cmd}, nil
}

// codexRuntime holds the bounded timings and rendezvous builder. Tests replace
// the rendezvous with a fixture directory and shorten the bounds; production
// uses the exact platform path and the package bounds.
type codexRuntime struct {
	start        codexStarter
	rendezvous   func(string) string
	readyTimeout time.Duration
	pollInterval time.Duration
	closeTimeout time.Duration
	reapTimeout  time.Duration
}

func defaultCodexRuntime() codexRuntime {
	return codexRuntime{
		start:        execCodexStarter{},
		rendezvous:   codexRendezvous,
		readyTimeout: codexReadyTimeout,
		pollInterval: codexPollInterval,
		closeTimeout: codexCloseTimeout,
		reapTimeout:  codexReapTimeout,
	}
}

// codexRendezvous is the exact path Codex resolves an owned --listen endpoint
// to: /private/tmp on macOS, /tmp on Linux, then codex-daemon-<uid>/<sha256 of
// the endpoint under its canonical parent>. It is checked against the symlink Codex creates before
// the TUI is launched.
func codexRendezvous(endpoint string) string {
	dir := "/tmp"
	if runtime.GOOS == "darwin" {
		dir = "/private/tmp"
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(endpoint))
	if err != nil {
		return ""
	}
	canonical := filepath.Join(parent, filepath.Base(endpoint))
	return fmt.Sprintf("%s/codex-daemon-%d/%x", dir, os.Getuid(), sha256.Sum256([]byte(canonical)))
}

func codexServerArgs(exe, endpoint string, serverArgs []string) []string {
	args := []string{exe, "app-server", "--listen", "unix://" + endpoint}
	return append(args, serverArgs...)
}

func codexTUIArgs(l CodexLaunch, endpoint string) []string {
	return append([]string{l.Executable, "--remote", "unix://" + endpoint}, l.Options.Args()...)
}

// codexShortConfigToken recognizes the short attached -cKEY=VALUE spelling
// accepted by the installed Codex 0.172.0 offline startup parser. It requires
// a single-dash -c, a non-empty key, an explicit "=" and a non-empty value, so
// an unrelated native token that merely starts with -c is never treated as
// config. The token itself is returned unchanged: bytes and spelling survive.
func codexShortConfigToken(arg string) bool {
	if len(arg) < 4 || arg[0] != '-' || arg[1] != 'c' || arg[2] == '-' {
		return false
	}
	key, _, ok := strings.Cut(arg[2:], "=")
	return ok && key != ""
}

// codexLaunchFromAdapter maps the already-built assistant argv onto the typed
// launch. It is the private boundary between the normal Core launch machinery
// and the owned runtime: flags are taken from that argv, never invented here.
// Everything before the optional prompt delimiter is scanned for an already
// remote or foreign subcommand request; those are refused before any child.
// The raw argv is kept verbatim and in order in Extra for the TUI, so the
// adapter never re-extracts a model or effort value and cannot reorder mixed
// aliases. Config-bearing forms the installed app-server accepts are copied
// in that same order into ServerArgs. Tokens after "--" are caller prompt
// data: they stay in Extra only and never reach ServerArgs.
func codexLaunchFromAdapter(program, project string, args []string) (CodexLaunch, error) {
	if err := ValidAdapterArgs(CodexAdapter, args); err != nil {
		return CodexLaunch{}, err
	}
	launch := CodexLaunch{Executable: program, Project: project}
	for i := 0; i < len(args); {
		arg := args[i]
		if arg == "--" {
			launch.Options.Extra = append(launch.Options.Extra, args[i:]...)
			break
		}
		// Codex rejects --no-daemon with --remote. The owned endpoint
		// already avoids the shared daemon.
		if arg == "--no-daemon" {
			i++
			continue
		}

		end := i + 1
		hasValue := end < len(args) && args[end] != "--"
		serverOption := false
		switch {
		case arg == "--model" && hasValue:
			end++
		case (arg == "-c" || arg == "--config" || arg == "--enable" || arg == "--disable") && hasValue:
			end++
			serverOption = true
		case codexShortConfigToken(arg), strings.HasPrefix(arg, "--config="),
			strings.HasPrefix(arg, "--enable="), strings.HasPrefix(arg, "--disable="):
			serverOption = true
		}
		if serverOption {
			launch.Options.ServerArgs = append(launch.Options.ServerArgs, args[i:end]...)
		}
		launch.Options.Extra = append(launch.Options.Extra, args[i:end]...)
		i = end
	}
	return launch, nil
}

// validateCodexEndpoint proves the endpoint is the rendezvous this launch's
// server created: a symlink at the owned leaf to the expected daemon path,
// resolving to a 0600 socket of this user. The symlink is pinned by an open
// descriptor that is never followed, so cleanup can identify the original
// symlink (and leave any replacement alone) even after its name is removed.
// The descriptor is returned on success and closed on every rejection path.
func validateCodexEndpoint(root, endpoint, expected string) (*os.File, error) {
	if filepath.Dir(endpoint) != filepath.Clean(root) {
		return nil, ErrCodexEndpoint
	}
	desc, err := openCodexLink(endpoint)
	if err != nil {
		return nil, ErrCodexEndpoint
	}
	if codexEndpointOpenedTestHook != nil {
		codexEndpointOpenedTestHook(desc)
	}
	if err := validateCodexLink(desc, endpoint, expected); err != nil {
		_ = desc.Close()
		return nil, err
	}
	return desc, nil
}

// codexEndpointOpenedTestHook observes the original descriptor before validation.
var codexEndpointOpenedTestHook func(*os.File)

// validateCodexLink checks the pinned descriptor and the announced path: the
// leaf must be a symlink owned by this user, still named by the announced path
// with the expected target, resolving to the expected 0600 socket of this user.
// The descriptor identifies the symlink itself; the announced path is checked
// only to confirm that the same symlink is still what cleanup will see.
func validateCodexLink(desc *os.File, endpoint, expected string) error {
	link, err := desc.Stat()
	if err != nil || link.Mode()&os.ModeSymlink == 0 || !owned(link) {
		return ErrCodexEndpoint
	}
	target, err := os.Readlink(endpoint)
	if err != nil || target != expected {
		return ErrCodexEndpoint
	}
	sock, err := os.Stat(endpoint)
	if err != nil || sock.Mode()&os.ModeSocket == 0 || sock.Mode().Perm() != 0o600 || !owned(sock) {
		return ErrCodexEndpoint
	}
	afterLink, err := os.Lstat(endpoint)
	if err != nil || !os.SameFile(link, afterLink) {
		return ErrCodexEndpoint
	}
	afterSock, err := os.Stat(endpoint)
	if err != nil || !os.SameFile(sock, afterSock) ||
		afterSock.Mode()&os.ModeSocket == 0 || afterSock.Mode().Perm() != 0o600 || !owned(afterSock) {
		return ErrCodexEndpoint
	}
	if target, err = os.Readlink(endpoint); err != nil || target != expected {
		return ErrCodexEndpoint
	}
	return nil
}

// codexCleanup deletes only the exact inodes this launch created.
type codexCleanup struct {
	root       string
	endpoint   string
	link       *os.File
	socket     string
	socketInfo os.FileInfo
	listener   *net.UnixListener
	identity   Identity
	published  bool
}

func (c *codexCleanup) run() {
	if c.listener != nil {
		_ = c.listener.Close()
	}
	removeIfSame(c.socket, c.socketInfo)
	c.removeEndpoint()
	if c.published {
		removeOwnedReceipt(c.root, c.identity)
	}
}

// removeEndpoint removes the endpoint only if the path still names the exact
// symlink the launch validated. The descriptor is held from validation to this
// point and is stat'ed while it is open, so the identity is the descriptor
// itself, never a detached FileInfo comparison: a replaced symlink — even one
// with an identical target — survives. The descriptor is always closed.
func (c *codexCleanup) removeEndpoint() {
	desc := c.link
	c.link = nil
	if desc == nil {
		return
	}
	defer func() { _ = desc.Close() }()
	info, err := desc.Stat()
	if err == nil {
		removeIfSame(c.endpoint, info)
	}
}

func removeIfSame(path string, info os.FileInfo) {
	if info == nil {
		return
	}
	if after, err := os.Lstat(path); err == nil && os.SameFile(info, after) {
		_ = os.Remove(path)
	}
}

// codexGuard admits exactly one exact request. A mismatch or a duplicate is
// refused with a fixed reason; the owner, not the serving goroutine, sends the
// signal so there is one wait/signal owner.
type codexGuard struct {
	mu       sync.Mutex
	expected Identity
	admitted bool
	requests chan struct{}
}

func (g *codexGuard) tryRequest(req Request) (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !SameRequest(req, g.expected) {
		return false, describe(ErrInvalid)
	}
	if g.admitted {
		return false, describe(ErrClosed)
	}
	g.admitted = true
	select {
	case g.requests <- struct{}{}:
	default:
	}
	return true, ""
}

func codexServe(listener *net.UnixListener, guard *codexGuard, done <-chan struct{}) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			select {
			case <-done:
				_ = conn.Close()
				return
			default:
			}
			codexAnswer(conn, guard)
		}()
	}
}

func codexAnswer(conn net.Conn, guard *codexGuard) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(RequestTimeout))
	reader := io.LimitReader(conn, int64(MaxRequestBytes+1))
	line, err := readLine(reader)
	if err != nil || len(line) > MaxRequestBytes {
		return
	}
	var req Request
	if decodeExact(line, MaxRequestBytes, &req) != nil {
		_ = writeResponse(conn, Response{Version: Version, Reason: describe(ErrInvalid)})
		return
	}
	accepted, reason := guard.tryRequest(req)
	_ = writeResponse(conn, Response{Version: Version, Accepted: accepted, Reason: reason})
}

func readLine(r io.Reader) ([]byte, error) {
	buf := make([]byte, 0, 256)
	one := make([]byte, 1)
	for len(buf) <= MaxRequestBytes {
		n, err := r.Read(one)
		if n == 1 {
			buf = append(buf, one[0])
			if one[0] == '\n' {
				return buf, nil
			}
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}

func waitCodex(p codexProc) <-chan error {
	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	return done
}

func reapCodex(p codexProc, done <-chan error, timeout time.Duration) int {
	if p == nil {
		return 0
	}
	_ = p.Signal(syscall.SIGTERM)
	select {
	case err := <-done:
		code, _ := exitStatus(err)
		return code
	case <-time.After(timeout):
		return clientExitCode
	}
}

// ownCodexChildren is the single owner of both children. It has no deadline:
// a healthy idle or working launch stays live until an exact close request or
// an actual child departure. It never uses the composer — the server gets one
// SIGTERM only on an accepted request (or to retire it after an independent
// TUI exit), and only after that server really exits is the still-owned TUI
// retired with its own SIGTERM. Both children are reaped before a status is
// reported, and a controller that gives up never ends this owner.
func ownCodexChildren(server, tui codexProc, serverDone, tuiDone <-chan error, requests <-chan struct{}) CodexResult {
	res := CodexResult{}
	serverSignaled, tuiSignaled := false, false
	serverFirst, accepted := false, false
	for serverDone != nil || tuiDone != nil {
		select {
		case <-requests:
			res.Requested = true
			requests = nil
			// A request that arrives after the server is already gone is
			// acknowledged but is not proof of a cooperative close.
			if serverDone != nil && server != nil && !serverSignaled {
				_ = server.Signal(syscall.SIGTERM)
				serverSignaled = true
				accepted = true
			}
		case err := <-serverDone:
			serverDone = nil
			res.ServerCode, _ = exitStatus(err)
			// Retire the TUI only when it is still owned and alive. An
			// independent TUI departure must not be signalled after its Wait.
			if tuiDone != nil && !tuiSignaled && tui != nil {
				serverFirst = true
				_ = tui.Signal(syscall.SIGTERM)
				tuiSignaled = true
			}
		case err := <-tuiDone:
			tuiDone = nil
			res.TUICode, _ = exitStatus(err)
			if serverDone != nil && server != nil && !serverSignaled {
				_ = server.Signal(syscall.SIGTERM)
				serverSignaled = true
			}
		}
	}
	switch {
	case accepted && serverFirst && res.ServerCode == 0:
		// Normal is reported only for a real accepted close whose owned
		// server exited normally and whose retired TUI was reaped.
		res.Status, res.Code = CodexNormal, 0
	case serverFirst:
		// An unrequested server departure, including a typed zero, is not
		// proof of an accepted cooperative close.
		res.Status, res.Code = CodexAbnormal, res.ServerCode
	default:
		res.Status, res.Code = CodexIndependent, res.TUICode
	}
	return res
}

// RunCodex launches and owns one private Codex server and TUI, serves the one
// exact cooperative close on the existing terminal/nonce channel and returns
// only after both children are reaped. It never falls back to a shared daemon.
func RunCodex(root string, launch CodexLaunch) (CodexResult, error) {
	return runCodex(root, launch, defaultCodexRuntime())
}

// superviseCodexRuntime is the private supervisor entry for the Codex adapter.
// It owns the same exclusive root and nonce-bound channel, but the wrapper's
// exit status is the adapter's typed result: only an accepted close whose owned
// server and TUI were both reaped reports zero. Every other settled path is a
// fixed nonzero code so a wrapper zero can never be mistaken for proof of a
// cooperative close.
func superviseCodexRuntime(root, project string, launch Launch) (int, error) {
	if err := ValidAdapterArgs(CodexAdapter, launch.Args); err != nil {
		return clientExitCode, err
	}
	claim, err := claimRoot(root)
	if err != nil {
		return clientExitCode, err
	}
	defer claim.release()
	built, err := codexLaunchFromAdapter(launch.Program, project, launch.Args)
	if err != nil {
		return clientExitCode, err
	}
	res, err := RunCodex(root, built)
	return codexWrapperCode(res), err
}

func codexWrapperCode(res CodexResult) int {
	if res.Status == CodexNormal {
		return 0
	}
	if res.Code > 0 && res.Code != clientExitCode {
		return res.Code
	}
	return clientExitCode
}

func runCodex(root string, launch CodexLaunch, rt codexRuntime) (CodexResult, error) {
	refused := CodexResult{Status: CodexRefused, Code: clientExitCode}
	if err := launch.validate(); err != nil {
		return refused, err
	}
	dir, err := checkRoot(root)
	if err != nil {
		return refused, err
	}
	terminal := os.Getenv("HC_TERMINAL_ID")
	if !ValidTerminal(terminal) {
		return refused, ErrMalformed
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return refused, ErrUnavailable
	}
	endpoint := filepath.Join(dir, CodexEndpointFile)
	if len(endpoint) > codexEndpointMax {
		return refused, ErrRoot
	}
	// A pre-existing endpoint is never adopted or cleaned up: joining it could
	// attach this TUI to another launch's daemon.
	if _, err := os.Lstat(endpoint); !errors.Is(err, os.ErrNotExist) {
		return refused, ErrCodexEndpoint
	}
	expected := rt.rendezvous(endpoint)
	if expected == "" {
		return refused, ErrCodexEndpoint
	}

	cleanup := &codexCleanup{root: dir, endpoint: endpoint}
	// Every return path reaps the children it started before returning; this
	// defer only removes the exact inodes this launch created.
	defer cleanup.run()
	var serverDone, tuiDone <-chan error

	server, err := rt.start.Start("server", codexServerArgs(launch.Executable, endpoint, launch.Options.ServerArgs), launch.Project, nil, io.Discard, io.Discard)
	if err != nil {
		return refused, ErrUnavailable
	}
	serverDone = waitCodex(server)

	deadline := time.Now().Add(rt.readyTimeout)
	for {
		select {
		case err := <-serverDone:
			serverDone = nil
			return refused, &codexExitError{status: CodexAbnormal, code: codeFromWait(err)}
		default:
		}
		desc, valErr := validateCodexEndpoint(dir, endpoint, expected)
		if valErr == nil {
			cleanup.link = desc
			break
		}
		if time.Now().After(deadline) {
			code := reapCodex(server, serverDone, rt.reapTimeout)
			serverDone = nil
			return CodexResult{Status: CodexNoReady, Code: clientExitCode, ServerCode: code}, ErrCodexEndpoint
		}
		time.Sleep(rt.pollInterval)
	}

	tui, err := rt.start.Start("tui", codexTUIArgs(launch, endpoint), launch.Project, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		code := reapCodex(server, serverDone, rt.reapTimeout)
		serverDone = nil
		return CodexResult{Status: CodexRefused, Code: clientExitCode, ServerCode: code}, ErrUnavailable
	}
	tuiDone = waitCodex(tui)

	identity := Identity{
		Terminal:      terminal,
		Nonce:         hex.EncodeToString(nonce),
		SupervisorPID: os.Getpid(),
		ChildPID:      tui.PID(), // the real foreground TUI, not the server
	}
	listenPath := filepath.Join(dir, SocketFile)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: listenPath, Net: "unix"})
	if err != nil {
		code := reapCodex(server, serverDone, rt.reapTimeout)
		tuiCode := reapCodex(tui, tuiDone, rt.reapTimeout)
		serverDone, tuiDone = nil, nil
		return CodexResult{Status: CodexRefused, Code: clientExitCode, ServerCode: code, TUICode: tuiCode}, ErrUnavailable
	}
	listener.SetUnlinkOnClose(false)
	socketInfo, err := os.Lstat(listenPath)
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 || !owned(socketInfo) {
		_ = listener.Close()
		return rollbackCodex(server, tui, serverDone, tuiDone, rt), ErrUnavailable
	}
	if err := os.Chmod(listenPath, 0o600); err != nil {
		_ = listener.Close()
		return rollbackCodex(server, tui, serverDone, tuiDone, rt), ErrUnavailable
	}
	afterSocket, err := os.Lstat(listenPath)
	if err != nil || !os.SameFile(socketInfo, afterSocket) || afterSocket.Mode().Perm() != 0o600 || !owned(afterSocket) {
		_ = listener.Close()
		return rollbackCodex(server, tui, serverDone, tuiDone, rt), ErrUnavailable
	}
	cleanup.listener = listener
	cleanup.socket = listenPath
	cleanup.socketInfo = socketInfo
	if err := writeReceipt(dir, Receipt{Version: Version, Identity: identity}); err != nil {
		return rollbackCodex(server, tui, serverDone, tuiDone, rt), err
	}
	cleanup.published = true
	cleanup.identity = identity

	guard := &codexGuard{expected: identity, requests: make(chan struct{}, 1)}
	done := make(chan struct{})
	go codexServe(listener, guard, done)
	res := ownCodexChildren(server, tui, serverDone, tuiDone, guard.requests)
	close(done)
	serverDone, tuiDone = nil, nil
	return res, nil
}

// codexExitError preserves a typed abnormal exit when the server departs
// before the endpoint is ready, after both children are accounted for.
type codexExitError struct {
	status CodexStatus
	code   int
}

func (e *codexExitError) Error() string {
	return "workerexit: codex server exited before endpoint ready"
}

func codeFromWait(err error) int {
	code, _ := exitStatus(err)
	return code
}

// rollbackCodex reaps only the children this launch started, with a
// cooperative signal, and reports their real statuses.
func rollbackCodex(server, tui codexProc, serverDone, tuiDone <-chan error, rt codexRuntime) CodexResult {
	res := CodexResult{Status: CodexRefused, Code: clientExitCode}
	if serverDone != nil {
		res.ServerCode = reapCodex(server, serverDone, rt.reapTimeout)
	}
	if tuiDone != nil {
		res.TUICode = reapCodex(tui, tuiDone, rt.reapTimeout)
	}
	return res
}
