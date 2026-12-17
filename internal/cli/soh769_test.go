package cli

// SOH-769: `soho dispatch --format concise|detailed` (default detailed)
// through one writer object (dispatch_output.go) built at flag parse and
// handed only to the emit seams. Concise keeps {agent, wait_status, report}
// plus verdict, findings and warnings when present and non-empty, in that
// order; the detailed lines below are the byte-identical goldens captured on
// the pre-change baseline (HEAD before the stage-b edits; capture logs
// soh769b-impl-20261217T145018.md.capture*.log) for every emitter path:
// sent with --no-wait, waited and done, duplicate, not received, blocked and
// write error. The field sets are ported from refs/archive/
// 20261216/soh591-format-concise.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The baseline goldens, normalized with $ROOT for the fixture root and a
// held composition stamp (pinnedFixtureEpoch).
const (
	soh769GoldSubmitted = `{"wait_status":"submitted","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0}`
	soh769GoldDone      = `{"wait_status":"done","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":true,"verdict":"pass","findings":0,"severity":{"P0":0,"P1":0,"P2":0,"P3":0},"verdict_effective":"pass","env":2,"auto_approved":0}`
	soh769GoldDuplicate = `{"wait_status":"duplicate","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0,"duplicate_of":"$ROOT/state/ws/briefs/worker-20260929T000000.md"}`
	soh769GoldNotRecv   = `{"wait_status":"not-received","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false}`
	soh769GoldBlocked   = `{"wait_status":"blocked","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"auto_approved":0,"cause":"codex-hooks-review"}`
	soh769GoldWriteErr  = `{"wait_status":"error","agent":"worker","role":"implementer","kind":"codex","composed_prompt":"$ROOT/state/ws/briefs/worker-20260929T000000.md","report":"$ROOT/state/ws/reports/worker-20260929T000000.md","task_report":"$ROOT/state/ws/reports/worker-20260929T000000.current.md","report_exists":false,"raw":"uncertain transport failure"}`
)

// soh769Report is the held-stamp report path the goldens name.
const soh769Report = "$ROOT/state/ws/reports/worker-20260929T000000.md"

func soh769Normalize(t *testing.T, root, out string) string {
	t.Helper()
	return strings.ReplaceAll(strings.TrimSpace(out), root, "$ROOT")
}

// soh769RequireLine fails unless the normalized stdout is exactly want.
func soh769RequireLine(t *testing.T, root, out, want, path string) {
	t.Helper()
	if got := soh769Normalize(t, root, out); got != want {
		t.Fatalf("%s JSON line=%s, want %s", path, got, want)
	}
}

// soh769HeldFixture installs the held composition clock over a fresh
// arrival fixture so the composed stamp is the golden's.
func soh769HeldFixture(t *testing.T, f *dispatchArrivalFixture) {
	t.Helper()
	holdComposedStampSecond(t, filepath.Join(f.state, "ws"), pinnedFixtureEpoch)
}

// TestSoh769FormatConciseSubmittedNoWait covers the sent-with---no-wait
// emitter: the concise line is exactly {agent, wait_status, report} and
// drops role, kind, composed_prompt, task_report, report_exists and
// auto_approved; the detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseSubmittedNoWait(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	want := `{"agent":"worker","wait_status":"submitted","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise submitted")
	for _, dropped := range []string{"role", "kind", "composed_prompt", "task_report", "report_exists", "auto_approved"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise submitted JSON carries %s: %s", dropped, out)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldSubmitted, "detailed submitted")
}

// TestSoh769DetailedIsDefault proves the default and the explicit
// --format detailed produce the same dispatch output on the submitted path.
func TestSoh769DetailedIsDefault(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f)
	code, plain, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, plain, stderr)
	}

	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	soh769HeldFixture(t, f2)
	code, explicit, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, explicit, stderr)
	}

	// The two fixtures have their own roots; the comparison is byte for byte
	// modulo the root each line carries.
	if got, want := soh769Normalize(t, f.root, plain), soh769Normalize(t, f2.root, explicit); got != want {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", got, want)
	}
}

