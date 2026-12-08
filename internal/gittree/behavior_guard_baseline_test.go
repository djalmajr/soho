package gittree

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// baselineFixture is one real Git repository, built by the collector fixture,
// whose tree is recorded by its physical spelling (Git's own --show-toplevel),
// plus the exact dispatch sidecar the baseline reader is given.
type baselineFixture struct {
	repo    *collectGitFixture
	tree    string
	head    string
	sidecar string
}

func newBaselineFixture(t *testing.T) *baselineFixture {
	t.Helper()
	repo := newCollectGitFixture(t, map[string]string{
		"README.md": "readme\n",
		"src/a.go":  "package a\n",
	})
	tree, err := filepath.EvalSymlinks(repo.tree)
	if err != nil {
		t.Fatal(err)
	}
	repo.tree = tree
	return &baselineFixture{
		repo:    repo,
		tree:    tree,
		head:    repo.base,
		sidecar: filepath.Join(repo.root, "state", "briefs", "worker.dispatch.json"),
	}
}

func baselineWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fields is the metadata of an accepted edit-role dispatch without a snapshot.
func (f *baselineFixture) fields() *jsonjs.Object {
	return jsonjs.O(
		"version", 1,
		"submission", "accepted",
		"role", "implementer",
		"git_tree", f.tree,
		"git_head", f.head,
		"git_branch", "main",
	)
}

func (f *baselineFixture) write(t *testing.T, o *jsonjs.Object) string {
	t.Helper()
	baselineWrite(t, f.sidecar, jsonjs.Stringify(o)+"\n")
	return f.sidecar
}

// baselineSnapshot captures the existing dispatch snapshot of one tree.
func baselineSnapshot(t *testing.T, env platform.Env, tree string) *jsonjs.Object {
	t.Helper()
	fields := Snapshot(env, tree)
	if fields == nil {
		t.Fatal("fixture snapshot unavailable")
	}
	value, ok := fields.Get("git_snapshot")
	if !ok {
		t.Fatal("fixture snapshot has no dirty-path object")
	}
	snapshot, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("fixture snapshot = %T, want object", value)
	}
	return snapshot
}

// accepted writes an accepted sidecar with the worktree snapshot inline, the
// legacy/default representation, and returns the sidecar object for edits.
func (f *baselineFixture) accepted(t *testing.T) *jsonjs.Object {
	t.Helper()
	o := f.fields()
	o.Set("git_snapshot", baselineSnapshot(t, f.repo.env, f.tree))
	f.write(t, o)
	return o
}

// external writes an accepted sidecar and lets Preserve store the snapshot in
// the companion file, the representation new dispatches use.
func (f *baselineFixture) external(t *testing.T) *jsonjs.Object {
	t.Helper()
	o := f.fields()
	f.write(t, o)
	Preserve(f.sidecar, Snapshot(f.repo.env, f.tree))
	return o
}

func (f *baselineFixture) read(t *testing.T) (guardDispatchBaseline, bool) {
	t.Helper()
	return readGuardDispatchBaseline(context.Background(), f.sidecar, f.repo.env)
}

func (f *baselineFixture) wantBaseline(t *testing.T, dirty []string) guardDispatchBaseline {
	t.Helper()
	got, ok := f.read(t)
	if !ok {
		t.Fatalf("baseline unavailable; want worktree %s base %s dirty %v", f.tree, f.head, dirty)
	}
	if got.worktree != f.tree || got.base != f.head {
		t.Fatalf("baseline = %+v, want worktree %s base %s", got, f.tree, f.head)
	}
	if !reflect.DeepEqual(got.dirty, dirty) {
		t.Fatalf("dirty = %v, want %v", got.dirty, dirty)
	}
	return got
}

func (f *baselineFixture) wantUnavailable(t *testing.T) {
	t.Helper()
	got, ok := f.read(t)
	if ok {
		t.Fatalf("baseline admitted: %+v", got)
	}
	if !reflect.DeepEqual(got, guardDispatchBaseline{}) {
		t.Fatalf("unavailable baseline is not zero: %+v", got)
	}
}

