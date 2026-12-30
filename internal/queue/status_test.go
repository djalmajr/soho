//go:build !windows

package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
)

type statusHolderJSON struct {
	Slot           int    `json:"slot"`
	Held           bool   `json:"held"`
	Priority       string `json:"priority,omitempty"`
	Label          string `json:"label,omitempty"`
	Project        string `json:"project,omitempty"`
	PID            int    `json:"pid,omitempty"`
	Since          string `json:"since,omitempty"`
	AgeSecs        *int64 `json:"age_seconds,omitempty"`
	MaxHoldSeconds *int64 `json:"max_hold_seconds,omitempty"`
	OverMaxHold    *bool  `json:"over_max_hold,omitempty"`
}

type statusWaitingJSON struct {
	Position int    `json:"position"`
	Priority string `json:"priority"`
	Aged     bool   `json:"aged"`
	Label    string `json:"label"`
	Project  string `json:"project"`
	PID      int    `json:"pid"`
	Arrival  string `json:"arrival"`
	AgeSecs  int64  `json:"age_seconds"`
}

type statusDocJSON struct {
	Schema  int                 `json:"schema"`
	Slots   int                 `json:"slots"`
	Holders []statusHolderJSON  `json:"holders"`
	Waiting []statusWaitingJSON `json:"waiting"`
}

func statusConfig(qdir string, slots int) RunConfig {
	return RunConfig{Dir: qdir, Slots: slots, Env: platform.EnvFromOS()}
}

func runStatusJSON(t *testing.T, cfg RunConfig) (string, statusDocJSON) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := Status([]string{"status", "--json"}, cfg, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("status --json code=%d stderr=%q, want 0 silent", code, errBuf.String())
	}
	raw := out.String()
	if strings.Count(strings.TrimSpace(raw), "\n") != 0 {
		t.Fatalf("status --json = %q, want one line", raw)
	}
	var doc statusDocJSON
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("status --json %q: %v", raw, err)
	}
	return raw, doc
}

// parsedStatusText is the text status output split by column: the
// holder and waiting tables, each row aligned with its headers.
// Column boundaries come from the header line's column starts (the
// tabwriter alignment), so a cell containing spaces (SINCE) stays
// one cell, unlike strings.Fields.
type parsedStatusText struct {
	holderHeaders  []string
	holders        [][]string
	waitingHeaders []string
	waiting        [][]string
}

// isBlockedLine reports a status blocked-reason line (`<pos>: waiting for …`).
func isBlockedLine(line string) bool {
	idx := strings.Index(line, ": waiting for ")
	if idx < 1 {
		return false
	}
	for _, c := range line[:idx] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func statusColumnStarts(header string) ([]string, []int) {
	headers := strings.Fields(header)
	starts := make([]int, len(headers))
	off := 0
	for i, h := range headers {
		idx := strings.Index(header[off:], h)
		if idx < 0 {
			starts[i] = off
			continue
		}
		starts[i] = off + idx
		off = starts[i] + len(h)
	}
	return headers, starts
}

func statusRowCells(line string, starts []int) []string {
	if len(line) < starts[len(starts)-1] {
		line += strings.Repeat(" ", starts[len(starts)-1]-len(line))
	}
	cells := make([]string, len(starts))
	for i, start := range starts {
		end := len(line)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		cells[i] = strings.TrimSpace(line[start:end])
	}
	return cells
}

func parseStatusText(t *testing.T, text string) parsedStatusText {
	t.Helper()
	var parsed parsedStatusText
	var starts []int
	inWaiting := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "SLOT\t") || strings.HasPrefix(line, "SLOT "):
			parsed.holderHeaders, starts = statusColumnStarts(line)
			inWaiting = false
		case strings.HasPrefix(line, "POS\t") || strings.HasPrefix(line, "POS "):
			parsed.waitingHeaders, starts = statusColumnStarts(line)
			inWaiting = true
		case strings.TrimSpace(line) == "" || strings.HasPrefix(line, "waiting:") || strings.HasPrefix(line, "* aged") || isBlockedLine(line):
			starts = nil
		case starts != nil && !inWaiting:
			parsed.holders = append(parsed.holders, statusRowCells(line, starts))
		case starts != nil && inWaiting:
			parsed.waiting = append(parsed.waiting, statusRowCells(line, starts))
		}
	}
	if parsed.holderHeaders == nil {
		t.Fatalf("status text=%q, want a SLOT header row", text)
	}
	return parsed
}

func statusCell(t *testing.T, headers, row []string, name string) string {
	t.Helper()
	for i, h := range headers {
		if h == name {
			if i >= len(row) {
				t.Fatalf("row %v has no %s cell", row, name)
			}
			return row[i]
		}
	}
	t.Fatalf("headers %v have no %s column", headers, name)
	return ""
}

