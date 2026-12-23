package wait

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// The paths of a warning are repository data: on one line and without a live
// control character. It names five hits, each with the place of the old text.
func TestStaleWarningText(t *testing.T) {
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	old := platform.Stderr
	platform.Stderr = &stderr
	defer func() { platform.Stderr = old }()
	hits := []gittree.StaleValue{
		{Path: "docs/old.md", Line: 2, Source: "line", From: "ci.yml:14"},
		{Path: "a\nb.md", Line: 3, Source: "string", From: "c\u202ed.yml:4"},
		{Path: "docs/pin.md", Line: 5, Source: "declared", From: "report"},
	}
	warnStaleValues(sd, "worker", "r.md", gittree.StaleValues{Total: 3, Hits: hits})
	out := stderr.String()
	if strings.Count(out, "\n") != 1 || strings.Contains(out, "\u202e") {
		t.Fatalf("warning is not one clean line: %q", out)
	}
	want := `docs/old.md:2 still has a text that this change replaced at ci.yml:14 before the change; ` +
		`a\nb.md:3 still has a text that this change replaced at c\u202ed.yml:4 before the change; ` +
		`docs/pin.md:5 still has a text that the report declares as changed. Update`
	if !strings.Contains(out, want) {
		t.Fatalf("warning = %q, want it to hold %q", out, want)
	}
	stderr.Reset()
	warnStaleValues(sd, "worker", "next.md", gittree.StaleValues{})
	if stderr.Len() != 0 {
		t.Fatalf("no hits warned: %q", stderr.String())
	}
}

// Without a report, a matcher or time, the settle starts no audit.
func TestStaleSettleWithoutEvidence(t *testing.T) {
	later := platform.Now().Add(time.Minute)
	for name, run := range map[string]func(line *jsonjs.Object) gittree.StaleValues{
		"no matcher": func(line *jsonjs.Object) gittree.StaleValues {
			return settledStaleValues(t.TempDir(), "r.md", "", true, later, platform.Env{}, "", nil, line)
		},
		"no sidecar": func(line *jsonjs.Object) gittree.StaleValues {
			return settledStaleValues(t.TempDir(), "r.md", "", true, later, platform.Env{}, "", snapshotNeverMatches, line)
		},
		"deadline ended": func(line *jsonjs.Object) gittree.StaleValues {
			return settledStaleValues(t.TempDir(), "r.md", "", true, platform.Now().Add(-time.Second), platform.Env{}, "", snapshotNeverMatches, line)
		},
	} {
		line := jsonjs.O("agent", "worker")
		if got := run(line); got.Total != 0 || len(line.Keys()) != 1 {
			t.Fatalf("%s: %+v, keys %v", name, got, line.Keys())
		}
	}
}

func snapshotNeverMatches(context.Context, platform.Env, string, string, string) bool { return false }

// The wait's own emitter adds idle_alerts and serves the blocking dispatch, so
// the line goes only through it, once, before the warning.
func TestStaleEmitUsesTheGivenEmitter(t *testing.T) {
	var stdout bytes.Buffer
	old := platform.Stdout
	platform.Stdout = &stdout
	defer func() { platform.Stdout = old }()
	line := jsonjs.O("agent", "worker")
	var got []*jsonjs.Object
	emitWithStaleValues(func(value *jsonjs.Object) { got = append(got, value) }, t.TempDir(), "worker", "r.md", "", true, platform.Now().Add(time.Minute), platform.Env{}, "", nil, line)
	if len(got) != 1 || got[0] != line || stdout.Len() != 0 {
		t.Fatalf("emitted %d lines, stdout %q; want the one line and no direct print", len(got), stdout.String())
	}
}

// The JSON line is raw terminal output: unsafe characters of a path are
// written as escapes, and an ordinary path stays as it is.
func TestStalePathEscapes(t *testing.T) {
	for path, want := range map[string]string{
		"docs/ação \"a\"\\b.md": "docs/ação \"a\"\\b.md",
		"a\u009bb\u202ec\nd.md": `a\u009bb\u202ec\nd.md`,
	} {
		if got := gittree.EscapeStalePath(path); got != want {
			t.Errorf("EscapeStalePath(%q) = %q, want %q", path, got, want)
		}
	}
}

// Only the metrics line says that the time limit ended the audit.
func TestStaleMetricsTimeout(t *testing.T) {
	for total, want := range map[int]string{staleTimedOut: `"stale_skipped":"timeout"`, 3: `"stale_values":3`, 0: ""} {
		out := metricsLine(t.TempDir(), "worker", "r.md", "", nil, 0, total, verifySummary{})
		if want != "" && !strings.Contains(out, want) || strings.Count(out, "stale_") != min(len(want), 1) {
			t.Errorf("total %d: %s, want %q", total, out, want)
		}
	}
}
