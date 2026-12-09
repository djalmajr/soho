package placar

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// config is the minimal config the command receives from the CLI.
func config() *core.Config {
	return &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
}

// runCmd runs CmdPlacar capturing stdout/stderr and the die panic.
func runCmd(t *testing.T, f *fixture, args ...string) (code int, out, errMsg string) {
	return runCmdWith(t, f.env(), f.root, args...)
}

// runCmdWith is runCmd over an explicit environment and cwd.
func runCmdWith(t *testing.T, env platform.Env, cwd string, args ...string) (code int, out, errMsg string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var stdout, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &stdout, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	defer func() {
		if v := recover(); v != nil {
			exitErr, ok := v.(*platform.ExitError)
			if !ok {
				panic(v)
			}
			code, errMsg = exitErr.Code, exitErr.Msg
		}
	}()
	code = CmdPlacar(args, CommandContext{Config: config(), Env: env, Cwd: cwd, FrictionLog: ""})
	return code, stdout.String(), stderr.String()
}

// TestCmdPlacarTextAndJSON is the golden shape: the header line, one row per
// slice ordered by Data then Fatia, and the --json array with its keys.
func TestCmdPlacarTextAndJSON(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s910b-impl", "20261205T090000", "Type: ui\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "claude-x", "effort": ""})
	f.report("s910b-impl", "20261205T090000", "[done] ui\n", ptr(at(2026, time.December, 5, 9, 30)))
	f.dispatch("s910a-impl", "20261205T080000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "pi", "model": "gpt-5", "effort": "low"})
	f.report("s910a-impl", "20261205T080000", "[done] backend\n", ptr(at(2026, time.December, 5, 9, 0)))

	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	wantText := tableHeader + "\n" +
		"| 2026-12-05 | proj | s910a | backend | gpt-5 | pi (low) | 60 | 1 | — |  |  |  |\n" +
		"| 2026-12-05 | proj | s910b | ui | claude-x | claude | 30 | 1 | — |  |  |  |\n"
	if out != wantText {
		t.Fatalf("text output:\n%s\nwant:\n%s", out, wantText)
	}

	code, out, errMsg = runCmd(t, f, "--json")
	if code != 0 || errMsg != "" {
		t.Fatalf("json code=%d err=%q", code, errMsg)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("json output %q: %v", out, err)
	}
	if len(rows) != 2 {
		t.Fatalf("json rows=%d want 2", len(rows))
	}
	first := rows[0]
	if first["slice"] != "s910a" || first["date"] != "2026-12-05" || first["project"] != "proj" {
		t.Errorf("first row=%v", first)
	}
	if first["type"] != "backend" || first["model"] != "gpt-5" || first["harness"] != "pi (low)" {
		t.Errorf("first row values=%v", first)
	}
	if first["minutes"] != float64(60) || first["rounds"] != float64(1) {
		t.Errorf("first row minutes/rounds=%v/%v", first["minutes"], first["rounds"])
	}
	if first["first_review"] != nil {
		t.Errorf("first row first_review=%v want null", first["first_review"])
	}
	keys := []string{"date", "project", "slice", "type", "model", "harness", "minutes", "rounds", "first_review"}
	for _, k := range keys {
		if _, ok := first[k]; !ok {
			t.Errorf("row missing key %q", k)
		}
	}
	second := rows[1]
	if second["slice"] != "s910b" || second["harness"] != "claude" || second["minutes"] != float64(30) {
		t.Errorf("second row=%v", second)
	}
	if second["first_review"] != nil {
		t.Errorf("second row first_review=%v want null", second["first_review"])
	}
}

// TestCmdPlacarJSONUnreliableValuesAreNull: the --json form of the
// placeholders — an empty Type/Model/Harness and a missing report all leave
// null, never a guess.
func TestCmdPlacarJSONUnreliableValuesAreNull(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s911a-impl", "20261201T100000", "# Brief\n",
		map[string]any{"role": "implementer", "kind": "", "model": "", "effort": ""})
	f.dispatch("s911a-rev", "20261201T110000", "# review\n",
		map[string]any{"role": "security-reviewer"})
	f.report("s911a-rev", "20261201T110000", "findings: 2 (p0 0, p1 2, p2 0, p3 0) | verdict: fail\n", nil)

	code, out, errMsg := runCmd(t, f, "--json")
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("json output %q: %v", out, err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1", len(rows))
	}
	r := rows[0]
	for _, k := range []string{"type", "model", "harness", "minutes"} {
		if r[k] != nil {
			t.Errorf("%s=%v want null", k, r[k])
		}
	}
	fr, ok := r["first_review"].(map[string]any)
	if !ok || fr["p0"] != float64(0) || fr["p1"] != float64(2) || fr["p2"] != float64(0) || fr["p3"] != float64(0) {
		t.Errorf("first_review=%v want {p0 0 p1 2 p2 0 p3 0}", r["first_review"])
	}
	if r["rounds"] != float64(1) {
		t.Errorf("rounds=%v want 1 (the security-reviewer dispatch is not a round)", r["rounds"])
	}
}

