package hcbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// SOH-560: the opt-in ai-jail PTY proxy between the managed supervisor and
// the assistant. These tests drive the real backend.Start against the fake
// Core and assert the terminal.run request token by token.

const jailCapabilitiesOK = `{"version":"3.6.0","schema_version":1,"request_kinds":["private_host","host","env","secret","agent_state","map"]}`

// skipUnlessDarwinJail gates the path-specific proofs to native macOS, the
// only admitted platform. TestStartWorkerJailRefusesUnsupportedModeBeforeTer
// minal keeps a platform-independent fail-closed proof.
func skipUnlessDarwinJail(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail is admitted on native macOS only")
	}
}

// stubJailCapabilities replaces the probe for one test and counts its calls
// with the executable it was asked about.
func stubJailCapabilities(t *testing.T, answer func() ([]byte, error)) (*int, *string) {
	t.Helper()
	original := runJailCapabilities
	calls, exe := 0, ""
	runJailCapabilities = func(ctx context.Context, looked string) ([]byte, error) {
		calls++
		exe = looked
		return answer()
	}
	t.Cleanup(func() { runJailCapabilities = original })
	return &calls, &exe
}

// jailFixture is a managed Claude launch whose worktree carries a .git
// directory, with private session and report directories beside it. Each
// test builds its own startEnv on top.
type jailFixture struct {
	binDir, worktree, gitDir, session, report, aiJail, claude string
}

func newJailFixture(t *testing.T) jailFixture {
	t.Helper()
	// The jail grants physical coordinates, so the fixture speaks them
	// too (on macOS t.TempDir sits under the /var -> /private/var alias).
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := jailFixture{
		binDir:   filepath.Join(base, "bin"),
		worktree: filepath.Join(base, "worktree"),
		gitDir:   filepath.Join(base, "worktree", ".git"),
		session:  filepath.Join(base, "session"),
		report:   filepath.Join(base, "report"),
	}
	for _, dir := range []string{f.binDir, f.worktree, f.gitDir, f.session, f.report} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.claude = installJailExecutable(t, f.binDir, "claude")
	f.aiJail = installJailExecutable(t, f.binDir, "ai-jail")
	return f
}

