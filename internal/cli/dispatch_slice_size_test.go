package cli

// SOH-846: the slice size limits are advisory. The amendment row keeps the
// original brief's scope and is never measured (SOH-585 review F1); the
// oversized brief dispatches with the one advisory warning and no refused
// record; the redispatch proceeds instead of refusing before the release
// half; and a 'Slice size: large' line without a reason stays a malformed
// line — warn warns, strict refuses. SOH-846 review F1: every diagnostic prints
// exactly once per command — the `soho run` pre-spawn lint and the reopen
// preflight stay silent for the slice size (the strict malformed refusal
// before the spawn / before the close is the only behaviour they keep), so
// the final dispatch lint is the sole emitter on both paths.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// sliceSizeSixDirBody is the SOH-846 [E1] brief: 12 owned paths across 6
// directories, one subject per two files of each directory.
func sliceSizeSixDirBody() string {
	var owned strings.Builder
	for i, dir := range []string{"internal/a", "internal/b", "internal/c", "internal/d", "internal/e", "internal/f"} {
		fmt.Fprintf(&owned, "- `%s/%d.go`\n", dir, i+1)
		fmt.Fprintf(&owned, "- `%s/%d.go`\n", dir, i+2)
	}
	return "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" + owned.String() +
		"\n# Forbidden\nNo commit or push.\n# Report\nDone.\n## Checklist\n- [ ] one\n"
}

// TestDispatchAmendmentIsNotMeasuredForSliceSize keeps SOH-585 review F1 and
// pins the measurement side of SOH-846: an amendment keeps the original
// brief's scope, so nine Owned paths pass as eight do AND its sidecar records
// no owned_paths — the amendment is never measured, warning or otherwise.
func TestDispatchAmendmentIsNotMeasuredForSliceSize(t *testing.T) {
	for _, n := range []int{8, 9} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			reopenDispatchWrite(t, f.brief, "# Goal\nImplement.\n# Owned files\n- `src/`\n")
			firstDispatch(t, f)
			f.env["SOHO_BRIEF_LINT"] = "warn"
			var b strings.Builder
			b.WriteString("# Owned files\n")
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "- `src/file%d.go`\n", i)
			}
			input := filepath.Join(t.TempDir(), "amend.md")
			reopenDispatchWrite(t, input, b.String())
			code, out, msg := f.run(t, "worker", input, "--amend", "--no-wait")
			if code != 0 {
				t.Fatalf("amendment with %d paths refused: exit %d: %s", n, code, msg)
			}
			composed, _ := dispatchOutputField(t, out, "composed_prompt")
			side := readSidecarFields(t, f, composed)
			if _, present := side["owned_paths"]; present {
				t.Fatalf("an amendment is never measured: sidecar carries owned_paths=%v", side["owned_paths"])
			}
		})
	}
}

// TestDispatchSliceSizeOversizedBriefDispatches is the SOH-846 [E1] row at the
// command: 12 paths across 6 directories dispatch under brief_lint=warn and
// strict with exit 0, the one advisory warning prints, the prompt is sent, and
// no refused record is written. It is the discriminating case for the mutant
// that restores the refusal under strict.
func TestDispatchSliceSizeOversizedBriefDispatches(t *testing.T) {
	for _, mode := range []string{"warn", "strict"} {
		t.Run(mode, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			f.env["SOHO_BRIEF_LINT"] = mode
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			brief := filepath.Join(f.root, "oversize.md")
			reopenDispatchWrite(t, brief, sliceSizeSixDirBody())
			code, out, errText := f.run(t, "worker", brief, "--no-wait")
			if code != 0 {
				t.Fatalf("%s: oversized brief refused: exit %d stderr=%s", mode, code, errText)
			}
			if !strings.Contains(errText, "12 paths in 6 directories") || !strings.Contains(errText, "slice by domain") {
				t.Fatalf("%s: the advisory warning must print: %s", mode, errText)
			}
			if got := strings.Count(errText, "slice by domain"); got != 1 {
				t.Fatalf("%s: the advisory must print exactly once, got %d: %s", mode, got, errText)
			}
			if composed, ok := dispatchOutputField(t, out, "composed_prompt"); !ok || composed == "" {
				t.Fatalf("%s: the brief was not sent: %s", mode, out)
			}
			if _, err := os.Stat(filepath.Join(f.state, "ws", "refused", "worker.json")); !os.IsNotExist(err) {
				t.Fatalf("%s: an advisory dispatch wrote a refused record (stat err=%v)", mode, err)
			}
		})
	}
}

