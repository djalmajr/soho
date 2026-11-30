package ompevents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const lowModelReceipt = `{"v":1,"generation":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","terminal":"t2","session":"opening","pid":42,"request_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","model":"alpha/shared","thinking":"reported","effective":"low","levels":["low","high"]}`

func TestModelReceiptMatchesExactRequest(t *testing.T) {
	req := modelRequest{Version: 1, Generation: strings.Repeat("a", 32), Terminal: "t2", Session: "opening", PID: 42, ID: strings.Repeat("b", 32)}
	for _, tc := range []struct {
		name   string
		body   string
		ok     bool
		effort string
	}{
		{"reported", lowModelReceipt, true, "low"},
		{"off", strings.Replace(lowModelReceipt, `"effective":"low"`, `"effective":"off"`, 1), true, "off"},
		{"unsupported", strings.Replace(lowModelReceipt, `"reported","effective":"low","levels":["low","high"]`, `"unsupported","effective":null`, 1), true, ""},
		{"wrong-generation", strings.Replace(lowModelReceipt, req.Generation, strings.Repeat("c", 32), 1), false, ""},
		{"wrong-terminal", strings.Replace(lowModelReceipt, `"t2"`, `"t4"`, 1), false, ""},
		{"wrong-pid", strings.Replace(lowModelReceipt, `"pid":42`, `"pid":43`, 1), false, ""},
		{"wrong-session", strings.Replace(lowModelReceipt, `"opening"`, `"previous"`, 1), false, ""},
		{"stale-id", strings.Replace(lowModelReceipt, req.ID, strings.Repeat("c", 32), 1), false, ""},
		{"duplicated-id", strings.Replace(lowModelReceipt, `"model":`, `"request_id":"`+req.ID+`","model":`, 1), false, ""},
		{"unexpected-field", strings.Replace(lowModelReceipt, `"model":`, `"detail":"extra","model":`, 1), false, ""},
		{"level-outside-ladder", strings.Replace(lowModelReceipt, `"effective":"low"`, `"effective":"medium"`, 1), false, ""},
		{"invalid-selector", strings.Replace(lowModelReceipt, `"alpha/shared"`, `"shared"`, 1), false, ""},
		{"null-reported-effort", strings.Replace(lowModelReceipt, `"effective":"low"`, `"effective":null`, 1), false, ""},
		{"duplicate-level", strings.Replace(lowModelReceipt, `"low","high"`, `"low","low"`, 1), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed, ok := parseModelReceipt([]byte(tc.body), req)
			if ok != tc.ok || (ok && (observed.Effective != tc.effort || observed.Model != "alpha/shared")) {
				t.Fatalf("model observation = %+v, %v", observed, ok)
			}
		})
	}
}

func TestQueryModelUsesItsOwnRequestAndClearsIt(t *testing.T) {
	skipUnlessNoFollowOpenSupported(t)
	state := t.TempDir()
	dir := filepath.Join(state, "omp-events", strings.Repeat("a", 32))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binding := LaunchState{Generation: filepath.Base(dir), Terminal: "t2", EventFile: filepath.Join(dir, "events.jsonl")}
	body, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(StatePath(state, "worker"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	want := DecisionExpectation{Generation: binding.Generation, Terminal: binding.Terminal, Session: "opening", PID: 42}
	type answer struct {
		model ModelObservation
		ok    bool
	}
	done := make(chan answer, 1)
	go func() {
		model, ok := QueryModel(ctx, state, "worker", want)
		done <- answer{model, ok}
	}()

	requestPath := filepath.Join(dir, ModelRequestFile)
	var req modelRequest
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(requestPath)
		if err == nil && json.Unmarshal(raw, &req) == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !isRequestID(req.ID) || req.Generation != want.Generation || req.Terminal != want.Terminal || req.Session != want.Session || req.PID != want.PID {
		t.Fatalf("incorrect query: %+v", req)
	}
	if _, ok := QueryModel(ctx, state, "worker", want); ok {
		t.Fatal("a second reader took the pending query")
	}
	receipt := strings.Replace(lowModelReceipt, strings.Repeat("b", 32), req.ID, 1)
	if err := os.WriteFile(filepath.Join(dir, ModelReceiptFile), []byte(receipt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-done:
		if !response.ok || response.model.Effective != "low" {
			t.Fatalf("query returned %+v", response)
		}
	case <-time.After(time.Second):
		t.Fatal("query did not finish")
	}
	if _, err := os.Lstat(requestPath); !os.IsNotExist(err) {
		t.Fatalf("finished query left a request: %v", err)
	}
}
