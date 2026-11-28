//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"crypto/sha256"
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
	"testing"
	"time"
)

// fakeProc is a synthetic owned child. Only the runtime's single owner calls
// Wait; tests decide when a SIGTERM release completes the wait.
type fakeProc struct {
	name     string
	pid      int
	signaled chan os.Signal
	release  chan struct{}
	exitErr  error
	mu       sync.Mutex
	signals  []os.Signal
}

func (p *fakeProc) PID() int { return p.pid }

func (p *fakeProc) Signal(s os.Signal) error {
	p.mu.Lock()
	p.signals = append(p.signals, s)
	p.mu.Unlock()
	p.signaled <- s
	return nil
}

func (p *fakeProc) Wait() error {
	<-p.release
	return p.exitErr
}

func (p *fakeProc) signalTypes() []os.Signal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]os.Signal(nil), p.signals...)
}

type codexStartCall struct {
	name   string
	argv   []string
	dir    string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

type fakeStart struct {
	mu      sync.Mutex
	calls   []codexStartCall
	procs   map[string]*fakeProc
	exitErr map[string]error
	onStart func(name string, p *fakeProc)
}

func newFakeStart() *fakeStart {
	return &fakeStart{procs: map[string]*fakeProc{}, exitErr: map[string]error{}}
}

func (f *fakeStart) Start(name string, argv []string, dir string, stdin io.Reader, stdout, stderr io.Writer) (codexProc, error) {
	p := &fakeProc{name: name, pid: 9000 + len(f.calls), signaled: make(chan os.Signal, 8), release: make(chan struct{}), exitErr: f.exitErr[name]}
	f.mu.Lock()
	f.calls = append(f.calls, codexStartCall{name, argv, dir, stdin, stdout, stderr})
	f.procs[name] = p
	f.mu.Unlock()
	if f.onStart != nil {
		f.onStart(name, p)
	}
	return p, nil
}

func (f *fakeStart) call(t *testing.T, name string) codexStartCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.name == name {
			return call
		}
	}
	t.Fatalf("no %s start call", name)
	return codexStartCall{}
}

func (f *fakeStart) proc(t *testing.T, name string) *fakeProc {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.procs[name]
	if !ok {
		t.Fatalf("no %s proc", name)
	}
	return p
}

func (f *fakeStart) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// autoRelease completes a child's Wait after its SIGTERM, recording the event.
func autoRelease(p *fakeProc, events chan<- string, delay time.Duration) {
	go func() {
		<-p.signaled
		if delay > 0 {
			time.Sleep(delay)
		}
		events <- p.name + "-signal"
		close(p.release)
	}()
}

// fixtureBase is a short /tmp directory: a long TMPDIR path would exceed the
// Unix sun_path limit for the synthetic rendezvous socket.
func fixtureBase(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cdx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func fixtureRendezvous(base string) func(string) string {
	return func(endpoint string) string {
		return filepath.Join(base, fmt.Sprintf("codex-daemon-%d", os.Getuid()), fmt.Sprintf("%x", sha256.Sum256([]byte(endpoint))))
	}
}

// fakeEndpoint creates the owned symlink and the 0600 socket Codex would make.
// The listener is kept alive for the test and removed by its own cleanup.
func fakeEndpoint(t *testing.T, endpoint, target string) *net.UnixListener {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: target, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(target) })
	if err := os.Symlink(target, endpoint); err != nil {
		t.Fatal(err)
	}
	return listener
}

func testRuntime(f *fakeStart, base string) (codexRuntime, chan string) {
	events := make(chan string, 32)
	return codexRuntime{
		start:        f,
		rendezvous:   fixtureRendezvous(base),
		readyTimeout: 400 * time.Millisecond,
		pollInterval: 5 * time.Millisecond,
		closeTimeout: time.Second,
		reapTimeout:  time.Second,
	}, events
}

func launchFixture() CodexLaunch {
	return CodexLaunch{
		Executable: "/abs/path/codex",
		Project:    "/abs/project",
		Options: CodexOptions{
			Model:        "gpt-5.4",
			Effort:       "medium",
			Approval:     []string{"-s", "workspace-write", "-a", "never"},
			Presentation: []string{"--no-alt-screen"},
		},
	}
}

