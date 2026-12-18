package cli

// SOH-810: release --close of a managed Pi worker retries a refused close
// once inside the same deadline budget, names the refusal cause and the next
// step when the close still fails, and never retries a refusal read at or
// after an expired deadline. The deadline and refused-at-expiry request
// boundaries are observed through the piCloseRequest seam (F1).
// The fixtures reuse the managed Pi channel of release_hc_test.go: a watcher
// plays the Pi extension and publishes one receipt per distinct request,
// echoing the request's own tuple exactly like the extension's echoRefusal
// (internal/pishutdown/pi_shutdown.ts).

import (
	"context"
	"encoding/hex"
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
// of awaitReceipt the review named (internal/pishutdown/channel.go:301-313):
// that branch returns OutcomeRefused with no context check of its own, so a
// refusal read at or after expiry reaches the retry guard as a refusal.
// The real channel backs the attempt: the fixture watcher publishes a
// genuine refused receipt for the real request through the real publish
// path, and the seam wrapper counts the call and delegates to
// pishutdown.Request on a live budget only once the caller's own deadline is
// spent — the production state of a Pi answering after the close budget
// elapsed — without a wall-clock race. The guard's expired-context half must
// still refuse a second request, and the real Request must clean up its own
// request file.
func TestSoh810PiRefusedAtExpiredDeadlineIsNotRetried(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	log := answerManagedPiRequests(t, launch, []string{"refused"}, false)
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "100"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	var attempts int64
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		atomic.AddInt64(&attempts, 1)
		// Wait until the caller's budget is genuinely spent, then delegate to
		// the real Request on a live budget: the refused receipt is published
		// and read while the caller's context is already expired, exactly the
		// state the awaitReceipt refused branch produces without a context
		// check. The live budget only carries the real channel (request write,
		// receipt read, own-request cleanup); the caller's spent deadline is
		// what the retry guard must observe.
		<-ctx.Done()
		live, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return real(live, req, terminal)
	}
	t.Cleanup(func() { piCloseRequest = real })
	code, _, errText := f.run(t, "worker", "--close")
	if err := log.err(); err != nil {
		t.Fatalf("receipt watcher failed: %v", err)
	}
	if code != 4 || !strings.Contains(errText, "refused") {
		t.Fatalf("code=%d stderr=%s, want the refused failure", code, errText)
	}
	if !strings.Contains(errText, "Pi was busy or its session changed") {
		t.Fatalf("stderr=%q lacks the refusal cause", errText)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests after a refusal on an expired context, want one (1); the guard must not retry", got)
	}
	// [lifetime]: the real Request removes its own request file on every
	// outcome; the refused receipt stays for inspection.
	if _, err := os.Stat(filepath.Join(launch.Dir, "request.json")); !os.IsNotExist(err) {
		t.Fatalf("request.json left behind after the refused close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(launch.Dir, "receipt.json")); err != nil {
		t.Fatalf("the refused receipt was not kept for inspection: %v", err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a deadline refusal")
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

// soh810IndexEntryPath is the on-disk index entry for an address under the
// fixture state dir: the pishutdown index directory (the on-disk contract of
// pishutdown's indexDirName, like release_hc_pi_windows_test.go) keyed by the
// hex of the exact Core address.
func soh810IndexEntryPath(sd, address string) string {
	return filepath.Join(sd, "pishutdown", hex.EncodeToString([]byte(address))+".json")
}

// TestSoh810PiUnavailableOutcomeIsNotRetried is the F1.1 boundary: an
// unavailable outcome (no usable identity: absent, malformed, mismatched —
// internal/pishutdown/channel.go:141-143) is never retried: exactly one
// request and the outcome's own message with the transient retry hint. The
// seam counts the attempts because the alternative path (a retry) is the
// only thing the outcome on disk cannot show.
func TestSoh810PiUnavailableOutcomeIsNotRetried(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	var attempts int64
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		atomic.AddInt64(&attempts, 1)
		return pishutdown.OutcomeUnavailable, nil
	}
	t.Cleanup(func() { piCloseRequest = real })
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d stderr=%s, want the exit-4 failure", code, errText)
	}
	if !strings.Contains(errText, "managed Pi request was unavailable; terminal t7 was left open") {
		t.Fatalf("stderr=%q lacks the unavailable outcome message", errText)
	}
	if !strings.Contains(errText, "retry release --close") {
		t.Fatalf("an unavailable outcome is transient and keeps the retry hint: %q", errText)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests for an unavailable outcome, want none retried (1); a retry-guard mutant that retries unavailable must fail here", got)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on an unavailable outcome")
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("unavailable close must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("unavailable close must not remove: %v", rms)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh810PiUnavailableRequestErrorIsNotRetried is the F1.2 boundary: the
// request-error form of an unavailable outcome (pishutdown.Request returns
// OutcomeUnavailable together with an error for a nil launch, an empty
// terminal, a deadline-free context or a failed request write —
// internal/pishutdown/channel.go:235-242, 275-277) is reported as the
// request failure and never retried: exactly one request.
func TestSoh810PiUnavailableRequestErrorIsNotRetried(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	var attempts int64
	real := piCloseRequest
	requestErr := errors.New("pishutdown: context has no deadline")
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		atomic.AddInt64(&attempts, 1)
		return pishutdown.OutcomeUnavailable, requestErr
	}
	t.Cleanup(func() { piCloseRequest = real })
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d stderr=%s, want the exit-4 failure", code, errText)
	}
	want := "managed Pi request failed (" + requestErr.Error() + ")"
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q lacks %q", errText, want)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests for a request error with unavailable, want none retried (1); a mutant that retries it must fail here", got)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a request error")
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("request-error close must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("request-error close must not remove: %v", rms)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh810PiRetryUsesReloadedLaunch is the F1.3 boundary: after a refusal
// the retry must address the launch the reload returned, not the original
// one. The session-rotation fixture cannot tell (Request re-reads
// identity.json), so the test re-points the index for the same roster row to
// a second managed channel between the attempts and records the launch each
// attempt received: the second request must carry the reloaded launch and
// complete through it. An original-launch mutant addresses the first channel
// — whose watcher refuses every request — and fails the close.
func TestSoh810PiRetryUsesReloadedLaunch(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedPiRequests(t, launch, []string{"refused"}, false)
	// The reloaded launch: a second managed channel for the same address,
	// completing every request of its own.
	reloaded, err := pishutdown.Prepare(f.sd)
	if err != nil {
		t.Fatal(err)
	}
	setManagedPiIdentity(t, reloaded, "t7")
	answerManagedRequest(t, reloaded)
	shortManagedBounds(f)
	type attempt struct {
		dir      string
		launchID string
	}
	var attempts []attempt
	var mu sync.Mutex
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		mu.Lock()
		attempts = append(attempts, attempt{dir: req.Dir, launchID: req.LaunchID})
		mu.Unlock()
		out, err := real(ctx, req, terminal)
		if err == nil && out == pishutdown.OutcomeRefused {
			// The roster row now names the reloaded channel: the reload of
			// the retry must resolve to it.
			if recErr := pishutdown.RecordLaunch(f.sd, "t7", reloaded); recErr != nil {
				t.Errorf("re-point the launch index: %v", recErr)
			}
		}
		return out, err
	}
	t.Cleanup(func() { piCloseRequest = real })
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s; a refusal followed by a completed retry on the reloaded launch must close", code, errText)
	}
	if !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("stdout=%q, want the closed terminal line", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 2 {
		t.Fatalf("issued %d attempts, want exactly one retry (2)", len(attempts))
	}
	if attempts[0].dir != launch.Dir || attempts[0].launchID != launch.LaunchID {
		t.Fatalf("first attempt used %q (%s), want the original launch %q", attempts[0].dir, attempts[0].launchID, launch.Dir)
	}
	if attempts[1].dir != reloaded.Dir || attempts[1].launchID != reloaded.LaunchID {
		t.Fatalf("retry used %q (%s), want the reloaded launch %q (%s); an original-launch mutant must fail here", attempts[1].dir, attempts[1].launchID, reloaded.Dir, reloaded.LaunchID)
	}
	if core.RosterLine(f.sd, "worker") != "" {
		t.Fatal("roster row kept after the reloaded retry completed")
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh810PiReloadFailureSkipsRetryWithOriginalLaunch is the F1.4
// boundary: when the reload fails, the retry is skipped and the first
// refusal stays the reported outcome — the retry must not fall back to the
// original launch. The test corrupts the index entry after the refusal so
// the reload fails, and counts the attempts: exactly one. An original-launch
// fallback mutant issues a second request to the first channel (whose
// watcher refuses it) and fails the count.
func TestSoh810PiReloadFailureSkipsRetryWithOriginalLaunch(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	log := answerManagedPiRequests(t, launch, []string{"refused"}, false)
	shortManagedBounds(f)
	var attempts int64
	real := piCloseRequest
	piCloseRequest = func(ctx context.Context, req *pishutdown.Launch, terminal string) (pishutdown.Outcome, error) {
		if atomic.AddInt64(&attempts, 1) == 1 {
			out, err := real(ctx, req, terminal)
			// After the refusal the reload must fail: the index entry for
			// the roster row is unreadable, so the retry is skipped.
			if writeErr := os.WriteFile(soh810IndexEntryPath(f.sd, "t7"), []byte("{"), 0600); writeErr != nil {
				t.Errorf("corrupt the launch index: %v", writeErr)
			}
			return out, err
		}
		return real(ctx, req, terminal)
	}
	t.Cleanup(func() { piCloseRequest = real })
	code, _, errText := f.run(t, "worker", "--close")
	if err := log.err(); err != nil {
		t.Fatalf("receipt watcher failed: %v", err)
	}
	if code != 4 || !strings.Contains(errText, "refused") {
		t.Fatalf("code=%d stderr=%s, want the refused failure", code, errText)
	}
	if !strings.Contains(errText, "Pi was busy or its session changed") {
		t.Fatalf("stderr=%q lacks the refusal cause", errText)
	}
	if got := atomic.LoadInt64(&attempts); got != 1 {
		t.Fatalf("issued %d requests after a reload failure, want none retried (1); an original-launch fallback mutant must fail here", got)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row removed on a reload failure")
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("reload-failure close must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("reload-failure close must not remove: %v", rms)
	}
	f.assertHcNeverTouchedHerdr(t)
}
