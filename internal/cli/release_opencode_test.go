package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/opencodestate"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// opencodeReleaseFixture is a release fixture whose single worker is an
// opencode worker in the fixture cwd, started five minutes ago, with a
// report ready to close. The PATH holds only the fake bin dir and git: an
// opencode installed on the developer machine can never answer these calls.
// installOpenCodeFake then adds the fake CLI once the fixture cwd is known.
type opencodeReleaseFixture struct {
	f        *releaseFixture
	started  string
	tabsPath string
	calls    func(t *testing.T) []fakecli.Call
}

func newOpenCodeReleaseFixture(t *testing.T, writeTabs bool) opencodeReleaseFixture {
	t.Helper()
	f := newReleaseFixture(t, "idle", "")
	started := time.Now().Add(-5 * time.Minute)
	startedStamp := core.NowStamp(started)
	row := strings.Join([]string{"worker", "p-worker", "opencode", "implementer", "opencode", "1", f.cwd, startedStamp, "claude", "full", "implementer", "build"}, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addReleaseReport(t, f.state, "worker", false)
	of := opencodeReleaseFixture{f: f, started: startedStamp}
	_, of.tabsPath = opencodestate.Paths(f.env)
	if writeTabs {
		if err := os.MkdirAll(filepath.Dir(of.tabsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(of.tabsPath, []byte(opencodeTabsFixture(f.cwd)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	// git gets a directory of its own: its real directory (Homebrew) may
	// hold an opencode the fixture must never reach.
	gitBin := filepath.Dir(gitPath)
	if runtime.GOOS != "windows" {
		gitBin = t.TempDir()
		if err := os.Symlink(gitPath, filepath.Join(gitBin, "git")); err != nil {
			t.Fatal(err)
		}
	}
	f.env["PATH"] = f.fakeDir + string(os.PathListSeparator) + gitBin
	return of
}

func (of *opencodeReleaseFixture) installOpenCodeFake(t *testing.T, rules []fakecli.Rule) {
	t.Helper()
	config := filepath.Join(of.f.fakeDir, "opencode.json")
	if _, err := fakecli.Install(t, of.f.fakeDir, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	of.calls = func(t *testing.T) []fakecli.Call {
		t.Helper()
		calls, err := fakecli.ReadCallsForConfig(config)
		if os.IsNotExist(err) {
			return []fakecli.Call{}
		}
		if err != nil {
			t.Fatal(err)
		}
		return calls
	}
}

// opencodeTabsFixture is a tabs.json with the worker's session in the
// worker directory and in the global tabs, one unrelated session sharing
// both, another directory whose only tab also names the worker's session,
// and an unknown section that must be carried through untouched.
func opencodeTabsFixture(wdir string) string {
	return `{"cwd":{` + jsonKey(wdir) + `:{"tabs":[{"sessionID":"ses_worker","title":"mine"},{"sessionID":"ses_keep","title":"yours"}],"unread":{"ses_worker":1,"ses_keep":1}},"/other/dir":{"tabs":[{"sessionID":"ses_worker"}],"unread":{}}},"global":{"tabs":[{"sessionID":"ses_worker"},{"sessionID":"ses_g"}],"unread":{"ses_worker":1}},"unknown":[1]}`
}

func jsonKey(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func sessionListStdout(t *testing.T, entries ...[3]any) string {
	t.Helper()
	type session struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Created   int64  `json:"created"`
		Updated   int64  `json:"updated"`
		ProjectID string `json:"projectId"`
		Directory string `json:"directory"`
	}
	list := make([]session, 0, len(entries))
	for _, e := range entries {
		list = append(list, session{ID: e[0].(string), Title: "t", Created: e[2].(int64), Updated: e[2].(int64), ProjectID: "prj", Directory: e[1].(string)})
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// workerSessionRules answers the listing with the worker's session of the
// fixture cwd plus decoys that must never be deleted, and accepts the
// delete of exactly the worker's session.
func workerSessionRules(t *testing.T, wdir string) []fakecli.Rule {
	now := time.Now()
	return []fakecli.Rule{
		{Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stdout: sessionListStdout(t,
			[3]any{"ses_worker", wdir, now.Add(-4 * time.Minute).UnixMilli()},
			[3]any{"ses_old", wdir, now.Add(-3 * time.Hour).UnixMilli()},
			[3]any{"ses_later", wdir, now.Add(2 * time.Hour).UnixMilli()},
			[3]any{"ses_elsewhere", "/elsewhere", now.Add(-4 * time.Minute).UnixMilli()},
		)},
		{Argv: []string{"session", "delete", "ses_worker"}},
	}
}

func readTabsBytes(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertTabsFiltered(t *testing.T, tabsPath, wdir string) {
	t.Helper()
	raw := readTabsBytes(t, tabsPath)
	if strings.Contains(raw, "ses_worker") {
		t.Fatalf("the worker's session survived the tabs rewrite: %s", raw)
	}
	var root struct {
		Cwd map[string]struct {
			Tabs   []tabEntryJSON
			Unread map[string]any
		}
		Global struct {
			Tabs   []tabEntryJSON
			Unread map[string]any
		}
		Unknown []int `json:"unknown"`
	}
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		t.Fatalf("the rewritten tabs file is malformed: %v (%s)", err, raw)
	}
	entry := root.Cwd[wdir]
	if len(entry.Tabs) != 1 || entry.Tabs[0].SessionID != "ses_keep" {
		t.Fatalf("the worker directory lost an unrelated tab: %+v", entry.Tabs)
	}
	if _, unread := entry.Unread["ses_keep"]; !unread || len(entry.Unread) != 1 {
		t.Fatalf("the worker directory unread marks changed: %+v", entry.Unread)
	}
	if _, has := root.Cwd["/other/dir"]; has {
		t.Fatal("the directory whose only tab named the deleted session was kept")
	}
	if len(root.Global.Tabs) != 1 || root.Global.Tabs[0].SessionID != "ses_g" {
		t.Fatalf("global tabs: %+v", root.Global.Tabs)
	}
	if len(root.Global.Unread) != 0 {
		t.Fatalf("global unread: %+v", root.Global.Unread)
	}
	if len(root.Unknown) != 1 {
		t.Fatal("the unknown section was not carried through")
	}
}

type tabEntryJSON struct {
	SessionID string `json:"sessionID"`
}

func TestReleaseOpenCodeClose(t *testing.T) {
	t.Run("the session is deleted in the worker directory and its tabs go", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		calls := of.calls(t)
		if len(calls) != 2 {
			t.Fatalf("calls=%#v; want exactly the listing and the delete", calls)
		}
		if got := strings.Join(calls[0].Argv, " "); got != "session list --format json --max-count 10000" || calls[0].Cwd != of.f.cwd {
			t.Fatalf("listing call=%#v; want it run in the worker directory", calls[0])
		}
		if got := strings.Join(calls[1].Argv, " "); got != "session delete ses_worker" || calls[1].Cwd != of.f.cwd {
			t.Fatalf("delete call=%#v; want it run in the worker directory", calls[1])
		}
		assertTabsFiltered(t, of.tabsPath, of.f.cwd)
	})

	t.Run("a failing delete warns once and never fails the release", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		rules := workerSessionRules(t, of.f.cwd)
		rules[1] = fakecli.Rule{Argv: []string{"session", "delete", "ses_worker"}, Code: 1, Stderr: "session is locked"}
		of.installOpenCodeFake(t, rules)
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; the delete failure must not fail the release", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "ses_worker") || !strings.Contains(r.stderr, "was not deleted") {
			t.Fatalf("stderr=%q; want exactly one warning naming the session", r.stderr)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed after a failed delete: %s", got)
		}
	})

	t.Run("a missing opencode CLI is a silent skip", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q; want a silent success", r.code, r.stdout, r.stderr)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed without the CLI: %s", got)
		}
	})

	t.Run("no opencode state files means no CLI call at all", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, false)
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none without opencode state", calls)
		}
	})

	t.Run("a release that does not close never cleans opencode", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none while the terminal stays open", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed without a close: %s", got)
		}
	})

	t.Run("a worker of another kind is left to its own state", func(t *testing.T) {
		g := newReleaseFixture(t, "idle", "")
		// Reach the kind gate itself: the row must have a parseable start
		// time and an existing worker directory, so the refusal can come
		// only from the kind, never from an earlier bail-out.
		started := time.Now().Add(-5 * time.Minute)
		row := strings.Join([]string{"worker", "p-worker", "grok", "implementer", "xai", "1", g.cwd, core.NowStamp(started), "grok-4.7", "full", "implementer", "build"}, "\t")
		if err := os.WriteFile(filepath.Join(g.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		addReleaseReport(t, g.state, "worker", false)
		rules := workerSessionRules(t, g.cwd)
		config := filepath.Join(g.fakeDir, "opencode.json")
		if _, err := fakecli.Install(t, g.fakeDir, "opencode", rules); err != nil {
			t.Fatal(err)
		}
		_, tabsPath := opencodestate.Paths(g.env)
		if err := os.MkdirAll(filepath.Dir(tabsPath), 0o700); err != nil {
			t.Fatal(err)
		}
		before := opencodeTabsFixture(g.cwd)
		if err := os.WriteFile(tabsPath, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		gitPath, err := exec.LookPath("git")
		if err != nil {
			t.Skip("git is not available on PATH")
		}
		keepGitBin := filepath.Dir(gitPath)
		if runtime.GOOS != "windows" {
			keepGitBin = t.TempDir()
			if err := os.Symlink(gitPath, filepath.Join(keepGitBin, "git")); err != nil {
				t.Fatal(err)
			}
		}
		g.env["PATH"] = g.fakeDir + string(os.PathListSeparator) + keepGitBin
		r := g.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q; want a silent skip with the CLI and a fresh start time in place", r.code, r.stdout, r.stderr)
		}
		calls, err := fakecli.ReadCallsForConfig(config)
		if os.IsNotExist(err) {
			calls = nil
		} else if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 0 {
			t.Fatalf("calls=%#v; a grok worker must never touch opencode", calls)
		}
		if got := readTabsBytes(t, tabsPath); got != before {
			t.Fatalf("a grok worker rewrote the tabs: %s", got)
		}
	})

	t.Run("two in-window sessions delete nothing and warn once with the count", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		now := time.Now()
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListStdout(t,
				[3]any{"ses_a", of.f.cwd, now.Add(-4 * time.Minute).UnixMilli()},
				[3]any{"ses_b", of.f.cwd, now.Add(-3 * time.Minute).UnixMilli()},
			),
		}})
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; the ambiguity must not fail the release", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "none was deleted") || !strings.Contains(r.stderr, "2 sessions in "+of.f.cwd) {
			t.Fatalf("stderr=%q; want exactly one warning naming the count 2 and the directory", r.stderr)
		}
		if strings.Contains(r.stderr, "was not found") {
			t.Fatalf("stderr=%q; the ambiguity must use its own warning, not the lookup failure's", r.stderr)
		}
		if calls := of.calls(t); len(calls) != 1 {
			t.Fatalf("calls=%#v; want only the listing, no delete", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed on an ambiguous pick: %s", got)
		}
	})

	t.Run("a failing listing keeps the lookup-failure warning", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stderr: "database is locked", Code: 1,
		}})
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; a failing listing must not fail the release", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "was not found") || strings.Contains(r.stderr, "none was deleted") {
			t.Fatalf("stderr=%q; want exactly the lookup-failure warning", r.stderr)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed on a failed lookup: %s", got)
		}
	})

	t.Run("an unreadable roster start time warns and never calls the CLI", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		// Same worker as the base fixture, but the started column is the
		// placeholder older fixtures carry: the parse guard must answer
		// before any CLI runs.
		row := strings.Join([]string{"worker", "p-worker", "opencode", "implementer", "opencode", "1", of.f.cwd, "now", "claude", "full", "implementer", "build"}, "\t")
		if err := os.WriteFile(filepath.Join(of.f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "start time") {
			t.Fatalf("stderr=%q; want exactly the unreadable-start-time warning", r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none before the start time is readable", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed on an unreadable start time: %s", got)
		}
	})

	t.Run("a vanished worker directory warns and never calls the CLI", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		gone := filepath.Join(of.f.cwd, "removed-worktree")
		row := strings.Join([]string{"worker", "p-worker", "opencode", "implementer", "opencode", "1", gone, core.NowStamp(time.Now().Add(-5 * time.Minute)), "claude", "full", "implementer", "build"}, "\t")
		if err := os.WriteFile(filepath.Join(of.f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, gone) || !strings.Contains(r.stderr, "is gone") {
			t.Fatalf("stderr=%q; want exactly the vanished-directory warning naming %s", r.stderr, gone)
		}
		if !strings.Contains(r.stderr, "'opencode session list'") || !strings.Contains(r.stderr, "'opencode session delete <id>'") {
			t.Fatalf("stderr=%q; want the manual commands for a worker with no recorded id and no directory", r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none for a directory that is gone", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed on a vanished directory: %s", got)
		}
	})

	t.Run("a worker row without a directory never calls the CLI", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		row := strings.Join([]string{"worker", "p-worker", "opencode", "implementer", "opencode", "1", "", core.NowStamp(time.Now().Add(-5 * time.Minute)), "claude", "full", "implementer", "build"}, "\t")
		if err := os.WriteFile(filepath.Join(of.f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q; want silence without a directory to clean", r.code, r.stdout, r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none without a directory", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed without a directory: %s", got)
		}
	})
}

