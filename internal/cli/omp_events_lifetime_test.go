//go:build unix

// Every test in this file proves the managed native OMP event descriptor's
// supported path: the proof is armed and read through
// platform.OpenRegularFileNoFollow, which answers errors.ErrUnsupported where
// the open carries no no-follow flag (internal/platform/regular_open_other.go
// //go:build !unix, mirrored by internal/platform/regular_open_unix.go
// //go:build unix). Windows keeps its fail-closed proof in
// TestDispatchHcManagedOMPCoreRefusesBeforeWrites.
package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// checkOMPEventDescriptorClosure observes the original handle. Stat on a
// reopened path, or Read on a File with a cleared pointer, cannot prove Close.
func checkOMPEventDescriptorClosure(t *testing.T, eventFile string, run func()) {
	t.Helper()
	want, err := os.Lstat(eventFile)
	if err != nil {
		t.Fatal(err)
	}
	var descriptors []*os.File
	ompevents.OpenFileTestHook = func(file *os.File) {
		t.Cleanup(func() { _ = file.Close() })
		info, err := file.Stat()
		if err != nil || !os.SameFile(want, info) {
			t.Fatalf("opened OMP event descriptor did not pin %q: %v", eventFile, err)
		}
		descriptors = append(descriptors, file)
	}
	defer func() { ompevents.OpenFileTestHook = nil }()

	run()
	if len(descriptors) == 0 {
		t.Fatal("did not open the OMP event descriptor")
	}
	for i, file := range descriptors {
		if _, err := file.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("OMP event descriptor %d stat after return = %v, want os.ErrClosed", i+1, err)
		}
	}
}

func TestDispatchHcManagedOMPEventDescriptorClosed(t *testing.T) {
	f := newOMPCoreFixture(t)
	f.watchOMPCoreReceipt(t, "ok")
	checkOMPEventDescriptorClosure(t, f.eventFile, func() {
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
			t.Fatalf("exit=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestDispatchOMPEventDescriptorClosed(t *testing.T) {
	const pane = "w0test:p0a"
	journal := filepath.Join(t.TempDir(), "2026-11-27T21-46-21-726Z_"+ompEventSession+".jsonl")
	writeCompactOMPJournal(t, journal, ompEventSession)
	f := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0", fakecli.Rule{
		Argv: []string{"agent", "get", pane}, Stdout: ompDispatchIdentityJSON(pane, filepath.ToSlash(journal)),
	})
	_, eventFile := setupDispatchOMPEvent(t, f, pane, journal)
	roster := "worker\t" + pane + "\tomp\timplementer\t\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	watchDispatchOMPInput(t, f, eventFile, false)
	checkOMPEventDescriptorClosure(t, eventFile, func() {
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait", "--timeout", "5s")
		if code != 0 || dispatchLastLineStatus(t, out) != "submitted" {
			t.Fatalf("exit=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestCompactHcManagedOMPEventDescriptorClosed(t *testing.T) {
	f := newOMPCoreFixture(t)
	unpinCompactNow(t)
	waitFile := filepath.Join(f.bin, "compact-ready")
	f.setCompactWait(t, waitFile)
	f.watchCompactCoreEvents(t, "ok", false, waitFile)
	checkOMPEventDescriptorClosure(t, f.eventFile, func() {
		code, out, stderr := runStandaloneCompact(t, f, "10000")
		if code != 0 || compactCoreStatus(t, out) != "compacted" {
			t.Fatalf("exit=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestCompactOMPEventDescriptorClosed(t *testing.T) {
	fakeFastClock(t, 6*time.Second)
	journal := filepath.Join(t.TempDir(), "2026-11-27T21-46-21-726Z_"+ompEventSession+".jsonl")
	writeCompactOMPJournal(t, journal, ompEventSession)
	f := newCompactFixture(t, "omp", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: compactStateJSON("idle", 1)},
		{Argv: []string{"agent", "get", "p1"}, Stdout: ompEventIdentityJSON(filepath.ToSlash(journal))},
		{Argv: compactReadArgv("worker"), Stdout: ompCompactBefore},
		{Argv: []string{"pane", "send-text", "p1", "/compact"}, Stdout: `{"result":{}}`},
		{Argv: []string{"pane", "send-keys", "p1", "Enter"}, Stdout: `{"result":{}}`},
	})
	eventFile := setupCompactOMPEvent(t, f, ompEventSession, ompEventGeneration)
	watchCompactOMPWrite(t, f, eventFile, journal, ompEventSession, ompEventGeneration, "89c8e64d", true)
	checkOMPEventDescriptorClosure(t, eventFile, func() {
		code, out, stderr := f.run(t, "compact", "worker", "--timeout", "5s")
		if code != 0 || compactJSON(t, out)["status"] != "compacted" {
			t.Fatalf("exit=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestOMPEventCompactJournalRefusalClosesDescriptor(t *testing.T) {
	const basename = "2026-11-27T21-46-21-726Z_" + ompEventSession + ".jsonl"
	for _, name := range []string{"relative", "missing", "directory"} {
		t.Run(name, func(t *testing.T) {
			journal := basename
			if name != "relative" {
				journal = filepath.Join(t.TempDir(), basename)
			}
			if name == "directory" {
				if err := os.Mkdir(journal, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			f := newCompactFixture(t, "omp", []fakecli.Rule{
				{Argv: []string{"agent", "get", "p1"}, Stdout: ompEventIdentityJSON(filepath.ToSlash(journal))},
			})
			eventFile := setupCompactOMPEvent(t, f, ompEventSession, ompEventGeneration)
			sd := filepath.Join(f.root, "state", "ws")
			checkOMPEventDescriptorClosure(t, eventFile, func() {
				arm, ok := armOMPCompact(backend.New(f.env), sd, "worker", "p1", context.Background(), transport.Call{Timeout: time.Second})
				if ok || arm != nil {
					t.Fatalf("armOMPCompact = (%v, %t), want (nil, false) for %q", arm, ok, journal)
				}
			})
		})
	}
}
