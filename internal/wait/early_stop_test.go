package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// E6: a worker that stops after an announcement only (no report, no
// refusal marker) settles settled-no-report with the lane-fallback next
// for its role and the early-stop warning; the refusal case keeps its
// own cause, refused flag and warning unchanged.
func TestWaitEarlyStopWithoutReportGetsFallbackNext(t *testing.T) {
	for _, tc := range []struct {
		name     string
		roster   string
		wantNext string
		leak     string
	}{
		{
			name:     "edit role uses fallback_edit",
			wantNext: "soho reopen worker --kind codex --model gpt-5 --effort high --redispatch",
			leak:     "sonnet",
		},
		{
			name:     "read-only role uses fallback_review",
			roster:   "worker\tp0a\tclaude\treviewer\n",
			wantNext: "soho reopen worker --kind claude --model sonnet --effort medium --redispatch",
			leak:     "gpt-5",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcWakeFixture(t, "1", "none")
			f.ctx = &core.Config{Entries: map[string]core.ConfigEntry{
				"settled_grace":   {Value: "0"},
				"fallback_edit":   {Value: "codex gpt-5 high"},
				"fallback_review": {Value: "claude sonnet medium"},
			}}
			f.env["SOHO_ROLES"] = ""
			if tc.roster != "" {
				if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(tc.roster), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f.installHc(t,
				fakecliRuleGetWorker(hcWakeIdle7),
				refusalHcRule("GO. Emit. NOW. Commentary."),
			)
			code, out, stderr := f.runWait(t, true, 0)
			if code != 6 {
				t.Fatalf("code=%d out=%q stderr=%q, want settled-no-report exit 6", code, out, stderr)
			}
			warning := "agent 'worker' stopped without a report; to retry on the lane fallback, run: " + tc.wantNext
			for _, want := range []string{
				`"status":"settled-no-report"`,
				`"next":"` + tc.wantNext + `"`,
				warning,
			} {
				if !strings.Contains(out+stderr, want) {
					t.Fatalf("missing %q in out=%q stderr=%q", want, out, stderr)
				}
			}
			if strings.Contains(out, `"refused"`) || strings.Contains(stderr, "the provider refused") {
				t.Fatalf("a marker-less early stop claimed a refusal: out=%q stderr=%q", out, stderr)
			}
			if strings.Contains(out+stderr, tc.leak) {
				t.Fatalf("the other role's fallback leaked (%s): out=%q stderr=%q", tc.leak, out, stderr)
			}
			f.assertNoHerdr(t)
		})
	}

	t.Run("refusal case keeps its own next and cause", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		f.ctx = &core.Config{Entries: map[string]core.ConfigEntry{
			"settled_grace":   {Value: "0"},
			"fallback_edit":   {Value: "codex gpt-5 high"},
			"fallback_review": {Value: "claude sonnet medium"},
		}}
		f.installHc(t,
			fakecliRuleGetWorker(hcWakeIdle7),
			refusalHcRule("■ "+refusalStraight),
		)
		code, out, stderr := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		for _, want := range []string{
			`"status":"settled-no-report"`,
			`"cause":"the provider refused this task: ` + refusalStraight + `"`,
			`"refused":true`,
			`"next":"soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"`,
			"the provider refused the task of 'worker' (" + refusalStraight + "); run: soho reopen worker --kind codex --model gpt-5 --effort high --redispatch",
		} {
			if !strings.Contains(out+stderr, want) {
				t.Fatalf("missing %q in out=%q stderr=%q", want, out, stderr)
			}
		}
		if strings.Contains(out+stderr, "stopped without a report") {
			t.Fatalf("the refusal case also got the early-stop warning: out=%q stderr=%q", out, stderr)
		}
		f.assertNoHerdr(t)
	})
}
