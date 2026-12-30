package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/opencodestate"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// opencodeDispatchFixture is the arrival fixture with one opencode worker in
// the fixture root, started five minutes ago, and the opencode state file the
// record gate reads. The dispatch PATH holds only the fake bin dir.
type opencodeDispatchFixture struct {
	f       *dispatchArrivalFixture
	started string
	config  string
}

func newOpenCodeDispatchFixture(t *testing.T) opencodeDispatchFixture {
	t.Helper()
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	started := time.Now().Add(-5 * time.Minute)
	startedStamp := core.NowStamp(started)
	row := strings.Join([]string{"worker", "w0test:p0a", "opencode", "implementer", "opencode", "0", f.root, startedStamp, "anthropic/claude-sonnet-4", "full", "implementer", "build"}, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The record gate reads the paths opencode keeps for this HOME: an
	// absent state file means the worker could not have opened a session.
	dbPath, _ := opencodestate.Paths(f.env)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	// No arrival observation: these cases prove the record written right
	// after an accepted send, not the herdr input region.
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	return opencodeDispatchFixture{f: f, started: startedStamp, config: filepath.Join(f.bin, "opencode.json")}
}

func (of opencodeDispatchFixture) installOpenCodeFake(t *testing.T, rules []fakecli.Rule) {
	t.Helper()
	if _, err := fakecli.Install(t, of.f.bin, "opencode", rules); err != nil {
		t.Fatal(err)
	}
}

func (of opencodeDispatchFixture) calls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCallsForConfig(of.config)
	if os.IsNotExist(err) {
		return []fakecli.Call{}
	}
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func (of opencodeDispatchFixture) stateDir() string {
	// The state directory is already the workspace dir under SOHO_DIR.
	return filepath.Join(of.f.state, "ws")
}

func (of opencodeDispatchFixture) recordPath() string {
	return opencodestate.SessionRecordPath(of.stateDir(), "worker")
}

// TestOpenCodeDispatchFixtureContainsXDGRoots simulates a host that exports the
// XDG roots (the SOH-661 incident): the fixture must still resolve opencode's
// database and tabs under its own folders and must never write the sentinel.
// Mutation captured: dropping the fixture's pins and CleanEnv's filter lets
// newOpenCodeDispatchFixture truncate the sentinel database.
func TestOpenCodeDispatchFixtureContainsXDGRoots(t *testing.T) {
	sentinelRoot := t.TempDir()
	sentinelDB := filepath.Join(sentinelRoot, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(sentinelDB), 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := []byte("sentinel database 29 bytes...")
	if len(sentinel) != 29 {
		t.Fatalf("sentinel is %d bytes; the brief fixes 29", len(sentinel))
	}
	if err := os.WriteFile(sentinelDB, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, sentinelRoot)
	}
	of := newOpenCodeDispatchFixture(t)
	dbPath, tabsPath := opencodestate.Paths(of.f.env)
	for _, path := range []string{dbPath, tabsPath} {
		// The state root is a folder of this test beside the fixture root,
		// so the bound is the folder that holds both, without the sentinel.
		folders := filepath.Dir(of.f.root)
		rel, err := filepath.Rel(folders, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("%q is outside the folders of the test %q: rel=%q err=%v", path, folders, rel, err)
		}
		if strings.HasPrefix(path, sentinelRoot+string(os.PathSeparator)) {
			t.Fatalf("%q is under the exported root %q", path, sentinelRoot)
		}
	}
	got, err := os.ReadFile(sentinelDB)
	if err != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("sentinel database changed: %d bytes, err=%v; want the original 29", len(got), err)
	}
}

func (of opencodeDispatchFixture) assertNoIdRecorded(t *testing.T, want string) {
	t.Helper()
	raw, err := os.ReadFile(of.recordPath())
	if want == "" {
		if !os.IsNotExist(err) {
			t.Fatalf("record=%q err=%v; want no recorded id", raw, err)
		}
		return
	}
	if err != nil || string(raw) != want {
		t.Fatalf("record=%q err=%v; want the earlier record %q kept", raw, err, want)
	}
}

