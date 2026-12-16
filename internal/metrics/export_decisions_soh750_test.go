package metrics

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestSoh750ExportKeepsDecisionsItems: metrics export keeps items.decisions
// from a settled line and still drops unknown item keys (E2); a settled line
// without decisions keeps no decisions key (boundary).
func TestSoh750ExportKeepsDecisionsItems(t *testing.T) {
	t.Run("keeps decisions and drops unknown item keys", func(t *testing.T) {
		f := newExportFixture(t, map[string]string{
			"ws1/metrics.jsonl": `{"ts":"2026-10-26T15:00:00Z","agent":"rev","report":"rev.md","role":"reviewer","kind":"codex","model":"gpt-6.1-sol","items":{"done":2,"partial":0,"skipped":0,"env":3,"decisions":2,"origins":{"brief":1,"impl":0,"unknown":0,"slug":"x"},"path":"/x"},"verdict":"pass","verdict_effective":"pass"}` + "\n",
		})
		stdout, stderr, code, _ := f.run(t)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		var line map[string]json.RawMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &line); err != nil {
			t.Fatalf("output is not one JSON object: %v: %s", err, stdout)
		}
		var items map[string]json.RawMessage
		if err := json.Unmarshal(line["items"], &items); err != nil {
			t.Fatalf("items=%s: %v", line["items"], err)
		}
		if string(items["decisions"]) != "2" {
			t.Fatalf("items=%s, want decisions=2", line["items"])
		}
		if _, present := items["path"]; present {
			t.Fatalf("items=%s, want the unknown path key dropped", line["items"])
		}
		var origins map[string]json.RawMessage
		if err := json.Unmarshal(items["origins"], &origins); err != nil {
			t.Fatalf("origins=%s: %v", items["origins"], err)
		}
		if _, present := origins["slug"]; present {
			t.Fatalf("origins=%s, want the unknown slug key dropped", items["origins"])
		}
	})

	t.Run("absent when the settled line has none", func(t *testing.T) {
		f := newExportFixture(t, map[string]string{
			"ws1/metrics.jsonl": `{"ts":"2026-10-26T15:00:00Z","agent":"rev","report":"rev.md","role":"reviewer","kind":"codex","model":"gpt-6.1-sol","items":{"done":2,"partial":0,"skipped":0},"verdict":"pass","verdict_effective":"pass"}` + "\n",
		})
		stdout, stderr, code, _ := f.run(t)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%q", code, stderr)
		}
		var line map[string]json.RawMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &line); err != nil {
			t.Fatalf("output is not one JSON object: %v: %s", err, stdout)
		}
		var items map[string]json.RawMessage
		if err := json.Unmarshal(line["items"], &items); err != nil {
			t.Fatalf("items=%s: %v", line["items"], err)
		}
		if _, present := items["decisions"]; present {
			t.Fatalf("items=%s, want no decisions key", line["items"])
		}
	})
}
