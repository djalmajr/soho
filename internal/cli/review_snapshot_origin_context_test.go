package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// otherOrigin returns a valid marker value that differs from origin.
func otherOrigin(origin string) string {
	if origin[0] == '0' {
		return "1" + origin[1:]
	}
	return "0" + origin[1:]
}

// TestSnapshotOriginMatchesContextRealWorktree exercises the match on a real
// linked worktree: its own recorded marker matches, another valid value does
// not, and an invalid recorded value is refused. The marker is unchanged
// afterwards.
func TestSnapshotOriginMatchesContextRealWorktree(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	obj := f.freeze(t)
	recorded := snapshotProvenanceRecord(t, obj["patch"]).SourceOrigin
	if !snapshotOriginValue.MatchString(recorded) {
		t.Fatalf("capture recorded no origin: %q", recorded)
	}
	marker := f.originMarker(t, f.src)
	before := markerState(t, marker)
	if !snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, recorded) {
		t.Fatal("the recorded marker did not match its own worktree")
	}
	if snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, otherOrigin(recorded)) {
		t.Fatal("another valid value matched the worktree")
	}
	for _, invalid := range []string{"", "HEAD", recorded[:len(recorded)-1], strings.Repeat("A", 64)} {
		if snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, invalid) {
			t.Fatalf("invalid recorded marker %q matched", invalid)
		}
	}
	if after := markerState(t, marker); after != before {
		t.Fatalf("the match changed the marker: before=%s after=%s", before, after)
	}
}

// TestSnapshotOriginMatchesContextRecreated is the instance regression: a
// worktree recreated at the same path and HEAD carries a distinct marker, so
// the previous instance's recorded value must not match while the new one
// still does.
func TestSnapshotOriginMatchesContextRecreated(t *testing.T) {
	f := newSnapshotAuthorFixture(t)
	f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
	first := f.freezeNamed(t, f.env, "worker", "First", f.src)
	recorded := snapshotProvenanceRecord(t, first["patch"]).SourceOrigin
	if !snapshotOriginValue.MatchString(recorded) {
		t.Fatalf("capture recorded no origin: %q", recorded)
	}
	head := strings.TrimSpace(snapshotAuthorGit(t, f.dispatchArrivalFixture, f.src, "rev-parse", "HEAD"))
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "remove", "--force", f.src)
	snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "add", "--detach", f.src, head)
	if _, err := os.Lstat(f.originMarker(t, f.src)); !os.IsNotExist(err) {
		t.Fatalf("recreated worktree kept a marker: %v", err)
	}
	second := f.freezeNamed(t, f.env, "worker", "Second", f.src)
	recreated := snapshotProvenanceRecord(t, second["patch"]).SourceOrigin
	if !snapshotOriginValue.MatchString(recreated) || recreated == recorded {
		t.Fatalf("recreated origin %q is not a distinct valid marker from %q", recreated, recorded)
	}
	if snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, recorded) {
		t.Fatal("the recreated worktree matched the previous instance's marker")
	}
	if !snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, recreated) {
		t.Fatal("the recreated worktree did not match its own marker")
	}
}

// TestSnapshotOriginMatchesContextRemoval proves the match is read-only: after
// a successful read, removing the marker or the worktree makes it fail and it
// never recreates the marker.
func TestSnapshotOriginMatchesContextRemoval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(t *testing.T, f snapshotAuthorFixture, marker string)
	}{
		{name: "marker", remove: func(t *testing.T, _ snapshotAuthorFixture, marker string) {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "worktree", remove: func(t *testing.T, f snapshotAuthorFixture, _ string) {
			snapshotAuthorGit(t, f.dispatchArrivalFixture, f.repo, "worktree", "remove", "--force", f.src)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSnapshotAuthorFixture(t)
			f.authorBrief(t, "author-20200101T100000", "qwen-author", f.src)
			obj := f.freeze(t)
			recorded := snapshotProvenanceRecord(t, obj["patch"]).SourceOrigin
			if !snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, recorded) {
				t.Fatal("the recorded marker did not match its own worktree")
			}
			marker := f.originMarker(t, f.src)
			tc.remove(t, f, marker)
			if snapshotOriginMatchesContext(context.Background(), f.env, f.repo, f.src, recorded) {
				t.Fatalf("the match succeeded after %s removal", tc.name)
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatalf("the match recreated the marker after %s removal: %v", tc.name, err)
			}
		})
	}
}

// TestSnapshotOriginMatchesContextRejectsWithoutProbes proves an invalid
// recorded value and a pre-canceled context run no Git probe at all, even
// with a matching marker present.
func TestSnapshotOriginMatchesContextRejectsWithoutProbes(t *testing.T) {
	recorded := strings.Repeat("a", 64)
	p := newOriginProbe(t, 0)
	writeRoleFixture(t, filepath.Join(p.common, snapshotOriginMarker), recorded+"\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if snapshotOriginMatchesContext(ctx, p.env, p.main, p.source, recorded) {
		t.Fatal("a canceled context matched")
	}
	for _, invalid := range []string{"", "HEAD", recorded[:len(recorded)-1], strings.Repeat("A", 64)} {
		if snapshotOriginMatchesContext(context.Background(), p.env, p.main, p.source, invalid) {
			t.Fatalf("invalid recorded marker %q matched", invalid)
		}
	}
	if calls := p.readCalls(t); len(calls) != 0 {
		t.Fatalf("refused matches ran %d Git probes: %v", len(calls), calls)
	}
}

// TestSnapshotOriginMatchesContextSharedDeadline proves the match shares the
// caller's one deadline: the positive control (live context, matching marker)
// completes, while an expired context stops on the slow common-directory probe
// instead of completing the discovery and only then refusing the result. A
// reset or background context would let the delayed probe finish, so the
// elapsed time and the probe count distinguish it even if the final admission
// check still refuses the match.
func TestSnapshotOriginMatchesContextSharedDeadline(t *testing.T) {
	recorded := strings.Repeat("a", 64)
	t.Run("control", func(t *testing.T) {
		p := newOriginProbe(t, 0)
		writeRoleFixture(t, filepath.Join(p.common, snapshotOriginMarker), recorded+"\n")
		if !snapshotOriginMatchesContext(context.Background(), p.env, p.main, p.source, recorded) {
			t.Fatal("live context refused a matching marker")
		}
		if calls := p.readCalls(t); len(calls) != 5 {
			t.Fatalf("control ran %d probes, want 5: %v", len(calls), calls)
		}
	})
	t.Run("shared-deadline", func(t *testing.T) {
		p := newOriginProbe(t, 4*time.Second)
		writeRoleFixture(t, filepath.Join(p.common, snapshotOriginMarker), recorded+"\n")
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		started := time.Now()
		if snapshotOriginMatchesContext(ctx, p.env, p.main, p.source, recorded) {
			t.Fatal("expired context matched")
		}
		elapsed := time.Since(started)
		if elapsed >= 3500*time.Millisecond {
			t.Fatalf("match took %s; the delayed probe must be bounded by the shared deadline (1.5s), not run to completion", elapsed)
		}
		calls := p.readCalls(t)
		if len(calls) != 3 {
			t.Fatalf("ran %d probes, want 3 (nothing after the expiry): %v", len(calls), calls)
		}
	})
}
