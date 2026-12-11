package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
)

// SOH-703: a dispatch refused before publication (the slice-size lint's
// exit 2) records a refusal in `<sd>/refused/<agent>.json` and prints the
// nothing-was-sent line, with the exit code and original message unchanged.

func oversizeBriefBody() string {
	var owned strings.Builder
	for i := 0; i < 9; i++ {
		owned.WriteString("- `internal/a/")
		owned.WriteString(string(rune('1' + i)))
		owned.WriteString(".go`\n")
	}
	return "# Goal\n\nDo it.\n# Expected result\n\nDone.\n# Owned files\n\n" + owned.String() + "\n# Forbidden\n\nNo commit or push.\n# Report\n\nDone.\n"
}

func refusedRecordPath(f *busyDispatchFixture) string {
	return filepath.Join(f.stateDir, "refused", "worker.json")
}

func TestDispatchRefusedOversizeBriefRecords(t *testing.T) {
	f := newBusyDispatchFixture(t)
	f.env["SOHO_BRIEF_LINT"] = "warn"
	brief := filepath.Join(f.root, "oversize.md")
	if err := os.WriteFile(brief, []byte(oversizeBriefBody()), 0o600); err != nil {
		t.Fatal(err)
	}
	f.install(t, f.queuedRules())
	code, out, errText := f.run(t, "worker", brief)
	if code != 2 {
		t.Fatalf("code=%d out=%q err=%q, want exit 2", code, out, errText)
	}
	if !strings.Contains(errText, "over the slice size limits") {
		t.Fatalf("stderr=%q, want the original slice-size refusal", errText)
	}
	if !strings.Contains(errText, "soho: dispatch refused; nothing was sent to 'worker'") {
		t.Fatalf("stderr=%q, want the nothing-was-sent line", errText)
	}
	data, err := os.ReadFile(refusedRecordPath(f))
	if err != nil {
		t.Fatalf("refusal record missing: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("record %q is not JSON: %v", data, err)
	}
	if record["brief"] != brief {
		t.Fatalf("record brief=%v, want %q", record["brief"], brief)
	}
	if !strings.Contains(record["message"].(string), "over the slice size limits") {
		t.Fatalf("record message=%v, want the slice-size refusal", record["message"])
	}
	if record["prior_current"] != "" {
		t.Fatalf("record prior_current=%v, want empty (no pointer yet)", record["prior_current"])
	}
	if got := dispatch.LiveRefusal(f.stateDir, "worker"); got == nil || got.Brief != brief {
		t.Fatalf("LiveRefusal=%+v, want the recorded refusal for %s", got, brief)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.stateDir, "worker")); !os.IsNotExist(err) {
		t.Fatalf("a refused dispatch wrote the task report pointer (stat err=%v)", err)
	}
	// The refusal may make no fake-herdr call at all (no calls log); when
	// a log exists, no prompt call may stand in it.
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		if n := countArgvPrefix(f.calls(t), []string{"agent", "prompt"}); n != 0 {
			t.Fatalf("the refusal typed %d prompt(s), want none", n)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestDispatchRefusedAcceptedDispatchClearsRecord(t *testing.T) {
	f := newBusyDispatchFixture(t)
	f.env["SOHO_BRIEF_LINT"] = "warn"
	brief := filepath.Join(f.root, "oversize.md")
	if err := os.WriteFile(brief, []byte(oversizeBriefBody()), 0o600); err != nil {
		t.Fatal(err)
	}
	f.install(t, f.queuedRules())
	if code, _, errText := f.run(t, "worker", brief); code != 2 {
		t.Fatalf("first dispatch code=%d err=%q, want the exit-2 refusal", code, errText)
	}
	if _, err := os.Stat(refusedRecordPath(f)); err != nil {
		t.Fatalf("refusal record missing after the refusal: %v", err)
	}
	// The fixture's own small brief is accepted (queued against the
	// working fake): publication clears the record. The refusal consumed
	// fixture clock reads, so reset the pinned clock to its base: the
	// queued-arrival screen names the composed path at that base stamp
	// (f.composedPath), as in a fresh fixture.
	clock := time.Date(2026, 10, 3, 15, 26, 48, 0, time.UTC)
	platform.Now = func() time.Time { value := clock; clock = clock.Add(500 * time.Millisecond); return value }
	code, out, errText := f.run(t, "worker", f.brief, "--queue", "--no-wait")
	if code != 0 {
		t.Fatalf("accepted dispatch code=%d out=%q err=%q", code, out, errText)
	}
	if _, err := os.Stat(refusedRecordPath(f)); !os.IsNotExist(err) {
		t.Fatalf("the accepted dispatch left the refusal record (stat err=%v)", err)
	}
	if got := dispatch.LiveRefusal(f.stateDir, "worker"); got != nil {
		t.Fatalf("LiveRefusal=%+v after the accepted dispatch, want nil", got)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.stateDir, "worker")); err != nil {
		t.Fatalf("the accepted dispatch did not publish its pointer: %v", err)
	}
}

func TestDispatchRefusedUnknownOptionRecordsNothing(t *testing.T) {
	f := newBusyDispatchFixture(t)
	f.install(t, f.queuedRules())
	code, _, errText := f.run(t, "--bogus", "worker", f.brief)
	if code != 2 {
		t.Fatalf("code=%d err=%q, want exit 2 for the unknown option", code, errText)
	}
	if !strings.Contains(errText, "unknown option --bogus") {
		t.Fatalf("stderr=%q, want the original unknown-option refusal", errText)
	}
	if strings.Contains(errText, "dispatch refused; nothing was sent") {
		t.Fatalf("stderr=%q, want no nothing-was-sent line before the agent is known", errText)
	}
	if _, err := os.Stat(refusedRecordPath(f)); !os.IsNotExist(err) {
		t.Fatalf("an unknown option before the agent wrote a refusal record (stat err=%v)", err)
	}

	// The agent is parsed but the state dir is not yet resolved when an
	// invalid --timeout refuses in the option loop: still no record, and
	// none relative to the working directory either.
	g := newBusyDispatchFixture(t)
	g.install(t, g.queuedRules())
	code, _, errText = g.run(t, "worker", g.brief, "--timeout", "bogus")
	if code != 2 || !strings.Contains(errText, "--timeout expects") {
		t.Fatalf("code=%d err=%q, want exit 2 for the invalid --timeout", code, errText)
	}
	if strings.Contains(errText, "dispatch refused; nothing was sent") {
		t.Fatalf("stderr=%q, want no nothing-was-sent line before the state dir resolves", errText)
	}
	if _, err := os.Stat(refusedRecordPath(g)); !os.IsNotExist(err) {
		t.Fatalf("a refusal before the state dir resolves wrote a refusal record (stat err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join("refused", "worker.json")); !os.IsNotExist(err) {
		t.Fatalf("a refusal before the state dir resolves wrote a relative record (stat err=%v)", err)
	}
}
