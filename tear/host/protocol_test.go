// Tests for the tear host codec (protocol.go), the fake hc's argv planning
// (fakehc) and the trial/process identity rules (main.go), SOH-823 stage 1
// correction round 1. Every test goes through the production path: the
// decoder (parseRequest), the serve loop (serve), the real fakehc binary,
// the host's open/settle/close handlers, and the installed @anomaly/tear
// reference decoder for the interoperability proof.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/djalmajr/soho/internal/testutil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------------------------
// Strict request decoding (F1): the class variants F1.2–F1.5 and the
// neighbouring shapes, each a named subtest through parseRequest.

func TestParseRequestStrictCodec(t *testing.T) {
	accept := []struct{ name, line string }{
		{"describe_minimal", `{"v":4,"id":1,"op":"describe"}`},
		{"close_minimal", `{"v":4,"id":9,"op":"close"}`},
		{"open_full", `{"v":4,"id":4,"op":"open","test":"roster","seed":"1","nowNs":"2","nodes":["soho"],"urls":{},"dataDir":"/tmp/x","sharedDir":"/tmp/s","recordDir":"/tmp/r","bug":null,"restart":false}`},
		{"open_bug_string", `{"v":4,"id":4,"op":"open","seed":"0","nowNs":"0","nodes":[],"urls":{},"dataDir":"","bug":"stale-roster","restart":true}`},
		{"act_null_action", `{"v":4,"id":5,"op":"act","node":"soho","nowNs":"3","action":null,"schedules":{}}`},
		{"act_object_action", `{"v":4,"id":5,"op":"act","node":"soho","nowNs":"3","action":{"op":"spawn","name":"w0"},"schedules":{"platform":{"strategy":"random","seed":"7"}}}`},
		{"turn_timers", `{"v":4,"id":6,"op":"turn","node":"soho","nowNs":"4","timers":true,"schedules":{}}`},
		{"turn_deliver", `{"v":4,"id":6,"op":"turn","node":"soho","nowNs":"4","deliver":{"seq":"1","conn":"c","from":"a","to":"soho","kind":"end"},"schedules":{}}`},
		{"settle", `{"v":4,"id":7,"op":"settle","node":"soho","nowNs":"5"}`},
		{"evict", `{"v":4,"id":7,"op":"evict","node":"soho","nowNs":"5"}`},
		{"check_empty_calls", `{"v":4,"id":8,"op":"check","nowNs":"6","calls":[]}`},
		{"reply_calls", `{"v":4,"id":8,"op":"reply","node":"soho","nowNs":"6","calls":[{"id":"c1","service":"s","method":"m","path":"/p","headers":{},"body":null,"started":true}]}`},
	}
	for _, tc := range accept {
		t.Run("accepts/"+tc.name, func(t *testing.T) {
			req, err := parseRequest(tc.line)
			if err != nil {
				t.Fatalf("parseRequest(%s) = %v, want accepted", tc.line, err)
			}
			if req.ID == 0 {
				t.Errorf("parseRequest(%s) lost the request id", tc.line)
			}
		})
	}

	reject := []struct{ name, line, wantIn string }{
		// F1.2: an unknown request field is an error.
		{"F1.2_unknown_field", `{"v":4,"id":1,"op":"describe","extra":true}`, "unknown field 'extra'"},
		{"F1.2_unknown_field_on_open", `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":null,"restart":false,"extra":1}`, "unknown field 'extra'"},
		// F1.3: a missing (or invalid) id is an error.
		{"F1.3_missing_id", `{"v":4,"op":"describe"}`, "missing or invalid id"},
		{"F1.3_string_id", `{"v":4,"id":"1","op":"describe"}`, "missing or invalid id"},
		{"F1.3_negative_id", `{"v":4,"id":-1,"op":"describe"}`, "missing or invalid id"},
		{"F1.3_unsafe_id", `{"v":4,"id":9007199254740993,"op":"describe"}`, "missing or invalid id"},
		// F1.4: trailing JSON is an error.
		{"F1.4_trailing_json", `{"v":4,"id":3,"op":"describe"} trailing`, "invalid JSON"},
		{"F1.4_second_frame", `{"v":4,"id":3,"op":"describe"}{"v":4,"id":4,"op":"close"}`, "invalid JSON"},
		// F1.5: a numeric clock is an error — clocks are decimal u64 strings.
		{"F1.5_numeric_nowNs_open", `{"v":4,"id":4,"op":"open","seed":"1","nowNs":1,"nodes":["soho"],"urls":{},"dataDir":"","bug":null,"restart":false}`, "decimal u64 string"},
		{"F1.5_numeric_seed", `{"v":4,"id":4,"op":"open","seed":1,"nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":null,"restart":false}`, "decimal u64 string"},
		{"F1.5_numeric_nowNs_settle", `{"v":4,"id":7,"op":"settle","node":"soho","nowNs":5}`, "decimal u64 string"},
		{"F1.5_negative_clock", `{"v":4,"id":7,"op":"settle","node":"soho","nowNs":"-1"}`, "decimal u64 string"},
		{"F1.5_overflow_clock", `{"v":4,"id":7,"op":"settle","node":"soho","nowNs":"18446744073709551616"}`, "fit in 64 bits"},
		// The frame and version envelope.
		{"missing_version", `{"id":1,"op":"describe"}`, "unsupported protocol version"},
		{"wrong_version", `{"v":3,"id":1,"op":"describe"}`, "unsupported protocol version"},
		{"string_version", `{"v":"4","id":1,"op":"describe"}`, "unsupported protocol version"},
		{"non_object_frame", `[{"v":4,"id":1,"op":"describe"}]`, "frame must be a JSON object"},
		{"null_frame", `null`, "frame must be a JSON object"},
		{"unknown_op", `{"v":4,"id":1,"op":"nope"}`, "unknown op: nope"},
		{"missing_op", `{"v":4,"id":1}`, "unknown op: undefined"},
		// Per-op field rules.
		{"open_missing_nodes", `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","urls":{},"dataDir":"","bug":null,"restart":false}`, "missing field 'nodes'"},
		{"open_duplicate_nodes", `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":["soho","soho"],"urls":{},"dataDir":"","bug":null,"restart":false}`, "has duplicates"},
		{"open_bug_number", `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":5,"restart":false}`, "string or null"},
		{"open_missing_restart", `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":null}`, "missing field 'restart'"},
		{"act_missing_action", `{"v":4,"id":1,"op":"act","node":"soho","nowNs":"1","schedules":{}}`, "missing field 'action'"},
		{"act_missing_schedules", `{"v":4,"id":1,"op":"act","node":"soho","nowNs":"1","action":null}`, "missing field 'schedules'"},
		{"turn_both_deliver_timers", `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","deliver":{"seq":"1","conn":"c","from":"a","to":"soho","kind":"end"},"timers":true,"schedules":{}}`, "exactly one"},
		{"turn_neither", `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","schedules":{}}`, "exactly one"},
		{"turn_timers_not_true", `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","timers":1,"schedules":{}}`, "'timers' must be true"},
		{"turn_deliver_other_node", `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","deliver":{"seq":"1","conn":"c","from":"a","to":"other","kind":"end"},"schedules":{}}`, "not 'soho'"},
		{"turn_deliver_missing_seq", `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","deliver":{"conn":"c","from":"a","to":"soho","kind":"end"},"schedules":{}}`, "seq"},
		{"choices_missing_calls", `{"v":4,"id":1,"op":"choices","nowNs":"1"}`, "missing field 'calls'"},
		{"check_call_unknown_field", `{"v":4,"id":1,"op":"check","nowNs":"1","calls":[{"id":"c1","service":"s","method":"m","path":"/p","headers":{},"body":null,"started":true,"bogus":1}]}`, "unknown field 'bogus'"},
		{"check_call_duplicate_id", `{"v":4,"id":1,"op":"check","nowNs":"1","calls":[{"id":"c1","service":"s","method":"m","path":"/p","headers":{},"body":null,"started":true},{"id":"c1","service":"s","method":"m","path":"/p","headers":{},"body":null,"started":true}]}`, "twice"},
		{"schedule_numeric_seed", `{"v":4,"id":1,"op":"act","node":"soho","nowNs":"1","action":null,"schedules":{"platform":{"strategy":"random","seed":7}}}`, "decimal u64 string"},
		{"schedule_bad_strategy", `{"v":4,"id":1,"op":"act","node":"soho","nowNs":"1","action":null,"schedules":{"platform":{"strategy":"dice","seed":"7"}}}`, "random"},
	}
	for _, tc := range reject {
		t.Run("rejects/"+tc.name, func(t *testing.T) {
			_, err := parseRequest(tc.line)
			if err == nil {
				t.Fatalf("parseRequest(%s) accepted, want rejection naming %q", tc.line, tc.wantIn)
			}
			if !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("parseRequest(%s) error = %q, want it to name %q", tc.line, err, tc.wantIn)
			}
		})
	}
}

