package gittree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// collectGitFixture is one real Git repository for the collector tests. Git
// is linked into the fixture's own PATH, and HOME, the config sources and
// TMPDIR are the fixture root, so the host's Git configuration never leaks in.
type collectGitFixture struct {
	root string
	tree string
	base string
	git  string
	env  platform.Env
}

func newCollectGitFixture(t *testing.T, files map[string]string) *collectGitFixture {
	t.Helper()
	host, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bin, filepath.Base(host))
	if err := os.Symlink(host, target); err != nil {
		raw, readErr := os.ReadFile(host)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if writeErr := os.WriteFile(target, raw, 0o755); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	tree := filepath.Join(root, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &collectGitFixture{
		root: root,
		tree: tree,
		git:  target,
		env: platform.Env{
			"PATH":                bin,
			"HOME":                root,
			"USERPROFILE":         root,
			"XDG_CONFIG_HOME":     root,
			"TMPDIR":              root,
			"GIT_CONFIG_NOSYSTEM": "1",
			"GIT_CONFIG_GLOBAL":   os.DevNull,
			"GIT_AUTHOR_NAME":     "Fixture",
			"GIT_AUTHOR_EMAIL":    "fixture@example.invalid",
			"GIT_COMMITTER_NAME":  "Fixture",
			"GIT_COMMITTER_EMAIL": "fixture@example.invalid",
		},
	}
	f.run(t, "init", "-q")
	for name, content := range files {
		f.write(t, name, content)
	}
	f.run(t, "add", "-A")
	f.run(t, "commit", "-q", "-m", "base")
	f.base = f.run(t, "rev-parse", "HEAD")
	return f
}

func (f *collectGitFixture) run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(f.git, append([]string{"-C", f.tree}, args...)...)
	cmd.Env = f.env.List()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *collectGitFixture) write(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(f.tree, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCollectRemovedBehaviorGuardsRealGit reads a tracked workflow removal
// through real Git: the exact old line and category come from the zero-context
// patch, and hostile repository selectors in the environment neither redirect
// the worktree nor the index.
func TestCollectRemovedBehaviorGuardsRealGit(t *testing.T) {
	const workflow = ".github/workflows/ci.yml"
	base := "name: ci\non: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - if: ${{ always() }}\n        run: echo kept\n      - run: make test\n"
	f := newCollectGitFixture(t, map[string]string{workflow: base})
	// The guard is old-side line 7; removing it leaves the following line.
	f.write(t, workflow, strings.Replace(base, "      - if: ${{ always() }}\n", "", 1))
	hostile := platform.Env{}
	for k, v := range f.env {
		hostile[k] = v
	}
	hostile["GIT_DIR"] = filepath.Join(f.root, "hostile.git")
	hostile["GIT_WORK_TREE"] = filepath.Join(f.root, "hostile-tree")
	hostile["GIT_INDEX_FILE"] = filepath.Join(f.root, "hostile-index")
	removals, ok := collectGuardRemovals(context.Background(), hostile, f.tree, f.base, workflow)
	if !ok {
		t.Fatal("collector reported no evidence")
	}
	want := []removedGuard{{oldLine: 7, category: guardAlways}}
	if !reflect.DeepEqual(removals, want) {
		t.Fatalf("removals = %#v, want %#v", removals, want)
	}
}

// TestCollectRemovedBehaviorGuardsLiteralPath reads a path with glob syntax
// beside a similarly named file through real Git: literal pathspec mode keeps
// the patch single-file, while a glob interpretation would match both files
// and be refused as multi-file.
func TestCollectRemovedBehaviorGuardsLiteralPath(t *testing.T) {
	const globbed = "src/a[1].go"
	const sibling = "src/a1.go"
	source := "package a\n\nfunc x() {\n\tif err != nil {\n\t\treturn\n\t}\n}\n"
	f := newCollectGitFixture(t, map[string]string{globbed: source, sibling: source})
	changed := strings.Replace(source, "\tif err != nil {\n", "", 1)
	f.write(t, globbed, changed)
	f.write(t, sibling, changed)
	removals, ok := collectGuardRemovals(context.Background(), f.env, f.tree, f.base, globbed)
	if !ok {
		t.Fatal("collector reported no evidence")
	}
	want := []removedGuard{{oldLine: 4, category: guardGoIf}}
	if !reflect.DeepEqual(removals, want) {
		t.Fatalf("removals = %#v, want %#v", removals, want)
	}
}

// TestCollectRemovedBehaviorGuardsEmptyPatch distinguishes a successful empty
// patch (available, no removals) from unavailable evidence.
func TestCollectRemovedBehaviorGuardsEmptyPatch(t *testing.T) {
	f := newCollectGitFixture(t, map[string]string{"src/a.go": "package a\n"})
	removals, ok := collectGuardRemovals(context.Background(), f.env, f.tree, f.base, "src/a.go")
	if !ok {
		t.Fatal("collector reported no evidence for an empty patch")
	}
	if len(removals) != 0 {
		t.Fatalf("removals = %#v, want none", removals)
	}
}

// completeGuardPatch builds a single-file patch of exactly limit bytes whose
// hunks are complete and whose first hunk removes a Go if guard on old line 2.
// The returned second patch is the same prefix followed by more bytes, so the
// prefix alone is valid evidence and only the overrun makes the whole
// unavailable.
func completeGuardPatch(t *testing.T, limit int) (prefix, oversized string) {
	t.Helper()
	head := "diff --git a/x.go b/x.go\n" +
		"--- a/x.go\n" +
		"+++ b/x.go\n" +
		"@@ -1,2 +1,1 @@\n" +
		" package x\n" +
		"-if err != nil {\n"
	const padLine = 64
	for count := (limit - len(head)) / padLine; count > 0; count-- {
		header := fmt.Sprintf("@@ -3,%d +2,%d @@\n", count, count)
		rest := limit - len(head) - len(header)
		last := rest - (count-1)*padLine
		if last < 3 {
			continue
		}
		var pad strings.Builder
		for i := 0; i < count-1; i++ {
			pad.WriteString(" " + strings.Repeat("x", padLine-2) + "\n")
		}
		pad.WriteString(" " + strings.Repeat("x", last-2) + "\n")
		prefix = head + header + pad.String()
		if len(prefix) != limit {
			continue
		}
		return prefix, prefix + "+trailing\n"
	}
	t.Fatalf("no padding hunk fills %d bytes", limit)
	return "", ""
}

// TestCollectRemovedBehaviorGuardsOversizedPrefix exercises the byte cap at a
// hunk boundary: the complete valid prefix at the truncation point would
// furnish a removal claim, so the overrun alone must make the evidence
// unavailable.
func TestCollectRemovedBehaviorGuardsOversizedPrefix(t *testing.T) {
	prefix, oversized := completeGuardPatch(t, guardPatchLimit)
	tests := []struct {
		name   string
		stdout string
		want   []removedGuard
		wantOK bool
	}{
		{name: "exact limit is complete evidence", stdout: prefix, want: []removedGuard{{oldLine: 2, category: guardGoIf}}, wantOK: true},
		{name: "one byte over is unavailable", stdout: oversized, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Stdout: tc.stdout}}); err != nil {
				t.Fatal(err)
			}
			env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
			testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
			env["PATH"] = bin
			removals, ok := collectGuardRemovals(context.Background(), env, root, strings.Repeat("a", 40), "x.go")
			if ok != tc.wantOK {
				t.Fatalf("available = %t, want %t (removals %#v)", ok, tc.wantOK, removals)
			}
			if !reflect.DeepEqual(removals, tc.want) {
				t.Fatalf("removals = %#v, want %#v", removals, tc.want)
			}
		})
	}
}

