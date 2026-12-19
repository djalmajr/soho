package cli

// SOH-846: the slice size limits are advisory. The amendment row keeps the
// original brief's scope and is never measured (SOH-585 review F1); the
// oversized brief dispatches with the one advisory warning and no refused
// record; the redispatch proceeds instead of refusing before the release
// half; and a 'Slice size: large' line without a reason stays a malformed
// line — warn warns, strict refuses.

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
	// The warning names the recorded brief: the redispatch composed brief is
	// linted again on its own path, so only this locator proves the preflight.
	if !strings.Contains(run.stderr, "worker-20261119T200000.md: Owned files declares 9 paths in 3 directories") || !strings.Contains(run.stderr, "slice by domain") {
		t.Fatalf("the preflight advisory warning must print: %s", run.stderr)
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
// SOH-846: the reopen preflight resolves Owned paths against the same tree
// the lint uses, so a stale declared Worktree falls through to the worker's
// directory and nine root files there warn with their counts before the
// redispatch proceeds.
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
	// The preflight warning names the recorded brief (the redispatch composed
	// brief is linted again on its own path), and the stale Worktree falls
	// through to the worker's directory: nine root files warn with their counts.
	if !strings.Contains(run.stderr, "worker-20261119T200000.md: Owned files declares 9 paths") {
		t.Fatalf("the stale Worktree must fall through and the preflight counts must warn: %s", run.stderr)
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