// TestBehaviorGuardDispatchBaselineAdmission covers the admitted snapshot
// forms and the exact dispatch-time path list: inline and external
// representations, a present empty snapshot as a clean baseline, and a path
// that was already dirty at dispatch staying exact when it is edited again.
func TestBehaviorGuardDispatchBaselineAdmission(t *testing.T) {
	t.Run("inline snapshot", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "README.md", "dirty at dispatch\n")
		f.accepted(t)
		f.wantBaseline(t, []string{"README.md"})
	})
	t.Run("external snapshot", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "README.md", "dirty at dispatch\n")
		f.external(t)
		f.wantBaseline(t, []string{"README.md"})
	})
	t.Run("empty inline snapshot is clean", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		f.wantBaseline(t, []string{})
	})
	t.Run("empty external snapshot is clean", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.external(t)
		f.wantBaseline(t, []string{})
	})
	t.Run("pre-existing dirty path stays exact after later edits", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "README.md", "dirty at dispatch\n")
		f.accepted(t)
		// Edited again, and a clean path edited after dispatch: the baseline
		// is the recorded snapshot, not what is dirty now.
		f.repo.write(t, "README.md", "edited again\n")
		f.repo.write(t, "src/a.go", "edited after dispatch\n")
		f.wantBaseline(t, []string{"README.md"})
	})
	t.Run("multiple paths are sorted", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "src/a.go", "dirty a\n")
		f.repo.write(t, "README.md", "dirty readme\n")
		f.accepted(t)
		f.wantBaseline(t, []string{"README.md", "src/a.go"})
	})
}

// TestBehaviorGuardDispatchBaselineUnavailable covers the refused metadata
// states: missing, attempted, non-edit, malformed, over-limit and incomplete
// all yield the zero baseline, never a partial one.
func TestBehaviorGuardDispatchBaselineUnavailable(t *testing.T) {
	edit := func(name string, change func(*baselineFixture, *jsonjs.Object)) {
		t.Run(name, func(t *testing.T) {
			f := newBaselineFixture(t)
			o := f.accepted(t)
			change(f, o)
			f.write(t, o)
			f.wantUnavailable(t)
		})
	}
	edit("missing submission", func(_ *baselineFixture, o *jsonjs.Object) { o.Delete("submission") })
	edit("attempted submission", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("submission", "attempted") })
	edit("failed submission", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("submission", "failed") })
	edit("non-string submission", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("submission", 1) })
	edit("read-only role", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("role", "reviewer") })
	edit("missing role", func(_ *baselineFixture, o *jsonjs.Object) { o.Delete("role") })
	edit("missing tree", func(_ *baselineFixture, o *jsonjs.Object) { o.Delete("git_tree") })
	edit("relative tree", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("git_tree", "tree") })
	edit("missing head", func(_ *baselineFixture, o *jsonjs.Object) { o.Delete("git_head") })
	edit("short head", func(f *baselineFixture, o *jsonjs.Object) { o.Set("git_head", f.head[:12]) })
	edit("branch name head", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("git_head", "main") })
	edit("snapshot is not an object", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("git_snapshot", "dirty") })
	edit("snapshot with a non-string entry", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("git_snapshot", jsonjs.O("README.md", 5)) })
	edit("snapshot with a null entry", func(_ *baselineFixture, o *jsonjs.Object) { o.Set("git_snapshot", jsonjs.O("README.md", nil)) })

	t.Run("missing sidecar", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.wantUnavailable(t)
	})
	t.Run("invalid sidecar JSON", func(t *testing.T) {
		f := newBaselineFixture(t)
		baselineWrite(t, f.sidecar, "{not json")
		f.wantUnavailable(t)
	})
	t.Run("missing snapshot", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.write(t, f.fields())
		f.wantUnavailable(t)
	})
	t.Run("snapshot marker without companion", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.fields()
		o.Set("git_snapshot_file", true)
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("sidecar over the inspection cap", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.fields()
		o.Set("note", strings.Repeat("x", int(sidecarInspectLimit)))
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("external snapshot over the read cap", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.fields()
		o.Set("git_snapshot_file", true)
		f.write(t, o)
		baselineWrite(t, f.sidecar+".snapshot", `{"a":"`+strings.Repeat("x", int(snapshotReadLimit))+`"}`)
		f.wantUnavailable(t)
	})
}