// TestReleaseOpenCodeRecordedSession covers SOH-619: the dispatch records
// the worker's session id under the worker's start stamp, so release --close
// still deletes the session and its tabs after the worker's worktree is
// gone, and a record of another generation is never used.
func TestReleaseOpenCodeRecordedSession(t *testing.T) {
	vanishedRow := func(cwd string) string {
		return strings.Join([]string{"worker", "p-worker", "opencode", "implementer", "opencode", "1", cwd, core.NowStamp(time.Now().Add(-5 * time.Minute)), "claude", "full", "implementer", "build"}, "\t")
	}

	t.Run("a recorded id deletes the session with the worktree gone and drops the record", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		gone := filepath.Join(of.f.cwd, "removed-worktree")
		if err := os.WriteFile(filepath.Join(of.f.state, "agents.tsv"), []byte("# header\n"+vanishedRow(gone)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
			t.Fatal(err)
		}
		// Only the delete is allowed: a recorded id needs no listing, which
		// could not run in the gone directory anyway.
		of.installOpenCodeFake(t, []fakecli.Rule{{Argv: []string{"session", "delete", "ses_worker"}}})
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		calls := of.calls(t)
		if len(calls) != 1 || strings.Join(calls[0].Argv, " ") != "session delete ses_worker" || calls[0].Cwd != of.f.state {
			t.Fatalf("calls=%#v; want the delete run in the state dir after the worktree removal", calls)
		}
		assertTabsFiltered(t, of.tabsPath, of.f.cwd)
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the recorded id survived the release: err=%v", err)
		}
	})

	t.Run("a recorded id with the directory present deletes it there and drops the record", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, []fakecli.Rule{{Argv: []string{"session", "delete", "ses_worker"}}})
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		calls := of.calls(t)
		if len(calls) != 1 || strings.Join(calls[0].Argv, " ") != "session delete ses_worker" || calls[0].Cwd != of.f.cwd {
			t.Fatalf("calls=%#v; want the delete run in the worker directory", calls)
		}
		assertTabsFiltered(t, of.tabsPath, of.f.cwd)
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the recorded id survived the release: err=%v", err)
		}
	})

	t.Run("a record of an earlier generation deletes nothing and is dropped", func(t *testing.T) {
		// The name was released without --close and reused: the record still
		// names the earlier worker's session, which this release must not
		// touch. The worktree is gone, so the fallback warns and calls nothing.
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		gone := filepath.Join(of.f.cwd, "removed-worktree")
		if err := os.WriteFile(filepath.Join(of.f.state, "agents.tsv"), []byte("# header\n"+vanishedRow(gone)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		older := core.NowStamp(time.Now().Add(-48 * time.Hour))
		if err := opencodestate.RecordSession(of.f.state, "worker", older, "ses_worker"); err != nil {
			t.Fatal(err)
		}
		// A delete rule is installed so an id-based delete would be recorded
		// and failed on, never silently accepted.
		of.installOpenCodeFake(t, []fakecli.Rule{{Argv: []string{"session", "delete", "ses_worker"}}})
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; a stale record must not fail the release", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "is gone") {
			t.Fatalf("stderr=%q; want the fallback's vanished-directory warning, never the id's delete", r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want no delete through a record of another generation", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed for a record of another generation: %s", got)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the stale record survived the release: err=%v", err)
		}
	})

	t.Run("a release without --close drops the record without touching opencode", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
		if calls := of.calls(t); len(calls) != 0 {
			t.Fatalf("calls=%#v; want none while the terminal stays open", calls)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs changed without a close: %s", got)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the record survived a release without --close: err=%v", err)
		}
		if strings.Contains(r.stderr, "opencode") {
			t.Fatalf("stderr=%q; a release without --close must report nothing about opencode", r.stderr)
		}
	})

	t.Run("a recorded id with no opencode on PATH keeps the tabs and warns once", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		before := readTabsBytes(t, of.tabsPath)
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
			t.Fatal(err)
		}
		// No fake CLI is installed: opencode is not on this PATH.
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; a missing binary must not fail the release", r.code, r.stdout, r.stderr)
		}
		if stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "ses_worker") || !strings.Contains(r.stderr, "opencode is not on PATH") || !strings.Contains(r.stderr, "tab entries were kept") {
			t.Fatalf("stderr=%q; want exactly one warning naming the id, the missing binary and the kept tabs", r.stderr)
		}
		if got := readTabsBytes(t, of.tabsPath); got != before {
			t.Fatalf("the tabs of a session that was not deleted were removed: %s", got)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the record of a released worker survived: err=%v", err)
		}
	})

	t.Run("an older one-column record falls back to the lookup and is dropped", func(t *testing.T) {
		of := newOpenCodeReleaseFixture(t, true)
		record := opencodestate.SessionRecordPath(of.f.state, "worker")
		if err := os.WriteFile(record, []byte("ses_worker\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerSessionRules(t, of.f.cwd))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q; an old-format record must be ignored, not warned about", r.code, r.stdout, r.stderr)
		}
		calls := of.calls(t)
		if len(calls) != 2 || strings.Join(calls[1].Argv, " ") != "session delete ses_worker" {
			t.Fatalf("calls=%#v; want the window lookup and its delete", calls)
		}
		assertTabsFiltered(t, of.tabsPath, of.f.cwd)
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("the old-format record survived the release: err=%v", err)
		}
	})
}
