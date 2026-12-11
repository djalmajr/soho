//go:build !windows

package queue

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

type statusHolderJSON struct {
	Slot     int    `json:"slot"`
	Held     bool   `json:"held"`
	Priority string `json:"priority,omitempty"`
	Label    string `json:"label,omitempty"`
	Project  string `json:"project,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Since    string `json:"since,omitempty"`
	AgeSecs  *int64 `json:"age_seconds,omitempty"`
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

	// An existing but empty directory gains no lock files either.
	empty := filepath.Join(t.TempDir(), "empty-queue")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	var out2, err2 bytes.Buffer
	if code := Status([]string{"status"}, statusConfig(empty, 1), &out2, &err2); code != 0 {
		t.Fatalf("status empty dir code=%d stderr=%q", code, err2.String())
	}
	for _, name := range []string{"scan.lock", filepath.Join("slots", "0.lock")} {
		if _, err := os.Stat(filepath.Join(empty, name)); !os.IsNotExist(err) {
			t.Fatalf("%s created by status (err=%v)", name, err)
		}
	}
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
	for _, want := range []string{"SLOT", "STATE", "PRIORITY", "LABEL", "PROJECT", "PID", "SINCE", "held", "status-holder", "e2e", "POS", "AGE", "wait-release", "wait-normal", "release", "normal"} {
		if !strings.Contains(text, want) {
			t.Fatalf("status text=%q, want %q", text, want)
		}
	}
	if strings.Index(text, "wait-release") > strings.Index(text, "wait-normal") {
		t.Fatalf("status text=%q, release waiter must precede normal", text)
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
	qdir, o := queueDir(t)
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
	_ = o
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
