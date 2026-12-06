package doctor

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// leftoverEnv builds a hermetic environment: HOME, USERPROFILE,
// XDG_CONFIG_HOME and TMPDIR point at fixture directories and PATH carries
// only the system git, so the leftover checks run against real git repos
// without herdr and without the user's configuration.
func leftoverEnv(t *testing.T) platform.Env {
	t.Helper()
	home := t.TempDir()
	return platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"TMPDIR":          home,
		"PATH":            a13GitOnlyPath(t),
	}
}

// leftoverRepoFixture builds a git repository with two commits: the first is
// the origin/main ref, the second carries a release/0.1.0 branch (local and
// origin/). It returns the repo path (the canonical spelling git reports)
// and the two commit shas.
func leftoverRepoFixture(t *testing.T) (string, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "projeto-x")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "init", "-q")
	a13Git(t, repo, "config", "user.email", "test@example.invalid")
	a13Git(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "add", "tracked")
	a13Git(t, repo, "commit", "-qm", "initial")
	first := a13Git(t, repo, "rev-parse", "HEAD")
	a13Git(t, repo, "update-ref", "refs/remotes/origin/main", first)
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("xy"), 0o600); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "add", "tracked")
	a13Git(t, repo, "commit", "-qm", "second")
	second := a13Git(t, repo, "rev-parse", "HEAD")
	a13Git(t, repo, "update-ref", "refs/heads/release/0.1.0", second)
	a13Git(t, repo, "update-ref", "refs/remotes/origin/release/0.1.0", second)
	return repo, first, second
}

// leftoverWorktree adds a detached worktree of repo at base/<name> on sha and
// returns the worktree path.
func leftoverWorktree(t *testing.T, repo, base, name, sha string) string {
	t.Helper()
	path := filepath.Join(base, name)
	a13Git(t, repo, "worktree", "add", "-q", "--detach", path, sha)
	return path
}