// TestDispatchSliceSizeMalformedException is the SOH-846 F1.7 row at the
// command: a 'Slice size: large' line without a reason is a malformed line,
// not a size refusal — warn warns and sends, strict refuses with exit 2 and
// records the refusal. It is the discriminating case for the mutant that
// accepts an empty reason and for the one that refuses it under warn too.
func TestDispatchSliceSizeMalformedException(t *testing.T) {
	body := sliceSizeSixDirBody() + "\nSlice size: large —\n"
	t.Run("warn warns and sends", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_BRIEF_LINT"] = "warn"
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		brief := filepath.Join(f.root, "malformed.md")
		reopenDispatchWrite(t, brief, body)
		code, out, errText := f.run(t, "worker", brief, "--no-wait")
		if code != 0 {
			t.Fatalf("warn: a malformed line is no size refusal: exit %d stderr=%s", code, errText)
		}
		if !strings.Contains(errText, "the exception reason is required") {
			t.Fatalf("warn: the fault must print: %s", errText)
		}
		if got := strings.Count(errText, "exception reason is required"); got != 1 {
			t.Fatalf("warn: the fault must print exactly once, got %d: %s", got, errText)
		}
		if composed, ok := dispatchOutputField(t, out, "composed_prompt"); !ok || composed == "" {
			t.Fatalf("warn: the brief was not sent: %s", out)
		}
		if _, err := os.Stat(filepath.Join(f.state, "ws", "refused", "worker.json")); !os.IsNotExist(err) {
			t.Fatalf("warn: no refused record (stat err=%v)", err)
		}
	})
	t.Run("strict refuses", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_BRIEF_LINT"] = "strict"
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		brief := filepath.Join(f.root, "malformed.md")
		reopenDispatchWrite(t, brief, body)
		code, _, errText := f.run(t, "worker", brief, "--no-wait")
		if code != 2 {
			t.Fatalf("strict: exit %d, want 2: %s", code, errText)
		}
		if !strings.Contains(errText, "the exception reason is required") {
			t.Fatalf("strict: the fault must print: %s", errText)
		}
		if got := strings.Count(errText, "exception reason is required"); got != 1 {
			t.Fatalf("strict: the fault must print exactly once, got %d: %s", got, errText)
		}
		record := filepath.Join(f.state, "ws", "refused", "worker.json")
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatalf("the strict refusal must record itself: %v", err)
		}
		if !strings.Contains(string(data), "the exception reason is required") {
			t.Fatalf("refused record %q lacks the fault", data)
		}
	})
}

