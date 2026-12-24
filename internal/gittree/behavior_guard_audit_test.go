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

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// auditMarker is one well-formed per-instance worktree marker.
const auditMarker = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// auditGuarded is the committed Go file whose guard line is old-side line 4.
const auditGuarded = "package a\n\nfunc a() {\n\tif x {\n\t\ty()\n\t}\n}\n"

// auditUnguarded removes only the guard line, leaving an incomplete block that
// Git still diffs as ordinary text.
const auditUnguarded = "package a\n\nfunc a() {\n\t\ty()\n\t}\n}\n"

// newAuditFixture is one real Git repository with a committed Go guard and a
// dispatch sidecar location, so the audit composes real collection.
func newAuditFixture(t *testing.T) *baselineFixture {
	t.Helper()
	f := newBaselineFixture(t)
	f.repo.write(t, "src/a.go", auditGuarded)
	f.repo.run(t, "commit", "-q", "-am", "guards")
	f.head = f.repo.run(t, "rev-parse", "HEAD")
	return f
}

// auditBound writes an accepted sidecar whose worktree origin binds the exact
// tree, head and snapshot loaded from it.
func (f *baselineFixture) auditBound(t *testing.T, marker string) {
	t.Helper()
	o := f.fields()
	snapshot := baselineSnapshot(t, f.repo.env, f.tree)
	o.Set("git_snapshot", snapshot)
	BindGuardSnapshotOrigin(o, marker)
	if _, ok := guardSnapshotOrigin(o, snapshot); !ok {
		t.Fatal("fixture origin did not bind")
	}
	f.write(t, o)
}

// auditBoundExternal is auditBound with the snapshot in the companion file, the
// representation new dispatches use.
func (f *baselineFixture) auditBoundExternal(t *testing.T, marker string) {
	t.Helper()
	o := f.fields()
	snapshot := baselineSnapshot(t, f.repo.env, f.tree)
	o.Set("git_snapshot", snapshot)
	BindGuardSnapshotOrigin(o, marker)
	o.Delete("git_snapshot")
	o.Set("git_snapshot_file", true)
	f.write(t, o)
	baselineWrite(t, f.sidecar+".snapshot", jsonjs.Stringify(snapshot)+"\n")
}

// auditMatcherCall records one callback invocation with its arguments.
type auditMatcherCall struct {
	repository string
	worktree   string
	recorded   string
	env        platform.Env
}

// auditMatcher is a scripted GuardOriginMatcher: results decide each call (a
// missing result is true), and onCall can observe or perturb the call.
type auditMatcher struct {
	calls   []auditMatcherCall
	results []bool
	onCall  func(call int, ctx context.Context)
}

func (m *auditMatcher) match(ctx context.Context, env platform.Env, repository, worktree, recorded string) bool {
	m.calls = append(m.calls, auditMatcherCall{repository: repository, worktree: worktree, recorded: recorded, env: env})
	call := len(m.calls)
	if m.onCall != nil {
		m.onCall(call, ctx)
	}
	if call <= len(m.results) {
		return m.results[call-1]
	}
	return true
}

// auditReport builds a report with the given backticked citation entries.
func auditReport(citations ...string) string {
	if len(citations) == 0 {
		return "# Report\n\nNo behavior changes.\n"
	}
	var b strings.Builder
	b.WriteString("# Report\n\n## Behavior changes\n\n")
	for _, citation := range citations {
		b.WriteString("- " + citation + "\n")
	}
	return b.String()
}

// auditFakeGit installs a fake Git in its own isolated environment and returns
// the environment and its call log.
func auditFakeGit(t *testing.T, rules []fakecli.Rule) (platform.Env, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if _, err := fakecli.Install(t, bin, "git", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		env[key] = dir
	}
	env["PATH"] = bin
	return env, filepath.Join(bin, "git.json")
}

