package pishutdown

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const testTerminal = "hc-child-address-1"

// skipUnlessNoFollowOpenSupported gates a test of the Pi shutdown channel's
// supported path to the platforms where its read primitive exists: every
// channel read (asset, request, receipt, launch index) goes through
// platform.OpenRegularFileNoFollow, which answers errors.ErrUnsupported where
// the open carries no atomic no-follow flag
// (internal/platform/regular_open_other.go, mirrored by
// internal/platform/regular_open_unix.go //go:build unix). Windows keeps the
// fail-closed proof in channel_windows_test.go.
func skipUnlessNoFollowOpenSupported(t *testing.T) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("Pi shutdown channel: unsupported on windows (no atomic no-follow open)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func newLaunch(t *testing.T) *Launch {
	t.Helper()
	l, err := Prepare(t.TempDir())
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return l
}

func writeRecordFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeReceiptNoFail(path string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, b, 0600)
}

func testIdentity(l *Launch) Identity {
	return Identity{
		Version:    Version,
		LaunchID:   l.LaunchID,
		SessionID:  "pi-session-1",
		Nonce:      "nonce-1",
		TerminalID: testTerminal,
	}
}

func testReceipt(id Identity, requestID, state string) Receipt {
	return Receipt{
		Version:    Version,
		LaunchID:   id.LaunchID,
		SessionID:  id.SessionID,
		Nonce:      id.Nonce,
		TerminalID: id.TerminalID,
		RequestID:  requestID,
		State:      state,
	}
}

func ctxDeadlineMS(t *testing.T, ctx context.Context) int64 {
	t.Helper()
	d, ok := ctx.Deadline()
	if !ok {
		t.Fatal("context has no deadline")
	}
	return d.UnixMilli()
}

