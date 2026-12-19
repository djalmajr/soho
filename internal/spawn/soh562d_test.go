package spawn

// SOH-562 stage d: the fresh-open advisory tests. Every fixture runs the
// real CmdSpawn entry point against the fake Herdr CLI, with the slice's
// round sidecars and reports under the fixture's own state dir (t.TempDir):
// nothing here reads or writes a real state dir, a real Herdr/Core or a real
// repository. Each case proves one decision: the line names the live idle
// same-role holder of a slice with open P0–P2 findings (E1), the reuse paths
// stay silent (E2), the spawn status, JSON and exit code do not change (E3),
// an unreadable ledger is skipped silently and at most three lines go out
// (decision 2).

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/rounds"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	// soh562dSliceKey is the slice every fixture records in its sidecars.
	soh562dSliceKey = "soh562d-slice"
	// soh562dOpenReview is a fail review with one open P1 finding: the
	// ledger's Open carries F1, so the advisory names the holder.
	soh562dOpenReview = "findings: 1 (P0 0, P1 1, P2 0, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n"
	// soh562dP3Review is a review whose only marked finding is P3: the
	// ledger keeps the id in OpenP3 and Open stays empty, so the advisory
	// stays silent — a P3 alone never points at a holder.
	soh562dP3Review = "findings: 1 (P0 0, P1 0, P2 0, P3 1) | verdict: pass\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: doc-drift] P3 — the doc drifted\n"
	// soh562dTwoFindingsReview is a fail review with two open P1 findings:
	// the ledger's Open carries F1 and F2, so a fixture can answer one and
	// keep the other and assert the exact advised set.
	soh562dTwoFindingsReview = "findings: 2 (P0 0, P1 2, P2 0, P3 0) | verdict: fail\n\n## Findings\n\n" +
		"- [F1] [origin: impl] [class: missing-bound] P1 — the bound is absent\n" +
		"- [F2] [origin: impl] [class: wrong-order] P1 — the order is wrong\n"
)

