package core

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// orphanFixture builds a hermetic env: a state dir with the given roster and
// released-panes rows, a fake herdr answering the agent list and the
// workspace pane list, and the orchestrator pane from env (when set).
func orphanFixture(t *testing.T, rosterRows, releasedRows []string, agentsJSON, panesJSON, orchestratorPane string) (platform.Env, *Config, string) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["SOHO_SKILL_DIR"] = testSkillDir(t)
	env["HERDR_WORKSPACE_ID"] = "ws"
	env["SOHO_DIR"] = filepath.Join(root, "state")
	env["HOME"] = filepath.Join(root, "home")
	env["USERPROFILE"] = env.Get("HOME")
	env["XDG_CONFIG_HOME"] = filepath.Join(root, "config")
	if orchestratorPane != "" {
		env["HERDR_PANE_ID"] = orchestratorPane
	}
	bin := t.TempDir()
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":` + agentsJSON + `}}`},
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":` + panesJSON + `}}`},
	}
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	env["PATH"] = bin
	env["SOHO_FAKECLI_CONFIG"] = bin
	ctx := LoadConfig(env, cwd)
	state := StateDir(&ctx, env, cwd)
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n"
	if len(rosterRows) > 0 {
		roster += strings.Join(rosterRows, "\n") + "\n"
	}
	if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	released := "# name\tpane\tkind\treleased\n"
	if len(releasedRows) > 0 {
		released += strings.Join(releasedRows, "\n") + "\n"
	}
	if err := os.WriteFile(filepath.Join(state, "released-panes.tsv"), []byte(released), 0o600); err != nil {
		t.Fatal(err)
	}
	return env, &ctx, cwd
}

func TestOrphansOfMatchesOnlyReleasedPanes(t *testing.T) {
	agents := `[{"name":"review-3","pane_id":"ws:p2","agent_status":"idle"},{"name":"review-4","pane_id":"ws:p3","agent_status":"working"},{"name":"build","pane_id":"ws:p4","agent_status":"done"},{"name":"stray","pane_id":"ws:p5","agent_status":"idle"},{"name":"other-ws-review","pane_id":"w9:p1","agent_status":"idle"},{"name":"rostered","pane_id":"ws:p1","agent_status":"idle"},{"name":"orch","pane_id":"ws:p0","agent_status":"idle"},{"name":"no-pane","agent_status":"idle"}]`
	panes := `[{"pane_id":"ws:p0"},{"pane_id":"ws:p1"},{"pane_id":"ws:p2"},{"pane_id":"ws:p3"},{"pane_id":"ws:p4"},{"pane_id":"ws:p5"}]`
	released := []string{"review-3\tws:p2\tgrok\t20261001T000000", "build\tws:p4\tgrok\t20261001T000000"}
	env, ctx, cwd := orphanFixture(t, []string{"rostered\tws:p1\tgrok\treviewer\txai\t1\t/repo\tnow\tm\tfull\treviewer\treview"}, released, agents, panes, "ws:p0")
	got := Orphans(ctx, env, cwd)
	// review-4 (a lane-shaped name) is not an orphan: it is not a pane this
	// project released.
	want := []Orphan{{Name: "build", Pane: "ws:p4", State: "done"}, {Name: "review-3", Pane: "ws:p2", State: "idle"}}
	if len(got) != len(want) {
		t.Fatalf("orphans=%#v want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("orphans=%#v want %#v", got, want)
		}
	}
}

func TestOrphansOfSameNameOtherPaneIsNotAnOrphan(t *testing.T) {
	// The registry matches pane and name together: an agent with a released
	// name in a different pane is not an orphan.
	agents := `[{"name":"review-3","pane_id":"ws:p9","agent_status":"idle"}]`
	panes := `[{"pane_id":"ws:p2"},{"pane_id":"ws:p9"}]`
	released := []string{"review-3\tws:p2\tgrok\t20261001T000000"}
	env, ctx, cwd := orphanFixture(t, nil, released, agents, panes, "")
	if got := Orphans(ctx, env, cwd); len(got) != 0 {
		t.Fatalf("same name in another pane counted as orphan: %#v", got)
	}
}

