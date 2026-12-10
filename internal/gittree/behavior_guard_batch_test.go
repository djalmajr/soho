package gittree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// guardBatchInventory builds a --numstat -z stream with one modified text
// record per path, each carrying a deletion so every path is a candidate.
func guardBatchInventory(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "1\t1\t%s\x00", p)
	}
	return b.String()
}

// guardBatchGoPatch builds one complete single-file Go patch with removals
// hunks, each deleting one if guard on its own old-side line.
func guardBatchGoPatch(removals int) string {
	var b strings.Builder
	b.WriteString("diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n")
	for i := 0; i < removals; i++ {
		fmt.Fprintf(&b, "@@ -%d,1 +%d,0 @@\n-if err != nil {\n", 2*i+2, 2*i+1)
	}
	return b.String()
}

// guardBatchInventoryArgv is the exact candidate inventory command for a
// baseline rooted at root with commit base.
func guardBatchInventoryArgv(root, base string) []string {
	return []string{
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
}

// guardBatchPatchArgv is the exact literal per-file patch command for one
// candidate path in the same tree and commit.
func guardBatchPatchArgv(root, base, relPath string) []string {
	return []string{
		"--no-replace-objects",
		"-C", root,
		"--literal-pathspecs",
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"diff",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		"--inter-hunk-context=0",
		"-U0",
		base,
		"--",
		relPath,
	}
}

// newGuardBatchFakeGit installs a fake Git with rules in root, and returns the
// isolated environment, a baseline rooted in it, and the config file whose
// call log records every invocation in order.
func newGuardBatchFakeGit(t *testing.T, root string, rules []fakecli.Rule) (platform.Env, guardDispatchBaseline, string) {
	t.Helper()
	bin := filepath.Join(root, "bin")
	if _, err := fakecli.Install(t, bin, "git", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin
	return env, guardDispatchBaseline{worktree: root, base: strings.Repeat("a", 40)}, filepath.Join(bin, "git.json")
}

// readGuardBatchCalls returns the recorded fake Git calls in order; a fake that
// never ran has no call log and is no calls.
func readGuardBatchCalls(t *testing.T, config string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCallsForConfig(config)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

// TestGuardRemovalBatchRealGit proves the normal composition through real Git:
// two literal paths with old-side guards are reported in candidate order with
// their exact path spelling, line and category; a removal on a path dirty at
// dispatch is excluded; a text change without a removed guard yields no group;
// and both an empty inventory and a batch with no guard removals are valid.
func TestGuardRemovalBatchRealGit(t *testing.T) {
	t.Run("mixed candidates", func(t *testing.T) {
		// A space keeps the literal pathspec proof portable: Windows file APIs
		// refuse a tab in a path component, and the tab case is covered by the
		// synthetic inventory in the candidate-path tests.
		const literalPath = "src/lit[1] name.go"
		const goSource = "package lit\n\nfunc x() {\n\tif err != nil {\n\t\treturn\n\t}\n}\n"
		f := newBaselineFixture(t)
		f.repo.write(t, collectWorkflowPath, collectWorkflowBase)
		f.repo.write(t, literalPath, goSource)
		f.repo.write(t, "dirty.txt", "if err != nil {\n\treturn\n}\n")
		f.repo.write(t, "plain.txt", "keep\n")
		f.repo.run(t, "add", "-A")
		f.repo.run(t, "commit", "-q", "-m", "batch base")
		f.head = f.repo.run(t, "rev-parse", "HEAD")
		// Dirty at dispatch: its old content is not reconstructible, so its
		// later removal is not attributed to the task.
		f.repo.write(t, "dirty.txt", "if err != nil {\n")
		f.accepted(t)
		baseline := f.wantBaseline(t, []string{"dirty.txt"})

		f.repo.write(t, collectWorkflowPath, withoutAlwaysGuard(collectWorkflowBase))
		f.repo.write(t, literalPath, strings.Replace(goSource, "\tif err != nil {\n", "", 1))
		f.repo.write(t, "dirty.txt", "")
		f.repo.write(t, "plain.txt", "changed\n")

		groups, ok := collectGuardRemovalBatch(context.Background(), f.repo.env, baseline)
		if !ok {
			t.Fatal("batch unavailable; want a complete audit")
		}
		want := []guardBatchGroup{
			{path: collectWorkflowPath, removals: wantCollectorRemoval},
			{path: literalPath, removals: []removedGuard{{oldLine: 4, category: guardGoIf}}},
		}
		if !reflect.DeepEqual(groups, want) {
			t.Fatalf("groups = %#v, want %#v", groups, want)
		}
	})
	t.Run("empty inventory is available", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		baseline := f.wantBaseline(t, []string{})
		groups, ok := collectGuardRemovalBatch(context.Background(), f.repo.env, baseline)
		if !ok {
			t.Fatal("batch unavailable for a clean worktree")
		}
		if len(groups) != 0 {
			t.Fatalf("groups = %#v, want none", groups)
		}
	})
	t.Run("no guard removals is available", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "plain.txt", "keep\n")
		f.repo.run(t, "add", "-A")
		f.repo.run(t, "commit", "-q", "-m", "plain base")
		f.head = f.repo.run(t, "rev-parse", "HEAD")
		f.accepted(t)
		baseline := f.wantBaseline(t, []string{})
		f.repo.write(t, "plain.txt", "changed\n")
		groups, ok := collectGuardRemovalBatch(context.Background(), f.repo.env, baseline)
		if !ok {
			t.Fatal("batch unavailable; want a complete audit")
		}
		if len(groups) != 0 {
			t.Fatalf("groups = %#v, want none", groups)
		}
	})
}