// TestCollectRemovedBehaviorGuardsUnavailable pins the failure states: a
// failed command, a canceled context, an incomplete patch, a multi-file patch
// and binary output all expose no removals, while the same valid output does
// when the command succeeds.
func TestCollectRemovedBehaviorGuardsUnavailable(t *testing.T) {
	valid := patchText(
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,2 +1,1 @@",
		" package x",
		"-if err != nil {",
	)
	multi := patchText(
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,2 +1,1 @@",
		" package x",
		"-if err != nil {",
		"diff --git a/y.go b/y.go",
		"--- a/y.go",
		"+++ b/y.go",
		"@@ -1,2 +1,1 @@",
		" package y",
		"-if err != nil {",
	)
	incomplete := patchText(
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,5 +1,4 @@",
		" package x",
		"-if err != nil {",
	)
	binary := patchText(
		"diff --git a/x.png b/x.png",
		"Binary files a/x.png and b/x.png differ",
	)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name   string
		stdout string
		code   int
		ctx    context.Context
	}{
		{name: "failed command", stdout: valid, code: 3, ctx: context.Background()},
		{name: "canceled context", stdout: valid, ctx: canceled},
		{name: "incomplete patch", stdout: incomplete, ctx: context.Background()},
		{name: "multi-file patch", stdout: multi, ctx: context.Background()},
		{name: "binary output", stdout: binary, ctx: context.Background()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Stdout: tc.stdout, Code: tc.code}}); err != nil {
				t.Fatal(err)
			}
			env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
			testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
			env["PATH"] = bin
			removals, ok := collectGuardRemovals(tc.ctx, env, root, strings.Repeat("a", 40), "x.go")
			if ok || removals != nil {
				t.Fatalf("removals = %#v, available = %t; want none and unavailable", removals, ok)
			}
		})
	}
	// The control: the same valid output from a successful command is
	// evidence, so each failure above is decided by its own state.
	t.Run("successful control", func(t *testing.T) {
		root := t.TempDir()
		bin := filepath.Join(root, "bin")
		if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Stdout: valid}}); err != nil {
			t.Fatal(err)
		}
		env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
		testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
		env["PATH"] = bin
		removals, ok := collectGuardRemovals(context.Background(), env, root, strings.Repeat("a", 40), "x.go")
		want := []removedGuard{{oldLine: 2, category: guardGoIf}}
		if !ok || !reflect.DeepEqual(removals, want) {
			t.Fatalf("removals = %#v, available = %t; want %#v and available", removals, ok, want)
		}
	})
}