// E1: a missing queue directory is an empty queue, and status creates
// nothing (no directory, no lock files).
func TestStatusEmptyMissingDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-queue")

	raw, doc := runStatusJSON(t, statusConfig(missing, 2))
	if doc.Schema != 1 || doc.Slots != 2 || len(doc.Holders) != 2 || len(doc.Waiting) != 0 {
		t.Fatalf("doc=%+v raw=%s", doc, raw)
	}
	for i, h := range doc.Holders {
		if h.Slot != i || h.Held {
			t.Fatalf("holder %d = %+v, want free slot", i, h)
		}
	}
	if !strings.Contains(raw, `"waiting":[]`) {
		t.Fatalf("raw=%s, want waiting:[]", raw)
	}
	if strings.Contains(raw, "identity") || strings.Contains(raw, missing) || strings.Contains(raw, ".json") {
		t.Fatalf("raw=%s leaks identity/path/file name", raw)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing dir after status: err=%v, want still absent", err)
	}

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(missing, 2), &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	text := out.String()
	for _, want := range []string{"SLOT", "STATE", "PRIORITY", "LABEL", "PROJECT", "PID", "SINCE", "free", "waiting: none"} {
		if !strings.Contains(text, want) {
			t.Fatalf("status text=%q, want %q", text, want)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing dir after text status: err=%v, want still absent", err)
	}

}

// treeSnapshot lists the whole queue tree: relative path, kind, mode,
// size and mtime for every entry, root included.
func treeSnapshot(t *testing.T, root string) []string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		kind := "file"
		if info.IsDir() {
			kind = "dir"
		}
		lines = append(lines, fmt.Sprintf("%s|%s|%04o|%d|%d", filepath.ToSlash(rel), kind, info.Mode().Perm(), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// F1: status writes nothing in a queue tree that already has waiting/ and
// slots/, a waiting ticket and a holder record, but no scan.lock and no
// slot lock files. The whole-tree listing (names, modes, sizes, mtimes,
// root included) must be identical after text and JSON runs, so a scan
// lock taken through core.LockPath (creates+unlinks scan.lock, changing
// the root dir mtime) and a slot probe through the creating opener (new
// slots/N.lock files) both fail here.
func TestStatusWritesNothingExistingTree(t *testing.T) {
	qdir := filepath.Join(t.TempDir(), "queue")
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now.Add(-time.Minute), PID: os.Getpid(),
		Label: "waiting-live", Project: "proj",
	})
	if err := writeHolderRecord(qdir, 0, Ticket{
		Priority: PriorityE2E, Arrival: now.Add(-2 * time.Minute), PID: os.Getpid(),
		Label: "stale-holder", Project: "proj",
	}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Preconditions that keep the test discriminating: no lock files exist
	// for a creating opener or core.LockPath to (re)create.
	for _, lock := range []string{scanLockPath(qdir), slotLockPath(qdir, 0), slotLockPath(qdir, 1)} {
		if _, err := os.Lstat(lock); !os.IsNotExist(err) {
			t.Fatalf("precondition: %s exists (err=%v), want no lock files before status", lock, err)
		}
	}
	before := treeSnapshot(t, qdir)
	if len(before) < 5 {
		t.Fatalf("precondition: tree snapshot %q too small to discriminate writes", before)
	}

	cfg := statusConfig(qdir, 2)
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "waiting-live") {
		t.Fatalf("status text=%q, want the waiting ticket read from the tree", out.String())
	}
	_, doc := runStatusJSON(t, cfg)
	if len(doc.Waiting) != 1 || doc.Waiting[0].Label != "waiting-live" {
		t.Fatalf("status --json waiting=%+v, want the waiting ticket read from the tree", doc.Waiting)
	}

	after := treeSnapshot(t, qdir)
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		t.Fatalf("status changed the queue tree:\nbefore:\n%s\nafter:\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	for _, lock := range []string{scanLockPath(qdir), slotLockPath(qdir, 0), slotLockPath(qdir, 1)} {
		if _, err := os.Lstat(lock); !os.IsNotExist(err) {
			t.Fatalf("%s created by status (err=%v)", lock, err)
		}
	}
}

