package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-698: on native Core, release --force implies the close for a worker
// whose terminal soho created; a foreign terminal is never closed, and the
// legacy transport is unchanged.

func setReleaseForceCreated(t *testing.T, f *releaseHcFixture, created string) {
	t.Helper()
	path := filepath.Join(f.sd, "agents.tsv")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "worker\t") {
			fields := strings.Split(line, "\t")
			fields[5] = created
			lines[i] = strings.Join(fields, "\t")
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// [E1] hc, created by soho, live and working, no report: --force closes
// (kill + rm) and prints the closed-terminal line.
func TestReleaseForceHcClosesCreatedTerminal(t *testing.T) {
	working := `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"working"}}`
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: working},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	// No report: --force is the abandonment path.
	code, out, errText := f.run(t, "worker", "--force")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(errText, "was forced out of the roster") {
		t.Fatalf("stderr=%q: a soho-created terminal must not get the forced-out line", errText)
	}
	if !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("stdout=%q, want the closed terminal line", out)
	}
	if !strings.Contains(out, "released worker\n") {
		t.Fatalf("stdout=%q, want released line", out)
	}
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("kill/rm calls: kills=%v rms=%v calls=%#v", kills, rms, f.hcCalls(t))
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// [E2] hc, the implied close fails: exit 4 with the existing could-not-close
// message, roster row and report pointer kept.
func TestReleaseForceHcCloseFailureKeepsRosterAndReport(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"refused","message":"the program is busy"}}`},
	})
	addReleaseHcReport(t, f, false)
	code, out, errText := f.run(t, "worker", "--force")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	want := "release: could not close the terminal t7 of 'worker'; the roster and report were kept; retry release --close"
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want %q", errText, want)
	}
	if strings.Contains(out, "released worker") {
		t.Fatalf("stdout=%q reports a release after a failed close", out)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on a failed close")
	}
	if _, err := os.ReadFile(core.LastReportPath(f.sd, "worker")); err != nil {
		t.Fatalf("last-report pointer lost: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(f.sd, "reports", "worker.md")); err != nil {
		t.Fatalf("report lost: %v", err)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("rm after a failed kill: %#v", f.hcCalls(t))
	}
	f.assertHcNeverTouchedHerdr(t)
}

// [E3] hc, terminal not created by soho: --force closes nothing, prints the
// forced-out stderr line, and still releases.
func TestReleaseForceHcForeignTerminalStaysOpen(t *testing.T) {
	f := newReleaseHcFixture(t, nil)
	setReleaseForceCreated(t, f, "0")
	code, out, errText := f.run(t, "worker", "--force")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	want := "soho: release: 'worker' was forced out of the roster; its terminal t7 was not created by soho and stays open\n"
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want %q", errText, want)
	}
	if strings.Contains(out, "closed terminal") {
		t.Fatalf("stdout=%q reports a close of a foreign terminal", out)
	}
	if !strings.Contains(out, "released worker\n") {
		t.Fatalf("stdout=%q, want released line", out)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	for _, verb := range []string{"kill", "rm"} {
		if indexes := hcCallIndexes(f.hcCalls(t), []string{verb, "t7"}); len(indexes) != 0 {
			t.Fatalf("%s calls on a foreign terminal: %#v", verb, f.hcCalls(t))
		}
	}
	f.assertHcNeverTouchedHerdr(t)
}

// [E4] control: hc without --force and without --close closes nothing.
func TestReleaseForceHcNoFlagsKeepsTerminal(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
	})
	addReleaseHcReport(t, f, false)
	code, out, errText := f.run(t, "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if strings.Contains(out, "closed terminal") {
		t.Fatalf("stdout=%q reports a close without --force/--close", out)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	for _, verb := range []string{"kill", "rm"} {
		if indexes := hcCallIndexes(f.hcCalls(t), []string{verb, "t7"}); len(indexes) != 0 {
			t.Fatalf("%s calls without --force/--close: %#v", verb, f.hcCalls(t))
		}
	}
	f.assertHcNeverTouchedHerdr(t)
}

// [E5] control: legacy transport, --force without --close closes nothing.
func TestReleaseForceLegacyKeepsPane(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	delete(f.env, "SOHO_TRANSPORT")
	addReleaseReport(t, f.state, "worker", true)
	r := f.run(t, "worker", "--force")
	if r.code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.state, "worker"))
	}
	if len(callsTo(r.calls, "pane", "close", "p-worker")) != 0 {
		t.Fatalf("legacy --force closed the pane: %#v", r.calls)
	}
	if strings.Contains(r.stderr, "was forced out of the roster") {
		t.Fatalf("stderr=%q: the legacy transport must not get the forced-out line", r.stderr)
	}
	if strings.Contains(r.stdout, "closed pane") {
		t.Fatalf("stdout=%q reports a legacy close", r.stdout)
	}
	if !strings.Contains(r.stdout, "released worker\n") {
		t.Fatalf("stdout=%q, want released line", r.stdout)
	}
	want := "soho: release: the pane p-worker stays open; close it later with: soho release worker --close"
	if !strings.Contains(r.stderr, want) {
		t.Fatalf("stderr=%q, want %q", r.stderr, want)
	}
	if row := core.RosterLine(f.state, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
}
