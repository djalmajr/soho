package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-784: the roster column helpers of the verified effective effort. The
// rows here are spawn-shaped: the 16 base columns a fresh spawn writes (mcp
// last at column 15), optionally padded to the effective-effort column 22.

func soh784WriteRoster(t *testing.T, rows ...string) string {
	t.Helper()
	dir := t.TempDir()
	body := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tburst\targs\teffort\tmcp\n" +
		strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "agents.tsv"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// soh784Row builds one spawn-shaped row: width is the total field count, so
// 16 is a row without the effective-effort column and 23 a row carrying it.
func soh784Row(t *testing.T, name string, width int, effortEffective string) string {
	t.Helper()
	if width < 16 {
		t.Fatalf("row width %d is below the 16 base columns", width)
	}
	f := []string{name, "p-" + name, "pi", "implementer", "family", "0", "/work", "now", "codex/model", "task", "implementer", "build", "", "native-args", "medium", ""}
	for len(f) < width {
		f = append(f, "")
	}
	if effortEffective != "" {
		f[effortEffectiveColumn] = effortEffective
	}
	return strings.Join(f, "\t")
}

func soh784Fields(t *testing.T, dir, name string) []string {
	t.Helper()
	line := RosterLine(dir, name)
	if line == "" {
		t.Fatalf("roster has no row for %q", name)
	}
	return strings.Split(line, "\t")
}

// [E1] The record path widens a fresh row to the column and writes the level,
// keeping every other field and every other row as they were.
func TestSoh784RosterRecordEffortEffectiveWritesTheColumn(t *testing.T) {
	dir := soh784WriteRoster(t, soh784Row(t, "worker", 16, ""), soh784Row(t, "other", 16, ""))
	RosterRecordEffortEffective(dir, "worker", "high")
	got := soh784Fields(t, dir, "worker")
	if len(got) != 23 || got[effortEffectiveColumn] != "high" {
		t.Fatalf("worker row=%q, want 23 fields with %q at column %d", got, "high", effortEffectiveColumn)
	}
	if got[8] != "codex/model" || got[14] != "medium" || got[15] != "" {
		t.Fatalf("other worker fields changed=%q", got)
	}
	if other := soh784Fields(t, dir, "other"); len(other) != 16 {
		t.Fatalf("other row widened=%q", other)
	}
}

// The record path expands a row older than the column without touching any
// other field, and rewrites every row of the name like RosterSetModel does.
func TestSoh784RosterRecordEffortEffectiveExpandsShortRows(t *testing.T) {
	dir := soh784WriteRoster(t, "w\tp1\tpi\timplementer", "w\tp2\tpi\treviewer")
	RosterRecordEffortEffective(dir, "w", "xhigh")
	rows := RosterRows(dir)
	if len(rows) != 2 {
		t.Fatalf("rows=%q", rows)
	}
	for i, row := range rows {
		f := strings.Split(row, "\t")
		if len(f) != 23 || f[effortEffectiveColumn] != "xhigh" {
			t.Fatalf("row %d=%q, want 23 fields with %q at column %d", i, f, "xhigh", effortEffectiveColumn)
		}
	}
	if last := strings.Split(rows[1], "\t"); last[1] != "p2" || last[3] != "reviewer" {
		t.Fatalf("last row identity changed=%q", last)
	}
}

// [E2] The update path refreshes only rows that carry the column: a row older
// than the column keeps its width and keeps reading as empty.
func TestSoh784RosterUpdateEffortEffectiveTouchesOnlyRowsWithTheColumn(t *testing.T) {
	dir := soh784WriteRoster(t, soh784Row(t, "recorded", 23, "medium"), soh784Row(t, "older", 16, ""))
	RosterUpdateEffortEffective(dir, "recorded", "high")
	got := soh784Fields(t, dir, "recorded")
	if len(got) != 23 || got[effortEffectiveColumn] != "high" {
		t.Fatalf("recorded row=%q, want column %d refreshed to %q at unchanged width", got, effortEffectiveColumn, "high")
	}
	RosterUpdateEffortEffective(dir, "older", "high")
	if older := soh784Fields(t, dir, "older"); len(older) != 16 || RosterEffortEffective(older) != "" {
		t.Fatalf("older row widened or given a value=%q", older)
	}
}

// [E2] A row without the column reads as empty; a row carrying it reads its
// value back.
func TestSoh784RosterEffortEffectiveReadsAMissingColumnAsEmpty(t *testing.T) {
	if got := RosterEffortEffective(strings.Split(soh784Row(t, "w", 16, ""), "\t")); got != "" {
		t.Fatalf("missing column read=%q, want empty", got)
	}
	if got := RosterEffortEffective(strings.Split(soh784Row(t, "w", 23, "high"), "\t")); got != "high" {
		t.Fatalf("present column read=%q, want %q", got, "high")
	}
	dir := soh784WriteRoster(t, soh784Row(t, "worker", 23, "low"))
	if got := RosterEffortEffective(strings.Split(RosterLine(dir, "worker"), "\t")); got != "low" {
		t.Fatalf("roster row read=%q, want %q", got, "low")
	}
}