func TestPreparePrivateIsolatedAsset(t *testing.T) {
	stateDir := t.TempDir()
	l1, err := Prepare(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	l2, err := Prepare(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(l1.Dir) || !filepath.IsAbs(l1.AssetPath) {
		t.Fatalf("paths must be absolute: dir=%q asset=%q", l1.Dir, l1.AssetPath)
	}
	if l1.Dir == l2.Dir || l1.LaunchID == l2.LaunchID {
		t.Fatalf("fresh launches must be isolated: %#v / %#v", l1, l2)
	}

	if runtime.GOOS != "windows" {
		di, err := os.Lstat(l1.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm()&0077 != 0 {
			t.Fatalf("channel dir mode = %o, want 0700", di.Mode().Perm())
		}
		ai, err := os.Lstat(l1.AssetPath)
		if err != nil {
			t.Fatal(err)
		}
		if ai.Mode().Perm()&0077 != 0 {
			t.Fatalf("asset mode = %o, want 0600", ai.Mode().Perm())
		}
	}

	b, err := os.ReadFile(l1.AssetPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if strings.Contains(text, configToken) {
		t.Fatal("asset still carries the unsubstituted config token")
	}
	for _, want := range []string{l1.Dir, l1.LaunchID} {
		quoted, _ := json.Marshal(want)
		if !strings.Contains(text, string(quoted)) {
			t.Fatalf("asset missing JSON-encoded %q", want)
		}
	}
	// Prep happens before terminal.run: no address may be baked into the asset,
	// and only the child's own env may supply it.
	for _, forbidden := range []string{testTerminal, "\"terminalID\""} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("asset carries a terminal value: %q", forbidden)
		}
	}
	// Static contract for the Pi side; its runtime proof belongs to the
	// orchestrator's native slice.
	for _, required := range []string{
		"process.env.HC_TERMINAL_ID", "O_NOFOLLOW", "O_NONBLOCK",
		"lastProcessedRequestID", "flag: \"wx\"", "ctx.shutdown()",
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("asset missing %q", required)
		}
	}
	if strings.Contains(text, "unlinkSync") {
		t.Fatal("asset unlinks the Go-owned request file")
	}
}

func TestRequestMatchingCompletes(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	captured := make(chan RequestRecord, 1)
	go func() {
		deadline := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			var req RequestRecord
			if err := readBoundedJSON(filepath.Join(l.Dir, requestFileName), &req); err == nil {
				captured <- req
				writeReceiptNoFail(filepath.Join(l.Dir, receiptFileName), testReceipt(id, req.RequestID, stateCompleted))
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		captured <- RequestRecord{}
	}()

	outcome, err := Request(ctx, l, testTerminal)
	req := <-captured
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if outcome != OutcomeCompleted {
		t.Fatalf("outcome = %v, want completed", outcome)
	}
	if _, statErr := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("request was not cleared by Go after completion: %v", statErr)
	}
	if req.Version != Version || req.LaunchID != id.LaunchID || req.SessionID != id.SessionID ||
		req.Nonce != id.Nonce || req.TerminalID != id.TerminalID {
		t.Fatalf("request does not repeat identity: %+v", req)
	}
	if req.RequestID == "" {
		t.Fatal("empty request id")
	}
	if req.DeadlineMS != ctxDeadlineMS(t, ctx) {
		t.Fatalf("deadlineMS = %d, want %d", req.DeadlineMS, ctxDeadlineMS(t, ctx))
	}
}

func TestRequestRefusedClearsOwnRequest(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(400 * time.Millisecond)
		for time.Now().Before(deadline) {
			var req RequestRecord
			if err := readBoundedJSON(filepath.Join(l.Dir, requestFileName), &req); err == nil {
				writeReceiptNoFail(filepath.Join(l.Dir, receiptFileName), testReceipt(id, req.RequestID, stateRefused))
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	outcome, err := Request(ctx, l, testTerminal)
	<-done
	if err != nil || outcome != OutcomeRefused {
		t.Fatalf("outcome=%v err=%v, want refused", outcome, err)
	}
	if _, err := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(err) {
		t.Fatalf("own request not cleared after refusal: %v", err)
	}

	// A foreign outstanding request must survive another attempt's cleanup.
	writeRecordFile(t, filepath.Join(l.Dir, requestFileName), RequestRecord{
		Version: Version, LaunchID: id.LaunchID, SessionID: id.SessionID,
		Nonce: id.Nonce, TerminalID: id.TerminalID, RequestID: "foreign",
	})
	clearOwnRequest(l.Dir, "mine")
	var cur RequestRecord
	if err := readBoundedJSON(filepath.Join(l.Dir, requestFileName), &cur); err != nil || cur.RequestID != "foreign" {
		t.Fatalf("foreign request was cleared: %+v err=%v", cur, err)
	}
	clearOwnRequest(l.Dir, "foreign")
	if _, err := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(err) {
		t.Fatalf("foreign request not cleared by its own id: %v", err)
	}
}

func TestRequestRejectsMismatchedRequestID(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)
	writeRecordFile(t, filepath.Join(l.Dir, receiptFileName), testReceipt(id, "stale-request", stateCompleted))

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	outcome, err := Request(ctx, l, testTerminal)
	if err != nil {
		t.Fatal(err)
	}
	if outcome != OutcomeDeadline {
		t.Fatalf("outcome = %v, want deadline for stale request id", outcome)
	}
}

func TestRequestRejectsMismatchedTuple(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)
	stale := testReceipt(id, "will-be-current", stateCompleted)
	stale.SessionID = "another-session"
	writeRecordFile(t, filepath.Join(l.Dir, receiptFileName), stale)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	outcome, err := Request(ctx, l, testTerminal)
	if err != nil || outcome != OutcomeDeadline {
		t.Fatalf("outcome=%v err=%v, want deadline for mismatched tuple", outcome, err)
	}
}

func TestRequestRejectsTerminalMismatch(t *testing.T) {
	l := newLaunch(t)
	id := testIdentity(l)
	id.TerminalID = "hc-other-child"
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	outcome, err := Request(ctx, l, testTerminal)
	if err != nil || outcome != OutcomeUnavailable {
		t.Fatalf("outcome=%v err=%v, want unavailable for terminal mismatch", outcome, err)
	}
	if _, statErr := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("request published for a foreign terminal: %v", statErr)
	}
	if _, err := Request(ctx, l, ""); err == nil {
		t.Fatal("empty expected terminal id was accepted")
	}
}