// TestBehaviorGuardDispatchBaselineWorktree covers the recorded-directory
// identity: the tree must be the worktree root Git reports (a subdirectory or
// a plain directory is refused), while a linked worktree and an equivalent
// separator spelling are admitted.
func TestBehaviorGuardDispatchBaselineWorktree(t *testing.T) {
	t.Run("subdirectory", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		o.Set("git_tree", filepath.Join(f.tree, "src"))
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("not a worktree", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		plain := filepath.Join(f.repo.root, "plain")
		if err := os.MkdirAll(plain, 0o755); err != nil {
			t.Fatal(err)
		}
		o.Set("git_tree", plain)
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("recorded path is a file", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		o.Set("git_tree", filepath.Join(f.tree, "README.md"))
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("missing directory", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		o.Set("git_tree", filepath.Join(f.repo.root, "absent"))
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("linked worktree root", func(t *testing.T) {
		f := newBaselineFixture(t)
		linked := filepath.Join(f.repo.root, "linked")
		f.repo.run(t, "worktree", "add", "-q", "-b", "linked-branch", linked, f.head)
		tree, err := filepath.EvalSymlinks(linked)
		if err != nil {
			t.Fatal(err)
		}
		f.tree = tree
		o := f.fields()
		o.Set("git_snapshot", baselineSnapshot(t, f.repo.env, tree))
		f.write(t, o)
		f.wantBaseline(t, []string{})
	})
	t.Run("equivalent separator spelling", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		f.tree += string(filepath.Separator)
		o.Set("git_tree", f.tree)
		f.write(t, o)
		f.wantBaseline(t, []string{})
	})
}

// TestBehaviorGuardDispatchBaselineHead covers the commit identity: a moved
// HEAD is refused (it can include intervening commits), a detached HEAD at the
// recorded commit is preserved, and an id that is not itself a commit (a tree,
// or a tag that only peels to one) is refused.
func TestBehaviorGuardDispatchBaselineHead(t *testing.T) {
	t.Run("moved", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		f.repo.write(t, "README.md", "moved\n")
		f.repo.run(t, "commit", "-q", "-am", "moved")
		f.wantUnavailable(t)
	})
	t.Run("detached at the recorded commit", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		f.repo.run(t, "checkout", "-q", "--detach", f.head)
		f.wantBaseline(t, []string{})
	})
	t.Run("recorded object is a tree", func(t *testing.T) {
		f := newBaselineFixture(t)
		o := f.accepted(t)
		o.Set("git_head", f.repo.run(t, "rev-parse", "HEAD^{tree}"))
		f.write(t, o)
		f.wantUnavailable(t)
	})
	t.Run("recorded object is a tag", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.run(t, "tag", "-a", "-m", "pinned", "baseline-tag")
		o := f.accepted(t)
		o.Set("git_head", f.repo.run(t, "rev-parse", "baseline-tag"))
		f.write(t, o)
		f.wantUnavailable(t)
	})
}