// TestCmdPlacarEmptyState: no dispatches at all — the header alone in text
// and an empty JSON array.
func TestCmdPlacarEmptyState(t *testing.T) {
	f := newFixture(t)
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" || out != tableHeader+"\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errMsg)
	}
	code, out, errMsg = runCmd(t, f, "--json")
	if code != 0 || errMsg != "" || strings.TrimSpace(out) != "[]" {
		t.Fatalf("json code=%d out=%q err=%q", code, out, errMsg)
	}
}

// TestCmdPlacarSinceAndFrom: both flags filter on the slice Data; --from
// refuses anything but AAAA-MM-DD; the two together exit 2 with the usage
// message, as does an invalid value.
func TestCmdPlacarSinceAndFrom(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s912old-impl", "20261201T090000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	f.dispatch("s912new-impl", "20261205T090000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})

	// --since accepts a date: only the slices on or after it survive.
	code, out, errMsg := runCmd(t, f, "--since", "2026-12-03")
	if code != 0 || errMsg != "" {
		t.Fatalf("since date code=%d err=%q", code, errMsg)
	}
	if strings.Contains(out, "s912old") || !strings.Contains(out, "s912new") {
		t.Fatalf("since 2026-12-03 kept the wrong slices:\n%s", out)
	}
	// --since also accepts the stats duration grammar.
	if code, _, errMsg = runCmd(t, f, "--since", "1d"); code != 0 || errMsg != "" {
		t.Fatalf("since duration code=%d err=%q", code, errMsg)
	}
	// --from filters by the same Data column.
	code, out, errMsg = runCmd(t, f, "--from", "2026-12-03")
	if code != 0 || errMsg != "" {
		t.Fatalf("from code=%d err=%q", code, errMsg)
	}
	if strings.Contains(out, "s912old") || !strings.Contains(out, "s912new") {
		t.Fatalf("from 2026-12-03 kept the wrong slices:\n%s", out)
	}
	// The two flags are exclusive.
	code, _, errMsg = runCmd(t, f, "--since", "1d", "--from", "2026-12-01")
	if code != 2 || errMsg != "placar: --since and --from are exclusive" {
		t.Fatalf("conflict code=%d err=%q", code, errMsg)
	}
	// Invalid values exit 2 with the usage message.
	code, _, errMsg = runCmd(t, f, "--from", "2026-13-01")
	if code != 2 || errMsg != "placar: --from expects AAAA-MM-DD (got '2026-13-01')" {
		t.Fatalf("bad from code=%d err=%q", code, errMsg)
	}
	code, _, errMsg = runCmd(t, f, "--from", "2026-12-01T00:00:00Z")
	if code != 2 || !strings.Contains(errMsg, "--from expects AAAA-MM-DD") {
		t.Fatalf("iso from code=%d err=%q", code, errMsg)
	}
	code, _, errMsg = runCmd(t, f, "--since", "yesterday")
	if code != 2 || !strings.Contains(errMsg, "--since expects") {
		t.Fatalf("bad since code=%d err=%q", code, errMsg)
	}
	// Missing values and unknown options exit 2 as well.
	code, _, errMsg = runCmd(t, f, "--since")
	if code != 2 || errMsg != "placar: --since expects a date" {
		t.Fatalf("missing value code=%d err=%q", code, errMsg)
	}
	code, _, errMsg = runCmd(t, f, "--frobb")
	if code != 2 || errMsg != "placar: unknown option --frobb" {
		t.Fatalf("unknown option code=%d err=%q", code, errMsg)
	}
}

// TestCmdPlacarOrderIsDataThenSlice: rows come ordered by the Data column
// and then by the slice key.
func TestCmdPlacarOrderIsDataThenSlice(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s913b-impl", "20261206T080000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	f.dispatch("s913a-impl", "20261205T080000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	f.dispatch("s913a2-impl", "20261205T090000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("lines=%d want header+3", len(lines))
	}
	if !strings.Contains(lines[1], "| s913a |") || !strings.Contains(lines[2], "| s913a2 |") || !strings.Contains(lines[3], "| s913b |") {
		t.Fatalf("wrong order:\n%s", out)
	}
	if !strings.HasPrefix(lines[1], "| 2026-12-05 ") {
		t.Fatalf("first row is not the earliest date:\n%s", out)
	}
}

// TestCmdPlacarMissingStateDirCreatesNothing (review F2): a state dir that
// does not exist stays missing — exit 0 with the empty table, and neither
// the state root, the workspace dir, the roster nor a friction log appears.
func TestCmdPlacarMissingStateDirCreatesNothing(t *testing.T) {
	f := newBareFixture(t)
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" || out != tableHeader+"\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errMsg)
	}
	code, out, errMsg = runCmd(t, f, "--json")
	if code != 0 || errMsg != "" || strings.TrimSpace(out) != "[]" {
		t.Fatalf("json code=%d out=%q err=%q", code, out, errMsg)
	}
	if _, err := os.Stat(filepath.Join(f.root, ".soho")); !os.IsNotExist(err) {
		t.Fatalf("the run created the state root: %v", err)
	}
}

