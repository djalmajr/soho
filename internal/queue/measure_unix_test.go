//go:build !windows

package queue

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

func findWeightRow(t *testing.T, qdir, label string) weightSummary {
	t.Helper()
	rows, skipped := readWeights(qdir)
	if skipped != 0 {
		t.Fatalf("readWeights skipped=%d, want 0", skipped)
	}
	for _, r := range rows {
		if r.Label == label {
			return r
		}
	}
	t.Fatalf("no record for label %q; rows=%v", label, rows)
	return weightSummary{}
}

// E1: a command that takes 200 MB in a grandchild for 5 seconds records
// what the grandchild took, and at most 200 MB more for its parent. The
// grandchild says how much that is: the race detector adds its own memory.
func TestMeasureGrandchildPeak(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	pidFile := filepath.Join(p, "holder.pid")
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "mem-job"}, append([]string{"--"}, payloadArgv("mem-parent", pidFile)...)...)
	if code := Run(args, opts, &out, &errBuf); code != 0 {
		t.Fatalf("Run = %d, want 0 (stderr=%q)", code, errBuf.String())
	}
	row := findWeightRow(t, qdir, "mem-job")
	data, err := os.ReadFile(pidFile + ".rss")
	if err != nil {
		t.Fatal(err)
	}
	used, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || used < 200<<20 {
		t.Fatalf("the grandchild took %q bytes, want at least 200 MB (err=%v)", data, err)
	}
	if row.PeakBytes < used*9/10 || row.PeakBytes > used+200<<20 {
		t.Fatalf("peak=%d bytes, want about the %d of the grandchild", row.PeakBytes, used)
	}
	if row.Runs != 1 {
		t.Fatalf("runs=%d, want 1", row.Runs)
	}
}

// E2: the record carries the processor time of the descendants. The test
// compares it with the time that the system gave to them, so the load of
// the machine does not change the answer.
func TestMeasureProcessorTime(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	cpuFile := filepath.Join(p, "cpu.ms")
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "cpu-job"}, append([]string{"--"}, payloadArgv("cpu-busy", cpuFile)...)...)
	if code := Run(args, opts, &out, &errBuf); code != 0 {
		t.Fatalf("Run = %d, want 0 (stderr=%q)", code, errBuf.String())
	}
	data, err := os.ReadFile(cpuFile)
	if err != nil {
		t.Fatal(err)
	}
	used, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	if err != nil || used <= 0 {
		t.Fatalf("processor time of the children = %q, want more than zero (err=%v)", data, err)
	}
	row := findWeightRow(t, qdir, "cpu-job")
	if row.LastWallMs < 2000 {
		t.Fatalf("last wall=%d ms, want at least 2000", row.LastWallMs)
	}
	// The command itself adds its start and its end.
	recorded := row.Cores * float64(row.LastWallMs)
	if recorded < used-20 || recorded > used+1000 {
		t.Fatalf("recorded %.0f ms of processor time, want the %.0f ms of the children and at most 1000 more", recorded, used)
	}
}

// E5: with the weights folder read-only or a link, the command runs
// with the same output and exit code as without the measure.
func TestMeasureBrokenWeightsFolderChangesNothing(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	runOnce := func() (int, string, int) {
		var out, errBuf bytes.Buffer
		args := append([]string{"run", "--label", "exit-job", "--"}, payloadArgv("exit", "3")...)
		code := Run(args, opts, &out, &errBuf)
		return code, out.String(), len(strings.Split(strings.TrimRight(errBuf.String(), "\n"), "\n"))
	}
	code1, out1, lines1 := runOnce()
	if code1 != 3 || out1 != "" || lines1 != 1 {
		t.Fatalf("first run code=%d out=%q stderr lines=%d, want 3, empty stdout, one running line", code1, out1, lines1)
	}
	if err := os.Chmod(weightsDir(qdir), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(weightsDir(qdir), 0o700) })
	code2, out2, lines2 := runOnce()
	if code2 != code1 || out2 != out1 || lines2 != lines1 {
		t.Fatalf("read-only weights run code=%d out=%q lines=%d, want identical to code=%d out=%q lines=%d", code2, out2, lines2, code1, out1, lines1)
	}

	// A weights folder that is a link writes nothing through it.
	qdir2, _ := queueDir(t)
	target := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, weightsDir(qdir2)); err != nil {
		t.Fatal(err)
	}
	opts2 := runTestConfig(qdir2)
	opts2.Cwd = p
	var out3, errBuf3 bytes.Buffer
	args := append([]string{"run", "--label", "link-job", "--"}, payloadArgv("exit", "3")...)
	if code := Run(args, opts2, &out3, &errBuf3); code != 3 {
		t.Fatalf("link weights run code=%d, want 3 (stderr=%q)", code, errBuf3.String())
	}
	entries, err := os.ReadDir(target)
	if err != nil || len(entries) != 0 {
		t.Fatalf("entries=%v err=%v, want nothing through the link", entries, err)
	}
}

