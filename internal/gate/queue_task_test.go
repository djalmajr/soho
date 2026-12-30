//go:build !windows

package gate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
)

// E8: a gate ticket is marked as a test and carries the handed task
// number; with no handoff and no worker environment it carries only
// the test mark.
func TestQueueTaskGateTicketCarriesTaskAndTest(t *testing.T) {
	qdir := t.TempDir()
	opts := queuepkg.Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	release, err := waitForSlot(context.Background(), opts, t.TempDir(), 5*time.Millisecond, &strings.Builder{}, "", 12)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(qdir, "slots", "0.json"))
	release()
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("holder record %s: %v", data, err)
	}
	if rec["task"] != float64(12) || rec["test"] != true {
		t.Fatalf("holder record=%v, want task 12 and test true", rec)
	}
	// No task: the record carries the test mark only.
	release, err = waitForSlot(context.Background(), opts, t.TempDir(), 5*time.Millisecond, &strings.Builder{}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(qdir, "slots", "0.json"))
	release()
	if err != nil {
		t.Fatal(err)
	}
	rec = map[string]any{}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if _, ok := rec["task"]; ok || rec["test"] != true {
		t.Fatalf("holder record=%v, want no task and test true", rec)
	}
}

// The handed task number is read from QueueTaskEnvVar, and a value
// that is not a whole number above zero counts as no handoff.
func TestQueueTaskHandedEnvVar(t *testing.T) {
	t.Setenv(QueueTaskEnvVar, "12")
	if got := HandedQueueTask(platform.EnvFromOS()); got != 12 {
		t.Fatalf("HandedQueueTask=%d, want 12", got)
	}
	for _, bad := range []string{"x", "-1", "1.5", "0", "  "} {
		t.Setenv(QueueTaskEnvVar, bad)
		if got := HandedQueueTask(platform.EnvFromOS()); got != 0 {
			t.Fatalf("HandedQueueTask(%q)=%d, want 0", bad, got)
		}
	}
}

// The Core client sends the number under this literal name.
func TestQueueTaskEnvVarName(t *testing.T) {
	if QueueTaskEnvVar != "SOHO_QUEUE_TASK" {
		t.Fatalf("QueueTaskEnvVar = %q: change the name in internal/hc too", QueueTaskEnvVar)
	}
}