// auditNoGit reports the fake Git calls; a test that says no Git work happens
// asserts this is empty. A log that was never created is zero calls.
func auditNoGit(t *testing.T, config string) {
	t.Helper()
	calls, err := fakecli.ReadCallsForConfig(config)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("Git ran %d times: %#v", len(calls), calls)
	}
}

func auditWantAvailable(t *testing.T, got []RemovedBehaviorOmission, ok bool, want []RemovedBehaviorOmission) {
	t.Helper()
	if !ok {
		t.Fatalf("audit unavailable; want %v", want)
	}
	if got == nil {
		t.Fatal("available audit returned a nil result")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("omissions = %#v, want %#v", got, want)
	}
}

func auditWantUnavailable(t *testing.T, got []RemovedBehaviorOmission, ok bool) {
	t.Helper()
	if ok {
		t.Fatalf("audit admitted: %#v", got)
	}
	if got != nil {
		t.Fatalf("unavailable audit returned %#v, want nil", got)
	}
}

// TestAuditRemovedBehaviorDisclosures composes real Git collection with the
// citation comparison: an exact citation clears the removal, a missing one
// reports it, and a path already dirty at dispatch is never attributed.
func TestAuditRemovedBehaviorDisclosures(t *testing.T) {
	t.Run("exact citation leaves no omission", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		m := &auditMatcher{}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{})
		if len(m.calls) != 2 {
			t.Fatalf("matcher calls = %d, want 2", len(m.calls))
		}
		for i, call := range m.calls {
			if call.repository != f.repo.tree || call.worktree != f.tree || call.recorded != auditMarker {
				t.Fatalf("call %d = %+v, want repository %s worktree %s marker %s", i, call, f.repo.tree, f.tree, auditMarker)
			}
		}
	})
	t.Run("absent citation reports the omission", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		m := &auditMatcher{}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:9`: another line"), m.match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{{Path: "src/a.go", OldLine: 4, Category: "if"}})
	})
	t.Run("absent section is an empty disclosure list", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, "# Report\n", (&auditMatcher{}).match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{{Path: "src/a.go", OldLine: 4, Category: "if"}})
	})
	t.Run("empty section is an empty disclosure list", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, "## Behavior changes\n", (&auditMatcher{}).match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{{Path: "src/a.go", OldLine: 4, Category: "if"}})
	})
	t.Run("pre-dirty path is not attributed", func(t *testing.T) {
		f := newAuditFixture(t)
		f.repo.write(t, "src/a.go", auditGuarded+"// dirty at dispatch\n")
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded+"// dirty at dispatch\n")
		m := &auditMatcher{}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport(), m.match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{})
		if len(m.calls) != 2 {
			t.Fatalf("matcher calls = %d, want 2", len(m.calls))
		}
	})
	t.Run("external snapshot with bound origin", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBoundExternal(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), (&auditMatcher{}).match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{})
	})
	t.Run("matcher sees the collector environment", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		env := f.repo.env.Clone()
		env["GIT_DIR"] = filepath.Join(f.repo.root, "hostile.git")
		env["GIT_WORK_TREE"] = filepath.Join(f.repo.root, "hostile-tree")
		env["GIT_INDEX_FILE"] = filepath.Join(f.repo.root, "hostile-index")
		m := &auditMatcher{}
		got, _, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
		auditWantAvailable(t, got, ok, []RemovedBehaviorOmission{})
		if len(m.calls) != 2 {
			t.Fatalf("matcher calls = %d, want 2", len(m.calls))
		}
		for i, call := range m.calls {
			for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
				if value := call.env.Get(key); value != "" {
					t.Fatalf("call %d env %s = %q, want it dropped", i, key, value)
				}
			}
			if call.env.Get("PATH") == "" || call.env.Get("GIT_OPTIONAL_LOCKS") != "0" || call.env.Get("LC_ALL") != "C" {
				t.Fatalf("call %d env is not the collector environment: PATH=%q locks=%q locale=%q", i, call.env.Get("PATH"), call.env.Get("GIT_OPTIONAL_LOCKS"), call.env.Get("LC_ALL"))
			}
		}
	})
}

// TestAuditRemovedBehaviorOrigin covers the binding refusal: a legacy record
// without an origin, an altered origin digest, a snapshot changed after the
// binding and an origin without its marker are unavailable before live
// attribution, and a legacy record starts no Git work.
func TestAuditRemovedBehaviorOrigin(t *testing.T) {
	cases := []struct {
		name  string
		write func(*testing.T, *baselineFixture)
	}{
		{"legacy record without origin", func(t *testing.T, f *baselineFixture) {
			f.accepted(t)
		}},
		{"altered origin digest", func(t *testing.T, f *baselineFixture) {
			o := f.fields()
			snapshot := baselineSnapshot(t, f.repo.env, f.tree)
			o.Set("git_snapshot", snapshot)
			BindGuardSnapshotOrigin(o, auditMarker)
			origin := guardOriginOf(t, o)
			digest, _ := stringField(origin, "baseline_sha256")
			origin.Set("baseline_sha256", strings.Repeat("0", len(digest)))
			f.write(t, o)
		}},
		{"snapshot changed after binding", func(t *testing.T, f *baselineFixture) {
			o := f.fields()
			snapshot := baselineSnapshot(t, f.repo.env, f.tree)
			o.Set("git_snapshot", snapshot)
			BindGuardSnapshotOrigin(o, auditMarker)
			snapshot.Set("src/a.go", "tampered")
			f.write(t, o)
		}},
		{"origin without marker", func(t *testing.T, f *baselineFixture) {
			o := f.fields()
			snapshot := baselineSnapshot(t, f.repo.env, f.tree)
			o.Set("git_snapshot", snapshot)
			BindGuardSnapshotOrigin(o, auditMarker)
			guardOriginOf(t, o).Delete("marker")
			f.write(t, o)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuditFixture(t)
			tc.write(t, f)
			f.repo.write(t, "src/a.go", auditUnguarded)
			m := &auditMatcher{}
			got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
			auditWantUnavailable(t, got, ok)
			if len(m.calls) != 0 {
				t.Fatalf("matcher calls = %d, want 0: an unbound origin reached live attribution", len(m.calls))
			}
		})
	}
	t.Run("legacy record starts no Git", func(t *testing.T) {
		f := newAuditFixture(t)
		f.accepted(t)
		env, config := auditFakeGit(t, []fakecli.Rule{{AnyArgs: true}})
		got, _, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, auditReport(), (&auditMatcher{}).match)
		auditWantUnavailable(t, got, ok)
		auditNoGit(t, config)
	})
}

// TestAuditRemovedBehaviorIdentity covers the live revalidation: a HEAD moved
// before the audit, a HEAD moved during collection, and a marker that no longer
// matches after collection are all unavailable.
func TestAuditRemovedBehaviorIdentity(t *testing.T) {
	t.Run("moved before the audit", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "README.md", "moved\n")
		f.repo.run(t, "commit", "-q", "-am", "moved")
		m := &auditMatcher{}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport(), m.match)
		auditWantUnavailable(t, got, ok)
		if len(m.calls) != 0 {
			t.Fatalf("matcher calls = %d, want 0", len(m.calls))
		}
	})
	t.Run("moved during collection", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		m := &auditMatcher{onCall: func(call int, _ context.Context) {
			if call != 1 {
				return
			}
			f.repo.write(t, "README.md", "moved\n")
			f.repo.run(t, "commit", "-q", "-am", "moved")
		}}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
		auditWantUnavailable(t, got, ok)
		if len(m.calls) != 1 {
			t.Fatalf("matcher calls = %d, want 1 (the post-collection check must run after the live one)", len(m.calls))
		}
	})
	t.Run("identity mismatch after collection", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		m := &auditMatcher{results: []bool{true, false}}
		got, _, ok := AuditRemovedBehavior(context.Background(), f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
		auditWantUnavailable(t, got, ok)
		if len(m.calls) != 2 {
			t.Fatalf("matcher calls = %d, want 2", len(m.calls))
		}
		first, second := m.calls[0], m.calls[1]
		if first.repository != second.repository || first.worktree != second.worktree || first.recorded != second.recorded || !reflect.DeepEqual(first.env, second.env) {
			t.Fatalf("second verification args differ from the first: %+v vs %+v", first, second)
		}
	})
}

// TestAuditRemovedBehaviorContext covers the budget: refusals before Git work,
// a deterministic cancellation at final admission, and a slow baseline probe
// stopped by the caller's earlier deadline.
func TestAuditRemovedBehaviorContext(t *testing.T) {
	t.Run("no matcher starts no Git", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		env, config := auditFakeGit(t, []fakecli.Rule{{AnyArgs: true}})
		got, _, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, auditReport(), nil)
		auditWantUnavailable(t, got, ok)
		auditNoGit(t, config)
	})
	t.Run("already ended context starts no Git", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		env, config := auditFakeGit(t, []fakecli.Rule{{AnyArgs: true}})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got, _, ok := AuditRemovedBehavior(ctx, env, f.sidecar, f.repo.tree, auditReport(), (&auditMatcher{}).match)
		auditWantUnavailable(t, got, ok)
		auditNoGit(t, config)
	})
	t.Run("truncated citations start no Git", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		env, config := auditFakeGit(t, []fakecli.Rule{{AnyArgs: true}})
		var b strings.Builder
		b.WriteString("# Report\n\n## Behavior changes\n\n")
		for i := 1; i <= 129; i++ {
			fmt.Fprintf(&b, "- `src/a.go:%d`: entry\n", i)
		}
		got, _, ok := AuditRemovedBehavior(context.Background(), env, f.sidecar, f.repo.tree, b.String(), (&auditMatcher{}).match)
		auditWantUnavailable(t, got, ok)
		auditNoGit(t, config)
	})
	t.Run("canceled admission", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		f.repo.write(t, "src/a.go", auditUnguarded)
		ctx, cancel := context.WithCancel(context.Background())
		m := &auditMatcher{onCall: func(call int, _ context.Context) {
			if call == 2 {
				cancel()
			}
		}}
		got, _, ok := AuditRemovedBehavior(ctx, f.repo.env, f.sidecar, f.repo.tree, auditReport("`src/a.go:4`: removed the guard"), m.match)
		auditWantUnavailable(t, got, ok)
		if len(m.calls) != 2 {
			t.Fatalf("matcher calls = %d, want 2 (the cancellation happens at final admission)", len(m.calls))
		}
	})
	t.Run("slow baseline probe under the caller deadline", func(t *testing.T) {
		f := newAuditFixture(t)
		f.auditBound(t, auditMarker)
		first := []string{"--no-replace-objects", "-C", f.tree, "--no-pager", "rev-parse", "--show-toplevel"}
		env, config := auditFakeGit(t, []fakecli.Rule{
			{Argv: first, Stdout: f.tree + "\n", Delay: int(baselineProbeDelay / time.Millisecond)},
			{AnyArgs: true},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		m := &auditMatcher{}
		start := time.Now()
		got, _, ok := AuditRemovedBehavior(ctx, env, f.sidecar, f.repo.tree, auditReport(), m.match)
		elapsed := time.Since(start)
		t.Logf("audit returned at +%s: available=%t omissions=%v", elapsed, ok, got)
		auditWantUnavailable(t, got, ok)
		if elapsed >= 2*time.Second {
			t.Fatalf("audit returned at +%s, after the caller's 300ms deadline: the live probe did not inherit the caller context", elapsed)
		}
		if len(m.calls) != 0 {
			t.Fatalf("matcher calls = %d, want 0: the probe never answered", len(m.calls))
		}
		calls, err := fakecli.ReadCallsForConfig(config)
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, first) {
			t.Fatalf("Git calls = %d %#v, want only the slow first probe %#v", len(calls), calls, first)
		}
	})
}