func TestDoctorLeftoverWorktreeWarnings(t *testing.T) {
	repo, first, second := leftoverRepoFixture(t)
	base := filepath.Dir(repo)
	env := leftoverEnv(t)

	run := func() string {
		t.Helper()
		var out strings.Builder
		doctorWorktreesWarning(env, repo, &Say{Out: &out})
		return out.String()
	}

	t.Run("a clean worktree whose HEAD is on origin/main is named", func(t *testing.T) {
		wt := leftoverWorktree(t, repo, base, "wt-main", first)
		gitWt := gitWorktreePath(wt)
		want := "worktree " + gitWt + " is integrated and clean; " + wantRemovalHint(gitWt)
		if got := run(); !strings.Contains(got, want) {
			t.Fatalf("missing warning %q:\n%s", want, got)
		}
	})

	t.Run("a clean worktree whose HEAD is only on the release is named", func(t *testing.T) {
		// The HEAD is an ancestor of release/0.1.0 but not of origin/main:
		// the release ref must decide this warning too.
		wt := leftoverWorktree(t, repo, base, "wt-release", second)
		gitWt := gitWorktreePath(wt)
		want := "worktree " + gitWt + " is integrated and clean; " + wantRemovalHint(gitWt)
		if got := run(); !strings.Contains(got, want) {
			t.Fatalf("missing release-only warning %q:\n%s", want, got)
		}
	})

	t.Run("a dirty worktree with an integrated HEAD is not named", func(t *testing.T) {
		wt := leftoverWorktree(t, repo, base, "wt-dirty", first)
		if err := os.WriteFile(filepath.Join(wt, "junk"), []byte("dirty"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := run(); strings.Contains(got, gitWorktreePath(wt)) {
			t.Fatalf("the dirty worktree %s was named:\n%s", wt, got)
		}
	})

	t.Run("a worktree with its own commit is not named", func(t *testing.T) {
		wt := filepath.Join(base, "wt-own")
		a13Git(t, repo, "worktree", "add", "-q", "-b", "own-branch", wt, first)
		if err := os.WriteFile(filepath.Join(wt, "own"), []byte("own"), 0o600); err != nil {
			t.Fatal(err)
		}
		a13Git(t, wt, "add", "own")
		a13Git(t, wt, "commit", "-qm", "own commit")
		if got := run(); strings.Contains(got, gitWorktreePath(wt)) {
			t.Fatalf("the worktree with its own commit %s was named:\n%s", wt, got)
		}
	})

	t.Run("the main checkout is never named", func(t *testing.T) {
		// The repo itself is clean and integrated (HEAD is the release
		// branch's commit): it is the main checkout, never a candidate.
		if got := run(); strings.Contains(got, "worktree "+gitWorktreePath(repo)+" is integrated") {
			t.Fatalf("the main checkout %s was named:\n%s", repo, got)
		}
	})

	t.Run("a failing git read is silent", func(t *testing.T) {
		plain := t.TempDir()
		var out strings.Builder
		doctorWorktreesWarning(env, plain, &Say{Out: &out})
		if out.Len() != 0 {
			t.Fatalf("a non-repository warned:\n%s", out.String())
		}
	})

	t.Run("without origin/main and without a release branch nothing is named", func(t *testing.T) {
		// The rule only reads origin/main and the resolved release branch:
		// a repository with neither warns nothing, even for a clean worktree.
		bare, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		noRefs := filepath.Join(bare, "sem-refs")
		if err := os.MkdirAll(noRefs, 0o700); err != nil {
			t.Fatal(err)
		}
		a13Git(t, noRefs, "init", "-q")
		a13Git(t, noRefs, "config", "user.email", "test@example.invalid")
		a13Git(t, noRefs, "config", "user.name", "Test")
		if err := os.WriteFile(filepath.Join(noRefs, "tracked"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		a13Git(t, noRefs, "add", "tracked")
		a13Git(t, noRefs, "commit", "-qm", "initial")
		head := a13Git(t, noRefs, "rev-parse", "HEAD")
		wt := leftoverWorktree(t, noRefs, bare, "wt-noref", head)
		var out strings.Builder
		doctorWorktreesWarning(env, noRefs, &Say{Out: &out})
		if strings.Contains(out.String(), gitWorktreePath(wt)) {
			t.Fatalf("a worktree without integrated refs was named:\n%s", out.String())
		}
	})
}

func TestDoctorLeftoverWorktreeWarningLimit(t *testing.T) {
	repo, first, _ := leftoverRepoFixture(t)
	base := filepath.Dir(repo)
	env := leftoverEnv(t)
	for i := 1; i <= 12; i++ {
		leftoverWorktree(t, repo, base, fmt.Sprintf("wt-many-%02d", i), first)
	}
	var out strings.Builder
	doctorWorktreesWarning(env, repo, &Say{Out: &out})
	got := out.String()
	if n := strings.Count(got, "is integrated and clean"); n != doctorWorktreeWarningLimit {
		t.Fatalf("worktree warning lines = %d, want %d:\n%s", n, doctorWorktreeWarningLimit, got)
	}
	if !strings.Contains(got, fmt.Sprintf("and %d more integrated worktrees", 12-doctorWorktreeWarningLimit)) {
		t.Fatalf("missing the count line:\n%s", got)
	}
}

// TestDoctorLeftoverLocalReleaseBranchIsNotIntegrated proves that a release
// branch that exists only locally — ahead of its remote — does not integrate
// a worktree: integration requires ancestry against a published reference
// (origin/main or origin/<release>). The control in the same repository keeps
// the published-reference rule from breaking.
func TestDoctorLeftoverLocalReleaseBranchIsNotIntegrated(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "projeto-local")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "init", "-q")
	a13Git(t, repo, "config", "user.email", "test@example.invalid")
	a13Git(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "add", "tracked")
	a13Git(t, repo, "commit", "-qm", "initial")
	first := a13Git(t, repo, "rev-parse", "HEAD")
	a13Git(t, repo, "update-ref", "refs/remotes/origin/main", first)
	if err := os.WriteFile(filepath.Join(repo, "tracked"), []byte("xy"), 0o600); err != nil {
		t.Fatal(err)
	}
	a13Git(t, repo, "add", "tracked")
	a13Git(t, repo, "commit", "-qm", "second")
	second := a13Git(t, repo, "rev-parse", "HEAD")
	// The release branch is local only: there is no origin/release/0.2.0.
	a13Git(t, repo, "update-ref", "refs/heads/release/0.2.0", second)

	wtLocal := leftoverWorktree(t, repo, base, "wt-local-rel", second)
	wtPublished := leftoverWorktree(t, repo, base, "wt-published", first)
	var out strings.Builder
	doctorWorktreesWarning(leftoverEnv(t), repo, &Say{Out: &out})
	got := out.String()
	if strings.Contains(got, gitWorktreePath(wtLocal)) {
		t.Fatalf("a worktree integrated only by the local release branch was named:\n%s", got)
	}
	// Control: the same repository names a worktree whose HEAD is on the
	// published origin/main.
	if !strings.Contains(got, "worktree "+gitWorktreePath(wtPublished)+" is integrated and clean") {
		t.Fatalf("the published origin/main control worktree is missing from:\n%s", got)
	}
}

// TestDoctorRemovalHint pins the removal clause: a copyable POSIX command
// with single quotes around the path, each embedded single quote closed and
// re-opened; on Windows no command line at all, since no quoting is literal
// in both cmd.exe and PowerShell (point check of review 2 F2).
func TestDoctorRemovalHint(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"a plain path", "/a/b", `'/a/b'`},
		{"a path with a space", "/a/b c", `'/a/b c'`},
		{"an embedded single quote", `/a/b'c`, `'/a/b'\''c'`},
		{"a dollar sign and double quotes", `/a/b"$c`, `'/a/b"$c'`},
		{"only a single quote", "'", `''\'''`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := "remove it with: git worktree remove " + tc.want
			if got := removalHintFor("linux", tc.in); got != want {
				t.Fatalf("removalHintFor(linux, %q) = %q, want %q", tc.in, got, want)
			}
		})
	}
	got := removalHintFor("windows", `C:\Users\a$b %c%\.worktrees\w1`)
	if got != "remove it with git worktree remove and the path above" {
		t.Fatalf("windows clause = %q", got)
	}
	if strings.Contains(got, ":") {
		t.Fatalf("the windows clause must build no command line with the path: %q", got)
	}
}

