package ompevents

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const (
	compactCoreSession = "01a21fa3-33c9-73f4-aa43-802b06cf8dae"
	compactCorePID     = int64(21434)
	compactCoreGen     = "61ce44735b2e9c7bac04770be477bc03"
	compactCoreTerm    = "t2"
	compactCoreID      = "c953211d"
)

func compactCoreExp() Expectation {
	return Expectation{Name: "worker", Pane: compactCoreTerm, Terminal: compactCoreTerm, Session: compactCoreSession, Generation: compactCoreGen}
}

func compactDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// compactCoreFixture writes the exact ordered native event shape captured in
// compact-proof.json. mode selects the one discriminator per case.
func compactCoreFixture(t *testing.T, mode string) []Record {
	t.Helper()
	digest := compactDigest("/compact")
	if mode == "wrong-digest" {
		digest = compactDigest("/compact ")
	}
	source := "interactive"
	if mode == "wrong-source" {
		source = "tool"
	}
	line := func(r Record) string {
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		// The native observer always emits an explicit Boolean marker.
		if r.Type == "session_compact" {
			fields["from_extension"] = r.FromExtension
		}
		out, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(out) + "\n"
	}
	base := func(typ string, ts int64) Record {
		return Record{V: 1, Type: typ, PID: compactCorePID, Session: compactCoreSession, Terminal: compactCoreTerm, Generation: compactCoreGen, TS: ts}
	}
	input := base("input", 100)
	input.Source, input.SHA256 = source, digest
	before := base("session_before_compact", 110)
	done := base("session_compact", 120)
	done.CompactionID, done.FromExtension = compactCoreID, false
	var data string
	switch mode {
	case "missing-boundary":
		data = line(input) + line(done)
	case "reordered":
		data = line(input) + line(done) + line(before)
	case "auto":
		done.FromExtension = true
		data = line(input) + line(before) + line(done)
	case "duplicate":
		data = line(input) + line(before) + line(done) + line(done)
	case "stale":
		input.Generation = "ffffffffffffffffffffffffffffffff"
		data = line(input) + line(before) + line(done)
	case "empty-id":
		done.CompactionID = ""
		data = line(input) + line(before) + line(done)
	default:
		data = line(input) + line(before) + line(done)
	}
	records, ok := Parse([]byte(data))
	if !ok {
		t.Fatal("fixture failed to parse")
	}
	return records
}

func TestEvaluateCompactCoreOrderedReceipt(t *testing.T) {
	e := compactCoreExp()
	digest := compactDigest("/compact")
	t.Run("captured triple is accepted", func(t *testing.T) {
		res := EvaluateCompactCore(compactCoreFixture(t, "ok"), e, digest)
		if res.Decision != Accept || !strings.Contains(res.Reason, "ordered") {
			t.Fatalf("decision=%v reason=%q", res.Decision, res.Reason)
		}
	})
	for _, mode := range []string{"wrong-digest", "wrong-source", "missing-boundary", "reordered", "auto", "duplicate", "stale", "empty-id"} {
		t.Run(mode, func(t *testing.T) {
			res := EvaluateCompactCore(compactCoreFixture(t, mode), e, digest)
			if res.Decision == Accept {
				t.Fatalf("%s was accepted: %+v", mode, res)
			}
		})
	}
}

// TestIndependentCompactRejectsUnsafeReceipt is the audited four-case
// regression: an absent or null manual marker, an unrelated interactive
// input between command and boundary, and an extra out-of-order completion
// must all be rejected, while the real explicit-false shape is accepted.
func TestIndependentCompactRejectsUnsafeReceipt(t *testing.T) {
	good := compactCoreFixture(t, "ok")
	input, boundary, completion := good[0], good[1], good[2]
	extraInput := input
	extraInput.TS++
	extraInput.SHA256 = compactDigest("a synthetic unrelated input")
	earlyCompletion := completion
	earlyCompletion.TS = input.TS + 1
	for _, tc := range []struct {
		name   string
		events []Record
		marker any
		omit   bool
	}{
		{name: "missing manual provenance", events: good, omit: true},
		{name: "null manual provenance", events: good},
		{name: "unrelated interactive input", events: []Record{input, extraInput, boundary, completion}, marker: false},
		{name: "out of order extra completion", events: []Record{input, earlyCompletion, boundary, completion}, marker: false},
		{name: "valid control", events: good, marker: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			enc := json.NewEncoder(&data)
			for _, event := range tc.events {
				raw, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]any
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				if event.Type == "session_compact" && !tc.omit {
					fields["from_extension"] = tc.marker
				}
				if err := enc.Encode(fields); err != nil {
					t.Fatal(err)
				}
			}
			records, ok := Parse(data.Bytes())
			accepted := ok && EvaluateCompactCore(records, compactCoreExp(), compactDigest("/compact")).Decision == Accept
			if want := tc.name == "valid control"; accepted != want {
				t.Errorf("accepted=%t, want %t", accepted, want)
			}
		})
	}
}

// The exact captured native receipt from compact-proof.json: the observer
// writes from_extension:false as an actual JSON Boolean.
const nativeCompactCapture = `{"v":1,"type":"input","pid":21434,"session":"01a21fa3-33c9-73f4-aa43-802b06cf8dae","terminal":"t2","generation":"61ce44735b2e9c7bac04770be477bc03","ts":1795827127378,"source":"interactive","sha256":"52e657bd1470bb75a808df9dbe93b8f82606f0b614db4d82e9a09dd291bf3f74"}
{"v":1,"type":"session_before_compact","pid":21434,"session":"01a21fa3-33c9-73f4-aa43-802b06cf8dae","terminal":"t2","generation":"61ce44735b2e9c7bac04770be477bc03","ts":1795827127381}
{"v":1,"type":"session_compact","pid":21434,"session":"01a21fa3-33c9-73f4-aa43-802b06cf8dae","terminal":"t2","generation":"61ce44735b2e9c7bac04770be477bc03","ts":1795827127389,"compaction_id":"c953211d","from_extension":false}
`

func TestNativeCompactExplicitFalseCaptured(t *testing.T) {
	records, ok := Parse([]byte(nativeCompactCapture))
	if !ok || len(records) != 3 {
		t.Fatalf("captured receipt did not parse: %d events", len(records))
	}
	if !records[2].FromExtensionKnown || records[2].FromExtension {
		t.Fatalf("explicit false marker was lost: %+v", records[2])
	}
	exp := Expectation{Name: "worker", Pane: "t2", Terminal: "t2",
		Session: "01a21fa3-33c9-73f4-aa43-802b06cf8dae", Generation: "61ce44735b2e9c7bac04770be477bc03"}
	if res := EvaluateCompactCore(records, exp, compactDigest("/compact")); res.Decision != Accept {
		t.Fatalf("real explicit-false receipt rejected: %+v", res)
	}
	// Legacy evaluators keep their old shape and stored-record compatibility.
	if res := EvaluateCompactNew(records, exp, "c953211d"); res.Decision != Accept {
		t.Fatalf("legacy compact evaluator changed: %+v", res)
	}
}