// TestSoh769FormatConciseWaitedDone covers the waited-and-done emitter: the
// concise line keeps the report's verdict and findings and drops severity,
// verdict_effective and env; the detailed control is the baseline golden.
func TestSoh769FormatConciseWaitedDone(t *testing.T) {
	run := func(t *testing.T, format string) (string, string, string) {
		t.Helper()
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		soh769HeldFixture(t, f)
		previous := dispatchWaitFor
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			raw, err := os.ReadFile(filepath.Join(sd, "last-report-worker"))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{strings.TrimSpace(string(raw))} {
				if err := os.WriteFile(p, []byte("findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [env] no ports; host: go test ./...\n- [env] no Windows; host: Windows CI\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			return previous(agents, sd, ctx, env, timeout, any, cwd)
		}
		t.Cleanup(func() { dispatchWaitFor = previous })
		args := []string{"worker", f.brief, "--timeout", "15000"}
		if format != "" {
			args = append(args, "--format", format)
		}
		code, out, stderr := f.run(t, args...)
		if code != 0 {
			t.Fatalf("format=%q code=%d out=%s stderr=%s", format, code, out, stderr)
		}
		return f.root, out, stderr
	}

	root, out, _ := run(t, "concise")
	want := `{"agent":"worker","wait_status":"done","report":"` + soh769Report + `","verdict":"pass","findings":0}`
	soh769RequireLine(t, root, out, want, "concise done")
	for _, dropped := range []string{"severity", "verdict_effective", "env", "role", "kind", "composed_prompt", "task_report"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise done JSON carries %s: %s", dropped, out)
		}
	}

	root, detailed, _ := run(t, "detailed")
	soh769RequireLine(t, root, detailed, soh769GoldDone, "detailed done")
}

// TestSoh769FormatConciseDuplicate covers the duplicate emitter: the
// concise line is {agent, wait_status, report} and drops duplicate_of; the
// detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseDuplicate(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_WAIT_POLL_MS"] = "50"
	soh769HeldFixture(t, f)
	firstDispatch(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "duplicate" {
		t.Fatalf("wait_status=%s, want duplicate (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"duplicate","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise duplicate")
	if strings.Contains(out, "duplicate_of") {
		t.Fatalf("concise duplicate JSON carries duplicate_of: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_WAIT_POLL_MS"] = "50"
	soh769HeldFixture(t, f2)
	firstDispatch(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldDuplicate, "detailed duplicate")
}

// TestSoh769FormatConciseNotReceived covers the not-received emitter: the
// receipt exits 15; the concise line is {agent, wait_status, report}; the
// detailed control is the baseline golden byte for byte.
func TestSoh769FormatConciseNotReceived(t *testing.T) {
	f := newDispatchArrivalFixture(t, "working", 5, 5, "old prompt from another dispatch\n", "0")
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "not-received" {
		t.Fatalf("wait_status=%s, want not-received (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"not-received","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise not-received")
	for _, dropped := range []string{"role", "kind", "composed_prompt", "task_report", "report_exists"} {
		if strings.Contains(out, dropped) {
			t.Fatalf("concise not-received JSON carries %s: %s", dropped, out)
		}
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "working", 5, 5, "old prompt from another dispatch\n", "0")
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldNotRecv, "detailed not-received")
}

// TestSoh769FormatConciseBlocked covers the codex-hooks-review blocked
// emitter: the receipt exits 7; the concise line is {agent, wait_status,
// report} and drops cause; the detailed control is the baseline golden.
func TestSoh769FormatConciseBlocked(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0", fakecli.Rule{Argv: dispatchVisibleRead, Stdout: dispatchHooksMenuScreen})
	f.env["SOHO_HOOKS_REVIEW"] = "block"
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 7 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "blocked" {
		t.Fatalf("wait_status=%s, want blocked (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"blocked","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise blocked")
	if strings.Contains(out, "codex-hooks-review") {
		t.Fatalf("concise blocked JSON carries cause: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0", fakecli.Rule{Argv: dispatchVisibleRead, Stdout: dispatchHooksMenuScreen})
	f2.env["SOHO_HOOKS_REVIEW"] = "block"
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 7 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldBlocked, "detailed blocked")
}

// TestSoh769FormatConciseWriteError covers the write-error emitter: the
// refused-transport receipt exits 4; the concise line is {agent,
// wait_status, report} and drops raw; the detailed control is the baseline
// golden byte for byte.
func TestSoh769FormatConciseWriteError(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	refuseDispatchTransport(t, f)
	soh769HeldFixture(t, f)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--format", "concise")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if got := dispatchOutputStatus(t, out); got != "error" {
		t.Fatalf("wait_status=%s, want error (out=%s)", got, out)
	}
	want := `{"agent":"worker","wait_status":"error","report":"` + soh769Report + `"}`
	soh769RequireLine(t, f.root, out, want, "concise write-error")
	if strings.Contains(out, "uncertain transport failure") {
		t.Fatalf("concise write-error JSON carries raw: %s", out)
	}

	// Detailed control: the baseline golden, byte for byte.
	f2 := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f2.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	refuseDispatchTransport(t, f2)
	soh769HeldFixture(t, f2)
	code, detailed, stderr := f2.run(t, "worker", f2.brief, "--no-wait", "--format", "detailed")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, detailed, stderr)
	}
	soh769RequireLine(t, f2.root, detailed, soh769GoldWriteErr, "detailed write-error")
}

// TestSoh769RefusesInvalidFormat proves an invalid --format exits 2 with the
// fixed message before any effect: no task file, no composed brief and no
// transport send.
func TestSoh769RefusesInvalidFormat(t *testing.T) {
	for _, value := range []string{"banana", ""} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		code, out, errText := f.run(t, "worker", f.brief, "--format", value)
		if code != 2 {
			t.Fatalf("--format %q: exit=%d out=%s stderr=%s, want 2", value, code, out, errText)
		}
		if !strings.Contains(errText, "--format must be concise or detailed") {
			t.Fatalf("--format %q: stderr=%q lacks the fixed cause", value, errText)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "task-worker")); !os.IsNotExist(err) {
			t.Fatalf("--format %q: the refusal still wrote a task file: %v", value, err)
		}
		entries, err := os.ReadDir(filepath.Join(f.state, "ws", "briefs"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "worker-") && strings.HasSuffix(e.Name(), ".md") {
				t.Fatalf("--format %q: the refusal still composed a brief: %s", value, e.Name())
			}
		}
		if got := soh769PromptCalls(t, f); got != 0 {
			t.Fatalf("--format %q: the dispatch reached the transport before refusing: %d prompt calls", value, got)
		}
	}
	// A missing value refuses the same way, before any effect.
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	code, out, errText := f.run(t, "worker", f.brief, "--format")
	if code != 2 || !strings.Contains(errText, "--format expects a value") {
		t.Fatalf("--format without a value: exit=%d out=%s stderr=%s, want 2", code, out, errText)
	}
	if got := soh769PromptCalls(t, f); got != 0 {
		t.Fatalf("--format without a value reached the transport: %d prompt calls", got)
	}
}

// soh769PromptCalls counts the fixture's prompt calls; a refusal before any
// transport call leaves no call log at all, which is zero calls.
func soh769PromptCalls(t *testing.T, f *dispatchArrivalFixture) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) || strings.Contains(err.Error(), "no such file") {
			return 0
		}
		t.Fatal(err)
	}
	return countDispatchCalls(calls, "prompt")
}

