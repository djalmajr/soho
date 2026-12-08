package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestSnapshotOriginContextLiveWorktrees opens a real primary worktree and a
// real registered linked worktree under a live context: the contextual form
// keeps the identity and the handle the non-contextual discovery returns.
func TestSnapshotOriginContextLiveWorktrees(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	for _, tc := range []struct {
		name   string
		source string
	}{
		{name: "primary", source: f.repo},
		{name: "linked", source: f.src},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := snapshotOriginOpenContext(context.Background(), f.env, f.repo, tc.source)
			if origin == nil {
				t.Fatalf("live context refused %s", tc.source)
			}
			defer origin.Close()
			plain := snapshotOriginOpen(f.env, f.repo, tc.source)
			if plain == nil {
				t.Fatalf("non-contextual open refused %s", tc.source)
			}
			defer plain.Close()
			if origin.admin != plain.admin || origin.source != plain.source || origin.primary != plain.primary || origin.windows != plain.windows {
				t.Fatalf("contextual origin %+v differs from non-contextual %+v", origin, plain)
			}
			if want := tc.name == "primary"; origin.primary != want {
				t.Fatalf("%s primary=%v, want %v", tc.name, origin.primary, want)
			}
		})
	}
}

// originProbe is a fake-Git discovery fixture: a primary-style source whose
// own .git directory is both the common and the administrative directory, a
// separate main worktree path, and the fake's call log. slow is the delay of
// the second common-directory probe, the first probe a shared deadline can
// cut short.
type originProbe struct {
	source, main, common string
	env                  platform.Env
	calls                string
}

func newOriginProbe(t *testing.T, slow time.Duration) originProbe {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source tree")
	main := filepath.Join(root, "main")
	for _, dir := range []string{source, main} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	common := filepath.Join(source, ".git")
	if err := os.Mkdir(common, 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	rules := []fakecli.Rule{
		{Argv: []string{"rev-parse", "--path-format=absolute", "--show-toplevel"}, Stdout: source + "\n"},
		{Argv: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Call: 1, Stdout: common + "\n", Delay: 150},
		{Argv: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, Call: 2, Stdout: common + "\n", Delay: int(slow / time.Millisecond)},
		{Argv: []string{"rev-parse", "--path-format=absolute", "--git-dir"}, Stdout: common + "\n"},
		{Argv: []string{"worktree", "list", "--porcelain", "-z"}, Stdout: "worktree " + source + "\x00\x00"},
	}
	if _, err := fakecli.Install(t, bin, "git", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	return originProbe{source: source, main: main, common: common, env: env, calls: filepath.Join(bin, "git.calls.jsonl")}
}

func (p originProbe) readCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(p.calls)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

func (p originProbe) assertNoMarker(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(p.common, snapshotOriginMarker)); !os.IsNotExist(err) {
		t.Fatalf("unsuccessful discovery left a marker: %v", err)
	}
}

// TestSnapshotOriginContextPreCanceled proves a canceled context admits no
// origin and runs no Git probe at all.
func TestSnapshotOriginContextPreCanceled(t *testing.T) {
	p := newOriginProbe(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if origin := snapshotOriginOpenContext(ctx, p.env, p.main, p.source); origin != nil {
		origin.Close()
		t.Fatal("canceled context admitted an origin")
	}
	if calls := p.readCalls(t); len(calls) != 0 {
		t.Fatalf("canceled context ran %d Git probes: %v", len(calls), calls)
	}
	p.assertNoMarker(t)
}

// TestSnapshotOriginContextSharedDeadline proves one caller deadline bounds
// every probe of the discovery. The control (live context) completes it; with
// a deadline shorter than the second common-directory probe's delay the
// discovery stops there, and nothing runs after the expiry. A per-probe
// five-second cap would let the delayed probe finish and the discovery
// complete, so the case distinguishes a shared deadline from a reset one.
func TestSnapshotOriginContextSharedDeadline(t *testing.T) {
	t.Run("control", func(t *testing.T) {
		p := newOriginProbe(t, 0)
		origin := snapshotOriginOpenContext(context.Background(), p.env, p.main, p.source)
		if origin == nil {
			t.Fatal("live context refused the discovery")
		}
		origin.Close()
		if calls := p.readCalls(t); len(calls) != 5 {
			t.Fatalf("control ran %d probes, want 5: %v", len(calls), calls)
		}
	})
	t.Run("shared-deadline", func(t *testing.T) {
		p := newOriginProbe(t, 4*time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("deadline missing from the test context")
		}
		started := time.Now()
		origin := snapshotOriginOpenContext(ctx, p.env, p.main, p.source)
		elapsed := time.Since(started)
		if origin != nil {
			origin.Close()
			t.Fatalf("expired context admitted an origin after %s", elapsed)
		}
		if elapsed >= 3500*time.Millisecond {
			t.Fatalf("discovery took %s; the delayed probe must be bounded by the shared deadline (1.5s), not a per-probe cap", elapsed)
		}
		calls := p.readCalls(t)
		if len(calls) != 3 {
			t.Fatalf("ran %d probes, want 3 (nothing after the expiry): %v", len(calls), calls)
		}
		want := [][]string{
			{"rev-parse", "--path-format=absolute", "--show-toplevel"},
			{"rev-parse", "--path-format=absolute", "--git-common-dir"},
			{"rev-parse", "--path-format=absolute", "--git-common-dir"},
		}
		for i := range want {
			if !slices.Equal(calls[i].Argv, want[i]) {
				t.Fatalf("call %d argv=%q, want %q", i, calls[i].Argv, want[i])
			}
		}
		if !sameAuthorWorktree(calls[1].Cwd, p.main) || !sameAuthorWorktree(calls[2].Cwd, p.source) {
			t.Fatalf("common-directory probes ran in %q/%q, want main %q then source %q", calls[1].Cwd, calls[2].Cwd, p.main, p.source)
		}
		starts, err := fakecli.ReadCallStarts(p.calls)
		if err != nil {
			t.Fatal(err)
		}
		if len(starts) != len(calls) {
			t.Fatalf("%d starts for %d calls", len(starts), len(calls))
		}
		if !starts[len(starts)-1].Before(deadline) {
			t.Fatalf("last probe started at %s, after the deadline %s", starts[len(starts)-1], deadline)
		}
		p.assertNoMarker(t)
	})
}
