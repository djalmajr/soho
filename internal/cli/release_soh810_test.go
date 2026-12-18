package cli

// SOH-810: release --close of a managed Pi worker retries a refused close
// once inside the same deadline budget, names the refusal cause and the next
// step when the close still fails, and — since the F2 correction — settles a
// task through its pointer's current report file, which must exist under the
// state dir and carry the completion marker wait uses, never through the
// previous task's "✓" title alone. The deadline and refused-at-expiry
// request boundaries are observed through the piCloseRequest seam (F1).
// The fixtures reuse the managed Pi channel of release_hc_test.go: a watcher
// plays the Pi extension and publishes one receipt per distinct request,
// echoing the request's own tuple exactly like the extension's echoRefusal
// (internal/pishutdown/pi_shutdown.ts).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/pishutdown"
	"github.com/djalmajr/soho/internal/platform"
)

const (
	soh810RotatedSession = "pi-session-2"
	soh810RotatedNonce   = "nonce-2"
)

// soh810RequestLog records every distinct request ID the watcher observed,
// so a test can count the requests a close actually issued, plus any watcher
// failure that would silently weaken the fixture.
type soh810RequestLog struct {
	mu     sync.Mutex
	ids    []string
	failed error
}

// observe returns the request's index in the record and whether the ID is
// new; the last value is false for a request the watcher already answered.
func (l *soh810RequestLog) observe(id string) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, seen := range l.ids {
		if seen == id {
			return i, false
		}
	}
	l.ids = append(l.ids, id)
	return len(l.ids) - 1, true
}

func (l *soh810RequestLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ids)
}

func (l *soh810RequestLog) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed == nil {
		l.failed = err
	}
}

func (l *soh810RequestLog) err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failed
}

// answerManagedPiRequests plays the Pi extension for the SOH-810 tests: it
// publishes one receipt per distinct RequestID, taking its state from states
// in order (the last state repeats for any further request, so a third
// request can never complete). With rotateSession, publishing the first
// refusal also rewrites identity.json with a fresh sessionID and nonce — the
// session rotation the retry must survive — before the receipt is published,
// and any later request that still carries the old identity is refused too,
// so a retry that does not address the rotated session fails the close. An
// empty states list records the requests without publishing receipts, the
// deadline shape. Every distinct RequestID is recorded either way.
func answerManagedPiRequests(t *testing.T, launch *pishutdown.Launch, states []string, rotateSession bool) *soh810RequestLog {
	t.Helper()
	log := &soh810RequestLog{}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			b, err := os.ReadFile(filepath.Join(launch.Dir, "request.json"))
			if err == nil {
				var req pishutdown.RequestRecord
				if json.Unmarshal(b, &req) == nil && req.RequestID != "" {
					if idx, fresh := log.observe(req.RequestID); fresh {
						soh810AnswerRequest(log, launch, req, idx, states, rotateSession)
					}
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return log
}

func soh810AnswerRequest(log *soh810RequestLog, launch *pishutdown.Launch, req pishutdown.RequestRecord, idx int, states []string, rotateSession bool) {
	if len(states) == 0 {
		return
	}
	state := states[len(states)-1]
	if idx < len(states) {
		state = states[idx]
	}
	if rotateSession {
		if idx == 0 {
			// Rotate first: the caller can only read the refusal after this
			// step, so the retry always addresses the rotated identity.
			if err := soh810RotateIdentity(launch.Dir); err != nil {
				log.fail(err)
				return
			}
		} else if req.SessionID != soh810RotatedSession || req.Nonce != soh810RotatedNonce {
			state = "refused"
		}
	}
	receipt := pishutdown.Receipt{
		Version: req.Version, LaunchID: req.LaunchID, SessionID: req.SessionID,
		Nonce: req.Nonce, TerminalID: req.TerminalID, RequestID: req.RequestID,
		State: state,
	}
	rb, err := json.Marshal(receipt)
	// A failed publish is observed and retried on the next tick, like
	// answerManagedRequest: a release that never sees the receipt fails the
	// test's own assertion, never this write.
	if err == nil && publishManagedReceipt(launch.Dir, rb) != nil {
		return
	}
}

// soh810RotateIdentity rewrites the channel identity with the rotated
// sessionID and nonce, keeping the launch ID and terminal the roster names.
func soh810RotateIdentity(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if err != nil {
		return err
	}
	var identity pishutdown.Identity
	if err := json.Unmarshal(b, &identity); err != nil {
		return err
	}
	identity.SessionID = soh810RotatedSession
	identity.Nonce = soh810RotatedNonce
	rotated, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "identity.json"), rotated, 0600)
}

