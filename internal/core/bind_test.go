package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

const bindTestSession = "0a1b2c3d-1111-4222-8333-444455556666"

func bindTestRecord() BindRecord {
	return BindRecord{SessionID: bindTestSession, Terminal: "tshow", TerminalCreatedMS: 1000}
}

func TestBindWriteReadRoundTripModes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := WriteBind(root, bindTestRecord()); err != nil {
		t.Fatal(err)
	}
	got, found, err := ReadBind(root, bindTestSession)
	if err != nil || !found || got.Terminal != "tshow" || got.TerminalCreatedMS != 1000 || got.Version != 1 || got.BoundMS <= 0 {
		t.Fatalf("read: %+v found=%v err=%v", got, found, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	file, _ := os.Stat(BindPath(root, bindTestSession))
	dir, _ := os.Stat(BindsDir(root))
	if file.Mode().Perm() != 0o600 {
		t.Fatalf("binding file mode %v, want 0600", file.Mode().Perm())
	}
	if dir.Mode().Perm() != 0o700 {
		t.Fatalf("binding directory mode %v, want 0700", dir.Mode().Perm())
	}
}

func TestBindWriteIsAtomic(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if err := WriteBind(root, bindTestRecord()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(BindPath(root, bindTestSession))
	if err != nil {
		t.Fatal(err)
	}
	// The rename is the only step that changes the final name: when it
	// fails, the earlier binding is intact and no temporary file is left.
	renameBind = func(string, string) error { return errors.New("rename refused") }
	defer func() { renameBind = os.Rename }()
	next := bindTestRecord()
	next.Terminal, next.TerminalCreatedMS = "tother", 2000
	if err := WriteBind(root, next); err == nil {
		t.Fatal("expected the rename failure")
	}
	after, _ := os.ReadFile(BindPath(root, bindTestSession))
	if string(after) != string(before) {
		t.Fatalf("the binding changed without the rename: %q -> %q", before, after)
	}
	entries, _ := os.ReadDir(BindsDir(root))
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}

func TestBindWriteRefusesInvalidRecords(t *testing.T) {
	for name, mutate := range map[string]func(*BindRecord){
		"session-traversal": func(r *BindRecord) { r.SessionID = "../x" },
		"session-upper":     func(r *BindRecord) { r.SessionID = strings.ToUpper(r.SessionID) },
		"terminal-hostile":  func(r *BindRecord) { r.Terminal = "t1; rm" },
		"terminal-empty":    func(r *BindRecord) { r.Terminal = "" },
		"no-created":        func(r *BindRecord) { r.TerminalCreatedMS = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			rec := bindTestRecord()
			mutate(&rec)
			if err := WriteBind(root, rec); err == nil {
				t.Fatal("expected a refusal")
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("a refused record created state: %v", err)
			}
		})
	}
}

func TestBindReadRefusesUnsafeEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	root := filepath.Join(t.TempDir(), "state")
	if err := WriteBind(root, bindTestRecord()); err != nil {
		t.Fatal(err)
	}
	file := BindPath(root, bindTestSession)
	good, _ := os.ReadFile(file)
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, file); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadBind(root, bindTestSession); err == nil || found {
		t.Fatalf("a link was followed: found=%v err=%v", found, err)
	}
	if err := WriteBind(root, bindTestRecord()); err == nil {
		t.Fatal("a link at the binding file was overwritten")
	}
	if raw, _ := os.ReadFile(target); string(raw) != string(good) {
		t.Fatalf("link target changed: %q", raw)
	}
	if _, _, err := ReadBind(root, "../x"); err == nil {
		t.Fatal("a session that is not a UUID was read")
	}
}

// A valid JSON document ends the file: after the binding object only
// whitespace may follow. Text or a second object after it is corruption, and
// the binding is absent like any other unreadable file.
func TestBindReadRejectsTrailingContent(t *testing.T) {
	for name, tail := range map[string]string{
		"garbage":       "garbage",
		"text":          " more text",
		"second-object": `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "state")
			if err := WriteBind(root, bindTestRecord()); err != nil {
				t.Fatal(err)
			}
			file := BindPath(root, bindTestSession)
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, append(append([]byte{}, raw...), []byte(tail)...), 0o600); err != nil {
				t.Fatal(err)
			}
			if rec, found, err := ReadBind(root, bindTestSession); err == nil || found {
				t.Fatalf("trailing %q was accepted: %+v found=%v err=%v", tail, rec, found, err)
			}
			var reported bool
			for _, entry := range ListBinds(root) {
				if entry.Session == bindTestSession {
					reported = entry.Err != nil
				}
			}
			if !reported {
				t.Fatalf("ListBinds did not report the trailing %q", tail)
			}
		})
	}
	// Whitespace after the object stays accepted: it is what WriteBind
	// itself leaves behind the record.
	root := filepath.Join(t.TempDir(), "state")
	if err := WriteBind(root, bindTestRecord()); err != nil {
		t.Fatal(err)
	}
	file := BindPath(root, bindTestSession)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, append(append([]byte{}, raw...), []byte(" \t\r\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, found, err := ReadBind(root, bindTestSession)
	if err != nil || !found || rec.Terminal != "tshow" {
		t.Fatalf("trailing whitespace: %+v found=%v err=%v", rec, found, err)
	}
}

func TestBindListReportsEachFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	if got := ListBinds(root); got != nil {
		t.Fatalf("no directory, no entries: %v", got)
	}
	if err := WriteBind(root, bindTestRecord()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(BindsDir(root), "not-a-uuid.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := "0a1b2c3d-7777-4888-8999-aaaabbbbcccc"
	if err := os.WriteFile(filepath.Join(BindsDir(root), bad+".json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries := ListBinds(root)
	if len(entries) != 3 {
		t.Fatalf("entries: %+v", entries)
	}
	byName := map[string]BindEntry{}
	for _, entry := range entries {
		byName[entry.Session] = entry
	}
	if byName[bindTestSession].Err != nil || byName[bindTestSession].Record.Terminal != "tshow" {
		t.Fatalf("good entry: %+v", byName[bindTestSession])
	}
	if byName[bad].Err == nil || byName["not-a-uuid"].Err == nil {
		t.Fatalf("bad entries: %+v", byName)
	}
}

func TestBackgroundJobDetectionIsTheOwnEnvironment(t *testing.T) {
	for value, want := range map[string]bool{"": false, "/some/job": true} {
		env := platform.Env{"CLAUDE_JOB_DIR": value}
		if got := BackgroundJob(env); got != want {
			t.Fatalf("CLAUDE_JOB_DIR=%q: %v want %v", value, got, want)
		}
	}
	if BackgroundJob(platform.Env{"CLAUDE_CODE_SESSION_ID": bindTestSession}) {
		t.Fatal("a session id alone is a foreground session")
	}
}

func TestBackgroundJobLineTexts(t *testing.T) {
	refuse := BackgroundJobLine("spawn", "t13ss", true)
	want := "spawn: this process is a Claude Code background job; HC_TERMINAL_ID='t13ss' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session; nothing was changed"
	if refuse != want {
		t.Fatalf("refuse: %q", refuse)
	}
	if warn := BackgroundJobLine("spawn", "t13ss", false); warn != strings.Replace(want, "nothing was changed", "continuing because caller_check=warn", 1) {
		t.Fatalf("warn: %q", warn)
	}
	if hostile := BackgroundJobLine("spawn", "a\nb", true); strings.Contains(hostile, "\n") {
		t.Fatalf("a control character reached the line: %q", hostile)
	}
}