// installJailExecutable places a fake CLI as a fixture-local hard link (a
// copy where links fail) of the Go test binary. The shared fakecli shim is
// a symlink, and the jail canonicalizes every grant: a jail fixture must
// resolve to a file inside the fixture. On Windows the name fakecli
// installed is already fixture-local — a hard link (or copy) of its
// disposable prepared image — and a link to the running test image can
// never be unlinked while the image is mapped, so the installed file stays.
func installJailExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	target, err := fakecli.Install(t, dir, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return target
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(exe, target); err != nil {
		data, readErr := os.ReadFile(exe)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err := os.WriteFile(target, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return target
}

const (
	jailProbeAnswer = "jail-test-answer"
	jailProbeHold   = "jail-test-hold"
	jailHoldArg     = "__soho_jail_hold_stdout"
)

// jailReexecRole routes the two fixture-local executable names before fakecli.
// Both accept the real capability query; the hold fixture can also start its
// own child to keep the inherited stdout pipe open.
func jailReexecRole() {
	name := filepath.Base(os.Args[0])
	if name == jailProbeHold && len(os.Args) == 2 && os.Args[1] == jailHoldArg {
		time.Sleep(5 * time.Second)
		os.Exit(0)
	}
	if len(os.Args) != 3 || os.Args[1] != "capabilities" || os.Args[2] != "--json" {
		return
	}
	switch name {
	case jailProbeAnswer:
		_, _ = os.Stdout.WriteString(jailCapabilitiesOK)
		os.Exit(0)
	case jailProbeHold:
		child := exec.Command(os.Args[0], jailHoldArg)
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(4)
		}
		os.Exit(0)
	}
}

// linkedTree lays out a linked-worktree pointer at worktree/.git pointing
// at adminDir whose commondir resolves to commonGit, with a commondir
// file body override and an optional pointer padding after the first line.
func linkedTree(t *testing.T, worktree, adminDir, commonGit string) {
	t.Helper()
	for _, dir := range []string{adminDir, filepath.Join(commonGit, "objects")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(adminDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+adminDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdirAll(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// readyEnv is the fake Core answering the first readiness poll, with only
// the fixture's bin directory on PATH and a spaced terminal identity value
// so any leak into argv is visible.
func (f jailFixture) readyEnv(t *testing.T) (platform.Env, *fakeRPCConn) {
	t.Helper()
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"claude-code"}}`},
	})
	env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
	env["TERM_PROGRAM"] = "soho term"
	env["TERM_PROGRAM_VERSION"] = "9.9"
	return env, conn
}

func jailStart(f jailFixture) transport.Start {
	return transport.Start{
		Name: "w7", Kind: "claude", Timeout: "3000",
		Cwd:  f.worktree,
		Args: []string{"--model", "provider/model"},
		WorkerExit: &transport.WorkerExitLaunch{
			Root: "/tmp/wx-0123456789abcdef",
		},
		WorkerJail: &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: f.report},
	}
}

func jailRunTokens(t *testing.T, conn *fakeRPCConn) []string {
	t.Helper()
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, ok := params["argv"].([]any)
	if !ok {
		t.Fatalf("argv %v", params["argv"])
	}
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	return tokens
}

func TestStartWorkerJailWrapsManagedClaudeChain(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	calls, probedExe := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	start := jailStart(f)
	start.LoginShell = "/bin/sh"
	start.EnvDrop = []string{"HOME"}
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	if *calls != 1 || *probedExe != f.aiJail {
		t.Fatalf("capabilities probe calls=%d exe=%q", *calls, *probedExe)
	}
	tokens := jailRunTokens(t, conn)
	if len(tokens) < 14 || !reflect.DeepEqual(tokens[:4], []string{"/bin/sh", "-l", "-c", `exec "$0" "$@"`}) {
		t.Fatalf("login shell prefix wrong: %q", tokens)
	}
	if tokens[5] != platform.WorkerEnvExecMode || tokens[6] != "HOME" || tokens[7] != "--" || tokens[9] != workerexit.Mode {
		t.Fatalf("env filter or supervisor marker out of order: %q", tokens)
	}
	wantPrefix := []string{workerexit.Mode, "--root", "/tmp/wx-0123456789abcdef", "--", f.aiJail}
	if !reflect.DeepEqual(tokens[9:14], wantPrefix) {
		t.Fatalf("supervisor wraps something other than the jail: %q", tokens[9:14])
	}
	wantJail := append([]string{}, jailFixedFlags...)
	wantJail = append(wantJail, "--map", f.binDir, "--map", f.gitDir)
	wantJail = append(wantJail, "--rw-map", f.worktree, "--rw-map", f.session, "--rw-map", f.report)
	wantJail = append(wantJail, "--env", "TERM_PROGRAM", "--env", "TERM_PROGRAM_VERSION", "--env", "CLAUDE_CONFIG_DIR")
	wantJail = append(wantJail, "--", f.claude, "--model", "provider/model")
	if !reflect.DeepEqual(tokens[14:], wantJail) {
		t.Fatalf("jail argv wrong:\n got %q\nwant %q", tokens[14:], wantJail)
	}
	for _, token := range tokens {
		if token == "soho term" || token == "9.9" || strings.HasPrefix(token, "--env=") {
			t.Fatalf("environment value reached argv: %q", tokens)
		}
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	childEnv, _ := params["env"].(map[string]any)
	if childEnv["CLAUDE_CONFIG_DIR"] != f.session || childEnv["SOHO_TRANSPORT"] != "hc" {
		t.Fatalf("child env: %v", childEnv)
	}
	if got, _ := params["cwd"].(string); got != f.worktree {
		t.Fatalf("jailed launch runs with a cwd other than the mapped one: %q want %q", got, f.worktree)
	}
	for _, marker := range []string{"HC_TERMINAL_SOCKET", "HC_SCOPE", "SOHO_REGISTRY_DIR"} {
		if _, present := childEnv[marker]; present {
			t.Fatalf("control marker env invented by the jail path: %v", childEnv)
		}
	}
}

func TestStartWorkerJailAbsentKeepsOldPathWithoutAiJail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "claude only")
	exePath := installFakeAgentExecutable(t, dir, "claude")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"claude-code"}}`},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		// The fixture's fake is <name>.exe: pin PATHEXT to the extension
		// the lookup must try, independent of the inherited value's case.
		env["PATHEXT"] = ".exe"
	}
	calls, _ := stubJailCapabilities(t, func() ([]byte, error) { return nil, errors.New("must not probe") })
	b := newBackend(env, conn)
	cwd := t.TempDir()
	start := transport.Start{Name: "w7", Kind: "claude", Timeout: "3000", Cwd: cwd, Args: []string{"--model", "m"}}
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("launch without ai-jail failed: %+v", rep)
	}
	if *calls != 0 {
		t.Fatalf("nil spec consulted capabilities %d times", *calls)
	}
	tokens := jailRunTokens(t, conn)
	if !reflect.DeepEqual(tokens, []string{exePath, "--model", "m"}) {
		t.Fatalf("old launch path drifted: %q", tokens)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if envObj, _ := params["env"].(map[string]any); envObj["CLAUDE_CONFIG_DIR"] != nil {
		t.Fatalf("nil spec set the session env: %v", envObj)
	}
	if got, _ := params["cwd"].(string); got != cwd {
		t.Fatalf("opt-out path rewrote the caller cwd: %q want %q", got, cwd)
	}
	// A registry handed to a spec-free launch changes nothing either: the
	// plain path never resolves, probes or runs ai-jail.
	env2, conn2, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"claude-code"}}`},
	})
	env2["PATH"] = dir + string(filepath.ListSeparator) + env2["PATH"]
	if runtime.GOOS == "windows" {
		env2["PATHEXT"] = ".exe"
	}
	startWithRegistry := start
	startWithRegistry.RegistryDir = cwd
	rep2 := newBackend(env2, conn2).Start(context.Background(), startWithRegistry, transport.Call{})
	if rep2.Err != nil || !rep2.Valid {
		t.Fatalf("registry without a spec failed the plain launch: %+v", rep2)
	}
	if *calls != 0 {
		t.Fatalf("registry without a spec consulted capabilities %d times", *calls)
	}
	if tokens2 := jailRunTokens(t, conn2); !reflect.DeepEqual(tokens2, []string{exePath, "--model", "m"}) {
		t.Fatalf("registry without a spec drifted the plain launch: %q", tokens2)
	}
}

// The jail canonicalizes grants, but the launched program keeps the
// launcher path: host evidence t170q/t170s failed executing the versioned
// final binary by its basename while the same release through a symlink
// named claude reached idle (t170t/t170v, including both directories
// mapped read-only). So the symlink keeps its name after "--", the target
// is validated canonically, and launcher and target directories are both
// granted read-only when distinct.
func TestStartWorkerJailKeepsLauncherNameAndMapsBothDirs(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	versioned := filepath.Join(base, "versions", "2.1.334")
	mkdirAll(t, versioned)
	realBin := filepath.Join(versioned, "claude")
	if err := os.Rename(f.claude, realBin); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realBin, f.claude); err != nil {
		t.Fatal(err)
	}
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), jailStart(f), transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	joined := strings.Join(tokens, "\x00")
	for _, want := range []string{"--map\x00" + f.binDir, "--map\x00" + versioned, "--rw-map\x00" + f.worktree} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing grant %q in %q", want, joined)
		}
	}
	launcher := -1
	for i, token := range tokens {
		if token == "--" && i > 13 {
			launcher = i + 1
		}
	}
	if launcher < 0 || launcher >= len(tokens) {
		t.Fatalf("no program after the jail separator: %q", tokens)
	}
	if tokens[launcher] != f.claude {
		t.Fatalf("jail launched the resolved binary instead of the launcher: %q want %q", tokens[launcher], f.claude)
	}
	if got := filepath.Base(tokens[launcher]); got != "claude" {
		t.Fatalf("launcher basename lost: %q", got)
	}
	if !reflect.DeepEqual(tokens[launcher+1:], []string{"--model", "provider/model"}) {
		t.Fatalf("assistant args drifted: %q", tokens[launcher+1:])
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if got, _ := params["cwd"].(string); got != f.worktree {
		t.Fatalf("jailed launch runs with a cwd other than the mapped one: %q want %q", got, f.worktree)
	}
}

func TestStartWorkerJailRefusesUnsupportedModeBeforeTerminal(t *testing.T) {
	f := newJailFixture(t)
	calls, _ := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	t.Run("plain opt-in without a supervisor is unsupported on every platform", func(t *testing.T) {
		env, conn, _ := startEnv(t, nil)
		env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
		b := newBackend(env, conn)
		start := jailStart(f)
		start.WorkerExit = nil
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported || rep.Err.Message != "worker jail is unsupported for this launch" {
			t.Fatalf("rep: %+v", rep)
		}
		if conn.getConnectCount() != 0 || *calls != 0 {
			t.Fatalf("refusal reached terminal.run or probed: connects=%d probeCalls=%d", conn.getConnectCount(), *calls)
		}
	})
	if runtime.GOOS != "darwin" {
		return
	}
	cases := []struct {
		name string
		mut  func(*transport.Start)
	}{
		{"non-claude kind", func(s *transport.Start) { s.Kind = "grok" }},
		{"adapter supervisor", func(s *transport.Start) { s.Kind = "codex"; s.WorkerExit.Adapter = workerexit.CodexAdapter }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, conn, _ := startEnv(t, nil)
			env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
			b := newBackend(env, conn)
			start := jailStart(f)
			tc.mut(&start)
			rep := b.Start(context.Background(), start, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported || rep.Err.Message != "worker jail is unsupported for this launch" {
				t.Fatalf("rep: %+v", rep)
			}
			if conn.getConnectCount() != 0 || *calls != 0 {
				t.Fatalf("unsupported mode reached terminal.run or probed: connects=%d probeCalls=%d", conn.getConnectCount(), *calls)
			}
		})
	}
}

func TestStartWorkerJailRefusesUnavailableToolBeforeTerminal(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	t.Run("executable missing", func(t *testing.T) {
		env, conn, _ := startEnv(t, nil)
		env["PATH"] = filepath.Join(t.TempDir(), "empty") + string(filepath.ListSeparator) + env["PATH"]
		calls, _ := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), jailStart(f), transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable || rep.Err.Message != "worker jail executable is unavailable" {
			t.Fatalf("rep: %+v", rep)
		}
		if *calls != 0 || conn.getConnectCount() != 0 {
			t.Fatal("missing executable still probed or reached terminal.run")
		}
	})
	badDocs := map[string]string{
		"probe error":         "",
		"broken json":         "{",
		"schema too new":      `{"version":"4.0.0","schema_version":2,"request_kinds":["map","env"]}`,
		"release too old":     `{"version":"2.9.9","schema_version":1,"request_kinds":["map","env"]}`,
		"map kind missing":    `{"version":"3.6.0","schema_version":1,"request_kinds":["env","host"]}`,
		"env kind missing":    `{"version":"3.6.0","schema_version":1,"request_kinds":["map","host"]}`,
		"version unparseable": `{"version":"nightly","schema_version":1,"request_kinds":["map","env"]}`,
	}
	for name, doc := range badDocs {
		t.Run(name, func(t *testing.T) {
			env, conn, _ := startEnv(t, nil)
			env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
			stubJailCapabilities(t, func() ([]byte, error) {
				if doc == "" {
					return nil, errors.New("probe failed")
				}
				return []byte(doc), nil
			})
			b := newBackend(env, conn)
			rep := b.Start(context.Background(), jailStart(f), transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable || rep.Err.Message != "worker jail is unavailable" {
				t.Fatalf("rep: %+v", rep)
			}
			if conn.getConnectCount() != 0 {
				t.Fatal("unaccepted capabilities reached terminal.run")
			}
		})
	}
}

func TestStartWorkerJailRefusesInvalidLaunchBeforeTerminal(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	// A ':' cannot travel as a bare mapping: ai-jail separates mapping
	// source from destination with it.
	colonSession := filepath.Join(base, "s:ession")
	mkdirAll(t, colonSession)
	// Symlinked ancestors resolve deliberately: dangling or file-valued
	// links have no directory to grant.
	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(base, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	aFile := filepath.Join(base, "afile")
	if err := os.WriteFile(aFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(base, "file-link")
	if err := os.Symlink(aFile, fileLink); err != nil {
		t.Fatal(err)
	}
	// Two writable roots that nest erase the worktree/report boundary —
	// including a child name that merely starts with two dots.
	nestedReport := filepath.Join(f.worktree, ".cache")
	dotCacheReport := filepath.Join(f.worktree, "..cache")
	mkdirAll(t, nestedReport, dotCacheReport)
	// The registry may host the jail (report under it) but no writable
	// grant may swallow it.
	registryInWorktree := filepath.Join(f.worktree, ".soho-state")
	registryInSession := filepath.Join(f.session, "state")
	mkdirAll(t, registryInWorktree, registryInSession)
	// Invalid linked-worktree metadata shapes, each on its own tree.
	pointerWorktree := filepath.Join(base, "pointer-wt")
	mkdirAll(t, pointerWorktree)
	if err := os.WriteFile(filepath.Join(pointerWorktree, ".git"), []byte("gitdir: relative/path\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oversizedWorktree := filepath.Join(base, "oversized-wt")
	mkdirAll(t, oversizedWorktree)
	oversizedAdmin := filepath.Join(base, "main", ".git", "worktrees", "big")
	oversizedCommon := filepath.Join(base, "main", ".git")
	linkedTree(t, oversizedWorktree, oversizedAdmin, oversizedCommon)
	if err := os.WriteFile(filepath.Join(oversizedWorktree, ".git"),
		[]byte("gitdir: "+oversizedAdmin+"\n"+strings.Repeat("\n", 5000)), 0o644); err != nil {
		t.Fatal(err)
	}
	fifoWorktree := filepath.Join(base, "fifo-wt")
	mkdirAll(t, fifoWorktree)
	fifoAdmin := filepath.Join(base, "fifo-main", ".git", "worktrees", "wt1")
	fifoCommon := filepath.Join(base, "fifo-main", ".git")
	linkedTree(t, fifoWorktree, fifoAdmin, fifoCommon)
	fifoCommondir := filepath.Join(fifoAdmin, "commondir")
	if err := os.Remove(fifoCommondir); err != nil {
		t.Fatal(err)
	}
	makeFifo(t, fifoCommondir)
	symlinkCommondir := filepath.Join(base, "target-main", ".git", "worktrees", "wt1")
	symlinkWorktree := filepath.Join(base, "symlink-wt")
	mkdirAll(t, symlinkWorktree, symlinkCommondir)
	commonTarget := filepath.Join(base, "target-main", ".git", "COMMON")
	if err := os.WriteFile(commonTarget, []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(commonTarget, filepath.Join(symlinkCommondir, "commondir")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symlinkWorktree, ".git"), []byte("gitdir: "+symlinkCommondir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirCommondir := filepath.Join(base, "dir-main", ".git", "worktrees", "wt1")
	dirWorktree := filepath.Join(base, "dir-wt")
	mkdirAll(t, dirWorktree, filepath.Join(dirCommondir, "commondir"))
	if err := os.WriteFile(filepath.Join(dirWorktree, ".git"), []byte("gitdir: "+dirCommondir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideGit := filepath.Join(f.gitDir, "reports")
	mkdirAll(t, insideGit)
	// Brief-mount shapes below an otherwise legitimate registry. Every
	// case below also moves the report grant into the registry slot, so a
	// refusal can only come from the brief component or its overlap.
	jailRegistry := func(name string, withBriefs bool) string {
		root := filepath.Join(base, name)
		mkdirAll(t, filepath.Join(root, "reports", "w7"))
		if withBriefs {
			mkdirAll(t, filepath.Join(root, "briefs"))
		}
		return root
	}
	noBriefsRegistry := jailRegistry("no-briefs-registry", false)
	linkedBriefs := filepath.Join(base, "linked-briefs-registry")
	mkdirAll(t, filepath.Join(linkedBriefs, "reports", "w7"), filepath.Join(linkedBriefs, "inner-briefs"))
	if err := os.Symlink(filepath.Join(linkedBriefs, "inner-briefs"), filepath.Join(linkedBriefs, "briefs")); err != nil {
		t.Fatal(err)
	}
	fileBriefs := jailRegistry("file-briefs-registry", false)
	if err := os.WriteFile(filepath.Join(fileBriefs, "briefs"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	overlapRegistry := jailRegistry("overlap-registry", true)
	worktreeInBriefs := filepath.Join(overlapRegistry, "briefs", "wt")
	mkdirAll(t, filepath.Join(worktreeInBriefs, ".git"))
	cases := []struct {
		name string
		mut  func(*transport.Start)
	}{
		{"relative session", func(s *transport.Start) { s.WorkerJail.SessionDir = "session" }},
		{"unrooted session", func(s *transport.Start) { s.WorkerJail.SessionDir = "/x" }},
		{"unclean report", func(s *transport.Start) { s.WorkerJail.ReportDir = f.report + "/.." }},
		{"missing session", func(s *transport.Start) { s.WorkerJail.SessionDir = filepath.Join(base, "absent") }},
		{"mapping colon in session", func(s *transport.Start) { s.WorkerJail.SessionDir = colonSession }},
		{"dangling symlink ancestor", func(s *transport.Start) { s.WorkerJail.SessionDir = filepath.Join(dangling, "inner") }},
		{"symlinked ancestor is a file", func(s *transport.Start) { s.WorkerJail.SessionDir = filepath.Join(fileLink, "inner") }},
		{"report inside git metadata", func(s *transport.Start) { s.WorkerJail.ReportDir = insideGit }},
		{"session inside git metadata", func(s *transport.Start) { s.WorkerJail.SessionDir = insideGit }},
		{"report inside worktree", func(s *transport.Start) { s.WorkerJail.ReportDir = nestedReport }},
		{"report as two-dot child of worktree", func(s *transport.Start) { s.WorkerJail.ReportDir = dotCacheReport }},
		{"worktree swallows the registry", func(s *transport.Start) { s.RegistryDir = registryInWorktree }},
		{"session swallows the registry", func(s *transport.Start) { s.RegistryDir = registryInSession }},
		{"report equals the registry", func(s *transport.Start) { s.RegistryDir = f.report }},
		{"briefs missing below the registry", func(s *transport.Start) {
			s.RegistryDir = noBriefsRegistry
			s.WorkerJail.ReportDir = filepath.Join(noBriefsRegistry, "reports", "w7")
		}},
		{"briefs symlink resolves inside the registry", func(s *transport.Start) {
			s.RegistryDir = linkedBriefs
			s.WorkerJail.ReportDir = filepath.Join(linkedBriefs, "reports", "w7")
		}},
		{"briefs is a file", func(s *transport.Start) {
			s.RegistryDir = fileBriefs
			s.WorkerJail.ReportDir = filepath.Join(fileBriefs, "reports", "w7")
		}},
		{"worktree inside the brief mount", func(s *transport.Start) {
			s.Cwd = worktreeInBriefs
			s.RegistryDir = overlapRegistry
			s.WorkerJail.ReportDir = filepath.Join(overlapRegistry, "reports", "w7")
		}},
		{"pointer worktree", func(s *transport.Start) { s.Cwd = pointerWorktree }},
		{"oversized git pointer", func(s *transport.Start) { s.Cwd = oversizedWorktree }},
		{"commondir is not a regular file", func(s *transport.Start) { s.Cwd = fifoWorktree }},
		{"commondir is a symlink to a regular file", func(s *transport.Start) { s.Cwd = symlinkWorktree }},
		{"commondir is a directory", func(s *transport.Start) { s.Cwd = dirWorktree }},
		{"dropped forwarded name", func(s *transport.Start) { s.EnvDrop = []string{"TERM_PROGRAM"} }},
		{"dropped session name", func(s *transport.Start) { s.EnvDrop = []string{jailSessionEnvName} }},
		{"caller pre-empted the session env", func(s *transport.Start) {
			s.EnvOverrides = map[string]string{jailSessionEnvName: filepath.Join(base, "other")}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, conn, _ := startEnv(t, nil)
			env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
			stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
			b := newBackend(env, conn)
			start := jailStart(f)
			tc.mut(&start)
			rep := b.Start(context.Background(), start, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Err.Message != "worker jail launch is invalid" {
				t.Fatalf("rep: %+v", rep)
			}
			if conn.getConnectCount() != 0 {
				t.Fatal("invalid jail launch reached terminal.run")
			}
		})
	}
}

func TestStartWorkerJailLinkedWorktreeMapsPointerMetadata(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	commonGit := filepath.Join(base, "main", ".git")
	adminDir := filepath.Join(commonGit, "worktrees", "wt1")
	for _, dir := range []string{adminDir, filepath.Join(commonGit, "objects")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(base, "linked-wt")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+adminDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adminDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"claude-code"}}`},
	})
	env["PATH"] = f.binDir + string(filepath.ListSeparator) + env["PATH"]
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	b := newBackend(env, conn)
	start := jailStart(f)
	start.Cwd = linked
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	joined := strings.Join(jailRunTokens(t, conn), "\x00")
	for _, want := range []string{"--map\x00" + f.binDir, "--map\x00" + adminDir, "--map\x00" + commonGit, "--rw-map\x00" + linked} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing grant %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "--worktree") {
		t.Fatal("preset --worktree reached the jail argv")
	}
}