func TestCodexArgsAndStdioMapping(t *testing.T) {
	endpoint := "/tmp/wx-fixture/codex-remote.sock"
	if got, want := strings.Join(codexServerArgs("/abs/path/codex", endpoint, nil), "|"),
		"/abs/path/codex|app-server|--listen|unix://"+endpoint; got != want {
		t.Fatalf("server argv %q want %q", got, want)
	}
	serverConfig := []string{"-c", "features.apps=false", "--config", "/tmp/codex.toml"}
	if got, want := strings.Join(codexServerArgs("/abs/path/codex", endpoint, serverConfig), "|"),
		"/abs/path/codex|app-server|--listen|unix://"+endpoint+"|-c|features.apps=false|--config|/tmp/codex.toml"; got != want {
		t.Fatalf("server config argv %q want %q", got, want)
	}
	want := strings.Join([]string{
		"/abs/path/codex", "--remote", "unix://" + endpoint,
		"--model", "gpt-5.4", "-c", `model_reasoning_effort="medium"`,
		"-s", "workspace-write", "-a", "never", "--no-alt-screen",
	}, "|")
	if got := strings.Join(codexTUIArgs(launchFixture(), endpoint), "|"); got != want {
		t.Fatalf("TUI argv %q want %q", got, want)
	}
	for _, token := range codexTUIArgs(launchFixture(), endpoint) {
		if token == "resume" || strings.HasPrefix(token, "--remote=") {
			t.Fatalf("adapter created a %q argument", token)
		}
	}
}

func TestCodexAdapterArgsRefuseRemoteBeforeLaunch(t *testing.T) {
	good := []string{"--model", "gpt-5.4", "-c", "features.apps=false", "--no-daemon"}
	if err := ValidAdapterArgs(CodexAdapter, good); err != nil {
		t.Fatalf("valid codex args refused: %v", err)
	}
	if err := ValidAdapterArgs(CodexAdapter, []string{"--model", "m", "--", "--remote", "unix:///tmp/shared"}); err != nil {
		t.Fatalf("caller prompt text was refused: %v", err)
	}
	for i, args := range [][]string{
		{"--remote", "unix:///tmp/shared"},
		{"--remote=unix:///tmp/shared"},
		{"--listen", "unix:///tmp/other"},
		{"app-server"}, {"resume"}, {"exec"}, {"serve"}, {"mcp"},
	} {
		if err := ValidAdapterArgs(CodexAdapter, args); !errors.Is(err, ErrInvalid) {
			t.Fatalf("case %d err=%v want ErrInvalid", i, err)
		}
	}
	if err := ValidAdapterArgs("other", good); !errors.Is(err, ErrMalformed) {
		t.Fatalf("unknown adapter err=%v", err)
	}
}

func TestCodexLaunchFromAdapterMapping(t *testing.T) {
	args := []string{
		"--model", "gpt-5.4",
		"-c", `model_reasoning_effort="medium"`,
		"-s", "workspace-write", "-a", "never",
		"-c", "features.apps=false",
		"-c", "mcp_servers.build.enabled=false",
		"--no-alt-screen", "--no-daemon",
		"--", "--no-daemon",
	}
	built, err := codexLaunchFromAdapter("/abs/path/codex", "/abs/project", args)
	if err != nil {
		t.Fatal(err)
	}
	if built.Executable != "/abs/path/codex" || built.Project != "/abs/project" ||
		built.Options.Model != "gpt-5.4" || built.Options.Effort != "medium" {
		t.Fatalf("launch %+v", built)
	}
	server := strings.Join(built.Options.ServerArgs, "\x00")
	for _, want := range []string{"features.apps=false", "mcp_servers.build.enabled=false", `model_reasoning_effort="medium"`} {
		if !strings.Contains(server, want) {
			t.Fatalf("app-server config %q missing %q", server, want)
		}
	}
	if !strings.Contains(strings.Join(codexServerArgs(built.Executable, "/tmp/wx/codex-remote.sock", built.Options.ServerArgs), "\x00"), "features.apps=false") {
		t.Fatal("config override did not reach the app-server argv")
	}
	tui := strings.Join(codexTUIArgs(built, "/tmp/wx/codex-remote.sock"), "\x00")
	for _, want := range []string{"--remote\x00unix:///tmp/wx/codex-remote.sock", "--model\x00gpt-5.4",
		"-s\x00workspace-write", "-a\x00never", "--no-alt-screen", "--\x00--no-daemon"} {
		if !strings.Contains(tui, want) {
			t.Fatalf("TUI argv %q missing %q", tui, want)
		}
	}
	flags, _, _ := strings.Cut(tui, "\x00--\x00")
	if strings.Contains(flags, "\x00--no-daemon") {
		t.Fatalf("owned remote cannot use --no-daemon as a native flag: %q", tui)
	}
	if strings.Count(tui, "--remote\x00") != 1 {
		t.Fatalf("adapter injected more than one --remote: %q", tui)
	}
}

