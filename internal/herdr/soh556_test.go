package herdr

import (
	"context"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-556: a failed legacy pane listing must not read as a successful
// empty one. ListPanes (machine-wide and scoped) answers Valid:false
// with an error, PaneListAllOK reports the failure, and PaneListAll
// keeps its legacy empty-slice shape for its other callers. A
// successful empty listing stays Valid:true with no panes.
func TestSoh556LegacyPaneListFailureIsInvalid(t *testing.T) {
	t.Run("machine-wide exit failure is invalid with an error", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{Argv: []string{"pane", "list"}, Code: 1, Stderr: "boom\n"},
		})
		svc := New(env)
		got := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{})
		if got.Valid || got.Err == nil || len(got.Value) != 0 {
			t.Fatalf("list=%#v; want Valid:false, an error and no panes", got)
		}
		if panes, ok := PaneListAllOK(env); ok || len(panes) != 0 {
			t.Fatalf("PaneListAllOK=%#v,%v; want empty,false", panes, ok)
		}
		if got := PaneListAll(env); len(got) != 0 {
			t.Fatalf("PaneListAll=%#v; want the legacy empty slice", got)
		}
	})
	t.Run("scoped exit failure is invalid with an error", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{Argv: []string{"pane", "list", "--workspace", "ws"}, Code: 1, Stderr: "boom\n"},
		})
		svc := New(env)
		got := svc.Window.ListPanes(context.Background(), transport.Scope{WorkspaceID: "ws"}, transport.Call{})
		if got.Valid || got.Err == nil || len(got.Value) != 0 {
			t.Fatalf("list=%#v; want Valid:false, an error and no panes", got)
		}
	})
	t.Run("malformed listing output is invalid with an error", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{Argv: []string{"pane", "list"}, Stdout: `{"result":`},
		})
		svc := New(env)
		got := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{})
		if got.Valid || got.Err == nil || len(got.Value) != 0 {
			t.Fatalf("list=%#v; want Valid:false, an error and no panes", got)
		}
		if _, ok := PaneListAllOK(env); ok {
			t.Fatal("PaneListAllOK ok=true; want false for malformed output")
		}
	})
	t.Run("a successful empty listing stays valid", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{Argv: []string{"pane", "list"}, Stdout: `{"result":{"panes":[]}}`},
		})
		svc := New(env)
		got := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{})
		if !got.Valid || got.Err != nil || len(got.Value) != 0 {
			t.Fatalf("list=%#v; want Valid:true, no error and no panes", got)
		}
		if panes, ok := PaneListAllOK(env); !ok || len(panes) != 0 {
			t.Fatalf("PaneListAllOK=%#v,%v; want empty,true", panes, ok)
		}
	})
	t.Run("a successful listing stays valid with its panes", func(t *testing.T) {
		env := newFake(t, "herdr", []fakecli.Rule{
			{Argv: []string{"pane", "list"}, Stdout: `{"result":{"panes":[{"pane_id":"p1"}]}}`},
		})
		svc := New(env)
		got := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{})
		if !got.Valid || got.Err != nil || len(got.Value) != 1 || got.Value[0].PaneID != "p1" {
			t.Fatalf("list=%#v; want Valid:true with pane p1", got)
		}
	})
}