// The jail grants physical coordinates: a platform alias (even one standing
// above the registry) is resolved before the grant, and a report directory
// hosted inside the shared registry keeps both boundaries intact. The
// registry's briefs directory rides the same launch as a read-only mount
// and never as a writable one, while the registry root itself stays
// unmapped.
func TestStartWorkerJailGrantsCanonicalCoordinatesUnderRegistry(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	alias := filepath.Join(base, "session-alias")
	if err := os.Symlink(f.session, alias); err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(base, "registry")
	nestedReport := filepath.Join(registry, "reports", "w7")
	briefMount := filepath.Join(registry, "briefs")
	mkdirAll(t, registry, nestedReport, briefMount)
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	b := newBackend(env, conn)
	start := jailStart(f)
	start.RegistryDir = registry
	start.WorkerJail.SessionDir = alias
	start.WorkerJail.ReportDir = nestedReport
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	joined := strings.Join(jailRunTokens(t, conn), "\x00")
	for _, want := range []string{"--rw-map\x00" + f.worktree, "--rw-map\x00" + f.session, "--rw-map\x00" + nestedReport, "--map\x00" + briefMount} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing canonical grant %q in %q", want, joined)
		}
	}
	// The brief mount is read-only and the registry root stays outside the
	// mapping: neither may appear after a --rw-map, and the registry itself
	// travels as neither kind of grant.
	for _, banned := range []string{"--rw-map\x00" + briefMount + "\x00", "--map\x00" + registry + "\x00", "--rw-map\x00" + registry + "\x00"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("banned grant %q in %q", banned, joined)
		}
	}
	if strings.Contains(joined, "session-alias") {
		t.Fatalf("alias path reached the jail argv: %q", joined)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	childEnv, _ := params["env"].(map[string]any)
	if childEnv["CLAUDE_CONFIG_DIR"] != f.session || childEnv["SOHO_REGISTRY_DIR"] != registry {
		t.Fatalf("child env: %v", childEnv)
	}
}

