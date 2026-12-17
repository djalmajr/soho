package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-769: `soho spawn --format concise|detailed` (default detailed) through
// one writer object (output.go) built at flag parse. Concise keeps only
// {name, role, kind, model, effort, status} plus warnings when non-empty;
// the detailed lines below are the byte-identical goldens captured on the
// pre-change baseline (report soh769a-impl-20261217T134727 capture logs) for
// every emitter path: fresh, reuse, gate reuse, busy lane, readopt and group
// reuse. The field sets are ported from refs/archive/20261216/soh591-format-concise.

func soh769RequireCode(t *testing.T, code int, stdout, stderr string, want int) {
	t.Helper()
	if code != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want %d", code, stdout, stderr, want)
	}
}

// TestSoh769FormatConciseFresh covers the fresh-spawn emitter: the concise
// line is exactly the field set and drops pane_id, family, created_pane,
// layout, placement, model_spec, model_choice, approvals and agent_args; the
// detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseFresh(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 0)
	want := `{"name":"worker","role":"worker","kind":"grok","model":"grok-4.7","effort":"high","status":"ready"}`
	if got := strings.TrimSpace(stdout); got != want {
		t.Fatalf("concise spawn JSON=%s, want %s", got, want)
	}
	for _, dropped := range []string{"pane_id", "family", "created_pane", "layout", "placement", "model_spec", "model_choice", "approvals", "agent_args"} {
		if strings.Contains(stdout, dropped) {
			t.Fatalf("concise spawn JSON carries %s: %s", dropped, stdout)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f2)
	code, detailed, stderr, _ := runCmdSpawn(t, f2, []string{"worker"})
	soh769RequireCode(t, code, detailed, stderr, 0)
	wantDetailed := `{"name":"worker","pane_id":"p-new","kind":"grok","role":"worker","family":"xai","created_pane":true,"layout":"split","placement":"herd","effort":"high","model":"grok-4.7","model_spec":"grok-4.7","model_choice":"default","approvals":"ask","agent_args":"--model grok-4.7 --reasoning-effort high","status":"ready"}`
	if got := strings.TrimSpace(detailed); got != wantDetailed {
		t.Fatalf("detailed spawn JSON=%s, want the baseline golden %s", got, wantDetailed)
	}
}

// TestSoh769FormatDetailedIsDefault proves the default and the explicit
// --format detailed produce the same spawn output.
func TestSoh769FormatDetailedIsDefault(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	code, plain, stderr, _ := runCmdSpawn(t, f, []string{"worker"})
	soh769RequireCode(t, code, plain, stderr, 0)

	f2 := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f2)
	code, explicit, stderr, _ := runCmdSpawn(t, f2, []string{"worker", "--format", "detailed"})
	soh769RequireCode(t, code, explicit, stderr, 0)

	if plain != explicit {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", plain, explicit)
	}
}

// TestSoh769FormatConciseReuse covers the reuse emitter (emitReuse through
// reuseSelected): the concise line keeps the next action's fields, the
// detailed control is the baseline golden.
func TestSoh769FormatConciseReuse(t *testing.T) {
	setup := func(t *testing.T) spawnFixture {
		t.Helper()
		f := newSpawnFixture(t, []fakecli.Rule{idleHerdrRule("review-2")})
		configureSpawnFixture(t, &f)
		f.env["SOHO_LANES"] = "on"
		f.roster(t, reuseLaneRow("review-2", f.cwd))
		return f
	}

	f := setup(t)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"reviewer", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 0)
	want := `{"name":"review-2","role":"reviewer","kind":"codex","model":"","effort":"high","status":"ready"}`
	if got := strings.TrimSpace(stdout); got != want {
		t.Fatalf("concise reuse JSON=%s, want %s", got, want)
	}
	for _, dropped := range []string{"pane_id", "family", "reused", "previous_role", "model_choice", "agent_args"} {
		if strings.Contains(stdout, dropped) {
			t.Fatalf("concise reuse JSON carries %s: %s", dropped, stdout)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := setup(t)
	code, detailed, stderr, _ := runCmdSpawn(t, f2, []string{"reviewer"})
	soh769RequireCode(t, code, detailed, stderr, 0)
	wantDetailed := `{"name":"review-2","pane_id":"w0test:p0a","kind":"codex","role":"reviewer","family":"openai","reused":true,"previous_role":"reviewer","effort":"high","model":"","model_choice":"default","agent_args":"","status":"ready"}`
	if got := strings.TrimSpace(detailed); got != wantDetailed {
		t.Fatalf("detailed reuse JSON=%s, want the baseline golden %s", got, wantDetailed)
	}
}

// TestSoh769FormatConciseBlockedReuse covers the gate-reuse emitter
// (gateReuseRow): the blocked-at-startup receipt exits 7 with the concise
// field set as its first line and the visible screen still printed after
// it; the detailed control is the baseline golden line.
func TestSoh769FormatConciseBlockedReuse(t *testing.T) {
	f := agyReuseFixture(t, agySignInScreen)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"implementer", "--kind", "agy", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 7)
	line, screen, ok := strings.Cut(stdout, "\n")
	if !ok {
		t.Fatalf("blocked reuse printed no screen after the JSON: %q", stdout)
	}
	want := `{"name":"implementer","role":"implementer","kind":"agy","model":"","effort":"high","status":"blocked_at_startup"}`
	if line != want {
		t.Fatalf("concise blocked-reuse JSON=%s, want %s", line, want)
	}
	if !strings.Contains(screen, "not signed in") {
		t.Fatalf("the screen after the concise JSON line is missing: %q", screen)
	}

	// Detailed control: the baseline golden line, byte for byte, with the
	// screen still printed after it.
	f2 := agyReuseFixture(t, agySignInScreen)
	code, detailed, stderr, _ := runCmdSpawn(t, f2, []string{"implementer", "--kind", "agy"})
	soh769RequireCode(t, code, detailed, stderr, 7)
	line, screen, ok = strings.Cut(detailed, "\n")
	if !ok {
		t.Fatalf("blocked reuse printed no screen after the JSON: %q", detailed)
	}
	wantDetailed := `{"name":"implementer","pane_id":"p-implementer","kind":"agy","role":"implementer","family":"google","reused":true,"previous_role":"implementer","effort":"high","model":"","agent_args":"","status":"blocked_at_startup","startup_evidence":{"state":"idle","reason":"sign-in-required","source":"visible"}}`
	if line != wantDetailed {
		t.Fatalf("detailed blocked-reuse JSON=%s, want the baseline golden %s", line, wantDetailed)
	}
	if !strings.Contains(screen, "not signed in") {
		t.Fatalf("the screen after the detailed JSON line is missing: %q", screen)
	}
}