// TestGuardRemovalBatchFakeFailures drives the existing fake Git fixture
// through an unavailable inventory, a missing patch, a failed patch and a
// failure after a normally parsed first patch: every case refuses the whole
// batch with no partial records, and the recorded call sequence is exact.
func TestGuardRemovalBatchFakeFailures(t *testing.T) {
	t.Run("unavailable inventory launches no patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Code: 3},
			{AnyArgs: true, Stdout: guardBatchGoPatch(1)},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; want none and unavailable", groups, ok)
		}
		calls := readGuardBatchCalls(t, config)
		if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, guardBatchInventoryArgv(root, base)) {
			t.Fatalf("calls = %#v, want only the inventory", calls)
		}
	})
	t.Run("missing patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("x.go")},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; want none and unavailable", groups, ok)
		}
		want := [][]string{guardBatchInventoryArgv(root, base), guardBatchPatchArgv(root, base, "x.go")}
		assertGuardBatchCallOrder(t, config, want)
	})
	t.Run("failed patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("x.go")},
			{Argv: guardBatchPatchArgv(root, base, "x.go"), Stdout: guardBatchGoPatch(1), Code: 3},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; want none and unavailable", groups, ok)
		}
		want := [][]string{guardBatchInventoryArgv(root, base), guardBatchPatchArgv(root, base, "x.go")}
		assertGuardBatchCallOrder(t, config, want)
	})
	t.Run("failure after a parsed patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("a.go", "b.go")},
			{Argv: guardBatchPatchArgv(root, base, "a.go"), Stdout: guardBatchGoPatch(1)},
			{Argv: guardBatchPatchArgv(root, base, "b.go"), Stdout: guardBatchGoPatch(1), Code: 3},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; a later failure must not publish the first patch's records", groups, ok)
		}
		want := [][]string{
			guardBatchInventoryArgv(root, base),
			guardBatchPatchArgv(root, base, "a.go"),
			guardBatchPatchArgv(root, base, "b.go"),
		}
		assertGuardBatchCallOrder(t, config, want)
	})
	t.Run("canceled caller launches no patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("x.go")},
			{Argv: guardBatchPatchArgv(root, base, "x.go"), Stdout: guardBatchGoPatch(1)},
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		groups, ok := collectGuardRemovalBatch(ctx, env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; want none and unavailable", groups, ok)
		}
		for _, call := range readGuardBatchCalls(t, config) {
			if reflect.DeepEqual(call.Argv, guardBatchPatchArgv(root, base, "x.go")) {
				t.Fatalf("a canceled caller still launched a patch: %#v", call.Argv)
			}
		}
	})
	t.Run("caller deadline bounds a patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, _ := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("x.go")},
			{Argv: guardBatchPatchArgv(root, base, "x.go"), Stdout: guardBatchGoPatch(1), Delay: 5000},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		start := time.Now()
		groups, ok := collectGuardRemovalBatch(ctx, env, baseline)
		elapsed := time.Since(start)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; a late result is not evidence", groups, ok)
		}
		if elapsed >= 4*time.Second {
			t.Fatalf("batch returned at +%s, not at the caller's 500ms deadline", elapsed)
		}
	})
}

