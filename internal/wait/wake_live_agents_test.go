package wait

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func writeLiveAgentWake(t *testing.T, f *hcWakeFixture, address, agents string, owner bool) {
	t.Helper()
	for _, dir := range []string{filepath.Join(f.sd, "wakes"), filepath.Join(f.sd, "wake-owners")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wakes", address), []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}
	if owner {
		if err := os.WriteFile(filepath.Join(f.sd, "wake-owners", address), []byte("t1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type liveAgentStateEntry struct {
	dir  bool
	mode os.FileMode
	body string
}

func liveAgentStateSnapshot(t *testing.T, root string) map[string]liveAgentStateEntry {
	t.Helper()
	entries := make(map[string]liveAgentStateEntry)
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := liveAgentStateEntry{dir: entry.IsDir(), mode: info.Mode()}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.body = string(data)
		}
		entries[filepath.ToSlash(rel)] = item
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestLiveAgentsFiltersRecordsWithoutWrites(t *testing.T) {
	for _, tc := range []struct {
		name, listing, agents string
		owner                 bool
		want                  map[string]bool
	}{
		{name: "live record covers agents", listing: `{"terminals":[{"address":"t9","state":"live","parent":"t1"}]}`, agents: "a1\na2\n", owner: true, want: map[string]bool{"a1": true, "a2": true}},
		{name: "stale record does not cover", listing: `{"terminals":[]}`, agents: "a1\n", owner: true, want: map[string]bool{}},
		{name: "record without owner does not cover", listing: `{"terminals":[{"address":"t9","state":"live","parent":"t1"}]}`, agents: "a1\n", owner: false, want: map[string]bool{}},
		{name: "other parent does not cover", listing: `{"terminals":[{"address":"t9","state":"live","parent":"t2"}]}`, agents: "a1\n", owner: true, want: map[string]bool{}},
		{name: "missing stores stay missing", listing: `{"terminals":[{"address":"t9","state":"live","parent":"t1"}]}`, want: map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcWakeFixture(t, "1", "none")
			f.installHc(t, fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: tc.listing})
			if tc.agents != "" {
				writeLiveAgentWake(t, f, "t9", tc.agents, tc.owner)
			}
			before := liveAgentStateSnapshot(t, f.sd)
			got, err := LiveWakeAgents(backend.New(f.env), "t1", f.sd)
			if err != nil {
				t.Fatalf("LiveWakeAgents: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("agents=%v, want %v", got, tc.want)
			}
			after := liveAgentStateSnapshot(t, f.sd)
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("state changed:\nbefore=%v\nafter=%v", before, after)
			}
			listings := 0
			for _, call := range f.hcCalls(t) {
				if len(call.Argv) == 2 && call.Argv[0] == "ls" && call.Argv[1] == "--json" {
					listings++
				}
			}
			if listings != 1 {
				t.Fatalf("Core listings=%d, want exactly one", listings)
			}
		})
	}
}
