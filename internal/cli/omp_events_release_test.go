package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/ompevents"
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

func writeOMPEventBindingFor(t *testing.T, state, gen string) {
	t.Helper()
	dir := filepath.Join(state, "omp-events")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binding, _ := json.Marshal(ompevents.LaunchState{
		Generation: gen,
		EventFile:  filepath.Join(dir, gen, "events.jsonl"),
	})
	if err := os.WriteFile(ompevents.StatePath(state, "worker"), append(binding, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRemovesOnlyOwnedOMPGeneration(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	addReleaseReport(t, f.state, "worker", false)
	observer, eventFile := writeOMPEventGeneration(t, f.state, ompEventGeneration)
	writeOMPEventBindingFor(t, f.state, ompEventGeneration)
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
	f := newReleaseFixture(t, "idle", "")
	addReleaseReport(t, f.state, "worker", false)
	oldGen := "11111111111111111111111111111111"
	oldObserver, _ := writeOMPEventGeneration(t, f.state, oldGen)
	observer, eventFile := writeOMPEventGeneration(t, f.state, ompEventGeneration)
	writeOMPEventBindingFor(t, f.state, ompEventGeneration)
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
