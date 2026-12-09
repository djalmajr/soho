package gittree

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
)

// guardOriginFixture is one scratch sidecar directory with a stand-in
// worktree path and commit, so the binding tests need no Git.
type guardOriginFixture struct {
	dir      string
	tree     string
	head     string
	marker   string
	snapshot *jsonjs.Object
	sidecar  string
}

func newGuardOriginFixture(t *testing.T) *guardOriginFixture {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "worktree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	return &guardOriginFixture{
		dir:      dir,
		tree:     tree,
		head:     strings.Repeat("a", 40),
		marker:   strings.Repeat("f", 64),
		snapshot: jsonjs.O("a.go", "file:false:aaaa", "b.go", "missing"),
		sidecar:  filepath.Join(dir, "worker.dispatch.json"),
	}
}

// digest is the documented binding: SHA-256 of the ordered JSON array of the
// exact tree, full head and snapshot.
func (f *guardOriginFixture) digest(tree, head string, snapshot *jsonjs.Object) string {
	sum := sha256.Sum256([]byte(jsonjs.Stringify([]any{tree, head, snapshot})))
	return hex.EncodeToString(sum[:])
}

func (f *guardOriginFixture) origin(tree, head string, snapshot *jsonjs.Object) *jsonjs.Object {
	return jsonjs.O("marker", f.marker, "baseline_sha256", f.digest(tree, head, snapshot))
}

// fresh returns new snapshot fields already bound to the fixture's origin.
func (f *guardOriginFixture) fresh(t *testing.T) *jsonjs.Object {
	t.Helper()
	fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot)
	BindGuardSnapshotOrigin(fields, f.marker)
	return fields
}

func (f *guardOriginFixture) write(t *testing.T, o *jsonjs.Object) {
	t.Helper()
	if err := core.WriteScratchFile(f.sidecar, jsonjs.Stringify(o)+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (f *guardOriginFixture) writeCompanion(t *testing.T, snapshot *jsonjs.Object) {
	t.Helper()
	if err := core.WriteScratchFile(f.sidecar+".snapshot", jsonjs.Stringify(snapshot)+"\n"); err != nil {
		t.Fatal(err)
	}
}

// stored reads the sidecar as it is on disk, without origin filtering.
func (f *guardOriginFixture) stored(t *testing.T) *jsonjs.Object {
	t.Helper()
	o := read(f.sidecar)
	if o == nil {
		t.Fatal("sidecar unreadable")
	}
	return o
}

func (f *guardOriginFixture) raw(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(f.sidecar)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func guardOriginOf(t *testing.T, o *jsonjs.Object) *jsonjs.Object {
	t.Helper()
	value, ok := o.Get(guardOriginKey)
	if !ok {
		t.Fatalf("no %s in %s", guardOriginKey, jsonjs.Stringify(o))
	}
	origin, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("%s = %T, want object", guardOriginKey, value)
	}
	return origin
}

func guardOriginAbsent(t *testing.T, o *jsonjs.Object) {
	t.Helper()
	if value, ok := o.Get(guardOriginKey); ok {
		t.Fatalf("unexpected %s = %s", guardOriginKey, jsonjs.Stringify(value))
	}
}

func guardSnapshotOf(t *testing.T, fields *jsonjs.Object) *jsonjs.Object {
	t.Helper()
	value, ok := fields.Get("git_snapshot")
	if !ok {
		t.Fatalf("no git_snapshot in %s", jsonjs.Stringify(fields))
	}
	snapshot, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("git_snapshot = %T, want object", value)
	}
	return snapshot
}

func guardOriginSame(t *testing.T, got, want *jsonjs.Object) {
	t.Helper()
	if jsonjs.Stringify(got) != jsonjs.Stringify(want) {
		t.Fatalf("origin = %s, want %s", jsonjs.Stringify(got), jsonjs.Stringify(want))
	}
}

func TestBindGuardSnapshotOrigin(t *testing.T) {
	f := newGuardOriginFixture(t)
	t.Run("fresh fields bind the marker to their exact parts", func(t *testing.T) {
		fields := f.fresh(t)
		origin := guardOriginOf(t, fields)
		guardOriginSame(t, origin, f.origin(f.tree, f.head, f.snapshot))
		if marker, _ := origin.Get("marker"); marker != f.marker {
			t.Fatalf("marker = %v, want %s", marker, f.marker)
		}
	})
	t.Run("a complete empty snapshot binds", func(t *testing.T) {
		empty := jsonjs.O()
		fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", empty)
		BindGuardSnapshotOrigin(fields, f.marker)
		guardOriginSame(t, guardOriginOf(t, fields), f.origin(f.tree, f.head, empty))
	})
	t.Run("a SHA-256 repository head binds", func(t *testing.T) {
		head := strings.Repeat("0123456789abcdef", 4)
		fields := jsonjs.O("git_tree", f.tree, "git_head", head, "git_snapshot", f.snapshot)
		BindGuardSnapshotOrigin(fields, f.marker)
		guardOriginSame(t, guardOriginOf(t, fields), f.origin(f.tree, head, f.snapshot))
	})
	t.Run("the bound fields round trip through a sidecar", func(t *testing.T) {
		fields := f.fresh(t)
		f.write(t, fields)
		loaded := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, loaded), guardOriginOf(t, fields))
		if jsonjs.Stringify(guardSnapshotOf(t, loaded)) != jsonjs.Stringify(f.snapshot) {
			t.Fatalf("loaded snapshot = %s, want %s", jsonjs.Stringify(guardSnapshotOf(t, loaded)), jsonjs.Stringify(f.snapshot))
		}
	})
}

