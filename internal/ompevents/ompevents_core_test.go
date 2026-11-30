package ompevents

import (
	"encoding/json"
	"testing"
)

// The native Core observer stamps interactive input with source=interactive.
// The strict evaluator must use that field: a matching digest from another
// source is not proof that the composed brief reached the interactive CLI.
const (
	coreSession   = "01a21f47-1491-71d6-88da-04729910c367"
	coreNativePID = int64(54449)
	coreGen       = "abcdef0123456789abcdef0123456789"
	coreTerm      = "t7"
	coreDigest    = "12134624ada240460505c0c5527035ef8b8cbeb8e6325f8a45f683267c353382"
)

func coreExp() Expectation {
	return Expectation{Name: "worker", Pane: coreTerm, Terminal: coreTerm, Session: coreSession, Generation: coreGen}
}

func coreLine(t *testing.T, typ string, ts int64, source, digest string) string {
	t.Helper()
	r := Record{V: 1, Type: typ, PID: coreNativePID, Session: coreSession, Terminal: coreTerm, Generation: coreGen, TS: ts, Source: source, SHA256: digest}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(body) + "\n"
}

func coreRecords(t *testing.T, source string, turn bool, extraInput bool) []Record {
	t.Helper()
	data := coreLine(t, "session_start", 100, "", "")
	data += coreLine(t, "input", 110, source, coreDigest)
	if extraInput {
		data += coreLine(t, "input", 115, source, coreDigest)
	}
	if turn {
		data += coreLine(t, "turn_start", 120, "", "")
		data += coreLine(t, "turn_end", 130, "", "")
	}
	records, ok := Parse([]byte(data))
	if !ok {
		t.Fatal("fixture records failed to parse")
	}
	return records
}

func TestEvaluateInputCoreInteractiveSource(t *testing.T) {
	e := coreExp()
	t.Run("interactive input with a completed turn is accepted", func(t *testing.T) {
		res := EvaluateInputCore(coreRecords(t, "interactive", true, false), e, coreDigest, 0)
		if res.Decision != Accept {
			t.Fatalf("decision=%v want accept: %+v", res.Decision, res)
		}
	})
	t.Run("same digest from a non-interactive source is not receipt", func(t *testing.T) {
		records := coreRecords(t, "tool", true, false)
		if res := EvaluateInputCore(records, e, coreDigest, 0); res.Decision == Accept {
			t.Fatalf("strict decision=%v want non-accept: %+v", res.Decision, res)
		}
		// The legacy evaluator is unchanged: it does not read Source.
		if res := EvaluateInput(records, e, coreDigest, 0); res.Decision != Accept {
			t.Fatalf("legacy evaluator changed: %+v", res)
		}
	})
	t.Run("missing turn stays pending", func(t *testing.T) {
		if res := EvaluateInputCore(coreRecords(t, "interactive", false, false), e, coreDigest, 0); res.Decision == Accept {
			t.Fatalf("decision=%v want non-accept without a turn: %+v", res.Decision, res)
		}
	})
	t.Run("repeated interactive input is rejected", func(t *testing.T) {
		if res := EvaluateInputCore(coreRecords(t, "interactive", true, true), e, coreDigest, 0); res.Decision != Reject {
			t.Fatalf("decision=%v want reject: %+v", res.Decision, res)
		}
	})
	t.Run("wrong digest is not receipt", func(t *testing.T) {
		records := coreRecords(t, "interactive", true, false)
		wrong := coreDigest[:len(coreDigest)-1] + "0"
		if res := EvaluateInputCore(records, e, wrong, 0); res.Decision == Accept {
			t.Fatalf("decision=%v want non-accept: %+v", res.Decision, res)
		}
	})
}
