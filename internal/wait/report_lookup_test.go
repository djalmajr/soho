package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-538: a worker that wrote its report under a different name in the
// dispatched report's own directory left wait at settled-no-report while the
// answer sat one directory entry away. The lookup accepts a renamed report
// only inside the expected report's own directory, only written after the
// dispatch (the pointer's own mtime is the cutoff), and only when exactly
// one candidate exists; the expected file always wins and the pointer is
// never rewritten.

type renameLookupFixture struct {
	sd       string
	dir      string
	agent    string
	expected string
	pointer  string
}

// newRenameLookupFixture lays out the state dir the way dispatch leaves it:
// the pointer names <sd>/reports/<agent>-dispatched.md, the reports dir may
// hold more files, and the pointer's mtime stands for the dispatch instant.
// The dispatched file itself is created only when createExpected is true.
func newRenameLookupFixture(t *testing.T, createExpected bool) *renameLookupFixture {
	t.Helper()
	sd := t.TempDir()
	f := &renameLookupFixture{sd: sd, dir: filepath.Join(sd, "reports"), agent: "worker"}
	f.expected = filepath.Join(f.dir, "worker-dispatched.md")
	f.pointer = filepath.Join(sd, "last-report-worker")
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.pointer, []byte(f.expected+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if createExpected {
		if err := os.WriteFile(f.expected, []byte("# report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// writeReport puts one file in the reports dir with an mtime of the caller's
// choice relative to the pointer (the dispatch instant).
func (f *renameLookupFixture) writeReport(t *testing.T, name string, after time.Duration) string {
	t.Helper()
	path := filepath.Join(f.dir, name)
	if err := os.WriteFile(path, []byte("# written under another name\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := f.pointerMtime(t).Add(after)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *renameLookupFixture) pointerMtime(t *testing.T) time.Time {
	t.Helper()
	info, err := os.Stat(f.pointer)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

// TestResolveRenamedReportAcceptsSingleCandidate: the dispatched report is
// absent and exactly one candidate — the worker's own prefix, .md, written
// after the dispatch — stands in the reports dir: wait takes it and warns
// naming both paths.
func TestResolveRenamedReportAcceptsSingleCandidate(t *testing.T) {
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

// TestResolveRenamedReportWarnsOncePerPair: the warning is once per state
// dir, agent and path pair; the resolution itself keeps working on every
// later pass, and a different expected path warns on its own again.
func TestResolveRenamedReportWarnsOncePerPair(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	found := f.writeReport(t, "worker-20261211T133458.md", time.Second)
	_, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if warn == "" {
		t.Fatal("the first pass produced no warning")
	}
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != found || warn != "" {
		t.Fatalf("second pass = (%q, %q), want the found report without a second warning", report, warn)
	}
	other := filepath.Join(f.dir, "worker-second-dispatch.md")
	if err := os.WriteFile(f.pointer, []byte(other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, warn = resolveRenamedReport(f.sd, f.agent, other, platform.Env{})
	if warn == "" {
		t.Fatal("a new dispatch warns again")
	}
}

// TestResolveRenamedReportRefusesTwoCandidates: two candidates written
// after the dispatch make the choice a guess: wait keeps the dispatched
// path, warns once, and names neither candidate as accepted.
func TestResolveRenamedReportRefusesTwoCandidates(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	first := f.writeReport(t, "worker-20261211T133458.md", time.Second)
	second := f.writeReport(t, "worker-20261211T133459.md", 2*time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected {
		t.Fatalf("report=%q, want the dispatched path kept while %q and %q compete", report, first, second)
	}
	if warn == "" || !strings.Contains(warn, f.expected) {
		t.Fatalf("warning %q, want one naming the dispatched path", warn)
	}
	if _, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{}); warn != "" {
		t.Fatal("the ambiguous case warned twice")
	}
}

// TestResolveRenamedReportExpectedAlwaysWins: a dispatched report that
// exists and is nonempty is never displaced, no matter how many fresh
// candidates sit beside it; no warning is produced.
func TestResolveRenamedReportExpectedAlwaysWins(t *testing.T) {
	f := newRenameLookupFixture(t, true)
	f.writeReport(t, "worker-20261211T133458.md", time.Second)
	f.writeReport(t, "worker-20261211T133459.md", 2*time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected {
		t.Fatalf("report=%q, want the expected report untouched", report)
	}
	if warn != "" {
		t.Fatalf("warning %q, want none while the dispatched report stands", warn)
	}
}

// TestResolveRenamedReportCutoffIsStrict: a candidate whose mtime is not
// strictly newer than the pointer (written before the dispatch, or on the
// same second) proves nothing about this dispatch and is never chosen.
func TestResolveRenamedReportCutoffIsStrict(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	f.writeReport(t, "worker-20261211T133458.md", -time.Hour)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected || warn != "" {
		t.Fatalf("a report written before the dispatch was taken: (%q, %q)", report, warn)
	}
	f2 := newRenameLookupFixture(t, false)
	f2.writeReport(t, "worker-20261211T133458.md", 0)
	if report, _ := resolveRenamedReport(f2.sd, f2.agent, f2.expected, platform.Env{}); report != f2.expected {
		t.Fatalf("a candidate on the dispatch instant was taken: %q", report)
	}
}

// TestResolveRenamedReportOnlyTheWorkersOwnFiles: another worker's report,
// a non-markdown file, an empty file and a planted directory all stay out of
// the candidate set; with no candidate left the dispatched path stands.
func TestResolveRenamedReportOnlyTheWorkersOwnFiles(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	for _, name := range []string{"reviewer-answer.md", "worker-notes.txt", "worker-20261211T133501.md", "worker-20261211T133502.md"} {
		path := filepath.Join(f.dir, name)
		var err error
		switch name {
		case "worker-20261211T133502.md":
			err = os.Mkdir(path, 0o700)
		case "worker-20261211T133501.md":
			err = os.WriteFile(path, nil, 0o600)
		default:
			err = os.WriteFile(path, []byte("x\n"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		at := f.pointerMtime(t).Add(time.Second)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(f.dir, "worker-20261211T133502.md"), f.pointerMtime(t).Add(time.Second), f.pointerMtime(t).Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected || warn != "" {
		t.Fatalf("foreign files became a candidate: (%q, %q)", report, warn)
	}
}

// TestResolveRenamedReportLookupSkipsSymlinks is SOH-555 (E1): a live
// symlink and a broken symlink planted in the reports folder are both
// skipped by a non-nested lookup, and the real report file beside them is
// the one found. With only the links present, the dispatched path stands.
func TestResolveRenamedReportLookupSkipsSymlinks(t *testing.T) {
	plantLinks := func(t *testing.T, f *renameLookupFixture) {
		t.Helper()
		// The live link's target stands outside the reports folder with
		// content and a post-dispatch mtime: following it would qualify.
		target := filepath.Join(f.sd, "outside-target.md")
		if err := os.WriteFile(target, []byte("# planted target\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := f.pointerMtime(t).Add(time.Second)
		if err := os.Chtimes(target, at, at); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(f.dir, "worker-20261211T133458.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.sd, "no-such-target.md"), filepath.Join(f.dir, "worker-20261211T133459.md")); err != nil {
			t.Fatal(err)
		}
	}
	f := newRenameLookupFixture(t, false)
	plantLinks(t, f)
	found := f.writeReport(t, "worker-20261211T133502.md", 3*time.Second)
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != found {
		t.Fatalf("report=%q, want the real file %q: the planted links must be skipped, not followed or counted ambiguous", report, found)
	}
	if !strings.Contains(warn, found) || !strings.Contains(warn, f.expected) {
		t.Fatalf("warning %q names neither the dispatched nor the found path", warn)
	}
	f2 := newRenameLookupFixture(t, false)
	plantLinks(t, f2)
	report, warn = resolveRenamedReport(f2.sd, f2.agent, f2.expected, platform.Env{})
	if report != f2.expected || warn != "" {
		t.Fatalf("only planted links present: (%q, %q), want the dispatched path kept silently", report, warn)
	}
}

// TestResolveRenamedReportNeedsTheDispatchPointer: without the pointer's
// mtime there is no proof a candidate postdates the dispatch: the lookup
// keeps the path and stays silent. An empty report path is left alone.
func TestResolveRenamedReportNeedsTheDispatchPointer(t *testing.T) {
	f := newRenameLookupFixture(t, false)
	f.writeReport(t, "worker-20261211T133458.md", time.Second)
	if err := os.Remove(f.pointer); err != nil {
		t.Fatal(err)
	}
	report, warn := resolveRenamedReport(f.sd, f.agent, f.expected, platform.Env{})
	if report != f.expected || warn != "" {
		t.Fatalf("a candidate was accepted without the dispatch pointer: (%q, %q)", report, warn)
	}
	if report, warn := resolveRenamedReport(f.sd, f.agent, "", platform.Env{}); report != "" || warn != "" {
		t.Fatalf("an empty report path changed: (%q, %q)", report, warn)
	}
}

// TestRenamedReportWaitEndToEnd runs the real wait loop: the answer the
// worker wrote under its own name is what the wait observes — done, exit
// 0, the renamed report in the JSON — and the substitution is warned
// exactly once, naming both paths.
func TestRenamedReportWaitEndToEnd(t *testing.T) {
	f := newBackgroundFixture(t, backgroundShellScreen, nil)
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "0"}
	f.env["HERDR_WORKSPACE_ID"] = "ws"
	reportDir := filepath.Join(f.sd, "reports")
	if err := os.MkdirAll(reportDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dispatched := filepath.Join(reportDir, "worker-20261130T143422.md")
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(dispatched+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := filepath.Join(reportDir, "worker-20261211T133458.md")
	if err := os.WriteFile(found, []byte("# Report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The rule is strictly after the dispatch pointer; two writes in a row
	// can share one mtime tick (seen on Linux CI), so the answer is dated
	// explicitly after the pointer.
	pointerInfo, err := os.Stat(filepath.Join(f.sd, "last-report-worker"))
	if err != nil {
		t.Fatal(err)
	}
	later := pointerInfo.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(found, later, later); err != nil {
		t.Fatal(err)
	}
	code, out := f.waitForRun(t, 20000)
	if code != 0 || !strings.Contains(out, `"status":"done"`) || strings.Contains(out, "settled-no-report") {
		t.Fatalf("code=%d out=%q, want done / exit 0 on the renamed report", code, out)
	}
	if !strings.Contains(out, filepath.Base(found)) || strings.Contains(out, filepath.Base(dispatched)) {
		t.Fatalf("wait JSON = %q, want the renamed report as the observed report", out)
	}
	warned := f.stderr.String()
	if n := strings.Count(warned, "instead of the dispatched"); n != 1 {
		t.Fatalf("the substitution warned %d times, want exactly once: %q", n, warned)
	}
	if !strings.Contains(warned, dispatched) || !strings.Contains(warned, found) {
		t.Fatalf("stderr=%q, want the warning to name both report paths", warned)
	}
}