func TestBindGuardSnapshotOriginRefusals(t *testing.T) {
	f := newGuardOriginFixture(t)
	fields := func() *jsonjs.Object {
		return jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot)
	}
	for _, tc := range []struct {
		name   string
		marker string
		edit   func(*jsonjs.Object)
	}{
		{"absent marker", "", nil},
		{"short marker", f.marker[:63], nil},
		{"uppercase marker", strings.ToUpper(f.marker), nil},
		{"non-hex marker", strings.Repeat("g", 64), nil},
		{"missing tree", f.marker, func(o *jsonjs.Object) { o.Delete("git_tree") }},
		{"relative tree", f.marker, func(o *jsonjs.Object) { o.Set("git_tree", "worktree") }},
		{"missing head", f.marker, func(o *jsonjs.Object) { o.Delete("git_head") }},
		{"short head", f.marker, func(o *jsonjs.Object) { o.Set("git_head", "abc1234") }},
		{"uppercase head", f.marker, func(o *jsonjs.Object) { o.Set("git_head", strings.ToUpper(f.head)) }},
		{"non-hex head", f.marker, func(o *jsonjs.Object) { o.Set("git_head", strings.Repeat("z", 40)) }},
		{"missing snapshot", f.marker, func(o *jsonjs.Object) { o.Delete("git_snapshot") }},
		{"snapshot not an object", f.marker, func(o *jsonjs.Object) { o.Set("git_snapshot", "{}") }},
		{"snapshot with a non-string entry", f.marker, func(o *jsonjs.Object) { o.Set("git_snapshot", jsonjs.O("a.go", 42)) }},
		{"snapshot with a null entry", f.marker, func(o *jsonjs.Object) { o.Set("git_snapshot", jsonjs.O("a.go", nil)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := fields()
			if tc.edit != nil {
				tc.edit(o)
			}
			// A stale origin must not survive a refused bind.
			o.Set(guardOriginKey, f.origin(f.tree, f.head, f.snapshot))
			BindGuardSnapshotOrigin(o, tc.marker)
			guardOriginAbsent(t, o)
		})
	}
	t.Run("oversized snapshot", func(t *testing.T) {
		saved := SnapshotMaxBytes
		SnapshotMaxBytes = 8
		t.Cleanup(func() { SnapshotMaxBytes = saved })
		o := fields()
		BindGuardSnapshotOrigin(o, f.marker)
		guardOriginAbsent(t, o)
	})
	t.Run("nil fields", func(t *testing.T) {
		BindGuardSnapshotOrigin(nil, f.marker)
	})
}

