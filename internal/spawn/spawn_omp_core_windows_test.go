//go:build windows

package spawn

import (
	"context"
	"os"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestSpawnManagedOMPCoreBindingRefusesOnWindows is the managed native OMP
// launch refusal proof on Windows: the no-follow open is missing there
// (internal/platform/regular_open_other.go), so the verification re-read
// inside ompevents.WriteLaunchState (internal/ompevents/materialize.go)
// always fails and armOMPEventsCore (internal/spawn/spawn_omp_policy.go)
// refuses the launch with the fixed status-4 diagnostic before any
// terminal.run. The supported-path subtests in spawn_omp_core_test.go are
// gated out on Windows; this test keeps the refusal asserted there. It names
// the exact diagnostic and exit code, and proves nothing was sent and no
// launch state was published: the JSON-RPC connection never connected and
// every scripted hc call stayed a read, and the launch binding and the
// roster row are absent before the run and still absent after it. What the
// refusal does leave is the materialized private generation directory, the
// same evidence a refused join keeps on the supported hosts.
func TestSpawnManagedOMPCoreBindingRefusesOnWindows(t *testing.T) {
	cwd, bin, _, env, ctx, sd := managedOMPFixture(t)
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	binding := ompevents.StatePath(sd, "worker")
	if _, err := os.Stat(binding); !os.IsNotExist(err) {
		t.Fatalf("the fixture started with a launch binding: %v", err)
	}
	if row := core.RosterLine(sd, "worker"); row != "" {
		t.Fatalf("the fixture started with a roster row: %q", row)
	}
	args := []string{"worker", "--mcp", "inherit", "--approvals", "ask", "--model", ompFixtureModel, "--effort", "high"}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	exit, _, _, calls := spawnHcExitWithConn(t, bin, args, ctx, env, cwd, conn)
	want := "spawn: cannot confirm the managed native OMP observer before launch: the private launch binding could not be written; nothing was launched"
	if exit == nil || exit.Code != 4 || exit.Msg != want {
		t.Fatalf("exit=%+v, want the status-4 binding-write refusal %q", exit, want)
	}
	if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
		t.Fatalf("the refusal reached Core: connects=%d written=%d", conn.getConnectCount(), len(conn.getWritten()))
	}
	assertHcOnlyReads(t, bin, calls)
	// WriteLaunchState renames the binding into place before its no-follow
	// verification re-read, which Windows cannot perform
	// (internal/ompevents/materialize.go:252-257), so the refused launch can
	// leave the file behind. It must never count as launch evidence: the
	// product's own reader refuses it, and no later admission can use it.
	if _, ok := ompevents.ReadLaunchState(context.Background(), sd, "worker"); ok {
		t.Fatalf("the refusal left a launch binding the product accepts: %s", binding)
	}
	if row := core.RosterLine(sd, "worker"); row != "" {
		t.Fatalf("the refusal published a roster row: %q", row)
	}
}