// A platform alias standing above the registry is accepted: the caller may
// hand a /tmp-style linked path as the registry, and every derived grant —
// the report leaf and the read-only brief mount — still travels in
// canonical coordinates with no alias token in the jail argv.
func TestStartWorkerJailAcceptsRegistryAliasAboveGrants(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	registry := filepath.Join(base, "registry")
	nestedReport := filepath.Join(registry, "reports", "w7")
	mkdirAll(t, registry, nestedReport, filepath.Join(registry, "briefs"))
	registryAlias := filepath.Join(base, "registry-alias")
	if err := os.Symlink(registry, registryAlias); err != nil {
		t.Fatal(err)
	}
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	b := newBackend(env, conn)
	start := jailStart(f)
	start.RegistryDir = registryAlias
	start.WorkerJail.ReportDir = filepath.Join(registryAlias, "reports", "w7")
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("aliased registry refused: %+v", rep)
	}
	joined := strings.Join(jailRunTokens(t, conn), "\x00")
	for _, want := range []string{"--rw-map\x00" + nestedReport, "--map\x00" + filepath.Join(registry, "briefs")} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing canonical grant %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "registry-alias") {
		t.Fatalf("alias path reached the jail argv: %q", joined)
	}
}

// grantReaches reports whether grant names target exactly or contains it as
// a strict path ancestor, compared by whole components: "/a/b" reaches
// "/a/b" and "/a/b/c" but never "/a/bc" or "/a".
func grantReaches(grant, target string) bool {
	if grant == target {
		return true
	}
	rel, err := filepath.Rel(grant, target)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// grantsOverlap reports whether a grant reaches a protected path or sits
// inside it: a grant on a child of verify/ or of another agent's report
// exposes that evidence as much as a grant on the directory itself (review
// F2 of SOH-560 part 1).
func grantsOverlap(grant, protected string) bool {
	return grantReaches(grant, protected) || grantReaches(protected, grant)
}

// jailGrant is one --map or --rw-map grant of the jailed argv.
type jailGrant struct {
	rw   bool
	path string
}

func (g jailGrant) flag() string {
	if g.rw {
		return "--rw-map"
	}
	return "--map"
}

// jailArgvGrants extracts the grants of the real launch argv, in order:
// every --map and --rw-map flag between the jail program and the "--"
// separator that precedes the assistant. The assistant's own arguments are
// never scanned for grant flags.
func jailArgvGrants(t *testing.T, tokens []string, jailProgram string) []jailGrant {
	t.Helper()
	start := -1
	for i, token := range tokens {
		if token == jailProgram {
			start = i + 1
			break
		}
	}
	if start < 0 {
		t.Fatalf("jail program %q absent from the launch argv: %q", jailProgram, tokens)
	}
	var grants []jailGrant
	for i := start; i+1 < len(tokens); i++ {
		switch tokens[i] {
		case "--map":
			grants = append(grants, jailGrant{path: tokens[i+1]})
			i++
		case "--rw-map":
			grants = append(grants, jailGrant{rw: true, path: tokens[i+1]})
			i++
		case "--":
			return grants
		}
	}
	t.Fatalf("no grant flags between the jail program and its separator: %q", tokens[start:])
	return grants
}

// The registry hosts neighbours no jailed worker may reach: the other
// agents' report directories, their flat report files, and the verification
// evidence and claim directory of `soho wait` (SOH-587). The launch argv
// must carry exactly one write grant under the registry — the worker's own
// report leaf — plus the read-only briefs mount, and nothing else below it:
// not the registry root, not the shared `reports` parent, not any sibling,
// in either grant kind.
func TestStartWorkerJailGrantsIsolateRegistryNeighbors(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	base := filepath.Dir(f.worktree)
	registry := filepath.Join(base, "registry")
	agentReport := filepath.Join(registry, "reports", "w7")
	otherAgentReport := filepath.Join(registry, "reports", "w8")
	otherFlatReport := filepath.Join(registry, "reports", "w8-20261206T083156.md")
	briefMount := filepath.Join(registry, "briefs")
	verifyDir := filepath.Join(registry, "verify")
	waitDir := filepath.Join(registry, "wait")
	reportsParent := filepath.Join(registry, "reports")
	mkdirAll(t, registry, agentReport, otherAgentReport, briefMount, verifyDir, waitDir)
	if err := os.WriteFile(otherFlatReport, []byte("neighbour report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, conn := f.readyEnv(t)
	b := newBackend(env, conn)
	start := jailStart(f)
	start.RegistryDir = registry
	start.WorkerJail.ReportDir = agentReport
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	grants := jailArgvGrants(t, tokens, f.aiJail)
	// 1. No grant of either kind reaches another agent's report, whether it
	// stands as a directory or as a flat file.
	for _, grant := range grants {
		for _, neighbour := range []string{otherAgentReport, otherFlatReport} {
			if grantsOverlap(grant.path, neighbour) {
				t.Fatalf("grant %s %q reaches the neighbour report %q", grant.flag(), grant.path, neighbour)
			}
		}
	}
	// 2. No grant reaches the verification evidence or its claim directory,
	// and neither the registry root nor the shared `reports` parent is
	// granted at all.
	for _, grant := range grants {
		for _, banned := range []string{verifyDir, waitDir} {
			if grantsOverlap(grant.path, banned) {
				t.Fatalf("grant %s %q reaches %q", grant.flag(), grant.path, banned)
			}
		}
		if grant.path == registry || grant.path == reportsParent {
			t.Fatalf("grant %s is the registry root or the shared reports parent: %q", grant.flag(), grant.path)
		}
	}
	// 3. The briefs mount travels only as a read-only map, and no writable
	// grant contains it.
	briefsMounted := false
	for _, grant := range grants {
		if grant.path == briefMount {
			if grant.rw {
				t.Fatalf("the briefs mount travels as a writable grant: %s %q", grant.flag(), grant.path)
			}
			briefsMounted = true
		}
		if grant.rw && grantsOverlap(grant.path, briefMount) {
			t.Fatalf("writable grant %q overlaps the briefs mount", grant.path)
		}
	}
	if !briefsMounted {
		t.Fatalf("the briefs mount is absent from the read-only mappings: %q", tokens)
	}
	// 4. The worker's own report leaf is the only writable grant under the
	// registry, and it is present.
	ownReportMounted := false
	for _, grant := range grants {
		if !grant.rw || !grantReaches(registry, grant.path) {
			continue
		}
		if grant.path != agentReport {
			t.Fatalf("writable grant %q under the registry is not the worker's report leaf", grant.path)
		}
		ownReportMounted = true
	}
	if !ownReportMounted {
		t.Fatalf("the worker's report leaf %q is absent from the writable mappings", agentReport)
	}
}

// The composed brief mount distinguishes the two call sites exactly like
// the report grant does: the read-only preflight admits a briefs directory
// the state-tree initialization has not created yet and creates nothing
// itself, while the final launch requires the directory to stand, because
// the child can only ever read its brief through a mount that exists. A
// symlink or a file at the briefs component refuses in both modes, without
// being followed or adopted, and the admitted launch carries the mount as a
// read-only mapping and never as a writable one.
func TestPreflightWorkerJailBriefMountPendingVersusLaunchRequired(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, _ := f.readyEnv(t)
	base := filepath.Dir(f.worktree)
	registry := filepath.Join(base, "registry")
	mkdirAll(t, registry)
	start := jailStart(f)
	start.RegistryDir = registry
	start.WorkerJail = &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: filepath.Join(registry, "reports", "w7")}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure != nil {
		t.Fatalf("preflight refused pending briefs: %+v", failure)
	}
	for _, dir := range []string{filepath.Join(registry, "briefs"), filepath.Join(registry, "reports")} {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the read-only preflight created %s: %v", dir, err)
		}
	}
	// Pending belongs to the preflight alone: with briefs still absent the
	// launch refuses without reaching the terminal.
	jailLaunchRefused := func(why string) {
		t.Helper()
		env2, conn2 := f.readyEnv(t)
		b := newBackend(env2, conn2)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Err.Message != "worker jail launch is invalid" {
			t.Fatalf("%s: rep: %+v", why, rep)
		}
		if conn2.getConnectCount() != 0 {
			t.Fatalf("%s: refused launch reached terminal.run", why)
		}
	}
	jailLaunchRefused("briefs directory absent at launch")
	// A symlink at the briefs component is refused in both modes, pointing
	// anywhere, and is never followed away or adopted.
	mkdirAll(t, filepath.Join(registry, "reports"))
	elsewhere := filepath.Join(base, "elsewhere-briefs")
	mkdirAll(t, elsewhere)
	if err := os.Symlink(elsewhere, filepath.Join(registry, "briefs")); err != nil {
		t.Fatal(err)
	}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("symlink at the briefs component: %+v", failure)
	}
	jailLaunchRefused("symlink at the briefs component")
	if info, err := os.Lstat(filepath.Join(registry, "briefs")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the briefs symlink was moved or adopted: %v %+v", err, info)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Fatalf("the read-only path wrote into the linked briefs tree: %v %v", entries, err)
	}
	if err := os.Remove(filepath.Join(registry, "briefs")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(registry, "briefs"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("file at the briefs component: %+v", failure)
	}
	if body, err := os.ReadFile(filepath.Join(registry, "briefs")); err != nil || string(body) != "x" {
		t.Fatalf("the preflight consumed the briefs file: %q err=%v", body, err)
	}
	// Once the directory genuinely stands, preflight and launch bind the
	// same admission, and the launch maps it read-only.
	if err := os.Remove(filepath.Join(registry, "briefs")); err != nil {
		t.Fatal(err)
	}
	mkdirAll(t, filepath.Join(registry, "briefs"))
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure != nil {
		t.Fatalf("preflight refused the standing briefs directory: %+v", failure)
	}
	env3, conn3 := f.readyEnv(t)
	b := newBackend(env3, conn3)
	if err := os.Mkdir(filepath.Join(registry, "reports", "w7"), 0o700); err != nil {
		t.Fatal(err)
	}
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("standing briefs launch refused: %+v", rep)
	}
	joined := strings.Join(jailRunTokens(t, conn3), "\x00")
	if !strings.Contains(joined, "--map\x00"+filepath.Join(registry, "briefs")) {
		t.Fatalf("briefs mount missing from the read-only mappings: %q", joined)
	}
	if strings.Contains(joined, "--rw-map\x00"+filepath.Join(registry, "briefs")) {
		t.Fatalf("the briefs mount added a write grant: %q", joined)
	}
}

