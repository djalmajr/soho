package opencodestate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// fakeOpenCode installs a fake `opencode` (the re-executed test binary) in
// dir and returns an env whose PATH holds only that dir, the given home as
// HOME, and the call-log reader anchored to it.
func fakeOpenCode(t *testing.T, rules []fakecli.Rule) (env platform.Env, home string, calls func(t *testing.T) []fakecli.Call) {
	t.Helper()
	dir := t.TempDir()
	home = filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "opencode.json")
	if _, err := fakecli.Install(t, dir, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	env = platform.Env{"PATH": dir, "HOME": home, "USERPROFILE": home, "SOHO_FAKECLI_CONFIG": dir}
	return env, home, func(t *testing.T) []fakecli.Call {
		t.Helper()
		got, err := fakecli.ReadCallsForConfig(config)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
}

// sessionListJSON builds the stdout of `opencode session list --format json`
// from (id, directory, created) triples.
func sessionListJSON(entries ...[3]any) string {
	type session struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Created   int64  `json:"created"`
		Updated   int64  `json:"updated"`
		ProjectID string `json:"projectId"`
		Directory string `json:"directory"`
	}
	out := make([]session, 0, len(entries))
	for _, e := range entries {
		out = append(out, session{ID: e[0].(string), Title: "t", Created: e[2].(int64), Updated: e[2].(int64), ProjectID: "prj", Directory: e[1].(string)})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestPaths(t *testing.T) {
	t.Run("XDG defaults under HOME", func(t *testing.T) {
		db, tabs := Paths(platform.Env{"HOME": "/h"})
		if db != filepath.Join("/h", ".local", "share", "opencode", "opencode.db") ||
			tabs != filepath.Join("/h", ".local", "state", "opencode", "latest", "tui", "tabs.json") {
			t.Fatalf("db=%q tabs=%q", db, tabs)
		}
	})
	t.Run("XDG overrides win", func(t *testing.T) {
		db, tabs := Paths(platform.Env{"HOME": "/h", "XDG_DATA_HOME": "/d", "XDG_STATE_HOME": "/s"})
		if db != filepath.Join("/d", "opencode", "opencode.db") || tabs != filepath.Join("/s", "opencode", "latest", "tui", "tabs.json") {
			t.Fatalf("db=%q tabs=%q", db, tabs)
		}
	})
	t.Run("no home yields empty paths", func(t *testing.T) {
		db, tabs := Paths(platform.Env{})
		if db != "" || tabs != "" {
			t.Fatalf("db=%q tabs=%q; want empty", db, tabs)
		}
	})
}

func TestFindWorkerSession(t *testing.T) {
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	oldNow := platform.Now
	platform.Now = func() time.Time { return now }
	t.Cleanup(func() { platform.Now = oldNow })
	in := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }

	t.Run("the single in-window session of the directory wins", func(t *testing.T) {
		env, _, calls := fakeOpenCode(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON(
				[3]any{"ses_old", cwd, in(-3 * time.Hour)},                                        // older than the worker: not its session
				[3]any{"ses_worker", cwd, in(-1 * time.Minute)},                                   // the only in-window session of the directory
				[3]any{"ses_later", cwd, in(2 * time.Hour)},                                       // created after the release: somebody else's
				[3]any{"ses_elsewhere", filepath.Join(cwd, "other"), in(-1 * time.Minute)},        // another directory, in the window
				[3]any{"ses_newer_elsewhere", filepath.Join(cwd, "other"), in(-30 * time.Second)}, // another directory, in the window, newer
				[3]any{"", cwd, in(-1 * time.Minute)},                                             // no id to delete
			),
		}})
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err != nil || !found || id != "ses_worker" {
			t.Fatalf("id=%q found=%t err=%v; want ses_worker", id, found, err)
		}
		listCalls := calls(t)
		if len(listCalls) != 1 || strings.Join(listCalls[0].Argv, " ") != "session list --format json --max-count 10000" || listCalls[0].Cwd != cwd {
			t.Fatalf("calls=%#v; want one listing run in the worker's directory", listCalls)
		}
	})

	t.Run("the only session before the window matches nothing", func(t *testing.T) {
		// The lower bound is what keeps an older human session of the same
		// directory from being selected when the worker opened none.
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv:   []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON([3]any{"ses_old", cwd, in(-3 * time.Hour)}),
		}})
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err != nil || found || id != "" {
			t.Fatalf("id=%q found=%t err=%v; want no match for a session older than the window", id, found, err)
		}
	})

	t.Run("two in-window sessions of the directory delete nothing and say the count", func(t *testing.T) {
		// Two workers may share one --cwd (spawn warns, it does not refuse),
		// and a human may open a session in the worker's worktree after
		// spawn: with more than one in-window candidate the pick cannot be
		// the worker's with certainty, so none is deleted and the error
		// names the count and the directory for the release's one warning.
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON(
				[3]any{"ses_a", cwd, in(-2 * time.Minute)},
				[3]any{"ses_b", cwd, in(-1 * time.Minute)},
			),
		}})
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err == nil || found || id != "" {
			t.Fatalf("id=%q found=%t err=%v; want no match and an error for two in-window candidates", id, found, err)
		}
		if !strings.Contains(err.Error(), "2") || !strings.Contains(err.Error(), cwd) {
			t.Fatalf("err=%v; want the message to name the count 2 and the directory %s", err, cwd)
		}
	})

	t.Run("three in-window sessions name the count", func(t *testing.T) {
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON(
				[3]any{"ses_a", cwd, in(-2 * time.Minute)},
				[3]any{"ses_b", cwd, in(-1 * time.Minute)},
				[3]any{"ses_c", cwd, in(-30 * time.Second)},
			),
		}})
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err == nil || found || id != "" {
			t.Fatalf("id=%q found=%t err=%v; want no match and an error for three in-window candidates", id, found, err)
		}
		if !strings.Contains(err.Error(), "3") {
			t.Fatalf("err=%v; want the message to name the count 3", err)
		}
	})

	t.Run("a directory alias matches the resolved listing", func(t *testing.T) {
		real, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(real, alias); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv:   []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON([3]any{"ses_w", real, in(-1 * time.Minute)}),
		}})
		id, found, err := FindWorkerSession(env, alias, now.Add(-30*time.Minute))
		if err != nil || !found || id != "ses_w" {
			t.Fatalf("id=%q found=%t err=%v; the roster's /var alias must match the resolved directory", id, found, err)
		}
	})

	t.Run("nothing matches without error", func(t *testing.T) {
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv:   []string{"session", "list", "--format", "json", "--max-count", "10000"},
			Stdout: sessionListJSON([3]any{"ses_x", "/elsewhere", in(-1 * time.Minute)}),
		}})
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err != nil || found || id != "" {
			t.Fatalf("id=%q found=%t err=%v; want no match", id, found, err)
		}
	})

	t.Run("a failing listing is an error", func(t *testing.T) {
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stderr: "database is locked", Code: 1,
		}})
		if _, _, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute)); err == nil {
			t.Fatal("want an error for a failing listing")
		}
	})

	t.Run("unparsable listing JSON is an error", func(t *testing.T) {
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{
			Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"}, Stdout: "not json",
		}})
		if _, _, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute)); err == nil {
			t.Fatal("want an error for unparsable JSON")
		}
	})

	t.Run("a missing opencode CLI is a silent skip", func(t *testing.T) {
		env := platform.Env{"PATH": t.TempDir(), "HOME": t.TempDir()}
		id, found, err := FindWorkerSession(env, cwd, now.Add(-30*time.Minute))
		if err != nil || found || id != "" {
			t.Fatalf("id=%q found=%t err=%v; want a silent skip", id, found, err)
		}
	})
}

