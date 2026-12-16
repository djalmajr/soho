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

// soh740ListingLast builds a beyond-bound listing like soh740Listing(true)
// (declared t1, callerOtherTerminalGets+1 fillers with foreground pids
// outside the chain at 6000+i), but with `last` as the final record verbatim.
func soh740ListingLast(last string) string {
	var b strings.Builder
	b.WriteString(`{"terminals":[{"address":"t1","state":"live","foreground":{"pid":4242}}`)
	for i := range callerOtherTerminalGets + 1 {
		fmt.Fprintf(&b, `,{"address":"f%d","state":"live","foreground":{"pid":%d}}`, i+1, 6000+i)
	}
	b.WriteString("," + last + `]}`)
	return b.String()
}

// TestSoh740TopLevelHintLastBeyondBoundStillNamed is F1 (correction round
// 1): the chain terminal last carries only a top-level pid (5252, in the
// ancestry), no created_ms and no foreground, so it needs the get and must
// be chain-probed first on its top-level hint. Under the mutant3 change
// (hint taken from foregroundPIDOf only) the hint is 0, the bound is spent
// on the fillers, and t2 is never probed.
func TestSoh740TopLevelHintLastBeyondBoundStillNamed(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: soh740ListingLast(`{"address":"t2","state":"live","pid":5252}`)},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 via the top-level pid hint beyond the bound", rep.Value)
	}
}

// TestSoh740TopLevelHintPrecedenceOverForeground is the F1 precedence
// variant: t2's top-level pid is in the chain (5252) while its foreground
// pid is outside it (6000). The top-level pid must win as the ordering
// hint; under mutant3 (foreground always wins) t2 falls to the rest group
// and the bound is spent on the fillers before it is reached.
func TestSoh740TopLevelHintPrecedenceOverForeground(t *testing.T) {
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: soh740ListingLast(`{"address":"t2","state":"live","pid":5252,"foreground":{"pid":6000}}`)},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 via top-level-over-foreground hint precedence", rep.Value)
	}
}

// TestSoh740HintInChainButGetOutsideChainNeverNamed is F2: t2's listing
// hint (5252) is in the caller chain, but its `hc get` record carries pid
// 9999 outside the chain. The hint orders the probe only; identity comes
// from the get, so t2 must never be named and the outcome stays the
// generic misses-declared mismatch. Under mutant2b (storing hintPID as
// the candidate pid) 5252 with a matching start would name t2.
func TestSoh740HintInChainButGetOutsideChainNeverNamed(t *testing.T) {
	ls := `{"terminals":[{"address":"t1","state":"live","foreground":{"pid":4242}},{"address":"t2","state":"live","foreground":{"pid":5252}}]}`
	got := `{"address":"t2","state":"live","pid":9999,"created_ms":100000}`
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: ls},
		{Argv: []string{"get", "t2", "--json"}, Stdout: got},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 9999: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "" ||
		rep.Value.Reason != CallerReasonMissesDeclared {
		t.Fatalf("value=%+v, want generic misses-declared mismatch naming no other terminal (hint in chain, get pid outside)", rep.Value)
	}
}

// TestSoh740HintOutsideChainButGetInsideChainStillNamed is the converse
// F2 variant: t2's listing hint (9999) is outside the chain, but its
// `hc get` record carries pid 5252 inside the chain with a matching
// start. The get decides, so t2 is still named. Under the filter-on-hint
// mutant (mutant2) or the store-hint mutant (mutant2b) t2 is dropped and
// the outcome is the generic mismatch instead.
func TestSoh740HintOutsideChainButGetInsideChainStillNamed(t *testing.T) {
	ls := `{"terminals":[{"address":"t1","state":"live","foreground":{"pid":4242}},{"address":"t2","state":"live","foreground":{"pid":9999}}]}`
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: ls},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 1}, map[int]int64{5252: 100000, 9999: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 (hint outside chain, get pid inside)", rep.Value)
	}
}

// TestSoh740TwoChainMatchesNamedInListingOrder is F3: two chain terminals
// both start-match — t2 early in the listing (probed via its foreground
// hint, completed by a get) and t3 last (complete in the listing: top-level
// pid+created_ms). Probe order may find t3's complete record before t2's
// get, but the terminal named must follow listing order (t2). Under
// mutant4 (re-sort deleted) the complete candidate is collected first and
// t3 is named instead.
func TestSoh740TwoChainMatchesNamedInListingOrder(t *testing.T) {
	ls := `{"terminals":[{"address":"t1","state":"live","foreground":{"pid":4242}},{"address":"t2","state":"live","foreground":{"pid":5252}},{"address":"t3","state":"live","pid":6262,"created_ms":100000}]}`
	b := soh224BackendWith(t, []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: soh224DeclaredRecord},
		{Argv: []string{"ls", "--json"}, Stdout: ls},
		{Argv: []string{"get", "t2", "--json"}, Stdout: soh224OtherRecord},
	}, nil, []int{9000, 5252, 6262, 1}, map[int]int64{5252: 100000, 6262: 100000, 4242: 100000})
	rep := b.CheckCaller(context.Background(), transport.Call{})
	if rep.Value.State != "mismatch" || rep.Value.Pane != "t1" || rep.Value.ShownIn != "t2" ||
		rep.Value.Reason != CallerReasonOtherTerminal {
		t.Fatalf("value=%+v, want mismatch naming t1 and t2 (listing order over probe order, both chain terminals match)", rep.Value)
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