// The same Go helper binary, two roles: an executable that answers the
// capability query normally must be accepted fast, while one that exits
// with a Go child still holding the stdout pipe must fail bounded by the
// WaitDelay drain, not by the child's life. (Measured in a standalone
// probe: without WaitDelay the held pipe blocked cmd.Run ~5.3s.)
func TestRunJailCapabilitiesProbeNormalAnswerVersusHeldPipe(t *testing.T) {
	skipUnlessDarwinJail(t)
	dir := t.TempDir()
	answer := installJailExecutable(t, dir, jailProbeAnswer)
	hold := installJailExecutable(t, dir, jailProbeHold)
	began := time.Now()
	raw, err := runJailCapabilities(context.Background(), answer)
	if err != nil || !jailCapabilitiesAccepted(raw) {
		t.Fatalf("answering fixture: raw=%q err=%v", raw, err)
	}
	if elapsed := time.Since(began); elapsed > 3*time.Second {
		t.Fatalf("answering fixture took %s", elapsed)
	}
	began = time.Now()
	raw, err = runJailCapabilities(context.Background(), hold)
	elapsed := time.Since(began)
	t.Logf("held-pipe probe returned after %s (err != nil expected)", elapsed)
	if err == nil || raw != nil {
		t.Fatalf("held-pipe probe: raw=%v err=%v", raw, err)
	}
	if elapsed < jailCapabilitiesWaitDelay {
		t.Fatalf("probe returned %s before the drain bound even applied", elapsed)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("probe lingered %s with the stdout pipe still held: the drain is not bounded", elapsed)
	}
}

