package metrics

import (
	"encoding/json"
	"strings"
	"testing"
)

// metrics export keeps the count of stale values of a settled line.
func TestExportKeepsStaleValuesCount(t *testing.T) {
	f := newExportFixture(t, map[string]string{
		"ws1/metrics.jsonl": `{"ts":"2026-12-23T15:00:00Z","agent":"a","report":"a.md","role":"implementer","kind":"codex","items":{"done":1,"partial":0,"skipped":0},"stale_values":7,"stale_skipped":"timeout","stale_paths":["docs/guide.md"]}` + "\n",
	})
	stdout, stderr, code, _ := f.run(t)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	var line map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &line); err != nil {
		t.Fatalf("output %q: %v", stdout, err)
	}
	if string(line["stale_values"]) != "7" || string(line["stale_skipped"]) != `"timeout"` || strings.Contains(stdout, "docs/guide.md") {
		t.Fatalf("line = %s, want the count, the reason and no path", stdout)
	}
}
