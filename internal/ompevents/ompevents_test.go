package ompevents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	sessionA  = "01a21ef9-429e-73c3-a9ef-c154bedc9bc8"
	sessionB  = "01a21efa-429e-73c3-a9ef-c154bedc9bc8"
	terminalA = "w0:p0"
	genA      = "gen-a-001"
	digestA   = "12134624ada240460505c0c5527035ef8b8cbeb8e6325f8a45f683267c353382"
)

func expA() Expectation {
	return Expectation{Name: "worker", Pane: "w0:p0", Terminal: terminalA, Session: sessionA, Generation: genA}
}

// skipUnlessNoFollowOpenSupported gates a test of the managed OMP events
// supported path to the platforms where the product has its primitive: every
// read path in this package (Open, ReadLaunchState, ReadDecisionFacts,
// shutdown receipts, model receipts) goes through
// platform.OpenRegularFileNoFollow, which answers errors.ErrUnsupported where
// the open carries no atomic no-follow flag
// (internal/platform/regular_open_other.go, mirrored by
// internal/platform/regular_open_unix.go //go:build unix). Windows keeps the
// fail-closed half: the same reads refuse and the writers never claim success
// without them (TestReadDecisionFactsRefusesSymlinkedGeneration,
// TestShutdownAssetBytesMatchTemplate and the materialize refusals stay on).
func skipUnlessNoFollowOpenSupported(t *testing.T) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("managed OMP events proof: unsupported on windows (no atomic no-follow open)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func rec(typ string, ts int64, extra func(*Record)) Record {
	r := Record{V: 1, Type: typ, PID: 37460, Session: sessionA, Terminal: terminalA, Generation: genA, TS: ts}
	if extra != nil {
		extra(&r)
	}
	return r
}

func line(t *testing.T, r Record) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParse(t *testing.T) {
	good := Record{V: 1, Type: "input", PID: 1, Session: sessionA, Terminal: terminalA, Generation: genA, TS: 5, SHA256: digestA}
	data := []byte(line(t, good) + "\n")
	records, ok := Parse(data)
	if !ok || len(records) != 1 || records[0].SHA256 != digestA {
		t.Fatalf("Parse(%q) = %#v, %v", data, records, ok)
	}
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"empty", "", true},
		{"incomplete tail", strings.TrimSuffix(string(data), "\n"), false},
		{"invalid json", "{not json}\n", false},
		{"missing field", `{"v":1,"type":"input"}` + "\n", false},
		{"wrong version", strings.Replace(string(data), `"v":1`, `"v":2`, 1), false},
		{"blank lines", "\n" + string(data) + "\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := Parse([]byte(tc.data))
			if ok != tc.want {
				t.Fatalf("Parse(%q) ok=%v want %v", tc.data, ok, tc.want)
			}
		})
	}
}

