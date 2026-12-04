package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func compactCoreDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func compactCoreLine(t *testing.T, r ompevents.Record) string {
	t.Helper()
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	// The native observer emits an explicit false on the manual marker.
	if r.Type == "session_compact" {
		fields["from_extension"] = r.FromExtension
	}
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n"
}

func compactCoreRecord(typ string, ts int64) ompevents.Record {
	return ompevents.Record{V: 1, Type: typ, PID: ompCorePID, Session: ompCoreSession, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: ts}
}

// watchCompactCoreEvents appends the authoritative receipts as their guarded
// sends are observed. The observer runs for the whole operation: it stops
// when every expected send was observed, and test cleanup stops it otherwise
// (a failure path included), so a slow gap between the compact phase and the
// brief send cannot outlive it. The bounded waits live in production code:
// the fake's guarded send waits on waitFile and the compact loop keeps its
// own timeout. mode selects the one discriminator. withBrief also appends
// the ordinary brief receipt after the second send.
func (f *ompCoreFixture) watchCompactCoreEvents(t *testing.T, mode string, withBrief bool, waitFile string) {
	t.Helper()
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		seenCompact, seenBrief := false, false
		callsPath := filepath.Join(f.bin, "hc.calls.jsonl")
		for {
			calls, err := fakecli.ReadCalls(callsPath)
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) < 2 || call.Argv[0] != "send" || call.Argv[1] != "--if" {
						continue
					}
					text := call.Argv[len(call.Argv)-1]
					if text == "/compact" && !seenCompact {
						seenCompact = true
						f.appendCompactReceipt(t, mode)
						if waitFile != "" {
							ready, err := os.OpenFile(waitFile, os.O_CREATE|os.O_WRONLY, 0o600)
							if err == nil {
								_ = ready.Close()
							}
						}
					} else if withBrief && !seenBrief && text != "/compact" {
						seenBrief = true
						now := time.Now().UnixMilli()
						body := ompCoreEvent("input", now, ompCoreSession, "interactive", compactCoreDigest(text))
						body += ompCoreEvent("turn_start", now+5, ompCoreSession, "", "")
						body += ompCoreEvent("turn_end", now+10, ompCoreSession, "", "")
						f.appendEvents(body)
					}
				}
			}
			if seenCompact && (!withBrief || seenBrief) {
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

func (f *ompCoreFixture) appendEvents(body string) {
	file, err := os.OpenFile(f.eventFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, _ = file.WriteString(body)
		_ = file.Close()
	}
}

func (f *ompCoreFixture) appendCompactReceipt(t *testing.T, mode string) {
	now := time.Now().UnixMilli()
	digest := compactCoreDigest("/compact")
	if mode == "wrong-digest" {
		digest = compactCoreDigest("/compact ")
	}
	source := "interactive"
	if mode == "wrong-source" {
		source = "tool"
	}
	input := compactCoreRecord("input", now)
	input.Source, input.SHA256 = source, digest
	before := compactCoreRecord("session_before_compact", now+3)
	done := compactCoreRecord("session_compact", now+6)
	done.CompactionID, done.FromExtension = "c953211d", false
	if mode == "auto" {
		done.FromExtension = true
	}
	var body string
	switch mode {
	case "missing":
		body = compactCoreLine(t, input)
	case "reordered":
		body = compactCoreLine(t, input) + compactCoreLine(t, done) + compactCoreLine(t, before)
	case "duplicate":
		body = compactCoreLine(t, input) + compactCoreLine(t, before) + compactCoreLine(t, done) + compactCoreLine(t, done)
	case "drift":
		body = compactCoreLine(t, input) + compactCoreLine(t, before) + compactCoreLine(t, done) + ompCoreSwitchEvent(now+9, ompForeignSession, ompCoreSession)
	default:
		body = compactCoreLine(t, input) + compactCoreLine(t, before) + compactCoreLine(t, done)
	}
	f.appendEvents(body)
}

func runStandaloneCompact(t *testing.T, f *ompCoreFixture, timeout string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		// The exact public entry point, not the command helper.
		return Run([]string{"compact", "worker", "--timeout", timeout}, f.env)
	}()
	return code, out.String(), stderr.String()
}

// unpinCompactNow restores the real clock: the hc fixture pins platform.Now
// to a fixed compose stamp, while the compact loop measures its deadline with
// the real clock.
func unpinCompactNow(t *testing.T) {
	t.Helper()
	old := platform.Now
	platform.Now = time.Now
	t.Cleanup(func() { platform.Now = old })
}

func compactCoreStatus(t *testing.T, out string) string {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
		t.Fatalf("compact JSON %q: %v", out, err)
	}
	status, _ := value["status"].(string)
	return status
}