func TestFieldsGuardOrigin(t *testing.T) {
	t.Run("inline snapshot with a valid origin", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		origin := f.origin(f.tree, f.head, f.snapshot)
		f.write(t, jsonjs.O("version", 1, "git_tree", f.tree, "git_head", f.head, "git_branch", "main", "git_snapshot", f.snapshot, guardOriginKey, origin))
		fields := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, fields), origin)
		if jsonjs.Stringify(guardSnapshotOf(t, fields)) != jsonjs.Stringify(f.snapshot) {
			t.Fatal("loaded snapshot differs")
		}
	})
	t.Run("companion snapshot with a valid origin", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		origin := f.origin(f.tree, f.head, f.snapshot)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot_file", true, guardOriginKey, origin))
		f.writeCompanion(t, f.snapshot)
		fields := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, fields), origin)
	})
	t.Run("legacy inline record without an origin", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("version", 1, "git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot))
		fields := Fields(f.sidecar)
		guardOriginAbsent(t, fields)
		if jsonjs.Stringify(guardSnapshotOf(t, fields)) != jsonjs.Stringify(f.snapshot) {
			t.Fatal("legacy snapshot was not loaded")
		}
	})
	t.Run("origin without a snapshot is never proof", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		fields := Fields(f.sidecar)
		guardOriginAbsent(t, fields)
		if _, ok := fields.Get("git_snapshot"); ok {
			t.Fatal("no snapshot should be loaded")
		}
	})
	t.Run("marker alone is never proof", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot, guardOriginKey, jsonjs.O("marker", f.marker)))
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("origin that is not an object", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot, guardOriginKey, f.marker))
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("path mismatch", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		other := filepath.Join(f.dir, "other-worktree")
		f.write(t, jsonjs.O("git_tree", other, "git_head", f.head, "git_snapshot", f.snapshot, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("head mismatch", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		other := strings.Repeat("b", 40)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", other, "git_snapshot", f.snapshot, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("malformed head spelling", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		upper := strings.ToUpper(f.head)
		// The digest matches the exact stored spelling: only the lowercase
		// rule can refuse it.
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", upper, "git_snapshot", f.snapshot, guardOriginKey, f.origin(f.tree, upper, f.snapshot)))
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("snapshot mismatch", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		other := jsonjs.O("c.go", "missing")
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", other, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		fields := Fields(f.sidecar)
		guardOriginAbsent(t, fields)
		if jsonjs.Stringify(guardSnapshotOf(t, fields)) != jsonjs.Stringify(other) {
			t.Fatal("loaded snapshot is not the stored one")
		}
	})
	t.Run("mixed companion is unavailable", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		other := jsonjs.O("c.go", "missing")
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot_file", true, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		f.writeCompanion(t, other)
		fields := Fields(f.sidecar)
		guardOriginAbsent(t, fields)
		if jsonjs.Stringify(guardSnapshotOf(t, fields)) != jsonjs.Stringify(other) {
			t.Fatal("companion snapshot was not loaded")
		}
	})
	t.Run("unrelated once markers travel unchanged", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		origin := f.origin(f.tree, f.head, f.snapshot)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot, guardOriginKey, origin, "git_checked", true, "diff_checked", true))
		fields := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, fields), origin)
		for _, key := range []string{"git_checked", "diff_checked"} {
			if value, _ := fields.Get(key); value != true {
				t.Fatalf("%s = %v, want true", key, value)
			}
		}
	})
}