func TestEvaluateInput(t *testing.T) {
	e := expA()
	input := rec("input", 100, func(r *Record) { r.SHA256 = digestA })
	turnStart := rec("turn_start", 110, nil)
	turnEnd := rec("turn_end", 120, nil)

	t.Run("accept", func(t *testing.T) {
		res := EvaluateInput([]Record{input, turnStart, turnEnd}, e, digestA, 0)
		if res.Decision != Accept || res.At != 120 {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("pending before turn completes", func(t *testing.T) {
		res := EvaluateInput([]Record{input, turnStart}, e, digestA, 0)
		if res.Decision != Pending {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("pending before input", func(t *testing.T) {
		res := EvaluateInput(nil, e, digestA, 0)
		if res.Decision != Pending {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject repeated input", func(t *testing.T) {
		res := EvaluateInput([]Record{input, turnStart, turnEnd, rec("input", 130, func(r *Record) { r.SHA256 = digestA })}, e, digestA, 0)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject stale same-pid generation", func(t *testing.T) {
		// Native /new keeps the PID but changes the session. Evidence for the
		// old generation after the switch must not be accepted.
		switchAway := rec("session_switch", 115, func(r *Record) { r.Prev = sessionA; r.Session = sessionB })
		lateInput := rec("input", 120, func(r *Record) { r.SHA256 = digestA; r.Session = sessionB })
		lateTurnEnd := rec("turn_end", 130, func(r *Record) { r.Session = sessionB })
		res := EvaluateInput([]Record{switchAway, lateInput, lateTurnEnd}, e, digestA, 0)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject evidence after generation switch even with old identity", func(t *testing.T) {
		// A forged record that still carries the old session and generation but
		// is written after the native session switch is stale. The generation
		// boundary, not a timestamp, is what refuses it.
		switchAway := rec("session_switch", 115, func(r *Record) { r.Prev = sessionA; r.Session = sessionB })
		forged := rec("input", 120, func(r *Record) { r.SHA256 = digestA })
		res := EvaluateInput([]Record{switchAway, forged, rec("turn_start", 130, nil), rec("turn_end", 140, nil)}, e, digestA, 0)
		if res.Decision != Pending {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject replaced generation digest", func(t *testing.T) {
		replacement := rec("input", 130, func(r *Record) { r.SHA256 = digestA; r.Session = sessionB; r.Generation = "gen-b" })
		res := EvaluateInput([]Record{replacement}, e, digestA, 0)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject mismatched digest", func(t *testing.T) {
		other := rec("input", 100, func(r *Record) { r.SHA256 = strings.Repeat("a", 64) })
		res := EvaluateInput([]Record{other, turnStart, turnEnd}, e, digestA, 0)
		if res.Decision != Pending {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject malformed digest", func(t *testing.T) {
		res := EvaluateInput([]Record{input}, e, "not-a-digest", 0)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject different process same generation", func(t *testing.T) {
		baseline := rec("session_start", 5, nil)
		foreign := rec("input", 100, func(r *Record) { r.SHA256 = digestA; r.PID = 99999 })
		res := EvaluateInput([]Record{baseline, foreign, rec("turn_start", 110, func(r *Record) { r.PID = 99999 }), rec("turn_end", 120, func(r *Record) { r.PID = 99999 })}, e, digestA, 0)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
}

func TestEvaluateCompact(t *testing.T) {
	e := expA()
	compact := func(ts int64, id string, extra func(*Record)) Record {
		return rec("session_compact", ts, func(r *Record) {
			r.CompactionID = id
			if extra != nil {
				extra(r)
			}
		})
	}
	t.Run("accept matching journal id in window", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(150, "89c8e64d", nil)}, e, "89c8e64d", 100, 200)
		if res.Decision != Accept || res.At != 150 {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject old divider before window", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(50, "89c8e64d", nil)}, e, "89c8e64d", 100, 200)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject after dispatch brief", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(250, "89c8e64d", nil)}, e, "89c8e64d", 100, 200)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject mismatched compaction id", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(150, "00000000", nil)}, e, "89c8e64d", 100, 200)
		if res.Decision != Pending {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject ambiguous repeated id", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(150, "89c8e64d", nil), compact(160, "89c8e64d", nil)}, e, "89c8e64d", 100, 200)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject replaced generation", func(t *testing.T) {
		switchAway := rec("session_switch", 120, func(r *Record) { r.Prev = sessionA; r.Session = sessionB })
		late := compact(150, "89c8e64d", func(r *Record) { r.Session = sessionB })
		res := EvaluateCompact([]Record{switchAway, late}, e, "89c8e64d", 100, 200)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
	t.Run("reject invalid window", func(t *testing.T) {
		res := EvaluateCompact([]Record{compact(150, "89c8e64d", nil)}, e, "89c8e64d", 200, 100)
		if res.Decision != Reject {
			t.Fatalf("got %#v", res)
		}
	})
}

func TestFileBoundedReadAndRefusals(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	initial := line(t, rec("session_start", 10, nil)) + "\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	f, ok := Open(context.Background(), path, dir)
	if !ok {
		t.Fatal("Open failed")
	}
	defer f.Close()
	if records, ok := f.Read(context.Background(), nil); !ok || len(records) != 0 {
		t.Fatalf("baseline read = %#v, %v", records, ok)
	}
	if err := os.WriteFile(path, []byte(initial+line(t, rec("input", 20, func(r *Record) { r.SHA256 = digestA }))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	records, ok := f.Read(context.Background(), nil)
	if !ok || len(records) != 1 || records[0].SHA256 != digestA {
		t.Fatalf("appended read = %#v, %v", records, ok)
	}
	t.Run("valid append succeeds and fails closed after Close", func(t *testing.T) {
		acceptedDir := t.TempDir()
		acceptedPath := filepath.Join(acceptedDir, "events.jsonl")
		if err := os.WriteFile(acceptedPath, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		accepted, ok := Open(context.Background(), acceptedPath, acceptedDir)
		if !ok {
			t.Fatal("Open failed")
		}
		appendedRecord := line(t, rec("input", 21, func(r *Record) { r.SHA256 = digestA })) + "\n"
		if err := os.WriteFile(acceptedPath, []byte(initial+appendedRecord), 0o600); err != nil {
			t.Fatal(err)
		}
		got, ok := accepted.Read(context.Background(), nil)
		if !ok || len(got) != 1 || got[0].SHA256 != digestA {
			t.Fatalf("valid append read = %#v, %v", got, ok)
		}
		accepted.Close()
		if _, ok := accepted.Read(context.Background(), nil); ok {
			t.Fatal("read after Close was admitted")
		}
		// Close is idempotent and the failed open is not a panic.
		accepted.Close()
		var zero File
		zero.Close()
		if _, ok := zero.Read(context.Background(), nil); ok {
			t.Fatal("zero-File read was admitted")
		}
	})
	t.Run("reject incomplete tail", func(t *testing.T) {
		f2, ok := Open(context.Background(), path, dir)
		if !ok {
			t.Fatal("Open failed")
		}
		defer f2.Close()
		_ = os.WriteFile(path, []byte(initial+`{"v":1,`), 0o600)
		if _, ok := f2.Read(context.Background(), nil); ok {
			t.Fatal("incomplete tail was admitted")
		}
	})
	t.Run("reject replacement inode", func(t *testing.T) {
		path3 := filepath.Join(dir, "replaced.jsonl")
		if err := os.WriteFile(path3, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		f3, ok := Open(context.Background(), path3, dir)
		if !ok {
			t.Fatal("Open failed")
		}
		defer f3.Close()
		// Unlink the name: the pinned inode stays held and readable through
		// the descriptor even though its path is gone.
		if err := os.Remove(path3); err != nil {
			t.Fatal(err)
		}
		if _, err := f3.file.Stat(); err != nil {
			t.Fatalf("held descriptor is gone after the name was removed: %v", err)
		}
		data := make([]byte, len(initial))
		if _, err := f3.file.ReadAt(data, 0); err != nil {
			t.Fatalf("held descriptor cannot read the original inode after unlink: %v", err)
		}
		if string(data) != initial {
			t.Fatalf("held descriptor read %q, want %q", data, initial)
		}
		// A replacement at the same path must not be accepted.
		if err := os.WriteFile(path3, []byte(line(t, rec("input", 30, nil))+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := f3.Read(context.Background(), nil); ok {
			t.Fatal("replacement inode was admitted")
		}
	})
	t.Run("reject symlink", func(t *testing.T) {
		target := filepath.Join(dir, "real.jsonl")
		_ = os.WriteFile(target, []byte(""), 0o600)
		link := filepath.Join(dir, "link.jsonl")
		_ = os.Symlink(target, link)
		if _, ok := Open(context.Background(), link, dir); ok {
			t.Fatal("symlink was admitted")
		}
	})
	t.Run("reject redirected path", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "events.jsonl")
		_ = os.WriteFile(outside, []byte(""), 0o600)
		if _, ok := Open(context.Background(), outside, dir); ok {
			t.Fatal("redirected path was admitted")
		}
	})
	t.Run("absence", func(t *testing.T) {
		if !Absence(context.Background(), filepath.Join(dir, "missing.jsonl")) {
			t.Fatal("exact absence not reported")
		}
		if Absence(context.Background(), filepath.Join(dir, "events.jsonl")) {
			t.Fatal("present file reported absent")
		}
	})
}

func TestAssetPathVerification(t *testing.T) {
	dir := t.TempDir()
	templates := filepath.Join(dir, "templates")
	if err := os.MkdirAll(templates, 0o700); err != nil {
		t.Fatal(err)
	}
	assetPath := filepath.Join(templates, ObserverAsset)
	if err := os.WriteFile(assetPath, []byte(ObserverBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"SOHO_SKILL_DIR": dir}
	wantPath, err := filepath.EvalSymlinks(assetPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := AssetPath(env, dir)
	if err != nil || got != wantPath {
		t.Fatalf("AssetPath = %q, %v, want %q", got, err, wantPath)
	}
	if err := os.WriteFile(assetPath, []byte(ObserverBytes+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AssetPath(env, dir); err == nil {
		t.Fatal("modified observer asset was admitted")
	}
}

func TestBundledAssetMatchesConstant(t *testing.T) {
	packaged, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ObserverAsset))
	if err != nil {
		t.Fatal(err)
	}
	if string(packaged) != ObserverBytes {
		t.Fatalf("bundled observer asset does not match ObserverBytes (len %d vs %d)", len(packaged), len(ObserverBytes))
	}
}

func TestDigestHelper(t *testing.T) {
	sum := sha256.Sum256([]byte("hello"))
	if !validDigest(hex.EncodeToString(sum[:])) {
		t.Fatal("valid digest rejected")
	}
	if validDigest(strings.ToUpper(hex.EncodeToString(sum[:]))) || validDigest("abc") {
		t.Fatal("malformed digest accepted")
	}
}

// TestObserverEventShapeContext checks the consumer against the exact record
// shape the context-based observer writes. A verified nonempty session from
// the hook context is required; a blank, prior or foreign session can never
// accept an input or a compaction.
func TestObserverEventShapeContext(t *testing.T) {
	e := expA()
	real := func(fields string) []byte { return []byte(fields + "\n") }

	t.Run("context session with digest and completed turn", func(t *testing.T) {
		data := append(real(`{"v":1,"type":"input","pid":37460,"session":"`+sessionA+`","terminal":"`+terminalA+`","generation":"`+genA+`","ts":100,"source":"interactive","sha256":"`+digestA+`"}`),
			real(`{"v":1,"type":"turn_start","pid":37460,"session":"`+sessionA+`","terminal":"`+terminalA+`","generation":"`+genA+`","ts":110}`)...)
		data = append(data, real(`{"v":1,"type":"turn_end","pid":37460,"session":"`+sessionA+`","terminal":"`+terminalA+`","generation":"`+genA+`","ts":120}`)...)
		records, ok := Parse(data)
		if !ok {
			t.Fatal("real-shaped observer records were rejected")
		}
		if res := EvaluateInput(records, e, digestA, 0); res.Decision != Accept {
			t.Fatalf("context session input was not accepted: %#v", res)
		}
	})
	t.Run("blank session from a hook without context is refused", func(t *testing.T) {
		_, ok := Parse(real(`{"v":1,"type":"input","pid":37460,"session":"","terminal":"` + terminalA + `","generation":"` + genA + `","ts":100,"sha256":"` + digestA + `"}`))
		if ok {
			t.Fatal("blank session was admitted")
		}
	})
	t.Run("prior session after native switch is history only", func(t *testing.T) {
		data := real(`{"v":1,"type":"session_switch","pid":37460,"session":"` + sessionB + `","prev":"` + sessionA + `","terminal":"` + terminalA + `","generation":"` + genA + `","ts":115}`)
		data = append(data, real(`{"v":1,"type":"input","pid":37460,"session":"`+sessionA+`","terminal":"`+terminalA+`","generation":"`+genA+`","ts":120,"sha256":"`+digestA+`"}`)...)
		data = append(data, real(`{"v":1,"type":"turn_start","pid":37460,"session":"`+sessionA+`","generation":"`+genA+`","ts":130}`)...)
		data = append(data, real(`{"v":1,"type":"turn_end","pid":37460,"session":"`+sessionA+`","generation":"`+genA+`","ts":140}`)...)
		records, ok := Parse(data)
		if !ok {
			t.Fatal("switch-shaped records were rejected")
		}
		if res := EvaluateInput(records, e, digestA, 0); res.Decision != Pending && res.Decision != Reject {
			t.Fatalf("prior-session input after switch was accepted: %#v", res)
		}
		if records[0].Prev != sessionA || records[0].Session != sessionB {
			t.Fatalf("switch did not record the actual new and previous UUIDs: %#v", records[0])
		}
	})
	t.Run("manual compaction id and automatic flag", func(t *testing.T) {
		manual := real(`{"v":1,"type":"session_compact","pid":37460,"session":"` + sessionA + `","generation":"` + genA + `","ts":150,"compaction_id":"89c8e64d","from_extension":false}`)
		records, ok := Parse(manual)
		if !ok {
			t.Fatal("manual compaction record was rejected")
		}
		if res := EvaluateCompactNew(records, e, "89c8e64d"); res.Decision != Accept {
			t.Fatalf("manual compaction was not accepted: %#v", res)
		}
		auto := real(`{"v":1,"type":"session_compact","pid":37460,"session":"` + sessionA + `","generation":"` + genA + `","ts":150,"compaction_id":"89c8e64d","from_extension":true}`)
		records, ok = Parse(auto)
		if !ok {
			t.Fatal("automatic compaction record was rejected")
		}
		if res := EvaluateCompactNew(records, e, "89c8e64d"); res.Decision != Reject {
			t.Fatalf("automatic compaction was accepted: %#v", res)
		}
	})
	t.Run("compaction after native /new is history only", func(t *testing.T) {
		switchRec := real(`{"v":1,"type":"session_switch","pid":37460,"session":"` + sessionB + `","prev":"` + sessionA + `","terminal":"` + terminalA + `","generation":"` + genA + `","ts":115}`)
		oldCompact := real(`{"v":1,"type":"session_compact","pid":37460,"session":"` + sessionA + `","generation":"` + genA + `","ts":150,"compaction_id":"89c8e64d","from_extension":false}`)
		records, ok := Parse(append(switchRec, oldCompact...))
		if !ok {
			t.Fatal("switch and compaction records were rejected")
		}
		if res := EvaluateCompactNew(records, e, "89c8e64d"); res.Decision == Accept {
			t.Fatalf("old compaction after /new was accepted: %#v", res)
		}
	})
}

func TestObserverTemplateUsesHookContext(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", ObserverAsset))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "ctx?.sessionManager?.getSessionId()") ||
		!strings.Contains(string(data), "(event: any, ctx: any)") ||
		!strings.Contains(string(data), "lastSession") {
		t.Fatal("observer template no longer reads the session from the hook context")
	}
	// The Go record must carry the previous UUID so a switch can be told from
	// a new launch, and it must keep requiring a valid nonempty session.
	b, _ := json.Marshal(Record{V: 1, Type: "session_switch", Session: sessionB, Prev: sessionA, Generation: genA})
	if !strings.Contains(string(b), `"prev":"`+sessionA+`"`) {
		t.Fatalf("Go record does not carry prev: %s", b)
	}
}

const (
	coreTerminal   = "t2"
	corePID        = int64(93407)
	coreGeneration = "0e329f523a216ddb177f1f880669acbc"
)

// TestMaterializeCore proves the explicit native entry takes no terminal
// from its caller: the launched process renders its own HC_TERMINAL_ID and
// emits nothing when it is missing or invalid. The private 0700/0600 state,
// bounded generation token and safe literal substitution are unchanged, and
// the legacy Materialize still writes a quoted literal with an inert guard.
func TestMaterializeCore(t *testing.T) {
	stateDir := t.TempDir()
	observer, events, generation, err := MaterializeCore([]byte(ObserverBytes), stateDir, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if !safeGeneration(generation) {
		t.Fatalf("generation %q is not the exact 32-hex launch token", generation)
	}
	dir := filepath.Dir(observer)
	if filepath.Dir(dir) != filepath.Join(stateDir, "omp-events") || filepath.Base(observer) != "observer-v1.ts" || events != filepath.Join(dir, "events.jsonl") {
		t.Fatalf("paths observer=%q events=%q dir=%q", observer, events, dir)
	}
	// The private 0700/0600 modes are POSIX mode bits: Windows reports
	// ACL-derived pseudo-modes for every file and directory, so the
	// permission check runs only where the platform stores mode bits. The
	// path, ownership-shape and content assertions below all still run.
	if runtime.GOOS != "windows" {
		for _, tc := range []struct {
			path string
			want os.FileMode
		}{
			{dir, 0o700},
			{observer, 0o600},
			{events, 0o600},
		} {
			info, err := os.Stat(tc.path)
			if err != nil {
				t.Fatalf("stat %q: %v", tc.path, err)
			}
			if info.Mode().Perm() != tc.want {
				t.Fatalf("%q perm %o want %o", tc.path, info.Mode().Perm(), tc.want)
			}
		}
	}
	if info, err := os.Stat(events); err != nil || info.Size() != 0 {
		t.Fatalf("event file is not an empty private baseline: info=%v err=%v", info, err)
	}
	body, err := os.ReadFile(observer)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{
		`const TERMINAL = process.env.HC_TERMINAL_ID ?? "";`,
		`if (!/^[a-z0-9_-]{1,32}$/.test(TERMINAL)) return;`,
		`const GENERATION = "` + generation + `";`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("native observer lacks %q", want)
		}
	}
	if n := strings.Count(s, "process.env"); n != 1 {
		t.Fatalf("observer reads %d environment values, want only HC_TERMINAL_ID: %d", n, n)
	}
	if strings.Contains(s, `const TERMINAL = "`) {
		t.Fatal("native observer rendered a caller-supplied or guessed terminal literal")
	}
	for _, stale := range []string{"__SOHO_EVENT_FILE__", "__SOHO_GENERATION__", "__SOHO_TERMINAL_EXPR__", "__SOHO_TERMINAL_GUARD__"} {
		if strings.Contains(s, stale) {
			t.Fatalf("native observer left token %s unreplaced", stale)
		}
	}

	t.Run("legacy terminal is one safely quoted literal with an inert guard", func(t *testing.T) {
		hostile := "a\"\\b\nc"
		legacy, _, _, err := Materialize([]byte(ObserverBytes), stateDir, "worker", hostile)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(legacy)
		if err != nil {
			t.Fatal(err)
		}
		wantLine := `const TERMINAL = ` + strconv.Quote(hostile) + `;`
		found := false
		for _, line := range strings.Split(string(data), "\n") {
			if line == wantLine {
				found = true
			}
			if strings.Contains(line, "__SOHO_") && strings.Contains(line, "TERMINAL") {
				t.Fatalf("legacy observer left a terminal token: %q", line)
			}
		}
		if !found {
			t.Fatalf("legacy observer lacks the safely quoted terminal line %q", wantLine)
		}
	})

	t.Run("a non-absolute state root is refused", func(t *testing.T) {
		if _, _, _, err := MaterializeCore([]byte(ObserverBytes), "relative", "worker"); err == nil {
			t.Fatal("relative native state root was admitted")
		}
	})
}

func coreRec(typ string, ts int64, f func(*Record)) Record {
	r := Record{V: 1, Type: typ, PID: corePID, Session: sessionA, Terminal: coreTerminal, Generation: coreGeneration, TS: ts}
	if f != nil {
		f(&r)
	}
	return r
}

// TestCurrentCoreSession is the exact native identity join. It requires one
// bound nonempty session_start, accepts only a properly linked same-PID
// session_switch, and refuses blank, replaced, foreign, broken-history and
// unbound records. The evidence it returns is only the current UUID.
func TestCurrentCoreSession(t *testing.T) {
	start := coreRec("session_start", 100, nil)
	switchAB := coreRec("session_switch", 200, func(r *Record) { r.Prev = sessionA; r.Session = sessionB })
	inputA := coreRec("input", 150, func(r *Record) { r.SHA256 = digestA })

	cases := []struct {
		name    string
		records []Record
		term    string
		pid     int64
		gen     string
		want    string
		ok      bool
	}{
		{"session start only", []Record{start}, coreTerminal, corePID, coreGeneration, sessionA, true},
		{"linked same-pid switch keeps the new session", []Record{start, switchAB}, coreTerminal, corePID, coreGeneration, sessionB, true},
		{"no records", nil, coreTerminal, corePID, coreGeneration, "", false},
		{"no session start", []Record{inputA}, coreTerminal, corePID, coreGeneration, "", false},
		{"record before session start is unbound", []Record{inputA, start}, coreTerminal, corePID, coreGeneration, "", false},
		{"two starts are ambiguous", []Record{start, coreRec("session_start", 110, nil)}, coreTerminal, corePID, coreGeneration, "", false},
		{"start with a previous uuid is not a start", []Record{coreRec("session_start", 100, func(r *Record) { r.Prev = sessionB })}, coreTerminal, corePID, coreGeneration, "", false},
		{"blank start session", []Record{coreRec("session_start", 100, func(r *Record) { r.Session = "" })}, coreTerminal, corePID, coreGeneration, "", false},
		{"malformed start session", []Record{coreRec("session_start", 100, func(r *Record) { r.Session = "not-a-uuid" })}, coreTerminal, corePID, coreGeneration, "", false},
		{"switch with a wrong previous uuid", []Record{start, coreRec("session_switch", 200, func(r *Record) { r.Prev = sessionB; r.Session = sessionB })}, coreTerminal, corePID, coreGeneration, "", false},
		{"switch with no previous uuid", []Record{start, coreRec("session_switch", 200, func(r *Record) { r.Session = sessionB })}, coreTerminal, corePID, coreGeneration, "", false},
		{"switch to the same session", []Record{start, coreRec("session_switch", 200, nil)}, coreTerminal, corePID, coreGeneration, "", false},
		{"switch from a different pid", []Record{start, coreRec("session_switch", 200, func(r *Record) { r.Prev = sessionA; r.Session = sessionB; r.PID = 99999 })}, coreTerminal, corePID, coreGeneration, "", false},
		{"previous session after the switch is stale", []Record{start, switchAB, inputA}, coreTerminal, corePID, coreGeneration, "", false},
		{"record from another terminal", []Record{start, switchAB, coreRec("input", 300, func(r *Record) { r.Terminal = "t3" })}, coreTerminal, corePID, coreGeneration, "", false},
		{"record with an empty terminal is not bound", []Record{coreRec("session_start", 100, func(r *Record) { r.Terminal = "" })}, coreTerminal, corePID, coreGeneration, "", false},
		{"record from another generation", []Record{start, coreRec("input", 150, func(r *Record) { r.SHA256 = digestA; r.Generation = "gen-b" })}, coreTerminal, corePID, coreGeneration, "", false},
		{"legacy terminal form is not a core anchor", []Record{start}, terminalA, corePID, coreGeneration, "", false},
		{"foreign expected pid", []Record{start}, coreTerminal, 1, coreGeneration, "", false},
		{"zero expected pid", []Record{start}, coreTerminal, 0, coreGeneration, "", false},
		{"foreign expected generation", []Record{start}, coreTerminal, corePID, genA, "", false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got, ok := CurrentCoreSession(tc.records, tc.term, tc.pid, tc.gen)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("CurrentCoreSession = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}

	// The exact private-receipt shape from the binding experiment, joined
	// through the same strict Parse entry point the future consumer uses.
	t.Run("private receipt shape joins to the switched session", func(t *testing.T) {
		data := []byte(`{"v":1,"type":"session_start","pid":93407,"session":"01a21f2e-fe8e-76a2-83f8-9155e80a8d6f","terminal":"t2","generation":"0e329f523a216ddb177f1f880669acbc","ts":1795819503611}` + "\n" +
			`{"v":1,"type":"session_switch","pid":93407,"session":"01a21f2f-00dc-77d7-b9b1-d7d22e3ef802","terminal":"t2","generation":"0e329f523a216ddb177f1f880669acbc","prev":"01a21f2e-fe8e-76a2-83f8-9155e80a8d6f","ts":1795819503859}` + "\n")
		records, ok := Parse(data)
		if !ok {
			t.Fatal("receipt-shaped records were rejected by Parse")
		}
		got, ok := CurrentCoreSession(records, "t2", 93407, "0e329f523a216ddb177f1f880669acbc")
		if !ok || got != "01a21f2f-00dc-77d7-b9b1-d7d22e3ef802" {
			t.Fatalf("receipt join = (%q, %v)", got, ok)
		}
	})
}

// TestBindCoreTerminal pins ownership of one generated binding: a fresh
// launch starts unbound, the exact verified address can be written once, and
// a different terminal can never take over the same generation.
func TestBindCoreTerminal(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	stateDir := t.TempDir()
	_, eventFile, generation, err := MaterializeCore([]byte(ObserverBytes), stateDir, "worker")
	if err != nil {
		t.Fatal(err)
	}
	state := LaunchState{Generation: generation, EventFile: eventFile}
	if !WriteLaunchState(context.Background(), stateDir, "worker", state) {
		t.Fatal("initial binding was refused")
	}
	if got, ok := ReadLaunchState(context.Background(), stateDir, "worker"); !ok || got != state {
		t.Fatalf("initial binding = %+v, %v", got, ok)
	}
	if !BindCoreTerminal(context.Background(), stateDir, "worker", "t7") {
		t.Fatal("binding the exact terminal was refused")
	}
	got, ok := ReadLaunchState(context.Background(), stateDir, "worker")
	if !ok || got.Terminal != "t7" || got.Generation != generation || got.EventFile != eventFile {
		t.Fatalf("bound state = %+v, %v", got, ok)
	}
	if !BindCoreTerminal(context.Background(), stateDir, "worker", "t7") {
		t.Fatal("rebinding the same terminal was refused")
	}
	if BindCoreTerminal(context.Background(), stateDir, "worker", "t9") {
		t.Fatal("a different terminal took over the generation")
	}
	if BindCoreTerminal(context.Background(), stateDir, "worker", "w0:p0") {
		t.Fatal("a legacy terminal form was bound")
	}
	if got, ok := ReadLaunchState(context.Background(), stateDir, "worker"); !ok || got.Terminal != "t7" {
		t.Fatalf("ownership drifted: %+v, %v", got, ok)
	}
}
