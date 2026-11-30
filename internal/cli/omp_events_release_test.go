package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func writeOMPEventGeneration(t *testing.T, state, gen string) (string, string) {
	t.Helper()
	dir := filepath.Join(state, "omp-events", gen)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	observer := filepath.Join(dir, "observer-v1.ts")
	eventFile := filepath.Join(dir, "events.jsonl")
	for _, path := range []string{observer, eventFile} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return observer, eventFile
}

func writeOMPEventBindingFor(t *testing.T, state, name, gen string) {
	t.Helper()
	dir := filepath.Join(state, "omp-events")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{
		Generation: gen,
		EventFile:  filepath.Join(dir, gen, "events.jsonl"),
	})
	if err := os.WriteFile(ompevents.StatePath(state, name), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setOMPReleaseRoster(t *testing.T, f *releaseFixture) {
	t.Helper()
	row := strings.Replace(releaseRow("worker", "p-worker", "1", "implementer", false, f.cwd), "\tgrok\t", "\tomp\t", 1)
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRemovesOnlyOwnedOMPGeneration(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newReleaseFixture(t, "idle", "")
	setOMPReleaseRoster(t, f)
	addReleaseReport(t, f.state, "worker", false)
	observer, eventFile := writeOMPEventGeneration(t, f.state, ompEventGeneration)
	writeOMPEventBindingFor(t, f.state, "worker", ompEventGeneration)
	genDir := filepath.Dir(observer)
	if got := f.run(t, "worker", "--close"); got.code != 0 {
		t.Fatalf("release exit=%d stderr=%q", got.code, got.stderr)
	}
	for _, path := range []string{observer, eventFile, genDir, ompevents.StatePath(f.state, "worker")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("owned observer state still present: %s (%v)", path, err)
		}
	}
}

func TestReleaseKeepsOtherOMPGenerations(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newReleaseFixture(t, "idle", "")
	setOMPReleaseRoster(t, f)
	addReleaseReport(t, f.state, "worker", false)
	oldGen := "11111111111111111111111111111111"
	oldObserver, _ := writeOMPEventGeneration(t, f.state, oldGen)
	observer, eventFile := writeOMPEventGeneration(t, f.state, ompEventGeneration)
	writeOMPEventBindingFor(t, f.state, "worker", ompEventGeneration)
	if got := f.run(t, "worker", "--close"); got.code != 0 {
		t.Fatalf("release exit=%d stderr=%q", got.code, got.stderr)
	}
	for _, path := range []string{observer, eventFile, filepath.Dir(observer), ompevents.StatePath(f.state, "worker")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("owned observer state still present: %s (%v)", path, err)
		}
	}
	if _, err := os.Stat(oldObserver); err != nil {
		t.Fatalf("other generation was removed: %v", err)
	}
}

func TestReleaseKeepsLiveOrUnrelatedOMPObserver(t *testing.T) {
	for _, test := range []struct {
		name string
		omp  bool
		args []string
	}{
		{name: "release without close", omp: true, args: []string{"worker"}},
		{name: "close another kind", args: []string{"worker", "--close"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newReleaseFixture(t, "idle", "")
			if test.omp {
				setOMPReleaseRoster(t, f)
			}
			addReleaseReport(t, f.state, "worker", false)
			observer, eventFile := writeOMPEventGeneration(t, f.state, ompEventGeneration)
			writeOMPEventBindingFor(t, f.state, "worker", ompEventGeneration)
			if got := f.run(t, test.args...); got.code != 0 {
				t.Fatalf("release exit=%d stderr=%q", got.code, got.stderr)
			}
			for _, path := range []string{observer, eventFile, ompevents.StatePath(f.state, "worker")} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("observer state was not preserved: %s (%v)", path, err)
				}
			}
		})
	}
}

func TestReleaseClosesDetachedOMPObserver(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	const name = "review-3"
	row := strings.Replace(releasedRow(name, "ws:p2"), "\tgrok\t", "\tomp\t", 1)
	f := newOrphanReleaseFixture(t, orphanAgents, orphanPanes, "", []string{row}, []fakecli.Rule{
		{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"name":"review-3","agent_status":"idle"}}}`},
		{Argv: []string{"pane", "close", "ws:p2"}},
		{Argv: []string{"pane", "get", "ws:p2"}, Stdout: `{"result":{"pane":{"pane_id":"ws:p2"}}}`},
	})
	observer, _ := writeOMPEventGeneration(t, f.state, ompEventGeneration)
	writeOMPEventBindingFor(t, f.state, name, ompEventGeneration)
	if got := f.run(t, name, "--close"); got.code != 0 || len(callsTo(got.calls, "pane", "close", "ws:p2")) != 1 {
		t.Fatalf("release exit=%d stderr=%q calls=%#v", got.code, got.stderr, got.calls)
	}
	for _, path := range []string{filepath.Dir(observer), ompevents.StatePath(f.state, name)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("closed orphan retained observer state: %s (%v)", path, err)
		}
	}
}