func TestPreserveGuardOrigin(t *testing.T) {
	t.Run("a fresh companion carries a valid origin", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("version", 1, "git_tree", f.tree, "git_head", f.head))
		fields := f.fresh(t)
		Preserve(f.sidecar, fields)
		stored := f.stored(t)
		if marker, _ := stored.Get("git_snapshot_file"); marker != true {
			t.Fatal("companion marker not installed")
		}
		guardOriginSame(t, guardOriginOf(t, stored), guardOriginOf(t, fields))
		companion := read(f.sidecar + ".snapshot")
		if companion == nil || jsonjs.Stringify(companion) != jsonjs.Stringify(f.snapshot) {
			t.Fatal("companion contents differ")
		}
		loaded := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, loaded), guardOriginOf(t, fields))
	})
	t.Run("a persisted path that predates the fields omits the proof", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", filepath.Join(f.dir, "older-worktree"), "git_head", f.head))
		Preserve(f.sidecar, f.fresh(t))
		stored := f.stored(t)
		if marker, _ := stored.Get("git_snapshot_file"); marker != true {
			t.Fatal("companion marker not installed")
		}
		guardOriginAbsent(t, stored)
	})
	t.Run("a persisted head that predates the fields omits the proof", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", strings.Repeat("b", 40)))
		Preserve(f.sidecar, f.fresh(t))
		guardOriginAbsent(t, f.stored(t))
	})
	t.Run("an existing inline snapshot is never upgraded", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot))
		Preserve(f.sidecar, f.fresh(t))
		stored := f.stored(t)
		if _, inline := stored.Get("git_snapshot"); !inline {
			t.Fatal("inline snapshot was replaced")
		}
		if marker, _ := stored.Get("git_snapshot_file"); marker == true {
			t.Fatal("inline snapshot was moved to a companion")
		}
		guardOriginAbsent(t, stored)
		if _, err := os.Lstat(f.sidecar + ".snapshot"); !os.IsNotExist(err) {
			t.Fatalf("companion created: %v", err)
		}
	})
	t.Run("an existing companion is never upgraded", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot_file", true))
		f.writeCompanion(t, f.snapshot)
		Preserve(f.sidecar, f.fresh(t))
		guardOriginAbsent(t, f.stored(t))
	})
	t.Run("fields without an origin install no proof", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head))
		fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot)
		Preserve(f.sidecar, fields)
		stored := f.stored(t)
		if marker, _ := stored.Get("git_snapshot_file"); marker != true {
			t.Fatal("companion marker not installed")
		}
		guardOriginAbsent(t, stored)
	})
	t.Run("a stale origin is removed when a new companion is installed", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, guardOriginKey, f.origin(f.tree, f.head, jsonjs.O())))
		fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot)
		Preserve(f.sidecar, fields)
		guardOriginAbsent(t, f.stored(t))
	})
	t.Run("an invalid origin in the fields is omitted", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head))
		fields := f.fresh(t)
		guardOriginOf(t, fields).Set("baseline_sha256", strings.Repeat("0", 64))
		Preserve(f.sidecar, fields)
		guardOriginAbsent(t, f.stored(t))
	})
	t.Run("an amended task re-reads the origin it carried", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		f.write(t, jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot_file", true, guardOriginKey, f.origin(f.tree, f.head, f.snapshot)))
		f.writeCompanion(t, f.snapshot)
		carried := Fields(f.sidecar)
		guardOriginSame(t, guardOriginOf(t, carried), f.origin(f.tree, f.head, f.snapshot))
		second := filepath.Join(f.dir, "amended.dispatch.json")
		if err := core.WriteScratchFile(second, jsonjs.Stringify(jsonjs.O("version", 1))+"\n"); err != nil {
			t.Fatal(err)
		}
		Preserve(second, carried)
		loaded := Fields(second)
		guardOriginSame(t, guardOriginOf(t, loaded), f.origin(f.tree, f.head, f.snapshot))
		if jsonjs.Stringify(guardSnapshotOf(t, loaded)) != jsonjs.Stringify(f.snapshot) {
			t.Fatal("amended snapshot differs")
		}
	})
}

