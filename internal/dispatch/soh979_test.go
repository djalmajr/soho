package dispatch

// SOH-979: the brief lines that name an absolute path read the same on every
// host, with the platform given as a value (startup.CurrentPlatform). The
// tables below prove the Windows reading on macOS and Linux too.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/startup"
)

func soh979Platform(t *testing.T, goos string) {
	t.Helper()
	old := startup.CurrentPlatform
	startup.CurrentPlatform = func() string { return goos }
	t.Cleanup(func() { startup.CurrentPlatform = old })
}

// soh979Paths is class F1.1: each spelling and whether it names an absolute
// path on Windows and on a POSIX system.
var soh979Paths = []struct {
	name, path   string
	win32, posix bool
}{
	{"drive_backslash", `D:\a\b.md`, true, false},
	{"drive_slash", `D:/a/b.md`, true, false},
	{"share", `\\server\share\b.md`, true, false},
	// A rooted path names no drive, so Windows resolves it against the
	// current one: it is absolute on POSIX only.
	{"rooted_slash", `/a/b.md`, false, true},
	{"rooted_backslash", `\a\b.md`, false, false},
	{"drive_relative", `D:b.md`, false, false},
	{"relative", `a/b.md`, false, false},
	{"relative_backslash", `..\a\b.md`, false, false},
}

func TestSoh979BriefPathReaders(t *testing.T) {
	readers := []struct {
		name string
		read func(path string) string
	}{
		{"Worktree", func(p string) string { return DeclaredWorktree("Worktree: " + p + " (branch x)\n") }},
		{"Worktree_quoted", func(p string) string { return DeclaredWorktree("Worktree: `" + p + "`\n") }},
		{"Review", func(p string) string { return DeclaredReview("Review: " + p + "\n") }},
		{"Review_quoted", func(p string) string { return DeclaredReview("Review: `" + p + "` (round 2)\n") }},
		{"Previous", func(p string) string { return DeclaredPrevious("Previous: " + p + "\n") }},
		{"Reference", func(p string) string {
			refs := DeclaredReferences("Reference: " + p + "@0123456:src/a.go\n")
			if len(refs) != 1 {
				return ""
			}
			return refs[0].Repo
		}},
	}
	for _, goos := range []string{"win32", "darwin", "linux"} {
		for _, reader := range readers {
			for _, tc := range soh979Paths {
				t.Run(goos+"/"+reader.name+"/"+tc.name, func(t *testing.T) {
					soh979Platform(t, goos)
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

// TestSoh979ReviewLineMakesACorrectionRound carries the same spellings
// through the lint: only an absolute Review: path makes the brief a
// correction round, and only a path that is not absolute gets the "not an
// absolute path" warning.
func TestSoh979ReviewLineMakesACorrectionRound(t *testing.T) {
	for _, goos := range []string{"win32", "darwin"} {
		for _, tc := range soh979Paths {
			t.Run(goos+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				brief := writeSliceSizeReviewBrief(t, root, sliceSizePaths(12), "Review: "+tc.path+"\nPrevious: "+tc.path+"\n")
				body, err := os.ReadFile(brief)
				if err != nil {
					t.Fatal(err)
				}
				ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
				env := sliceSizeTestEnv(root, "warn")
				soh979Platform(t, goos)
				absolute := tc.posix
				if goos == "win32" {
					absolute = tc.win32
				}
				advisory, malformed := SliceSizeAdvisory(brief, string(body), root, ctx, env)
				if malformed || (advisory == "") != absolute {
					t.Fatalf("advisory=%q malformed=%v, want silence only for a correction round (absolute=%v)", advisory, malformed, absolute)
				}
				code, msg, result := runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
				if code != 0 {
					t.Fatalf("lint code=%d msg=%s", code, msg)
				}
				warnings := strings.Join(result.Warnings, "\n")
				if got := strings.Contains(warnings, "accepted for a correction round"); got != absolute {
					t.Fatalf("correction round recognized=%v, want %v: %s", got, absolute, warnings)
				}
				for _, line := range []string{"Review:", "Previous:"} {
					if got := strings.Contains(warnings, "has a "+line+" line that is not an absolute path"); got == absolute {
						t.Fatalf("%s 'not an absolute path' warned=%v with absolute=%v: %s", line, got, absolute, warnings)
					}
				}
			})
		}
	}
}

// soh979AbsolutePath is an absolute path of the host that names no file: a
// path that only starts with a separator is not absolute on Windows.
func soh979AbsolutePath(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{t.TempDir()}, parts...)...)
	return "`" + path + "`"
}