// assertGuardBatchCallOrder requires the recorded fake Git calls to be exactly
// want, in order.
func assertGuardBatchCallOrder(t *testing.T, config string, want [][]string) {
	t.Helper()
	calls := readGuardBatchCalls(t, config)
	got := make([][]string, len(calls))
	for i, call := range calls {
		got[i] = call.Argv
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %#v, want %#v", got, want)
	}
}

// TestGuardRemovalBatchCaps pins both hard bounds: one path or one removal over
// the cap refuses the whole batch with no prefix and no further Git work, while
// exactly the cap is admissible.
func TestGuardRemovalBatchCaps(t *testing.T) {
	t.Run("path overflow refuses without a patch", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		paths := make([]string, guardBatchMaxPaths+1)
		for i := range paths {
			paths[i] = fmt.Sprintf("p%03d.go", i)
		}
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory(paths...)},
			{AnyArgs: true, Stdout: guardBatchGoPatch(1)},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; an overflow must refuse the batch", groups, ok)
		}
		calls := readGuardBatchCalls(t, config)
		if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, guardBatchInventoryArgv(root, base)) {
			t.Fatalf("calls = %#v, want only the inventory: no patch after a known overflow", calls)
		}
	})
	t.Run("exact path cap is admissible", func(t *testing.T) {
		// Exactly at the cap the first patch must run; its explicit failure
		// makes the batch unavailable without needing every patch to finish,
		// so the case proves path admission, not process throughput.
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		paths := make([]string, guardBatchMaxPaths)
		for i := range paths {
			paths[i] = fmt.Sprintf("p%03d.go", i)
		}
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory(paths...)},
			{Argv: guardBatchPatchArgv(root, base, "p000.go"), Code: 3},
			{AnyArgs: true, Stdout: guardBatchGoPatch(1)},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; want none and unavailable", groups, ok)
		}
		calls := readGuardBatchCalls(t, config)
		if len(calls) < 2 {
			t.Fatalf("calls = %d, want the inventory and then the first literal patch", len(calls))
		}
		want := [][]string{
			guardBatchInventoryArgv(root, base),
			guardBatchPatchArgv(root, base, "p000.go"),
		}
		assertGuardBatchCallOrder(t, config, want)
	})
	t.Run("removal overflow refuses the prefix", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, config := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("a.go", "b.go", "c.go")},
			{Argv: guardBatchPatchArgv(root, base, "a.go"), Stdout: guardBatchGoPatch(64)},
			{Argv: guardBatchPatchArgv(root, base, "b.go"), Stdout: guardBatchGoPatch(65)},
			{Argv: guardBatchPatchArgv(root, base, "c.go"), Stdout: guardBatchGoPatch(1)},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if ok || groups != nil {
			t.Fatalf("groups = %#v, available = %t; an overflow must refuse the batch", groups, ok)
		}
		want := [][]string{
			guardBatchInventoryArgv(root, base),
			guardBatchPatchArgv(root, base, "a.go"),
			guardBatchPatchArgv(root, base, "b.go"),
		}
		assertGuardBatchCallOrder(t, config, want)
	})
	t.Run("exact removal cap is admissible", func(t *testing.T) {
		root := t.TempDir()
		base := strings.Repeat("a", 40)
		env, baseline, _ := newGuardBatchFakeGit(t, root, []fakecli.Rule{
			{Argv: guardBatchInventoryArgv(root, base), Stdout: guardBatchInventory("a.go", "b.go")},
			{Argv: guardBatchPatchArgv(root, base, "a.go"), Stdout: guardBatchGoPatch(64)},
			{Argv: guardBatchPatchArgv(root, base, "b.go"), Stdout: guardBatchGoPatch(64)},
		})
		groups, ok := collectGuardRemovalBatch(context.Background(), env, baseline)
		if !ok {
			t.Fatal("batch unavailable at exactly the removal cap")
		}
		if len(groups) != 2 {
			t.Fatalf("groups = %d, want 2", len(groups))
		}
		if len(groups[0].removals) != 64 || len(groups[1].removals) != 64 {
			t.Fatalf("group removals = %d, %d, want 64 each", len(groups[0].removals), len(groups[1].removals))
		}
		if groups[0].path != "a.go" || groups[1].path != "b.go" {
			t.Fatalf("group paths = %q, %q; want candidate order a.go, b.go", groups[0].path, groups[1].path)
		}
	})
}