// TestDoctorLeftoverWorktreeRemovalCommandQuoting proves the removal command
// carries the path quoted for a POSIX shell: a path with a space, an
// apostrophe and a dollar sign stays one copy-pastable argument.
func TestDoctorLeftoverWorktreeRemovalCommandQuoting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a path with quotes or a newline is not a valid Windows file name")
	}
	repo, first, _ := leftoverRepoFixture(t)
	base := filepath.Dir(repo)
	wt := filepath.Join(base, "wt o'q$u\"r")
	a13Git(t, repo, "worktree", "add", "-q", "--detach", wt, first)
	var out strings.Builder
	doctorWorktreesWarning(leftoverEnv(t), repo, &Say{Out: &out})
	quoted := "'" + strings.ReplaceAll(wt, "'", `'\''`) + "'"
	want := "git worktree remove " + quoted
	if !strings.Contains(out.String(), want) {
		t.Fatalf("missing the quoted removal command %q in:\n%s", want, out.String())
	}
}

// TestDoctorLeftoverWorktreeSpecialPath proves the porcelain listing keeps
// every path raw: a path with a newline (which breaks a line-based parse) and
// a path with a space and non-ASCII characters are both read intact.
func TestDoctorLeftoverWorktreeSpecialPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a path with quotes or a newline is not a valid Windows file name")
	}
	repo, first, _ := leftoverRepoFixture(t)
	base := filepath.Dir(repo)
	wtNewline := filepath.Join(base, "wt"+string(rune(10))+"line")
	a13Git(t, repo, "worktree", "add", "-q", "--detach", wtNewline, first)
	wtUnicode := filepath.Join(base, "wt-çãö wörk")
	a13Git(t, repo, "worktree", "add", "-q", "--detach", wtUnicode, first)
	var out strings.Builder
	doctorWorktreesWarning(leftoverEnv(t), repo, &Say{Out: &out})
	got := out.String()
	if !strings.Contains(got, wtNewline) {
		t.Fatalf("the worktree whose path carries a newline was not named:\n%q", got)
	}
	if !strings.Contains(got, wtUnicode) {
		t.Fatalf("the worktree whose path carries a space and non-ASCII characters was not named:\n%q", got)
	}
}