// TestSoh769ConciseProjection pins the writer's projection rules: the
// fixed key order, verdict/findings/warnings kept only when present and
// non-empty, findings 0 kept as a number, and the zero and detailed writers
// returning the object unchanged (detailed byte identity lives here).
func TestSoh769ConciseProjection(t *testing.T) {
	detailed := jsonjs.O("wait_status", "done", "agent", "w", "role", "r", "kind", "k", "report", "/r.md", "composed_prompt", "/c.md", "verdict", "pass", "findings", float64(2), "severity", jsonjs.O("P0", 0), "env", float64(1))
	got := jsonjs.Stringify(conciseDispatchObject(detailed))
	if want := `{"agent":"w","wait_status":"done","report":"/r.md","verdict":"pass","findings":2}`; got != want {
		t.Fatalf("projection=%s, want %s", got, want)
	}
	// findings 0 is present and not empty: it stays.
	zero := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "verdict", "pass", "findings", float64(0))
	if got := jsonjs.Stringify(conciseDispatchObject(zero)); got != `{"agent":"w","wait_status":"done","report":"/r.md","verdict":"pass","findings":0}` {
		t.Fatalf("findings-0 projection=%s, want the field kept", got)
	}
	// warnings kept only when present and non-empty.
	warned := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "warnings", []any{"one warning"})
	if got := jsonjs.Stringify(conciseDispatchObject(warned)); got != `{"agent":"w","wait_status":"done","report":"/r.md","warnings":["one warning"]}` {
		t.Fatalf("warnings projection=%s, want the field kept", got)
	}
	for name, empty := range map[string]any{
		"nil":            nil,
		"string":         "",
		"empty []any":    []any{},
		"empty []string": []string{},
	} {
		obj := jsonjs.O("agent", "w", "wait_status", "done", "report", "/r.md", "verdict", empty, "findings", empty, "warnings", empty)
		if got := jsonjs.Stringify(conciseDispatchObject(obj)); got != `{"agent":"w","wait_status":"done","report":"/r.md"}` {
			t.Fatalf("empty %s projection=%s, want every empty field omitted", name, got)
		}
	}
	// The zero writer (no --format) and the explicit detailed writer return
	// the object unchanged: detailed byte identity lives here.
	out := jsonjs.O("wait_status", "submitted", "agent", "w", "role", "r", "report", "/r.md")
	if w := (dispatchWriter{}); w.object(out) != out {
		t.Fatal("the zero writer changed the detailed object")
	}
	if w := (dispatchWriter{format: "detailed"}); w.object(out) != out {
		t.Fatal("the detailed writer changed the object")
	}
	if w := (dispatchWriter{format: "concise"}); jsonjs.Stringify(w.object(out)) != `{"agent":"w","wait_status":"submitted","report":"/r.md"}` {
		t.Fatalf("the concise writer dropped or reordered fields: %s", jsonjs.Stringify(w.object(out)))
	}
}

