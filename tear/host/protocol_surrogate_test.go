package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestParseRequestSurrogateEscapesRejectLoneEscapes(t *testing.T) {
	dataDirFrame := `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":%s,"bug":null,"restart":false}`
	bugFrame := `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":%s,"restart":false}`
	nodesFrame := `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[%s],"urls":{},"dataDir":"","bug":null,"restart":false}`
	urlsFrame := `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":%s,"dataDir":"","bug":null,"restart":false}`
	seedFrame := `{"v":4,"id":1,"op":"open","seed":%s,"nowNs":"1","nodes":[],"urls":{},"dataDir":"","bug":null,"restart":false}`
	opFrame := `{"v":4,"id":1,"op":%s}`
	headerFrame := `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","deliver":{"seq":"1","conn":"c","from":"a","to":"soho","kind":"request","method":"GET","url":"/","headers":%s,"body":null},"schedules":{}}`
	bodyFrame := `{"v":4,"id":1,"op":"turn","node":"soho","nowNs":"1","deliver":{"seq":"1","conn":"c","from":"a","to":"soho","kind":"request","method":"GET","url":"/","headers":{},"body":{"text":%s}},"schedules":{}}`
	actionFrame := `{"v":4,"id":1,"op":"act","node":"soho","nowNs":"1","action":{"op":"spawn","name":%s},"schedules":{}}`

	tests := []struct {
		name  string
		line  string
		field string
	}{
		{"plain_high", fmt.Sprintf(dataDirFrame, `"\ud800"`), "dataDir"},
		{"plain_low", fmt.Sprintf(dataDirFrame, `"\udfff"`), "dataDir"},
		{"high_then_non_surrogate_escape", fmt.Sprintf(dataDirFrame, `"\ud800\u0041"`), "dataDir"},
		{"high_then_non_surrogate_control_escape", fmt.Sprintf(dataDirFrame, `"\ud800\n"`), "dataDir"},
		{"reversed_pair", fmt.Sprintf(dataDirFrame, `"\ude00\ud83d"`), "dataDir"},
		{"string_or_null", fmt.Sprintf(bugFrame, `"\ud800"`), "bug"},
		{"array", fmt.Sprintf(nodesFrame, `"ok","\udfff"`), "nodes"},
		{"string_map_value", fmt.Sprintf(urlsFrame, `{"name":"\ud800"}`), "urls"},
		{"string_map_key", fmt.Sprintf(urlsFrame, `{"\udfff":"value"}`), "urls"},
		{"string_map_second_key", fmt.Sprintf(urlsFrame, `{"ok":"value","\ud800":"value"}`), "urls"},
		{"u64_string", fmt.Sprintf(seedFrame, `"\ud800"`), "seed"},
		{"op", fmt.Sprintf(opFrame, `"\ud800"`), "op"},
		{"header_string", fmt.Sprintf(headerFrame, `{"x":"\ud800"}`), "headers"},
		{"header_array", fmt.Sprintf(headerFrame, `{"x":["ok","\udfff"]}`), "headers"},
		{"header_key", fmt.Sprintf(headerFrame, `{"\ud800":"value"}`), "headers"},
		{"header_second_key", fmt.Sprintf(headerFrame, `{"ok":"value","\udfff":"value"}`), "headers"},
		{"nested_body_text", fmt.Sprintf(bodyFrame, `"\ud800"`), "body"},
		{"action_name", fmt.Sprintf(actionFrame, `"\ud800"`), "action"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseRequest(tc.line)
			if err == nil {
				t.Fatalf("parseRequest accepted a lone surrogate escape: %s", tc.line)
			}
			if !strings.Contains(err.Error(), "lone surrogate escape") || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("parseRequest error = %q, want it to name %s and the lone surrogate escape", err, tc.field)
			}
		})
	}
}

func TestParseRequestSurrogateEscapesAcceptValidStrings(t *testing.T) {
	frame := `{"v":4,"id":1,"op":"open","seed":"1","nowNs":"1","nodes":[],"urls":{},"dataDir":%s,"bug":null,"restart":false}`
	tests := []struct {
		name  string
		token string
		want  string
	}{
		{"escaped_backslash", `"\\ud800"`, `\ud800`},
		{"valid_pair", `"\ud83d\ude00"`, "😀"},
		{"literal_replacement_escape", `"\ufffd"`, "\uFFFD"},
		{"literal_replacement_bytes", `"�"`, "\uFFFD"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := parseRequest(fmt.Sprintf(frame, tc.token))
			if err != nil {
				t.Fatalf("parseRequest rejected a valid string: %v", err)
			}
			got, ok := req.str("dataDir")
			if !ok || got != tc.want {
				t.Errorf("Request.str(dataDir) = %q, %v; want %q, true", got, ok, tc.want)
			}
		})
	}
}

func TestRequestStrOrNullSurrogateEscape(t *testing.T) {
	req := Request{Raw: map[string]json.RawMessage{"bug": json.RawMessage(`"\ud800"`)}}
	if _, ok := req.strOrNull("bug"); ok {
		t.Fatal("Request.strOrNull accepted a lone surrogate escape")
	}
	req.Raw["bug"] = json.RawMessage(`"\ud83d\ude00"`)
	got, ok := req.strOrNull("bug")
	if !ok || got != "😀" {
		t.Errorf("Request.strOrNull(valid pair) = %q, %v; want 😀, true", got, ok)
	}
}

func TestRequestStrSurrogateEscape(t *testing.T) {
	req := Request{Raw: map[string]json.RawMessage{"test": json.RawMessage(`"\ud800"`)}}
	if _, ok := req.str("test"); ok {
		t.Fatal("Request.str accepted a lone surrogate escape")
	}
	req.Raw["test"] = json.RawMessage(`"\ud83d\ude00"`)
	got, ok := req.str("test")
	if !ok || got != "😀" {
		t.Errorf("Request.str(valid pair) = %q, %v; want 😀, true", got, ok)
	}
}

func TestParseRequestSurrogateEscapesRefuseCollapseBeforeDuplicateCheck(t *testing.T) {
	line := `{"v":4,"id":1,"op":"check","nowNs":"1","calls":[{"id":"\ud800","service":"s","method":"m","path":"/","headers":{},"body":null,"started":true},{"id":"\udfff","service":"s","method":"m","path":"/","headers":{},"body":null,"started":true}]}`
	_, err := parseRequest(line)
	if err == nil {
		t.Fatal("parseRequest accepted distinct call ids that collapsed to U+FFFD")
	}
	if !strings.Contains(err.Error(), "lone surrogate escape") {
		t.Errorf("parseRequest error = %q, want the surrogate refusal", err)
	}
	if strings.Contains(err.Error(), "twice") {
		t.Errorf("parseRequest still reports the collapsed duplicate: %v", err)
	}
}

func TestFrameReassemblerSurrogateEscapesRefuseChunkStrings(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		field string
	}{
		{"id", `{"v":4,"chunk":{"id":"\ud800","seq":0,"total":1,"data":""}}`, "id"},
		{"data", `{"v":4,"chunk":{"id":"1","seq":0,"total":1,"data":"\udfff"}}`, "data"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := newFrameReassembler().pushLine(tc.line)
			if err == nil {
				t.Fatalf("pushLine accepted a lone surrogate escape: %s", tc.line)
			}
			if !strings.Contains(err.Error(), "lone surrogate escape") || !strings.Contains(err.Error(), tc.field) {
				t.Errorf("pushLine error = %q, want it to name %s and the lone surrogate escape", err, tc.field)
			}
		})
	}
}
