package cli

// SOH-592: `soho run` lints before spawning, creates the brief's
// declared worktree, arms the wake on native Core with --no-wait, and
// forwards the spawn value flags --ai-jail, --config-dir and --env-from.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh592NoSpawnCall(t *testing.T, logPath string) {
	t.Helper()
	calls, err := fakecli.ReadCalls(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			t.Fatalf("a worker was spawned: %#v", calls)
		}
		if len(call.Argv) >= 2 && ((call.Argv[0] == "pane" && call.Argv[1] == "split") || (call.Argv[0] == "tab" && call.Argv[1] == "create")) {
			t.Fatalf("a pane was opened: %#v", calls)
		}
	}
}

// [E1] A brief the lint refuses under brief_lint=strict exits with
// dispatch's lint code (2) and opens no worker.
func TestSoh592RunLintStrictRefusesBeforeSpawn(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	bad := "# Goal\n\nDo it.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"
	if err := os.WriteFile(f.brief, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_BRIEF_LINT"] = "strict"
	code, out, errText := runIn(t, []string{"run", "implementer", f.brief, "--no-wait"}, f.env, f.root)
	if code != 2 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q; want dispatch's lint exit 2 with no spawn JSON", code, out, errText)
	}
	if !strings.Contains(errText, "missing sections: [Expected result]") || !strings.Contains(errText, "(brief_lint=strict)") {
		t.Fatalf("stderr=%q, want the strict lint refusal", errText)
	}
	soh592NoSpawnCall(t, filepath.Join(f.bin, "herdr.calls.jsonl"))
}

// [E1 control] The same brief under brief_lint=warn warns and the run
// goes on to spawn and dispatch.
func TestSoh592RunLintWarnGoesOn(t *testing.T) {
	bad := "# Goal\n\nDo it.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"
	h := newTM3bHarness(t, bad)
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "warn"
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 0 || !strings.Contains(errText, "missing sections: [Expected result]") || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the warn-mode run to proceed", code, out, errText)
	}
}

// [E4] The three spawn value flags reach spawn in order, repeatable
// --env-from included, and a missing value is refused like the others.
func TestSoh592SplitRunArgsSpawnValueFlags(t *testing.T) {
	spawnArgs, dispatchArgs, noWait := splitRunArgs([]string{"--ai-jail", "jaildir", "--config-dir", "cfgdir", "--env-from", "ONE", "--env-from", "TWO", "--no-wait"})
	want := "--ai-jail jaildir --config-dir cfgdir --env-from ONE --env-from TWO"
	if strings.Join(spawnArgs, " ") != want || strings.Join(dispatchArgs, " ") != "--no-wait" || !noWait {
		t.Fatalf("spawn=%v dispatch=%v noWait=%v; want spawn %q", spawnArgs, dispatchArgs, noWait, want)
	}
	for _, flag := range []string{"--ai-jail", "--config-dir", "--env-from"} {
		if _, _, panicked := splitRunArgsResult([]string{flag}); !panicked {
			t.Errorf("%s did not reject a missing value", flag)
		}
	}
}

func TestSoh592DeclaredWorktreeBranch(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"plain":                  {"Worktree: `/a/b/.worktrees/x` (branch soh592slice)\n", "soh592slice"},
		"backticked-with-commit": {"Worktree: `/a/b` (branch `feat/x`, commit `a4224d0`, on `main`)\n", "feat/x"},
		"no-annotation":          {"Worktree: `/a/b/.worktrees/x`\n", ""},
		"fenced-example-only":    {"```md\nWorktree: `/a` (branch fenced)\n```\n", ""},
		"fenced-then-real":       {"```md\nWorktree: `/a` (branch fenced)\n```\nWorktree: `/b` (branch real)\n", "real"},
		"bare-path":              {"Worktree: /a/b (branch y)\n", "y"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := declaredWorktreeBranch(tc.body); got != tc.want {
				t.Fatalf("branch=%q, want %q", got, tc.want)
			}
		})
	}
}

