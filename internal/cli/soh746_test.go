package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-746: the empty-pane-list guard beside the runtime listing counts
// only live terminals. A listing of only finished terminals occupies no
// pane, so it is treated like an empty runtime listing: the listing
// stands, finished terminals prove no liveness and block nothing, and a
// candidate is collected only on a proof that needs no live terminal
// (its owner's pane absent from a successful listing, no live cwd
// inside it). Counting finished terminals as live fails the whole
// listing (the pre-fix guard), so the only-finished case below fails
// under that mutation.
func TestSoh746OnlyFinishedListingCountsNoLiveTerminal(t *testing.T) {
	finishedTerm := func(id, pane, state, cwd string) transport.Terminal {
		return transport.Terminal{
			Target:      transport.Target{ID: id},
			PaneID:      pane,
			NativeState: state,
			Cwd:         cwd,
		}
	}

	t.Run("only finished beside an empty pane list", func(t *testing.T) {
		f := gcRegistryFixture(t)
		dir := filepath.Join(f.repo, ".tmp", "finished-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		svc := transport.Services{
			Window: gcCollectFakeWindow{},
			Runtime: gcCollectFakeTransport{terminals: []transport.Terminal{
				finishedTerm("t-finished", "t-finished-pane", "finished", dir),
				finishedTerm("t-gone", "t-gone-pane", "gone", dir),
				finishedTerm("t-closed", "t-closed-pane", "closed", dir),
			}},
		}
		listing := gcCollectListingFor(svc)
		if !listing.ok {
			t.Fatalf("listing=%#v; want a standing listing: only finished terminals beside an empty pane list is consistent", listing)
		}
		if len(listing.panes) != 0 {
			t.Fatalf("listing.panes=%v; want none: finished terminals prove no live pane", listing.panes)
		}
		if len(listing.cwds) != 0 {
			t.Fatalf("listing.cwds=%v; want none: finished terminals prove no live cwd", listing.cwds)
		}
		ctx := &gcCollectCtx{sd: f.stateDir(t), root: f.repo, listing: listing}
		verdict, reason := ctx.evaluateTmp(core.TmpRow{Path: dir, Owner: "-", Pane: "t-finished-pane"})
		if verdict != gcCollectCandidate {
			t.Fatalf("verdict=%d reason=%q; want candidate: the finished owner needs no live check and no live cwd sits inside", verdict, reason)
		}
	})

	t.Run("finished beside a live terminal beside an empty pane list", func(t *testing.T) {
		f := gcRegistryFixture(t)
		dir := filepath.Join(f.repo, ".tmp", "mixed-task")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		svc := transport.Services{
			Window: gcCollectFakeWindow{},
			Runtime: gcCollectFakeTransport{terminals: []transport.Terminal{
				finishedTerm("t-finished", "t-finished-pane", "finished", f.repo),
				finishedTerm("t-live", "t-live-pane", "live", f.repo),
			}},
		}
		listing := gcCollectListingFor(svc)
		if listing.ok {
			t.Fatalf("listing=%#v; want a failed listing: a live terminal beside an empty pane list is inconsistent", listing)
		}
		ctx := &gcCollectCtx{sd: f.stateDir(t), root: f.repo, listing: listing}
		verdict, reason := ctx.evaluateTmp(core.TmpRow{Path: dir, Owner: "-", Pane: "t-finished-pane"})
		if verdict != gcCollectKept || reason != "could not check the live terminals" {
			t.Fatalf("verdict=%d reason=%q; want kept (could not check the live terminals)", verdict, reason)
		}
	})

	t.Run("empty beside an empty pane list stands like only finished", func(t *testing.T) {
		svc := transport.Services{
			Window:  gcCollectFakeWindow{},
			Runtime: gcCollectFakeTransport{},
		}
		listing := gcCollectListingFor(svc)
		if !listing.ok {
			t.Fatalf("listing=%#v; want a standing listing for an empty runtime listing", listing)
		}
	})
}
