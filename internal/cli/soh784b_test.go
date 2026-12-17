package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-784: the dispatch sidecar records the verified effective effort of the
// dispatched worker, read from the roster column the pi spawn footer check (or
// model-set) wrote. A row without the column records no field.

const soh784bRosterHeader = "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"

// soh784bDispatchRow builds one dispatch roster row: the 16 base columns a
// fresh spawn writes (mcp last at column 15), padded to the effective-effort
// column 22 when effortEffective is not empty. The requested effort stays in
// column 14 whatever the effective effort is.
func soh784bDispatchRow(t *testing.T, name, kind, effort, effortEffective string) string {
	t.Helper()
	f := []string{name, "w0test:p0a", kind, "implementer", "openai", "0", "", "now", "gpt-5", "task", "implementer", "", "", "", effort, ""}
	if effortEffective != "" {
		for len(f) < 23 {
			f = append(f, "")
		}
		f[22] = effortEffective
	}
	return strings.Join(f, "\t")
}

func soh784bWriteRoster(t *testing.T, f *dispatchArrivalFixture, rows ...string) {
	t.Helper()
	body := soh784bRosterHeader + strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func soh784bSidecar(t *testing.T, out string) *jsonjs.Object {
	t.Helper()
	composed, ok := dispatchOutputField(t, out, "composed_prompt")
	if !ok {
		t.Fatalf("dispatch output has no composed prompt: %s", out)
	}
	raw, err := os.ReadFile(dispatch.DispatchSidecar(composed))
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		t.Fatalf("sidecar %q is not JSON: %v", raw, err)
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("sidecar %q is not an object", raw)
	}
	return obj
}

// [E1] A roster row carrying the column: dispatch writes the verified
// effective effort to the sidecar, and the requested effort keeps its meaning.
func TestSoh784DispatchSidecarRecordsEffortEffective(t *testing.T) {
	t.Cleanup(func() { dispatch.SetSidecarEffortEffective("") })
	f := newDispatchArrivalFixture(t, "working", 1, 2, "$CURRENT_PATHS", "0")
	soh784bWriteRoster(t, f, soh784bDispatchRow(t, "worker", "pi", "medium", "high"))
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	obj := soh784bSidecar(t, out)
	if got, _ := obj.Get("effort_effective"); got != "high" {
		t.Fatalf("effort_effective=%v, want high; sidecar=%s", got, out)
	}
	if got, _ := obj.Get("effort"); got != "medium" {
		t.Fatalf("effort=%v, want the requested medium; sidecar=%s", got, out)
	}
}

// [E2] A roster row without the column (every pre-SOH-784 and non-pi row):
// the sidecar records no effort_effective and the dispatch succeeds.
func TestSoh784DispatchSidecarOmitsEffortEffectiveWhenRosterHasNoColumn(t *testing.T) {
	t.Cleanup(func() { dispatch.SetSidecarEffortEffective("") })
	f := newDispatchArrivalFixture(t, "working", 1, 2, "$CURRENT_PATHS", "0")
	soh784bWriteRoster(t, f, soh784bDispatchRow(t, "worker", "codex", "high", ""))
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, out, stderr)
	}
	obj := soh784bSidecar(t, out)
	if _, present := obj.Get("effort_effective"); present {
		t.Fatalf("effort_effective recorded without a roster column; sidecar=%s", out)
	}
	if got, _ := obj.Get("effort"); got != "high" {
		t.Fatalf("effort=%v, want high; sidecar=%s", got, out)
	}
}