// The public preflight seam is what the spawn CLI gate calls before it
// touches any worker state: it must answer the exact admission the launch
// applies, read-only, with the same fixed refusals.
func TestPreflightWorkerJailBindsTheLaunchAdmissionReadOnly(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	calls, probedExe := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, _ := f.readyEnv(t)
	base := filepath.Dir(f.worktree)
	registry := filepath.Join(base, "registry")
	mkdirAll(t, registry)
	pending := filepath.Join(registry, "reports", "w7")
	start := jailStart(f)
	start.RegistryDir = registry
	start.WorkerJail = &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: pending}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure != nil {
		t.Fatalf("preflight refused a pending report directory: %+v", failure)
	}
	if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preflight wrote the report directory it only admits: %v", err)
	}
	if *calls == 0 || *probedExe != f.aiJail {
		t.Fatalf("preflight probed %d times, exe=%q", *calls, *probedExe)
	}
	bare := start
	bare.WorkerJail = nil
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, bare); failure == nil ||
		failure.Kind != transport.FailureCommand || failure.Message != "worker jail launch is invalid" {
		t.Fatalf("spec-free preflight: %+v", failure)
	}
	nested := start
	nested.WorkerJail = &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: f.session}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, nested); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("report grant nesting the session: %+v", failure)
	}
	unsupported := start
	unsupported.Kind = "codex"
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, unsupported); failure == nil ||
		failure.Message != "worker jail is unsupported for this launch" {
		t.Fatalf("unsupported kind: %+v", failure)
	}
	mkdirAll(t, filepath.Dir(pending))
	if err := os.WriteFile(pending, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("file standing at the report path: %+v", failure)
	}
	if body, err := os.ReadFile(pending); err != nil || string(body) != "x" {
		t.Fatalf("preflight consumed the file at the report path: %q err=%v", body, err)
	}
	symlink := filepath.Join(base, "elsewhere")
	mkdirAll(t, symlink)
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symlink, pending); err != nil {
		t.Fatal(err)
	}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("symlink standing at the report path: %+v", failure)
	}
}