func TestCodexWrapperCode(t *testing.T) {
	cases := []struct {
		res  CodexResult
		want int
	}{
		{CodexResult{Status: CodexNormal, Code: 0}, 0},
		{CodexResult{Status: CodexAbnormal, Code: 0}, clientExitCode},
		{CodexResult{Status: CodexIndependent, Code: 7}, 7},
		{CodexResult{Status: CodexNoReady, Code: clientExitCode}, clientExitCode},
	}
	for i, tc := range cases {
		if got := codexWrapperCode(tc.res); got != tc.want {
			t.Fatalf("case %d code=%d want %d", i, got, tc.want)
		}
	}
}

func TestExecCodexStarterInheritsEnvAndStdio(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SOHO_CODEX_FIXTURE_MARKER", "present")
	inPath := filepath.Join(dir, "in")
	if err := os.WriteFile(inPath, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(inPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := os.Create(filepath.Join(dir, "err"))
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"/bin/sh", "-c", `printf '%s|%s|%s\n' "$SOHO_CODEX_FIXTURE_MARKER" "$(pwd)" "$(cat)" ; printf oops >&2`}
	proc, err := (execCodexStarter{}).Start("tui", argv, dir, stdin, out, errOut)
	if err != nil {
		t.Fatal(err)
	}
	_ = out.Close()
	_ = errOut.Close()
	if err := proc.Wait(); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	outBody, err := os.ReadFile(filepath.Join(dir, "out"))
	if err != nil || strings.TrimSpace(string(outBody)) != "present|"+resolved+"|hello" {
		t.Fatalf("stdout %q err=%v", outBody, err)
	}
	errBody, err := os.ReadFile(filepath.Join(dir, "err"))
	if err != nil || strings.TrimSpace(string(errBody)) != "oops" {
		t.Fatalf("stderr %q err=%v", errBody, err)
	}
}

func TestCodexOptionsRefuseRemoteAndInjection(t *testing.T) {
	cases := []CodexOptions{
		{Extra: []string{"--remote", "unix:///tmp/shared"}},
		{Extra: []string{"--listen=unix:///tmp/shared"}},
		{Presentation: []string{"app-server"}},
		{Approval: []string{"resume"}},
		{Model: "--remote"},
		{Effort: "medium\" -c x=1"},
		{Extra: []string{""}},
	}
	for i, opts := range cases {
		if err := opts.Validate(); !errors.Is(err, ErrCodexOption) {
			t.Fatalf("case %d err=%v want ErrCodexOption", i, err)
		}
	}
	if err := launchFixture().Options.Validate(); err != nil {
		t.Fatalf("valid options refused: %v", err)
	}
}

func TestCodexRendezvousShape(t *testing.T) {
	dir := "/tmp"
	if runtime.GOOS == "darwin" {
		dir = "/private/tmp"
	}
	root := ownedRoot(t)
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	endpoint := filepath.Join(canonical, CodexEndpointFile)
	want := fmt.Sprintf("%s/codex-daemon-%d/%x", dir, os.Getuid(), sha256.Sum256([]byte(endpoint)))
	for _, parent := range []string{canonical, root, alias} {
		if got := codexRendezvous(filepath.Join(parent, CodexEndpointFile)); got != want {
			t.Fatalf("rendezvous for parent %q: got %q, want %q", parent, got, want)
		}
	}
}

func TestCodexEndpointOwnershipRefusal(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	endpoint := filepath.Join(root, CodexEndpointFile)
	expected := fixtureRendezvous(base)(endpoint)
	target := expected
	listener := fakeEndpoint(t, endpoint, target)
	defer func() { _ = listener.Close() }()

	info, err := validateCodexEndpoint(root, endpoint, expected)
	if err != nil || info == nil {
		t.Fatalf("valid endpoint err=%v", err)
	}

	if _, err := validateCodexEndpoint(root, endpoint, expected+"x"); !errors.Is(err, ErrCodexEndpoint) {
		t.Fatalf("wrong target err=%v", err)
	}
	if _, err := validateCodexEndpoint(filepath.Dir(root), endpoint, expected); !errors.Is(err, ErrCodexEndpoint) {
		t.Fatalf("foreign root err=%v", err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateCodexEndpoint(root, endpoint, expected); !errors.Is(err, ErrCodexEndpoint) {
		t.Fatalf("loose mode err=%v", err)
	}
	_ = os.Chmod(target, 0o600)

	// Cleanup is pinned to the inode it validated: a replacement survives.
	if err := os.Remove(endpoint); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "replacement")
	second, err := net.ListenUnix("unix", &net.UnixAddr{Name: other, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	second.SetUnlinkOnClose(false)
	defer func() { _ = os.Remove(other) }()
	defer func() { _ = second.Close() }()
	if err := os.Symlink(other, endpoint); err != nil {
		t.Fatal(err)
	}
	removeIfSame(endpoint, info)
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatalf("replacement endpoint was removed: %v", err)
	}
}

func exitErrorFor(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("could not build exit error: %v", err)
	}
	return exitErr
}

func TestCodexNormalServerBeforeTUI(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	f := newFakeStart()
	rt, events := testRuntime(f, base)
	endpoint := filepath.Join(root, CodexEndpointFile)
	f.onStart = func(name string, p *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
		}
		autoRelease(p, events, 0)
	}

	done := make(chan CodexResult, 1)
	go func() {
		res, err := runCodex(root, launchFixture(), rt)
		if err != nil {
			t.Errorf("runCodex: %v", err)
		}
		done <- res
	}()
	receipt := waitReceipt(t, root)
	tui := f.proc(t, "tui")
	if receipt.ChildPID != tui.pid || receipt.Terminal != testTerminal || !ValidIdentity(receipt.Identity) {
		t.Fatalf("receipt %+v want TUI pid %d", receipt, tui.pid)
	}
	accepted, err := Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("exact request accepted=%v err=%v", accepted, err)
	}
	var res CodexResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not settle")
	}
	if res.Status != CodexNormal || res.Code != 0 || res.ServerCode != 0 || res.TUICode != 0 || !res.Requested {
		t.Fatalf("result %+v", res)
	}
	if got := tui.signalTypes(); len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("TUI signals %v want one SIGTERM", got)
	}
	if got := f.proc(t, "server").signalTypes(); len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("server signals %v want one SIGTERM", got)
	}
	seen := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		select {
		case event := <-events:
			seen = append(seen, event)
		case <-time.After(2 * time.Second):
			t.Fatalf("missing shutdown event, saw %v", seen)
		}
	}
	if len(seen) != 2 || seen[0] != "server-signal" || seen[1] != "tui-signal" {
		t.Fatalf("shutdown events %v want server-signal before tui-signal", seen)
	}
	if _, err := os.Lstat(filepath.Join(root, SocketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request socket not cleaned: %v", err)
	}
	if _, err := ReadReceipt(context.Background(), root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("receipt not cleaned: %v", err)
	}
}

