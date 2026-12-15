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
// launch refusal proof on Windows (SOH-549): the no-follow open is missing
// there (internal/platform/regular_open_other.go), so armOMPEventsCore
// (internal/spawn/spawn_omp_policy.go) refuses before writing anything,
// naming the platform, with the fixed status-4 diagnostic and before any
// terminal.run. The supported-path subtests in spawn_omp_core_test.go are
// gated out on Windows; this test keeps the refusal asserted there. It names
// the exact diagnostic and exit code, and proves nothing was sent and no
// launch state was published or left behind: the JSON-RPC connection never
// connected and every scripted hc call stayed a read, and the launch
// binding and the roster row are absent before the run and still absent
// after it.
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
	want := "spawn: cannot confirm the managed native OMP observer before launch: managed OMP is not supported on this platform; nothing was launched"
	if exit == nil || exit.Code != 4 || exit.Msg != want {
		t.Fatalf("exit=%+v, want the status-4 binding-write refusal %q", exit, want)
	}
	if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
		t.Fatalf("the refusal reached Core: connects=%d written=%d", conn.getConnectCount(), len(conn.getWritten()))
	}
	assertHcOnlyReads(t, bin, calls)
	// SOH-549: the refusal happens before any write, so no binding file is
	// left behind at all (and none the product would accept).
	if _, err := os.Stat(binding); !os.IsNotExist(err) {
		t.Fatalf("the refusal left a launch binding behind: %s (%v)", binding, err)
	}
	if _, ok := ompevents.ReadLaunchState(context.Background(), sd, "worker"); ok {
		t.Fatalf("the refusal left a launch binding the product accepts: %s", binding)
	}
	if row := core.RosterLine(sd, "worker"); row != "" {
		t.Fatalf("the refusal published a roster row: %q", row)
	}
}