// F2: a holder record left on disk with the slot lock free (the owner died
// and every descendant holding the descriptor is gone) shows a free slot:
// JSON exactly {"slot":0,"held":false}, text free with dashes.
func TestStatusFreeSlotStaleHolderRecord(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	if err := writeHolderRecord(qdir, 0, Ticket{
		Priority: PriorityRelease, Arrival: now.Add(-2 * time.Hour), PID: 424242,
		Label: "stale-holder", Project: "old-proj",
	}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// The slot lock file exists but is unlocked: the slot is free, as
	// status must observe (held:false below would fail if it were held).
	if err := os.WriteFile(slotLockPath(qdir, 0), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(slotRecordPath(qdir, 0)); err != nil {
		t.Fatalf("precondition: stale holder record missing: %v", err)
	}

	raw, doc := runStatusJSON(t, statusConfig(qdir, 1))
	if !strings.Contains(raw, `"holders":[{"slot":0,"held":false}]`) {
		t.Fatalf("raw=%s, want holders exactly [{\"slot\":0,\"held\":false}]", raw)
	}
	if len(doc.Holders) != 1 || doc.Holders[0].Held || doc.Holders[0].PID != 0 {
		t.Fatalf("holders=%+v, want one free slot with no record fields", doc.Holders)
	}
	for _, leaked := range []string{"stale-holder", "old-proj", "424242", `"priority"`} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("raw=%s leaks stale record field %q", raw, leaked)
		}
	}

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	text := out.String()
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 11 && fields[0] == "0" {
			if strings.Join(fields, " ") != "0 free - - - - - - - - -" {
				t.Fatalf("holder row=%q, want free slot with dashes", line)
			}
			return
		}
	}
	t.Fatalf("status text=%q, want a slot 0 holder row", text)
}

// E2: a real `queue run` holder plus two waiting `queue run`s of different
// priorities, reported in effective order in text and JSON.
func TestStatusHolderAndWaiters(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	holder := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--priority", "e2e", "--label", "status-holder"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	holderPidStr := waitFile(t, pidFile)
	t.Cleanup(func() {
		if n, err := strconv.Atoi(strings.TrimSpace(holderPidStr)); err == nil && n > 0 {
			_ = syscall.Kill(n, syscall.SIGKILL)
		}
	})

	normal := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--label", "wait-normal"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	waitForWaiting(t, Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, "wait-normal")
	release := startQueueRun(t, p, qdir, 1,
		append([]string{"run", "--priority", "release", "--label", "wait-release"}, append([]string{"--"}, payloadArgv("exit", "0")...)...)...)
	waitForWaiting(t, Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}, "wait-release")

	raw, doc := runStatusJSON(t, statusConfig(qdir, 1))
	if doc.Slots != 1 || len(doc.Holders) != 1 || !doc.Holders[0].Held {
		t.Fatalf("doc=%+v raw=%s", doc, raw)
	}
	h := doc.Holders[0]
	if h.Priority != "e2e" || h.Label != "status-holder" || h.PID == 0 || h.Since == "" || h.AgeSecs == nil {
		t.Fatalf("holder=%+v raw=%s", h, raw)
	}
	if _, err := time.Parse(time.RFC3339, h.Since); err != nil {
		t.Fatalf("holder since %q: %v", h.Since, err)
	}
	if len(doc.Waiting) != 2 {
		t.Fatalf("waiting=%+v raw=%s", doc.Waiting, raw)
	}
	// Release arrived second but outranks normal.
	if doc.Waiting[0].Label != "wait-release" || doc.Waiting[0].Position != 1 || doc.Waiting[0].Priority != "release" || doc.Waiting[0].Aged {
		t.Fatalf("waiting[0]=%+v, want release first", doc.Waiting[0])
	}
	if doc.Waiting[1].Label != "wait-normal" || doc.Waiting[1].Position != 2 || doc.Waiting[1].Priority != "normal" || doc.Waiting[1].Aged {
		t.Fatalf("waiting[1]=%+v, want normal second", doc.Waiting[1])
	}
	for _, w := range doc.Waiting {
		if w.PID == 0 || w.Arrival == "" {
			t.Fatalf("waiter=%+v missing pid/arrival", w)
		}
		if _, err := time.Parse(time.RFC3339, w.Arrival); err != nil {
			t.Fatalf("waiter arrival %q: %v", w.Arrival, err)
		}
	}
	if strings.Contains(raw, "identity") || strings.Contains(raw, qdir) || strings.Contains(raw, ".json") {
		t.Fatalf("raw=%s leaks identity/path/file name", raw)
	}

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	text := out.String()
	parsed := parseStatusText(t, text)
	if strings.Join(parsed.holderHeaders, " ") != "SLOT STATE PRIORITY LABEL PROJECT PID SINCE LOCKS WEIGHT USUAL TASK" {
		t.Fatalf("holder headers=%v, want SLOT STATE PRIORITY LABEL PROJECT PID SINCE LOCKS WEIGHT USUAL TASK", parsed.holderHeaders)
	}
	if len(parsed.holders) != 1 {
		t.Fatalf("holder rows=%v, want exactly one", parsed.holders)
	}
	row := parsed.holders[0]
	cell := func(name string) string { return statusCell(t, parsed.holderHeaders, row, name) }
	if cell("SLOT") != "0" || cell("STATE") != "held" || cell("PRIORITY") != "e2e" || cell("LABEL") != "status-holder" {
		t.Fatalf("holder row=%v, want 0 held e2e status-holder in their columns", row)
	}
	if cell("PROJECT") != h.Project || cell("PID") != strconv.Itoa(h.PID) {
		t.Fatalf("holder row=%v, want PROJECT/PID of %+v", row, h)
	}
	if since := cell("SINCE"); !strings.Contains(since, " (") || !strings.HasSuffix(since, ")") {
		t.Fatalf("SINCE cell=%q, want '<time> (<age>)'", since)
	}
	if strings.Join(parsed.waitingHeaders, " ") != "POS PRIORITY LABEL PROJECT PID AGE LOCKS WEIGHT TASK" {
		t.Fatalf("waiting headers=%v, want POS PRIORITY LABEL PROJECT PID AGE LOCKS WEIGHT TASK", parsed.waitingHeaders)
	}
	if len(parsed.waiting) != 2 {
		t.Fatalf("waiting rows=%v, want two", parsed.waiting)
	}
	for i, wrow := range parsed.waiting {
		w := doc.Waiting[i]
		wcell := func(name string) string { return statusCell(t, parsed.waitingHeaders, wrow, name) }
		if wcell("POS") != strconv.Itoa(w.Position) || wcell("PRIORITY") != w.Priority || wcell("LABEL") != w.Label || wcell("PROJECT") != w.Project || wcell("PID") != strconv.Itoa(w.PID) {
			t.Fatalf("waiting row %d=%v, want %+v in its columns (release before normal)", i, wrow, w)
		}
		if _, err := time.ParseDuration(wcell("AGE")); err != nil {
			t.Fatalf("waiting row %d AGE=%q: %v", i, wcell("AGE"), err)
		}
	}
	if strings.Contains(text, qdir) {
		t.Fatalf("status text=%q leaks the queue path", text)
	}

	// Release the holder payload so the waiters run and finish.
	killPayloadPid(t, pidFile)
	if code := holder.waitCode(t); code != 137 {
		t.Fatalf("holder=%d stderr=%q, want 137", code, holder.stderr())
	}
	if code := release.waitCode(t); code != 0 {
		t.Fatalf("release waiter=%d stderr=%q", code, release.stderr())
	}
	if code := normal.waitCode(t); code != 0 {
		t.Fatalf("normal waiter=%d stderr=%q", code, normal.stderr())
	}
}