// soh562dStateDir returns the spawn fixture's state dir with the briefs and
// reports directories the rounds list reads.
func soh562dStateDir(t *testing.T, f spawnFixture) string {
	t.Helper()
	sd := filepath.Join(f.state, "ws")
	for _, sub := range []string{"briefs", "reports"} {
		if err := os.MkdirAll(filepath.Join(sd, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return sd
}

// soh562dRound writes one round's report file under the state dir's reports
// directory and the dispatch sidecar that records it — the shape the
// rounds package reads.
func soh562dRound(t *testing.T, sd, sliceKey, agent, stamp string, round int, roleKind, body string) {
	t.Helper()
	reportPath := filepath.Join(sd, "reports", agent+"-"+stamp+".md")
	if err := os.WriteFile(reportPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	soh562dRoundSidecar(t, sd, sliceKey, agent, stamp, round, roleKind, reportPath)
}

// soh562dRoundSidecar writes the sidecar alone, recording the given report
// path verbatim — the unreadable-ledger fixture points it at a path that
// does not exist.
func soh562dRoundSidecar(t *testing.T, sd, sliceKey, agent, stamp string, round int, roleKind, reportPath string) {
	t.Helper()
	soh562dRoundSidecarIn(t, sd, "briefs", sliceKey, agent, stamp, round, roleKind, reportPath)
}

// soh562dRoundSidecarIn writes the dispatch sidecar of one round in the
// given state-dir subdirectory ("briefs" or "reports"), recording the given
// report path verbatim.
func soh562dRoundSidecarIn(t *testing.T, sd, dir, sliceKey, agent, stamp string, round int, roleKind, reportPath string) {
	t.Helper()
	body := `{"version": 1, "kind": "grok", "submission": "accepted", "slice": {"key": "` + sliceKey +
		`", "declared": true}, "round": ` + strconv.Itoa(round) + ", \"role_kind\": \"" + roleKind +
		"\", \"report\": \"" + filepath.ToSlash(reportPath) + "\"}"
	path := filepath.Join(sd, dir, agent+"-"+stamp+".dispatch.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh562dRow is a 15-column roster row for a grok worker of the given role.
// The cwd decides reuse eligibility — a cwd other than the fixture's keeps
// the holder off the reuse paths — and model and effort match a request that
// asks for them.
func soh562dRow(name, role, cwd, model, effort string) string {
	return strings.Join([]string{name, "p-" + name, "grok", role, "xai", "1", cwd, "now", model, "full", role, "", "", "", effort}, "\t")
}

// soh562dAdvisoryLine builds the exact advisory line the decision fixes.
func soh562dAdvisoryLine(worker, key string, ids ...int) string {
	list := make([]string, 0, len(ids))
	for _, n := range ids {
		list = append(list, "F"+strconv.Itoa(n))
	}
	return "soho: spawn: '" + worker + "' holds slice '" + key + "' with open P0–P2 findings (" +
		strings.Join(list, ", ") + "); dispatch the correction to it with --amend, or give the new worker a self-contained brief\n"
}

// soh562dAssertFresh asserts the run opened a new worker: fresh JSON, one
// agent start call.
func soh562dAssertFresh(t *testing.T, stdout string, calls []fakecli.Call) {
	t.Helper()
	if !spawnJSONHasField(t, stdout, `"created_pane": true`) || spawnJSONHasField(t, stdout, `"reused": true`) {
		t.Fatalf("expected a fresh worker: %s", stdout)
	}
	started := false
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			started = true
		}
	}
	if !started {
		t.Fatalf("no agent start call: %#v", calls)
	}
}

// E1: an idle same-role author of the slice's last author round, with the
// slice's ledger open, is named on stderr when a fresh edit-role spawn
// opens a new worker; the JSON and the exit code carry nothing new.
func TestSoh562SpawnAdvisoryPointsAtIdleAuthorWithOpenFindings(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := soh562dAdvisoryLine("holder-one", soh562dSliceKey, 1)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q missing advisory line %q", stderr, want)
	}
	if strings.Contains(stdout, "holds slice") {
		t.Fatalf("the advisory leaked into the stdout JSON: %s", stdout)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E1: the same spawn is silent when the holder is busy — the transport read
// is the one the reuse path reads, and a working worker holds nothing the
// correction can chain onto.
func TestSoh562SpawnAdvisorySkipsBusyHolder(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a busy holder was named: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E1: a closed ledger prints nothing — the review's only marked finding is
// P3, Open stays empty, and no correction is owed.
func TestSoh562SpawnAdvisorySkipsClosedLedger(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dP3Review)
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a closed ledger printed a line: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E1: a different role prints nothing — the holder's roster row is a review
// role with no edit history, so an edit-role spawn is not pointed at it.
func TestSoh562SpawnAdvisorySkipsDifferentRoleHolder(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("holder-one", "reviewer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a different-role holder was named: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E1 (review direction): a review-role spawn is pointed at the idle reviewer
// of the slice's last review round when the ledger is open.
func TestSoh562SpawnAdvisoryPointsAtIdleReviewerWithOpenFindings(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("rev-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("rev-one", "reviewer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"reviewer", "--kind", "grok", "--model", "grok-4.7"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := soh562dAdvisoryLine("rev-one", soh562dSliceKey, 1)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q missing advisory line %q", stderr, want)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E1: a different role prints nothing — a review-role spawn is not pointed
// at an edit-role holder: the review lock the lane reuse reads excludes it.
func TestSoh562SpawnAdvisorySkipsEditRoleHolderForReviewSpawn(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("rev-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("rev-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"reviewer", "--kind", "grok", "--model", "grok-4.7"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("an edit-role holder was named for a review spawn: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// E2: the reuse paths print nothing — with the same slice, ledger and idle
// holder, a spawn that reuses the holder instead of opening a new worker
// stays silent.
func TestSoh562SpawnAdvisorySilentOnReuse(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	// A reusable row: the same cwd as the spawn, the requested model and
	// effort, so the reuse path takes the holder before the fresh path.
	f.roster(t, soh562dRow("holder-one", "implementer", f.cwd, "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer", "--kind", "grok", "--model", "grok-4.7", "--effort", "high"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"reused": true`) {
		t.Fatalf("the holder was not reused: %s", stdout)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a reuse path printed the advisory: stderr=%q", stderr)
	}
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			t.Fatalf("reuse opened a new worker: %#v", calls)
		}
	}
}

// E3: the advisory changes nothing the spawn reports — the same fixture with
// and without the holder condition produces the same exit code and the same
// stdout JSON; only stderr carries the extra line.
func TestSoh562SpawnAdvisoryKeepsSpawnJSONAndExitCode(t *testing.T) {
	build := func(withHolder bool) (int, string, string) {
		var f spawnFixture
		if withHolder {
			f = newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
		} else {
			f = newSpawnFixture(t, freshSpawnRules())
		}
		configureSpawnFixture(t, &f)
		sd := soh562dStateDir(t, f)
		if withHolder {
			soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
			soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
			f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
		}
		code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"implementer"})
		return code, stdout, stderr
	}
	quietCode, quietOut, quietErr := build(false)
	loudCode, loudOut, loudErr := build(true)
	if quietCode != loudCode {
		t.Fatalf("exit codes differ: quiet=%d loud=%d", quietCode, loudCode)
	}
	if quietOut != loudOut {
		t.Fatalf("stdout JSON differs:\nquiet=%s\nloud=%s", quietOut, loudOut)
	}
	if quietCode != 0 {
		t.Fatalf("quiet run exited %d: %s", quietCode, quietOut)
	}
	if strings.Contains(quietErr, "holds slice") {
		t.Fatalf("the baseline run printed the advisory: %q", quietErr)
	}
	if !strings.Contains(loudErr, soh562dAdvisoryLine("holder-one", soh562dSliceKey, 1)) {
		t.Fatalf("loud stderr=%q misses the advisory line", loudErr)
	}
}

// Decision 2: at most three lines — with four idle holders of open slices,
// the spawn names the first three in slice-key order and stays there.
func TestSoh562SpawnAdvisoryCapsAtThreeLines(t *testing.T) {
	rules := append([]fakecli.Rule{
		idleHerdrRule("holder-a"), idleHerdrRule("holder-b"), idleHerdrRule("holder-c"), idleHerdrRule("holder-d"),
	}, freshSpawnRules()...)
	f := newSpawnFixture(t, rules)
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	var rows []string
	for _, tc := range []struct{ slice, worker, stamp string }{
		{"slice-a", "holder-a", "20261217T090000"},
		{"slice-b", "holder-b", "20261217T090100"},
		{"slice-c", "holder-c", "20261217T090200"},
		{"slice-d", "holder-d", "20261217T090300"},
	} {
		soh562dRound(t, sd, tc.slice, tc.worker, tc.stamp, 1, "author", "# fix round 1\n\n- [done] delivered\n")
		soh562dRound(t, sd, tc.slice, "rev-"+tc.worker[7:], tc.stamp, 2, "reviewer", soh562dOpenReview)
		rows = append(rows, soh562dRow(tc.worker, "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	}
	f.roster(t, rows...)
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	lines := 0
	for _, letter := range []string{"a", "b", "c", "d"} {
		if strings.Contains(stderr, soh562dAdvisoryLine("holder-"+letter, "slice-"+letter, 1)) {
			lines++
		}
	}
	if lines != 3 {
		t.Fatalf("want exactly 3 advisory lines, got %d: stderr=%q", lines, stderr)
	}
	if !strings.Contains(stderr, "holder-a") || !strings.Contains(stderr, "holder-c") || strings.Contains(stderr, "holder-d") {
		t.Fatalf("the cap kept the wrong slices: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// Decision 2: a ledger that cannot be read is skipped silently — the slice's
// review round records a report path that does not exist, the spawn still
// opens the new worker and prints nothing.
func TestSoh562SpawnAdvisorySkipsUnreadableLedger(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	// The review round's sidecar records a report path that does not exist:
	// LedgerOf fails on it and the advisory skips the slice silently.
	soh562dRoundSidecar(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer",
		filepath.Join(sd, "reports", "rev-one-20261217T100000.md"))
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("an unreadable ledger printed a line: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// F2 (review correction): two author rounds of different workers on one
// slice — round 1 by worker-a, correction round 2 by worker-b, both idle
// and in the roster — name the last author round's worker: the correction
// chains onto B, not A. The review's M7 mutant (keep the first author
// round's worker) fails this test.
func TestSoh562SpawnAdvisoryNamesLastAuthorRoundWorker(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("worker-a"), idleHerdrRule("worker-b")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "worker-a", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "worker-b", "20261217T100000", 2, "author", "# fix round 2\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T110000", 3, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("worker-a", "implementer", "/tmp/elsewhere", "grok-4.7", "high"), soh562dRow("worker-b", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := soh562dAdvisoryLine("worker-b", soh562dSliceKey, 1)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q missing the last author round's line %q", stderr, want)
	}
	if strings.Contains(stderr, soh562dAdvisoryLine("worker-a", soh562dSliceKey, 1)) {
		t.Fatalf("the earlier author round's worker was named: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// F1 (review correction): the advisory reads the state dir's dispatch
// sidecars once per spawn — with 300 slice-keyed sidecars across both
// directories and no roster holder, the injected reader counts exactly one
// read of every sidecar file and nothing it did not make (decision 5): the
// per-key rescan the review measured at O(slices × sidecars) is gone.
func TestSoh562SpawnAdvisoryReadsSidecarsOnce(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	const slices = 300
	wantReads := map[string]bool{}
	for i := 0; i < slices; i++ {
		dir := "briefs"
		if i%2 == 1 {
			dir = "reports"
		}
		agent := fmt.Sprintf("holder-%03d", i)
		stamp := "20261217T120000"
		soh562dRoundSidecarIn(t, sd, dir, "soh562d-scale-"+strconv.Itoa(i), agent, stamp, 1, "author",
			filepath.Join(sd, "reports", agent+"-"+stamp+".md"))
		wantReads[filepath.Join(sd, dir, agent+"-"+stamp+".dispatch.json")] = true
	}
	// No roster holder: every key dies at the roster check, the ledger is
	// never read, and the only sidecar reads are the single pass's.
	reads := map[string]int{}
	old := roundAdvisoryReadSidecar
	roundAdvisoryReadSidecar = func(path string) ([]byte, error) {
		data, err := core.ReadScratchReport(path)
		reads[path]++
		return data, err
	}
	t.Cleanup(func() { roundAdvisoryReadSidecar = old })
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a holder-less state dir printed the advisory: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
	if len(reads) != slices {
		t.Fatalf("the advisory read %d files, want exactly %d", len(reads), slices)
	}
	for path, n := range reads {
		if n != 1 {
			t.Fatalf("sidecar %s read %d times, want exactly once", path, n)
		}
		if !wantReads[path] {
			t.Fatalf("the advisory read a file outside the fixture: %s", path)
		}
	}
	for path := range wantReads {
		if reads[path] != 1 {
			t.Fatalf("sidecar %s read %d times, want exactly once", path, reads[path])
		}
	}
}

// SOH-803 (E2): every dispatch sidecar of the state dir is read exactly once
// per spawn even when several slices have a rostered idle holder with open
// P0–P2 findings — the holder's ledger comes from the rounds the single pass
// already read (rounds.LedgerFrom), so no holder costs a second walk of the
// state dir, and the ledger reads only its slice's two reports. The count
// covers both read seams: the advisory's own sidecar reader and the rounds
// package's confined read, which the round list and the ledger read through.
// Calling rounds.LedgerOf per holder instead reads every sidecar once per
// holder and fails this count.
func TestSoh562SpawnAdvisoryReadsSidecarsOnceWithIdleHolders(t *testing.T) {
	const slices = 3
	f := newSpawnFixture(t, append([]fakecli.Rule{
		idleHerdrRule("holder-a"), idleHerdrRule("holder-b"), idleHerdrRule("holder-c"),
	}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	var rows []string
	for _, letter := range []string{"a", "b", "c"} {
		key := "soh803-scale-" + letter
		worker := "holder-" + letter
		soh562dRound(t, sd, key, worker, "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
		soh562dRound(t, sd, key, "rev-"+letter, "20261217T100000", 2, "reviewer", soh562dOpenReview)
		// An answer round after the review by the same holder, answering an
		// id the review does not carry: the ledger still owes F1, the last
		// author round is still this holder, and it reads this report too.
		soh562dRound(t, sd, key, worker, "20261217T110000", 2, "author",
			"# fix round 2\n\n## Review responses\n\n- F2: fixed: ran the proof\n")
		rows = append(rows, soh562dRow(worker, "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	}
	f.roster(t, rows...)

	// The fixture's own files: every sidecar of both directories and every
	// report they point at.
	sidecars := map[string]bool{}
	reports := map[string]bool{}
	for _, dir := range []string{"briefs", "reports"} {
		entries, err := os.ReadDir(filepath.Join(sd, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			path := filepath.Join(sd, dir, entry.Name())
			switch {
			case strings.HasSuffix(entry.Name(), ".dispatch.json"):
				sidecars[path] = true
			case strings.HasSuffix(entry.Name(), ".md"):
				reports[path] = true
			}
		}
	}
	if len(sidecars) != slices*3 {
		t.Fatalf("the fixture recorded %d sidecars, want %d", len(sidecars), slices*3)
	}

	reads := map[string]int{}
	count := func(path string) ([]byte, error) {
		data, err := core.ReadScratchReport(path)
		reads[path]++
		return data, err
	}
	oldAdvisory, oldRounds := roundAdvisoryReadSidecar, rounds.ReadScratchReport
	roundAdvisoryReadSidecar, rounds.ReadScratchReport = count, count
	t.Cleanup(func() {
		roundAdvisoryReadSidecar, rounds.ReadScratchReport = oldAdvisory, oldRounds
	})

	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
	for _, letter := range []string{"a", "b", "c"} {
		want := soh562dAdvisoryLine("holder-"+letter, "soh803-scale-"+letter, 1)
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr=%q misses the advisory line %q", stderr, want)
		}
	}
	reportReads := 0
	for path, n := range reads {
		if n != 1 {
			t.Fatalf("%s read %d times, want exactly once", path, n)
		}
		if sidecars[path] {
			continue
		}
		if !reports[path] {
			t.Fatalf("the advisory read a file outside the fixture: %s", path)
		}
		reportReads++
	}
	if len(reads) < len(sidecars) {
		t.Fatalf("the advisory read %d files, want at least the %d sidecars: %v", len(reads), len(sidecars), reads)
	}
	for path := range sidecars {
		if reads[path] != 1 {
			t.Fatalf("sidecar %s read %d times, want exactly once", path, reads[path])
		}
	}
	if reportReads > slices*2 {
		t.Fatalf("the ledgers read %d reports, want at most two per slice (%d)", reportReads, slices*2)
	}
}

// F1.1 (review correction): a post-review author report that answers one of
// the review's findings fixed removes that finding from the advice — the
// line names the remaining open finding exactly and never the answered one.
// The author-round skip mutant in roundAdvisoryLedgerRounds leaves the
// answered finding in the ledger, so the line still carries it and this test
// fails. Each dispatch sidecar is still read exactly once.
func TestSoh562SpawnAdvisoryLeavesAnsweredFindingOutOfAdvice(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dTwoFindingsReview)
	// The answer round after the review fixes F1 only: the ledger subtracts
	// F1 from Open, so the advice names F2 alone.
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T110000", 3, "author",
		"# fix round 2\n\n## Review responses\n\n- F1: fixed: ran the proof\n")
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))

	sidecars := map[string]bool{}
	for _, dir := range []string{"briefs", "reports"} {
		entries, err := os.ReadDir(filepath.Join(sd, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".dispatch.json") {
				sidecars[filepath.Join(sd, dir, entry.Name())] = true
			}
		}
	}
	reads := map[string]int{}
	old := roundAdvisoryReadSidecar
	roundAdvisoryReadSidecar = func(path string) ([]byte, error) {
		data, err := core.ReadScratchReport(path)
		reads[path]++
		return data, err
	}
	t.Cleanup(func() { roundAdvisoryReadSidecar = old })

	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := soh562dAdvisoryLine("holder-one", soh562dSliceKey, 2)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q missing the exact advised line %q", stderr, want)
	}
	if strings.Contains(stderr, "F1") {
		t.Fatalf("the answered finding is still advised: stderr=%q", stderr)
	}
	if len(reads) != len(sidecars) {
		t.Fatalf("the advisory read %d files, want exactly the %d sidecars: %v", len(reads), len(sidecars), reads)
	}
	for path, n := range reads {
		if n != 1 {
			t.Fatalf("sidecar %s read %d times, want exactly once", path, n)
		}
		if !sidecars[path] {
			t.Fatalf("the advisory read a file outside the fixture: %s", path)
		}
	}
	for path := range sidecars {
		if reads[path] != 1 {
			t.Fatalf("sidecar %s read %d times, want exactly once", path, reads[path])
		}
	}
	soh562dAssertFresh(t, stdout, calls)
}

// F1.2 (review correction, boundary marker): an author report that answers
// every finding of the review fixed leaves the slice with no open findings:
// the spawn prints no advice for that holder at all. The author-round skip
// mutant in roundAdvisoryLedgerRounds keeps the finding open, prints a line
// and fails this test.
func TestSoh562SpawnAdvisorySilentWhenAuthorAnswersEveryFinding(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author", "# fix round 1\n\n- [done] delivered\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	// The answer round after the review fixes the review's only finding: the
	// ledger's Open is empty and the advisory stays silent.
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T110000", 3, "author",
		"# fix round 2\n\n## Review responses\n\n- F1: fixed: ran the proof\n")
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "holds slice") {
		t.Fatalf("a fully answered slice still printed advice: stderr=%q", stderr)
	}
	soh562dAssertFresh(t, stdout, calls)
}

// F1.3 (review correction): an author report written before the review is
// not an answer — the ledger subtracts only what an author round after the
// review fixes, so the advice still names the holder with the open finding.
func TestSoh562SpawnAdvisoryIgnoresAuthorReportBeforeReview(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("holder-one")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	sd := soh562dStateDir(t, f)
	// The author round precedes the review and claims F1 fixed: it is not an
	// answer to this review, so F1 stays open and the line still names it.
	soh562dRound(t, sd, soh562dSliceKey, "holder-one", "20261217T090000", 1, "author",
		"# fix round 1\n\n## Review responses\n\n- F1: fixed: ran the proof\n")
	soh562dRound(t, sd, soh562dSliceKey, "rev-one", "20261217T100000", 2, "reviewer", soh562dOpenReview)
	f.roster(t, soh562dRow("holder-one", "implementer", "/tmp/elsewhere", "grok-4.7", "high"))
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"implementer"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := soh562dAdvisoryLine("holder-one", soh562dSliceKey, 1)
	if !strings.Contains(stderr, want) {
		t.Fatalf("stderr=%q missing the advisory line %q: a pre-review answer leaked", stderr, want)
	}
	soh562dAssertFresh(t, stdout, calls)
}