func TestOrphansOfReleasedRosterAndOrchestratorPanesAreNotOrphans(t *testing.T) {
	agents := `[{"name":"review","pane_id":"ws:p0","agent_status":"idle"},{"name":"review-2","pane_id":"ws:p1","agent_status":"idle"}]`
	panes := `[{"pane_id":"ws:p0"},{"pane_id":"ws:p1"},{"pane_id":"ws:p2"}]`
	released := []string{"review\tws:p0\tgrok\t20261001T000000", "review-2\tws:p1\tgrok\t20261001T000000"}
	env, ctx, cwd := orphanFixture(t, []string{"review-2\tws:p1\tgrok\treviewer\txai\t1\t/repo\tnow\tm\tfull\treviewer\treview"}, released, agents, panes, "ws:p0")
	if got := Orphans(ctx, env, cwd); len(got) != 0 {
		t.Fatalf("the orchestrator's or a roster's pane counted as orphan: %#v", got)
	}
}

func TestOrphansOfForeignWorkspaceIsNotAnOrphan(t *testing.T) {
	agents := `[{"name":"review","pane_id":"w9:p1","agent_status":"idle"}]`
	panes := `[{"pane_id":"ws:p1"}]`
	released := []string{"review\tw9:p1\tgrok\t20261001T000000"}
	env, ctx, cwd := orphanFixture(t, nil, released, agents, panes, "")
	if got := Orphans(ctx, env, cwd); len(got) != 0 {
		t.Fatalf("foreign workspace agent counted as orphan: %#v", got)
	}
}

func TestFindOrphanReportsTheReleasedPaneOnly(t *testing.T) {
	agents := `[{"name":"review-3","pane_id":"ws:p2","agent_status":"idle"}]`
	panes := `[{"pane_id":"ws:p2"}]`
	released := []string{"review-3\tws:p2\tgrok\t20261001T000000"}
	env, ctx, cwd := orphanFixture(t, nil, released, agents, panes, "")
	orphan, ok := FindOrphan("review-3", ctx, env, cwd)
	if !ok || orphan.Pane != "ws:p2" || orphan.State != "idle" {
		t.Fatalf("FindOrphan(review-3)=%#v ok=%v", orphan, ok)
	}
	// The same name released in another pane is a different row, not this
	// live agent.
	env2, ctx2, cwd2 := orphanFixture(t, nil, []string{"review-3\tws:p5\tgrok\t20261001T000000"}, agents, `[{"pane_id":"ws:p2"},{"pane_id":"ws:p5"}]`, "")
	if _, ok := FindOrphan("review-3", ctx2, env2, cwd2); ok {
		t.Fatal("the released name in another pane is not the live agent")
	}
	if _, ok := FindOrphan("review-4", ctx, env, cwd); ok {
		t.Fatal("a name without a live agent is not an orphan")
	}
}

