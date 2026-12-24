package wait

// SOH-979: the absolute-path rule that the brief and report readers share,
// proved for Windows on every host through startup.CurrentPlatform.

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

var soh979Paths = []struct {
	name, path   string
	win32, posix bool
}{
	{"drive_backslash", `D:\a\b.md`, true, false},
	{"drive_slash", `D:/a/b.md`, true, false},
	{"share", `\\server\share\b.md`, true, false},
	{"rooted_slash", `/a/b.md`, false, true},
	{"rooted_backslash", `\a\b.md`, false, false},
	{"drive_relative", `D:b.md`, false, false},
	{"relative", `a/b.md`, false, false},
	{"empty", ``, false, false},
}

func TestSoh979SettlePathReaders(t *testing.T) {
	readers := []struct {
		name string
		read func(path string) string
	}{
		{"Review", func(p string) string { return DeclaredReview("Review: " + p + "\n") }},
		{"Review_quoted", func(p string) string { return DeclaredReview("Review: `" + p + "`\n") }},
		{"Previous", func(p string) string { return DeclaredPrevious("Previous: " + p + "\n") }},
		{"Previous_quoted", func(p string) string { return DeclaredPrevious("Previous: `" + p + "`\n") }},
		{"Worktree", func(p string) string {
			tree, _ := verifyDeclaredWorktree("Worktree: " + p + "\n")
			return tree
		}},
	}
	for _, goos := range []string{"win32", "darwin", "linux"} {
		for _, reader := range readers {
			for _, tc := range soh979Paths {
				t.Run(goos+"/"+reader.name+"/"+tc.name, func(t *testing.T) {
					setWaitPlatform(t, goos)
					want := ""
					if (goos == "win32" && tc.win32) || (goos != "win32" && tc.posix) {
						want = tc.path
					}
					if got := reader.read(tc.path); got != want {
						t.Fatalf("%s line with %q on %s = %q, want %q", reader.name, tc.path, goos, got, want)
					}
				})
			}
		}
	}
}

// TestSoh979DeclaredPathAbsMatchesTheHost holds the shared rule against the
// standard library on the host's own platform: on a Windows run this is the
// proof that the rule and filepath.IsAbs agree there.
func TestSoh979DeclaredPathAbsMatchesTheHost(t *testing.T) {
	setWaitPlatform(t, platform.Current())
	paths := []string{t.TempDir(), `\\?\C:\a`, `C:`, `C:\`, `/`, `\`, `.`, `~/a`}
	for _, tc := range soh979Paths {
		paths = append(paths, tc.path)
	}
	for _, path := range paths {
		if got, want := DeclaredPathAbs(path), filepath.IsAbs(path); got != want {
			t.Errorf("DeclaredPathAbs(%q)=%v, filepath.IsAbs=%v on %s", path, got, want, platform.Current())
		}
	}
}

// TestSoh979CopyEvidenceSeesWindowsPaths: a report that cites a file inside
// a registered mutation copy warns on Windows whatever separator or letter
// case the citation uses, and a sibling directory never warns. On POSIX a
// letter case that differs names another file.
func TestSoh979CopyEvidenceSeesWindowsPaths(t *testing.T) {
	setWaitPlatform(t, "win32")
	for _, tc := range []struct {
		cited string
		want  bool
	}{
		{`D:/Copies/one/gate.log`, true},
		{`d:\copies\ONE\gate.log:12`, true},
		// The root of the copy is not evidence (SOH-838).
		{`D:\Copies\one`, false},
		{`D:\Copies\one-evil\gate.log`, false},
		{`D:\Copies`, false},
		{`Copies/one/gate.log`, false},
	} {
		if got := citedAbsolutePaths("see `" + tc.cited + "`\n"); tc.want && len(got) != 1 {
			t.Fatalf("citedAbsolutePaths(%q) = %q, want one path", tc.cited, got)
		}
		warnings := CopyEvidenceWarnings("worker", "see `"+tc.cited+"`\n", []core.CopyRow{{Path: `D:\Copies\one`, Owner: "worker"}})
		if (len(warnings) == 1) != tc.want {
			t.Errorf("citation %q inside the copy = %v, want a warning: %v", tc.cited, warnings, tc.want)
		}
	}

	setWaitPlatform(t, "linux")
	if got := citedAbsolutePaths("see `/copies/one/a.log` and `D:/copies/one/b.log`\n"); !reflect.DeepEqual(got, []string{filepath.Clean("/copies/one/a.log")}) {
		t.Fatalf("POSIX cited paths = %q, want only the rooted one", got)
	}
	rows := []core.CopyRow{{Path: filepath.Join(t.TempDir(), "one"), Owner: "worker"}}
	setWaitPlatform(t, platform.Current())
	if got := CopyEvidenceWarnings("worker", "see `"+filepath.Join(rows[0].Path, "a.log")+"`\n", rows); len(got) != 1 {
		t.Fatalf("a native citation inside the copy = %v, want one warning", got)
	}
	setWaitPlatform(t, "linux")
	if citedPathInside("/Copies/one/a.log", "/copies/one") {
		t.Fatal("POSIX folded the letter case of a cited path")
	}
}