func TestDeleteSession(t *testing.T) {
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the delete runs with the id in the worker directory", func(t *testing.T) {
		env, _, calls := fakeOpenCode(t, []fakecli.Rule{{Argv: []string{"session", "delete", "ses_w"}}})
		if err := DeleteSession(env, cwd, "ses_w"); err != nil {
			t.Fatal(err)
		}
		got := calls(t)
		if len(got) != 1 || strings.Join(got[0].Argv, " ") != "session delete ses_w" || got[0].Cwd != cwd {
			t.Fatalf("calls=%#v", got)
		}
	})
	t.Run("a failing delete is an error", func(t *testing.T) {
		env, _, _ := fakeOpenCode(t, []fakecli.Rule{{Argv: []string{"session", "delete", "ses_w"}, Code: 1, Stderr: "boom"}})
		if err := DeleteSession(env, cwd, "ses_w"); err == nil {
			t.Fatal("want an error")
		}
	})
	t.Run("a missing opencode CLI is ErrOpenCodeNotFound", func(t *testing.T) {
		env := platform.Env{"PATH": t.TempDir(), "HOME": t.TempDir()}
		if err := DeleteSession(env, cwd, "ses_w"); !errors.Is(err, ErrOpenCodeNotFound) {
			t.Fatalf("err=%v; want the not-found sentinel instead of a silent skip", err)
		}
	})
}