// A nested call that runs directly is not measured.
func TestMeasureNestedNotMeasured(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--label", "outer", "--"}, payloadArgv("nested-outer", qdir, "1")...)
	code := Run(args, opts, &out, &errBuf)
	if code != 5 {
		t.Fatalf("nested outer code=%d, want 5 (stderr=%q)", code, errBuf.String())
	}
	rows, _ := readWeights(qdir)
	if len(rows) != 1 || rows[0].Label != "outer" {
		t.Fatalf("rows=%v, want only the outer run measured", rows)
	}
}

// E5.1: --stop past the maximum still records the run with the
// final outcome (124), and the measure ends with the command.
func TestMeasureStopPastMaxHoldWritesRecord(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	pidFile := filepath.Join(p, "stop.pid")
	var out, errBuf syncBuffer
	args := append([]string{"run", "--label", "stop-job", "--max-hold", "1s", "--stop", "--"}, payloadArgv("sleep", pidFile)...)
	if code := Run(args, opts, &out, &errBuf); code != 124 {
		t.Fatalf("Run --stop past max hold = %d, want 124 (stderr=%q)", code, errBuf.String())
	}
	row := findWeightRow(t, qdir, "stop-job")
	if row.Runs != 1 {
		t.Fatalf("runs=%d, want the stopped run recorded", row.Runs)
	}
	rows, _ := readWeights(qdir)
	if len(rows) != 1 {
		t.Fatalf("rows=%v, want one record", rows)
	}
}

