package core

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// [E3] The limit is 104 on darwin and 108 on linux, never on windows;
// exactly at the limit does not warn, one byte over does. GOOS is a
// parameter so every platform is exercised on any host.
func TestCopiesSocketWarningHelper(t *testing.T) {
	for _, tc := range []struct {
		goos  string
		limit int
	}{
		{"darwin", 104},
		{"linux", 108},
	} {
		atLimit := strings.Repeat("a", tc.limit-CopiesSocketPathMargin)
		oneOver := strings.Repeat("a", tc.limit-CopiesSocketPathMargin+1)
		if got := CopiesSocketWarning(atLimit, tc.goos); got != "" {
			t.Errorf("GOOS=%s len=%d: warning %q; want \"\" exactly at the limit", tc.goos, len(atLimit), got)
		}
		got := CopiesSocketWarning(oneOver, tc.goos)
		want := "copies root " + oneOver + " is " + strconv.Itoa(len(oneOver)) +
			" bytes: Unix socket paths inside a mutation copy can pass the " + strconv.Itoa(tc.limit) +
			"-byte limit and make socket tests fail only in the copy; set copies_dir to a shorter directory (soho config set copies_dir <path> --user)"
		if got != want {
			t.Errorf("GOOS=%s warning=%q; want %q", tc.goos, got, want)
		}
	}
	if got := CopiesSocketWarning(strings.Repeat("a", 500), "windows"); got != "" {
		t.Errorf("GOOS=windows: warning %q; want \"\" (check skipped)", got)
	}
	if got := CopiesSocketWarning(strings.Repeat("a", 10), "linux"); got != "" {
		t.Errorf("short root: warning %q; want \"\"", got)
	}
	if CopiesSocketPathMargin != 40 {
		t.Errorf("margin=%d, want the settled 40 bytes", CopiesSocketPathMargin)
	}
}

// The effective root is copies_dir when set, else TMPDIR; an invalid
// copies_dir yields no warning (doctor stays silent rather than guessing).
func TestCopiesSocketRootWarningEffectiveRoot(t *testing.T) {
	root := t.TempDir()
	long := filepath.Join(root, strings.Repeat("a", 120))
	env := platform.Env{
		"HOME":            t.TempDir(),
		"USERPROFILE":     t.TempDir(),
		"XDG_CONFIG_HOME": t.TempDir(),
		"TMPDIR":          filepath.Join(root, "tmp"),
	}
	ctx := LoadConfig(env, root)

	env["SOHO_COPIES_DIR"] = long
	got := CopiesSocketRootWarning(&ctx, env, root, "linux")
	if !strings.Contains(got, "copies root "+long+" is "+strconv.Itoa(len(long))+" bytes") || !strings.Contains(got, "108-byte") || !strings.Contains(got, "copies_dir") {
		t.Fatalf("configured long root warning=%q; want root, byte count, 108-byte limit and copies_dir", got)
	}

	delete(env, "SOHO_COPIES_DIR")
	env["TMPDIR"] = long
	got = CopiesSocketRootWarning(&ctx, env, root, "darwin")
	if !strings.Contains(got, "copies root "+long) || !strings.Contains(got, "104-byte") {
		t.Fatalf("TMPDIR fallback warning=%q; want the TMPDIR root with the 104-byte limit", got)
	}

	env["SOHO_COPIES_DIR"] = "relative/copies"
	if got := CopiesSocketRootWarning(&ctx, env, root, "linux"); got != "" {
		t.Fatalf("invalid copies_dir warning=%q; want \"\"", got)
	}
}