func TestCodexDuplicateAndMismatchRefused(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	f := newFakeStart()
	rt, events := testRuntime(f, base)
	endpoint := filepath.Join(root, CodexEndpointFile)
	f.onStart = func(name string, p *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
		}
		// Keep the socket alive through the duplicate request.
		autoRelease(p, events, 250*time.Millisecond)
	}
	done := make(chan CodexResult, 1)
	go func() {
		res, _ := runCodex(root, launchFixture(), rt)
		done <- res
	}()
	receipt := waitReceipt(t, root)
	bad := receipt.Identity
	bad.Nonce = "ffffffffffffffffffffffffffffffff"
	if accepted, err := Send(context.Background(), root, bad); accepted || !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatch accepted=%v err=%v", accepted, err)
	}
	if accepted, err := Send(context.Background(), root, receipt.Identity); err != nil || !accepted {
		t.Fatalf("exact request accepted=%v err=%v", accepted, err)
	}
	if accepted, err := Send(context.Background(), root, receipt.Identity); accepted || !errors.Is(err, ErrClosed) {
		t.Fatalf("duplicate accepted=%v err=%v", accepted, err)
	}
	select {
	case res := <-done:
		if res.Status != CodexNormal || !res.Requested {
			t.Fatalf("result %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not settle")
	}
	if got := f.proc(t, "server").signalTypes(); len(got) != 1 {
		t.Fatalf("server signaled %d times, want one", len(got))
	}
}

