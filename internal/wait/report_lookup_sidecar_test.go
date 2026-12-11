package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-690: a worker's own probe/sidecar file saved beside the report as
// "<report stem>.probe.<x>.md" settled wait as done while the dispatched
// report did not exist. A renamed-report candidate must therefore carry a
// dispatch-shaped name — "<agent>-<stamp>.md", stamp YYYYMMDDTHHMMSS, with
// only the documented collision counter ("-2", "-3", … from
// dispatch.DispatchPairSuffix) allowed between the stamp and ".md". The
// fixtures are the SOH-538 ones (newRenameLookupFixture / writeReport).

// TestResolveRenamedReportIgnoresProbeSidecar (E1): the dispatched report
// is missing and the only newer file is the worker's probe sidecar beside
// the dispatched stem — it is never a candidate, so wait keeps waiting on
// the dispatched path with no warning.
func TestResolveRenamedReportIgnoresProbeSidecar(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	f.writeReport(t, "worker-dispatched.probe.x.md", time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected {
		t.Fatalf("report=%q, want the dispatched path kept; the probe sidecar was followed", report)
	}
	if warn != "" {
		t.Fatalf("warning %q, want none for a sidecar that is never a candidate", warn)
	}
}

// TestResolveRenamedReportAcceptsOtherStamp (E2): the dispatched report
// is missing and exactly one candidate carries the worker's own stamp
// shape under a different stamp — SOH-538 behavior is kept: it is
// followed with the substitution warning, and the pointer is untouched.
func TestResolveRenamedReportAcceptsOtherStamp(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	found := f.writeReport(t, "worker-20261211T133458.md", time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != found {
		t.Fatalf("report=%q, want the renamed candidate %q", report, found)
	}
	if !strings.Contains(warn, f.expected) || !strings.Contains(warn, found) {
		t.Fatalf("warning %q names neither the dispatched nor the found path", warn)
	}
	if raw, _ := os.ReadFile(f.pointer); strings.TrimRight(string(raw), "\n") != f.expected {
		t.Fatalf("the pointer was rewritten: %q", raw)
	}
}

// TestResolveRenamedReportAcceptsCollisionSuffix documents the one suffix
// dispatch itself builds: DispatchPairSuffix appends "-2", "-3", … when
// the plain "<agent>-<stamp>.md" name is taken, so that exact shape stays
// a renamed-report candidate.
func TestResolveRenamedReportAcceptsCollisionSuffix(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	found := f.writeReport(t, "worker-20261211T133458-2.md", time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != found {
		t.Fatalf("report=%q, want the collision-suffixed candidate %q", report, found)
	}
	if !strings.Contains(warn, f.expected) || !strings.Contains(warn, found) {
		t.Fatalf("warning %q names neither the dispatched nor the found path", warn)
	}
}

// TestResolveRenamedReportSidecarDoesNotAmbiguate (E3): a probe sidecar
// beside one genuine renamed report adds no candidate — the renamed
// report is the only candidate, followed with the substitution warning
// and no ambiguity warning.
func TestResolveRenamedReportSidecarDoesNotAmbiguate(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	f.writeReport(t, "worker-dispatched.probe.x.md", time.Second)
	found := f.writeReport(t, "worker-20261211T133458.md", 2*time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != found {
		t.Fatalf("report=%q, want the renamed candidate %q (sidecar must not compete)", report, found)
	}
	if !strings.Contains(warn, "instead of the dispatched") {
		t.Fatalf("warning %q, want the substitution warning", warn)
	}
	if strings.Contains(warn, "keeps waiting") || strings.Contains(warn, filepath.Base(f.expected)) && strings.Contains(warn, "2 reports") {
		t.Fatalf("warning %q, want no ambiguity warning", warn)
	}
}

// TestResolveRenamedReportRejectsNonStampNames (E4): names outside the
// dispatch stamp shape are never candidates — a plain "<agent>-notes.md"
// and a suffixed "<agent>-<stamp>-draft.md" both leave wait on the
// dispatched path.
func TestResolveRenamedReportRejectsNonStampNames(t *testing.T) {
	for _, name := range []string{"worker-notes.md", "worker-20261211T133458-draft.md", "worker-20261399T999999.md", "worker-20261211T133458.probe.x.md"} {
		t.Run(name, func(t *testing.T) {
			f := newRenameLookupFixture(t, false)
			f.writeReport(t, name, time.Second)
			report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
			if report != f.expected {
				t.Fatalf("report=%q, want the dispatched path kept; %q was followed", report, name)
			}
			if warn != "" {
				t.Fatalf("warning %q, want none for a non-candidate name", warn)
			}
		})
	}
}