func TestRequestUnavailableIdentity(t *testing.T) {
	cases := []struct {
		name   string
		write  func(t *testing.T, l *Launch)
		skipOn string
	}{
		{name: "missing", write: func(*testing.T, *Launch) {}},
		{name: "malformed", write: func(t *testing.T, l *Launch) {
			os.WriteFile(filepath.Join(l.Dir, identityFileName), []byte("{not json"), 0600)
		}},
		{name: "wrong version", write: func(t *testing.T, l *Launch) {
			id := testIdentity(l)
			id.Version = 2
			writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)
		}},
		{name: "wrong launch", write: func(t *testing.T, l *Launch) {
			id := testIdentity(l)
			id.LaunchID = "other-launch"
			writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)
		}},
		{name: "oversized", write: func(t *testing.T, l *Launch) {
			os.WriteFile(filepath.Join(l.Dir, identityFileName), []byte(strings.Repeat("x", maxRecordBytes+1)), 0600)
		}},
		{name: "symlink", skipOn: "windows", write: func(t *testing.T, l *Launch) {
			target := filepath.Join(l.Dir, "target.json")
			writeRecordFile(t, target, testIdentity(l))
			if err := os.Symlink(target, filepath.Join(l.Dir, identityFileName)); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipOn == runtime.GOOS {
				t.Skip("symlink setup needs different privileges here")
			}
			l := newLaunch(t)
			tc.write(t, l)
			ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
			defer cancel()
			outcome, err := Request(ctx, l, testTerminal)
			if err != nil {
				t.Fatal(err)
			}
			if outcome != OutcomeUnavailable {
				t.Fatalf("outcome = %v, want unavailable", outcome)
			}
			if _, statErr := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(statErr) {
				t.Fatalf("request published without usable identity: %v", statErr)
			}
		})
	}
}

func TestRequestOversizedOrSymlinkedReceiptIsNotSuccess(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	for _, kind := range []string{"oversized", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "symlink" && runtime.GOOS == "windows" {
				t.Skip("symlink setup needs different privileges here")
			}
			l := newLaunch(t)
			id := testIdentity(l)
			writeRecordFile(t, filepath.Join(l.Dir, identityFileName), id)
			receiptPath := filepath.Join(l.Dir, receiptFileName)
			if kind == "oversized" {
				os.WriteFile(receiptPath, []byte(strings.Repeat("x", maxRecordBytes+1)), 0600)
			} else {
				target := filepath.Join(l.Dir, "target.json")
				writeRecordFile(t, target, testReceipt(id, "symlink-request", stateCompleted))
				if err := os.Symlink(target, receiptPath); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			outcome, err := Request(ctx, l, testTerminal)
			if err != nil || outcome != OutcomeDeadline {
				t.Fatalf("outcome=%v err=%v, want deadline (never success)", outcome, err)
			}
		})
	}
}