// E2 (amendment): a record locked by another process does not hold
// the slot: the first run returns, and a waiter starts, while the
// record still waits for its lock.
func TestMeasureRecordLockDoesNotHoldSlot(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	if err := os.MkdirAll(weightsDir(qdir), 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(weightsDir(qdir), weightRecordName(resolveRepoPath(p), "first")+".lock")
	unlock, err := core.TryLockPath(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	oldWait := weightLockWait
	weightLockWait = 30 * time.Second
	t.Cleanup(func() { weightLockWait = oldWait })

	ended := filepath.Join(p, "first.end")
	firstDone := make(chan int, 1)
	go func() {
		var out, errBuf bytes.Buffer
		firstDone <- Run(append([]string{"run", "--label", "first", "--"}, payloadArgv("record-sleep", filepath.Join(p, "first.start"), ended, "0")...), opts, &out, &errBuf)
	}()
	waitFile(t, ended)
	// A waiter starts while the first record still waits for its
	// lock: the slot is free before the record is written.
	secondDone := make(chan int, 1)
	go func() {
		var out, errBuf bytes.Buffer
		secondDone <- Run(append([]string{"run", "--label", "second", "--"}, payloadArgv("exit", "0")...), opts, &out, &errBuf)
	}()
	select {
	case code := <-secondDone:
		if code != 0 {
			t.Fatalf("second run code=%d, want 0", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("waiter did not start while the first record waited for the lock: the slot is held by the record")
	}
	select {
	case code := <-firstDone:
		t.Fatalf("first run ended with %d while its record was locked: the test proved nothing", code)
	default:
	}
	unlock()
	select {
	case code := <-firstDone:
		if code != 0 {
			t.Fatalf("first run code=%d, want 0", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("first run did not finish after the waiter started")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		rows, _ := readWeights(qdir)
		for _, r := range rows {
			if r.Label == "first" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("record for first run never appeared after the lock was released: rows=%v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stuckSampler makes the next run read a process table that hangs until
// the returned function is called, and runs onStop as the stop begins.
func stuckSampler(t *testing.T, onStop func()) (release func()) {
	t.Helper()
	hang := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(hang) }) }
	oldStopWait := sampleStopWait
	sampleStopWait = 2 * time.Second
	procReaderForTest = func() procReader {
		return func() ([]procInfo, error) {
			<-hang
			return nil, nil
		}
	}
	beforeSamplerStopForTest = onStop
	t.Cleanup(func() {
		release()
		procReaderForTest = nil
		beforeSamplerStopForTest = nil
		sampleStopWait = oldStopWait
	})
	return release
}

// E3 (amendment): no signal is sent after the end of the command is
// known. A SIGTERM that comes while the sampler stops does not reach a
// grandchild that is still in the group.
func TestMeasureNoSignalAfterEnd(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var release func()
	release = stuckSampler(t, func() {
		if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
			t.Errorf("signal self: %v", err)
		}
		time.AfterFunc(300*time.Millisecond, func() { release() })
	})
	pidFile := filepath.Join(p, "trap.pid")
	termFile := filepath.Join(p, "trap.term")
	t.Cleanup(func() {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	var out, errBuf bytes.Buffer
	if code := Run(append([]string{"run", "--label", "trap-job", "--"}, payloadArgv("term-trap-parent", pidFile, termFile)...), opts, &out, &errBuf); code != 0 {
		t.Fatalf("queue run code=%d, want 0: the signal came after the end (stderr=%q)", code, errBuf.String())
	}
	// A forwarded signal takes a moment to reach the grandchild.
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(termFile); err == nil {
			t.Fatal("grandchild recorded a forwarded TERM after the command had ended")
		}
	}
}

// The slot is free before the sampler stops: a reading that hangs does not
// hold the next job back.
func TestMeasureSlotIsFreeBeforeTheSamplerStops(t *testing.T) {
	qdir, _ := queueDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = projectDir(t)
	stops, held := 0, false
	var release func()
	release = stuckSampler(t, func() {
		stops++
		held = probeSlotHeld(qdir, 0)
		release()
	})
	var out, errBuf bytes.Buffer
	if code := Run(append([]string{"run", "--label", "job", "--"}, payloadArgv("exit", "0")...), opts, &out, &errBuf); code != 0 {
		t.Fatalf("queue run code=%d, want 0 (stderr=%q)", code, errBuf.String())
	}
	if stops != 1 || held {
		t.Fatalf("stops=%d, slot held at the stop=%v, want one stop with the slot free", stops, held)
	}
}

// E7: `queue weights` in text and JSON: no record, one, and a broken
// one. It only reads.
func TestWeightsCommand(t *testing.T) {
	qdir, _ := queueDir(t)
	var out, errBuf bytes.Buffer
	if code := Run([]string{"weights"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 0 {
		t.Fatalf("weights empty code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "REPOSITORY") || !strings.Contains(out.String(), "LABEL") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("weights empty out=%q, want only the header", out.String())
	}
	if _, err := os.Stat(weightsDir(qdir)); !os.IsNotExist(err) {
		t.Fatalf("weights created the folder: err=%v", err)
	}

	long := testWeightRun()
	long.WallMs, long.CpuMs = 540_000, 0
	recordWeight(qdir, "/repo", "app: tests", long)
	recordWeight(qdir, "/repo", "app: tests", testWeightRun())
	out.Reset()
	if code := Run([]string{"weights"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 0 {
		t.Fatalf("weights one code=%d err=%q", code, errBuf.String())
	}
	for _, want := range []string{"/repo", "app: tests", "100.0 MB", "1.5", "2s", "LONGEST", "9m0s"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("weights text out=%q, want %q in it", out.String(), want)
		}
	}

	if err := os.WriteFile(filepath.Join(weightsDir(qdir), weightRecordName("/repo", "broken")), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := Run([]string{"weights"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 0 {
		t.Fatalf("weights broken code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "weights: skipped 1 unreadable record(s)") {
		t.Fatalf("weights broken out=%q, want the skipped line", out.String())
	}

	out.Reset()
	if code := Run([]string{"weights", "--json"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 0 {
		t.Fatalf("weights --json code=%d err=%q", code, errBuf.String())
	}
	var doc struct {
		Schema  int `json:"schema"`
		Weights []struct {
			Label       string  `json:"label"`
			PeakBytes   int64   `json:"peak_bytes"`
			WeightCores float64 `json:"weight_cores"`
		} `json:"weights"`
		Skipped int `json:"skipped"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("weights --json is not JSON: %v (%q)", err, out.String())
	}
	if doc.Schema != 1 || doc.Skipped != 1 || len(doc.Weights) != 1 || doc.Weights[0].Label != "app: tests" || doc.Weights[0].PeakBytes != 100<<20 || doc.Weights[0].WeightCores != 2.25 {
		t.Fatalf("weights --json doc=%+v, want schema 1, skipped 1, one row with peak 100 MiB and weight 2.25 cores", doc)
	}

	if code := Run([]string{"weights", "--bogus"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 2 {
		t.Fatalf("weights --bogus code=%d, want 2", code)
	}
}

// E7: text from a record goes to the terminal cleaned: a label or
// repository carrying control characters never prints as it is.
func TestWeightsTextSanitizesRecordText(t *testing.T) {
	qdir, _ := queueDir(t)
	recordWeight(qdir, "/repo\nwith\tcontrols", "bad\nlabel", testWeightRun())
	var out, errBuf bytes.Buffer
	if code := Run([]string{"weights"}, RunConfig{Dir: qdir}, &out, &errBuf); code != 0 {
		t.Fatalf("weights code=%d err=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "/repo\n") || strings.Contains(out.String(), "bad\nlabel") {
		t.Fatalf("weights text printed record text as-is: %q", out.String())
	}
	if strings.Count(out.String(), "\n") != 2 {
		t.Fatalf("weights text lines=%d, want header plus one row: %q", strings.Count(out.String(), "\n"), out.String())
	}
}