// soh784SpawnFixture mirrors the spawn package's pi spawn fixture: a fake
// herdr answering the fresh-spawn calls, with the given rules first.
func soh784SpawnFixture(t *testing.T, rules ...fakecli.Rule) (root, state string, env platform.Env, ctx *core.Config) {
	t.Helper()
	herdr.ResetCallerCheck()
	root = t.TempDir()
	cwd := filepath.Join(root, "repo")
	state = filepath.Join(root, "state")
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{cwd, state, bin, filepath.Join(root, "roles"), filepath.Join(root, "skill", "roles")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fakecli.Install(t, bin, "herdr", append(rules, soh784bFreshSpawnRules()...)); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "grok", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "roles", "worker.md"), []byte("---\nkind: grok\nmodel: grok-4.7\neffort: high\napprovals: ask\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The repository role fixtures travel with the fixture, resolved from the
	// package directory so the test does not retain a developer-machine path
	// nor depend on the suite's isolated cwd.
	sourceRoles := filepath.Join(testSkillDir(t), "roles")
	entries, err := os.ReadDir(sourceRoles)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sourceRoles, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "skill", "roles", entry.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env = platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["HOME"] = root
	env["USERPROFILE"] = root
	env["XDG_CONFIG_HOME"] = root
	env["SOHO_DIR"] = state
	env["HERDR_WORKSPACE_ID"] = "ws"
	env["SOHO_SKILL_DIR"] = filepath.Join(root, "skill")
	env["SOHO_ROLES"] = filepath.Join(root, "roles")
	env["SOHO_LANES"] = "off"
	env["SOHO_LAYOUT"] = "tab"
	env["SOHO_REGRID"] = "off"
	env["SOHO_WAIT_POLL_MS"] = "1"
	env["HERDR_ENV"] = "1"
	ctx = &core.Config{Entries: map[string]core.ConfigEntry{}}
	if err := os.MkdirAll(filepath.Join(state, "ws"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root, state, env, ctx
}

func soh784bFreshSpawnRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stdout: `{"result":{"started":true}}`},
		{Argv: []string{"agent", "get"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: "working\n"},
		{Argv: []string{"pane", "list"}, ArgvPrefix: true, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"pane", "layout"}, ArgvPrefix: true, Stdout: `{"result":{"layout":{"area":{"width":1000,"height":700},"panes":[{"pane_id":"p1","rect":{"x":0,"y":0,"width":1000,"height":700}}]}}`},
		{Argv: []string{"pane", "split"}, ArgvPrefix: true, Stdout: `{"result":{"pane":{"pane_id":"p2"}}}`},
		{Argv: []string{"pane", "close"}, ArgvPrefix: true},
		{Argv: []string{"tab", "create"}, ArgvPrefix: true, Stdout: `{"result":{"tab":{"tab_id":"t-herd","label":"herd"},"root_pane":{"pane_id":"p-new"}}}`},
		{Argv: []string{"tab", "get"}, ArgvPrefix: true, Stdout: `{"result":{"tab":{"tab_id":"t-herd","label":"herd"},"root_pane":{"pane_id":"p-root"}}}`},
		{Argv: []string{"tab", "rename"}, ArgvPrefix: true},
	}
}

func soh784bRunSpawn(t *testing.T, env platform.Env, ctx *core.Config, cwd string, args []string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := 0
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					code = e.Code
					return
				}
				panic(value)
			}
		}()
		spawn.CmdSpawn(args, ctx, env, cwd)
	}()
	return code, out.String(), errOut.String()
}

func soh784bRosterFields(t *testing.T, state, name string) []string {
	t.Helper()
	line := core.RosterLine(state, name)
	if line == "" {
		t.Fatalf("roster has no row for %q", name)
	}
	return strings.Split(line, "\t")
}