func TestRequestAlreadyElapsedDeadline(t *testing.T) {
	l := newLaunch(t)
	writeRecordFile(t, filepath.Join(l.Dir, identityFileName), testIdentity(l))
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	outcome, err := Request(ctx, l, testTerminal)
	if err != nil || outcome != OutcomeDeadline {
		t.Fatalf("outcome=%v err=%v, want deadline", outcome, err)
	}
	if _, statErr := os.Lstat(filepath.Join(l.Dir, requestFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("request published after deadline elapsed: %v", statErr)
	}
}

func TestCompletedReceiptOutsideDeadlineIsNotSuccess(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	reqID := "canceled-request"
	writeRecordFile(t, filepath.Join(l.Dir, receiptFileName), testReceipt(id, reqID, stateCompleted))

	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if got := awaitReceipt(expired, l.Dir, id, reqID); got != OutcomeDeadline {
		t.Fatalf("outcome = %v, want deadline for completed receipt outside deadline", got)
	}

	// Control: the same completed receipt is a success inside the deadline.
	live, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if got := awaitReceipt(live, l.Dir, id, reqID); got != OutcomeCompleted {
		t.Fatalf("control outcome = %v, want completed", got)
	}
}

func TestRequestNoDeadlineIsError(t *testing.T) {
	l := newLaunch(t)
	outcome, err := Request(context.Background(), l, testTerminal)
	if err == nil || outcome != OutcomeUnavailable {
		t.Fatalf("outcome=%v err=%v, want error for deadline-free context", outcome, err)
	}
}

func TestManagedLaunchIDFromArgv(t *testing.T) {
	state := t.TempDir()
	launch, err := Prepare(state)
	if err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(launch.Dir, "extension.ts")
	got, managed := ManagedLaunchIDFromArgv([]string{"/bin/pi", "-e", asset}, state)
	if !managed || got != launch.LaunchID {
		t.Fatalf("id=%q managed=%t, want %q true", got, managed, launch.LaunchID)
	}
	if got, managed := ManagedLaunchIDFromArgv([]string{"/bin/pi", "--model", "old"}, state); managed || got != "" {
		t.Fatalf("legacy argv was read as managed: %q %t", got, managed)
	}
	if got, managed := ManagedLaunchIDFromArgv([]string{"/bin/pi", "-e", asset, "-e", asset}, state); !managed || got != "" {
		t.Fatalf("ambiguous argv was not refused: %q %t", got, managed)
	}
}

func TestRecoverLaunchVerifiesAssetIdentity(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	launch, err := Prepare(state)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := RecoverLaunch(state, launch.LaunchID)
	if err != nil || recovered.Dir != launch.Dir || recovered.AssetPath != launch.AssetPath {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
	if _, err := RecoverLaunch(state, "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("missing launch was recovered")
	}
}

func TestIndexRecordLookupDiscard(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	sd := t.TempDir()
	launch, err := Prepare(sd)
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordLaunch(sd, testTerminal, launch); err != nil {
		t.Fatal(err)
	}
	found, err := LookupLaunch(sd, testTerminal)
	if err != nil {
		t.Fatal(err)
	}
	if found.Dir != launch.Dir || found.AssetPath != launch.AssetPath || found.LaunchID != launch.LaunchID {
		t.Fatalf("lookup=%+v, want %+v", found, launch)
	}
	writeRecordFile(t, filepath.Join(launch.Dir, identityFileName), testIdentity(launch))
	if err := DiscardLaunch(sd, testTerminal); err != nil {
		t.Fatal(err)
	}
	if _, err := LookupLaunch(sd, testTerminal); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("after discard err=%v, want ErrNotManaged", err)
	}
	if _, err := os.Lstat(launch.Dir); !os.IsNotExist(err) {
		t.Fatalf("launch dir survived discard: %v", err)
	}
}

func TestIndexMissingIsLegacy(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	if _, err := LookupLaunch(t.TempDir(), testTerminal); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("err=%v, want ErrNotManaged", err)
	}
}

// TestIndexThatCannotBeProvedAbsentIsUnreadable (SOH-979): only an entry that
// does not exist is "not managed", which lets release end the terminal. A
// dangling link and a directory that cannot be searched keep the refusal.
func TestIndexThatCannotBeProvedAbsentIsUnreadable(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	lookup := func(t *testing.T, prepare func(t *testing.T, path string)) {
		t.Helper()
		sd := t.TempDir()
		path, err := indexPath(sd, testTerminal)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		prepare(t, path)
		if got, err := LookupLaunch(sd, testTerminal); got != nil || !errors.Is(err, ErrUnreadable) {
			t.Fatalf("got=%v err=%v, want ErrUnreadable", got, err)
		}
	}
	t.Run("dangling link", func(t *testing.T) {
		lookup(t, func(t *testing.T, path string) {
			if err := os.Symlink(filepath.Join(filepath.Dir(path), "nowhere"), path); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("unsearchable directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root searches a directory of any mode")
		}
		lookup(t, func(t *testing.T, path string) {
			dir := filepath.Dir(path)
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		})
	})
}

func TestIndexRejectsMalformedAndMismatched(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	sd := t.TempDir()
	launch, err := Prepare(sd)
	if err != nil {
		t.Fatal(err)
	}
	path, err := indexPath(sd, testTerminal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		rec  indexRecord
		want error
	}{
		{name: "wrong version", rec: indexRecord{Version: 2, Address: testTerminal, LaunchID: launch.LaunchID, Dir: launch.Dir}, want: ErrMismatched},
		{name: "wrong address", rec: indexRecord{Version: indexRecordVersion, Address: "t-other", LaunchID: launch.LaunchID, Dir: launch.Dir}, want: ErrMismatched},
		{name: "bad launch id", rec: indexRecord{Version: indexRecordVersion, Address: testTerminal, LaunchID: "not-hex", Dir: launch.Dir}, want: ErrMismatched},
		{name: "escaping dir", rec: indexRecord{Version: indexRecordVersion, Address: testTerminal, LaunchID: launch.LaunchID, Dir: filepath.Join(os.TempDir(), "elsewhere")}, want: ErrMismatched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeRecordFile(t, path, tc.rec)
			if _, err := LookupLaunch(sd, testTerminal); !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
	os.WriteFile(path, []byte(strings.Repeat("x", maxIndexRecordSize+1)), 0600)
	if _, err := LookupLaunch(sd, testTerminal); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("oversized err=%v, want ErrUnreadable", err)
	}
	if runtime.GOOS != "windows" {
		os.Remove(path)
		target := filepath.Join(sd, "target.json")
		writeRecordFile(t, target, indexRecord{Version: indexRecordVersion, Address: testTerminal, LaunchID: launch.LaunchID, Dir: launch.Dir})
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := LookupLaunch(sd, testTerminal); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("symlink err=%v, want ErrUnreadable", err)
		}
	}
}

func TestIndexDoesNotFollowSymlinkedDirectory(t *testing.T) {
	state := t.TempDir()
	other := t.TempDir()
	launch, err := Prepare(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(state, indexDirName)); err != nil {
		t.Fatal(err)
	}
	if err := RecordLaunch(state, testTerminal, launch); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("RecordLaunch err=%v, want ErrUnreadable", err)
	}
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatalf("index escaped into the other directory: entries=%v err=%v", entries, err)
	}
	if _, err := LookupLaunch(state, testTerminal); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("LookupLaunch err=%v, want ErrUnreadable", err)
	}
	if err := DiscardLaunch(state, testTerminal); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("DiscardLaunch err=%v, want ErrUnreadable", err)
	}
	if _, err := os.Lstat(filepath.Join(state, indexDirName)); err != nil {
		t.Fatalf("the unrelated symlink was removed: %v", err)
	}
}

