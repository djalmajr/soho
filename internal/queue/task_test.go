//go:build !windows

package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// E1/E4: a ticket carries task and test, the holder record carries
// them too, and status shows both in JSON and text.
func TestQueueTaskTicketHolderAndStatus(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	tk, err := EnqueueWith(o, PriorityNormal, "tasked", "proj", EnqueueSpec{Task: 12, Test: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(tk.filePath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"task":12`) || !strings.Contains(string(raw), `"test":true`) {
		t.Fatalf("ticket raw=%s, want task 12 and test true", raw)
	}
	snap, err := Read(o)
	if err != nil || len(snap.Waiting) != 1 || snap.Waiting[0].Task != 12 || !snap.Waiting[0].Test {
		t.Fatalf("waiting snap=%+v err=%v, want task 12 test true", snap, err)
	}
	var out, errBuf bytes.Buffer
	if code := Status([]string{"status", "--json"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status --json code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"task":12`) || !strings.Contains(out.String(), `"test":true`) {
		t.Fatalf("status json=%s, want task and test in waiting", out.String())
	}
	if code := Status([]string{"status"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("status text code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "TASK") || !strings.Contains(out.String(), "12 (test)") {
		t.Fatalf("status text=%s, want TASK column with 12 (test)", out.String())
	}
	hold, err := Acquire(context.Background(), o, tk, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()
	if hold.Ticket.Task != 12 || !hold.Ticket.Test {
		t.Fatalf("hold ticket=%+v, want task 12 test true", hold.Ticket)
	}
	out.Reset()
	errBuf.Reset()
	if code := Status([]string{"status", "--json"}, statusConfig(qdir, 1), &out, &errBuf); code != 0 {
		t.Fatalf("holder status --json code=%d stderr=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"task":12`) || !strings.Contains(out.String(), `"test":true`) {
		t.Fatalf("holder status json=%s, want task and test in holders", out.String())
	}
	// A ticket with only the task shows the bare number; only the
	// test mark shows `test`; neither shows `-`.
	if got := taskCell(Ticket{Task: 12}); got != "12" {
		t.Fatalf("taskCell task only=%q, want 12", got)
	}
	if got := taskCell(Ticket{Test: true}); got != "test" {
		t.Fatalf("taskCell test only=%q, want test", got)
	}
	if got := taskCell(Ticket{}); got != "-" {
		t.Fatalf("taskCell none=%q, want -", got)
	}
}

// E5: hostile task/test values in a foreign record count as absent,
// and the record still reads.
func TestQueueTaskHostileFields(t *testing.T) {
	for _, raw := range []string{
		`{"priority":2,"arrival_ns":1,"pid":7,"task":"x"}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"task":-1}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"task":1.5}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"task":1e99}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"task":0}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"task":12.0}`,
	} {
		var rec ticketJSON
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := rec.toTicket("x", ""); got.Task != 0 {
			t.Fatalf("%s decoded task=%d, want absent", raw, got.Task)
		}
	}
	for _, raw := range []string{
		`{"priority":2,"arrival_ns":1,"pid":7,"test":"yes"}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"test":1}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"test":false}`,
		`{"priority":2,"arrival_ns":1,"pid":7,"test":null}`,
	} {
		var rec ticketJSON
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if got := rec.toTicket("x", ""); got.Test {
			t.Fatalf("%s decoded test=true, want absent", raw)
		}
	}
	var good ticketJSON
	if err := json.Unmarshal([]byte(`{"priority":2,"arrival_ns":1,"pid":7,"task":12,"test":true}`), &good); err != nil {
		t.Fatal(err)
	}
	if got := good.toTicket("x", ""); got.Task != 12 || !got.Test {
		t.Fatalf("good decode=%+v, want task 12 test true", got)
	}
	// A hostile record written to the waiting folder still reads.
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	if err := os.MkdirAll(waitingDir(qdir), 0o700); err != nil {
		t.Fatal(err)
	}
	arrival := time.Now().UTC()
	if err := os.WriteFile(filepath.Join(waitingDir(qdir), ticketName(PriorityNormal, arrival, os.Getpid())), []byte(`{"priority":2,"arrival_ns":`+strconv.FormatInt(arrival.UnixNano(), 10)+`,"pid":`+strconv.Itoa(os.Getpid())+`,"label":"hostile","task":"x","test":"yes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil || len(snap.Waiting) != 1 || snap.Waiting[0].Label != "hostile" || snap.Waiting[0].Task != 0 || snap.Waiting[0].Test {
		t.Fatalf("hostile waiting snap=%+v err=%v, want one hostile ticket without task/test", snap, err)
	}
	// An older ticket without the fields reads with no task, no test.
	writeTicketFile(t, qdir, Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC(), PID: os.Getpid(), Label: "old"})
	snap, err = Read(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range snap.Waiting {
		if w.Label == "old" && (w.Task != 0 || w.Test) {
			t.Fatalf("old ticket=%+v, want no task and no test", w)
		}
	}
	// Encoding omits absent fields.
	data, err := json.Marshal(ticketFromTicket(Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC(), PID: 7, Label: "plain"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"task"`) || strings.Contains(string(data), `"test"`) {
		t.Fatalf("plain encoding=%s, want task and test absent", data)
	}
}

// E6: a decoder with only today's ticket fields reads a record of
// this version, and the new decoder reads an older record.
func TestQueueTaskOldDecoderReadsNewRecord(t *testing.T) {
	type oldTicketJSON struct {
		Priority          Priority        `json:"priority"`
		ArrivalNS         int64           `json:"arrival_ns"`
		PID               int             `json:"pid"`
		Identity          string          `json:"identity"`
		Label             string          `json:"label"`
		Project           string          `json:"project"`
		Locks             []string        `json:"locks,omitempty"`
		Alone             bool            `json:"alone,omitempty"`
		Parallel          bool            `json:"parallel,omitempty"`
		Repo              string          `json:"repo,omitempty"`
		Worktree          string          `json:"worktree,omitempty"`
		MemoryBytes       int64           `json:"memory_bytes,omitempty"`
		Cores             float64         `json:"cores,omitempty"`
		WeightMemoryBytes int64           `json:"weight_memory_bytes,omitempty"`
		WeightCores       float64         `json:"weight_cores,omitempty"`
		WeightMemoryGuess bool            `json:"weight_memory_guess,omitempty"`
		WeightCoresGuess  bool            `json:"weight_cores_guess,omitempty"`
		Short             json.RawMessage `json:"short,omitempty"`
		UsualWallMs       json.RawMessage `json:"usual_wall_ms,omitempty"`
	}
	data, err := json.Marshal(ticketFromTicket(Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC(), PID: 7, Label: "new", Task: 12, Test: true}))
	if err != nil {
		t.Fatal(err)
	}
	var old oldTicketJSON
	if err := json.Unmarshal(data, &old); err != nil || old.Label != "new" || old.PID != 7 {
		t.Fatalf("old decoder=%+v err=%v, want today's fields", old, err)
	}
	var older ticketJSON
	if err := json.Unmarshal([]byte(`{"priority":2,"arrival_ns":1,"pid":7,"label":"old"}`), &older); err != nil {
		t.Fatal(err)
	}
	if got := older.toTicket("x", ""); got.Task != 0 || got.Test {
		t.Fatalf("older record decode=%+v, want no task and no test", got)
	}
}

// E4: --test, --once and this soho's once/validate mark the ticket;
// other commands do not.
func TestQueueTaskTestMark(t *testing.T) {
	program := "/bin/soho-test-bin"
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"run", "--test", "--", "go", "test", "./..."}, true},
		{[]string{"run", "--test", "--", "true"}, true},
		{[]string{"run", "--once", "--", "go", "test", "./..."}, true},
		{[]string{"run", "--", "soho", "once", "--", "x"}, true},
		{[]string{"run", "--", "soho", "validate"}, true},
		{[]string{"run", "--", "soho.exe", "validate"}, true},
		{[]string{"run", "--", program, "validate"}, true},
		{[]string{"run", "--", program, "once", "--", "x"}, true},
		{[]string{"run", "--", "go", "test", "./..."}, false},
		{[]string{"run", "--", "soho", "run", "worker", "brief.md"}, false},
		{[]string{"run", "--", "soho", "validate-extra"}, false},
		{[]string{"run", "--", "other", "once"}, false},
		{[]string{"run", "--", "soho"}, false},
		{[]string{"run", "--", program, "test"}, false},
	}
	opts := RunConfig{OnceProgram: func() (string, error) { return program, nil }}
	for _, tc := range cases {
		req, problem := parseRunArgs(tc.args)
		if problem != "" {
			t.Fatalf("%v: parse problem %q", tc.args, problem)
		}
		if got := testMark(req, opts); got != tc.want {
			t.Fatalf("%v testMark=%v, want %v", tc.args, got, tc.want)
		}
	}
	// Without OnceProgram the running-program path is not guessed.
	req, _ := parseRunArgs([]string{"run", "--", program, "validate"})
	if testMark(req, RunConfig{}) {
		t.Fatalf("program path without OnceProgram marked, want unmarked")
	}
	if _, problem := parseRunArgs([]string{"run", "--bogus", "--", "true"}); problem == "" {
		t.Fatal("unknown flag accepted")
	}
}

// RunConfig.Task is called once, at entry, and lands on the ticket;
// a nil Task records no task.
func TestQueueTaskRunCallsTaskOnce(t *testing.T) {
	qdir, _ := queueDir(t)
	calls := 0
	opts := RunConfig{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(), Task: func() int64 { calls++; return 12 }}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--test", "--", "true"}, opts, &out, &errBuf); code != 0 {
		t.Fatalf("Run code=%d stderr=%q", code, errBuf.String())
	}
	if calls != 1 {
		t.Fatalf("Task called %d times, want once", calls)
	}
	// The ticket was consumed by the grant; a nil-Task run still runs.
	opts.Task = nil
	if code := Run([]string{"run", "--", "true"}, opts, &out, &errBuf); code != 0 {
		t.Fatalf("nil Task Run code=%d stderr=%q", code, errBuf.String())
	}
	// A usage error never enters the line, so Task is not called.
	opts.Task = func() int64 { calls++; return 12 }
	if code := Run([]string{"run", "--bogus", "--", "true"}, opts, &out, &errBuf); code != 2 || calls != 1 {
		t.Fatalf("usage Run code=%d calls=%d, want 2 and no call", code, calls)
	}
	var _ = errors.Is
}
