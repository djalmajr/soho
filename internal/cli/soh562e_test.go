package cli

// SOH-562 stage e: release --close warns once on stderr — never refuses,
// never changes the exit code (decisions 1 and 2) — when the worker holds
// the slice's last author round or its last review round and the slice's
// pending-findings ledger still carries open P0–P2 ids. A ledger that
// cannot be read is skipped silently and an accepted slice (empty Open)
// prints nothing (decision 3). The fixtures are the release fixture's
// legacy-transport shape (fake herdr on PATH) plus the dispatch sidecars
// and round reports the ledger reads, all under the test's temp root: the
// sidecar name carries the worker, the JSON records the slice key, round
// and role kind, and the reports carry the review header and finding marks
// reportscan reads.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh562eReviewBody is a fail review with three open P0–P2 findings and no
// answer after it: the ledger keeps all three ids in Open.
const soh562eReviewBody = "findings: 3 (P0 1, P1 1, P2 1, P3 0) | verdict: fail\n\n## Findings\n\n" +
	"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n" +
	"- [F2] [origin: brief] [class: error-swallowed] P1 — the error is dropped\n" +
	"- [F3] [origin: impl] [class: follows-link] P2 — the link is followed\n"

// soh562eAnsweredReviewBody is a fail review whose every P0–P2 finding the
// next author round answers fixed: the ledger's Open stays empty.
const soh562eAnsweredReviewBody = "findings: 2 (P0 1, P1 1, P2 0, P3 0) | verdict: fail\n\n## Findings\n\n" +
	"- [F1] [origin: impl] [class: missing-bound] P0 — the bound is absent\n" +
	"- [F2] [origin: brief] [class: error-swallowed] P1 — the error is dropped\n"

const soh562eAnswerBody = "# fix round 2\n\n## Review responses\n\n- F1: fixed: proof ran\n- F2: fixed\n"

// soh562eFixture is the release fixture of the stage e tests: the legacy
// transport with a fake herdr, one roster row per named worker and the
// rules each worker's state query, pane close and title need.
type soh562eFixture struct {
	env        platform.Env
	cwd        string
	state      string
	fakeDir    string
	configFile string
}