// TestCmdPlacarCreatesNoState (review F2): even over an existing state dir
// the command initializes nothing — no wait dir, no roster, no friction log.
func TestCmdPlacarCreatesNoState(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s922a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	code, _, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	for _, p := range []string{
		filepath.Join(f.sd, "wait"),
		filepath.Join(f.sd, "agents.tsv"),
		filepath.Join(f.root, ".soho", "friction.log"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("the run created %q: %v", p, err)
		}
	}
}

// gitInit creates a throwaway git repository in dir (the fixture's own).
func gitInit(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	cmd.Env = testutil.HermeticGitEnv(testutil.CleanEnv(t))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s: %v", out, err)
	}
}

// TestCmdPlacarProjectFromGitRepoRoot (review F3): Projeto is the name of
// the folder of the Git repository root of the command directory, never a
// name derived from the state dir: with an absolute SOHO_DIR outside the
// repository, the row carries the repo name, not a state folder name.
func TestCmdPlacarProjectFromGitRepoRoot(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	state := filepath.Join(base, "state") // an absolute SOHO_DIR outside the repo
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitInit(t, repo)
	f := newFixtureAt(t, repo, state, "ws")
	f.dispatch("s923a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	if !strings.Contains(out, "| 2026-12-01 | repo | s923a |") {
		t.Fatalf("the project column is not the repo root name:\n%s", out)
	}
}

// TestCmdPlacarProjectIsRepoRootNotCwd (review F3): from a subdirectory of
// the repository, with the host git on PATH, the project is still the repo
// root name — the derivation is the root lookup, not the cwd.
func TestCmdPlacarProjectIsRepoRootNotCwd(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	sub := filepath.Join(repo, "sub")
	state := filepath.Join(base, "state")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitInit(t, repo)
	f := newFixtureAt(t, sub, state, "ws")
	f.dispatch("s923b-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	env := f.env()
	env["PATH"] = testutil.HostPath() // the git rev-parse resolver needs git
	code, out, errMsg := runCmdWith(t, env, f.root)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	if !strings.Contains(out, "| 2026-12-01 | repo | s923b |") {
		t.Fatalf("the project column is not the repo root name:\n%s", out)
	}
}

// TestCmdPlacarProjectRelativeStateDir (review F3): a relative SOHO_DIR
// resolves under the project root, and Projeto still names the repository
// root folder.
func TestCmdPlacarProjectRelativeStateDir(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitInit(t, repo)
	f := newFixtureAt(t, repo, filepath.Join(repo, "state-rel"), "ws")
	f.sohoDir = "state-rel" // the relative value the command receives
	f.dispatch("s924a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	if !strings.Contains(out, "| 2026-12-01 | repo | s924a |") {
		t.Fatalf("the relative state dir did not resolve or the project is wrong:\n%s", out)
	}
}

// TestCmdPlacarProjectOutsideRepo (review F3): outside any repository, the
// project is the name of the current folder.
func TestCmdPlacarProjectOutsideRepo(t *testing.T) {
	base := t.TempDir()
	plain := filepath.Join(base, "plain") // never git-inited
	state := filepath.Join(base, "state")
	f := newFixtureAt(t, plain, state, "ws")
	f.dispatch("s925a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	code, out, errMsg := runCmd(t, f)
	if code != 0 || errMsg != "" {
		t.Fatalf("code=%d err=%q", code, errMsg)
	}
	if !strings.Contains(out, "| 2026-12-01 | plain | s925a |") {
		t.Fatalf("the project column is not the current folder name:\n%s", out)
	}
}
