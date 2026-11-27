package ompevents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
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
	t.Run("reject incomplete tail", func(t *testing.T) {
		f2, ok := Open(context.Background(), path, dir)
		if !ok {
			t.Fatal("Open failed")
		}
		_ = os.WriteFile(path, []byte(initial+`{"v":1,`), 0o600)
		if _, ok := f2.Read(context.Background(), nil); ok {
			t.Fatal("incomplete tail was admitted")
		}
	})
	t.Run("reject replacement inode", func(t *testing.T) {
		f3, ok := Open(context.Background(), filepath.Join(dir, "replaced.jsonl"), dir)
		if !ok {
			_ = os.WriteFile(filepath.Join(dir, "replaced.jsonl"), []byte(""), 0o600)
			f3, ok = Open(context.Background(), filepath.Join(dir, "replaced.jsonl"), dir)
		}
		if !ok {
			t.Fatal("Open failed")
		}
		_ = os.Remove(filepath.Join(dir, "replaced.jsonl"))
		_ = os.WriteFile(filepath.Join(dir, "replaced.jsonl"), []byte(line(t, rec("input", 30, nil))+"\n"), 0o600)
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
