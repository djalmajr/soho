package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDefaultsConsumerCLIEnvEmpty(t *testing.T) {
	out, stderr, code := runTM10Env(t, "", nil)
	if code != 0 || stderr != "" {
		t.Fatalf("env code=%d stderr=%q out=%q", code, stderr, out)
	}
	want := "config: layout=split reuse_workers=on approvals=auto auto_approve=off brief_lint=warn"
	if !strings.Contains(out, want) {
		t.Fatalf("env did not print the empty-config defaults %q:\n%s", want, out)
	}
}

func TestConfigDefaultsConsumerDispatchInheritEmpty(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	delete(f.env, "SOHO_BRIEF_LINT")
	reopenDispatchWrite(t, f.brief, "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n- inherit: "+filepath.Join(f.root, "missing.md")+"\n# Forbidden\nNo commit or push.\n# Report\nDone.\n")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("dispatch code=%d out=%q stderr=%q; want the fixture's not-received result", code, out, stderr)
	}
	if !strings.Contains(stderr, "inherit target") || !strings.Contains(stderr, "cannot be read") {
		t.Fatalf("default warn did not report the inherit problem: %q", stderr)
	}
}
