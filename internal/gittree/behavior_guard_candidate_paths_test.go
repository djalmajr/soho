package gittree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestGuardCandidatePathsEligibleSet reads the eligible inventory from a real
// Git repository through the verified dispatch baseline: a staged and an
// unstaged modification with deletions, a staged and an unstaged fully deleted
// file, a modification with both additions and deletions, and a literal path
// carrying a space and glob characters are candidates; a pre-dirty path, a
// binary change, an addition-only staged file and an untracked file are not.
func TestGuardCandidatePathsEligibleSet(t *testing.T) {
	// A space keeps the literal pathspec proof portable: Windows file APIs
	// refuse a tab in a path component, and the tab case is covered by the
	// synthetic inventory below.
	const literalPath = "src/lit[1] name.go"
	f := newBaselineFixture(t)
	files := map[string]string{
		"modified.txt":       "one\ntwo\nthree\n",
		"staged.txt":         "s1\ns2\n",
		"deleted.txt":        "d1\nd2\n",
		"staged-deleted.txt": "sd1\nsd2\n",
		"binary.dat":         "\x00\x01\x02",
		"dirty.txt":          "dirty base\n",
		"both.txt":           "b1\nb2\nb3\n",
		literalPath:          "package lit\n\nfunc x() {}\n",
	}
	for name, content := range files {
		f.repo.write(t, name, content)
	}
	f.repo.run(t, "add", "-A")
	f.repo.run(t, "commit", "-q", "-m", "candidate base")
	f.head = f.repo.run(t, "rev-parse", "HEAD")
	// Dirty at dispatch: the baseline records it and its old content is not
	// reconstructible, so a later deletion there is not attributed to the task.
	f.repo.write(t, "dirty.txt", "dirty at dispatch\n")
	f.accepted(t)
	baseline := f.wantBaseline(t, []string{"dirty.txt"})

	f.repo.write(t, "modified.txt", "one\n")                                // unstaged deletion
	f.repo.write(t, "staged.txt", "s1\n")                                   // staged deletion
	f.repo.run(t, "add", "staged.txt")                                      //
	if err := os.Remove(filepath.Join(f.tree, "deleted.txt")); err != nil { // fully deleted
		t.Fatal(err)
	}
	f.repo.run(t, "rm", "-q", "staged-deleted.txt") // staged full deletion
	f.repo.write(t, "binary.dat", "\x00\x01\x03")   // binary change
	f.repo.write(t, "addition.txt", "new\nlines\n") // addition-only
	f.repo.run(t, "add", "addition.txt")            //
	f.repo.write(t, "untracked.txt", "untracked\n") // untracked
	f.repo.write(t, "dirty.txt", "")                // pre-dirty, has a deletion
	f.repo.write(t, literalPath, "package lit\n")   // literal path, deletion
	f.repo.write(t, "both.txt", "b1\nbX\n")         // additions and deletions

	paths, ok := guardCandidatePaths(context.Background(), f.repo.env, baseline)
	if !ok {
		t.Fatal("inventory unavailable; want a complete eligible set")
	}
	want := []string{
		"both.txt",
		"deleted.txt",
		"modified.txt",
		literalPath,
		"staged-deleted.txt",
		"staged.txt",
	}
	sort.Strings(want)
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("candidates = %#v, want %#v", paths, want)
	}
}

// TestGuardCandidatePathsEmptyInventory distinguishes a complete inventory of
// a clean worktree (available, empty) from unavailable evidence.
func TestGuardCandidatePathsEmptyInventory(t *testing.T) {
	f := newBaselineFixture(t)
	f.accepted(t)
	baseline := f.wantBaseline(t, []string{})
	paths, ok := guardCandidatePaths(context.Background(), f.repo.env, baseline)
	if !ok {
		t.Fatal("inventory unavailable for a clean worktree")
	}
	if len(paths) != 0 {
		t.Fatalf("candidates = %#v, want none", paths)
	}
}

