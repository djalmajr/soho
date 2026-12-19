package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
)

// SOH-703: a dispatch refused before publication (a strict lint
// refusal, exit 2) records a refusal in `<sd>/refused/<agent>.json`. Correction F1:
// no extra stderr line — stderr and the exit code stay byte-identical to
// the baseline refusal. A late exit-2 refusal after the pointer was
// published and then restored (F2) records against the restored pointer.

// refusedBriefBody is an edit brief without a Forbidden section: under
// brief_lint=strict the lint refuses it with exit 2 before publication. It
// was the slice-size refusal until SOH-846 made the size limits advisory.
func refusedBriefBody() string {
	return "# Goal\n\nDo it.\n# Expected result\n\nDone.\n# Owned files\n\n- `internal/a/1.go`\n\n# Report\n\nDone. No commit or push.\n"
}

func refusedRecordPath(f *busyDispatchFixture) string {
	return filepath.Join(f.stateDir, "refused", "worker.json")
}

func TestDispatchRefusedOversizeBriefRecords(t *testing.T) {
	f := newBusyDispatchFixture(t)
	f.env["SOHO_BRIEF_LINT"] = "strict"
	brief := filepath.Join(f.root, "refused.md")
	if err := os.WriteFile(brief, []byte(refusedBriefBody()), 0o600); err != nil {
		t.Fatal(err)
	}
	f.install(t, f.queuedRules())
	code, out, errText := f.run(t, "worker", brief)
	if code != 2 {
		t.Fatalf("code=%d out=%q err=%q, want exit 2", code, out, errText)
	}
	if !strings.Contains(errText, "is missing sections") {
		t.Fatalf("stderr=%q, want the original strict-lint refusal", errText)
	}
	if strings.Contains(errText, "dispatch refused; nothing was sent") {
		t.Fatalf("stderr=%q, want no extra line (F1: byte-identical to the baseline refusal)", errText)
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
	if !strings.Contains(record["message"].(string), "is missing sections") {
		t.Fatalf("record message=%v, want the strict-lint refusal", record["message"])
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
	f.env["SOHO_BRIEF_LINT"] = "strict"
	brief := filepath.Join(f.root, "refused.md")
	if err := os.WriteFile(brief, []byte(refusedBriefBody()), 0o600); err != nil {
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

// F2/E2: the review-guard send-boundary recheck refuses under strict
// after the pointer was published and then restored. The refusal must be
// recorded with the restored pointer's current as prior_current — not
// suppressed by the publication flag, and not recorded against the
// published (superseded) pointer.
func TestDispatchRefusedLateReviewGuardRecheckRecordsRestored(t *testing.T) {
	g := newReviewGuardFixture(t)
	g.f.env["SOHO_BRIEF_LINT"] = "strict"
	writeRoleFixture(t, g.f.brief, reviewGuardBriefWith(g.wt, g.base)+reviewGuardBodySections)
	sd := filepath.Join(g.f.state, "ws")
	oldReport := filepath.Join(sd, "reports", "worker-old.md")
	if err := os.WriteFile(oldReport, []byte("# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(sd, "reports", "worker.current.md"), "current", oldReport, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(sd, "worker", pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(oldReport+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	installReviewGuardProbeSeam(t, g, 1)
	code, _, msg := g.f.run(t, "worker", g.f.brief, "--no-wait", "--when-idle", "--role", "reviewer")
	if code != 2 || !strings.Contains(msg, "became dirty before submission") {
		t.Fatalf("precondition: code=%d msg=%s", code, msg)
	}
	if strings.Contains(msg, "dispatch refused; nothing was sent") {
		t.Fatalf("stderr=%q, want no extra line (F1)", msg)
	}
	restored := taskreport.ReadTaskReportPointer(sd, "worker")
	if restored == nil {
		t.Fatal("the recheck refusal did not restore the prior pointer")
	}
	current, _ := restored.Get("current")
	if current != oldReport {
		t.Fatalf("restored pointer current=%v, want %q", current, oldReport)
	}
	got := dispatch.LiveRefusal(sd, "worker")
	if got == nil {
		t.Fatal("late exit-2 refusal left no live refusal record; wait will settle on the previous report")
	}
	if got.PriorCurrent != oldReport {
		t.Fatalf("record prior_current=%q, want the restored pointer's current %q", got.PriorCurrent, oldReport)
	}
	if got.Brief != g.f.brief {
		t.Fatalf("record brief=%q, want %q", got.Brief, g.f.brief)
	}
	if !strings.Contains(got.Message, "became dirty before submission") {
		t.Fatalf("record message=%q, want the recheck refusal", got.Message)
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

// Review-2 F1/E1: the managed-OMP post-publication identity refusal
// (dispatch.go ~1680). The fixture's identity seam answers admission,
// the pre-send arm and the post-publication recheck in order (the same
// mapping ompCoreProviderFixture documents); only the recheck sees a
// changed identity, so the refusal can only come from the
// post-publication branch — the pre-publication twin never fires. The
// refusal restores the prior pointer and must leave a live record whose
// prior_current is the restored current, with stderr byte-identical to
// the branch's own line.
func TestDispatchRefusedManagedOMPPostPublicationIdentityDrift(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	healthy := ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv())
	changedArgv := f.healthyArgv()
	for i, arg := range changedArgv {
		if arg == "--config" && i+1 < len(changedArgv) {
			changedArgv[i+1] += "-other"
		}
	}
	changed := ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, changedArgv)
	f.setGetSequence(t, healthy, healthy, changed, healthy)
	// A standing prior task: the published pointer replaces it, the
	// refusal restores it, and the record must name the restored current.
	oldReport := filepath.Join(f.sd, "reports", "worker-old.md")
	if err := os.WriteFile(oldReport, []byte("# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker.current.md"), "current", oldReport, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(f.sd, "worker", pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(oldReport+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q, want exit 2 and empty stdout", code, out, stderr)
	}
	want := "soho: dispatch: managed native OMP identity changed before the send; nothing was sent\n"
	if stderr != want {
		t.Fatalf("stderr=%q, want exactly %q (no extra line)", stderr, want)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d, want zero: %#v", len(sends), sends)
	}
	restored := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if restored == nil {
		t.Fatal("the identity refusal did not restore the prior pointer")
	}
	current, _ := restored.Get("current")
	if current != oldReport {
		t.Fatalf("restored pointer current=%v, want the prior %q", current, oldReport)
	}
	got := dispatch.LiveRefusal(f.sd, "worker")
	if got == nil {
		t.Fatal("post-publication identity refusal left no live refusal record")
	}
	if got.PriorCurrent != oldReport {
		t.Fatalf("record prior_current=%q, want the restored pointer's current %q", got.PriorCurrent, oldReport)
	}
	if got.Brief != f.brief {
		t.Fatalf("record brief=%q, want %q", got.Brief, f.brief)
	}
	if !strings.Contains(got.Message, "identity changed before the send") {
		t.Fatalf("record message=%q, want the identity refusal", got.Message)
	}
}