func soh592Git(t *testing.T, dir string, args ...string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func soh592GitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func soh592WorktreeHarness(t *testing.T, gitInit bool) (tm3bHarness, string) {
	t.Helper()
	root := t.TempDir()
	declared := filepath.Join(root, ".worktrees", "slice592")
	brief := "# Goal\n\nDo it.\nWorktree: `" + declared + "` (branch soh592slice)\n# Expected result\n\nDone.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"
	h := newTM3bHarnessAt(t, root, brief)
	prepareRunHarness(t, &h)
	// worktree add shells out to the real git through the fixture env,
	// whose PATH otherwise holds only the fake herdr dir.
	if gitPath, err := exec.LookPath("git"); err == nil {
		h.env["PATH"] = h.env.Get("PATH") + string(os.PathListSeparator) + filepath.Dir(gitPath) + string(os.PathListSeparator) + "/usr/bin:/bin"
	}
	if gitInit {
		soh592Git(t, root, "init", "-q")
		soh592Git(t, root, "commit", "-q", "--allow-empty", "-m", "fixture")
	}
	return h, declared
}

// [E2] A brief with Worktree: for a missing directory creates it on a
// new branch the way worktree add does and spawns the worker there; an
// existing directory is reused; a creation failure spawns nothing.
func TestSoh592RunCreatesDeclaredWorktree(t *testing.T) {
	t.Run("missing directory is created on the annotated branch and spawned in", func(t *testing.T) {
		h, declared := soh592WorktreeHarness(t, true)
		t.Chdir(h.root)
		code, out, errText := runForTest(t, h, "--no-wait")
		if code != 0 || !strings.Contains(out, `"submitted"`) {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errText)
		}
		if got := soh592GitOut(t, h.root, "branch", "--list", "soh592slice"); !strings.Contains(got, "soh592slice") {
			t.Fatalf("branch list=%q, want soh592slice created by the run", got)
		}
		if got := soh592GitOut(t, declared, "rev-parse", "--abbrev-ref", "HEAD"); got != "soh592slice" {
			t.Fatalf("declared dir HEAD=%q, want soh592slice", got)
		}
		resolved, err := filepath.EvalSymlinks(declared)
		if err != nil {
			t.Fatal(err)
		}
		roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, line := range strings.Split(string(roster), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) > 6 && fields[0] == "implementer" {
				found = true
				if fields[6] != declared && fields[6] != resolved {
					t.Fatalf("worker cwd=%q, want the declared worktree %q", fields[6], declared)
				}
			}
		}
		if !found {
			t.Fatalf("no spawned implementer row in roster:\n%s", roster)
		}
	})

	t.Run("existing directory is reused untouched", func(t *testing.T) {
		h, declared := soh592WorktreeHarness(t, true)
		if err := os.MkdirAll(declared, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(declared, "marker.txt"), []byte("keep\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(h.root)
		code, out, errText := runForTest(t, h, "--no-wait")
		if code != 0 || !strings.Contains(out, `"submitted"`) {
			t.Fatalf("code=%d out=%q stderr=%q; want the existing directory reused", code, out, errText)
		}
		if got := soh592GitOut(t, h.root, "branch", "--list", "soh592slice"); got != "" {
			t.Fatalf("branch %q was created for an existing directory", got)
		}
		if _, err := os.Stat(filepath.Join(declared, "marker.txt")); err != nil {
			t.Fatalf("existing directory was disturbed: %v", err)
		}
	})

	t.Run("creation failure exits 4 and spawns nothing", func(t *testing.T) {
		h, _ := soh592WorktreeHarness(t, false)
		t.Chdir(h.root)
		code, out, errText := runForTest(t, h, "--no-wait")
		if code != 4 || out != "" || !strings.Contains(errText, "git worktree add failed") {
			t.Fatalf("code=%d out=%q stderr=%q; want worktree add's exit 4", code, out, errText)
		}
		soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
	})
}

// [E3] run --no-wait on fake Core prints the wake arming line after
// the dispatch JSON. The hc entry guard admits `run`
// (hcCommandAllowed), so the test drives the public Run entry under
// hc, through the guard, not cmdRun directly.
func TestSoh592RunNoWaitCoreArmsWake(t *testing.T) {
	t.Setenv("SOHO_WORKEREXIT_TEST_PREFIX", "wx-test-")
	root := t.TempDir()
	cwd, state, bin, roles := filepath.Join(root, "repo"), filepath.Join(root, "state"), filepath.Join(root, "bin"), filepath.Join(root, "roles")
	sd, home, conf := filepath.Join(state, "sX"), filepath.Join(root, "home"), filepath.Join(root, "conf")
	for _, dir := range []string{cwd, state, sd, bin, roles, home, conf, filepath.Join(sd, "wait"), filepath.Join(sd, "briefs"), filepath.Join(sd, "reports")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(root, "brief.md")
	if err := os.WriteFile(brief, []byte("# Goal\n\nDo it.\n# Expected result\n\nDone.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wxRoots := filepath.Join(root, reopenWxRootsFile)
	if err := os.WriteFile(wxRoots, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(wxRoots)
		if err != nil {
			t.Errorf("expected fixture root list %s: %v", wxRoots, err)
			return
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if err := removeWxRootIfFixture(line); err != nil {
				t.Errorf("fixture root %s: %v", line, err)
				continue
			}
			if _, err := os.Lstat(line); err == nil {
				t.Errorf("fixture root %s still exists after cleanup", line)
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("fixture root %s: %v", line, err)
			}
		}
	})
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		{Argv: []string{"get", "wake-implementer", "--json"}, Code: 3},
		{Argv: []string{"get", "implementer", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","name":"implementer","state":"live","turn":7,"reported":true,"status":{"state":"idle"}}`},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","name":"implementer","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":"idle","app":"claude"},"pid":54449}`},
		{Argv: []string{"read", "t7"}, ArgvPrefix: true, Stdout: `{"text":"ready\n"}`},
		{Argv: []string{"read", "implementer"}, ArgvPrefix: true},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "implementer"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
	}
	rules = append(rules, guardProbeRules()...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	rpcRequest := filepath.Join(root, "rpc-request.json")
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin, "SOHO_DIR": state,
		"GORACE":         fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
		"SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1", "SOHO_LANES": "off",
		"SOHO_ROLES": roles, "SOHO_PROMPT_CHECK_SECONDS": "0", "SOHO_WAIT_POLL_MS": "50",
		"SOHO_BRIEF_LINT":             "off",
		"SOHO_WORKEREXIT_TEST_PREFIX": "wx-test-",
		"SOHO_REOPEN_RPC_FRAME":       `{"jsonrpc":"2.0","id":2,"result":{"address":"t7"}}`,
		"SOHO_REOPEN_RPC_REQUEST":     rpcRequest,
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errText bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errText
	code := func() (code int) {
		defer func() {
			platform.Stdout, platform.Stderr = oldOut, oldErr
			if value := recover(); value != nil {
				if exitErr, ok := value.(*platform.ExitError); ok {
					code = exitErr.Code
				} else {
					panic(value)
				}
			}
		}()
		return Run([]string{"run", "implementer", brief, "--kind", "claude", "--no-wait"}, env)
	}()
	if code != 0 || !strings.Contains(out.String(), `"submitted"`) {
		calls, _ := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
		joined := make([]string, 0, len(calls))
		for _, call := range calls {
			joined = append(joined, strings.Join(call.Argv, " "))
		}
		t.Fatalf("code=%d out=%q stderr=%q hc=%v; want the spawn+dispatch to complete under fake Core", code, out.String(), errText.String(), joined)
	}
	if !strings.Contains(out.String(), `"armed"`) {
		t.Fatalf("out=%q, want the wake arming line after the dispatch JSON", out.String())
	}
	request, err := os.ReadFile(rpcRequest)
	if err != nil || !strings.Contains(string(request), "wake-implementer") || !strings.Contains(string(request), "--observe") {
		t.Fatalf("terminal.run request=%q err=%v, want the wake child run", request, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "herdr.calls.jsonl")); err == nil {
		t.Fatal("a legacy herdr call was made under hc")
	}
}

// [E3 legacy half] On the legacy transport run --no-wait arms no wake.
func TestSoh592RunNoWaitLegacyArmsNoWake(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief())
	prepareRunHarness(t, &h)
	code, out, _ := runForTest(t, h, "--no-wait")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q; want the legacy run to complete", code, out)
	}
	if strings.Contains(out, `"armed"`) || strings.Contains(out, `"wake"`) {
		t.Fatalf("legacy run printed a wake line: %q", out)
	}
}

// [F1] A strict bare-Owned fault with no --cwd flag and no declared
// Worktree: refuses before spawning: the pre-spawn lint falls back to
// the caller cwd (spawn's own default tree), so the tree-dependent
// fault is found before any pane opens, not by dispatch after spawn.
func TestSoh592RunLintStrictBareOwnedRefusesBeforeSpawn(t *testing.T) {
	h, _ := soh592WorktreeHarness(t, true)
	brief := "# Goal\n\nDo it.\n# Expected result\n\nDone.\n# Owned files\n\n- nosuch592.go\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"
	if err := os.WriteFile(h.brief, []byte(brief), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env["SOHO_BRIEF_LINT"] = "strict"
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 2 || out != "" || !strings.Contains(errText, "nosuch592.go") {
		t.Fatalf("code=%d out=%q stderr=%q; want dispatch's lint exit 2 with no spawn JSON", code, out, errText)
	}
	soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
}

// [F1 variant] A strict bare-Owned fault in a brief whose declared
// Worktree: does not exist yet refuses before spawning: the declared
// worktree is created first, so the lint tree is the tree the worker
// will run in (and dispatch will lint against), not an empty tree.
func TestSoh592RunLintStrictDeclaredMissingRefusesBeforeSpawn(t *testing.T) {
	h, declared := soh592WorktreeHarness(t, true)
	brief := "# Goal\n\nDo it.\nWorktree: `" + declared + "` (branch soh592strict)\n# Expected result\n\nDone.\n# Owned files\n\n- nosuch592.go\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"
	if err := os.WriteFile(h.brief, []byte(brief), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env["SOHO_BRIEF_LINT"] = "strict"
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 2 || out != "" || !strings.Contains(errText, "nosuch592.go") {
		t.Fatalf("code=%d out=%q stderr=%q; want dispatch's lint exit 2 with no spawn JSON", code, out, errText)
	}
	soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
}

// [F2] With a declared Worktree: and native agent args after `--`,
// the declared --cwd is inserted before the separator, so spawn stops
// flag parsing at `--` with the worker already pointed at the
// worktree, not in the caller cwd with --cwd in the native args.
func TestSoh592RunDeclaredWorktreeCwdBeforeNativeArgs(t *testing.T) {
	h, declared := soh592WorktreeHarness(t, true)
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait", "--", "--soh592-probe-arg")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the run to complete", code, out, errText)
	}
	resolved, err := filepath.EvalSymlinks(declared)
	if err != nil {
		t.Fatal(err)
	}
	roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(roster), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) > 6 && fields[0] == "implementer" {
			if fields[6] != declared && fields[6] != resolved {
				t.Fatalf("worker cwd=%q, want the declared worktree %q (native args after -- must not swallow --cwd)", fields[6], declared)
			}
			return
		}
	}
	t.Fatalf("no spawned implementer row in roster:\n%s", roster)
}

// [F1 variant] An inherited-Owned brief linted for a --reuse spawn
// does not warn falsely that the worker has no previous task: which
// worker spawn reuses is unknown pre-spawn, so dispatch's later lint
// (which knows the worker) owns that warning. The same brief without
// --reuse keeps the warning.
func TestSoh592RunLintReuseInheritNoFalseWarning(t *testing.T) {
	root := t.TempDir()
	roles := filepath.Join(root, "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\nname: Implementer\nkind: grok\nmode: edit\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(root, "brief.md")
	body := "# Goal\n\nDo it.\n# Expected result\n\nDone.\n# Owned files\n\n- inherit: previous brief\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n## Checklist\n\n- [ ] one\n"
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": testutil.HostPath(), "HOME": root, "USERPROFILE": root,
		"XDG_CONFIG_HOME": filepath.Join(root, "config"), "TMPDIR": root,
		"SOHO_DIR": filepath.Join(root, "state"), "SOHO_ROLES": roles,
		"SOHO_BRIEF_LINT": "warn", "HERDR_WORKSPACE_ID": "ws",
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	oldFriction := frictionLogPath
	frictionLogPath = ""
	defer func() { frictionLogPath = oldFriction }()
	lint := func(spawnArgs []string) string {
		t.Helper()
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, errText bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &errText
		runLintBeforeSpawn("implementer", brief, spawnArgs, "", ctx, env, root)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		return errText.String()
	}
	if got := lint([]string{"--reuse"}); strings.Contains(got, "no previous task") {
		t.Fatalf("--reuse lint warned falsely: %q", got)
	}
	// --reuse after --cwd is still seen (SOH-592 correction review F1).
	if got := lint([]string{"--cwd", root, "--reuse"}); strings.Contains(got, "no previous task") {
		t.Fatalf("--cwd then --reuse lint warned falsely: %q", got)
	}
	// SOH-850: under warn the pre-spawn lint prints nothing on a fresh
	// spawn either; the final dispatch lint is the single emitter of the
	// inherit warning, so `soho run` shows it once.
	if got := lint(nil); got != "" {
		t.Fatalf("fresh pre-spawn lint printed under warn (SOH-850 makes the dispatch lint the only emitter): %q", got)
	}
}

// soh592SeedGuardedRound writes one round's report and its sidecar under the
// state dir's ws directory — the shape rounds.LedgerOf reads (the dispatch
// path's soh562cSeedRound seeds the same ledger for the dispatch guard; the
// pre-spawn guard SOH-801 adds reads the very same ledger). It returns the
// report path.
func soh592SeedGuardedRound(t *testing.T, ws, sliceKey, agent, stamp string, round int, roleKind, body string) string {
	t.Helper()
	reports := filepath.Join(ws, "reports")
	briefs := filepath.Join(ws, "briefs")
	for _, dir := range []string{reports, briefs} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reportPath := filepath.Join(reports, agent+"-"+stamp+".md")
	if err := os.WriteFile(reportPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := "{\n\t\"version\": 1, \"kind\": \"codex\", \"submission\": \"accepted\",\n\t" +
		"\"slice\": {\"key\": \"" + sliceKey + "\", \"declared\": true}, \"round\": " + strconv.Itoa(round) +
		",\n\t\"role_kind\": \"" + roleKind + "\",\n\t\"report\": \"" + filepath.ToSlash(reportPath) + "\"\n}\n"
	if err := os.WriteFile(filepath.Join(briefs, agent+"-"+stamp+".dispatch.json"), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	return reportPath
}

// soh592GuardedBrief is the structurally complete edit-role brief of a slice
// whose last review leaves open P0–P2 findings: the lint passes it in every
// mode, so only the round guard can fault it (no Review: line).
func soh592GuardedBrief() string {
	return "Slice: soh592e1-guard\n" + soh562BriefBase
}

// [E1] SOH-797: --format is a dispatch flag — splitRunArgs forwards it
// verbatim to dispatchArgs (dispatch validates the value once), and a
// missing value exits 2 in splitRunArgs like the other value flags.
func TestSoh592SplitRunArgsFormat(t *testing.T) {
	for _, format := range []string{"concise", "detailed"} {
		spawnArgs, dispatchArgs, noWait := splitRunArgs([]string{"--format", format, "--no-wait"})
		if len(spawnArgs) != 0 || strings.Join(dispatchArgs, " ") != "--format "+format+" --no-wait" || !noWait {
			t.Fatalf("spawn=%v dispatch=%v noWait=%v; want --format %s forwarded to dispatch", spawnArgs, dispatchArgs, noWait, format)
		}
	}
	if _, _, panicked := splitRunArgsResult([]string{"--format"}); !panicked {
		t.Errorf("--format did not reject a missing value")
	}
}

// [E1] SOH-797 end to end: run --format reaches dispatch in both formats
// and the run completes.
func TestSoh592RunForwardsFormatToDispatch(t *testing.T) {
	for _, format := range []string{"concise", "detailed"} {
		t.Run(format, func(t *testing.T) {
			h := newTM3bHarness(t, tm3bFullBrief())
			prepareRunHarness(t, &h)
			t.Chdir(h.root)
			code, out, errText := runForTest(t, h, "--no-wait", "--format", format)
			if code != 0 || !strings.Contains(out, `"submitted"`) {
				t.Fatalf("code=%d out=%q stderr=%q; want the run to complete with --format %s", code, out, errText, format)
			}
		})
	}
}

// [E1] SOH-797 correction round 1, F1: every missing or invalid --format
// value is refused in run's own parse, before the spawn — exit 2, run's
// missing-value message (a following token that starts with "-", including
// "--", is a missing value) or dispatch's value message, and no worker, no
// roster row and no task file.
func TestSoh592RunFormatRefusalsBeforeSpawn(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		message string
	}{
		{"option_token_no_wait", []string{"--format", "--no-wait"}, "run: --format expects a value"},
		{"option_token_json", []string{"--format", "--json"}, "run: --format expects a value"},
		{"double_dash", []string{"--format", "--"}, "run: --format expects a value"},
		{"invalid_value_bogus", []string{"--format", "bogus"}, "dispatch: --format must be concise or detailed"},
		{"bare_trailing", []string{"--format"}, "run: --format expects a value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTM3bHarness(t, tm3bFullBrief())
			prepareRunHarness(t, &h)
			t.Chdir(h.root)
			code, out, errText := runForTest(t, h, tc.args...)
			if code != 2 || out != "" {
				t.Fatalf("code=%d out=%q stderr=%q; want exit 2 with no spawn JSON", code, out, errText)
			}
			if !strings.Contains(errText, tc.message) {
				t.Fatalf("stderr=%q, want the refusal %q", errText, tc.message)
			}
			soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
			roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(roster), "\n") {
				if strings.HasPrefix(line, "implementer\t") {
					t.Fatalf("a roster row appeared: %q", line)
				}
			}
			if files, err := filepath.Glob(filepath.Join(h.ws, "briefs", "implementer-*.dispatch.json")); err != nil {
				t.Fatal(err)
			} else if len(files) != 0 {
				t.Fatalf("task sidecars appeared: %v", files)
			}
			if _, err := os.Stat(filepath.Join(h.ws, "task-report-implementer.json")); !os.IsNotExist(err) {
				t.Fatalf("task pointer state=%v, want absent", err)
			}
		})
	}
}

// [E3] SOH-801: under brief_lint=strict, run checks the round guard's
// ledger before the spawn: a slice whose last review leaves open P0–P2
// findings and a brief with no Review: line refuses with the guard's own
// message and exit 2 — no worker, no roster row, no task file.
func TestSoh592RunRoundGuardStrictRefusesBeforeSpawn(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief())
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "strict"
	if err := os.WriteFile(h.brief, []byte(soh592GuardedBrief()), 0o600); err != nil {
		t.Fatal(err)
	}
	review := soh592SeedGuardedRound(t, h.ws, "soh592e1-guard", "reviewer", "20261217T100000", 1, "reviewer", soh562cReviewBody)
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q; want the round guard's exit 2 with no spawn JSON", code, out, errText)
	}
	// SOH-797 correction F2: the ledger prints the sidecar's slash form of
	// the report path (filepath.ToSlash in the seed), so compare the slash
	// form — the raw filepath.Join spelling differs on Windows.
	want := "soho: dispatch: slice 'soh592e1-guard' has open P0–P2 findings (F1, F2) in " + filepath.ToSlash(review) + "; name it on a Review: line"
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want the guard's refusal line %q", errText, want)
	}
	soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
	roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(roster), "\n") {
		if strings.HasPrefix(line, "implementer\t") {
			t.Fatalf("a roster row appeared: %q", line)
		}
	}
	if files, err := filepath.Glob(filepath.Join(h.ws, "briefs", "implementer-*.dispatch.json")); err != nil {
		t.Fatal(err)
	} else if len(files) != 0 {
		t.Fatalf("task sidecars appeared: %v", files)
	}
	if _, err := os.Stat(filepath.Join(h.ws, "task-report-implementer.json")); !os.IsNotExist(err) {
		t.Fatalf("task pointer state=%v, want absent", err)
	}
}

// [E3 control] Under brief_lint=warn, run's pre-spawn guard prints nothing:
// the run proceeds and dispatch's own guard warns exactly once after the
// spawn, so the warning is never printed twice.
func TestSoh592RunRoundGuardWarnPrintsOnce(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief())
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "warn"
	if err := os.WriteFile(h.brief, []byte(soh592GuardedBrief()), 0o600); err != nil {
		t.Fatal(err)
	}
	soh592SeedGuardedRound(t, h.ws, "soh592e1-guard", "reviewer", "20261217T100000", 1, "reviewer", soh562cReviewBody)
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the warn-mode run to proceed", code, out, errText)
	}
	if n := strings.Count(errText, "has open P0–P2 findings"); n != 1 {
		t.Fatalf("stderr=%q, want the guard's warning exactly once", errText)
	}
	roster, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roster), "implementer\t") {
		t.Fatalf("the run spawned no worker:\n%s", roster)
	}
}
