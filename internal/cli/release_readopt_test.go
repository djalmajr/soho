package cli

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseWithoutCloseStoresRosterRowForReadopt: a release without
// --close keeps the agent's full roster line (extended columns included) in
// the released-panes registry as a base64 fifth column, so a later
// spawn --reuse --name can restore the row byte-for-byte.
func TestReleaseWithoutCloseStoresRosterRowForReadopt(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	fields := make([]string, 22)
	fields[0], fields[1], fields[2], fields[3], fields[4], fields[5] = "worker", "p-worker", "grok", "implementer", "xai", "1"
	fields[6], fields[7], fields[8], fields[9], fields[10], fields[11] = "/tmp/work", "now", "grok-4.7", "full", "implementer", "build"
	fields[14], fields[15], fields[16] = "high", "inherit", "18099"
	fields[20] = "ai-jail:v1:/tmp/jail-session"
	fields[21] = "config-dir:v1:/tmp/config-dir"
	line := strings.Join(fields, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, "worker")
	if r.code != 0 {
		t.Fatalf("release status=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	raw, err := os.ReadFile(filepath.Join(f.state, "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var registry []string
	for _, row := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if row != "" && !strings.HasPrefix(row, "#") {
			registry = append(registry, row)
		}
	}
	if len(registry) != 1 {
		t.Fatalf("registry=%q want one row", raw)
	}
	cols := strings.Split(registry[0], "\t")
	if len(cols) != 5 || cols[0] != "worker" || cols[1] != "p-worker" || cols[2] != "grok" {
		t.Fatalf("registry row=%q want name/pane/kind plus the stored row column", registry[0])
	}
	decoded, err := base64.StdEncoding.DecodeString(cols[4])
	if err != nil {
		t.Fatalf("fifth column is not StdEncoding base64: %v (%q)", err, cols[4])
	}
	if string(decoded) != line {
		t.Fatalf("stored row=%q want the released roster line %q", decoded, line)
	}
}