// TestReplyCarriesForced is the F1.1 guard on the reply side: every reply's
// schedule logs carry the required 'forced' field, and a failed check's error
// carries its named failure — the shape the installed reference decoder
// requires of every line it reads.
func TestReplyCarriesForced(t *testing.T) {
	line, err := newReply(1, []string{nodeName}).line()
	if err != nil {
		t.Fatalf("reply line: %v", err)
	}
	var o map[string]any
	if err := json.Unmarshal([]byte(line), &o); err != nil {
		t.Fatalf("reply is not JSON: %v", err)
	}
	decisions, ok := o["decisions"].(map[string]any)
	if !ok {
		t.Fatalf("reply decisions is not an object: %s", line)
	}
	for _, stream := range []string{"platform", "runtime"} {
		log, ok := decisions[stream].(map[string]any)
		if !ok {
			t.Fatalf("decisions.%s is not an object: %s", stream, line)
		}
		forced, ok := log["forced"]
		if !ok {
			t.Errorf("decisions.%s is missing the required 'forced' field: %s", stream, line)
			continue
		}
		if forced != float64(0) {
			t.Errorf("decisions.%s.forced = %v, want 0", stream, forced)
		}
	}
	// A failed check reply: assert error with its named failure.
	bad, err := newReply(2, nil).failAssert("no-duplicates", "dup", "one", "many").line()
	if err != nil {
		t.Fatalf("failed reply line: %v", err)
	}
	var bo map[string]any
	if err := json.Unmarshal([]byte(bad), &bo); err != nil {
		t.Fatalf("failed reply is not JSON: %v", err)
	}
	errBody, ok := bo["error"].(map[string]any)
	if !ok || errBody["kind"] != "assert" {
		t.Fatalf("failed reply error is not an assert: %s", bad)
	}
	failure, ok := errBody["failure"].(map[string]any)
	if !ok || failure["name"] != "no-duplicates" {
		t.Errorf("failed reply failure is not named: %s", bad)
	}
	if _, hasResult := bo["result"]; hasResult {
		t.Errorf("a failed reply carries 'result': %s", bad)
	}
}

// TestServeParseErrorReplyCarriesID is F2.4: a request line that fails
// strict decoding with an id is answered the way the protocol says — a
// failed reply of kind "protocol" carrying the request's id (the
// reference's dispatcher.protocolFailure) — and serving continues: the next
// well-formed frame still gets its reply.
func TestServeParseErrorReplyCarriesID(t *testing.T) {
	var out bytes.Buffer
	in := strings.NewReader(`{"v":4,"id":42,"op":"describe","extra":true}` + "\n" +
		`{"v":4,"id":43,"op":"describe"}` + "\n")
	seen := 0
	err := serve(in, &out, func(req Request) (*Reply, error) {
		seen++
		return newReply(req.ID, nil).okResult(nil), nil
	})
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	if seen != 1 {
		t.Fatalf("handler ran %d times, want once (for the frame after the refusal)", seen)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("serve wrote %d replies, want 2 (the refusal and the next frame's): %q", len(lines), out.String())
	}
	var reply Reply
	if err := json.Unmarshal([]byte(lines[0]), &reply); err != nil {
		t.Fatalf("first reply is not JSON: %v (%s)", err, lines[0])
	}
	if reply.ID != 42 || reply.OK || reply.Error == nil || reply.Error.Kind != "protocol" {
		t.Errorf("reply = %+v, want id 42, ok=false, kind protocol", reply)
	}
	var next Reply
	if err := json.Unmarshal([]byte(lines[1]), &next); err != nil {
		t.Fatalf("second reply is not JSON: %v (%s)", err, lines[1])
	}
	if next.ID != 43 || !next.OK {
		t.Errorf("second reply = %+v, want id 43 ok: serving must continue after an id-bearing refusal", next)
	}
}

// TestServeIdlessDecodeErrorStopsWithoutFrame is F2.1–F2.3: a decode
// failure without an id — a missing or invalid id, trailing JSON, an
// unparsable or non-object frame — writes no frame and stops serving, the
// way the reference's serveSystemOn rethrows ProtocolErrors whose id is
// undefined (dist/host/system/dispatcher.js). The handler never runs.
func TestServeIdlessDecodeErrorStopsWithoutFrame(t *testing.T) {
	cases := []struct{ name, line string }{
		{"F2.1_missing_id", `{"v":4,"op":"describe"}`},
		{"F2.1_string_id", `{"v":4,"id":"1","op":"describe"}`},
		{"F2.1_negative_id", `{"v":4,"id":-1,"op":"describe"}`},
		{"F2.2_trailing_json", `{"v":4,"id":3,"op":"describe"} trailing`},
		{"F2.2_second_frame", `{"v":4,"id":3,"op":"describe"}{"v":4,"id":4,"op":"close"}`},
		{"F2.3_unparsable_frame", `not json at all`},
		{"F2.3_non_object_frame", `[1,2]`},
		{"F2.3_null_frame", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			handled := 0
			err := serve(strings.NewReader(tc.line+"\n"), &out, func(req Request) (*Reply, error) {
				handled++
				return newReply(req.ID, nil).okResult(nil), nil
			})
			if err == nil {
				t.Fatalf("serve accepted %q, want the id-less failure to stop it", tc.line)
			}
			if handled != 0 {
				t.Errorf("handler ran %d times, want 0", handled)
			}
			if out.Len() != 0 {
				t.Errorf("serve wrote %q, want no frame for an id-less failure", out.String())
			}
		})
	}
}

// chunkLine builds one chunk envelope line, the wire shape tear's
// encodeChunkedFrame writes.
func chunkLine(streamID string, seq, total int, data []byte) string {
	env, err := json.Marshal(map[string]any{
		"v": protocolVersion,
		"chunk": map[string]any{
			"id":    streamID,
			"seq":   seq,
			"total": total,
			"data":  base64.StdEncoding.EncodeToString(data),
		},
	})
	if err != nil {
		panic(err)
	}
	return string(env)
}