func TestReplaceBaselineGuardOrigin(t *testing.T) {
	oldState := func(t *testing.T, f *guardOriginFixture) {
		t.Helper()
		old := jsonjs.O("old.go", "missing")
		f.write(t, jsonjs.O("version", 1, "git_tree", f.tree, "git_head", f.head, "git_branch", "main", "git_snapshot", old, guardOriginKey, f.origin(f.tree, f.head, old), "git_checked", true))
		f.writeCompanion(t, old)
	}
	t.Run("a valid replacement installs its binding", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		oldState(t, f)
		fields := f.fresh(t)
		if err := ReplaceBaseline(f.sidecar, fields); err != nil {
			t.Fatal(err)
		}
		stored := f.stored(t)
		if _, inline := stored.Get("git_snapshot"); inline {
			t.Fatal("inline snapshot survived the replacement")
		}
		if marker, _ := stored.Get("git_snapshot_file"); marker != true {
			t.Fatal("companion marker missing")
		}
		guardOriginSame(t, guardOriginOf(t, stored), guardOriginOf(t, fields))
		companion := read(f.sidecar + ".snapshot")
		if companion == nil || jsonjs.Stringify(companion) != jsonjs.Stringify(f.snapshot) {
			t.Fatal("companion contents differ")
		}
		if checked, _ := stored.Get("git_checked"); checked != true {
			t.Fatal("unrelated once marker changed")
		}
		guardOriginSame(t, guardOriginOf(t, Fields(f.sidecar)), guardOriginOf(t, fields))
	})
	t.Run("a replacement without proof leaves no stale binding", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		oldState(t, f)
		fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, "git_snapshot", f.snapshot)
		if err := ReplaceBaseline(f.sidecar, fields); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.raw(t), guardOriginKey) {
			t.Fatalf("stale binding left in the sidecar: %s", f.raw(t))
		}
		guardOriginAbsent(t, Fields(f.sidecar))
	})
	t.Run("a stale origin in the replacement is not installed", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		oldState(t, f)
		fields := f.fresh(t)
		guardOriginOf(t, fields).Set("baseline_sha256", strings.Repeat("0", 64))
		if err := ReplaceBaseline(f.sidecar, fields); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.raw(t), guardOriginKey) {
			t.Fatalf("stale binding left in the sidecar: %s", f.raw(t))
		}
	})
	t.Run("nil fields remove the old binding", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		oldState(t, f)
		if err := ReplaceBaseline(f.sidecar, nil); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.raw(t), guardOriginKey) {
			t.Fatalf("stale binding left in the sidecar: %s", f.raw(t))
		}
		if _, err := os.Lstat(f.sidecar + ".snapshot"); !os.IsNotExist(err) {
			t.Fatalf("companion survived: %v", err)
		}
	})
	t.Run("fields without a snapshot remove the old binding", func(t *testing.T) {
		f := newGuardOriginFixture(t)
		oldState(t, f)
		fields := jsonjs.O("git_tree", f.tree, "git_head", f.head, guardOriginKey, f.origin(f.tree, f.head, f.snapshot))
		if err := ReplaceBaseline(f.sidecar, fields); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f.raw(t), guardOriginKey) {
			t.Fatalf("stale binding left in the sidecar: %s", f.raw(t))
		}
	})
}

func TestGuardOriginKeepsGitCheckBehavior(t *testing.T) {
	path, env, _ := audit338Fixture(t)
	o := read(path)
	o.Set("git_snapshot", jsonjs.O("a.go", "missing"))
	BindGuardSnapshotOrigin(o, strings.Repeat("f", 64))
	if err := core.WriteScratchFile(path, jsonjs.Stringify(o)+"\n"); err != nil {
		t.Fatal(err)
	}
	if Check(path, "worker", env, "", "collect") == nil {
		t.Fatal("a moved head was not reported")
	}
	after := read(path)
	if checked, _ := after.Get("git_checked"); checked != true {
		t.Fatal("git_checked was not recorded")
	}
	if _, ok := after.Get(guardOriginKey); !ok {
		t.Fatal("the origin was dropped by the check")
	}
	if _, err := os.Stat(path + ".git-checked"); err != nil {
		t.Fatal(err)
	}
	if Check(path, "worker", env, "", "collect") != nil {
		t.Fatal("the once marker no longer stops a second comparison")
	}
}