func newSoh562eFixture(t *testing.T, agents ...string) *soh562eFixture {
	t.Helper()
	env, cwd := commandFixture(t)
	env["HERDR_ENV"] = "1"
	env["SOHO_REGRID"] = "off"
	state := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(filepath.Join(state, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := []string{"# header\n"}
	rules := []fakecli.Rule{}
	for _, name := range agents {
		pane := "p-" + name
		lines = append(lines, releaseRow(name, pane, "1", "implementer", false, "/tmp/work")+"\n")
		rules = append(rules,
			fakecli.Rule{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"name":"` + name + `","agent_status":"idle"}}}`},
			fakecli.Rule{Argv: []string{"pane", "close", pane}},
			fakecli.Rule{Argv: []string{"pane", "report-metadata", pane, "--source", "soho", "--clear-title"}},
		)
	}
	if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	rules = append(rules,
		fakecli.Rule{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		fakecli.Rule{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
		fakecli.Rule{Argv: []string{"tab", "rename", "t1", "herd"}},
	)
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, fakeDir)
	env["HERDR_ENV"] = "1"
	return &soh562eFixture{env: env, cwd: cwd, state: state, fakeDir: fakeDir, configFile: filepath.Join(fakeDir, "herdr.json")}
}

func (f *soh562eFixture) run(t *testing.T, args ...string) releaseRun {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	code := Run(append([]string{"release"}, args...), f.env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	calls, err := fakecli.ReadCallsForConfig(f.configFile)
	if os.IsNotExist(err) {
		calls = []fakecli.Call{}
	} else if err != nil {
		t.Fatal(err)
	}
	return releaseRun{code, out.String(), stderr.String(), calls, f.state, f.configFile}
}

// soh562eRound writes one dispatch round of the slice — its report file and
// the sidecar the dispatch writes, named the way dispatch.go composes them
// so the rounds name pattern matches the agent — and returns the report's
// path.
func soh562eRound(t *testing.T, state, sliceKey, agent, stamp string, round int, roleKind, body string) string {
	t.Helper()
	report := filepath.Join(state, "reports", agent+"-"+stamp+".md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(state, "briefs", agent+"-"+stamp+".dispatch.json")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	content := "{\n\t\t\"version\": 1, \"kind\": \"codex\", \"submission\": \"accepted\",\n" +
		"\t\t\"slice\": {\"key\": \"" + sliceKey + "\", \"declared\": true}, \"round\": " + strconv.Itoa(round) + ",\n" +
		"\t\t\"role_kind\": \"" + roleKind + "\",\n" +
		"\t\t\"report\": \"" + filepath.ToSlash(report) + "\"\n\t}"
	if err := os.WriteFile(sidecar, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return report
}

// TestSoh562ReleaseCloseWarnsAuthorWithOpenFindings covers E1 on the
// author: a slice whose last review left P0–P2 open warns the author of
// the slice's last author round on --close, in the settled wording, and
// the release proceeds and closes.
func TestSoh562ReleaseCloseWarnsAuthorWithOpenFindings(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	reviewReport := soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	addReleaseReport(t, f.state, "worker", false)
	addReleaseReport(t, f.state, "reviewer", false)
	r := f.run(t, "worker", "--close")
	// The warning names the last review by the ledger's slash-form report
	// path; both sides fold with filepath.ToSlash (SOH-806).
	want := "soho: release: 'worker' holds slice 'soh562e-x' with open P0–P2 findings (F1, F2, F3) from " + filepath.ToSlash(reviewReport) + "; keeping it lets the correction round reuse its context\n"
	if r.code != 0 || strings.Count(r.stderr, "holds slice") != 1 || !strings.Contains(filepath.ToSlash(r.stderr), want) ||
		!strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" ||
		len(callsTo(r.calls, "pane", "close", "p-worker")) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.state, "worker"))
	}
}

// TestSoh562ReleaseCloseWarnsReviewerWithOpenFindings covers E1 on the
// reviewer: the reviewer of the slice's last review round gets the same
// warning on --close and is closed. The orchestrator closes reviewers
// after a failing review on purpose; the warning never refuses.
func TestSoh562ReleaseCloseWarnsReviewerWithOpenFindings(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	reviewReport := soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	addReleaseReport(t, f.state, "worker", false)
	addReleaseReport(t, f.state, "reviewer", false)
	r := f.run(t, "reviewer", "--close")
	// The warning names the last review by the ledger's slash-form report
	// path; both sides fold with filepath.ToSlash (SOH-806).
	want := "soho: release: 'reviewer' holds slice 'soh562e-x' with open P0–P2 findings (F1, F2, F3) from " + filepath.ToSlash(reviewReport) + "; keeping it lets the correction round reuse its context\n"
	if r.code != 0 || strings.Count(r.stderr, "holds slice") != 1 || !strings.Contains(filepath.ToSlash(r.stderr), want) ||
		!strings.Contains(r.stdout, "released reviewer") || core.RosterLine(f.state, "reviewer") != "" ||
		len(callsTo(r.calls, "pane", "close", "p-reviewer")) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.state, "reviewer"))
	}
}

// TestSoh562ReleaseCloseWarnsWithForceAndKeepsExitCode covers E1 with E3:
// --close --force warns the same way and the release still exits 0 and
// closes — the warning is never a refusal and never changes the exit code.
func TestSoh562ReleaseCloseWarnsWithForceAndKeepsExitCode(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker", "--close", "--force")
	if r.code != 0 || strings.Count(r.stderr, "holds slice") != 1 || !strings.Contains(r.stderr, "holds slice 'soh562e-x' with open P0–P2 findings (F1, F2, F3)") ||
		!strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" ||
		len(callsTo(r.calls, "pane", "close", "p-worker")) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.state, "worker"))
	}
}

// TestSoh562ReleasePlainKeepsSilent covers E2 on the plain release: without
// --close nothing changes — no warning, the usual release output, the same
// exit code.
func TestSoh562ReleasePlainKeepsSilent(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker")
	if r.code != 0 || strings.Contains(r.stderr, "holds slice") || !strings.Contains(r.stdout, "released worker") ||
		core.RosterLine(f.state, "worker") != "" || len(callsTo(r.calls, "pane", "close", "p-worker")) != 0 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.state, "worker"))
	}
}

// TestSoh562ReleaseCloseSilentWithoutOpenFindings covers E2 on the ledger:
// a slice without a review round (empty ledger) and an accepted slice whose
// every open id is answered fixed (empty Open) both print nothing on
// --close, while the release proceeds.
func TestSoh562ReleaseCloseSilentWithoutOpenFindings(t *testing.T) {
	t.Run("no review round", func(t *testing.T) {
		f := newSoh562eFixture(t, "worker")
		soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
		addReleaseReport(t, f.state, "worker", false)
		r := f.run(t, "worker", "--close")
		if r.code != 0 || strings.Contains(r.stderr, "holds slice") || !strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" {
			t.Fatalf("release status=%d stdout=%q stderr=%q roster=%q", r.code, r.stdout, r.stderr, core.RosterLine(f.state, "worker"))
		}
	})
	t.Run("accepted slice", func(t *testing.T) {
		f := newSoh562eFixture(t, "worker", "reviewer")
		soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
		soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eAnsweredReviewBody)
		soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T110000", 2, "author", soh562eAnswerBody)
		addReleaseReport(t, f.state, "worker", false)
		r := f.run(t, "worker", "--close")
		if r.code != 0 || strings.Contains(r.stderr, "holds slice") || !strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" {
			t.Fatalf("release status=%d stdout=%q stderr=%q roster=%q", r.code, r.stdout, r.stderr, core.RosterLine(f.state, "worker"))
		}
	})
}

// TestSoh562ReleaseCloseSilentOnUnreadableLedger covers E2 and decision 3:
// a ledger whose review report cannot be read is skipped silently — the
// release proceeds with its usual exit code and prints nothing about the
// slice.
func TestSoh562ReleaseCloseSilentOnUnreadableLedger(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	missing := soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker", "--close")
	if r.code != 0 || strings.Contains(r.stderr, "holds slice") || strings.Contains(r.stderr, "soh562e-x") || !strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" {
		t.Fatalf("release status=%d stdout=%q stderr=%q roster=%q", r.code, r.stdout, r.stderr, core.RosterLine(f.state, "worker"))
	}
}

// TestSoh562ReleaseCloseSilentForSupersededAuthor pins the holding rule:
// the warning fires for the author of the slice's LAST author round and the
// reviewer of its last review round, so a worker an earlier round superseded
// prints nothing even while the slice carries open findings.
func TestSoh562ReleaseCloseSilentForSupersededAuthor(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "other-reviewer", "other-author")
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	soh562eRound(t, f.state, "soh562e-x", "other-reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	soh562eRound(t, f.state, "soh562e-x", "other-author", "20261217T110000", 3, "author", "# impl round 3\n")
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker", "--close")
	if r.code != 0 || strings.Contains(r.stderr, "holds slice") || !strings.Contains(r.stdout, "released worker") || core.RosterLine(f.state, "worker") != "" {
		t.Fatalf("release status=%d stdout=%q stderr=%q roster=%q", r.code, r.stdout, r.stderr, core.RosterLine(f.state, "worker"))
	}
}

// TestSoh562ReleasePlainBurstKeepsSilent pins the closePane guard at the call
// site (soh562e review F1): a burst worker is closed by a plain release
// without --close, and that close still prints no open-findings warning,
// because decision 1 limits the warning to --close.
func TestSoh562ReleasePlainBurstKeepsSilent(t *testing.T) {
	f := newSoh562eFixture(t, "worker", "reviewer")
	roster := filepath.Join(f.state, "agents.tsv")
	raw, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	plain := releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work")
	burst := releaseRow("worker", "p-worker", "1", "implementer", true, "/tmp/work")
	if !strings.Contains(string(raw), plain) {
		t.Fatalf("fixture roster lacks the worker row:\n%s", raw)
	}
	if err := os.WriteFile(roster, []byte(strings.Replace(string(raw), plain, burst, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	soh562eRound(t, f.state, "soh562e-x", "worker", "20261217T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	soh562eRound(t, f.state, "soh562e-x", "reviewer", "20261217T100000", 2, "reviewer", soh562eReviewBody)
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker")
	if r.code != 0 || strings.Contains(r.stderr, "holds slice") || len(callsTo(r.calls, "pane", "close", "p-worker")) != 1 {
		t.Fatalf("plain release of a burst worker: status=%d stderr=%q calls=%#v", r.code, r.stderr, r.calls)
	}
}