func compactCoreSends(t *testing.T, f *ompCoreFixture) []string {
	t.Helper()
	var texts []string
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) >= 2 && call.Argv[0] == "send" && call.Argv[1] == "--if" {
			texts = append(texts, call.Argv[len(call.Argv)-1])
		}
	}
	return texts
}

func TestCompactHcManagedOMPStandalone(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	unpinCompactNow(t)
	waitFile := filepath.Join(f.bin, "compact-ready")
	f.setCompactWait(t, waitFile)
	f.watchCompactCoreEvents(t, "ok", false, waitFile)
	code, out, stderr := runStandaloneCompact(t, f, "10000")
	if code != 0 || compactCoreStatus(t, out) != "compacted" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	sends := compactCoreSends(t, f)
	if len(sends) != 1 || sends[0] != "/compact" {
		t.Fatalf("sends=%q, want one /compact", sends)
	}
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && call.Argv[0] == "read" {
			t.Fatalf("screen read under managed Core: %q", call.Argv)
		}
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestDispatchHcManagedOMPCompactThenBrief(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	unpinCompactNow(t)
	waitFile := filepath.Join(f.bin, "compact-ready")
	f.setCompactWait(t, waitFile)
	f.watchCompactCoreEvents(t, "ok", true, waitFile)
	code, out, stderr := f.run(t, "worker", f.brief, "--compact", "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(stderr, "compacted 'worker' in ") {
		t.Fatalf("missing compact note: %q", stderr)
	}
	sends := compactCoreSends(t, f)
	if len(sends) != 2 || sends[0] != "/compact" || !strings.HasPrefix(sends[1], "Read the file ") {
		t.Fatalf("sends=%q, want /compact then one brief", sends)
	}
	// GitHub #62: the managed dispatch admits only after one bounded
	// editor-proof read of the exact terminal; the compact path itself
	// stays screen-blind, so that proof read is the only screen read.
	proofs := 0
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && call.Argv[0] == "read" {
			proofs++
			if want := []string{"read", ompCoreAddress, "--lines", "0", "--json"}; len(call.Argv) != len(want) {
				t.Fatalf("unexpected screen read: %q", call.Argv)
			} else {
				for i := range want {
					if call.Argv[i] != want[i] {
						t.Fatalf("unexpected screen read: %q", call.Argv)
					}
				}
			}
		}
	}
	if proofs != 1 {
		t.Fatalf("editor-proof reads = %d, want exactly one", proofs)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err != nil {
		t.Fatalf("task pointer missing: %v", err)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestCompactHcManagedOMPFailClosed(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name, mode string
		wantCode   int
	}{
		{name: "missing receipt", mode: "missing", wantCode: 9},
		{name: "wrong digest", mode: "wrong-digest", wantCode: 9},
		{name: "wrong source", mode: "wrong-source", wantCode: 9},
		{name: "auto compact", mode: "auto", wantCode: 9},
		{name: "reordered receipt", mode: "reordered", wantCode: 9},
		{name: "duplicate completion", mode: "duplicate", wantCode: 9},
		{name: "same-pid session drift", mode: "drift", wantCode: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			unpinCompactNow(t)
			waitFile := filepath.Join(f.bin, "compact-ready")
			f.setCompactWait(t, waitFile)
			f.watchCompactCoreEvents(t, tc.mode, false, waitFile)
			code, out, stderr := runStandaloneCompact(t, f, "2500")
			if code != tc.wantCode || compactCoreStatus(t, out) != "timeout" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if sends := compactCoreSends(t, f); len(sends) != 1 {
				t.Fatalf("sends=%q, want one /compact and no repeat", sends)
			}
			for _, call := range f.hcCalls(t) {
				if len(call.Argv) > 0 && call.Argv[0] == "read" {
					t.Fatalf("screen read under managed Core: %q", call.Argv)
				}
			}
		})
	}
}

func TestCompactHcManagedOMPBeforeSendRefusal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *ompCoreFixture)
	}{
		{name: "missing argv", setup: func(t *testing.T, f *ompCoreFixture) {
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, nil))
		}},
		{name: "foreign parent before send", setup: func(t *testing.T, f *ompCoreFixture) {
			encoded, _ := json.Marshal(f.healthyArgv())
			f.setGetRecord(t, ompCoreGetRaw("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, "t9", string(encoded)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			unpinCompactNow(t)
			tc.setup(t, f)
			code, out, stderr := runStandaloneCompact(t, f, "5s")
			if code != 2 || out != "" || stderr == "" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and empty stdout", code, out, stderr)
			}
			if sends := compactCoreSends(t, f); len(sends) != 0 {
				t.Fatalf("sends=%q, want zero", sends)
			}
			if _, err := os.Stat(f.eventFile); err != nil {
				t.Fatalf("event file changed: %v", err)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

func TestDispatchHcManagedOMPCompactFailureKeepsTaskState(t *testing.T) {
	f := newOMPCoreFixture(t)
	unpinCompactNow(t)
	encoded, _ := json.Marshal(f.healthyArgv())
	f.setGetRecord(t, ompCoreGetRaw("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, "t9", string(encoded)))
	priorMarker := filepath.Join(f.sd, "wait", "worker.not-received")
	if err := os.WriteFile(priorMarker, []byte("42 prior-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--compact", "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	if sends := compactCoreSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%q, want zero", sends)
	}
	if body, err := os.ReadFile(priorMarker); err != nil || string(body) != "42 prior-marker\n" {
		t.Fatalf("prior marker changed: %q err=%v", body, err)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task pointer created: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("briefs=%v err=%v, want none", entries, err)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestCompactHcNonOMPRefusedBeforeInput(t *testing.T) {
	f := newOMPCoreFixture(t)
	unpinCompactNow(t)
	roster := filepath.Join(f.sd, "agents.tsv")
	body, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte("worker\tt7\tomp\t"), []byte("worker\tt7\tcodex\t"), 1)
	if err := os.WriteFile(roster, body, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runStandaloneCompact(t, f, "5s")
	const want = "soho: compact does not support transport=hc yet; set transport=herdr or see DJA-604\n"
	if code != 2 || out != "" || stderr != want {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 2, empty stdout and %q", code, out, stderr, want)
	}
	if sends := compactCoreSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%q, want zero", sends)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task pointer created: %v", err)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestCompactHcLifecycleLockSingle(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name string
		want int
		run  func(*testing.T, *ompCoreFixture, string)
	}{
		{name: "standalone locks once", want: 1, run: func(t *testing.T, f *ompCoreFixture, waitFile string) {
			if code, out, stderr := runStandaloneCompact(t, f, "10000"); code != 0 || compactCoreStatus(t, out) != "compacted" {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
		}},
		{name: "dispatch compact locks once in dispatch", want: 1, run: func(t *testing.T, f *ompCoreFixture, waitFile string) {
			if code, out, stderr := f.run(t, "worker", f.brief, "--compact", "--no-wait"); code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			unpinCompactNow(t)
			waitFile := filepath.Join(f.bin, "compact-ready")
			f.setCompactWait(t, waitFile)
			f.watchCompactCoreEvents(t, "ok", tc.name != "standalone locks once", waitFile)
			calls := 0
			oldLock := workerLifecycleLock
			workerLifecycleLock = func(sd, agent string) (func(), error) {
				calls++
				return func() {}, nil
			}
			t.Cleanup(func() { workerLifecycleLock = oldLock })
			tc.run(t, f, waitFile)
			if calls != tc.want {
				t.Fatalf("lifecycle locks=%d, want %d", calls, tc.want)
			}
		})
	}
}

// TestCompactHcManagedOMPRecoveryPendingRefuses is the GitHub #62 compact
// discriminator: a bound managed worker whose start was blocked by the
// first-use wizard must refuse independent compact before any input and
// before any task-state change — the recorder sees zero sends and zero
// screen reads — while explicit release and dispatch recovery stay open.
func TestCompactHcManagedOMPRecoveryPendingRefuses(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	f.bindRecoveryPending(t)
	unpinCompactNow(t)
	// The mark alone must refuse, and the visible read is not answered at all:
	// the refusal must come from the binding alone, with zero screen reads:
	// a refusal that had read the screen would answer it with the fixture's
	// settled editor and type into a wizard that was never seen.
	code, out, stderr := runStandaloneCompact(t, f, "3000")
	if code != 4 {
		t.Fatalf("code=%d want 4, out=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(stderr, "pending its first-use setup") || !strings.Contains(stderr, "/compact was not sent") {
		t.Fatalf("stderr = %q, want the recovery-pending refusal naming the wizard path", stderr)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d want zero (no /compact input): %#v", len(sends), sends)
	}
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && (call.Argv[0] == "read" || call.Argv[0] == "keys") {
			t.Fatalf("refused compact touched the screen path: %q", call.Argv)
		}
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("refused compact mutated task state: %v", err)
	}
	if !f.recoveryPending(t) {
		t.Fatal("a refused compact must leave the recovery mark for dispatch")
	}
	f.assertHcNeverTouchedHerdr(t)
}