// E2 (aging): an aged normal ticket sorts as e2e — above a fresh e2e ticket
// that arrived later — and carries the aged marker in text and JSON.
func TestStatusAgedWaiter(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now.Add(-2 * time.Hour), PID: os.Getpid(),
		Label: "aged-normal", Project: "proj",
	})
	writeTicketFile(t, qdir, Ticket{
		Priority: PriorityE2E, Arrival: now.Add(-time.Minute), PID: os.Getpid(),
		Label: "fresh-e2e", Project: "proj",
	})
	cfg := statusConfig(qdir, 1) // default aging (60m via RunConfig.Aging set below)
	cfg.Aging = 60 * time.Minute

	_, doc := runStatusJSON(t, cfg)
	if len(doc.Waiting) != 2 || doc.Waiting[0].Label != "aged-normal" || !doc.Waiting[0].Aged || doc.Waiting[0].Priority != "normal" {
		t.Fatalf("waiting=%+v, want aged normal first with aged=true", doc.Waiting)
	}
	if doc.Waiting[1].Label != "fresh-e2e" || doc.Waiting[1].Aged {
		t.Fatalf("waiting[1]=%+v, want fresh e2e second, not aged", doc.Waiting[1])
	}

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "normal*") || !strings.Contains(text, "* aged") {
		t.Fatalf("status text=%q, want normal* marker and footnote", text)
	}
	if strings.Index(text, "aged-normal") > strings.Index(text, "fresh-e2e") {
		t.Fatalf("status text=%q, aged waiter must sort first", text)
	}
}