func TestCodexAbnormalNoReadyAndIndependentExit(t *testing.T) {
	t.Run("server abnormal before ready", func(t *testing.T) {
		root := ownedRoot(t)
		t.Setenv("HC_TERMINAL_ID", testTerminal)
		f := newFakeStart()
		f.exitErr["server"] = exitErrorFor(t, 9)
		f.onStart = func(_ string, p *fakeProc) { close(p.release) }
		rt, _ := testRuntime(f, fixtureBase(t))
		_, err := runCodex(root, launchFixture(), rt)
		var typed *codexExitError
		if !errors.As(err, &typed) || typed.status != CodexAbnormal || typed.code != 9 {
			t.Fatalf("err=%v typed=%+v", err, typed)
		}
		if f.callCount() != 1 {
			t.Fatalf("started %d children after an abnormal server, want one", f.callCount())
		}
	})

	t.Run("no ready endpoint", func(t *testing.T) {
		root := ownedRoot(t)
		t.Setenv("HC_TERMINAL_ID", testTerminal)
		f := newFakeStart()
		rt, events := testRuntime(f, fixtureBase(t))
		rt.readyTimeout = 120 * time.Millisecond
		// A live server that never creates an endpoint: rollback must reap it
		// with one cooperative signal and start no TUI.
		f.onStart = func(name string, p *fakeProc) {
			go func() {
				<-p.signaled
				events <- "server-signal"
				close(p.release)
			}()
		}
		res, err := runCodex(root, launchFixture(), rt)
		if !errors.Is(err, ErrCodexEndpoint) || res.Status != CodexNoReady {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if f.callCount() != 1 || len(f.proc(t, "server").signalTypes()) != 1 {
			t.Fatalf("calls=%d signals=%v", f.callCount(), f.proc(t, "server").signalTypes())
		}
	})

	t.Run("independent TUI exit", func(t *testing.T) {
		root := ownedRoot(t)
		base := fixtureBase(t)
		t.Setenv("HC_TERMINAL_ID", testTerminal)
		f := newFakeStart()
		rt, events := testRuntime(f, base)
		endpoint := filepath.Join(root, CodexEndpointFile)
		f.onStart = func(name string, p *fakeProc) {
			if name == "server" {
				fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
			}
			autoRelease(p, events, 0)
		}
		done := make(chan CodexResult, 1)
		go func() {
			res, _ := runCodex(root, launchFixture(), rt)
			done <- res
		}()
		waitReceipt(t, root)
		f.proc(t, "tui").exitErr = exitErrorFor(t, 7)
		close(f.proc(t, "tui").release)
		select {
		case res := <-done:
			if res.Status != CodexIndependent || res.Code != 7 || res.TUICode != 7 || res.Requested {
				t.Fatalf("result %+v", res)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("owner did not settle")
		}
		if got := f.proc(t, "server").signalTypes(); len(got) != 1 {
			t.Fatalf("server signaled %d times, want one", len(got))
		}
	})
}

// TestCodexDoesNotCloseAnIdleWorkerBeforeRequest is the byte-for-byte
// user-visible lifetime contract from the independent reproduction. A healthy
// idle worker is neither signalled nor settled before a real close request.
func TestCodexDoesNotCloseAnIdleWorkerBeforeRequest(t *testing.T) {
	root := ownedRoot(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	start := newFakeStart()
	runtime, events := testRuntime(start, fixtureBase(t))
	runtime.closeTimeout = 50 * time.Millisecond
	endpoint := filepath.Join(root, CodexEndpointFile)
	start.onStart = func(name string, proc *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, runtime.rendezvous(endpoint))
		}
		autoRelease(proc, events, 0)
	}
	results := make(chan CodexResult, 1)
	go func() {
		result, err := runCodex(root, launchFixture(), runtime)
		if err != nil {
			t.Error(err)
		}
		results <- result
	}()
	receipt := waitReceipt(t, root)
	select {
	case signal := <-events:
		t.Fatalf("healthy idle worker was signaled before any close request: %s", signal)
	case result := <-results:
		t.Fatalf("healthy idle worker exited before any close request: %+v", result)
	case <-time.After(3 * runtime.closeTimeout):
	}
	if accepted, err := Send(context.Background(), root, receipt.Identity); err != nil || !accepted {
		t.Fatalf("request after idle accepted=%v, error=%v", accepted, err)
	}
	select {
	case result := <-results:
		if result.Status != CodexNormal || result.Code != 0 || !result.Requested {
			t.Fatalf("close result: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owned close did not settle")
	}
}

// TestCodexDelayedCallbackKeepsTUIWaiting proves the asymmetric ordering: a
// server whose SessionEnd callback outlasts the old close deadline still exits
// before its TUI is signalled, and no hard fallback happens on ordinary close.
func TestCodexDelayedCallbackKeepsTUIWaiting(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	f := newFakeStart()
	rt, events := testRuntime(f, base)
	rt.closeTimeout = 50 * time.Millisecond
	endpoint := filepath.Join(root, CodexEndpointFile)
	f.onStart = func(name string, p *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
			// Well past the controller-side observation bound.
			autoRelease(p, events, 300*time.Millisecond)
			return
		}
		autoRelease(p, events, 0)
	}
	results := make(chan CodexResult, 1)
	go func() {
		result, err := runCodex(root, launchFixture(), rt)
		if err != nil {
			t.Error(err)
		}
		results <- result
	}()
	receipt := waitReceipt(t, root)
	select {
	case signal := <-events:
		t.Fatalf("early signal before any request: %s", signal)
	case result := <-results:
		t.Fatalf("launch settled before any request: %+v", result)
	case <-time.After(3 * rt.closeTimeout):
	}
	if accepted, err := Send(context.Background(), root, receipt.Identity); err != nil || !accepted {
		t.Fatalf("request accepted=%v err=%v", accepted, err)
	}
	for i, want := range []string{"server-signal", "tui-signal"} {
		select {
		case event := <-events:
			if event != want {
				t.Fatalf("event %d = %q, want %q (no TUI signal before the server exited)", i, event, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("missing %q event", want)
		}
	}
	select {
	case result := <-results:
		if result.Status != CodexNormal || result.Code != 0 || !result.Requested || result.ServerCode != 0 {
			t.Fatalf("result %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("owner did not settle after the delayed callback")
	}
}

// TestCodexUnrequestedServerZeroIsNotCloseProof pins the ownership boundary:
// a server that departs on its own with a zero status never counts as an
// accepted cooperative close, even though its TUI is still retired and reaped.
func TestCodexUnrequestedServerZeroIsNotCloseProof(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	f := newFakeStart()
	rt, events := testRuntime(f, base)
	endpoint := filepath.Join(root, CodexEndpointFile)
	f.onStart = func(name string, p *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
			go func() {
				time.Sleep(30 * time.Millisecond)
				events <- "server-exit"
				close(p.release)
			}()
			return
		}
		autoRelease(p, events, 0)
	}
	res, err := runCodex(root, launchFixture(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == CodexNormal || res.Requested || res.ServerCode != 0 || res.TUICode != 0 {
		t.Fatalf("unrequested zero exit was treated as an accepted close: %+v", res)
	}
	if got := f.proc(t, "tui").signalTypes(); len(got) != 1 || got[0] != syscall.SIGTERM {
		t.Fatalf("TUI signals %v want one SIGTERM", got)
	}
	if got := f.proc(t, "server").signalTypes(); len(got) != 0 {
		t.Fatalf("server was signaled without a request: %v", got)
	}
}

func TestCodexStartupRollbackKeepsReplacementEndpoint(t *testing.T) {
	root := ownedRoot(t)
	base := fixtureBase(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	f := newFakeStart()
	rt, events := testRuntime(f, base)
	endpoint := filepath.Join(root, CodexEndpointFile)
	replacement := filepath.Join(base, "replacement-socket")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: replacement, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	defer func() { _ = os.Remove(replacement) }()
	defer func() { _ = listener.Close() }()

	f.onStart = func(name string, p *fakeProc) {
		if name == "server" {
			fakeEndpoint(t, endpoint, rt.rendezvous(endpoint))
		} else {
			// A foreign actor swaps the endpoint after this launch validated
			// its own symlink. Cleanup must not follow that replacement.
			if err := os.Remove(endpoint); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(replacement, endpoint); err != nil {
				t.Error(err)
			}
		}
		autoRelease(p, events, 0)
	}
	done := make(chan CodexResult, 1)
	go func() {
		res, _ := runCodex(root, launchFixture(), rt)
		done <- res
	}()
	receipt := waitReceipt(t, root)
	if _, err := Send(context.Background(), root, receipt.Identity); err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-done:
		if res.Status != CodexNormal {
			t.Fatalf("result %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not settle")
	}
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatalf("replacement endpoint was cleaned: %v", err)
	}
}
