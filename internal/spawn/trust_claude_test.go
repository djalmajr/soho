package spawn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

type claudeTrustSpawnFixture struct {
	f                     spawnFixture
	repo, worktree        string
	configDir, configFile string
	root                  string
}

func newClaudeTrustSpawnFixture(t *testing.T, useConfigDir bool, extra ...fakecli.Rule) *claudeTrustSpawnFixture {
	t.Helper()
	base, gitEnv := trustTestEnv(t)
	repo := trustRepo(t, base, "repo")
	trustGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture")
	worktree := filepath.Join(base, "linked")
	trustGit(t, repo, "worktree", "add", "-qb", "linked", worktree)

	f := newSpawnFixture(t, append(extra, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	f.cwd = worktree
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		f.env[key] = gitEnv[key]
	}
	f.env["PATH"] = f.bin + string(os.PathListSeparator) + gitEnv["PATH"]
	f.env["GIT_CONFIG_GLOBAL"] = os.DevNull
	f.env["GIT_CONFIG_NOSYSTEM"] = "1"
	f.env["SOHO_LAYOUT"] = "tab"
	f.env["SOHO_TRUST_CWD"] = "on"
	delete(f.env, "CLAUDE_CONFIG_DIR")
	configDir := gitEnv["HOME"]
	if useConfigDir {
		configDir = filepath.Join(f.root, "claude-config")
		if err := os.Mkdir(configDir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.env["CLAUDE_CONFIG_DIR"] = configDir
	}
	configFile := filepath.Join(configDir, ".claude.json")
	if err := os.WriteFile(configFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "claude", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "codex", nil); err != nil {
		t.Fatal(err)
	}
	f.ctx.Entries["role_worker_kind"] = core.ConfigEntry{Value: "claude", Source: "project"}
	f.ctx.Entries["role_worker_args"] = core.ConfigEntry{Value: "--owner-config", Source: "project"}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	return &claudeTrustSpawnFixture{f: f, repo: repo, worktree: worktree, configDir: configDir, configFile: configFile, root: root}
}

func (c *claudeTrustSpawnFixture) run(t *testing.T, kind string) (int, string, string, []fakecli.Call) {
	t.Helper()
	model := "opus"
	if kind == "codex" {
		model = "gpt-5"
	}
	return runCmdSpawn(t, c.f, []string{"worker", "--name", "soh886-impl", "--kind", kind, "--model", model, "--effort", "high", "--mcp", "inherit", "--", "--owner-cli"})
}

func (c *claudeTrustSpawnFixture) preflight(t *testing.T) (int, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := 0
	func() {
		defer func() {
			if value := recover(); value != nil {
				if exit, ok := value.(*platform.ExitError); ok {
					code = exit.Code
					return
				}
				panic(value)
			}
		}()
		PreflightFreshSpawn([]string{"worker", "--name", "soh886-impl", "--kind", "claude", "--model", "opus", "--effort", "high", "--mcp", "inherit", "--", "--owner-cli"}, c.f.ctx, c.f.env, c.f.cwd)
	}()
	return code, errOut.String()
}

func readClaudeTrustDocument(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func claudeTrustEntry(t *testing.T, document map[string]json.RawMessage, root string) map[string]json.RawMessage {
	t.Helper()
	var projects map[string]json.RawMessage
	if err := json.Unmarshal(document["projects"], &projects); err != nil {
		t.Fatal(err)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(projects[root], &entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

func claudeTrustAccepted(t *testing.T, entry map[string]json.RawMessage) bool {
	t.Helper()
	var accepted bool
	if err := json.Unmarshal(entry["hasTrustDialogAccepted"], &accepted); err != nil {
		t.Fatal(err)
	}
	return accepted
}

func claudeTrustLine(root, file, name string) string {
	return fmt.Sprintf("spawn: trust_cwd: trusted %s in %s for '%s'\n", root, file, name)
}

func TestSpawnClaudeTrustSeedFromWorktree(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	document := readClaudeTrustDocument(t, c.configFile)
	if !claudeTrustAccepted(t, claudeTrustEntry(t, document, c.root)) {
		t.Fatalf("trust was not seeded: %s", document["projects"])
	}
	if want := claudeTrustLine(c.root, c.configFile, "soh886-impl"); strings.Count(stderr, want) != 1 {
		t.Fatalf("stderr=%q want line=%q", stderr, want)
	}
}

func TestSpawnClaudeTrustSeedUsesHome(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, false)
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if !claudeTrustAccepted(t, claudeTrustEntry(t, readClaudeTrustDocument(t, c.configFile), c.root)) {
		t.Fatal("the HOME configuration was not seeded")
	}
	if want := claudeTrustLine(c.root, c.configFile, "soh886-impl"); strings.Count(stderr, want) != 1 {
		t.Fatalf("stderr=%q want line=%q", stderr, want)
	}
}

func TestSpawnClaudeTrustPreservesOtherFields(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	initial := map[string]any{
		"other": map[string]any{"keep": true},
		"projects": map[string]any{
			c.root:   map[string]any{"keep": "entry", "hasTrustDialogAccepted": false},
			"/other": map[string]any{"keep": 1},
		},
	}
	data, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.configFile, data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(c.configFile, 0o640); err != nil {
		t.Fatal(err)
	}
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	document := readClaudeTrustDocument(t, c.configFile)
	var other map[string]bool
	if err := json.Unmarshal(document["other"], &other); err != nil || !other["keep"] {
		t.Fatalf("top-level field was not preserved: %s", document["other"])
	}
	entry := claudeTrustEntry(t, document, c.root)
	var keep string
	if err := json.Unmarshal(entry["keep"], &keep); err != nil || keep != "entry" {
		t.Fatalf("entry field was not preserved: %s", entry)
	}
	if !claudeTrustAccepted(t, entry) {
		t.Fatal("trust was not set")
	}
	var projects map[string]json.RawMessage
	if err := json.Unmarshal(document["projects"], &projects); err != nil {
		t.Fatal(err)
	}
	var otherEntry map[string]int
	if err := json.Unmarshal(projects["/other"], &otherEntry); err != nil || otherEntry["keep"] != 1 {
		t.Fatalf("other project was not preserved: %s", projects["/other"])
	}
	info, err := os.Stat(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Fatalf("mode=%o want=640", info.Mode().Perm())
	}
}

func TestSpawnClaudeTrustAlreadyTrueDoesNotWrite(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	initial, err := json.Marshal(map[string]any{"projects": map[string]any{c.root: map[string]any{"hasTrustDialogAccepted": true, "keep": "yes"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.configFile, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("already-true file changed: before=%s after=%s", before, after)
	}
	afterInfo, err := os.Stat(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("mtime changed: before=%s after=%s", beforeInfo.ModTime(), afterInfo.ModTime())
	}
}

func TestSpawnClaudeTrustFailuresAreAdvisory(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		contents     *string
	}{
		{name: "missing", reason: "configuration file is missing"},
		{name: "invalid", reason: "configuration is not valid JSON", contents: func() *string { value := "not json"; return &value }()},
		{name: "projects-array", reason: "projects is not an object", contents: func() *string { value := `{"projects":[]}`; return &value }()},
		{name: "projects-null", reason: "projects is not an object", contents: func() *string { value := `{"projects":null}`; return &value }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClaudeTrustSpawnFixture(t, true)
			if tc.contents == nil {
				if err := os.Remove(c.configFile); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(c.configFile, []byte(*tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(c.configFile)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			code, _, stderr, _ := c.run(t, "claude")
			if code != 0 {
				t.Fatalf("exit=%d stderr=%q", code, stderr)
			}
			after, err := os.ReadFile(c.configFile)
			if tc.contents == nil {
				if !os.IsNotExist(err) {
					t.Fatalf("missing file was created: %v", err)
				}
			} else {
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("file changed: before=%q after=%q err=%v", before, after, err)
				}
			}
			want := fmt.Sprintf("spawn: trust_cwd: %s; 'soh886-impl' starts without a trust seed (claude may ask to trust the folder)\n", tc.reason)
			if strings.Count(stderr, want) != 1 {
				t.Fatalf("stderr=%q want full line=%q", stderr, want)
			}
		})
	}
}

func TestSpawnClaudeTrustRefusedRoot(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	c.f.env["HOME"] = c.repo
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("refused root changed the file: %q %v", after, err)
	}
	want := "spawn: trust_cwd: repository root is home or an ancestor of home; 'soh886-impl' starts without a trust seed (claude may ask to trust the folder)\n"
	if strings.Count(stderr, want) != 1 {
		t.Fatalf("stderr=%q want=%q", stderr, want)
	}
}

func TestSpawnClaudeTrustOffDoesNotWrite(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	c.f.env["SOHO_TRUST_CWD"] = "off"
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("off changed the file: %q %v", after, err)
	}
	if strings.Contains(stderr, "trust_cwd:") {
		t.Fatalf("off emitted a trust line: %q", stderr)
	}
}

func TestSpawnClaudeTrustCodexDoesNotSeedClaudeFile(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr, _ := c.run(t, "codex")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("codex changed the Claude file: %q %v", after, err)
	}
	if !strings.Contains(strings.Join(startTail(t, c.f), " "), "projects={") {
		t.Fatalf("codex trust override missing: %q", startTail(t, c.f))
	}
	if strings.Contains(stderr, "trust_cwd: trusted") {
		t.Fatalf("codex emitted a Claude success line: %q", stderr)
	}
}

func TestSpawnClaudeTrustRaceRetryKeepsConcurrentChange(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	oldHook := claudeTrustRaceHook
	calls := 0
	claudeTrustRaceHook = func(path string, _ []byte) {
		calls++
		if calls == 1 {
			if err := os.WriteFile(path, []byte(`{"concurrent":{"keep":true}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() { claudeTrustRaceHook = oldHook })
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	document := readClaudeTrustDocument(t, c.configFile)
	var concurrent map[string]bool
	if err := json.Unmarshal(document["concurrent"], &concurrent); err != nil || !concurrent["keep"] {
		t.Fatalf("concurrent change was lost: %s", document)
	}
	if !claudeTrustAccepted(t, claudeTrustEntry(t, document, c.root)) {
		t.Fatal("retry did not set trust")
	}
	if calls != 2 {
		t.Fatalf("race hook calls=%d want=2", calls)
	}
}

func TestSpawnClaudeTrustThreeLostRaces(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	oldHook := claudeTrustRaceHook
	calls := 0
	claudeTrustRaceHook = func(path string, _ []byte) {
		calls++
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"concurrent":%d}`, calls)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { claudeTrustRaceHook = oldHook })
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	want := "spawn: trust_cwd: configuration changed during 3 attempts; 'soh886-impl' starts without a trust seed (claude may ask to trust the folder)\n"
	if strings.Count(stderr, want) != 1 {
		t.Fatalf("stderr=%q want=%q", stderr, want)
	}
	if calls != 3 {
		t.Fatalf("race hook calls=%d want=3", calls)
	}
	temps, err := filepath.Glob(filepath.Join(c.configDir, ".claude.json-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temps) != 0 {
		t.Fatalf("temporary files left: %v", temps)
	}
}

func TestSpawnClaudeTrustAdmissionOnlyDoesNotWrite(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	code, stderr := c.preflight(t)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("admission changed the file: %q %v", after, err)
	}
	if strings.Contains(stderr, "trust_cwd:") {
		t.Fatalf("admission emitted a trust line: %q", stderr)
	}
}

func TestSpawnHcClaudeTrustSeedUsesConfigDir(t *testing.T) {
	base, gitEnv := trustTestEnv(t)
	repo := trustRepo(t, base, "repo")
	trustGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture")
	worktree := filepath.Join(base, "linked")
	trustGit(t, repo, "worktree", "add", "-qb", "linked", worktree)
	_, bin, _, env, ctx := hcSpawnFixture(t, "reviewer", "claude")
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		env[key] = gitEnv[key]
	}
	env["PATH"] = bin + string(os.PathListSeparator) + gitEnv["PATH"]
	env["GIT_CONFIG_GLOBAL"] = os.DevNull
	env["GIT_CONFIG_NOSYSTEM"] = "1"
	env["SOHO_TRUST_CWD"] = "on"
	configDir := filepath.Join(base, "config")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(configDir, ".claude.json")
	if err := os.WriteFile(configFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	out, stderr, _ := spawnHcWithConn(t, bin, []string{"reviewer", "--config-dir", configDir, "--model", "opus"}, ctx, env, worktree, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("not ready: %s; stderr=%s", out.String(), stderr.String())
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	document := readClaudeTrustDocument(t, configFile)
	if !claudeTrustAccepted(t, claudeTrustEntry(t, document, root)) {
		t.Fatalf("config-dir trust was not seeded: %s", document)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envOverrides, ok := params["env"].(map[string]any)
	if !ok || envOverrides["CLAUDE_CONFIG_DIR"] != configDir {
		t.Fatalf("config-dir override missing from terminal env: %v", params["env"])
	}
}

func TestSpawnClaudeTrustIdleReuseDoesNotWrite(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true, idleHerdrRule("soh886-impl"))
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("first spawn exit=%d stderr=%q", code, stderr)
	}
	if err := os.WriteFile(c.configFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(c.configFile)
	if err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("reuse exit=%d stderr=%q", code, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"reused": true`) {
		t.Fatalf("second spawn did not reuse: %s", stdout)
	}
	after, err := os.ReadFile(c.configFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("reuse changed the file: %q %v", after, err)
	}
	if strings.Contains(stderr, "trust_cwd:") {
		t.Fatalf("reuse emitted a trust line: %q", stderr)
	}
}