// TestServeReassemblesChunkedRequest is F1.6: a request split into two chunk
// frames reassembles into one request, answered with one reply.
func TestServeReassemblesChunkedRequest(t *testing.T) {
	frame := `{"v":4,"id":7,"op":"describe"}`
	half := len(frame) / 2
	input := chunkLine("1", 0, 2, []byte(frame[:half])) + "\n" +
		chunkLine("1", 1, 2, []byte(frame[half:])) + "\n"
	var out bytes.Buffer
	seen := []Request{}
	err := serve(strings.NewReader(input), &out, func(req Request) (*Reply, error) {
		seen = append(seen, req)
		return newReply(req.ID, nil).okResult(nil), nil
	})
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	if len(seen) != 1 || seen[0].ID != 7 || seen[0].Op != "describe" {
		t.Fatalf("reassembled requests = %+v, want one describe with id 7", seen)
	}
	var replies int
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var reply Reply
		if err := json.Unmarshal([]byte(line), &reply); err != nil {
			t.Fatalf("reply line is not JSON: %q", line)
		}
		if reply.ID != 7 || !reply.OK {
			t.Errorf("reply = %+v, want id 7 ok", reply)
		}
		replies++
	}
	if replies != 1 {
		t.Errorf("replies = %d, want exactly 1 for the reassembled frame", replies)
	}
}

// TestServeLineCapBoundary: a request exactly at the 1 MiB line cap is
// accepted (the cap is inclusive), and an empty single chunk reassembles into
// the empty frame, which strict decoding refuses as invalid JSON.
func TestServeLineCapBoundary(t *testing.T) {
	prefix := `{"v":4,"id":1,"op":"open","test":"t","seed":"1","nowNs":"1","nodes":["soho"],"urls":{},"bug":null,"restart":false,"dataDir":"`
	suffix := `"}`
	pad := maxLineBytes - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatalf("test frame longer than the cap")
	}
	line := prefix + strings.Repeat("x", pad) + suffix
	if len(line) != maxLineBytes {
		t.Fatalf("fixture is %d bytes, want exactly %d", len(line), maxLineBytes)
	}
	var out bytes.Buffer
	seen := 0
	err := serve(strings.NewReader(line+"\n"), &out, func(req Request) (*Reply, error) {
		seen++
		return newReply(req.ID, nil).okResult(nil), nil
	})
	if err != nil {
		t.Fatalf("serve at the exact cap: %v", err)
	}
	if seen != 1 {
		t.Fatalf("request at the exact cap was not handled (%d)", seen)
	}

	// An empty chunk of a one-chunk frame reassembles into the empty frame,
	// which strict decoding refuses as invalid JSON — a failure without an
	// id, so the reference writes no frame and stops: so does serve.
	var out2 bytes.Buffer
	in2 := strings.NewReader(chunkLine("2", 0, 1, []byte{}) + "\n")
	err = serve(in2, &out2, func(req Request) (*Reply, error) {
		t.Errorf("handler ran for the empty frame: %+v", req)
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Errorf("serve with an empty chunk: err = %v, want the id-less invalid-JSON stop", err)
	}
	if out2.Len() != 0 {
		t.Errorf("empty frame wrote %q, want no frame for an id-less failure", out2.String())
	}
}

// TestFrameReassemblerValidation: the chunk envelope's hostile shapes are
// errors, and a frame truncated at EOF is an error.
func TestFrameReassemblerValidation(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{"duplicate_seq", []string{chunkLine("1", 0, 2, []byte("{}")), chunkLine("1", 0, 2, []byte("{}"))}, "duplicate seq 0"},
		{"seq_out_of_range", []string{`{"v":4,"chunk":{"id":"1","seq":2,"total":2,"data":""}}`}, "out of range"},
		{"seq_missing", []string{`{"v":4,"chunk":{"id":"1","total":2,"data":""}}`}, "out of range"},
		{"total_missing", []string{`{"v":4,"chunk":{"id":"1","seq":0,"data":""}}`}, "'total' must be at least 1"},
		{"unknown_chunk_field", []string{`{"v":4,"chunk":{"id":"1","seq":0,"total":1,"data":"","x":1}}`}, "unknown field 'x'"},
		{"unknown_envelope_field", []string{`{"v":4,"chunk":{"id":"1","seq":0,"total":1,"data":""},"x":1}`}, "unknown envelope field 'x'"},
		{"wrong_version", []string{`{"v":3,"chunk":{"id":"1","seq":0,"total":1,"data":""}}`}, "unsupported protocol version"},
		{"non_string_id", []string{`{"v":4,"chunk":{"id":1,"seq":0,"total":1,"data":""}}`}, "decimal u64 string"},
		{"oversized_id", []string{`{"v":4,"chunk":{"id":"9007199254740993","seq":0,"total":1,"data":""}}`}, "exceeds MAX_ID"},
		{"bad_base64", []string{`{"v":4,"chunk":{"id":"1","seq":0,"total":1,"data":"!!!!"}}`}, "invalid base64"},
		{"empty_payload_multi", []string{chunkLine("1", 0, 2, []byte{})}, "empty payload in multi-chunk frame"},
		{"total_changed", []string{chunkLine("1", 0, 2, []byte("{}")), chunkLine("1", 1, 3, []byte("{}"))}, "changed total"},
		{"too_many_streams", func() []string {
			lines := []string{}
			for i := range maxInFlightStreams {
				lines = append(lines, chunkLine(fmt.Sprint(100+i), 0, 2, []byte("{}")))
			}
			return append(lines, chunkLine("999", 0, 2, []byte("{}")))
		}(), "too many concurrent in-flight streams"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFrameReassembler()
			var gotErr error
			for _, line := range tc.lines {
				_, _, err := fr.pushLine(line)
				if err != nil {
					gotErr = err
					break
				}
			}
			if gotErr == nil || !strings.Contains(gotErr.Error(), tc.want) {
				t.Errorf("pushLine error = %v, want it to name %q", gotErr, tc.want)
			}
		})
	}

	t.Run("truncated_at_eof", func(t *testing.T) {
		fr := newFrameReassembler()
		if _, ready, err := fr.pushLine(chunkLine("1", 0, 2, []byte("{}"))); err != nil || ready {
			t.Fatalf("first chunk: ready=%v err=%v", ready, err)
		}
		err := fr.finish()
		if err == nil || !strings.Contains(err.Error(), "truncated chunked frame at EOF") {
			t.Errorf("finish error = %v, want the truncated-frame error", err)
		}
	})

	t.Run("serve_fails_on_truncated_frame", func(t *testing.T) {
		var out bytes.Buffer
		err := serve(strings.NewReader(chunkLine("1", 0, 2, []byte("{}"))+"\n"), &out, func(req Request) (*Reply, error) {
			return nil, nil
		})
		if err == nil || !strings.Contains(err.Error(), "truncated chunked frame at EOF") {
			t.Errorf("serve error = %v, want the truncated-frame error", err)
		}
	})
}

// ---------------------------------------------------------------------------------------------
// Class sweep (E2): every field the reference request decoder reads, with
// its expected JSON type, each shown refused as null, as a wrong type and —
// when required — as a missing field, with the host's verdict compared
// against the installed reference decoder's verdict for the same frame.

// sweepSpec is one field of one frame shape: the accepted base frame, the
// field's path inside it, a wrong-typed value (nil when the field admits any
// JSON value), and whether the field is required.
type sweepSpec struct {
	name     string
	frame    func() map[string]any
	path     []any
	wrong    any
	required bool
}

// setIn walks path inside container and sets (or deletes, when remove) the
// leaf, through maps and slices alike.
func setIn(cur any, path []any, v any, remove bool) any {
	if len(path) == 0 {
		return v
	}
	switch node := cur.(type) {
	case map[string]any:
		key, _ := path[0].(string)
		if len(path) == 1 {
			if remove {
				delete(node, key)
			} else {
				node[key] = v
			}
			return node
		}
		node[key] = setIn(node[key], path[1:], v, remove)
		return node
	case []any:
		i, _ := path[0].(int)
		if len(path) == 1 {
			if remove {
				return append(slices.Clone(node[:i]), node[i+1:]...)
			}
			node[i] = v
			return node
		}
		node[i] = setIn(node[i], path[1:], v, remove)
		return node
	}
	return cur
}