// The report grant belongs to the registry subtree, not to the path the
// caller spelled: a report directory that resolves outside
// <canonical registry>/reports/<agent> — because it stands elsewhere, or
// because the shared `reports` ancestor inside the registry is a symlink
// redirecting it — is refused by the same read-only preflight the reopen
// gate uses, before any worker is closed and without touching the fixture.
func TestPreflightWorkerJailBindsReportsToTheRegistrySubtree(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	calls, _ := stubJailCapabilities(t, func() ([]byte, error) { return []byte(jailCapabilitiesOK), nil })
	env, _ := f.readyEnv(t)
	base := filepath.Dir(f.worktree)
	registry := filepath.Join(base, "registry")
	mkdirAll(t, registry)
	start := jailStart(f)
	start.RegistryDir = registry
	// A report directory that stands outside the registry subtree is not
	// the worker's registry-private report slot, however real it is.
	elsewhere := filepath.Join(base, "elsewhere")
	mkdirAll(t, filepath.Join(elsewhere, "reports", "w7"))
	start.WorkerJail = &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: filepath.Join(elsewhere, "reports", "w7")}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("report outside the registry subtree: %+v", failure)
	}
	// A symlink standing at the registry's own `reports` component redirects
	// staging and the grant outside the registry, whether or not the leaf is
	// already there, and is refused without being followed away.
	linked := filepath.Join(base, "linked-reports")
	mkdirAll(t, filepath.Join(linked, "w7"))
	if err := os.Symlink(linked, filepath.Join(registry, "reports")); err != nil {
		t.Fatal(err)
	}
	start.WorkerJail = &transport.WorkerJailLaunch{SessionDir: f.session, ReportDir: filepath.Join(registry, "reports", "w7")}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("linked reports ancestor with the leaf present: %+v", failure)
	}
	if err := os.Remove(filepath.Join(linked, "w7")); err != nil {
		t.Fatal(err)
	}
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure == nil ||
		failure.Message != "worker jail launch is invalid" {
		t.Fatalf("linked reports ancestor with the leaf absent: %+v", failure)
	}
	if info, err := os.Lstat(filepath.Join(registry, "reports")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the preflight moved the fixture's symlink: %v %+v", err, info)
	}
	if entries, err := os.ReadDir(linked); err != nil || len(entries) != 0 {
		t.Fatalf("the read-only preflight staged inside the redirected tree: %v %v", entries, err)
	}
	// The legitimate shape stays admitted: a real `reports` directory with a
	// not-yet-staged leaf inside the registry.
	if err := os.Remove(filepath.Join(registry, "reports")); err != nil {
		t.Fatal(err)
	}
	mkdirAll(t, filepath.Join(registry, "reports"))
	if failure := PreflightWorkerJail(context.Background(), env, f.claude, start); failure != nil {
		t.Fatalf("preflight refused a legitimate pending leaf: %+v", failure)
	}
	if *calls == 0 {
		t.Fatal("preflight never probed the tool")
	}
}

