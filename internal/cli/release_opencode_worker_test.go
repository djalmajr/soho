package cli

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

const opencodeProfileLabel = `"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"`

func opencodeReleaseRules(code int) []fakecli.Rule {
	rules := workerExitRules("opencode", code)
	for i := range rules {
		rules[i].Stdout = strings.ReplaceAll(rules[i].Stdout, `"soho.session":"sX"`, opencodeProfileLabel)
		rules[i].Stderr = strings.ReplaceAll(rules[i].Stderr, `"soho.session":"sX"`, opencodeProfileLabel)
	}
	return rules
}

func TestReleaseHcManagedOpenCodeCooperativeZero(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	f := newReleaseHcFixture(t, opencodeReleaseRules(0))
	setReleaseHcKind(t, f, "opencode")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "opencode", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 0 || removed != 1 {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("index survived proved managed close")
	}
}

func TestReleaseHcManagedOpenCodeUnprovenAbnormal(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := opencodeReleaseRules(143)
	for i := range rules {
		if strings.Contains(rules[i].Stdout, `"exit_code":143`) {
			rules[i].Stdout = strings.Replace(rules[i].Stdout, `"app":"opencode"`, `"app":"opencode"`, 1)
		}
	}
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "opencode")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "opencode", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "exited abnormally") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster removed on an unproven abnormal exit")
	}
}