func TestIndexRefusesSymlinkInsideLaunchPath(t *testing.T) {
	state := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(state, "linked")); err != nil {
		t.Fatal(err)
	}
	launch := &Launch{
		Dir:       filepath.Join(state, "linked", "child"),
		LaunchID:  "0123456789abcdef0123456789abcdef",
		AssetPath: filepath.Join(state, "linked", "child", assetFileName),
	}
	if err := RecordLaunch(state, testTerminal, launch); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("RecordLaunch err=%v, want ErrUnreadable", err)
	}
	if err := DiscardPrepared(state, launch); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("DiscardPrepared err=%v, want ErrUnreadable", err)
	}
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatalf("external directory was touched: entries=%v err=%v", entries, err)
	}
}

func TestIndexRecordLaunchRefusesEscapingDir(t *testing.T) {
	sd := t.TempDir()
	launch := &Launch{Dir: filepath.Join(os.TempDir(), "outside-state"), LaunchID: "0123456789abcdef0123456789abcdef"}
	if err := RecordLaunch(sd, testTerminal, launch); !errors.Is(err, ErrMismatched) {
		t.Fatalf("err=%v, want ErrMismatched", err)
	}
}

func TestFreshLaunchCannotAdoptOtherLaunchIdentity(t *testing.T) {
	stateDir := t.TempDir()
	l1, err := Prepare(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	l2, err := Prepare(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	writeRecordFile(t, filepath.Join(l1.Dir, identityFileName), testIdentity(l1))
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	outcome, err := Request(ctx, l2, testTerminal)
	if err != nil || outcome != OutcomeUnavailable {
		t.Fatalf("outcome=%v err=%v, want unavailable for fresh launch", outcome, err)
	}
}

// SOH-810 point fix (third review F2): a refused receipt read with an
// already-expired context stays a refusal, never a deadline, so release
// reports Pi's refusal and does not retry.
func TestRefusedReceiptAtExpiredContextIsRefused(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	l := newLaunch(t)
	id := testIdentity(l)
	reqID := "refused-at-expiry"
	writeRecordFile(t, filepath.Join(l.Dir, receiptFileName), testReceipt(id, reqID, stateRefused))

	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if got := awaitReceipt(expired, l.Dir, id, reqID); got != OutcomeRefused {
		t.Fatalf("outcome = %v, want refused for a refused receipt read after expiry", got)
	}
}
