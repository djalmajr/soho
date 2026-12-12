package wait

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-712 E5/E6/E7: a quota stop names the lane's fallback command in a
// `fallback` field (and in the warning) when the role's fallback is
// configured — fallback_edit for an implementer, fallback_review for a
// read-only reviewer — and carries no fallback field when it is unset.
// The exit stays 11 either way; nothing switches automatically.
func runQuotaWait(t *testing.T, screen, role string, entries map[string]core.ConfigEntry) (int, string, string) {
	t.Helper()
	f := newQueuedProbeFixture(t, "idle", "5", screen, nil)
	if role != "" && role != "implementer" {
		row := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
			"worker\tp0a\tclaude\t" + role + "\t\t\t\t\t\t\t\t\n"
		if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(row), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.ctx.Entries["panes"] = core.ConfigEntry{Value: "4"}
	for k, v := range entries {
		f.ctx.Entries[k] = v
	}
	f.env["SOHO_DIR"] = filepath.Dir(f.sd)
	f.env["HERDR_WORKSPACE_ID"] = filepath.Base(f.sd)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := CmdWait([]string{"worker", "--timeout", "100"}, f.ctx, f.env, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), errOut.String()
}

func TestQuotaWaitNamesFallbackEdit(t *testing.T) {
	code, out, errOut := runQuotaWait(t, "You have used today's free messages\n", "implementer", map[string]core.ConfigEntry{
		"fallback_edit":   {Value: "codex gpt-5 high"},
		"fallback_review": {Value: "claude sonnet medium"},
	})
	wantFallback := "soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"
	if code != 11 {
		t.Fatalf("wait code=%d out=%q stderr=%q, want 11", code, out, errOut)
	}
	for _, want := range []string{
		`"status":"quota"`,
		`"match":"You have used today's free messages"`,
		`"fallback":"` + wantFallback + `"`,
		"; fallback: " + wantFallback,
	} {
		if !strings.Contains(out+errOut, want) {
			t.Fatalf("missing %q in out=%q stderr=%q", want, out, errOut)
		}
	}
	if strings.Contains(out, "sonnet") {
		t.Fatalf("the review fallback leaked into an edit role's quota line: %q", out)
	}
}

func TestQuotaWaitNoFallbackWhenUnset(t *testing.T) {
	code, out, errOut := runQuotaWait(t, "You have used today's free messages\n", "implementer", nil)
	if code != 11 {
		t.Fatalf("wait code=%d out=%q stderr=%q, want 11", code, out, errOut)
	}
	if !strings.Contains(out, `"status":"quota"`) {
		t.Fatalf("wait output=%q, want quota status", out)
	}
	if strings.Contains(out, `"fallback"`) || strings.Contains(errOut, "; fallback:") {
		t.Fatalf("unset fallback_edit must emit no fallback field: out=%q stderr=%q", out, errOut)
	}
}

func TestQuotaWaitReviewerUsesFallbackReview(t *testing.T) {
	code, out, errOut := runQuotaWait(t, "Free usage limit reached. Upgrade to continue.\n", "reviewer", map[string]core.ConfigEntry{
		"fallback_edit":   {Value: "codex gpt-5 high"},
		"fallback_review": {Value: "claude sonnet medium"},
	})
	wantFallback := "soho reopen worker --kind claude --model sonnet --effort medium --redispatch"
	if code != 11 {
		t.Fatalf("wait code=%d out=%q stderr=%q, want 11", code, out, errOut)
	}
	for _, want := range []string{
		`"status":"quota"`,
		`"fallback":"` + wantFallback + `"`,
		"; fallback: " + wantFallback,
	} {
		if !strings.Contains(out+errOut, want) {
			t.Fatalf("missing %q in out=%q stderr=%q", want, out, errOut)
		}
	}
	if strings.Contains(out, "gpt-5") {
		t.Fatalf("the edit fallback leaked into a reviewer's quota line: %q", out)
	}
}

// E3/F2: with only fallback_review set, a reviewer gets the fallback
// field and an implementer does not. This fails if the gate always
// reads fallback_edit.
func TestQuotaWaitOnlyFallbackReviewReviewer(t *testing.T) {
	code, out, errOut := runQuotaWait(t, "Free usage limit reached. Upgrade to continue.\n", "reviewer", map[string]core.ConfigEntry{
		"fallback_review": {Value: "claude sonnet medium"},
	})
	wantFallback := "soho reopen worker --kind claude --model sonnet --effort medium --redispatch"
	if code != 11 {
		t.Fatalf("wait code=%d out=%q stderr=%q, want 11", code, out, errOut)
	}
	for _, want := range []string{
		`"status":"quota"`,
		`"fallback":"` + wantFallback + `"`,
		"; fallback: " + wantFallback,
	} {
		if !strings.Contains(out+errOut, want) {
			t.Fatalf("missing %q in out=%q stderr=%q", want, out, errOut)
		}
	}
}

func TestQuotaWaitOnlyFallbackReviewImplementer(t *testing.T) {
	code, out, errOut := runQuotaWait(t, "Free usage limit reached. Upgrade to continue.\n", "implementer", map[string]core.ConfigEntry{
		"fallback_review": {Value: "claude sonnet medium"},
	})
	if code != 11 {
		t.Fatalf("wait code=%d out=%q stderr=%q, want 11", code, out, errOut)
	}
	if !strings.Contains(out, `"status":"quota"`) {
		t.Fatalf("wait output=%q, want quota status", out)
	}
	if strings.Contains(out, `"fallback"`) || strings.Contains(errOut, "; fallback:") {
		t.Fatalf("only fallback_review set must emit no fallback for implementer: out=%q stderr=%q", out, errOut)
	}
}

// Decision 3: the status quota line carries the same fallback field when
// the role's fallback is configured, and none when it is not.
func TestQuotaStatusNamesFallback(t *testing.T) {
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "error"}, quota: true})
	f.ctx.Entries["fallback_edit"] = core.ConfigEntry{Value: "codex gpt-5 high", Source: "project"}
	code, out, _ := f.runStatus(t, []string{"impl"})
	wantFallback := "soho reopen impl --kind codex --model gpt-5 --effort high --redispatch"
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || !strings.Contains(out, `"fallback":"`+wantFallback+`"`) {
		t.Fatalf("status quota with fallback_edit: code=%d out=%q, want fallback %q", code, out, wantFallback)
	}

	g := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "error"}, quota: true})
	code, out, _ = g.runStatus(t, []string{"impl"})
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || strings.Contains(out, `"fallback"`) {
		t.Fatalf("status quota without fallback_edit: code=%d out=%q, want no fallback field", code, out)
	}
}