// [E1] A pi spawn whose footer shows a thinking level records it in the
// roster's effective-effort column, beside the spawn JSON that already
// reports it.
func TestSoh784PiSpawnRecordsFooterLevelInRoster(t *testing.T) {
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Stdout: "pi-model • high\n"},
	}
	root, state, env, ctx := soh784SpawnFixture(t, rules...)
	code, out, stderr := soh784bRunSpawn(t, env, ctx, filepath.Join(root, "repo"), []string{"worker", "--kind", "pi", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	fields := soh784bRosterFields(t, filepath.Join(state, "ws"), "worker")
	if len(fields) != 23 || fields[22] != "high" {
		t.Fatalf("worker row=%q, want 23 fields with %q at column 22", fields, "high")
	}
	if fields[14] != "medium" {
		t.Fatalf("requested effort column=%q, want the asked medium", fields[14])
	}
}

// [E2] A pi spawn whose footer shows no level records no column: the row
// keeps its pre-SOH-784 width and the spawn succeeds.
func TestSoh784PiSpawnWithoutFooterRecordsNoEffortEffectiveColumn(t *testing.T) {
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Stdout: "working\n"},
	}
	root, state, env, ctx := soh784SpawnFixture(t, rules...)
	code, out, stderr := soh784bRunSpawn(t, env, ctx, filepath.Join(root, "repo"), []string{"worker", "--kind", "pi", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	fields := soh784bRosterFields(t, filepath.Join(state, "ws"), "worker")
	if core.RosterEffortEffective(fields) != "" {
		t.Fatalf("footer-less pi spawn recorded an effective effort=%q", fields)
	}
	if len(fields) > 22 {
		t.Fatalf("footer-less pi spawn widened the row=%q", fields)
	}
}

// [E2] A non-pi worker never writes the column: the footer check is pi-only,
// so the row keeps its pre-SOH-784 width.
func TestSoh784NonPiSpawnRecordsNoEffortEffectiveColumn(t *testing.T) {
	root, state, env, ctx := soh784SpawnFixture(t)
	code, out, stderr := soh784bRunSpawn(t, env, ctx, filepath.Join(root, "repo"), []string{"worker", "--kind", "grok", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	fields := soh784bRosterFields(t, filepath.Join(state, "ws"), "worker")
	if core.RosterEffortEffective(fields) != "" {
		t.Fatalf("non-pi spawn recorded an effective effort=%q", fields)
	}
	if len(fields) > 22 {
		t.Fatalf("non-pi spawn widened the row=%q", fields)
	}
}

// model-set refreshes the column with the footer-verified thinking level on
// rows that carry it; a row older than the column keeps its width.
func TestSoh784ModelSetRefreshesEffortEffectiveColumn(t *testing.T) {
	modelSetShortClock(t)
	f := newCompactFixture(t, "pi", modelSetRules(modelSetScreen("(codex) gpt-6.2-sol", "high", "")))
	worker := strings.Join([]string{"worker", "p1", "pi", "implementer", "", "0", "/work", "now", "codex/old-model", "task", "implementer", "build", "", "native-args", "high", "", "", "", "", "", "", "", "medium"}, "\t")
	other := modelSetRow("other", "p2", "pi", "codex/other-model", "low")
	roster := modelSetHeader + worker + "\n" + other + "\n"
	if err := os.WriteFile(filepath.Join(f.root, "state", "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	if fields := strings.Split(worker, "\t"); len(fields) != 23 || fields[22] != "medium" {
		t.Fatalf("fixture worker row=%q, want 23 fields with medium at column 22", fields)
	}
	code, out, stderr := f.run(t, "model-set", "worker", "codex/gpt-6.2-sol")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	rows := core.RosterRows(filepath.Join(f.root, "state", "ws"))
	if len(rows) != 2 {
		t.Fatalf("roster rows=%d", len(rows))
	}
	got := strings.Split(rows[0], "\t")
	if len(got) != 23 || got[22] != "high" {
		t.Fatalf("worker row=%q, want column 22 refreshed to the verified level high", got)
	}
	if got[8] != "codex/gpt-6.2-sol" || got[14] != "high" {
		t.Fatalf("model or requested effort column changed=%q", got)
	}
	if otherRow := strings.Split(rows[1], "\t"); len(otherRow) != 15 || otherRow[14] != "low" {
		t.Fatalf("older row widened or changed=%q", otherRow)
	}
}