// TestTmpMaxSizeKeyCapValidation proves the key's validation rejects values
// above the cap — the same rule the doctor warning applies — and accepts the
// cap itself: an over-cap value would overflow the MB-to-bytes conversions.
func TestTmpMaxSizeKeyCapValidation(t *testing.T) {
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"2048", true},
		{"1048576", true},               // the cap itself (1 TB)
		{"1048577", false},              // above the cap
		{"8796093022208", false},        // overflows the MB-to-bytes conversion
		{"99999999999999999999", false}, // out of int64 range
		{"0", false},
		{"abc", false},
	} {
		if got := core.ConfigValueOk("tmp_max_size_mb", tc.value, platform.Env{}, ""); got != tc.ok {
			t.Fatalf("ConfigValueOk(tmp_max_size_mb, %q) = %t, want %t", tc.value, got, tc.ok)
		}
	}
}

// leftoverSparseFile creates a sparse file of the given logical size: the
// measurement reads logical sizes, and the fixture never writes the bytes.
func leftoverSparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorTmpSizeWarning(t *testing.T) {
	mib := int64(1024 * 1024)
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}

	// envWith copies the hermetic environment and overrides one key.
	envWith := func(t *testing.T, key, value string) platform.Env {
		t.Helper()
		env := leftoverEnv(t)
		if key != "" {
			env[key] = value
		}
		return env
	}

	t.Run("a .tmp/ above the limit warns with the size and the limit", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "data"), mib+1)
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "1"), proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "above tmp_max_size_mb=1") || !strings.Contains(got, "1 MB") {
			t.Fatalf("missing the size or the limit in:\n%s", got)
		}
		if strings.Contains(got, "at least") {
			t.Fatalf("an unbounded measurement must not say at least:\n%s", got)
		}
	})

	t.Run("a .tmp/ of 3 GB warns with the default limit", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "big"), 3<<30)
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, leftoverEnv(t), proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "above tmp_max_size_mb=2048") || !strings.Contains(got, "3 GB") {
			t.Fatalf("missing the size or the default limit in:\n%s", got)
		}
	})

	t.Run("a .tmp/ exactly at the limit does not warn", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "data"), mib)
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "1"), proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("at the limit the warning must stay silent, got:\n%s", out.String())
		}
	})

	t.Run("an invalid value warns on stderr and uses the default", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "data"), int64(2048)*mib+1)
		oldStderr := platform.Stderr
		var stderr bytes.Buffer
		platform.Stderr = &stderr
		t.Cleanup(func() { platform.Stderr = oldStderr })
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "abc"), proj, &Say{Out: &out})
		want := "soho: warning: invalid value 'abc' for tmp_max_size_mb; using the default 2048\n"
		if stderr.String() != want {
			t.Fatalf("stderr = %q, want %q", stderr.String(), want)
		}
		if !strings.Contains(out.String(), "above tmp_max_size_mb=2048") {
			t.Fatalf("the default limit must decide:\n%s", out.String())
		}
	})

	t.Run("the entry budget stops the measurement and the warning says at least", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "a"), mib+1)
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "b"), 1)
		oldCap := doctorTmpScanMaxEntries
		doctorTmpScanMaxEntries = 2
		t.Cleanup(func() { doctorTmpScanMaxEntries = oldCap })
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "1"), proj, &Say{Out: &out})
		if !strings.Contains(out.String(), "at least") {
			t.Fatalf("a bounded measurement must say at least:\n%s", out.String())
		}
	})

	t.Run("a bounded measurement below the limit warns that it is incomplete", func(t *testing.T) {
		// The budget ends before the sum can reach the limit: the warning
		// must still say the measurement is incomplete, below the limit.
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "data"), mib)
		oldCap := doctorTmpScanMaxEntries
		doctorTmpScanMaxEntries = 2
		t.Cleanup(func() { doctorTmpScanMaxEntries = oldCap })
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "2048"), proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "at least") || !strings.Contains(got, "entries") {
			t.Fatalf("a bounded measurement below the limit must warn incomplete, got:\n%s", got)
		}
		if strings.Contains(got, "above") {
			t.Fatalf("below the limit the warning must not claim above, got:\n%s", got)
		}
	})

	t.Run("a value above the cap warns the configuration and uses the default", func(t *testing.T) {
		// 8796093022208 MB (2^43) times 1024*1024 overflows a signed
		// int64: the value is above the cap, so it warns like any other
		// invalid value and the default decides — an empty .tmp stays
		// silent instead of reading "above" a negative limit.
		proj := t.TempDir()
		if err := os.MkdirAll(filepath.Join(proj, ".tmp", "task"), 0o700); err != nil {
			t.Fatal(err)
		}
		oldStderr := platform.Stderr
		var stderr bytes.Buffer
		platform.Stderr = &stderr
		t.Cleanup(func() { platform.Stderr = oldStderr })
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "8796093022208"), proj, &Say{Out: &out})
		if !strings.Contains(stderr.String(), "invalid value '8796093022208' for tmp_max_size_mb") {
			t.Fatalf("the over-cap value must warn like an invalid one, stderr = %q", stderr.String())
		}
		if out.String() != "" {
			t.Fatalf("the default limit must decide and the empty .tmp must stay silent, got:\n%s", out.String())
		}
	})

	t.Run("the time budget stops the measurement", func(t *testing.T) {
		proj := t.TempDir()
		leftoverSparseFile(t, filepath.Join(proj, ".tmp", "task", "a"), mib+1)
		stopped := &doctorSizeMeasure{deadline: time.Now().Add(-time.Second)}
		stopped.walk(filepath.Join(proj, ".tmp"))
		if !stopped.bounded {
			t.Fatal("an expired deadline must bound the measurement")
		}
		fresh := newDoctorSizeMeasure()
		fresh.walk(filepath.Join(proj, ".tmp"))
		if fresh.bounded {
			t.Fatalf("an unexpired budget must not bound the measurement: size=%d", fresh.size)
		}
		if fresh.size != mib+1 {
			t.Fatalf("unbounded size = %d, want %d", fresh.size, mib+1)
		}
	})

	t.Run("symlinks are never followed", func(t *testing.T) {
		proj := t.TempDir()
		outside := t.TempDir()
		leftoverSparseFile(t, filepath.Join(outside, "big"), mib+1)
		if err := os.MkdirAll(filepath.Join(proj, ".tmp"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "big"), filepath.Join(proj, ".tmp", "link")); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, envWith(t, "SOHO_TMP_MAX_SIZE_MB", "1"), proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("a symlink must not carry the target's size, got:\n%s", out.String())
		}
	})

	t.Run("an absent or empty .tmp/ warns nothing", func(t *testing.T) {
		proj := t.TempDir()
		var out strings.Builder
		doctorTmpSizeWarning(&ctx, leftoverEnv(t), proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("absent .tmp must stay silent, got:\n%s", out.String())
		}
		if err := os.MkdirAll(filepath.Join(proj, ".tmp", "task"), 0o700); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		doctorTmpSizeWarning(&ctx, leftoverEnv(t), proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("empty .tmp must stay silent, got:\n%s", out.String())
		}
	})
}

