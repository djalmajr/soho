package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh427WriteCLI(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSoh427DispatchInheritOwnedAudit(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
	f.env["SOHO_SETTLED_GRACE"], f.env["SOHO_WAIT_POLL_MS"], f.env["SOHO_METRICS"] = "0", "1", "off"
	_ = headInit(t, f.env, f.root)
	target := filepath.Join(f.root, "b1.md")
	soh427WriteCLI(t, target, "# Owned files\n- `src/inherited.txt`\n")
	reopenDispatchWrite(t, f.brief, "# Goal\nImplement.\n## Owned files\n- inherit: "+target+"\n")
	composed, report := firstDispatch(t, f)
	body := mustRead(t, composed)
	if strings.Contains(body, "- inherit:") || !strings.Contains(body, "- `src/inherited.txt`") {
		t.Fatalf("composed brief does not carry the expanded entries:\n%s", body)
	}
	info, err := os.Stat(composed)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.root, "src", "inherited.txt")
	soh427WriteCLI(t, file, "changed\n")
	cutoff := info.ModTime().Add(time.Second)
	if err := os.Chtimes(file, cutoff, cutoff); err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, report, "## Files changed\n- `"+file+"`\n")
	reportAfterFixtureEdits(t, report, cutoff)
	code, out, stderr := reopenDispatchRun(t, f.env, "wait", "worker", "--timeout", "2s")
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("code=%d out=%s stderr=%s: %v", code, out, stderr, err)
	}
	if code != 0 || result["outside_owned"] != nil {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
}

func TestSoh427DispatchInheritStrictRefuses(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "strict"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	missing := filepath.Join(f.root, "missing.md")
	reopenDispatchWrite(t, f.brief, "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- inherit: "+missing+"\n- `src/own.txt`\n# Forbidden\nNo commit or push.\n# Report\nDone.\n")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if !strings.Contains(stderr, "inherit target "+missing) {
		t.Fatalf("stderr=%s", stderr)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := countDispatchCalls(calls, "prompt"); got != 0 {
		t.Fatalf("prompt calls=%d want 0 (nothing sent): %#v", got, calls)
	}
}

func TestSoh427DispatchInheritWarnSendsWithoutDirective(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	missing := filepath.Join(f.root, "missing.md")
	reopenDispatchWrite(t, f.brief, "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- inherit: "+missing+"\n- `src/own.txt`\n# Forbidden\nNo commit or push.\n# Report\nDone.\n")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	if !strings.Contains(stderr, "inherit target "+missing) {
		t.Fatalf("stderr=%s out=%s", stderr, out)
	}
	composed, _ := dispatchOutputField(t, out, "composed_prompt")
	body := mustRead(t, composed)
	if strings.Contains(body, "inherit:") || !strings.Contains(body, "- `src/own.txt`") {
		t.Fatalf("composed brief:\n%s", body)
	}
}

func TestSoh427LintInheritTargetCLI(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["SOHO_BRIEF_LINT"] = "warn"
	target := filepath.Join(f.root, "b1.md")
	soh427WriteCLI(t, target, "# Owned files\n- `src/a.txt`\n")
	brief := "Test layers: unit\n# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- inherit: `" + target + "`\n# Forbidden\nNo commit or push.\n# Report\nDone.\n## Checklist\n- [ ] one\n"
	soh427WriteCLI(t, f.brief, brief)
	code, out, stderr := reopenDispatchRun(t, f.env, "lint", f.brief)
	if code != 0 || !strings.Contains(out, "ok") || strings.Contains(stderr, "inherit target") {
		t.Fatalf("valid lint code=%d out=%s stderr=%s", code, out, stderr)
	}
	missing := filepath.Join(f.root, "missing.md")
	soh427WriteCLI(t, f.brief, strings.Replace(brief, target, missing, 1))
	code, out, stderr = reopenDispatchRun(t, f.env, "lint", f.brief)
	if code != 1 || !strings.Contains(stderr, "inherit target "+missing) {
		t.Fatalf("invalid lint code=%d out=%s stderr=%s", code, out, stderr)
	}
	f.env["SOHO_BRIEF_LINT"] = "strict"
	code, out, stderr = reopenDispatchRun(t, f.env, "lint", f.brief)
	if code != 2 || !strings.Contains(stderr, "inherit target "+missing) {
		t.Fatalf("strict lint code=%d out=%s stderr=%s", code, out, stderr)
	}
}
