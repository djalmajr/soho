package core

import (
	"os"
	"path/filepath"
	"testing"
)

// writeMarkerFile writes marker content beside a throwaway path and returns
// the marker path.
func writeMarkerFile(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "soho-mutation-x.soho-origin")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadCopyOriginMarkerFullGrammar(t *testing.T) {
	const head = "project=/repo/.git\nsource=/repo\ncreated=2026-11-30T12:00:00Z\n"

	t.Run("the three-line legacy form reads", func(t *testing.T) {
		marker, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head))
		if !ok || marker.Project != "/repo/.git" || marker.Source != "/repo" || marker.Worker != "" || marker.Terminal != "" || marker.Workspace != "" {
			t.Fatalf("marker=%#v ok=%t; want the legacy form with empty attribution", marker, ok)
		}
	})

	t.Run("the five-line form reads", func(t *testing.T) {
		marker, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+"worker=w\nterminal=p-1\n"))
		if !ok || marker.Worker != "w" || marker.Terminal != "p-1" || marker.Workspace != "" {
			t.Fatalf("marker=%#v ok=%t", marker, ok)
		}
	})

	t.Run("the six-line form reads with the workspace", func(t *testing.T) {
		marker, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+"worker=w\nterminal=p-1\nworkspace=ws\n"))
		if !ok || marker.Worker != "w" || marker.Terminal != "p-1" || marker.Workspace != "ws" {
			t.Fatalf("marker=%#v ok=%t", marker, ok)
		}
	})

	t.Run("a worker line alone reads (the writer's prefix order)", func(t *testing.T) {
		if marker, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+"worker=w\n")); !ok || marker.Worker != "w" {
			t.Fatalf("marker=%#v ok=%t", marker, ok)
		}
	})

	for _, name := range []struct {
		name  string
		extra string
	}{
		{"terminal without worker is rejected", "terminal=p-1\n"},
		{"worker after terminal is rejected (the writer's order)", "terminal=p-1\nworker=w\n"},
		{"workspace without worker and terminal is rejected", "workspace=ws\n"},
		{"workspace before terminal is rejected", "worker=w\nworkspace=ws\nterminal=p-1\n"},
		{"workspace after the chain without a terminal is rejected", "worker=w\nworkspace=ws\n"},
		{"two workspace lines are rejected", "worker=w\nterminal=p-1\nworkspace=ws\nworkspace=other\n"},
		{"an empty workspace value is rejected", "worker=w\nterminal=p-1\nworkspace=\n"},
		{"an unknown line is rejected", "worker=w\nterminal=p-1\nworkspace=ws\nextra=x\n"},
	} {
		t.Run(name.name, func(t *testing.T) {
			if marker, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+name.extra)); ok {
				t.Fatalf("marker=%#v read as valid; want rejection", marker)
			}
		})
	}

	t.Run("an empty value on a rejected form never attributes", func(t *testing.T) {
		if _, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+"worker=\nterminal=p-1\nworkspace=ws\n")); ok {
			t.Fatal("an empty worker value read as valid")
		}
	})

	t.Run("a marker of seven lines is rejected", func(t *testing.T) {
		if _, ok := ReadCopyOriginMarkerFull(writeMarkerFile(t, head+"worker=w\nterminal=p-1\nworkspace=ws\nworkspace=ws\n")); ok {
			t.Fatal("seven lines read as valid")
		}
	})
}

func TestReadCopyOriginMarkerCarriesThrough(t *testing.T) {
	const head = "project=/repo/.git\nsource=/repo\ncreated=2026-11-30T12:00:00Z\nworker=w\nterminal=p-1\nworkspace=ws\n"
	project, source, ok := ReadCopyOriginMarker(writeMarkerFile(t, head))
	if !ok || project != "/repo/.git" || source != "/repo" {
		t.Fatalf("project=%q source=%q ok=%t; want gc's reader to accept the six-line form", project, source, ok)
	}
}