// TestReopenRedispatchSliceSizeWarnsAndProceeds is the SOH-846 [E3] row: a
// redispatch whose brief is over the slice size limits no longer refuses
// before the release half — the advisory warning prints and the worker is
// closed and replaced. It is the discriminating case for the mutant that
// restores the reopen refusal.
func TestReopenRedispatchSliceSizeWarnsAndProceeds(t *testing.T) {
	f := newReopenFixture(t, "idle")
	reopenRecordBrief(t, f)
	var b strings.Builder
	b.WriteString("# Role: implementer\n\nrole body\n\n# Brief\n\n# Goal\n\nDo it\n\n# Owned files\n")
	for i, dir := range []string{"src/a", "src/b", "src/c"} {
		for j := range 3 {
			fmt.Fprintf(&b, "- `%s/f%d.go`\n", dir, i*3+j+1)
		}
	}
	b.WriteString("\n# Report contract\n\nwrite the report\n")
	p := filepath.Join(f.state, "briefs", "worker-20261119T200000.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRulesWith(t, f, []fakecli.Rule{{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`}})
	f.env["SOHO_LAYOUT"] = "split"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_BRIEF_LINT"] = "warn"
	f.env["SOHO_PRESSURE_REFUSE"] = "off"
	f.env["SOHO_SETTLED_GRACE"] = "0"
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	run := f.reopen(t, "worker", "--redispatch")
	if run.code != 0 {
		t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
	}
	// SOH-846 review F1: the advisory prints exactly once, from the
	// redispatch's dispatch lint — the reopen preflight stays silent — and
	// never names the recorded brief, which only the preflight reads.
	if got := strings.Count(run.stderr, "slice by domain"); got != 1 {
		t.Fatalf("the redispatch must print one advisory, got %d: %s", got, run.stderr)
	}
	if !strings.Contains(run.stderr, "9 paths in 3 directories") {
		t.Fatalf("the one advisory must carry the counts: %s", run.stderr)
	}
	if strings.Contains(run.stderr, "worker-20261119T200000.md: Owned files declares") {
		t.Fatalf("the preflight must stay silent about the slice size: %s", run.stderr)
	}
	closed, started := false, false
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			closed = true
		}
		if len(c.Argv) >= 2 && c.Argv[0] == "agent" && c.Argv[1] == "start" {
			started = true
		}
	}
	if !closed || !started {
		t.Fatalf("the redispatch must proceed through the release half: calls=%v", run.calls)
	}
}