// TestSoh769CompactPiFailureFormat covers the compact-stage Pi failure
// receipt emitter: the detailed line is the compact resultJSON byte for
// byte; the concise line is the receipt's own mapping {agent, wait_status}
// with the compact status carried as wait_status; a line that does not
// parse as an object stays byte-identical under every format.
func TestSoh769CompactPiFailureFormat(t *testing.T) {
	capture := func(line string, w dispatchWriter) string {
		old := platform.Stdout
		var buf bytes.Buffer
		platform.Stdout = &buf
		defer func() { platform.Stdout = old }()
		emitCompactPiFailure(line, w)
		return buf.String()
	}
	line := `{"agent":"worker","kind":"pi","status":"failed","elapsed_ms":123}`
	if got := capture(line, dispatchWriter{}); got != line+"\n" {
		t.Fatalf("detailed compact failure=%q, want the byte-identical line %q", got, line)
	}
	if got := capture(line, dispatchWriter{format: "detailed"}); got != line+"\n" {
		t.Fatalf("explicit detailed compact failure=%q, want the byte-identical line %q", got, line)
	}
	if got, want := capture(line, dispatchWriter{format: "concise"}), "{\"agent\":\"worker\",\"wait_status\":\"failed\"}\n"; got != want {
		t.Fatalf("concise compact failure=%q, want %q", got, want)
	}
	// A line that does not parse as an object passes through unchanged.
	for _, raw := range []string{"not json", "[1,2]"} {
		if got := capture(raw, dispatchWriter{format: "concise"}); got != raw+"\n" {
			t.Fatalf("concise non-object compact failure=%q, want the byte-identical line %q", got, raw)
		}
	}
}
