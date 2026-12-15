package hcbackend

// SOH-740: the bounded `hc get` fallback in the native caller check
// probes chain candidates first, so a chain terminal at the end of a
// listing longer than the bound is still named.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// soh740Listing builds an `hc ls` answer in the foreground shape (no
// top-level pid/created_ms, so every other terminal needs the bounded
// get fallback): the declared t1, fillersLimit+1 filler terminals, and
// the chain terminal t2 last. When withHints is set each record carries
// foreground.pid — the fillers' outside the chain, t2's inside it; when
// unset no record carries any pid hint at all.
func soh740Listing(withHints bool) string {
	var b strings.Builder
	b.WriteString(`{"terminals":[{"address":"t1","state":"live"`)
	if withHints {
		b.WriteString(`,"foreground":{"pid":4242}`)
	}
	b.WriteString(`}`)
	for i := range callerOtherTerminalGets + 1 {
		fmt.Fprintf(&b, `,{"address":"f%d","state":"live"`, i+1)
		if withHints {
			fmt.Fprintf(&b, `,"foreground":{"pid":%d}`, 6000+i)
		}
		b.WriteString(`}`)
	}
	b.WriteString(`,{"address":"t2","state":"live"`)
	if withHints {
		b.WriteString(`,"foreground":{"pid":5252}`)
	}
	b.WriteString(`}]}`)
	return b.String()
}

// TestSoh740ChainLastBeyondBoundStillNamed is E2: the listing is longer
// than the get bound and the chain terminal (t2, pid 5252 in the
// ancestry) is last, its foreground.pid hint naming it a chain
// candidate. The fallback must spend its first get on t2 — under the
// old listing order the bound is spent on the fillers and t2 is never
// probed, so the mismatch cannot name both terminals.
func TestSoh740ChainLastBeyondBoundStillNamed(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: soh740Listing(true)},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 with the chain terminal last", rep.Value)
	}
}

// TestSoh740NoHintKeepsListingOrder pins the no-hint clause: with no pid
// hint anywhere in the listing, the fallback keeps the listing order,
// the bound is spent on the fillers, and the chain terminal last is
// never probed — the outcome stays the generic misses-declared
// mismatch, exactly as before.
func TestSoh740NoHintKeepsListingOrder(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: soh740Listing(false)},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "" ||
		rep.Value.Reason != CallerReasonMissesDeclared {
		t.Fatalf("value=%+v, want generic misses-declared mismatch naming no other terminal", rep.Value)
	}
}
