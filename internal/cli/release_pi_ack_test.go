package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/pishutdown"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// piLostAckRules makes the one scoped rm return without an acknowledgement
// and optionally supplies the exact gone readback for the post-attempt probe.
func piLostAckRules(gone bool) []fakecli.Rule {
	var rules []fakecli.Rule
	if gone {
		for _, call := range []int{4, 5} {
			rules = append(rules, fakecli.Rule{
				Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: call,
				Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`,
			})
		}
	}
	rules = append(rules, managedReleaseRules()...)
	for i := range rules {
		if rules[i].Argv[0] == "rm" {
			rules[i].Code = 1
			rules[i].Stderr = ""
			break
		}
	}
	return rules
}

func TestReleaseHcManagedPiLostAcknowledgementSucceedsOnGone(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, piLostAckRules(true))
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	calls := f.hcCalls(t)
	if code != 0 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 1 || len(hcCallIndexes(calls, []string{"kill", "t7"})) != 0 {
		t.Fatalf("code=%d stderr=%q calls=%#v", code, stderr, calls)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("index survived an authoritative gone")
	}
	if _, err := os.Lstat(launch.Dir); !os.IsNotExist(err) {
		t.Fatalf("owned Pi asset survived an authoritative gone: %v", err)
	}
}

func TestReleaseHcManagedPiLostAcknowledgementKeepsStateWhenPresent(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, piLostAckRules(false))
	setReleaseHcKind(t, f, "pi")
	report := addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	// The whole close shares this bound, and the test is about the answer to
	// the removal: on a loaded host 500 ms can end before it is asked.
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "10000"
	code, _, stderr := f.run(t, "worker", "--close")
	calls := f.hcCalls(t)
	if code != 4 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 1 || len(hcCallIndexes(calls, []string{"kill", "t7"})) != 0 {
		t.Fatalf("code=%d stderr=%q calls=%#v", code, stderr, calls)
	}
	if !strings.Contains(stderr, "removal outcome was not proven") {
		t.Fatalf("stderr %q", stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster removed on an unproven removal")
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index discarded on an unproven removal: %v", err)
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("report removed on an unproven removal: %v", err)
	}
	if _, err := os.Lstat(launch.Dir); err != nil {
		t.Fatalf("owned asset discarded on an unproven removal: %v", err)
	}
}
