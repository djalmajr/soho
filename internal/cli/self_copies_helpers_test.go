package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func itoa(n int) string { return strconv.Itoa(n) }

// appendRow adds one roster row to the fixture.
func (f *releaseFixture) appendRow(t *testing.T, row string) {
	t.Helper()
	path := filepath.Join(f.state, "agents.tsv")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, []byte(row+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// setHcRules replaces the rules of the fake hc already installed in dir.
func setHcRules(t *testing.T, dir string, rules []fakecli.Rule) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(dir, "hc.calls.jsonl"), Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hc.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