func TestOrphansOfFailedPaneListClassifiesNothing(t *testing.T) {
	// A failing pane list (no matching rule: exit 127) reads as no workspace
	// pane, so the live agent is not an orphan rather than a false positive.
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["SOHO_SKILL_DIR"] = testSkillDir(t)
	env["HERDR_WORKSPACE_ID"] = "ws"
	env["SOHO_DIR"] = filepath.Join(root, "state")
	env["HOME"] = filepath.Join(root, "home")
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[{"name":"review","pane_id":"ws:p1","agent_status":"idle"}]}}`}}); err != nil {
		t.Fatal(err)
	}
	env["PATH"] = bin
	env["SOHO_FAKECLI_CONFIG"] = bin
	ctx := LoadConfig(env, cwd)
	state := StateDir(&ctx, env, cwd)
	if err := os.WriteFile(filepath.Join(state, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\nreview\tws:p1\tgrok\t20261001T000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Orphans(&ctx, env, cwd); len(got) != 0 {
		t.Fatalf("failed pane list classified an orphan: %#v", got)
	}
}

// releasedPanesWriteFixture is a hermetic state dir with a fake herdr whose
// `pane get` answers the pruning probe: okPanes stay, gonePanes report
// pane_not_found, and every other pane fails with a non-not-found error.
func releasedPanesWriteFixture(t *testing.T, okPanes, gonePanes []string) (platform.Env, *Config, string, string) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["SOHO_SKILL_DIR"] = testSkillDir(t)
	env["HERDR_WORKSPACE_ID"] = "ws"
	env["SOHO_DIR"] = filepath.Join(root, "state")
	env["HOME"] = filepath.Join(root, "home")
	env["USERPROFILE"] = env.Get("HOME")
	env["XDG_CONFIG_HOME"] = filepath.Join(root, "config")
	bin := t.TempDir()
	rules := []fakecli.Rule{}
	for _, pane := range okPanes {
		rules = append(rules, fakecli.Rule{Argv: []string{"pane", "get", pane}, Stdout: `{"result":{"pane":{"pane_id":"` + pane + `"}}}`})
	}
	for _, pane := range gonePanes {
		rules = append(rules, fakecli.Rule{Argv: []string{"pane", "get", pane}, Stderr: `{"error":{"code":"pane_not_found","message":"gone"}}`, Code: 1})
	}
	rules = append(rules, fakecli.Rule{AnyArgs: true, Stderr: `{"error":{"code":"boom","message":"down"}}`, Code: 1})
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	env["PATH"] = bin
	env["SOHO_FAKECLI_CONFIG"] = bin
	oldNow := platform.Now
	platform.Now = func() time.Time { return time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { platform.Now = oldNow })
	ctx := LoadConfig(env, cwd)
	state := StateDir(&ctx, env, cwd)
	return env, &ctx, cwd, state
}

func writeFixtureRows(t *testing.T, state string, rows []string) {
	t.Helper()
	released := "# name\tpane\tkind\treleased\n"
	if len(rows) > 0 {
		released += strings.Join(rows, "\n") + "\n"
	}
	if err := os.WriteFile(filepath.Join(state, "released-panes.tsv"), []byte(released), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFixtureRows(t *testing.T, state string) []ReleasedPane {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(state, "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) == 0 || lines[0] != "# name\tpane\tkind\treleased" {
		t.Fatalf("registry header missing: %q", raw)
	}
	rows := make([]ReleasedPane, 0, len(lines)-1)
	for _, line := range lines[1:] {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		row := ReleasedPane{Name: f[0], Pane: f[1], Kind: f[2], Released: f[3]}
		if len(f) > 4 && f[4] != "" {
			if decoded, err := base64.StdEncoding.DecodeString(f[4]); err == nil {
				row.Row = string(decoded)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func TestReleasedPanesRecordAndForget(t *testing.T) {
	env, ctx, cwd, state := releasedPanesWriteFixture(t, []string{"ws:p2"}, nil)
	ReleasedPanesRecord(ctx, env, cwd, "review-3", "ws:p2", "grok")
	want := []ReleasedPane{{Name: "review-3", Pane: "ws:p2", Kind: "grok", Released: "20261001T120000"}}
	if got := readFixtureRows(t, state); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("record=%#v want %#v", got, want)
	}
	// A repeated release of the same (name, pane) refreshes the row, it does
	// not duplicate it.
	ReleasedPanesRecord(ctx, env, cwd, "review-3", "ws:p2", "grok")
	if got := readFixtureRows(t, state); len(got) != 1 || got[0] != want[0] {
		t.Fatalf("repeat record=%#v want %#v", got, want)
	}
	// A pane re-rostered by a spawn is forgotten.
	ReleasedPanesForget(ctx, env, cwd, "ws:p2")
	if got := readFixtureRows(t, state); len(got) != 0 {
		t.Fatalf("forget=%#v want none", got)
	}
}

func TestReleasedStoredRowRoundTrip(t *testing.T) {
	// The roster line kept at release is the registry's fifth column,
	// base64.StdEncoding (no tabs or newlines), and reads back decoded.
	env, ctx, cwd, state := releasedPanesWriteFixture(t, []string{"ws:p2", "ws:p3"}, nil)
	row := "review-3\tws:p2\tgrok\tworker\txai\t0\t/repo\tnow\tm\tfull\tworker\tbuild\t\targs\thigh\tinherit\t18099"
	ReleasedPanesRecord(ctx, env, cwd, "review-3", "ws:p2", "grok", row)
	got := ReleasedPanes(ctx, env, cwd)
	if len(got) != 1 || got[0].Row != row {
		t.Fatalf("recorded row=%#v want Row %q", got, row)
	}
	raw, err := os.ReadFile(filepath.Join(state, releasedPanesFile))
	if err != nil {
		t.Fatal(err)
	}
	var dataLines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			dataLines = append(dataLines, line)
		}
	}
	if len(dataLines) != 1 {
		t.Fatalf("registry=%q want one data row", raw)
	}
	f := strings.Split(dataLines[0], "\t")
	if len(f) != 5 || f[4] != base64.StdEncoding.EncodeToString([]byte(row)) {
		t.Fatalf("registry line=%q want 5 columns with the row base64-encoded", dataLines[0])
	}
	if decoded, err := base64.StdEncoding.DecodeString(f[4]); err != nil || string(decoded) != row {
		t.Fatalf("fifth column decodes to %q (err=%v), want %q", decoded, err, row)
	}
	// The error-returning variant stores the row the same way.
	row2 := "review-4\tws:p3\tgrok\tworker\txai\t0\t/repo\tnow\tm\tfull\tworker\tbuild\t\t\thigh\tinherit"
	if err := ReleasedPanesRecordErr(ctx, env, cwd, "review-4", "ws:p3", "grok", row2); err != nil {
		t.Fatal(err)
	}
	got = ReleasedPanes(ctx, env, cwd)
	if len(got) != 2 || got[0].Row != row || got[1].Row != row2 {
		t.Fatalf("rows=%#v want stored rows %q and %q", got, row, row2)
	}
}

func TestReleasedPanesOldAndUndecodableRowsReadEmptyRow(t *testing.T) {
	// E5 (boundary): an old four-column row and a row whose fifth column is
	// not base64 both read with an empty Row; a valid fifth column decodes.
	env, ctx, cwd, _ := releasedPanesWriteFixture(t, nil, nil)
	state := StateDirPath(ctx, env, cwd)
	good := "good\tws:p3\tgrok\t20261001T000000\t" + base64.StdEncoding.EncodeToString([]byte("good\tws:p3\tgrok\tworker"))
	writeFixtureRows(t, state, []string{
		"old\tws:p1\tgrok\t20261001T000000",
		"bad\tws:p2\tgrok\t20261001T000000\t%%%not-base64%%%",
		good,
	})
	got := ReleasedPanes(ctx, env, cwd)
	if len(got) != 3 {
		t.Fatalf("rows=%#v want 3", got)
	}
	if got[0].Row != "" || got[1].Row != "" {
		t.Fatalf("old/undecodable rows kept a Row: %#v", got)
	}
	if got[2].Row != "good\tws:p3\tgrok\tworker" {
		t.Fatalf("valid row decoded to %q", got[2].Row)
	}
}

func TestReleasedPanesRecordErrReportsWriteFailure(t *testing.T) {
	// A directory at the registry file path makes the atomic write fail; the
	// error-returning operation reports it instead of panicking and leaves
	// the registry untouched.
	env, ctx, cwd, state := releasedPanesWriteFixture(t, nil, nil)
	if err := os.MkdirAll(filepath.Join(state, releasedPanesFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := ReleasedPanesRecordErr(ctx, env, cwd, "worker", "ws:p2", "pi"); err == nil {
		t.Fatal("a failed registry write returned no error")
	}
	info, err := os.Lstat(filepath.Join(state, releasedPanesFile))
	if err != nil || !info.IsDir() {
		t.Fatalf("failed write replaced the registry destination: info=%v err=%v", info, err)
	}
}

func TestReleasedPanesRecordErrWritesNormally(t *testing.T) {
	env, ctx, cwd, state := releasedPanesWriteFixture(t, []string{"ws:p2"}, nil)
	if err := ReleasedPanesRecordErr(ctx, env, cwd, "worker", "ws:p2", "pi"); err != nil {
		t.Fatal(err)
	}
	want := ReleasedPane{Name: "worker", Pane: "ws:p2", Kind: "pi", Released: "20261001T120000"}
	if got := readFixtureRows(t, state); len(got) != 1 || got[0] != want {
		t.Fatalf("record=%#v want %#v", got, want)
	}
}

func TestReleasedPanesWritePrunesGonePanes(t *testing.T) {
	// A row whose pane is gone (pane_not_found) is pruned on the next write;
	// a row whose pane get fails for any other cause is kept.
	env, ctx, cwd, state := releasedPanesWriteFixture(t, nil, []string{"ws:pGone"})
	writeFixtureRows(t, state, []string{
		"keep\tws:ok\tgrok\t20261001T000000",
		"gone\tws:pGone\tgrok\t20261001T000000",
		"down\tws:down\tgrok\t20261001T000000",
	})
	ReleasedPanesRecord(ctx, env, cwd, "fresh", "ws:fresh", "grok")
	got := readFixtureRows(t, state)
	want := []ReleasedPane{
		{Name: "keep", Pane: "ws:ok", Kind: "grok", Released: "20261001T000000"},
		{Name: "down", Pane: "ws:down", Kind: "grok", Released: "20261001T000000"},
		{Name: "fresh", Pane: "ws:fresh", Kind: "grok", Released: "20261001T120000"},
	}
	if len(got) != len(want) {
		t.Fatalf("prune=%#v want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("prune=%#v want %#v", got, want)
		}
	}
}

func TestReleasedPanesWriteRefusesUnreadableRegistry(t *testing.T) {
	env, ctx, cwd, state := releasedPanesWriteFixture(t, []string{"ws:p2"}, nil)
	writeFixtureRows(t, state, []string{"old\tws:p2\tgrok\t20261001T120000"})
	path := filepath.Join(state, releasedPanesFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	releaseReadDenial := testutil.DenyFileReads(t, path)
	writeErr := releasedPanesWriteErr(ctx, env, cwd, func(rows []ReleasedPane) []ReleasedPane {
		return append(rows, ReleasedPane{Name: "new", Pane: "ws:p2", Kind: "grok", Released: "20261001T120001"})
	})
	releaseReadDenial()
	if writeErr == nil {
		t.Fatal("an unreadable registry was treated as empty and rewritten")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("registry changed after the refused write:\n%q\nwant:\n%q", after, before)
	}
}

func TestReleasedPanesRecordRefusesUnreadableRegistry(t *testing.T) {
	env, ctx, cwd, state := releasedPanesWriteFixture(t, []string{"ws:p2"}, nil)
	writeFixtureRows(t, state, []string{"old\tws:p2\tgrok\t20261001T120000"})
	path := filepath.Join(state, releasedPanesFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	deny := testutil.DenyFileReads(t, path)
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		ReleasedPanesRecord(ctx, env, cwd, "new", "ws:p2", "grok")
	}()
	deny()
	exit, ok := recovered.(*platform.ExitError)
	if !ok || exit.Code != 4 || !exit.Friction {
		t.Fatalf("released-panes read failure recovered as %#v; want a friction exit 4", recovered)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("registry changed after the refusal: %q", after)
	}
}

func TestReleasedPanesRefusedInsideSkill(t *testing.T) {
	// Like the other state files, the registry refuses to be written inside
	// the skill dir; the refusal dies before anything is written.
	env, ctx, cwd, _ := releasedPanesWriteFixture(t, nil, nil)
	env["SOHO_DIR"] = env.Get("SOHO_SKILL_DIR")
	_, ok := func() (_ []string, ok bool) {
		defer func() {
			if value := recover(); value != nil {
				if exit, is := value.(*platform.ExitError); is && exit.Code == 2 {
					ok = true
				} else {
					t.Fatalf("unexpected panic: %#v", value)
				}
			}
		}()
		ReleasedPanesRecord(ctx, env, cwd, "review-3", "ws:p2", "grok")
		return nil, false
	}()
	if !ok {
		t.Fatal("the record did not die with the skill-dir refusal")
	}
	skillState := filepath.Join(env.Get("SOHO_SKILL_DIR"), "ws")
	if _, err := os.Stat(filepath.Join(skillState, "released-panes.tsv")); !os.IsNotExist(err) {
		t.Fatalf("the refusal wrote a registry file: %v", err)
	}
}
