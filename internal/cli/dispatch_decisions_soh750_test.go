package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// TestSoh750WaitingDispatchForwardsDecisions: a waiting dispatch whose
// settled report carries two [decision] items prints "decisions":2, on the
// fresh path and on the waiting-duplicate path (E1); a report without
// decision items has no decisions key (boundary).
func TestSoh750WaitingDispatchForwardsDecisions(t *testing.T) {
	decisionReport := "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [decision] owner picks A or B\n- [decision] orchestrator confirms the budget\n- [done] delivered\n"

	t.Run("fresh waiting dispatch forwards decisions", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		previous := dispatchWaitFor
		wrote := 0
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			raw, err := os.ReadFile(filepath.Join(sd, "last-report-worker"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(strings.TrimSpace(string(raw)), []byte(decisionReport), 0600); err != nil {
				t.Fatal(err)
			}
			wrote++
			return previous(agents, sd, ctx, env, timeout, any, cwd)
		}
		t.Cleanup(func() { dispatchWaitFor = previous })
		code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "15000")
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			t.Fatalf("out=%s err=%v", out, err)
		}
		if code != 0 || wrote != 1 || obj["decisions"] != 2.0 || obj["wait_status"] != "done" {
			t.Fatalf("exit=%d wrote=%d JSON=%s stderr=%s", code, wrote, out, stderr)
		}
		if !strings.Contains(out, `"decisions":2`) {
			t.Fatalf("JSON=%s, want \"decisions\":2", out)
		}
	})

	t.Run("waiting duplicate dispatch forwards decisions", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		_, report := firstDispatch(t, f)
		previous := dispatchWaitFor
		waited := false
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			waited = true
			if err := os.WriteFile(report, []byte(decisionReport), 0600); err != nil {
				t.Fatal(err)
			}
			return previous(agents, sd, ctx, env, timeout, any, cwd)
		}
		t.Cleanup(func() { dispatchWaitFor = previous })
		code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "15000")
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			t.Fatalf("out=%s err=%v", out, err)
		}
		if code != 0 || !waited || obj["decisions"] != 2.0 || obj["wait_status"] != "done" {
			t.Fatalf("exit=%d waited=%v JSON=%s stderr=%s", code, waited, out, stderr)
		}
	})

	t.Run("a report without decisions has no decisions key", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		previous := dispatchWaitFor
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			raw, err := os.ReadFile(filepath.Join(sd, "last-report-worker"))
			if err != nil {
				t.Fatal(err)
			}
			report := "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n- [done] delivered\n"
			if err := os.WriteFile(strings.TrimSpace(string(raw)), []byte(report), 0600); err != nil {
				t.Fatal(err)
			}
			return previous(agents, sd, ctx, env, timeout, any, cwd)
		}
		t.Cleanup(func() { dispatchWaitFor = previous })
		code, out, stderr := f.run(t, "worker", f.brief, "--timeout", "15000")
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			t.Fatalf("out=%s err=%v", out, err)
		}
		if code != 0 {
			t.Fatalf("exit=%d JSON=%s stderr=%s", code, out, stderr)
		}
		if _, present := obj["decisions"]; present {
			t.Fatalf("JSON=%s, want no decisions key", out)
		}
	})
}