// leftoverFakeStat is the stat payload of the ownership fixture: a Uid field
// the reflection of doctorTmpEntryOwned reads by name.
type leftoverFakeStat struct{ Uid uint32 }

// leftoverFakeInfo is an os.FileInfo carrying only what the ownership check
// reads: the Sys() payload.
type leftoverFakeInfo struct{ sys any }

func (i leftoverFakeInfo) Name() string       { return "entry" }
func (i leftoverFakeInfo) Size() int64        { return 0 }
func (i leftoverFakeInfo) Mode() os.FileMode  { return 0o600 }
func (i leftoverFakeInfo) ModTime() time.Time { return time.Time{} }
func (i leftoverFakeInfo) IsDir() bool        { return false }
func (i leftoverFakeInfo) Sys() any           { return i.sys }

func TestDoctorTmpEntryOwned(t *testing.T) {
	// Windows reports -1 when it has no UID. Its narrowed value in a
	// synthetic stat must not be accepted as proof of ownership.
	uid := os.Getuid()
	for _, tc := range []struct {
		name string
		info os.FileInfo
		want bool
	}{
		{"a stat echoing Getuid", leftoverFakeInfo{sys: &leftoverFakeStat{Uid: uint32(uid)}}, uid >= 0},
		{"another user", leftoverFakeInfo{sys: &leftoverFakeStat{Uid: uint32(uid) + 1}}, false},
		{"a stat without a Uid", leftoverFakeInfo{sys: &struct{ Other uint32 }{}}, false},
		{"no stat at all", leftoverFakeInfo{sys: nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := doctorTmpEntryOwned(tc.info); got != tc.want {
				t.Fatalf("doctorTmpEntryOwned = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestDoctorTmpEntriesWarningOffElsewhere: where the /tmp check is not
// allowed (every platform but darwin and linux) it prints nothing.
func TestDoctorTmpEntriesWarningOffElsewhere(t *testing.T) {
	old := doctorTmpEntriesAllowed
	doctorTmpEntriesAllowed = false
	t.Cleanup(func() { doctorTmpEntriesAllowed = old })
	var out strings.Builder
	doctorTmpEntriesWarning(leftoverEnv(t), t.TempDir(), &Say{Out: &out})
	if out.Len() != 0 {
		t.Fatalf("the /tmp check must stay silent where it is not allowed:\n%s", out.String())
	}
}

func TestDoctorTmpEntriesWarning(t *testing.T) {
	if !doctorTmpEntriesAllowed {
		t.Skip("the /tmp check runs on darwin and linux only")
	}
	// setUp injects the scanned roots (two temporary directories: no test
	// creates anything in the real /tmp) and returns the hermetic environment
	// and the project root (a non-repository directory, so ProjectRoot falls
	// back to it and its base name is the project name).
	setUp := func(t *testing.T) (platform.Env, string) {
		t.Helper()
		fakeTmp := t.TempDir()
		second := t.TempDir()
		oldRoots := doctorTmpScanRoots
		doctorTmpScanRoots = []string{fakeTmp, second}
		t.Cleanup(func() { doctorTmpScanRoots = oldRoots })
		proj := filepath.Join(t.TempDir(), "projeto-x")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		return leftoverEnv(t), proj
	}

	// oldEntry creates a directory entry of the current user aged `age`.
	oldEntry := func(t *testing.T, root, name string, age time.Duration) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-age)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("old entries of the current user warn with count, size and the rule", func(t *testing.T) {
		env, proj := setUp(t)
		fakeTmp, second := doctorTmpScanRoots[0], doctorTmpScanRoots[1]
		old := oldEntry(t, fakeTmp, "projeto-x-old", 48*time.Hour)
		if err := os.WriteFile(filepath.Join(old, "data"), make([]byte, 2048), 0o600); err != nil {
			t.Fatal(err)
		}
		// Writing inside the entry refreshed its mtime: age it again.
		stamp := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(old, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		two := filepath.Join(second, "projeto-x-two")
		if err := os.WriteFile(two, make([]byte, 1024), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(two, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		// Excluded from the count: fresh, worker-exit, and no project name.
		if err := os.MkdirAll(filepath.Join(fakeTmp, "projeto-x-fresh"), 0o700); err != nil {
			t.Fatal(err)
		}
		oldEntry(t, fakeTmp, "wx-projeto-x", 48*time.Hour)
		other := filepath.Join(fakeTmp, "projeto")
		if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(other, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "2 entries") || !strings.Contains(got, "3 KB") {
			t.Fatalf("missing the count or the size in:\n%s", got)
		}
		if !strings.Contains(got, "task temporaries belong under "+filepath.Join(proj, ".tmp", "<task>")) {
			t.Fatalf("missing the rule in:\n%s", got)
		}
	})

	t.Run("an entry exactly 24h old is included", func(t *testing.T) {
		env, proj := setUp(t)
		oldEntry(t, doctorTmpScanRoots[0], "projeto-x-boundary", 24*time.Hour)
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		if !strings.Contains(out.String(), "1 entry,") {
			t.Fatalf("the 24h boundary must be included:\n%s", out.String())
		}
	})

	t.Run("a project name shorter than four runes does not run the warning", func(t *testing.T) {
		fakeTmp := t.TempDir()
		oldRoots := doctorTmpScanRoots
		doctorTmpScanRoots = []string{fakeTmp}
		t.Cleanup(func() { doctorTmpScanRoots = oldRoots })
		oldEntry(t, fakeTmp, "pav-old", 48*time.Hour)
		proj := filepath.Join(t.TempDir(), "pav")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		doctorTmpEntriesWarning(leftoverEnv(t), proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("a three-character project name must stay silent, got:\n%s", out.String())
		}
	})

	t.Run("the platform gate keeps the warning off other platforms", func(t *testing.T) {
		env, proj := setUp(t)
		oldEntry(t, doctorTmpScanRoots[0], "projeto-x-old", 48*time.Hour)
		oldAllowed := doctorTmpEntriesAllowed
		doctorTmpEntriesAllowed = false
		t.Cleanup(func() { doctorTmpEntriesAllowed = oldAllowed })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("the platform gate must silence the warning, got:\n%s", out.String())
		}
	})

	t.Run("the project root itself is never an entry", func(t *testing.T) {
		fakeTmp := t.TempDir()
		oldRoots := doctorTmpScanRoots
		doctorTmpScanRoots = []string{fakeTmp}
		t.Cleanup(func() { doctorTmpScanRoots = oldRoots })
		proj := filepath.Join(fakeTmp, "projeto-x")
		if err := os.MkdirAll(proj, 0o700); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(proj, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		oldEntry(t, fakeTmp, "projeto-x-old", 48*time.Hour)
		var out strings.Builder
		doctorTmpEntriesWarning(leftoverEnv(t), proj, &Say{Out: &out})
		if !strings.Contains(out.String(), "1 entry,") {
			t.Fatalf("only the leftover entry may count:\n%s", out.String())
		}
	})

	t.Run("a symlinked entry is counted but its target is never followed", func(t *testing.T) {
		env, proj := setUp(t)
		fakeTmp := doctorTmpScanRoots[0]
		target := filepath.Join(t.TempDir(), "target.bin")
		leftoverSparseFile(t, target, 5<<20)
		link := filepath.Join(fakeTmp, "projeto-x-link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		// Age the check's clock instead of the link: os.Chtimes follows a
		// symlink (it would age the target, not the link's own mtime), and
		// the entry must be counted as a leftover of the current user.
		oldNow := platform.Now
		platform.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
		t.Cleanup(func() { platform.Now = oldNow })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "1 entry") {
			t.Fatalf("the symlinked entry was not counted:\n%s", got)
		}
		if !strings.Contains(got, "0 B") {
			t.Fatalf("the symlink target was followed or measured:\n%s", got)
		}
	})

	t.Run("the budget bounds the scan roots listing too", func(t *testing.T) {
		// The scan roots' own entries share the measurement budget: with the
		// entry budget at 0 the listing stops after the first entry, so the
		// count reflects the budget instead of the whole directory.
		env, proj := setUp(t)
		fakeTmp := doctorTmpScanRoots[0]
		oldEntry(t, fakeTmp, "projeto-x-one", 48*time.Hour)
		oldEntry(t, fakeTmp, "projeto-x-two", 48*time.Hour)
		oldCap := doctorTmpScanMaxEntries
		doctorTmpScanMaxEntries = 0
		t.Cleanup(func() { doctorTmpScanMaxEntries = oldCap })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		got := out.String()
		if !strings.Contains(got, "1 entry") {
			t.Fatalf("the budget must bound the scan roots listing (first entry counted), got:\n%s", got)
		}
		if strings.Contains(got, "2 entries") {
			t.Fatalf("the listing read the whole scan root outside the budget, got:\n%s", got)
		}
	})

	t.Run("a bounded listing says the count is a lower bound", func(t *testing.T) {
		env, proj := setUp(t)
		fakeTmp := doctorTmpScanRoots[0]
		oldEntry(t, fakeTmp, "projeto-x-one", 48*time.Hour)
		oldEntry(t, fakeTmp, "projeto-x-two", 48*time.Hour)
		oldCap := doctorTmpScanMaxEntries
		doctorTmpScanMaxEntries = 0
		t.Cleanup(func() { doctorTmpScanMaxEntries = oldCap })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		if got := out.String(); !strings.Contains(got, "at least 1 entry") {
			t.Fatalf("a bounded listing must qualify the count, got:\n%s", got)
		}
	})

	t.Run("a listing stopped before any match says the scan did not finish", func(t *testing.T) {
		// Review 2 F1: the budget ends in the first scan root, on an
		// unrelated entry, before the root holding the project's leftover is
		// read; silence would claim there are none.
		env, proj := setUp(t)
		first := t.TempDir()
		oldEntry(t, first, "unrelated-entry", 48*time.Hour)
		second := doctorTmpScanRoots[0]
		oldEntry(t, second, "projeto-x-late", 48*time.Hour)
		oldRoots := doctorTmpScanRoots
		doctorTmpScanRoots = []string{first, second}
		t.Cleanup(func() { doctorTmpScanRoots = oldRoots })
		oldCap := doctorTmpScanMaxEntries
		doctorTmpScanMaxEntries = 0
		t.Cleanup(func() { doctorTmpScanMaxEntries = oldCap })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		if got := out.String(); !strings.Contains(got, "the scan stopped at its limit before reading every entry") {
			t.Fatalf("a listing stopped before any match must say so, got:\n%s", got)
		}
	})

	t.Run("an unreadable scan root warns nothing", func(t *testing.T) {
		env, proj := setUp(t)
		oldRoots := doctorTmpScanRoots
		doctorTmpScanRoots = []string{filepath.Join(t.TempDir(), "missing")}
		t.Cleanup(func() { doctorTmpScanRoots = oldRoots })
		var out strings.Builder
		doctorTmpEntriesWarning(env, proj, &Say{Out: &out})
		if out.String() != "" {
			t.Fatalf("an unreadable scan root must stay silent, got:\n%s", out.String())
		}
	})
}

func TestDoctorLeftoversWiredIntoDoctorCheck(t *testing.T) {
	repo, first, _ := leftoverRepoFixture(t)
	base := filepath.Dir(repo)
	wt := leftoverWorktree(t, repo, base, "wt-wired", first)
	// The /tmp scan roots go to an empty fixture directory so the full doctor
	// run never reads the real /tmp.
	empty := t.TempDir()
	oldRoots := doctorTmpScanRoots
	doctorTmpScanRoots = []string{empty}
	t.Cleanup(func() { doctorTmpScanRoots = oldRoots })

	env := leftoverEnv(t)
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	var out strings.Builder
	DoctorCheck(&ctx, env, repo, &out)
	gitWt := gitWorktreePath(wt)
	want := "worktree " + gitWt + " is integrated and clean; " + wantRemovalHint(gitWt)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("doctor output lacks the worktree warning %q:\n%s", want, out.String())
	}
}

func TestDoctorLeftoversSilentWithoutLeftovers(t *testing.T) {
	repo, _, _ := leftoverRepoFixture(t)
	empty := t.TempDir()
	oldRoots := doctorTmpScanRoots
	doctorTmpScanRoots = []string{empty}
	t.Cleanup(func() { doctorTmpScanRoots = oldRoots })

	env := leftoverEnv(t)
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	var out strings.Builder
	DoctorCheck(&ctx, env, repo, &out)
	if strings.Contains(out.String(), "is integrated and clean") {
		t.Fatalf("a repository without leftovers warned:\n%s", out.String())
	}
	if strings.Contains(out.String(), "leftover /tmp entries") {
		t.Fatalf("a repository without /tmp leftovers warned:\n%s", out.String())
	}
}

// gitWorktreePath spells path the way `git worktree list --porcelain` emits
// it: Git prints forward slashes on every platform, so on Windows the listing
// carries D:/... while filepath.Join builds D:\.... The comparison converts
// the expected path; file operations keep the native one. On macOS and Linux
// it is the identity.
func gitWorktreePath(path string) string {
	return filepath.ToSlash(path)
}

// wantRemovalHint is the removal clause a consumer line must carry on the
// host the test runs on, written out per platform: a copyable POSIX command
// with the path single-quoted, or on Windows a clause with no command line.
func wantRemovalHint(path string) string {
	if runtime.GOOS == "windows" {
		return "remove it with git worktree remove and the path above"
	}
	return "remove it with: git worktree remove '" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