// TestSoh810PiRefusedThenCompletedClosesAfterRetry is E1: the first receipt
// refuses (Pi busy), the identity rotates while the close waits, and the one
// retry — inside the same deadline budget, addressing the rotated session —
// completes, so the terminal is removed exactly once and the launch channel
// leaves with it.
func TestSoh810PiRefusedThenCompletedClosesAfterRetry(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	log := answerManagedPiRequests(t, launch, []string{"refused", "completed"}, true)
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if err := log.err(); err != nil {
		t.Fatalf("receipt watcher failed: %v", err)
	}
	if code != 0 {
		t.Fatalf("code=%d stderr=%s; a refusal followed by a settled retry must close", code, errText)
	}
	if !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("stdout=%q, want the closed terminal line", out)
	}
	if got := log.count(); got != 2 {
		t.Fatalf("issued %d requests, want exactly one retry (2)", got)
	}
	// [lifetime]: the confirmed removal discards the whole channel, so
	// neither attempt's request or receipt file is left behind.
	if _, err := os.Lstat(launch.Dir); !os.IsNotExist(err) {
		t.Fatalf("launch channel survived a successful close: %v", err)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("launch index kept after confirmed removal: %v", err)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("managed close must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 1 {
		t.Fatalf("managed close must remove once: %v", rms)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh810PiRefusedTwiceKeepsWorkerAndNamesCause is E2: when the retry is
// still refused, the close fails with exit 4 keeping the current first part
// and adding the cause and the next step; the worker, its roster row, the
// index and the channel stay for inspection, no request file is left behind,
// and nothing is killed or removed.
func TestSoh810PiRefusedTwiceKeepsWorkerAndNamesCause(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	log := answerManagedPiRequests(t, launch, []string{"refused"}, false)
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if err := log.err(); err != nil {
		t.Fatalf("receipt watcher failed: %v", err)
	}
	if code != 4 {
		t.Fatalf("code=%d stderr=%s, want the exit-4 refusal", code, errText)
	}
	for _, want := range []string{
		"managed Pi request was refused; terminal t7 was left open",
		"Pi was busy or its session changed",
		"run 'soho release worker --close' again once it is idle, or pass --force to close the terminal without Pi's acknowledgement",
	} {
		if !strings.Contains(errText, want) {
			t.Fatalf("stderr=%q lacks %q", errText, want)
		}
	}
	if got := log.count(); got != 2 {
		t.Fatalf("issued %d requests, want the refusal retried exactly once (2)", got)
	}
	// [lifetime]: the retry reused pishutdown.Request's own cleanup — no
	// request.json survives, while the last receipt stays for inspection.
	if _, err := os.Stat(filepath.Join(launch.Dir, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("request.json left behind after the refused close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(launch.Dir, "receipt.json")); err != nil {
		t.Fatalf("the refused receipt was not kept for inspection: %v", err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a refused close")
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index removed on a refused close: %v", err)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("refused close must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("refused close must not remove: %v", rms)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh810PiDeadlineIsNotRetried is the E1 boundary: a deadline outcome
// has spent the total budget, so no second request is issued — exactly one
// request.json is written and cleaned — and the transient retry hint stays.
func TestSoh810PiDeadlineIsNotRetried(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	log := answerManagedPiRequests(t, launch, nil, false)
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "300"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	code, _, errText := f.run(t, "worker", "--close")
	if err := log.err(); err != nil {
		t.Fatalf("request watcher failed: %v", err)
	}
	if code != 4 || !strings.Contains(errText, "deadline") {
		t.Fatalf("code=%d stderr=%s, want deadline failure", code, errText)
	}
	if !strings.Contains(errText, "retry release --close") {
		t.Fatalf("a transient deadline must keep the retry hint: %q", errText)
	}
	if got := log.count(); got != 1 {
		t.Fatalf("issued %d requests after a deadline, want none retried (1)", got)
	}
	if _, err := os.Stat(filepath.Join(launch.Dir, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("request.json left behind after the deadline: %v", err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a deadline")
	}
}

// TestSoh810PiDeadlineIssuesExactlyOneRequest is F1's discriminating
// boundary (F1.2): the deadline boundary is observed through the request
// seam itself, because the request files on disk cannot show it —
// pishutdown.Request returns OutcomeDeadline before writing a request when
// its context is already expired (internal/pishutdown/channel.go:244-245,
// 258-259), so a retry-on-deadline mutant would leave the file-count
// assertion of TestSoh810PiDeadlineIsNotRetried green. The real channel
// still backs the attempt, so the cleanup assertions hold here too.
func TestSoh810PiDeadlineIssuesExactlyOneRequest(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedPiRequests(t, launch, nil, false)
	var attempts int64
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		atomic.AddInt64(&attempts, 1)
		return real(ctx, req, terminal)
	}
	t.Cleanup(func() { piCloseRequest = real })
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "300"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "deadline") {
		t.Fatalf("code=%d stderr=%s, want deadline failure", code, errText)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests after a deadline, want exactly one (1); a retry-on-deadline mutant must fail here", got)
	}
	// [lifetime]: the real channel still backs the attempt, so no request
	// file survives and the roster keeps the worker.
	if _, err := os.Stat(filepath.Join(launch.Dir, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("request.json left behind after the deadline: %v", err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a deadline")
	}
}

// TestSoh810PiRefusedAtExpiredDeadlineIsNotRetried covers the refused branch
// of awaitReceipt the review named (internal/pishutdown/channel.go:312-313):
// that branch returns OutcomeRefused with no context check of its own, so a
// receipt refused at or after expiry reaches the retry guard as a refusal.
// The seam plays that receipt deterministically — it waits for the deadline,
// then reports the refusal — and the guard's expired-context half must still
// refuse a second request.
func TestSoh810PiRefusedAtExpiredDeadlineIsNotRetried(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	var attempts int64
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, launch *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		atomic.AddInt64(&attempts, 1)
		<-ctx.Done()
		return pishutdown.OutcomeRefused, nil
	}
	t.Cleanup(func() { piCloseRequest = real })
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "100"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "refused") {
		t.Fatalf("code=%d stderr=%s, want the refused failure", code, errText)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests after a refusal on an expired context, want one (1); the guard must not retry", got)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a deadline refusal")
	}
}

// TestSoh810ReleaseOpenTaskSettledNeedsCompleteReport is E2 at the function
// level (the SOH-810 F2 class variants): while a task-report pointer is
// live, the pointer's current report file decides settlement — it must exist
// under the state dir and carry the completion marker — and the previous
// task's "✓" title never closes a newly published task. Without a pointer,
// the title rule stands (F2.4).
func TestSoh810ReleaseOpenTaskSettledNeedsCompleteReport(t *testing.T) {
	newSd := func(t *testing.T) string { return t.TempDir() }
	report := "/abs/reports/worker.md"
	writeReport := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// The marker fixture is the contract's literal, not the production
	// constant: the test must fail if the code stops reading wait's marker.
	const completeReport = "# Worker report\n\nproof ran\n\n<!-- soho:report-complete -->\n"

	t.Run("F2.1: settled report closes the task while the pointer carries it", func(t *testing.T) {
		sd := newSd(t)
		settled := filepath.Join(sd, "reports", "worker.md")
		writeReport(t, settled, completeReport)
		writeTaskPointer(t, sd, "worker", settled, settled)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t\n"), 0600); err != nil {
			t.Fatal(err)
		}
		// The settled title comes from the production marker itself.
		if err := core.MarkTaskDone(sd, "worker", platform.Env{}); err != nil {
			t.Fatal(err)
		}
		if releaseOpenTask(sd, "worker") {
			t.Fatal("a task whose current report is complete must close even with the pointer set")
		}
	})

	t.Run("control: open pointer without a title file stays open", func(t *testing.T) {
		sd := newSd(t)
		writeTaskPointer(t, sd, "worker", report, report)
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("an open pointer without a title file must stay open")
		}
	})

	t.Run("control: open pointer with an unmarked title file stays open", func(t *testing.T) {
		sd := newSd(t)
		writeTaskPointer(t, sd, "worker", report, report)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("an unmarked title file must not close the pointer's task")
		}
	})

	t.Run("control: retired pointer with an unmarked title file stays closed", func(t *testing.T) {
		sd := newSd(t)
		writeTaskPointer(t, sd, "worker", report, "")
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if releaseOpenTask(sd, "worker") {
			t.Fatal("a retired pointer must stay closed")
		}
	})

	t.Run("control: no pointer, settled title file stays closed", func(t *testing.T) {
		sd := newSd(t)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if releaseOpenTask(sd, "worker") {
			t.Fatal("a settled title file without a pointer must stay closed")
		}
	})

	t.Run("control: no pointer and no file stays closed", func(t *testing.T) {
		sd := newSd(t)
		if releaseOpenTask(sd, "worker") {
			t.Fatal("an empty state dir must stay closed")
		}
	})

	// SOH-810 F2 class variants: the ✓ title belongs to the previous task
	// generation, so the pointer's current report — not the title — decides
	// settlement while a pointer is live.
	t.Run("F2.2: new dispatch current without a report stays open under an old settled title", func(t *testing.T) {
		sd := newSd(t)
		report := filepath.Join(sd, "reports", "worker.md")
		writeTaskPointer(t, sd, "worker", report, report)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("a newly published current whose report does not exist yet must stay open even under the previous task's settled title")
		}
	})

	t.Run("F2.3: incomplete current report stays open", func(t *testing.T) {
		sd := newSd(t)
		current := filepath.Join(sd, "reports", "worker.md")
		writeReport(t, current, "# Worker report\n\nstill working\n")
		writeTaskPointer(t, sd, "worker", current, current)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("a current report without the completion marker must stay open")
		}
	})

	t.Run("boundary: complete report outside the state dir stays open", func(t *testing.T) {
		sd := newSd(t)
		outside := filepath.Join(t.TempDir(), "worker.md")
		writeReport(t, outside, completeReport)
		writeTaskPointer(t, sd, "worker", outside, outside)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("a report path outside the state dir must keep the task open, never settle on an unconfined read")
		}
	})

	t.Run("control: no pointer, unmarked title file stays open", func(t *testing.T) {
		sd := newSd(t)
		if err := os.WriteFile(filepath.Join(sd, "task-worker"), []byte("implementer: t\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !releaseOpenTask(sd, "worker") {
			t.Fatal("without a pointer an unmarked title file must stay open (F2.4)")
		}
	})
}

// TestSoh810ForceReleaseSettledTaskStaysSilent is E3 through the command:
// --force of a worker whose pointer still carries its report prints no
// open-task warning when that report is complete (the settled generation),
// while a new dispatch whose report does not exist yet and the unmarked
// control still warn exactly once.
func TestSoh810ForceReleaseSettledTaskStaysSilent(t *testing.T) {
	want := "soho: release: 'worker' had an open task; anything it took outside soho (a lock, a lease, a queue ticket) is still held — check the project's holders\n"

	t.Run("settled report with a live pointer stays silent", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, []byte("# Worker report\n\n<!-- soho:report-complete -->\n"), 0600); err != nil {
			t.Fatal(err)
		}
		writeTaskPointer(t, f.state, "worker", report, report)
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Contains(r.stderr, "took outside soho") || !strings.Contains(r.stdout, "released worker") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("control: unmarked title with a live pointer warns once", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		writeTaskPointer(t, f.state, "worker", report, report)
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t\n"), 0600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Count(r.stderr, want) != 1 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("F2.2: new dispatch under an old settled title warns", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		writeTaskPointer(t, f.state, "worker", report, report)
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t ✓\n"), 0600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Count(r.stderr, want) != 1 {
			t.Fatalf("code=%d stdout=%q stderr=%q; the previous task's settled title must not hide the new dispatch", r.code, r.stdout, r.stderr)
		}
	})
}