// E3: a dead waiter's ticket is filtered out of the view but left on disk.
func TestStatusDeadWaiterLeftOnDisk(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "enqueue-exit", qdir, "dead-waiter", "proj", ready)
	if err := h.wait(t); err != nil {
		t.Fatalf("enqueue-exit helper: %v", err)
	}
	entries, err := os.ReadDir(waitingDir(qdir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("waiting before status = %v %v", entries, err)
	}
	deadPath := filepath.Join(waitingDir(qdir), entries[0].Name())

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d stderr=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "dead-waiter") || !strings.Contains(out.String(), "waiting: none") {
		t.Fatalf("status=%q, want dead waiter hidden and waiting: none", out.String())
	}
	if _, err := os.Stat(deadPath); err != nil {
		t.Fatalf("dead ticket removed by status: %v", err)
	}

	raw, doc := runStatusJSON(t, statusConfig(qdir, 1))
	if len(doc.Waiting) != 0 || strings.Contains(raw, "dead-waiter") {
		t.Fatalf("json doc=%+v raw=%s, want no waiting", doc, raw)
	}
	if _, err := os.Stat(deadPath); err != nil {
		t.Fatalf("dead ticket removed by status --json: %v", err)
	}
}

// A held slot whose record is unreadable shows dashes in text and carries
// only slot/held in JSON.
func TestStatusHeldUnreadableRecord(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "acquire-block", qdir, "holder-label", "holder-proj", ready)
	_ = waitFile(t, ready)
	defer func() { h.kill(t) }()

	if err := os.WriteFile(slotRecordPath(qdir, 0), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, doc := runStatusJSON(t, statusConfig(qdir, 1))
	if len(doc.Holders) != 1 || !doc.Holders[0].Held || doc.Holders[0].PID != 0 || doc.Holders[0].Label != "" {
		t.Fatalf("holders=%+v raw=%s, want held with no record fields", doc.Holders, raw)
	}
	if strings.Contains(raw, `"priority"`) {
		t.Fatalf("raw=%s, want only slot and held for unreadable record", raw)
	}

	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "held") || strings.Contains(out.String(), "holder-label") {
		t.Fatalf("status=%q, want held with dashes, no stale label", out.String())
	}
}

// E5: a held slot past its recorded max hold shows `over <limit>` in
// text and over_max_hold:true in JSON; under the limit it shows
// over_max_hold:false. A pre-max-hold record (no field) reads as 0.
func TestStatusMaxHoldOverAndUnder(t *testing.T) {
	acquireWith := func(qdir string, since time.Time, maxHold time.Duration) *Hold {
		t.Helper()
		o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), MaxHold: maxHold, Now: func() time.Time { return since }}
		ticket, err := Enqueue(o, PriorityNormal, "mh-holder", "proj")
		if err != nil {
			t.Fatal(err)
		}
		hold, err := Acquire(context.Background(), o, ticket, 10*time.Millisecond, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hold.Release() })
		return hold
	}

	// Over: since 2s ago, limit 1s.
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	hold := acquireWith(qdir, now.Add(-2*time.Second), time.Second)
	if !hold.Since.Equal(now.Add(-2 * time.Second)) {
		t.Fatalf("hold.Since=%s, want the fixed past start", hold.Since)
	}
	// The record on disk carries the effective limit.
	_, _, recMaxHold := readHolderRecordFull(qdir, 0)
	if recMaxHold != time.Second {
		t.Fatalf("record max hold=%s, want 1s", recMaxHold)
	}
	raw, doc := runStatusJSON(t, statusConfig(qdir, 1))
	if len(doc.Holders) != 1 || !doc.Holders[0].Held {
		t.Fatalf("holders=%+v raw=%s, want one held slot", doc.Holders, raw)
	}
	h := doc.Holders[0]
	if h.MaxHoldSeconds == nil || *h.MaxHoldSeconds != 1 {
		t.Fatalf("holder=%+v raw=%s, want max_hold_seconds=1", h, raw)
	}
	if h.OverMaxHold == nil || !*h.OverMaxHold {
		t.Fatalf("holder=%+v raw=%s, want over_max_hold:true", h, raw)
	}
	if !strings.Contains(raw, `"over_max_hold":true`) {
		t.Fatalf("raw=%s, want over_max_hold:true literal", raw)
	}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "over 1s") {
		t.Fatalf("status text=%q, want 'over 1s' in the SINCE cell", out.String())
	}
	_ = hold.Release()

	// Under: since now, limit 60s.
	qdir2, _ := queueDir(t)
	_ = acquireWith(qdir2, time.Now().UTC(), 60*time.Second)
	raw, doc = runStatusJSON(t, statusConfig(qdir2, 1))
	if len(doc.Holders) != 1 || doc.Holders[0].MaxHoldSeconds == nil || *doc.Holders[0].MaxHoldSeconds != 60 {
		t.Fatalf("holders=%+v raw=%s, want max_hold_seconds=60", doc.Holders, raw)
	}
	if doc.Holders[0].OverMaxHold == nil || *doc.Holders[0].OverMaxHold {
		t.Fatalf("holders=%+v raw=%s, want over_max_hold:false", doc.Holders, raw)
	}
	if !strings.Contains(raw, `"over_max_hold":false`) {
		t.Fatalf("raw=%s, want over_max_hold:false literal", raw)
	}
	out.Reset()
	errBuf.Reset()
	if code := Status([]string{"status"}, statusConfig(qdir2, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status code=%d stderr=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), ", over ") {
		t.Fatalf("status text=%q, want no over marker under the limit", out.String())
	}

	// Legacy record without max_hold_seconds reads as 0 / not over.
	qdir3, _ := queueDir(t)
	hold3 := acquireWith(qdir3, time.Now().UTC(), time.Hour)
	if err := writeHolderRecord(qdir3, 0, hold3.Ticket, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	raw, doc = runStatusJSON(t, statusConfig(qdir3, 1))
	if len(doc.Holders) != 1 || doc.Holders[0].MaxHoldSeconds == nil || *doc.Holders[0].MaxHoldSeconds != 0 {
		t.Fatalf("holders=%+v raw=%s, want max_hold_seconds=0 for a legacy record", doc.Holders, raw)
	}
	if doc.Holders[0].OverMaxHold == nil || *doc.Holders[0].OverMaxHold {
		t.Fatalf("holders=%+v raw=%s, want over_max_hold:false for a legacy record", doc.Holders, raw)
	}
}