// TestGuardCandidatePathsLiteralTabInventory keeps the literal-tab path case
// covered synthetically: a tab is valid Git path data but invalid in a Windows
// path component, so the NUL-delimited inventory is supplied as bytes and the
// entire returned path is compared byte-for-byte, never written to disk.
func TestGuardCandidatePathsLiteralTabInventory(t *testing.T) {
	const literal = "src/lit[1]\tname.go"
	paths, ok := guardCandidateEvidence(context.Background(), guardCapture{data: "1\t1\t" + literal + "\x00"}, nil)
	if !ok {
		t.Fatal("inventory unavailable for a tabbed literal path")
	}
	if len(paths) != 1 || paths[0] != literal {
		t.Fatalf("paths = %q, want exactly %q", paths, literal)
	}
}

// TestGuardCandidatePathsCommandShape pins the one bounded read-only Git
// command: --numstat -z against the verified base, with renames, submodules,
// external diff and text conversion disabled, the collector's config
// overrides, no pathspec and no replacement objects.
func TestGuardCandidatePathsCommandShape(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Stdout: "1\t1\tx.go\x00"}}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin
	base := strings.Repeat("a", 40)
	baseline := guardDispatchBaseline{worktree: root, base: base}
	paths, ok := guardCandidatePaths(context.Background(), env, baseline)
	if !ok || !reflect.DeepEqual(paths, []string{"x.go"}) {
		t.Fatalf("candidates = %#v, available = %t; want [x.go] and available", paths, ok)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "git.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"--no-replace-objects",
		"-C", root,
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"-c", "diff.autoRefreshIndex=false",
		"diff",
		"--numstat",
		"-z",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		base,
		"--",
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, want) {
		t.Fatalf("calls = %d %#v, want one %#v", len(calls), calls, want)
	}
}

// fakeGuardGitEnv installs a fake Git answering every command with stdout and
// code, and returns the isolated environment and a baseline rooted at it.
func fakeGuardGitEnv(t *testing.T, stdout string, code int) (platform.Env, guardDispatchBaseline) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Stdout: stdout, Code: code}}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin
	return env, guardDispatchBaseline{worktree: root, base: strings.Repeat("a", 40)}
}

// TestGuardCandidatePathsUnavailable pins the refused inventory states: a
// failed command, a canceled context, an unterminated stream, malformed
// records and invalid relative paths expose no paths, while the valid control
// does. The binary control stays available with no candidates.
func TestGuardCandidatePathsUnavailable(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	oversized := strings.Repeat("1\t1\tx.go\x00", guardPatchLimit/9+1)
	tests := []struct {
		name   string
		stdout string
		code   int
		ctx    context.Context
	}{
		{name: "failed command", stdout: "1\t1\tx.go\x00", code: 3, ctx: context.Background()},
		{name: "canceled context", stdout: "1\t1\tx.go\x00", ctx: canceled},
		{name: "missing final terminator", stdout: "1\t1\tx.go", ctx: context.Background()},
		{name: "oversized output", stdout: oversized, ctx: context.Background()},
		{name: "empty record", stdout: "\x00", ctx: context.Background()},
		{name: "missing path", stdout: "1\tx.go\x00", ctx: context.Background()},
		{name: "malformed added count", stdout: "x\t1\tx.go\x00", ctx: context.Background()},
		{name: "mixed binary counts", stdout: "-\t1\tx.go\x00", ctx: context.Background()},
		{name: "overflowing count", stdout: "99999999999999999999999999\t1\tx.go\x00", ctx: context.Background()},
		{name: "empty path", stdout: "1\t1\t\x00", ctx: context.Background()},
		{name: "absolute path", stdout: "1\t1\t/abs.go\x00", ctx: context.Background()},
		{name: "escaping path", stdout: "1\t1\t../out.go\x00", ctx: context.Background()},
		{name: "backslash escaping path", stdout: "1\t1\t..\\out.go\x00", ctx: context.Background()},
		{name: "drive path", stdout: "1\t1\tC:/out.go\x00", ctx: context.Background()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, baseline := fakeGuardGitEnv(t, tc.stdout, tc.code)
			paths, ok := guardCandidatePaths(tc.ctx, env, baseline)
			if ok || paths != nil {
				t.Fatalf("paths = %#v, available = %t; want none and unavailable", paths, ok)
			}
		})
	}
	t.Run("valid control", func(t *testing.T) {
		env, baseline := fakeGuardGitEnv(t, "1\t0\ta.go\x001\t2\tb.go\x00", 0)
		paths, ok := guardCandidatePaths(context.Background(), env, baseline)
		if !ok || !reflect.DeepEqual(paths, []string{"b.go"}) {
			t.Fatalf("paths = %#v, available = %t; want [b.go] and available", paths, ok)
		}
	})
	t.Run("binary control", func(t *testing.T) {
		env, baseline := fakeGuardGitEnv(t, "-\t-\tx.dat\x00", 0)
		paths, ok := guardCandidatePaths(context.Background(), env, baseline)
		if !ok || len(paths) != 0 {
			t.Fatalf("paths = %#v, available = %t; want none and available", paths, ok)
		}
	})
}

