package spawn

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func configDefaultsSpawnFixture(t *testing.T, rules ...fakecli.Rule) spawnFixture {
	t.Helper()
	if len(rules) == 0 {
		rules = freshSpawnRules()
	}
	f := newSpawnFixture(t, rules)
	configureSpawnFixture(t, &f)
	delete(f.env, "SOHO_LAYOUT")
	delete(f.env, "SOHO_REGRID")
	return f
}

func TestConfigDefaultsConsumerSpawnEmpty(t *testing.T) {
	t.Run("fresh spawn keeps the split layout and regrids", func(t *testing.T) {
		f := configDefaultsSpawnFixture(t)
		code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 {
			t.Fatalf("spawn code=%d out=%q stderr=%q", code, out, stderr)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &payload); err != nil {
			t.Fatalf("spawn JSON=%q: %v", out, err)
		}
		if payload["layout"] != "split" {
			t.Fatalf("spawn layout = %#v, want split", payload["layout"])
		}
		regridReads := 0
		for _, call := range calls {
			if len(call.Argv) >= 2 && call.Argv[0] == "tab" && call.Argv[1] == "get" {
				regridReads++
			}
		}
		if regridReads < 2 {
			t.Fatalf("default regrid did not perform its tab reads: %#v", calls)
		}
	})
	t.Run("default reuse is on", func(t *testing.T) {
		f := configDefaultsSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("worker")}, freshSpawnRules()...)...)
		row := strings.Replace(spawnRosterRow("worker", "implementer", "grok-4.7", "full", ""), "/tmp/work", f.cwd, 1)
		f.roster(t, row)
		code, out, stderr, _ := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 {
			t.Fatalf("reuse spawn code=%d out=%q stderr=%q", code, out, stderr)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &payload); err != nil {
			t.Fatalf("reuse spawn JSON=%q: %v", out, err)
		}
		if payload["reused"] != true {
			t.Fatalf("default reuse was not used: %#v", payload)
		}
	})
}