// E6: status applies check 3 with the same reason the grant
// round gives for a waiter held back only by the memory
// available now, in text and in --json.
func TestStatusCheck3BlocksWaiter(t *testing.T) {
	qdir, _ := queueDir(t)
	procs := []procInfo{{PID: os.Getpid(), PPID: 1, PGID: os.Getpid(), RSS: 1 << 30}}
	machine := fitMachine(16<<30, 12<<30, 8)
	procReader := func() ([]procInfo, error) { return procs, nil }
	o := Options{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader: func() hostpressure.Machine { return machine },
		ProcReader:    procReader, ReservePercent: 20, PressureWait: 5 * time.Minute}
	holder, err := EnqueueWith(o, PriorityNormal, "holder", "proj", EnqueueSpec{WeightMemoryBytes: 6 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, holder)
	if err != nil || !ok {
		t.Fatalf("holder TryAcquire ok=%v err=%v", ok, err)
	}
	defer func() { _ = hold.Release() }()
	time.Sleep(2 * time.Millisecond)
	waiter, err := EnqueueWith(o, PriorityNormal, "candidate", "proj", EnqueueSpec{WeightMemoryBytes: 4 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Remove() }()
	_, ok, err, _, _, _, _, reasons := tryAcquire(o, waiter, 0)
	if err != nil || ok {
		t.Fatalf("waiter tryAcquire ok=%v err=%v, want refused", ok, err)
	}
	if len(reasons) != 1 || reasons[0] != "needs 4.0 GB and 2.0 cores; 3.8 GB and 4.4 cores are free" {
		t.Fatalf("tryAcquire reasons=%v, want the check-3 reason", reasons)
	}
	cfg := RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader: func() hostpressure.Machine { return machine },
		ProcReader:    procReader, ReservePercent: 20, PressureWait: 5 * time.Minute}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d err=%q", code, errBuf.String())
	}
	text := out.String()
	if !strings.Contains(text, "1: needs 4.0 GB and 2.0 cores; 3.8 GB and 4.4 cores are free") {
		t.Fatalf("status text=%q, want the check-3 blocked line", text)
	}
	if !strings.Contains(text, "now 12.0 GB available, 3.8 GB for a new job") {
		t.Fatalf("status text=%q, want the check-3 capacity suffix", text)
	}
	out.Reset()
	errBuf.Reset()
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Waiting []struct {
			Label     string   `json:"label"`
			BlockedBy []string `json:"blocked_by"`
		} `json:"waiting"`
		Capacity struct {
			AvailableMemoryBytes *int64 `json:"available_memory_bytes"`
			StartableMemoryBytes *int64 `json:"startable_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("status --json %q: %v", out.String(), err)
	}
	if len(doc.Waiting) != 1 || len(doc.Waiting[0].BlockedBy) != 1 || doc.Waiting[0].BlockedBy[0] != reasons[0] {
		t.Fatalf("json waiting=%+v, want blocked_by equal to the grant round reason %v", doc.Waiting, reasons)
	}
	if doc.Capacity.AvailableMemoryBytes == nil || *doc.Capacity.AvailableMemoryBytes != 12<<30 {
		t.Fatalf("available=%v, want 12 GiB", doc.Capacity.AvailableMemoryBytes)
	}
	if doc.Capacity.StartableMemoryBytes == nil || *doc.Capacity.StartableMemoryBytes != 4080218932 {
		t.Fatalf("startable=%v, want 4080218932", doc.Capacity.StartableMemoryBytes)
	}
}

// E7: with no job running, status reports the available memory
// and what stays after the reserve, without a reading.
func TestStatusCheck3NoRunning(t *testing.T) {
	qdir, _ := queueDir(t)
	cfg := RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return fitMachine(16<<30, 16<<30, 8) },
		ReservePercent: 20}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Capacity struct {
			AvailableMemoryBytes *int64 `json:"available_memory_bytes"`
			StartableMemoryBytes *int64 `json:"startable_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Capacity.AvailableMemoryBytes == nil || *doc.Capacity.AvailableMemoryBytes != 16<<30 {
		t.Fatalf("available=%v, want 16 GiB", doc.Capacity.AvailableMemoryBytes)
	}
	if doc.Capacity.StartableMemoryBytes == nil || *doc.Capacity.StartableMemoryBytes != 13743895348 {
		t.Fatalf("startable=%v, want 13743895348", doc.Capacity.StartableMemoryBytes)
	}
}