// tabsFixtureEnv builds an env whose XDG_STATE_HOME is a fresh dir and
// returns the tabs.json path inside it plus the env.
func tabsFixtureEnv(t *testing.T, content string) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	env := platform.Env{"HOME": filepath.Join(root, "home"), "USERPROFILE": filepath.Join(root, "home")}
	_, tabsPath := Paths(env)
	if err := os.MkdirAll(filepath.Dir(tabsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	mode := os.FileMode(0o600)
	if content != "" {
		if err := os.WriteFile(tabsPath, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(tabsPath, mode); err != nil {
			t.Fatal(err)
		}
	}
	return env, tabsPath
}

func TestRemoveTabs(t *testing.T) {
	const full = `{"cwd":{"/work/a":{"tabs":[{"sessionID":"ses_w","title":"mine"},{"sessionID":"ses_keep","title":"yours"}],"unread":{"ses_w":1,"ses_keep":1},"extra":{"keep":true}},"/work/b":{"tabs":[{"sessionID":"ses_w"}],"unread":{}}},"global":{"tabs":[{"sessionID":"ses_w"},{"sessionID":"ses_g"}],"unread":{"ses_w":1}},"unknownSection":[1,2]}`

	t.Run("only the session's entries are removed", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, full)
		changed, err := RemoveTabs(env, "ses_w")
		if err != nil || !changed {
			t.Fatalf("changed=%t err=%v", changed, err)
		}
		raw, err := os.ReadFile(tabsPath)
		if err != nil {
			t.Fatal(err)
		}
		var root map[string]json.RawMessage
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatalf("the rewrite is not valid JSON: %v (%s)", err, raw)
		}
		if _, has := root["unknownSection"]; !has {
			t.Fatal("an unrelated root section was dropped")
		}
		text := string(raw)
		if strings.Contains(text, "ses_w") {
			t.Fatalf("the session survived in %s", text)
		}
		for _, want := range []string{"ses_keep", "ses_g", `"/work/a"`, `"keep"`} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s missing from %s", want, text)
			}
		}
		// The directory whose tabs all left is removed with the entry; the
		// one that still holds a tab keeps it.
		var cwdSection map[string]json.RawMessage
		if err := json.Unmarshal(root["cwd"], &cwdSection); err != nil {
			t.Fatal(err)
		}
		if _, has := cwdSection["/work/b"]; has {
			t.Fatal("the emptied directory entry was kept")
		}
		if _, has := cwdSection["/work/a"]; !has {
			t.Fatal("the directory that still holds a tab was dropped")
		}
	})

	t.Run("the mode is kept and no temporary file is left", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, full)
		before, err := os.Lstat(tabsPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RemoveTabs(env, "ses_w"); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(tabsPath)
		if err != nil {
			t.Fatal(err)
		}
		// The original's observed mode is the bound, not a literal 0600:
		// Windows reports any writable file as 0666 (only the read-only bit
		// exists), and the rewrite carries whatever the platform showed.
		if info.Mode().Perm() != before.Mode().Perm() {
			t.Fatalf("mode=%v; want the original file's mode %v", info.Mode().Perm(), before.Mode().Perm())
		}
		entries, err := os.ReadDir(filepath.Dir(tabsPath))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "tabs.json" {
			t.Fatalf("the directory holds %v", entries)
		}
	})

	t.Run("no entry for the session changes nothing", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, full)
		before, err := os.ReadFile(tabsPath)
		if err != nil {
			t.Fatal(err)
		}
		changed, err := RemoveTabs(env, "ses_absent")
		if err != nil || changed {
			t.Fatalf("changed=%t err=%v", changed, err)
		}
		after, err := os.ReadFile(tabsPath)
		if err != nil || string(after) != string(before) {
			t.Fatalf("the file changed without a match: %v %s", err, after)
		}
	})

	t.Run("a missing file is not an error", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, "")
		changed, err := RemoveTabs(env, "ses_w")
		if err != nil || changed {
			t.Fatalf("changed=%t err=%v", changed, err)
		}
		if _, err := os.Lstat(tabsPath); !os.IsNotExist(err) {
			t.Fatalf("the file appeared: %v", err)
		}
	})

	t.Run("malformed JSON is reported and never rewritten", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, "{not json")
		if _, err := RemoveTabs(env, "ses_w"); err == nil {
			t.Fatal("want an error")
		}
		data, err := os.ReadFile(tabsPath)
		if err != nil || string(data) != "{not json" {
			t.Fatalf("the file was touched: %q %v", data, err)
		}
	})

	t.Run("a symlinked tabs file is refused", func(t *testing.T) {
		env, tabsPath := tabsFixtureEnv(t, "")
		target := filepath.Join(filepath.Dir(tabsPath), "elsewhere.json")
		if err := os.WriteFile(target, []byte(full), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, tabsPath); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := RemoveTabs(env, "ses_w"); err == nil {
			t.Fatal("want an error for a non-regular tabs file")
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != full {
			t.Fatalf("the symlink target was touched: %v", err)
		}
	})

	t.Run("an empty session id is refused", func(t *testing.T) {
		env, _ := tabsFixtureEnv(t, full)
		if _, err := RemoveTabs(env, ""); err == nil {
			t.Fatal("want an error")
		}
	})

	t.Run("no home path is a silent no-op", func(t *testing.T) {
		changed, err := RemoveTabs(platform.Env{}, "ses_w")
		if err != nil || changed {
			t.Fatalf("changed=%t err=%v", changed, err)
		}
	})
}