// TestReopenPreflightSliceSizeUsesTheLintTree keeps SOH-585 review 2 F1 under
// SOH-846 and review F1: the redispatch measures the slice against the tree
// the lint resolves, so a stale declared Worktree falls through to the
// worker's directory — nine root files there warn once, with their counts —
// before the redispatch proceeds. The reopen preflight resolves the same
// tree for its strict malformed refusal, but prints nothing (review F1).
func TestReopenPreflightSliceSizeUsesTheLintTree(t *testing.T) {
	f := newReopenFixture(t, "idle")
	reopenRecordBrief(t, f)
	var b strings.Builder
	b.WriteString("# Role: implementer\n\nrole body\n\n# Brief\n\n# Goal\n\nDo it\n\nWorktree: " + filepath.Join(f.cwd, "missing") + "\n\n# Owned files\n")
	for i := 0; i < 9; i++ {
		name := fmt.Sprintf("rootfile%d", i)
		if err := os.WriteFile(filepath.Join(f.cwd, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// SOH-593/F1: the item must open with the path; a prose-opened item
		// ("- update `x`") names no path in any reader, lint included.
		fmt.Fprintf(&b, "- `%s`\n", name)
	}
	b.WriteString("\n# Report contract\n\nwrite the report\n")
	p := filepath.Join(f.state, "briefs", "worker-20261119T200000.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRulesWith(t, f, []fakecli.Rule{{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`}})
	f.env["SOHO_LAYOUT"] = "split"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_BRIEF_LINT"] = "warn"
	f.env["SOHO_PRESSURE_REFUSE"] = "off"
	f.env["SOHO_SETTLED_GRACE"] = "0"
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	run := f.reopen(t, "worker", "--redispatch")
	if run.code != 0 {
		t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
	}
	// The stale Worktree must fall through to the worker's directory: the one
	// advisory names the nine root files with their counts (review F1: the
	// redispatch's dispatch lint is the sole emitter), and the preflight adds
	// no line of its own.
	if got := strings.Count(run.stderr, "slice by domain"); got != 1 {
		t.Fatalf("the redispatch must print one advisory, got %d: %s", got, run.stderr)
	}
	if !strings.Contains(run.stderr, "9 paths in 1 directories") {
		t.Fatalf("the stale Worktree must fall through and the counts must warn: %s", run.stderr)
	}
	if strings.Contains(run.stderr, "worker-20261119T200000.md: Owned files declares") {
		t.Fatalf("the preflight must stay silent about the slice size: %s", run.stderr)
	}
	closed, started := false, false
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			closed = true
		}
		if len(c.Argv) >= 2 && c.Argv[0] == "agent" && c.Argv[1] == "start" {
			started = true
		}
	}
	if !closed || !started {
		t.Fatalf("the redispatch must proceed through the release half: calls=%v", run.calls)
	}
}

// The SOH-846 review F1 class variants, one test per row: every shared path
// prints its slice-size diagnostic exactly once — the final dispatch lint is
// the sole emitter — and the pre-spawn lint and the reopen preflight keep
// only their strict malformed refusal.

// soh846RunHarness is the `soho run` harness for one brief body: the tm3b
// fixture with the implementer role file, the empty roster and the fake
// Herdr rules prepared.
func soh846RunHarness(t *testing.T, body string) tm3bHarness {
	t.Helper()
	h := newTM3bHarness(t, body)
	prepareRunHarness(t, &h)
	return h
}

// soh846RunCalls reads the fake Herdr call log of one run harness; a refused
// run makes no calls at all, so a missing log reads as none.
func soh846RunCalls(t *testing.T, h tm3bHarness) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

// soh846ReopenRedispatch is the `soho reopen <worker> --redispatch` fixture
// for one brief body recorded as the worker's last brief, under one lint mode.
func soh846ReopenRedispatch(t *testing.T, body, mode string) releaseRun {
	t.Helper()
	f := newReopenFixture(t, "idle")
	reopenRecordBrief(t, f)
	composed := "# Role: implementer\n\nrole body\n\n# Brief\n\n" + body + "\n# Report contract\n\nwrite the report\n"
	p := filepath.Join(f.state, "briefs", "worker-20261119T200000.md")
	if err := os.WriteFile(p, []byte(composed), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRulesWith(t, f, []fakecli.Rule{{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`}})
	f.env["SOHO_LAYOUT"] = "split"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_BRIEF_LINT"] = mode
	f.env["SOHO_PRESSURE_REFUSE"] = "off"
	f.env["SOHO_SETTLED_GRACE"] = "0"
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	return f.reopen(t, "worker", "--redispatch")
}

// soh846ReopenProceeded reports whether the release half closed the old pane
// and the spawn half opened the replacement.
func soh846ReopenProceeded(t *testing.T, run releaseRun) {
	t.Helper()
	closed, started := false, false
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			closed = true
		}
		if len(c.Argv) >= 2 && c.Argv[0] == "agent" && c.Argv[1] == "start" {
			started = true
		}
	}
	if !closed || !started {
		t.Fatalf("the redispatch must proceed through the release half: calls=%v", run.calls)
	}
}

// TestSoh846RunSliceSizeAdvisoryOnce is F1.1 (warn) and F1.2 (strict):
// `soho run` of an oversized brief prints exactly one advisory line — the
// pre-spawn lint is silent, the dispatch lint after the spawn is the sole
// emitter — and the run spawns and dispatches.
func TestSoh846RunSliceSizeAdvisoryOnce(t *testing.T) {
	for _, mode := range []string{"warn", "strict"} {
		t.Run(mode, func(t *testing.T) {
			h := soh846RunHarness(t, sliceSizeSixDirBody())
			h.env["SOHO_BRIEF_LINT"] = mode
			code, out, errText := runForTest(t, h, "--no-wait")
			if code != 0 {
				t.Fatalf("%s: run exit=%d out=%q stderr=%q", mode, code, out, errText)
			}
			if got := strings.Count(errText, "slice by domain"); got != 1 {
				t.Fatalf("%s: oversized run must print one advisory, got %d; stderr=%s", mode, got, errText)
			}
			if !strings.Contains(errText, "12 paths in 6 directories") {
				t.Fatalf("%s: the one advisory must carry the counts: %s", mode, errText)
			}
			calls := soh846RunCalls(t, h)
			if !hasRunCallPrefix(calls, "agent", "start") {
				t.Fatalf("%s: the run must spawn the worker: calls=%v", mode, calls)
			}
		})
	}
}

// TestSoh846RunSliceSizeMalformedWarnsOnce is F1.5: the warn-mode malformed
// exception prints exactly one fault line on `soho run` — the dispatch lint
// emits it through MissingMessage and the pre-spawn lint stays silent — and
// the brief is sent.
func TestSoh846RunSliceSizeMalformedWarnsOnce(t *testing.T) {
	h := soh846RunHarness(t, sliceSizeSixDirBody()+"\nSlice size: large —\n")
	h.env["SOHO_BRIEF_LINT"] = "warn"
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 0 {
		t.Fatalf("run exit=%d out=%q stderr=%q", code, out, errText)
	}
	if got := strings.Count(errText, "exception reason is required"); got != 1 {
		t.Fatalf("malformed run must print one fault, got %d; stderr=%s", got, errText)
	}
	// The run's stdout carries the spawn JSON and then the dispatch JSON; the
	// submitted dispatch line proves the brief was sent.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !strings.Contains(lines[len(lines)-1], "\"wait_status\":\"submitted\"") {
		t.Fatalf("warn: the brief was not sent: %s", out)
	}
}

// TestSoh846RunSliceSizeMalformedStrictRefusesBeforeSpawn is F1.7: under
// strict the malformed exception refuses `soho run` before any spawn with
// dispatch's exit 2 — the one pre-spawn slice-size behaviour the silent lint
// keeps — so no worker exists and the roster stays empty.
func TestSoh846RunSliceSizeMalformedStrictRefusesBeforeSpawn(t *testing.T) {
	h := soh846RunHarness(t, sliceSizeSixDirBody()+"\nSlice size: large —\n")
	h.env["SOHO_BRIEF_LINT"] = "strict"
	code, _, errText := runForTest(t, h, "--no-wait")
	if code != 2 {
		t.Fatalf("strict: exit %d, want 2: %s", code, errText)
	}
	if !strings.Contains(errText, "the exception reason is required") {
		t.Fatalf("strict: the fault must print: %s", errText)
	}
	calls := soh846RunCalls(t, h)
	if hasRunCallPrefix(calls, "agent", "start") {
		t.Fatalf("a strict malformed refusal must leave no worker: calls=%v", calls)
	}
	data, err := os.ReadFile(filepath.Join(h.ws, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.TrimSpace(string(data)), "\n"); got != 0 {
		t.Fatalf("a strict malformed refusal writes no roster row: %s", data)
	}
}

// TestSoh846ReopenSliceSizeAdvisoryOnce is F1.3 (warn) and F1.4 (strict):
// `soho reopen <worker> --redispatch` of an oversized brief prints exactly
// one advisory line — the redispatch's dispatch lint is the sole emitter,
// the preflight is silent — and the worker is closed and replaced.
func TestSoh846ReopenSliceSizeAdvisoryOnce(t *testing.T) {
	for _, mode := range []string{"warn", "strict"} {
		t.Run(mode, func(t *testing.T) {
			run := soh846ReopenRedispatch(t, sliceSizeSixDirBody(), mode)
			if run.code != 0 {
				t.Fatalf("%s: exit=%d stderr=%s", mode, run.code, run.stderr)
			}
			if got := strings.Count(run.stderr, "slice by domain"); got != 1 {
				t.Fatalf("%s: oversized reopen must print one advisory, got %d; stderr=%s", mode, got, run.stderr)
			}
			if strings.Contains(run.stderr, "worker-20261119T200000.md: Owned files declares") {
				t.Fatalf("%s: the preflight must stay silent: %s", mode, run.stderr)
			}
			soh846ReopenProceeded(t, run)
		})
	}
}

// TestSoh846ReopenSliceSizeMalformedWarnsOnce is F1.6: the warn-mode
// malformed exception prints exactly one fault line on the redispatch — the
// preflight stays silent — and the worker is closed and replaced.
func TestSoh846ReopenSliceSizeMalformedWarnsOnce(t *testing.T) {
	run := soh846ReopenRedispatch(t, sliceSizeSixDirBody()+"\nSlice size: large —\n", "warn")
	if run.code != 0 {
		t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
	}
	if got := strings.Count(run.stderr, "exception reason is required"); got != 1 {
		t.Fatalf("malformed reopen must print one fault, got %d; stderr=%s", got, run.stderr)
	}
	soh846ReopenProceeded(t, run)
}

// TestSoh846ReopenSliceSizeMalformedStrictRefusesBeforeClose is F1.8: under
// strict the malformed exception refuses the reopen before the release half
// with exit 2 — nothing is closed, the old worker stays open on the roster
// and no replacement is spawned.
func TestSoh846ReopenSliceSizeMalformedStrictRefusesBeforeClose(t *testing.T) {
	run := soh846ReopenRedispatch(t, sliceSizeSixDirBody()+"\nSlice size: large —\n", "strict")
	if run.code != 2 {
		t.Fatalf("strict: exit %d, want 2: %s", run.code, run.stderr)
	}
	if !strings.Contains(run.stderr, "nothing was closed") || !strings.Contains(run.stderr, "the exception reason is required") {
		t.Fatalf("strict: the refusal must name the fault and close nothing: %s", run.stderr)
	}
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && ((c.Argv[0] == "pane" && c.Argv[1] == "close") || (c.Argv[0] == "agent" && c.Argv[1] == "start")) {
			t.Fatalf("a strict malformed refusal closes nothing and opens nothing: calls=%v", run.calls)
		}
	}
	data, err := os.ReadFile(filepath.Join(run.state, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "worker\t") {
		t.Fatalf("the old worker must stay open on the roster: %s", data)
	}
}

// TestSoh846SliceSizeAtTheLimitPrintsNoLine is the [boundary] risk row of
// review F1: exactly at the limits (8 paths, 3 directories) no path prints a
// slice-size line — the run's pre-spawn lint and the final dispatch lint
// alike, warn and strict, and the reopen redispatch.
func TestSoh846SliceSizeAtTheLimitPrintsNoLine(t *testing.T) {
	ownedSection := func() string {
		var owned strings.Builder
		for i, dir := range []string{"internal/a", "internal/b", "internal/c"} {
			count := 3
			if i == 2 {
				count = 2 // 8 paths total: exactly at the path limit, 3 directories
			}
			for j := range count {
				fmt.Fprintf(&owned, "- `%s/%d.go`\n", dir, j+1)
			}
		}
		return owned.String()
	}
	atLimit := func() string {
		return "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" + ownedSection() +
			"\n# Forbidden\nNo commit or push.\n# Report\nDone.\n## Checklist\n- [ ] one\n"
	}
	noSizeLine := func(text string) bool {
		return strings.Count(text, "slice by domain") == 0 && strings.Count(text, "advisory slice size limits") == 0 && strings.Count(text, "exception reason is required") == 0
	}
	t.Run("run warn", func(t *testing.T) {
		h := soh846RunHarness(t, atLimit())
		h.env["SOHO_BRIEF_LINT"] = "warn"
		code, _, errText := runForTest(t, h, "--no-wait")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, errText)
		}
		if !noSizeLine(errText) {
			t.Fatalf("at the limit no size line may print: %s", errText)
		}
	})
	t.Run("run strict", func(t *testing.T) {
		h := soh846RunHarness(t, atLimit())
		h.env["SOHO_BRIEF_LINT"] = "strict"
		code, _, errText := runForTest(t, h, "--no-wait")
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, errText)
		}
		if !noSizeLine(errText) {
			t.Fatalf("at the limit no size line may print: %s", errText)
		}
	})
	t.Run("reopen warn", func(t *testing.T) {
		body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" + ownedSection() + "\n# Report contract\n\nwrite the report\n"
		run := soh846ReopenRedispatch(t, body, "warn")
		if run.code != 0 {
			t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
		}
		if !noSizeLine(run.stderr) {
			t.Fatalf("at the limit no size line may print: %s", run.stderr)
		}
	})
}