func TestDispatchOpenCodeSessionRecorded(t *testing.T) {
	workerListing := func(t *testing.T, cwd string) []fakecli.Rule {
		return []fakecli.Rule{{
			Argv:   []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListStdout(t, [3]any{"ses_worker", cwd, time.Now().Add(-4 * time.Minute).UnixMilli()}),
		}}
	}

	t.Run("an accepted dispatch records the worker's session id", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		of.installOpenCodeFake(t, workerListing(t, of.f.root))
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		calls := of.calls(t)
		if len(calls) != 1 || strings.Join(calls[0].Argv, " ") != "session list --format json --max-count 10000" || calls[0].Cwd != of.f.root {
			t.Fatalf("calls=%#v; want one listing run in the worker directory", calls)
		}
		of.assertNoIdRecorded(t, of.started+"\tses_worker\n")
	})

	t.Run("an ambiguous lookup keeps the earlier record of this generation and stays silent", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		if err := opencodestate.RecordSession(of.stateDir(), "worker", of.started, "ses_recorded"); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListStdout(t,
				[3]any{"ses_a", of.f.root, now.Add(-4 * time.Minute).UnixMilli()},
				[3]any{"ses_b", of.f.root, now.Add(-3 * time.Minute).UnixMilli()},
			),
		}})
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q; the ambiguity must neither fail nor warn the dispatch", code, out, stderr)
		}
		of.assertNoIdRecorded(t, of.started+"\tses_recorded\n")
	})

	t.Run("a failed lookup keeps the earlier record of this generation and stays silent", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		if err := opencodestate.RecordSession(of.stateDir(), "worker", of.started, "ses_recorded"); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stderr: "database is locked", Code: 1,
		}})
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q; a failed lookup must neither fail nor warn the dispatch", code, out, stderr)
		}
		of.assertNoIdRecorded(t, of.started+"\tses_recorded\n")
	})

	t.Run("a missing session records nothing and stays silent", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stdout: "[]",
		}})
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		of.assertNoIdRecorded(t, "")
	})

	t.Run("an ambiguous lookup drops a record of another generation and stays silent", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		if err := opencodestate.RecordSession(of.stateDir(), "worker", core.NowStamp(time.Now().Add(-48*time.Hour)), "ses_sessionrecorded"); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListStdout(t,
				[3]any{"ses_a", of.f.root, now.Add(-4 * time.Minute).UnixMilli()},
				[3]any{"ses_b", of.f.root, now.Add(-3 * time.Minute).UnixMilli()},
			),
		}})
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q; the stale record must be dropped without a word", code, out, stderr)
		}
		of.assertNoIdRecorded(t, "")
	})

	t.Run("a lookup that finds nothing drops a record of another generation", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		if err := opencodestate.RecordSession(of.stateDir(), "worker", core.NowStamp(time.Now().Add(-48*time.Hour)), "ses_sessionrecorded"); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stdout: "[]",
		}})
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || stderr != "" {
			t.Fatalf("code=%d out=%q stderr=%q; the stale record must be dropped without a word", code, out, stderr)
		}
		of.assertNoIdRecorded(t, "")
	})

	t.Run("a failed record write warns once and does not fail the dispatch", func(t *testing.T) {
		of := newOpenCodeDispatchFixture(t)
		// A directory where the record file belongs makes the write fail.
		if err := os.MkdirAll(of.recordPath(), 0o700); err != nil {
			t.Fatal(err)
		}
		of.installOpenCodeFake(t, workerListing(t, of.f.root))
		code, out, stderr := of.f.run(t, "worker", of.f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) {
			t.Fatalf("code=%d out=%q stderr=%q; a failed record write must not fail the dispatch", code, out, stderr)
		}
		if !strings.Contains(stderr, "was not recorded") || stderrLines(stderr) != 1 {
			t.Fatalf("stderr=%q; want exactly one warning about the unrecorded id", stderr)
		}
		info, err := os.Stat(of.recordPath())
		if err != nil || !info.IsDir() {
			t.Fatalf("the record path changed: info=%v err=%v", info, err)
		}
	})
}
