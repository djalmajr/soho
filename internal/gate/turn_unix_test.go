//go:build !windows

package gate

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	queuepkg "github.com/djalmajr/soho/internal/queue"
)

// E5: gate.queue=on writes the same turn file while it waits for its
// slot: waiting on the first unsuccessful round, running at its turn.
func TestGateQueueWaitWritesTurnFile(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	qdir, slot := heldQueueDir(t)
	holder := openSlotFile(t, slot, true)
	_ = holder
	dir := t.TempDir()
	turnPath := filepath.Join(dir, "run.turn")
	opts := queuepkg.Options{Dir: qdir, Slots: 1}
	var errBuf bytes.Buffer
	type outcome struct {
		release func()
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		release, err := waitForSlot(context.Background(), opts, dir, 5*time.Millisecond, &errBuf, turnPath, 0)
		done <- outcome{release, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if state, _, ok := queuepkg.ReadTurnFile(turnPath); ok && state == queuepkg.TurnWaiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("gate never wrote waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Release the slot; the gate then gets its turn.
	_ = holder.Close()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("gate never got its turn")
	}
	if out.err != nil {
		t.Fatalf("waitForSlot: %v stderr=%q", out.err, errBuf.String())
	}
	if out.release != nil {
		out.release()
	}
	if state, _, ok := queuepkg.ReadTurnFile(turnPath); !ok || state != queuepkg.TurnRunning {
		t.Fatalf("turn file state=%v ok=%v, want running", state, ok)
	}
}