// E7: when the memory cannot be read, status says so and the
// new fields are null.
func TestStatusCheck3MemoryUnreadable(t *testing.T) {
	qdir, _ := queueDir(t)
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return hostpressure.Machine{Memory: "unknown"} },
		ReservePercent: 20}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "; available memory unknown") {
		t.Fatalf("status text=%q, want available memory unknown", out.String())
	}
	out.Reset()
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Capacity struct {
			AvailableMemoryBytes *int64 `json:"available_memory_bytes"`
			StartableMemoryBytes *int64 `json:"startable_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Capacity.AvailableMemoryBytes != nil || doc.Capacity.StartableMemoryBytes != nil {
		t.Fatalf("capacity=%+v, want null check-3 fields", doc.Capacity)
	}
}

// E7: a failed process-table reading turns check 3 off in
// status: the waiter is not held back by it, the capacity
// says unknown, and the table is read once per status call.
func TestStatusCheck3ReadingFails(t *testing.T) {
	qdir, _ := queueDir(t)
	machine := fitMachine(16<<30, 12<<30, 8)
	reads := 0
	procReader := func() ([]procInfo, error) {
		reads++
		return nil, errTestProcRead
	}
	o := Options{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader:  func() hostpressure.Machine { return machine },
		ProcReader:     func() ([]procInfo, error) { return []procInfo{{PID: os.Getpid(), RSS: 1 << 30}}, nil },
		ReservePercent: 20, PressureWait: 5 * time.Minute}
	holder, err := EnqueueWith(o, PriorityNormal, "holder", "proj", EnqueueSpec{WeightMemoryBytes: 6 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, holder)
	if err != nil || !ok {
		t.Fatalf("holder TryAcquire ok=%v err=%v", ok, err)
	}
	defer func() { _ = hold.Release() }()
	time.Sleep(2 * time.Millisecond)
	waiter, err := EnqueueWith(o, PriorityNormal, "candidate", "proj", EnqueueSpec{WeightMemoryBytes: 4 << 30, WeightCores: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Remove() }()
	cfg := RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
		MachineReader: func() hostpressure.Machine { return machine },
		ProcReader:    procReader, ReservePercent: 20, PressureWait: 5 * time.Minute}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d err=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "needs 4.0 GB") || !strings.Contains(out.String(), "; available memory unknown") {
		t.Fatalf("status text=%q, want no check-3 reason and unknown capacity", out.String())
	}
	if reads != 1 {
		t.Fatalf("process-table reads = %d, want exactly 1", reads)
	}
	// The JSON still gives the available memory, which was read.
	out.Reset()
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status json code=%d err=%q", code, errBuf.String())
	}
	var doc statusDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if got := derefInt64(doc.Capacity.AvailableMemoryBytes); got != 12<<30 || doc.Capacity.StartableMemoryBytes != nil {
		t.Fatalf("available = %d, startable = %d; want 12 GiB and unknown", got, derefInt64(doc.Capacity.StartableMemoryBytes))
	}
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

// E7.1: a holder whose PID belongs to another process counts
// as zero use; the same process (identity recorded) counts
// its use.
func TestStatusCheck3StrangerPID(t *testing.T) {
	setup := func(t *testing.T, identity string, rss int64) RunConfig {
		t.Helper()
		qdir, _ := queueDir(t)
		now := time.Now().UTC()
		if err := writeHolderRecord(qdir, 0, Ticket{
			Priority: PriorityNormal, Arrival: now.Add(-2 * time.Minute), PID: os.Getpid(),
			Identity: identity, Label: "holder", Project: "proj",
			WeightMemoryBytes: 6 << 30, WeightCores: 2,
		}, now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR|os.O_CREATE|syscall.O_CLOEXEC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() })
		writeTicketFile(t, qdir, Ticket{
			Priority: PriorityNormal, Arrival: now.Add(-time.Minute), PID: os.Getpid(),
			Label: "candidate", Project: "proj",
			WeightMemoryBytes: 4 << 30, WeightCores: 2,
		})
		return RunConfig{Dir: qdir, Slots: 0, Env: platform.EnvFromOS(),
			MachineReader: func() hostpressure.Machine { return fitMachine(16<<30, 12<<30, 8) },
			ProcReader: func() ([]procInfo, error) {
				return []procInfo{{PID: os.Getpid(), PPID: 1, PGID: os.Getpid(), RSS: rss}}, nil
			},
			ReservePercent: 20, PressureWait: 5 * time.Minute}
	}
	var out, errBuf bytes.Buffer
	cfg := setup(t, "holder-start", 6<<30)
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Waiting []struct {
			BlockedBy []string `json:"blocked_by"`
		} `json:"waiting"`
		Capacity struct {
			StartableMemoryBytes *int64 `json:"startable_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Waiting) != 1 || len(doc.Waiting[0].BlockedBy) != 1 || doc.Waiting[0].BlockedBy[0] != "needs 4.0 GB and 2.0 cores; 2.8 GB and 4.4 cores are free" {
		t.Fatalf("stranger waiting=%+v, want zero-use check-3 reason", doc.Waiting)
	}
	if doc.Capacity.StartableMemoryBytes == nil || *doc.Capacity.StartableMemoryBytes != 3006477108 {
		t.Fatalf("stranger startable=%v, want 3006477108", derefInt64(doc.Capacity.StartableMemoryBytes))
	}
	// Same process: no recorded identity, the use counts and
	// the growth is zero, so the candidate starts.
	out.Reset()
	cfg = setup(t, "", 6<<30)
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Waiting) != 1 || len(doc.Waiting[0].BlockedBy) != 0 {
		t.Fatalf("same-process waiting=%+v, want no blocked_by", doc.Waiting)
	}
	if doc.Capacity.StartableMemoryBytes == nil || *doc.Capacity.StartableMemoryBytes != 9448928052 {
		t.Fatalf("same-process startable=%v, want 9448928052", doc.Capacity.StartableMemoryBytes)
	}
}