// expireAfterLiveChecksContext reports live for the first live Err calls and
// expired from the next one on: it stands for a deadline that fires at a
// chosen check, which no sleep needs to reproduce. F1.1 uses it with live=2
// so the context is live at command-result admission and the post-parse check
// and expires at the check after selection.
type expireAfterLiveChecksContext struct {
	context.Context
	live   int
	checks int
}

func (c *expireAfterLiveChecksContext) Err() error {
	c.checks++
	if c.checks > c.live {
		return context.DeadlineExceeded
	}
	return nil
}

// TestGuardCandidatePathsEvidenceDecision pins the shared decision
// deterministically: only a successful process exit, a normal EOF drain, an
// in-cap stream, a live context before and after parsing, after selection and
// a complete numstat sequence supply evidence. A read error after a valid
// prefix, an already-canceled acceptance, a context that expires during
// parsing or during selection, a failed process, an overrun and an
// unterminated stream are decided without any select race.
func TestGuardCandidatePathsEvidenceDecision(t *testing.T) {
	const valid = "1\t2\tb.go\x001\t0\ta.go\x00"
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		capture guardCapture
		dirty   []string
		want    []string
		wantOK  bool
	}{
		{name: "complete inventory", ctx: context.Background(), capture: guardCapture{data: valid}, want: []string{"b.go"}, wantOK: true},
		{name: "pre-dirty path excluded", ctx: context.Background(), capture: guardCapture{data: valid}, dirty: []string{"b.go"}, want: []string{}, wantOK: true},
		{name: "binary entry excluded", ctx: context.Background(), capture: guardCapture{data: "-\t-\tx.dat\x00"}, want: []string{}, wantOK: true},
		{name: "non-EOF drain error after a valid prefix", ctx: context.Background(), capture: guardCapture{data: valid, readErr: errors.New("read: input/output error")}, wantOK: false},
		{name: "already-canceled acceptance", ctx: canceled, capture: guardCapture{data: valid}, wantOK: false},
		{name: "context expires during parsing", ctx: &expireAfterCheckContext{Context: context.Background()}, capture: guardCapture{data: valid}, wantOK: false},
		{name: "F1.1 deadline expires during selection", ctx: &expireAfterLiveChecksContext{Context: context.Background(), live: 2}, capture: guardCapture{data: valid}, wantOK: false},
		{name: "failed process with a complete inventory", ctx: context.Background(), capture: guardCapture{data: valid, waitErr: errors.New("exit status 1")}, wantOK: false},
		{name: "oversize output", ctx: context.Background(), capture: guardCapture{data: valid, over: true}, wantOK: false},
		{name: "missing final terminator", ctx: context.Background(), capture: guardCapture{data: "1\t2\tb.go"}, wantOK: false},
		{name: "malformed record", ctx: context.Background(), capture: guardCapture{data: "1\tb.go\x00"}, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			paths, ok := guardCandidateEvidence(tc.ctx, tc.capture, tc.dirty)
			if ok != tc.wantOK {
				t.Fatalf("available = %t, want %t (paths %#v)", ok, tc.wantOK, paths)
			}
			if !reflect.DeepEqual(paths, tc.want) {
				t.Fatalf("paths = %#v, want %#v", paths, tc.want)
			}
		})
	}
}