// Base frames, each one the installed reference decoder accepts.
func openBase() map[string]any {
	return map[string]any{"v": 4, "id": 1, "op": "open", "test": "roster", "seed": "1", "nowNs": "1",
		"nodes": []any{"soho"}, "urls": map[string]any{"u": "http://x"}, "dataDir": "/d",
		"sharedDir": "/s", "recordDir": "/r", "bug": nil, "restart": false}
}

func actBase() map[string]any {
	return map[string]any{"v": 4, "id": 2, "op": "act", "node": "soho", "nowNs": "1",
		"action": map[string]any{"op": "spawn", "name": "w0"}, "schedules": map[string]any{}}
}

func choicesBase() map[string]any {
	return map[string]any{"v": 4, "id": 3, "op": "choices", "nowNs": "1", "calls": []any{}}
}

func callEntry() map[string]any {
	return map[string]any{"id": "c1", "service": "s", "method": "m", "path": "/p",
		"headers": map[string]any{}, "body": nil, "started": true}
}

func checkBase() map[string]any {
	return map[string]any{"v": 4, "id": 4, "op": "check", "nowNs": "1", "calls": []any{callEntry()}}
}

func turnBase() map[string]any {
	return map[string]any{"v": 4, "id": 5, "op": "turn", "node": "soho", "nowNs": "1",
		"deliver":   map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "end"},
		"schedules": map[string]any{}}
}

func requestDeliver() map[string]any {
	return map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "request",
		"method": "m", "url": "http://u", "headers": map[string]any{"h": "v"},
		"body": map[string]any{"text": "b"}}
}

// turnWith wraps one delivered message in an accepted turn frame.
func turnWith(deliver map[string]any) map[string]any {
	return map[string]any{"v": 4, "id": 6, "op": "turn", "node": "soho", "nowNs": "1",
		"deliver": deliver, "schedules": map[string]any{}}
}

func replyBase() map[string]any {
	return map[string]any{"v": 4, "id": 7, "op": "reply", "node": "soho", "nowNs": "1", "calls": []any{}}
}

func settleBase() map[string]any {
	return map[string]any{"v": 4, "id": 8, "op": "settle", "node": "soho", "nowNs": "1"}
}

// Frame builders for the sweep's message kinds and schedule streams, each
// one the installed reference decoder accepts.
func requestTurn() map[string]any { return turnWith(requestDeliver()) }

func responseDeliver() map[string]any {
	return map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "response",
		"status": 200, "headers": map[string]any{}, "body": map[string]any{"text": "b"}}
}

func responseTurn() map[string]any { return turnWith(responseDeliver()) }

func chunkTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "chunk",
		"body": map[string]any{"text": "b"}})
}

func wsMessageTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "ws-message",
		"body": map[string]any{"text": "b"}})
}

func enqueueTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "enqueue",
		"queue": "q", "body": map[string]any{"text": "b"}})
}

func wsOpenTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "ws-open",
		"url": "wss://x", "protocols": []any{"p"}})
}

func wsAcceptTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "ws-accept",
		"protocol": nil})
}

func wsCloseDeliver() map[string]any {
	return map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "ws-close",
		"code": 1000, "reason": "bye"}
}

func wsCloseTurn() map[string]any { return turnWith(wsCloseDeliver()) }

func resetTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "reset",
		"reason": "bye"})
}

func callTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "call",
		"target": "t", "method": "m", "args": []any{}})
}

func callReturnTurn() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "call-return",
		"error": "e"})
}

func callReturnTurnNoPayload() map[string]any {
	return turnWith(map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "call-return"})
}

func scheduledAct() map[string]any {
	f := actBase()
	f["schedules"] = map[string]any{"platform": map[string]any{"strategy": "random", "seed": "7", "depth": 1}}
	return f
}

func replayAct() map[string]any {
	f := actBase()
	f["schedules"] = map[string]any{"platform": map[string]any{"replay": []any{map[string]any{"at": 0, "pick": 0}}}}
	return f
}

func evictBase() map[string]any {
	f := settleBase()
	f["op"] = "evict"
	return f
}