// grantReaches compares whole path components, so a sibling whose name only
// starts with the grant's last component is not reached (review F1 of
// SOH-560 part 1), and neither direction of overlap is missed.
func TestGrantReachesComparesWholeComponents(t *testing.T) {
	sep := string(filepath.Separator)
	reports := sep + filepath.Join("r", "reports")
	w7 := filepath.Join(reports, "w7")
	cases := []struct {
		grant, target     string
		reaches, overlaps bool
	}{
		{w7, w7, true, true},
		{w7, filepath.Join(w7, "a.md"), true, true},
		{w7, filepath.Join(reports, "w70"), false, false},
		{w7, filepath.Join(reports, "w7-20261206T083156.md"), false, false},
		{filepath.Join(reports, "w70"), w7, false, false},
		{reports, w7, true, true},
		{filepath.Join(reports, "w8", "evidence"), filepath.Join(reports, "w8"), false, true},
	}
	for _, c := range cases {
		if got := grantReaches(c.grant, c.target); got != c.reaches {
			t.Errorf("grantReaches(%q, %q) = %v, want %v", c.grant, c.target, got, c.reaches)
		}
		if got := grantsOverlap(c.grant, c.target); got != c.overlaps {
			t.Errorf("grantsOverlap(%q, %q) = %v, want %v", c.grant, c.target, got, c.overlaps)
		}
	}
}