// E7.1: a holder of an older soho, with no weight fields,
// counts as the default weight and its use counts.
func TestStatusCheck3OldHolder(t *testing.T) {
	qdir, _ := queueDir(t)
	now := time.Now().UTC()
	if err := writeHolderRecord(qdir, 0, Ticket{
		Priority: PriorityNormal, Arrival: now.Add(-2 * time.Minute), PID: os.Getpid(),
		Label: "old-holder", Project: "proj",
	}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(slotLockPath(qdir, 0), os.O_RDWR|os.O_CREATE|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }()
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		MachineReader: func() hostpressure.Machine { return fitMachine(16<<30, 12<<30, 8) },
		ProcReader: func() ([]procInfo, error) {
			return []procInfo{{PID: os.Getpid(), PPID: 1, PGID: os.Getpid(), RSS: 4 << 30}}, nil
		},
		ReservePercent: 20, PressureWait: 5 * time.Minute}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status", "--json"}, cfg, &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Capacity struct {
			AvailableMemoryBytes *int64 `json:"available_memory_bytes"`
			StartableMemoryBytes *int64 `json:"startable_memory_bytes"`
		} `json:"capacity"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Capacity.AvailableMemoryBytes == nil || *doc.Capacity.AvailableMemoryBytes != 12<<30 {
		t.Fatalf("available=%v, want 12 GiB", doc.Capacity.AvailableMemoryBytes)
	}
	// Growth is zero: the use of 4 GiB is the default weight.
	if doc.Capacity.StartableMemoryBytes == nil || *doc.Capacity.StartableMemoryBytes != 9448928052 {
		t.Fatalf("startable=%v, want 9448928052", doc.Capacity.StartableMemoryBytes)
	}
}

// E7 (queue package level): malformed status invocations exit 2 with usage.
func TestStatusUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"bogus"},
		{"run"},
		{"status", "--bogus"},
		{"status", "extra"},
		{"status", "--json", "extra"},
	}
	for _, args := range cases {
		var out, errBuf bytes.Buffer
		code := Status(args, RunConfig{Dir: filepath.Join(t.TempDir(), "q")}, &out, &errBuf)
		if code != 2 {
			t.Fatalf("Status(%v)=%d, want 2 (out=%q stderr=%q)", args, code, out.String(), errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "usage: soho queue") {
			t.Fatalf("Status(%v) stderr=%q, want usage", args, errBuf.String())
		}
	}
}