// collectPipeFixtureSource is the inherited-pipe fixture: it stands in for
// Git, writes one valid single-file patch with a removed Go guard, starts a
// helper that inherits stdout and keeps it open for a bounded hold, and
// records readiness and closure in files independent of stdout. Mode "exit"
// returns at once; mode "wait" stays alive (bounded) until the collector's
// cancellation kills it.
const collectPipeFixtureSource = `package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	mode := os.Getenv("SOHO_COLLECT_FIXTURE_MODE")
	dir := os.Getenv("SOHO_COLLECT_FIXTURE_DIR")
	hold, _ := time.ParseDuration(os.Getenv("SOHO_COLLECT_FIXTURE_HOLD"))
	if mode == "holder" {
		_ = os.WriteFile(dir+"/holder.started", []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o600)
		time.Sleep(hold)
		_ = os.WriteFile(dir+"/holder.closed", []byte(strconv.FormatInt(time.Now().UnixNano(), 10)), 0o600)
		return
	}
	fmt.Fprint(os.Stdout, "diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,1 @@\n package x\n-if err != nil {\n")
	holder := exec.Command(os.Args[0])
	holder.Env = append(os.Environ(), "SOHO_COLLECT_FIXTURE_MODE=holder")
	holder.Stdout = os.Stdout
	if err := holder.Start(); err != nil {
		os.Exit(1)
	}
	// Readiness is proved before the direct process exits or waits, so the
	// test never races the helper's start.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(dir + "/holder.started"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			os.Exit(1)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if mode == "wait" {
		time.Sleep(20 * time.Second)
	}
}
`

// The inherited-pipe bounds: the caller deadline is well inside the holder's
// hold, so a collector that waits for the holder is distinguishable from one
// that stops at the deadline.
const (
	collectPipeCallerDeadline = 1500 * time.Millisecond
	collectPipeHold           = 5 * time.Second
)

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// withoutGOFLAGS drops GOFLAGS case-insensitively for the fixture build, the
// way the platform fixtures do: a caller's flags must not change the helper.
func withoutGOFLAGS(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(key, "GOFLAGS") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// collectPipeFixtureExe builds the inherited-pipe fixture once per test into
// the test's temporary directory, which the testing package removes.
func collectPipeFixtureExe(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "collectpipefixture.go")
	if err := os.WriteFile(src, []byte(collectPipeFixtureSource), 0o600); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "gitfixture"+exeSuffix())
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Minute)
	defer stop()
	build := exec.CommandContext(ctx, "go", "build", "-o", exe, src)
	build.Env = withoutGOFLAGS(testutil.CleanEnv(t))
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build inherited-pipe fixture: %v: %s", err, out)
	}
	return exe
}