// TestSoh769FormatConciseBusyLane covers the busy-lane emitter (busyLane):
// the full-lane busy receipt exits 10; under concise it is {name,status}
// with the lane dropped, and the detailed control keeps lane.
func TestSoh769FormatConciseBusyLane(t *testing.T) {
	setup := func(t *testing.T) spawnFixture {
		t.Helper()
		working := fakecli.Rule{Argv: []string{"agent", "get", "existing"}, Stdout: `{"result":{"agent":{"name":"existing","agent_status":"working"}}}`}
		f := laneModelFixtureWithCapacity(t, "1", "m1", "1", working)
		appendLaneIdleRow(t, f, "existing", "m1")
		return f
	}

	f := setup(t)
	code, stdout, stderr, _, _ := runLaneModelSpawn(t, f, []string{"scouter", "--mcp", "none", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 10)
	want := `{"name":"existing","status":"busy"}`
	if got := strings.TrimSpace(stdout); got != want {
		t.Fatalf("concise busy JSON=%s, want %s", got, want)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := setup(t)
	code, detailed, stderr, _, _ := runLaneModelSpawn(t, f2, []string{"scouter", "--mcp", "none"})
	soh769RequireCode(t, code, detailed, stderr, 10)
	wantDetailed := `{"status":"busy","lane":"build","name":"existing"}`
	if got := strings.TrimSpace(detailed); got != wantDetailed {
		t.Fatalf("detailed busy JSON=%s, want the baseline golden %s", got, wantDetailed)
	}
}

// TestSoh769FormatConciseReadopt covers the readopt emitter
// (tryReadoptReleasedWorker): the re-adopt receipt exits 0 with the concise
// field set; the detailed control is the baseline golden.
func TestSoh769FormatConciseReadopt(t *testing.T) {
	f := readoptFixture(t, "idle", "grok", "")
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--reuse", "--name", "build-2", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 0)
	want := `{"name":"build-2","role":"worker","kind":"grok","model":"grok-model","effort":"high","status":"reused"}`
	if got := strings.TrimSpace(stdout); got != want {
		t.Fatalf("concise readopt JSON=%s, want %s", got, want)
	}
	if strings.Contains(stdout, "pane_id") || strings.Contains(stdout, "readopted") {
		t.Fatalf("concise readopt JSON carries detailed fields: %s", stdout)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := readoptFixture(t, "idle", "grok", "")
	code, detailed, stderr, _ := runCmdSpawn(t, f2, []string{"worker", "--reuse", "--name", "build-2"})
	soh769RequireCode(t, code, detailed, stderr, 0)
	wantDetailed := `{"name":"build-2","pane_id":"ws:p2","kind":"grok","role":"worker","family":"xai","reused":true,"readopted":true,"effort":"high","model":"grok-model","model_choice":"default","approvals":"auto","mcp":"inherit","agent_args":"","status":"reused"}`
	if got := strings.TrimSpace(detailed); got != wantDetailed {
		t.Fatalf("detailed readopt JSON=%s, want the baseline golden %s", got, wantDetailed)
	}
}

// TestSoh769SpawnMismatchFormatConcise covers the group-reuse emitter
// (reportMismatch): the exit-13 idle-differ receipt takes the concise field
// set {name,status}; the detailed JSON keeps the session/requested pairs and
// the stderr diagnostic is unchanged.
func TestSoh769SpawnMismatchFormatConcise(t *testing.T) {
	setup := func(t *testing.T) spawnFixture {
		t.Helper()
		f := m1Fixture(t, "grok", "idle")
		f.ctx.Entries["lane_build_panes"] = core.ConfigEntry{Value: "1", Source: "project"}
		return f
	}

	f := setup(t)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--effort", "high", "--format", "concise"})
	soh769RequireCode(t, code, stdout, stderr, 13)
	if want := `{"name":"oldgrok","status":"kind-mismatch"}`; strings.TrimSpace(stdout) != want {
		t.Fatalf("concise exit-13 JSON=%s, want %s", strings.TrimSpace(stdout), want)
	}
	if !strings.Contains(stderr, "kind differs (grok vs codex)") {
		t.Fatalf("concise run lost the stderr diagnostic: %q", stderr)
	}

	// Detailed control: every baseline golden field, in the golden key
	// order; the fixture cwd makes the requested_cwd value the one variable
	// part, so the line is compared field by field.
	f2 := setup(t)
	code, detailed, stderr, _ := runCmdSpawn(t, f2, []string{"worker", "--effort", "high"})
	soh769RequireCode(t, code, detailed, stderr, 13)
	obj := parseOneSpawnJSONLine(t, detailed)
	wantKeys := []string{"status", "lane", "name", "session_kind", "requested_kind", "session_model", "requested_model", "session_approvals", "requested_approvals", "session_cwd", "requested_cwd"}
	if got := obj.Keys(); strings.Join(got, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("detailed exit-13 keys=%v, want %v; line=%s", got, wantKeys, detailed)
	}
	for key, want := range map[string]any{
		"status":              "kind-mismatch",
		"lane":                "build",
		"name":                "oldgrok",
		"session_kind":        "grok",
		"requested_kind":      "codex",
		"session_model":       "grok-4.7",
		"requested_model":     "",
		"session_approvals":   "full",
		"requested_approvals": "ask",
		"session_cwd":         "/tmp/work",
		"requested_cwd":       f2.cwd,
	} {
		spawnOneLineField(t, obj, key, want)
	}
}

// TestSoh769RefusesInvalidFormat proves an invalid --format exits 2 with the
// fixed message before any effect: no transport call and no roster row.
func TestSoh769RefusesInvalidFormat(t *testing.T) {
	for _, value := range []string{"banana", ""} {
		f := newSpawnFixture(t, nil)
		code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker", "--format", value})
		if code != 2 {
			t.Fatalf("--format %q: exit=%d message=%q, want 2", value, code, message)
		}
		if !strings.Contains(message, "--format must be concise or detailed") {
			t.Fatalf("--format %q: message=%q lacks the fixed cause", value, message)
		}
		if len(calls) != 0 {
			t.Fatalf("--format %q: spawn reached the transport before refusing: %#v", value, calls)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "agents.tsv")); !os.IsNotExist(err) {
			t.Fatalf("--format %q: the refusal still wrote a roster: %v", value, err)
		}
	}
}

// TestSoh769ConciseProjectionWarnings pins the writer's projection rules:
// warnings is kept only when present and non-empty, the detailed format
// returns the object unchanged, and the keys come out in the fixed order.
func TestSoh769ConciseProjectionWarnings(t *testing.T) {
	detailed := jsonjs.O("name", "w", "agent_args", "--long", "status", "ready", "warnings", []any{"one warning"})
	got := jsonjs.Stringify(conciseSpawnObject(detailed))
	if want := `{"name":"w","status":"ready","warnings":["one warning"]}`; got != want {
		t.Fatalf("projection=%s, want %s", got, want)
	}
	empty := jsonjs.O("name", "w", "status", "ready", "warnings", []any{})
	if got := jsonjs.Stringify(conciseSpawnObject(empty)); got != `{"name":"w","status":"ready"}` {
		t.Fatalf("empty warnings projection=%s, want the field omitted", got)
	}
	emptyStrings := jsonjs.O("name", "w", "status", "ready", "warnings", []string{})
	if got := jsonjs.Stringify(conciseSpawnObject(emptyStrings)); got != `{"name":"w","status":"ready"}` {
		t.Fatalf("empty []string warnings projection=%s, want the field omitted", got)
	}
	// The zero writer (no --format) and the explicit detailed writer return
	// the object unchanged: detailed byte identity lives here.
	out := jsonjs.O("name", "w", "pane_id", "p", "status", "ready")
	if w := (spawnWriter{}); w.object(out) != out {
		t.Fatal("the zero writer changed the detailed object")
	}
	if w := (spawnWriter{format: "detailed"}); w.object(out) != out {
		t.Fatal("the detailed writer changed the object")
	}
	if w := (spawnWriter{format: "concise"}); jsonjs.Stringify(w.object(out)) != `{"name":"w","status":"ready"}` {
		t.Fatalf("the concise writer dropped or reordered fields: %s", jsonjs.Stringify(w.object(out)))
	}
}