func TestSessionRecord(t *testing.T) {
	t.Run("the path is one file per agent under the state dir", func(t *testing.T) {
		if got, want := SessionRecordPath("/state", "impl"), filepath.Join("/state", "opencode-session-impl"); got != want {
			t.Fatalf("path=%q want %q", got, want)
		}
		if got := SessionRecordPath("", "impl"); got != "" {
			t.Fatalf("path=%q; want empty without a state dir", got)
		}
		if got := SessionRecordPath("/state", ""); got != "" {
			t.Fatalf("path=%q; want empty without an agent", got)
		}
		for _, name := range []string{"Impl", "9impl", "impl!", "a/b", "impl.name", strings.Repeat("a", 33)} {
			if got := SessionRecordPath("/state", name); got != "" {
				t.Fatalf("path=%q for agent %q; want empty outside the spawn name pattern", got, name)
			}
		}
		if got := SessionRecordPath("/state", "impl-2_x"); got == "" {
			t.Fatal("a name the spawn pattern accepts must have a record path")
		}
	})

	t.Run("a recorded id reads back with its start stamp", func(t *testing.T) {
		sd := t.TempDir()
		if err := RecordSession(sd, "impl", "20261206T120505", "ses_abc"); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(SessionRecordPath(sd, "impl"))
		if err != nil || string(raw) != "20261206T120505\tses_abc\n" {
			t.Fatalf("record=%q err=%v; want the start stamp, a tab and the id", raw, err)
		}
		record, found, err := ReadSessionRecord(sd, "impl")
		if err != nil || !found || record != (SessionRecord{Started: "20261206T120505", ID: "ses_abc"}) {
			t.Fatalf("record=%+v found=%t err=%v", record, found, err)
		}
	})

	t.Run("recording again replaces the earlier record", func(t *testing.T) {
		sd := t.TempDir()
		if err := RecordSession(sd, "impl", "20261206T100000", "ses_old"); err != nil {
			t.Fatal(err)
		}
		if err := RecordSession(sd, "impl", "20261206T120505", "ses_new"); err != nil {
			t.Fatal(err)
		}
		if record, found, _ := ReadSessionRecord(sd, "impl"); !found || record.ID != "ses_new" || record.Started != "20261206T120505" {
			t.Fatalf("record=%+v found=%t; want the newest id and its generation", record, found)
		}
	})

	t.Run("a missing record is not an error", func(t *testing.T) {
		record, found, err := ReadSessionRecord(t.TempDir(), "impl")
		if err != nil || found || record.ID != "" {
			t.Fatalf("record=%+v found=%t err=%v; want no record and no error", record, found, err)
		}
	})

	t.Run("an empty record counts as none", func(t *testing.T) {
		sd := t.TempDir()
		if err := os.WriteFile(SessionRecordPath(sd, "impl"), []byte(" \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if record, found, err := ReadSessionRecord(sd, "impl"); err != nil || found || record.ID != "" {
			t.Fatalf("record=%+v found=%t err=%v; want an empty record to count as none", record, found, err)
		}
	})

	t.Run("an older one-column record is ignored", func(t *testing.T) {
		sd := t.TempDir()
		if err := os.WriteFile(SessionRecordPath(sd, "impl"), []byte("ses_abc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if record, found, err := ReadSessionRecord(sd, "impl"); err != nil || found || record.ID != "" {
			t.Fatalf("record=%+v found=%t err=%v; want the old format ignored", record, found, err)
		}
	})

	t.Run("an id outside the opencode form is ignored", func(t *testing.T) {
		sd := t.TempDir()
		if err := os.WriteFile(SessionRecordPath(sd, "impl"), []byte("20261206T120505\tses_bad!\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if record, found, err := ReadSessionRecord(sd, "impl"); err != nil || found || record.ID != "" {
			t.Fatalf("record=%+v found=%t err=%v; want the foreign id ignored", record, found, err)
		}
	})

	t.Run("a record larger than 4 KiB is ignored", func(t *testing.T) {
		sd := t.TempDir()
		// A valid record pushed past the read limit by leading spaces:
		// without the limit TrimSpace would still parse it.
		content := strings.Repeat(" ", 5<<10) + "20261206T120505\tses_abc"
		if err := os.WriteFile(SessionRecordPath(sd, "impl"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if record, found, err := ReadSessionRecord(sd, "impl"); err != nil || found || record.ID != "" {
			t.Fatalf("record=%+v found=%t err=%v; want a record over 4 KiB ignored", record, found, err)
		}
	})

	t.Run("an empty start, state dir, agent or foreign id writes nothing", func(t *testing.T) {
		sd := t.TempDir()
		if err := RecordSession(sd, "impl", "", "ses_abc"); err == nil {
			t.Fatal("want an error for an empty start time")
		}
		if err := RecordSession(sd, "impl", "20261206T120505", ""); err == nil {
			t.Fatal("want an error for an empty id")
		}
		if err := RecordSession(sd, "impl", "20261206T120505", "ses_bad!"); err == nil {
			t.Fatal("want an error for an id outside the opencode form")
		}
		if err := RecordSession("", "impl", "20261206T120505", "ses_abc"); err == nil {
			t.Fatal("want an error without a state dir")
		}
		if err := RecordSession(sd, "", "20261206T120505", "ses_abc"); err == nil {
			t.Fatal("want an error without an agent")
		}
		entries, err := os.ReadDir(sd)
		if err != nil || len(entries) != 0 {
			t.Fatalf("entries=%v err=%v; want nothing written", entries, err)
		}
	})
}