// TestBehaviorGuardDispatchBaselineIsolation proves the probes ignore
// inherited repository selectors and replacement objects: they run with the
// collector's isolated environment and --no-replace-objects.
func TestBehaviorGuardDispatchBaselineIsolation(t *testing.T) {
	t.Run("hostile repository selectors", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		hostile := f.repo.env.Clone()
		hostile["GIT_DIR"] = filepath.Join(f.repo.root, "hostile.git")
		hostile["GIT_WORK_TREE"] = filepath.Join(f.repo.root, "hostile-tree")
		hostile["GIT_INDEX_FILE"] = filepath.Join(f.repo.root, "hostile-index")
		hostile["GIT_OBJECT_DIRECTORY"] = filepath.Join(f.repo.root, "hostile-objects")
		before := hostile.Clone()
		got, ok := readGuardDispatchBaseline(context.Background(), f.sidecar, hostile)
		if !ok {
			t.Fatal("hostile selectors suppressed the baseline")
		}
		if got.worktree != f.tree || got.base != f.head {
			t.Fatalf("baseline = %+v, want worktree %s base %s", got, f.tree, f.head)
		}
		if !reflect.DeepEqual(hostile, before) {
			t.Fatalf("caller environment changed: %#v -> %#v", before, hostile)
		}
	})
	t.Run("replacement objects", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.accepted(t)
		f.repo.write(t, "README.md", "replacement\n")
		f.repo.run(t, "commit", "-q", "-am", "replacement")
		other := f.repo.run(t, "rev-parse", "HEAD")
		f.repo.run(t, "checkout", "-q", "--detach", f.head)
		f.repo.run(t, "replace", f.head, other)
		f.wantBaseline(t, []string{})
	})
}

// TestBehaviorGuardDispatchBaselineWriter drives the real writer instead of a
// hand-built sidecar: Snapshot captures the worktree and Preserve persists it
// exactly as dispatch does (dispatchCaptureGit calls both), and the baseline
// reader is fed only the sidecar and companion they produced. The size cap is
// the writer's own mutable cap, lowered around one sequential fixture and
// restored by cleanup, so the over-limit shape is what Snapshot actually
// returns, never edited JSON.
func TestBehaviorGuardDispatchBaselineWriter(t *testing.T) {
	capBefore := SnapshotMaxBytes
	t.Run("preserved snapshot reaches the baseline", func(t *testing.T) {
		f := newBaselineFixture(t)
		f.repo.write(t, "README.md", "dirty at dispatch\n")
		fields := Snapshot(f.repo.env, f.tree)
		if fields == nil {
			t.Fatal("writer snapshot unavailable")
		}
		if over, _ := fields.Get("git_snapshot_over_limit"); over == true {
			t.Fatal("writer capped a snapshot that fits")
		}
		value, ok := fields.Get("git_snapshot")
		written, isObject := value.(*jsonjs.Object)
		if !ok || !isObject {
			t.Fatalf("writer snapshot = %v (%T), want a dirty-path object", value, value)
		}
		fingerprint, _ := written.Get("README.md")
		if text, isString := fingerprint.(string); !isString || text == "" {
			t.Fatalf("writer fingerprint of README.md = %v, want a non-empty string", fingerprint)
		}
		f.write(t, f.fields())
		Preserve(f.sidecar, fields)
		persisted := readSidecarInspect(f.sidecar)
		if persisted == nil {
			t.Fatal("preserved sidecar is unreadable")
		}
		if inline, ok := persisted.Get("git_snapshot"); ok {
			t.Fatalf("Preserve kept the snapshot inline: %v", inline)
		}
		if marker, _ := persisted.Get("git_snapshot_file"); marker != true {
			t.Fatalf("Preserve did not mark the external snapshot: %v", marker)
		}
		raw, err := os.ReadFile(f.sidecar + ".snapshot")
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := jsonjs.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		companion, isObject := parsed.(*jsonjs.Object)
		if !isObject {
			t.Fatalf("companion = %T, want an object", parsed)
		}
		if got, _ := companion.Get("README.md"); got != fingerprint {
			t.Fatalf("companion fingerprint = %v, want the writer's %v", got, fingerprint)
		}
		f.wantBaseline(t, []string{"README.md"})
	})
	t.Run("over the writer cap is not admitted", func(t *testing.T) {
		t.Cleanup(func() { SnapshotMaxBytes = capBefore })
		f := newBaselineFixture(t)
		f.repo.write(t, "README.md", "dirty at dispatch\n")
		uncapped := Snapshot(f.repo.env, f.tree)
		if uncapped == nil {
			t.Fatal("writer snapshot unavailable")
		}
		value, _ := uncapped.Get("git_snapshot")
		written, isObject := value.(*jsonjs.Object)
		if !isObject {
			t.Fatalf("writer snapshot = %v (%T), want an object", value, value)
		}
		// One byte under the serialized size of this fixture's snapshot: the
		// writer's own comparison crosses, not a guessed size.
		SnapshotMaxBytes = len(jsonjs.Stringify(written)) + 1 - 1
		fields := Snapshot(f.repo.env, f.tree)
		if fields == nil {
			t.Fatal("writer snapshot unavailable at the lowered cap")
		}
		if over, _ := fields.Get("git_snapshot_over_limit"); over != true {
			t.Fatalf("writer over-limit flag = %v, want true at cap %d", over, SnapshotMaxBytes)
		}
		if inline, ok := fields.Get("git_snapshot"); ok {
			t.Fatalf("writer returned a snapshot over the cap: %v", inline)
		}
		f.write(t, f.fields())
		Preserve(f.sidecar, fields)
		persisted := readSidecarInspect(f.sidecar)
		if persisted == nil {
			t.Fatal("preserved sidecar is unreadable")
		}
		if inline, ok := persisted.Get("git_snapshot"); ok {
			t.Fatalf("over-limit snapshot persisted inline: %v", inline)
		}
		if marker, _ := persisted.Get("git_snapshot_file"); marker == true {
			t.Fatalf("over-limit snapshot persisted a companion marker: %v", marker)
		}
		if _, err := os.Stat(f.sidecar + ".snapshot"); !os.IsNotExist(err) {
			t.Fatalf("companion exists after an over-limit snapshot: %v", err)
		}
		f.wantUnavailable(t)
	})
	if SnapshotMaxBytes != capBefore {
		t.Fatalf("writer cap not restored: %d, want %d", SnapshotMaxBytes, capBefore)
	}
}