func TestReferenceDecoderFieldSweep(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	tearPkg := filepath.Join(root, "tear", "node_modules", "@anomaly", "tear", "dist", "host", "system", "protocol.js")
	if _, err := os.Stat(tearPkg); err != nil {
		t.Skipf("installed @anomaly/tear not found at %s (run npm install in tear/): %v", tearPkg, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH: the reference-decoder sweep cannot run")
	}

	// specs mutate one field of one accepted base frame; rows are whole
	// hand-built refusal frames; accepts are whole frames both decoders must
	// accept. Every spec yields its null, wrong-type and (when required)
	// missing variant.
	specs := []sweepSpec{
		// The envelope: id, v and op.
		{"id", settleBase, []any{"id"}, "1", true},
		{"v", settleBase, []any{"v"}, 3, true},
		{"op", settleBase, []any{"op"}, 1, true},
		// open: every field the reference reads.
		{"open.test", openBase, []any{"test"}, 1, false},
		{"open.seed", openBase, []any{"seed"}, 1, true},
		{"open.nowNs", openBase, []any{"nowNs"}, 1, true},
		{"F1.1_open.nodes", openBase, []any{"nodes"}, "x", true},
		{"F1.2_open.urls", openBase, []any{"urls"}, []any{}, true},
		{"open.dataDir", openBase, []any{"dataDir"}, 1, true},
		{"open.sharedDir", openBase, []any{"sharedDir"}, 1, false},
		{"open.recordDir", openBase, []any{"recordDir"}, 1, false},
		{"open.bug", openBase, []any{"bug"}, 1, true},
		{"open.restart", openBase, []any{"restart"}, "x", true},
		// act: node, nowNs, action (any JSON value, so no wrong-type row),
		// schedules.
		{"act.node", actBase, []any{"node"}, 1, true},
		{"act.nowNs", actBase, []any{"nowNs"}, 1, true},
		{"act.action", actBase, []any{"action"}, nil, true},
		{"F1.4_act.schedules", actBase, []any{"schedules"}, []any{}, true},
		// choices: nowNs and calls.
		{"choices.nowNs", choicesBase, []any{"nowNs"}, 1, true},
		{"F1.3_choices.calls", choicesBase, []any{"calls"}, map[string]any{"a": 1}, true},
		// One open call's every field.
		{"calls[0].id", checkBase, []any{"calls", 0, "id"}, 1, true},
		{"calls[0].service", checkBase, []any{"calls", 0, "service"}, 1, true},
		{"calls[0].method", checkBase, []any{"calls", 0, "method"}, 1, true},
		{"calls[0].path", checkBase, []any{"calls", 0, "path"}, 1, true},
		{"calls[0].headers", checkBase, []any{"calls", 0, "headers"}, []any{}, true},
		{"calls[0].body", checkBase, []any{"calls", 0, "body"}, nil, true},
		{"calls[0].started", checkBase, []any{"calls", 0, "started"}, "x", true},
		// turn: node, nowNs, schedules, deliver/timers.
		{"turn.node", turnBase, []any{"node"}, 1, true},
		{"turn.nowNs", turnBase, []any{"nowNs"}, 1, true},
		{"turn.schedules", turnBase, []any{"schedules"}, []any{}, true},
		{"turn.deliver", turnBase, []any{"deliver"}, []any{}, true},
		{"turn.timers", turnBase, []any{"timers"}, "x", false},
		// The delivered message: common fields, then the request payload.
		{"deliver.seq", requestTurn, []any{"deliver", "seq"}, 1, true},
		{"deliver.conn", requestTurn, []any{"deliver", "conn"}, 1, true},
		{"deliver.from", requestTurn, []any{"deliver", "from"}, 1, true},
		{"deliver.to", requestTurn, []any{"deliver", "to"}, 1, true},
		{"deliver.kind", requestTurn, []any{"deliver", "kind"}, 1, true},
		{"deliver.method", requestTurn, []any{"deliver", "method"}, 1, true},
		{"deliver.url", requestTurn, []any{"deliver", "url"}, 1, true},
		{"F1.5_deliver.headers", requestTurn, []any{"deliver", "headers"}, []any{}, true},
		{"deliver.body", requestTurn, []any{"deliver", "body"}, []any{}, true},
		// response payload: status, headers, body.
		{"response.status", responseTurn, []any{"deliver", "status"}, "x", true},
		{"response.headers", responseTurn, []any{"deliver", "headers"}, []any{}, true},
		{"response.body", responseTurn, []any{"deliver", "body"}, []any{}, true},
		// chunk / ws-message / enqueue bodies.
		{"chunk.body", chunkTurn, []any{"deliver", "body"}, []any{}, true},
		{"ws-message.body", wsMessageTurn, []any{"deliver", "body"}, 1, true},
		{"enqueue.queue", enqueueTurn, []any{"deliver", "queue"}, 1, true},
		{"enqueue.body", enqueueTurn, []any{"deliver", "body"}, []any{}, true},
		// ws-open / ws-accept / ws-close / reset.
		{"ws-open.url", wsOpenTurn, []any{"deliver", "url"}, 1, true},
		{"ws-open.protocols", wsOpenTurn, []any{"deliver", "protocols"}, "p", true},
		{"ws-accept.protocol", wsAcceptTurn, []any{"deliver", "protocol"}, 1, true},
		{"ws-close.code", wsCloseTurn, []any{"deliver", "code"}, "x", true},
		{"ws-close.reason", wsCloseTurn, []any{"deliver", "reason"}, 1, true},
		{"reset.reason", resetTurn, []any{"deliver", "reason"}, 1, true},
		// call payload: target, method, args.
		{"call.target", callTurn, []any{"deliver", "target"}, 1, true},
		{"call.method", callTurn, []any{"deliver", "method"}, 1, true},
		{"F1.6_deliver.args", callTurn, []any{"deliver", "args"}, map[string]any{}, true},
		// call-return: exactly one of result / error; the error side.
		{"call-return.error", callReturnTurn, []any{"deliver", "error"}, 1, true},
		// settle / evict / reply.
		{"settle.node", settleBase, []any{"node"}, 1, true},
		{"settle.nowNs", settleBase, []any{"nowNs"}, 1, true},
		{"evict.node", evictBase, []any{"node"}, 1, true},
		{"reply.node", replyBase, []any{"node"}, 1, true},
		{"reply.nowNs", replyBase, []any{"nowNs"}, 1, true},
		{"F1.7_reply.calls", replyBase, []any{"calls"}, map[string]any{}, true},
		// One schedule stream's fields.
		{"schedules.platform.strategy", scheduledAct, []any{"schedules", "platform", "strategy"}, 1, true},
		{"schedules.platform.seed", scheduledAct, []any{"schedules", "platform", "seed"}, 1, true},
		{"schedules.platform.depth", scheduledAct, []any{"schedules", "platform", "depth"}, "x", false},
		{"schedules.platform.replay[0].at", replayAct, []any{"schedules", "platform", "replay", 0, "at"}, "x", true},
		{"schedules.platform.replay[0].pick", replayAct, []any{"schedules", "platform", "replay", 0, "pick"}, 1, true},
		{"schedules.platform.replay[0].among", replayAct, []any{"schedules", "platform", "replay", 0, "among"}, "x", false},
	}

	rows := []struct {
		name  string
		frame map[string]any
	}{
		{"calls[0]/null", func() map[string]any { f := checkBase(); f["calls"] = []any{nil}; return f }()},
		{"calls[0].headers/empty-name", func() map[string]any {
			f := checkBase()
			f["calls"].([]any)[0].(map[string]any)["headers"] = map[string]any{"": "v"}
			return f
		}()},
		{"deliver.kind/unknown", func() map[string]any {
			d := requestDeliver()
			d["kind"] = "nope"
			return turnWith(d)
		}()},
		{"deliver.to/other-node", func() map[string]any {
			d := requestDeliver()
			d["to"] = "other"
			return turnWith(d)
		}()},
		{"response.status/below-range", func() map[string]any {
			d := responseDeliver()
			d["status"] = 99
			return turnWith(d)
		}()},
		{"response.stream/not-true", func() map[string]any {
			d := responseDeliver()
			delete(d, "body")
			d["stream"] = false
			return turnWith(d)
		}()},
		{"response.stream/with-body", func() map[string]any {
			d := responseDeliver()
			d["stream"] = true
			return turnWith(d)
		}()},
		{"ws-close.code/above-range", func() map[string]any {
			d := wsCloseDeliver()
			d["code"] = 65536
			return turnWith(d)
		}()},
		{"call-return.both", func() map[string]any {
			d := callReturnTurn()
			d["deliver"].(map[string]any)["result"] = 1
			return turnWith(d)
		}()},
		{"call-return.neither", callReturnTurnNoPayload()},
		{"schedules.platform/null", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": nil}
			return f
		}()},
		{"schedules.platform/wrong-type", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": []any{}}
			return f
		}()},
		{"schedules.platform/unknown-stream", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"nope": map[string]any{}}
			return f
		}()},
		{"schedules.platform.strategy/unknown", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": map[string]any{"strategy": "dice", "seed": "7"}}
			return f
		}()},
		{"schedules.platform.replay/wrong-type", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": map[string]any{"replay": "x"}}
			return f
		}()},
		{"schedules.platform.replay[0].nth/below-range", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": map[string]any{"replay": []any{map[string]any{"at": 0, "pick": 0, "nth": 0}}}}
			return f
		}()},
	}

	accepts := []struct {
		name  string
		frame map[string]any
	}{
		{"open_minimal", map[string]any{"v": 4, "id": 1, "op": "open", "seed": "0", "nowNs": "0", "nodes": []any{}, "urls": map[string]any{}, "dataDir": "", "bug": nil, "restart": false}},
		{"choices_empty_calls", choicesBase()},
		{"check_one_call", checkBase()},
		{"act_action_null", func() map[string]any { f := actBase(); f["action"] = nil; return f }()},
		{"turn_timers_true", map[string]any{"v": 4, "id": 1, "op": "turn", "node": "soho", "nowNs": "1", "timers": true, "schedules": map[string]any{}}},
		{"deliver_body_null", func() map[string]any { d := requestDeliver(); d["body"] = nil; return turnWith(d) }()},
		{"deliver_body_bytes", func() map[string]any {
			d := requestDeliver()
			d["body"] = map[string]any{"bytes": "aGk="}
			return turnWith(d)
		}()},
		{"deliver_headers_array_value", func() map[string]any {
			d := requestDeliver()
			d["headers"] = map[string]any{"h": []any{"a", "b"}}
			return turnWith(d)
		}()},
		{"deliver_headers_empty", func() map[string]any { d := requestDeliver(); d["headers"] = map[string]any{}; return turnWith(d) }()},
		{"ws-accept_protocol_null", wsAcceptTurn()},
		{"response_stream", func() map[string]any {
			d := responseDeliver()
			delete(d, "body")
			d["stream"] = true
			return turnWith(d)
		}()},
		{"call_return_result", func() map[string]any {
			d := map[string]any{"seq": "1", "conn": "c", "from": "a", "to": "soho", "kind": "call-return", "result": 1}
			return turnWith(d)
		}()},
		{"schedule_replay", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{"platform": map[string]any{"replay": []any{map[string]any{"at": 0, "pick": 0, "among": []any{"a"}, "nth": 1}}, "calls": 2}}
			return f
		}()},
		{"schedules_all_streams", func() map[string]any {
			f := actBase()
			f["schedules"] = map[string]any{
				"platform": map[string]any{"strategy": "pct", "seed": "7", "depth": 1, "points": 2, "calls": 3},
				"runtime":  map[string]any{"strategy": "random", "seed": "0"},
				"db":       map[string]any{"replay": []any{}},
			}
			return f
		}()},
	}

	type probe struct{ name, line string }
	probes := []probe{}
	addFrame := func(name string, frame map[string]any) {
		b, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		probes = append(probes, probe{name, string(b)})
	}
	for _, spec := range specs {
		addFrame(spec.name+"/null", setIn(spec.frame(), spec.path, nil, false).(map[string]any))
		if spec.wrong != nil {
			addFrame(spec.name+"/wrong-type", setIn(spec.frame(), spec.path, spec.wrong, false).(map[string]any))
		}
		if spec.required {
			addFrame(spec.name+"/missing", setIn(spec.frame(), spec.path, nil, true).(map[string]any))
		}
	}
	for _, row := range rows {
		addFrame(row.name, row.frame)
	}
	for _, acc := range accepts {
		addFrame("accept/"+acc.name, acc.frame)
	}

	// The reference's verdict for every frame, in one node run.
	frames := make([]string, len(probes))
	for i, p := range probes {
		frames[i] = p.line
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, filepath.Join(root, "tear", "host", "refcheck.mjs"), tearPkg)
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(strings.Join(frames, "\n") + "\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("refcheck: %v\n%s", err, stderr.String())
	}
	verdicts := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(verdicts) != len(probes) {
		t.Fatalf("refcheck returned %d verdicts for %d frames:\n%s", len(verdicts), len(probes), stderr.String())
	}

	mismatches := 0
	for i, p := range probes {
		t.Run(p.name, func(t *testing.T) {
			_, err := parseRequest(p.line)
			hostAccept := err == nil
			refAccept := verdicts[i] == "accept"
			if hostAccept != refAccept {
				mismatches++
				hostSide := "accepted"
				if err != nil {
					hostSide = "rejected: " + err.Error()
				}
				t.Errorf("host %s, reference %s, frame %s", hostSide, verdicts[i], p.line)
			}
		})
	}
	if mismatches > 0 {
		t.Errorf("%d of %d sweep frames diverge from the reference decoder", mismatches, len(probes))
	}
}