// waitCollectPipeFile polls for one fixture receipt until it exists or bound
// passes.
func waitCollectPipeFile(t *testing.T, path string, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear within %s", filepath.Base(path), bound)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCollectRemovedBehaviorGuardsInheritedPipe proves the deadline bounds
// stdout draining, not only the direct process: the fixture writes a valid
// patch and leaves the pipe held by its own helper. The collector must return
// unavailable at the caller deadline, before the holder's independent close.
func TestCollectRemovedBehaviorGuardsInheritedPipe(t *testing.T) {
	exe := collectPipeFixtureExe(t)
	for _, mode := range []string{"exit", "wait"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "bin")
			if err := os.MkdirAll(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			install := filepath.Join(bin, "git"+exeSuffix())
			if err := os.Symlink(exe, install); err != nil {
				raw, readErr := os.ReadFile(exe)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if writeErr := os.WriteFile(install, raw, 0o755); writeErr != nil {
					t.Fatal(writeErr)
				}
			}
			started := filepath.Join(dir, "holder.started")
			closed := filepath.Join(dir, "holder.closed")
			// The holder has a bounded lifetime; wait for its own close so a
			// failing assertion never leaves a fixture process behind.
			t.Cleanup(func() {
				if _, err := os.Stat(started); err != nil {
					return
				}
				deadline := time.Now().Add(collectPipeHold + 10*time.Second)
				for {
					if _, err := os.Stat(closed); err == nil {
						return
					}
					if time.Now().After(deadline) {
						t.Errorf("the fixture holder did not close within its bound")
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
			env := platform.Env{
				"PATH":                      bin,
				"HOME":                      dir,
				"USERPROFILE":               dir,
				"XDG_CONFIG_HOME":           dir,
				"TMPDIR":                    dir,
				"SOHO_COLLECT_FIXTURE_MODE": mode,
				"SOHO_COLLECT_FIXTURE_DIR":  dir,
				"SOHO_COLLECT_FIXTURE_HOLD": collectPipeHold.String(),
			}
			ctx, cancel := context.WithTimeout(context.Background(), collectPipeCallerDeadline)
			defer cancel()
			start := time.Now()
			removals, ok := collectGuardRemovals(ctx, env, dir, strings.Repeat("a", 40), "x.go")
			elapsed := time.Since(start)
			returned := time.Now()
			t.Logf("collector returned at +%s: available=%t removals=%d", elapsed, ok, len(removals))
			if ok || removals != nil {
				t.Fatalf("available = %t removals = %#v; a valid prefix held by an inherited pipe is not evidence", ok, removals)
			}
			if elapsed >= collectPipeHold/2 {
				t.Fatalf("collector returned at +%s, not at the caller deadline; it waited for the holder", elapsed)
			}
			waitCollectPipeFile(t, started, 5*time.Second)
			raw, err := os.ReadFile(started)
			if err != nil {
				t.Fatal(err)
			}
			startedAt, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if startedAt > returned.UnixNano() {
				t.Fatalf("holder started after the collector returned: started %d > returned %d", startedAt, returned.UnixNano())
			}
			if _, err := os.Stat(closed); err == nil {
				t.Fatalf("collector returned after the holder's independent close")
			}
			waitCollectPipeFile(t, closed, collectPipeHold+10*time.Second)
		})
	}
}

// TestCollectRemovedBehaviorGuardsEvidenceDecision pins the shared decision
// deterministically: only a successful process exit, a normal EOF drain, an
// in-cap patch, a live context and a complete single-file patch supply
// evidence. A read error after a valid prefix and an already-canceled
// acceptance path are decided without any select race.
func TestCollectRemovedBehaviorGuardsEvidenceDecision(t *testing.T) {
	valid := patchText(
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,2 +1,1 @@",
		" package x",
		"-if err != nil {",
	)
	want := []removedGuard{{oldLine: 2, category: guardGoIf}}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	incomplete := patchText(
		"diff --git a/x.go b/x.go",
		"--- a/x.go",
		"+++ b/x.go",
		"@@ -1,5 +1,4 @@",
		" package x",
		"-if err != nil {",
	)
	tests := []struct {
		name    string
		ctx     context.Context
		waitErr error
		readErr error
		over    bool
		patch   string
		want    []removedGuard
		wantOK  bool
	}{
		{name: "complete patch", ctx: context.Background(), patch: valid, want: want, wantOK: true},
		{name: "non-EOF drain error after a valid prefix", ctx: context.Background(), readErr: errors.New("read: input/output error"), patch: valid, wantOK: false},
		{name: "already-canceled acceptance", ctx: canceled, patch: valid, wantOK: false},
		{name: "failed process with a complete patch", ctx: context.Background(), waitErr: errors.New("exit status 1"), patch: valid, wantOK: false},
		{name: "oversize patch", ctx: context.Background(), over: true, patch: valid, wantOK: false},
		{name: "incomplete patch", ctx: context.Background(), patch: incomplete, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			removals, ok := guardPatchEvidence(tc.ctx, tc.waitErr, tc.readErr, tc.over, "x.go", tc.patch)
			if ok != tc.wantOK {
				t.Fatalf("available = %t, want %t (removals %#v)", ok, tc.wantOK, removals)
			}
			if !reflect.DeepEqual(removals, tc.want) {
				t.Fatalf("removals = %#v, want %#v", removals, tc.want)
			}
		})
	}
}