// baselineProbeDelay is long enough to lose against the reader's unchanged
// per-probe allowance and finite, so a killed probe is distinguishable from an
// accepted delayed reply and the cooperative child always ends by itself.
const baselineProbeDelay = 10 * time.Second

// TestBehaviorGuardDispatchBaselineProbeTimeout drives the reader's real probe
// path with a cooperative fake Git that cannot answer inside the unchanged
// five-second allowance: the baseline is unavailable, the delayed reply never
// decides it, and no later probe runs. A cooperative child says nothing about
// an arbitrary hostile process.
func TestBehaviorGuardDispatchBaselineProbeTimeout(t *testing.T) {
	f := newBaselineFixture(t)
	f.accepted(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	first := []string{"--no-replace-objects", "-C", f.tree, "--no-pager", "rev-parse", "--show-toplevel"}
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{
		{Argv: first, Stdout: f.tree + "\n", Delay: int(baselineProbeDelay / time.Millisecond)},
		{AnyArgs: true, Stdout: f.head + "\n"},
	}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		env[key] = dir
	}
	env["PATH"] = bin
	start := time.Now()
	got, ok := readGuardDispatchBaseline(context.Background(), f.sidecar, env)
	elapsed := time.Since(start)
	t.Logf("baseline probe returned at +%s: available=%t baseline=%+v", elapsed, ok, got)
	if ok || !reflect.DeepEqual(got, guardDispatchBaseline{}) {
		t.Fatalf("baseline admitted by a probe that did not answer: %+v", got)
	}
	if elapsed < guardPatchTimeout-500*time.Millisecond {
		t.Fatalf("probe returned at +%s, before the %s allowance", elapsed, guardPatchTimeout)
	}
	if elapsed >= baselineProbeDelay {
		t.Fatalf("probe returned at +%s, after the delayed reply at %s", elapsed, baselineProbeDelay)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "git.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, first) {
		t.Fatalf("probes = %d %#v, want only the first %#v", len(calls), calls, first)
	}
}