// ---------------------------------------------------------------------------------------------
// fakehc argv planning (F3, F4, F4.1): the real binary, every planned argv
// answered, every unplanned argv — unknown flags and non-canonical line
// counts included — refused loudly.

func buildFakehc(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), programName("fakehc", runtime.GOOS))
	cmd := exec.Command("go", "build", "-o", bin, "./fakehc")
	cmd.Dir = "."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fakehc: %v\n%s", err, out)
	}
	return bin
}

func runFakehc(t *testing.T, bin, logPath string, stdin string, argv ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, argv...)
	cmd.Dir = t.TempDir()
	// The shared scrubbed child environment (review F1, round 2): an
	// inherited FAKEHC_*/FAKECORE_ key never reaches the fake.
	cmd.Env = fakehcChildEnv(t, "FAKEHC_LOG="+logPath)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if err != nil && code == 0 {
		t.Fatalf("fakehc %v: %v", argv, err)
	}
	return code, stdout.String(), stderr.String()
}

func TestFakehcAnswersPlannedArgv(t *testing.T) {
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	cases := []struct {
		name  string
		argv  []string
		want  string // a substring the stdout must hold ("" = any)
		stdin string
	}{
		{"get", []string{"get", "t1", "--json"}, `"address":"t1"`, ""},
		{"get_addr_with_space", []string{"get", "a b", "--json"}, `"address":"a b"`, ""},
		{"get_addr_with_quote", []string{"get", `a"b`, "--json"}, `"address":"a\"b"`, ""},
		{"read", []string{"read", "t1", "--lines", "200", "--json"}, "fake-model-tear", ""},
		// F3.3: the canonical zero stays a planned count.
		{"read_zero", []string{"read", "t1", "--lines", "0", "--json"}, "fake-model-tear", ""},
		{"ls_label", []string{"ls", "--label", "soho.session=tear-fake-session", "--json"}, `"terminals":[]`, ""},
		{"ls_all", []string{"ls", "--json"}, `"terminals":[]`, ""},
		{"kill", []string{"kill", "t1", "--json"}, `"state":"finished"`, ""},
		{"connect", []string{"connect", "--json"}, `"generation":1`, "{\"id\":1,\"method\":\"hello\"}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, _ := runFakehc(t, bin, log, tc.stdin, tc.argv...)
			if code != 0 {
				t.Errorf("fakehc %v exited %d, want 0", tc.argv, code)
			}
			if tc.want != "" && !strings.Contains(stdout, tc.want) {
				t.Errorf("fakehc %v stdout = %q, want it to hold %q", tc.argv, stdout, tc.want)
			}
		})
	}
	// rm answers its planned argv with exit 3 (not found), never 0.
	code, _, _ := runFakehc(t, bin, log, "", "rm", "t1", "--json")
	if code != 3 {
		t.Errorf("fakehc rm t1 --json exited %d, want 3", code)
	}
	// Every launch, planned or not, lands in the log.
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("fakehc log: %v", err)
	}
	if strings.Count(string(data), "\n") < len(cases)+1 {
		t.Errorf("fakehc log holds %d launches, want at least %d", strings.Count(string(data), "\n"), len(cases)+1)
	}
}

func TestFakehcRejectsUnplannedArgv(t *testing.T) {
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	unplanned := [][]string{
		// F4.1: an unknown flag on a planned command.
		{"get", "foo", "--bogus"},
		{"read", "foo", "--bogus"},
		{"ls", "--bogus"},
		{"kill", "foo", "--bogus"},
		{"rm", "foo", "--bogus"},
		{"connect", "--json", "--bogus"},
		// Shapes the client never emits.
		{"get", "foo"},
		{"get", "--json"},
		{"get", ""},
		{"get", "foo", "bar", "--json"},
		{"read", "foo"},
		{"read", "foo", "--lines"},
		{"read", "foo", "--lines", "x", "--json"},
		{"read", "foo", "--lines", "5"},
		// F3.1/F3.2: a non-canonical decimal — leading zero or sign — is an
		// unplanned argv: the client emits canonical strconv.Itoa values.
		{"read", "foo", "--lines", "05", "--json"},
		{"read", "foo", "--lines", "9223372036854775808", "--json"},
		{"read", "foo", "--lines", "18446744073709551615", "--json"},
		{"read", "foo", "--lines", "000", "--json"},
		{"read", "foo", "--lines", "-1", "--json"},
		{"read", "foo", "--lines", "1.5", "--json"},
		{"read", "foo", "--lines", "", "--json"},
		{"ls", "--label", "other=x", "--json"},
		{"ls", "--label", "soho.session=", "--json"},
		{"ls", "--label", "soho.session=x"},
		{"ls", "--all", "--json"},
		{"kill", "foo"},
		{"kill", "--json"},
		{"rm", "--bogus"},
		{"rm", "foo"},
		{"connect"},
		{"status"},
		{},
	}
	for _, argv := range unplanned {
		name := strings.Join(argv, "_")
		if name == "" {
			name = "no_argv"
		}
		t.Run("rejects/"+name, func(t *testing.T) {
			code, _, stderr := runFakehc(t, bin, log, "", argv...)
			if code == 0 {
				t.Errorf("fakehc %v exited 0, want a non-zero exit", argv)
			}
			if !strings.Contains(stderr, strings.Join(argv, " ")) {
				t.Errorf("fakehc %v stderr = %q, want it to name the argv", argv, stderr)
			}
		})
	}
}

// ---------------------------------------------------------------------------------------------
// Trial directory and process identity (F5, F5.1, F5.2).

// TestTrialDirNeverReused is F5.1: a directory a former process left behind
// under the old pid-and-counter name is never reused — the trial settles on
// an empty roster, not the stale one (the reviewer's collision probe).
func TestTrialDirNeverReused(t *testing.T) {
	base := t.TempDir()
	h := &host{tmp: base}
	stale := filepath.Join(base, fmt.Sprintf("state-%d-1", os.Getpid()))
	session := filepath.Join(stale, "state", "tear-fake-session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatalf("pre-create stale trial: %v", err)
	}
	staleRoster := "# name\tpg\nsoh823-w3\tstale\n"
	if err := os.WriteFile(filepath.Join(session, "agents.tsv"), []byte(staleRoster), 0o600); err != nil {
		t.Fatalf("write stale roster: %v", err)
	}

	open := h.handleRequest(t, 1, "open", map[string]any{"bug": nil})
	if !open.OK {
		t.Fatalf("open failed: %+v", open.Error)
	}
	dir := h.trial.dir
	if dir == stale {
		t.Fatalf("trial reused the pre-existing directory %s", stale)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("trial directory missing: %v", err)
	}
	settle := h.handleRequest(t, 2, "settle", map[string]any{})
	if !settle.OK {
		t.Fatalf("settle failed: %+v", settle.Error)
	}
	result, ok := settle.Result.(map[string]any)
	if !ok {
		t.Fatalf("settle result is not an object: %+v", settle.Result)
	}
	names, _ := result["names"].([]any)
	if len(names) != 0 {
		t.Errorf("settle names = %v, want empty: the stale roster leaked in", names)
	}

	// A second trial gets its own fresh directory.
	h.closeTrial()
	open2 := h.handleRequest(t, 3, "open", map[string]any{"bug": nil})
	if !open2.OK || h.trial.dir == dir {
		t.Fatalf("second trial dir = %q (ok=%v), want a fresh one after %q", h.trial.dir, open2.OK, dir)
	}
}

// handleRequest runs one request through the host's production handler.
func (h *host) handleRequest(t *testing.T, id int, op string, fields map[string]any) *Reply {
	t.Helper()
	raw := map[string]json.RawMessage{}
	for k, v := range fields {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", k, err)
		}
		raw[k] = b
	}
	reply, err := h.handle(Request{ID: id, Op: op, Raw: raw})
	if err != nil {
		t.Fatalf("handle %s: %v", op, err)
	}
	return reply
}

// TestCloseSignalsOnlyLiveHeldProcs is F5.2: close signals only the process
// it still holds unreaped, by identity — a reaped process (its Wait returned)
// is never signalled, whatever its PID may belong to now.
func TestCloseSignalsOnlyLiveHeldProcs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process identity: sleep/true children and Signal are not the Windows shape")
	}
	// Phase 1: the signal seam observes what close would signal.
	original := killProcess
	var signaled []*os.Process
	killProcess = func(p *os.Process) error {
		signaled = append(signaled, p)
		return nil
	}
	t.Cleanup(func() { killProcess = original })

	live := exec.Command("sleep", "30")
	if err := live.Start(); err != nil {
		t.Fatalf("start live child: %v", err)
	}
	t.Cleanup(func() {
		_ = live.Process.Kill()
		_ = live.Wait()
	})
	reaped := exec.Command("true")
	if err := reaped.Start(); err != nil {
		t.Fatalf("start reaped child: %v", err)
	}
	if err := reaped.Wait(); err != nil {
		t.Fatalf("reaped child: %v", err)
	}
	// The reaped child keeps its identity object here on purpose: close
	// must not signal it whatever its PID may belong to now.

	h := &host{}
	h.trial = &trial{procs: []*liveProc{
		{cmd: reaped, done: true},
		{cmd: live, done: false},
		{cmd: &exec.Cmd{}}, // no identity at all: never signalled
	}}
	h.closeTrial()
	if len(signaled) != 1 || signaled[0] != live.Process {
		t.Errorf("close signalled %d processes (%v), want exactly the live one and never the reaped %v", len(signaled), signaled, reaped.Process)
	}

	// Phase 2: with the real signal, the held process actually ends at
	// close — nothing outlives the trial.
	killProcess = original
	doomed := exec.Command("sleep", "30")
	if err := doomed.Start(); err != nil {
		t.Fatalf("start doomed child: %v", err)
	}
	h2 := &host{}
	h2.trial = &trial{procs: []*liveProc{{cmd: doomed, done: false}}}
	h2.closeTrial()
	done := make(chan error, 1)
	go func() { done <- doomed.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the held process outlived close")
	}
}

// ---------------------------------------------------------------------------------------------
// The installed reference decoder (E1): the host's replies are what the
// installed child-host consumer decodes, malformed requests are refused the
// way the protocol says, and a chunked request reassembles — proved against
// @anomaly/tear's own decoder, not only through `tear test --host`.

// interopScript drives the built host over stdio and checks every exchange
// with the installed protocol module's decoder. It takes the host binary and
// the module path as argv, prints one name=ok line per check and exits 1 on
// any failure.
const interopScript = `import { spawn } from "node:child_process";
import { pathToFileURL } from "node:url";

const [bin, pkgPath] = process.argv.slice(2);
const mod = await import(pathToFileURL(pkgPath).href);
const { FrameReassembler, decodeSystemRequest, decodeSystemReply, encodeChunkedFrame } = mod;

const env = { ...process.env };
delete env.TEAR_CHANNEL_FDS;
delete env.TEAR_CHANNEL_ADDR;
const child = spawn(bin, [], { cwd: process.cwd(), env, stdio: ["pipe", "pipe", "pipe"] });

let buffered = "";
const lines = [];
const waiters = [];
let stderr = "";
child.stderr.on("data", (chunk) => { stderr += chunk.toString(); });
child.stdout.on("data", (chunk) => {
  buffered += chunk.toString();
  for (;;) {
    const at = buffered.indexOf("\n");
    if (at < 0) break;
    const line = buffered.slice(0, at);
    buffered = buffered.slice(at + 1);
    if (waiters.length > 0) waiters.shift()(line);
    else lines.push(line);
  }
});
function nextLine() {
  if (lines.length > 0) return Promise.resolve(lines.shift());
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("timed out waiting for host reply; stderr: " + stderr)), 120000);
    waiters.push((line) => { clearTimeout(timer); resolve(line); });
    child.once("exit", (code) => { clearTimeout(timer); reject(new Error("host exited before reply (code=" + code + ") " + stderr)); });
  });
}
const exited = new Promise((resolve) => child.once("exit", (code, signal) => resolve({ code, signal })));
async function ask(line) { child.stdin.write(line + "\n"); return nextLine(); }

const failures = [];
function check(name, ok, detail) {
  if (!ok) failures.push(name + ": " + detail);
  else console.log(name + "=ok");
}
function refRequest(line) {
  try { decodeSystemRequest(line); return null; } catch (err) { return String(err && err.message ? err.message : err); }
}
function refReply(line) {
  try { decodeSystemReply(line); return null; } catch (err) { return String(err && err.message ? err.message : err); }
}

// 1. The first reply: the installed consumer decoder (dst/system.js decodes
// every host line with decodeSystemReply) accepts it, with its required
// fields.
const r1 = await ask(JSON.stringify({ v: 4, id: 1, op: "describe" }));
check("reply1-decodes", refReply(r1) === null, String(refReply(r1)));
const p1 = JSON.parse(r1);
check("reply1-shape", p1.v === 4 && p1.id === 1 && p1.ok === true && p1.idle === true, r1);
check("reply1-tests", Array.isArray(p1.result && p1.result.tests) && p1.result.tests[0] && p1.result.tests[0].id === "roster", r1);
check("reply1-forced", p1.decisions && p1.decisions.platform && p1.decisions.platform.forced === 0 && p1.decisions.runtime && p1.decisions.runtime.forced === 0, r1);

// 2. Malformed requests: the reference decoder refuses them. A failure
// with an id is answered with a protocol reply carrying that id, and
// serving continues; a failure without an id (missing id, trailing JSON,
// an unparsable frame) writes no frame and stops serving — the reference's
// serveSystemOn rethrows ProtocolErrors whose id is undefined.
const malformed = [
  [JSON.stringify({ v: 4, id: 2, op: "describe", extra: true }), 2, "unknown-field"],
  [JSON.stringify({ v: 4, id: 4, op: "open", test: "roster", seed: "1", nowNs: 1, nodes: ["soho"], urls: {}, dataDir: "x", bug: null, restart: false }), 4, "numeric-clock"],
];
for (const [line, wantId, name] of malformed) {
  check(name + "-reference", refRequest(line) !== null, "reference accepted the line");
  const replyLine = await ask(line);
  let rep = null;
  try { rep = JSON.parse(replyLine); } catch (err) { failures.push(name + "-host: reply is not JSON: " + replyLine); continue; }
  check(name + "-host", rep.ok === false && rep.error && rep.error.kind === "protocol" && rep.id === wantId, replyLine);
  check(name + "-shape", refReply(replyLine) === null, String(refReply(replyLine)));
}

// An id-less failure on a fresh host: no frame, serving stops, the host
// exits non-zero and says why on stderr.
async function idlessStops(line) {
  const h = spawn(bin, [], { cwd: process.cwd(), env, stdio: ["pipe", "pipe", "pipe"] });
  let out = "";
  let err = "";
  h.stdout.on("data", (c) => { out += c.toString(); });
  h.stderr.on("data", (c) => { err += c.toString(); });
  const done = new Promise((resolve) => h.once("exit", (code, signal) => resolve({ code, signal })));
  h.stdin.write(line + "\n");
  h.stdin.end();
  const timeout = new Promise((resolve) => setTimeout(() => resolve(null), 20000));
  return { result: await Promise.race([done, timeout]), out, err };
}
const idless = [
  [JSON.stringify({ v: 4, op: "describe" }), "missing-id"],
  [JSON.stringify({ v: 4, id: 3, op: "describe" }) + " trailing", "trailing-json"],
  ["not json at all", "unparsable-frame"],
];
for (const [line, name] of idless) {
  check(name + "-reference", refRequest(line) !== null, "reference accepted the line");
  const { result, out, err } = await idlessStops(line);
  check(name + "-host-stopped", result !== null && result.code !== 0, "host kept serving or exited 0: " + JSON.stringify(result));
  check(name + "-host-no-frame", out === "", "host wrote a frame for an id-less failure: " + out);
  check(name + "-host-stderr", err.trim() !== "", "host said nothing on stderr");
}

// 3. A request over the line cap, split into chunk frames by the installed
// encoder: the installed reassembler accepts it, and so does the host.
const raw = JSON.stringify({ v: 4, id: 9, op: "open", test: "roster", seed: "1", nowNs: "1", nodes: ["soho"], urls: {}, dataDir: "x".repeat(1100000), bug: null, restart: false }) + "\n";
const chunks = encodeChunkedFrame(raw, "9");
check("chunks-count", chunks.length === 2, "chunks=" + chunks.length);
const re = new FrameReassembler();
let assembled = null;
for (const c of chunks) { const r = re.pushLine(c); if (r !== null) assembled = r; }
check("chunks-reference", assembled !== null && refRequest(assembled) === null, "reference refused the reassembled frame");
for (const c of chunks) child.stdin.write(c);
const rep9Line = await nextLine();
let rep9 = null;
try { rep9 = JSON.parse(rep9Line); } catch (err) { failures.push("chunks-host: reply is not JSON: " + rep9Line); rep9 = null; }
if (rep9) check("chunks-host", rep9.ok === true && rep9.id === 9, String(rep9).slice(0, 200));

// 4. Close, and the host exits 0.
const repClose = JSON.parse(await ask(JSON.stringify({ v: 4, id: 10, op: "close" })));
check("close", repClose.ok === true, JSON.stringify(repClose).slice(0, 200));
child.stdin.end();
const result = await exited;
check("exit", result.code === 0, JSON.stringify(result) + " stderr=" + stderr.trim());

if (failures.length > 0) {
  console.error("FAILURES:\n" + failures.join("\n"));
  process.exit(1);
}
console.log("interop=ok");
`

// TestReferenceDecoderInterop runs the installed reference decoder against
// the real host binary: the consumer's first-reply acceptance, the malformed
// request refusals and the chunked reassembly (E1). It skips when node or
// the installed tear package is absent.
func TestReferenceDecoderInterop(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	tearPkg := filepath.Join(root, "tear", "node_modules", "@anomaly", "tear", "dist", "host", "system", "protocol.js")
	if _, err := os.Stat(tearPkg); err != nil {
		t.Skipf("installed @anomaly/tear not found at %s (run npm install in tear/): %v", tearPkg, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH: the reference-decoder check cannot run")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, programName("tear-host", runtime.GOOS))
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build host: %v\n%s", err, out)
	}
	script := filepath.Join(tmp, "interop.mjs")
	if err := os.WriteFile(script, []byte(interopScript), 0o600); err != nil {
		t.Fatalf("write interop script: %v", err)
	}
	clean := testutil.CleanEnv(t)
	env := make([]string, 0, len(clean))
	for _, kv := range clean {
		name, _, _ := strings.Cut(kv, "=")
		if name == "TEAR_CHANNEL_FDS" || name == "TEAR_CHANNEL_ADDR" || isFakehcVar(name) {
			continue
		}
		env = append(env, kv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, script, bin, tearPkg)
	cmd.Dir = root
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	t.Logf("interop output:\n%s", out)
	if err != nil {
		t.Fatalf("reference-decoder interop: %v", err)
	}
	if !strings.Contains(string(out), "interop=ok") {
		t.Fatalf("interop did not finish ok:\n%s", out)
	}
}

// TestServeOverflowNumberKeepsID is the round-3 F1 point fix: a number the
// reference's JSON.parse reads as Infinity (1e999) does not make an
// id-bearing frame fatal. The frame is refused with its own id, as
// protocol, and serving goes on to the next frame.
func TestServeOverflowNumberKeepsID(t *testing.T) {
	for _, frame := range []string{
		`{"v":1e999,"id":42,"op":"describe"}`,
		`{"v":4,"id":42,"op":"describe","extra":1e999}`,
		`{"v":4,"id":42,"op":"settle","nowNs":1e999}`,
	} {
		t.Run(frame, func(t *testing.T) {
			var out bytes.Buffer
			in := strings.NewReader(frame + "\n" + `{"v":4,"id":43,"op":"describe"}` + "\n")
			err := serve(in, &out, func(req Request) (*Reply, error) {
				return newReply(req.ID, nil).okResult(nil), nil
			})
			if err != nil {
				t.Fatalf("serve stopped: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("serve wrote %d replies, want 2: %q", len(lines), out.String())
			}
			var first, next Reply
			if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
				t.Fatalf("first reply is not JSON: %v (%s)", err, lines[0])
			}
			if first.ID != 42 || first.OK || first.Error == nil || first.Error.Kind != "protocol" {
				t.Errorf("first reply = %+v, want id 42, ok=false, kind protocol", first)
			}
			if err := json.Unmarshal([]byte(lines[1]), &next); err != nil || next.ID != 43 || !next.OK {
				t.Errorf("second reply = %+v (%v), want id 43 ok", next, err)
			}
		})
	}
}
