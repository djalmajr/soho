package spawn

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	raceOldRow   = "worker\tp-worker\tgrok\timplementer\txai\t1\t/tmp/work\told\tmodel\tfull\timplementer\tbuild"
	raceOtherRow = "R1\tp-R1\tgrok\treviewer\txai\t1\t/tmp/work\told\tmodel\tfull\treviewer\tbuild"
)

type spawnRaceResult struct {
	code   int
	stdout string
	stderr string
}

func runSpawnRace(f spawnFixture, args []string) <-chan spawnRaceResult {
	done := make(chan spawnRaceResult, 1)
	go func() {
		var result spawnRaceResult
		func() {
			oldOut, oldErr := platform.Stdout, platform.Stderr
			var out, errOut strings.Builder
			platform.Stdout, platform.Stderr = &out, &errOut
			defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
			code := 0
			func() {
				defer func() {
					if value := recover(); value != nil {
						if exit, ok := value.(*platform.ExitError); ok {
							code = exit.Code
							if exit.Msg != "" {
								_, _ = errOut.WriteString("soho: " + exit.Msg + "\n")
							}
							return
						}
						panic(value)
					}
				}()
				CmdSpawn(args, f.ctx, f.env, f.cwd)
			}()
			result = spawnRaceResult{code: code, stdout: out.String(), stderr: errOut.String()}
		}()
		done <- result
	}()
	return done
}

func waitSpawnRaceCall(t *testing.T, f spawnFixture, argv ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		if err == nil {
			for _, call := range calls {
				if strings.Join(call.Argv, "\x00") == strings.Join(argv, "\x00") {
					return
				}
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake call %q did not arrive", argv)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func changedRaceRow() string {
	return strings.Replace(raceOldRow, "\told\t", "\tnew-start\t", 1)
}

func runSpawnStaleRowRace(t *testing.T, mode string) (spawnRaceResult, string) {
	t.Helper()
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	sd := filepath.Join(f.state, "ws")
	f.roster(t, raceOldRow, raceOtherRow)
	gate := filepath.Join(t.TempDir(), "read-gate")
	rules := []fakecli.Rule{{
		Argv:     []string{"agent", "read", "new-worker", "--source", "visible", "--lines", "40"},
		WaitFile: gate,
		Stdout:   "working\n",
	}}
	rules = append(rules, freshSpawnRules()...)
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, fakeDir, "grok", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(f.env.List(), fakeDir))
	f.env = env
	f.env["HERDR_ENV"] = "1"
	f.env["SOHO_REGRID"] = "off"
	f.bin = fakeDir

	done := runSpawnRace(f, []string{"worker", "--name", "new-worker", "--kind", "grok", "--pane", "p-worker", "--fresh"})
	waitSpawnRaceCall(t, f, "agent", "read", "new-worker", "--source", "visible", "--lines", "40")
	lockStarted := make(chan struct{})
	lockDone := make(chan struct{})
	releaseLock := make(chan struct{})
	go func() {
		core.WithRosterLock(sd, func() {
			close(lockStarted)
			<-releaseLock
		})
		close(lockDone)
	}()
	<-lockStarted
	defer func() {
		select {
		case <-releaseLock:
		default:
			close(releaseLock)
		}
	}()
	if err := os.WriteFile(gate, []byte("read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Let spawn pass the read and reach its stale-row removal while the lock
	// is held, then change or remove the selected row before that removal.
	time.Sleep(100 * time.Millisecond)
	rosterPath := filepath.Join(sd, "agents.tsv")
	raw, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := string(raw)
	switch mode {
	case "changed":
		updated = strings.Replace(updated, raceOldRow, changedRaceRow(), 1)
	case "gone":
		updated = strings.Replace(updated, raceOldRow+"\n", "", 1)
	case "unchanged":
	default:
		t.Fatalf("unknown race mode %q", mode)
	}
	if err := os.WriteFile(rosterPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	close(releaseLock)
	<-lockDone
	var result spawnRaceResult
	select {
	case result = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("spawn did not finish")
	}
	if result.code != 0 {
		t.Fatalf("spawn exit=%d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}
	return result, core.RosterLine(sd, "worker")
}

func TestSpawnStaleRowsRetireEveryDuplicate(t *testing.T) {
	sd := t.TempDir()
	first := raceOldRow
	second := strings.Replace(first, "p-worker", "p-other", 1)
	second = strings.Replace(second, "\told\t", "\told-2\t", 1)
	third := strings.Replace(first, "\told\t", "\told-3\t", 1)
	roster := "# name\tpane\n" + first + "\n" + first + "\n" + second + "\n" + third + "\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	selected := staleRosterLines(sd, "worker", "")
	if len(selected) != 3 {
		t.Fatalf("stale selector returned %d rows (%q), want each distinct row once", len(selected), selected)
	}
	env := platform.Env{"SOHO_DIR": filepath.Dir(sd), "HERDR_WORKSPACE_ID": filepath.Base(sd)}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	oldErr := platform.Stderr
	var warnings bytes.Buffer
	platform.Stderr = &warnings
	defer func() { platform.Stderr = oldErr }()
	for _, stale := range selected {
		removeStaleRosterRow(sd, stale, ctx, env)
	}
	if strings.Contains(warnings.String(), "roster is corrupt") {
		t.Fatalf("duplicate selection produced a false corruption warning: %q", warnings.String())
	}
	if rows := core.RosterRows(sd); len(rows) != 0 {
		t.Fatalf("stale rows survived exact removal: %q", rows)
	}
}

func runConcurrentSpawn(f spawnFixture, args []string) <-chan int {
	done := make(chan int, 1)
	go func() {
		code := 0
		func() {
			defer func() {
				if value := recover(); value != nil {
					if exit, ok := value.(*platform.ExitError); ok {
						code = exit.Code
					} else {
						code = -1
					}
				}
			}()
			CmdSpawn(args, f.ctx, f.env, f.cwd)
		}()
		done <- code
	}()
	return done
}

func TestSpawnConcurrentFreshSpawnsRetireDuplicates(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	sd := filepath.Join(f.state, "ws")
	f.roster(t, raceOldRow, raceOtherRow)
	gate := filepath.Join(t.TempDir(), "read-gate")
	rules := []fakecli.Rule{{
		Argv:     []string{"agent", "read", "new-worker", "--source", "visible", "--lines", "40"},
		WaitFile: gate,
		Stdout:   "working\n",
	}}
	rules = append(rules, freshSpawnRules()...)
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, fakeDir, "grok", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(f.env.List(), fakeDir))
	f.env = env
	f.env["HERDR_ENV"] = "1"
	f.env["SOHO_REGRID"] = "off"
	f.bin = fakeDir
	args := []string{"worker", "--name", "new-worker", "--kind", "grok", "--pane", "p-worker", "--fresh"}
	lockStarted := make(chan struct{})
	releaseLock := make(chan struct{})
	lockDone := make(chan struct{})
	go func() {
		core.WithRosterLock(sd, func() {
			close(lockStarted)
			<-releaseLock
		})
		close(lockDone)
	}()
	<-lockStarted
	hookCalled := make(chan struct{}, 2)
	oldHook := staleRosterLinesHook
	staleRosterLinesHook = func() { hookCalled <- struct{}{} }
	t.Cleanup(func() { staleRosterLinesHook = oldHook })
	first := runConcurrentSpawn(f, args)
	second := runConcurrentSpawn(f, args)
	if err := os.WriteFile(gate, []byte("read\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-hookCalled:
		case <-time.After(10 * time.Second):
			t.Fatal("both concurrent spawns did not reach stale selection")
		}
	}
	close(releaseLock)
	<-lockDone
	for _, done := range []<-chan int{first, second} {
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("concurrent spawn exit=%d", code)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("concurrent spawn did not finish")
		}
	}
	staleRosterLinesHook = nil
	initial := 0
	for _, row := range core.RosterRows(sd) {
		if strings.HasPrefix(row, "new-worker\t") {
			initial++
		}
	}
	if initial < 2 {
		t.Fatalf("concurrent probe did not create duplicate rows: %q", core.RosterRows(sd))
	}
	code, out, errOut, _ := runCmdSpawn(t, f, args)
	if code != 0 {
		t.Fatalf("third spawn exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	count := 0
	for _, row := range core.RosterRows(sd) {
		if strings.HasPrefix(row, "new-worker\t") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("third spawn left %d new-worker rows, want one: %q", count, core.RosterRows(sd))
	}
}

func TestSpawnStaleRowChangedDuringRemoval(t *testing.T) {
	result, row := runSpawnStaleRowRace(t, "changed")
	if row != changedRaceRow() {
		t.Fatalf("changed live row was not preserved: got %q want %q; stderr=%q", row, changedRaceRow(), result.stderr)
	}
	if count := strings.Count(result.stderr, "stale roster row for 'worker' changed"); count != 1 {
		t.Fatalf("changed-row warning count=%d, want one; stderr=%q", count, result.stderr)
	}
}

func TestSpawnStaleRowGoneDuringRemoval(t *testing.T) {
	result, row := runSpawnStaleRowRace(t, "gone")
	if row != "" {
		t.Fatalf("gone row was recreated: %q", row)
	}
	// The row is gone, which is what the removal wanted: no warning, and no
	// claim that this spawn replaced it.
	if strings.Contains(result.stderr, "stale roster row for 'worker'") || strings.Contains(result.stderr, "replaced the stale roster line") {
		t.Fatalf("a gone row must stay silent; stderr=%q", result.stderr)
	}
}

func TestSpawnStaleRowUnchangedControl(t *testing.T) {
	result, row := runSpawnStaleRowRace(t, "unchanged")
	if row != "" {
		t.Fatalf("unchanged stale row was not removed: %q", row)
	}
	if count := strings.Count(result.stderr, "replaced the stale roster line of 'worker'"); count != 1 {
		t.Fatalf("replacement warning count=%d, want one; stderr=%q", count, result.stderr)
	}
}

type piRaceTransport struct {
	fakeUncertainTransport
	sd          string
	changedRow  string
	removeRow   bool
	changedOnce bool
}

func (f *piRaceTransport) Read(ctx context.Context, target transport.Target, read transport.Read, call transport.Call) transport.Reply[string] {
	if !f.changedOnce {
		f.changedOnce = true
		path := filepath.Join(f.sd, "agents.tsv")
		raw, err := os.ReadFile(path)
		if err != nil {
			panic(err)
		}
		updated := string(raw)
		if f.removeRow {
			updated = strings.Replace(updated, raceOldRow+"\n", "", 1)
		} else {
			updated = strings.Replace(updated, raceOldRow, f.changedRow, 1)
		}
		if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
			panic(err)
		}
	}
	return transport.Reply[string]{}
}

func runPiReadyRace(t *testing.T, mode string) (string, string, *platform.ExitError) {
	t.Helper()
	sd := t.TempDir()
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\n"+raceOldRow+"\n"+raceOtherRow+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := &spawnOptions{name: "worker", pane: "p-worker"}
	env := platform.Env{"SOHO_PI_READY_TIMEOUT_MS": "1", "HERDR_WORKSPACE_ID": "ws", "SOHO_DIR": sd}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	changedRow := changedRaceRow()
	if mode == "unchanged" {
		changedRow = raceOldRow
	}
	rt := &piRaceTransport{sd: sd, changedRow: changedRow, removeRow: mode == "gone"}
	oldErr := platform.Stderr
	var errOut bytes.Buffer
	platform.Stderr = &errOut
	var exit *platform.ExitError
	func() {
		defer func() {
			if value := recover(); value != nil {
				e, ok := value.(*platform.ExitError)
				if !ok {
					panic(value)
				}
				exit = e
			}
		}()
		proofPiReadyStartup(transport.Services{Runtime: rt}, o, sd, ctx, env)
	}()
	platform.Stderr = oldErr
	if exit == nil || exit.Code != 7 || exit.Msg != "spawn: pi worker 'worker' showed no ready footer within 1 ms; the model or provider may not be answering; check models.json and the provider" {
		t.Fatalf("exit=%+v, want the unchanged exit-7 refusal", exit)
	}
	return core.RosterLine(sd, "worker"), errOut.String(), exit
}

func TestPiReadyChangedRowDuringProof(t *testing.T) {
	row, errOut, _ := runPiReadyRace(t, "changed")
	if row != changedRaceRow() {
		t.Fatalf("pi readiness removed the changed row: got %q want %q; stderr=%q", row, changedRaceRow(), errOut)
	}
	if count := strings.Count(errOut, "leaving it in place"); count != 1 {
		t.Fatalf("changed-row warning count=%d, want one; stderr=%q", count, errOut)
	}
}

func TestPiReadyGoneRowDuringProof(t *testing.T) {
	row, errOut, _ := runPiReadyRace(t, "gone")
	if row != "" {
		t.Fatalf("gone row was recreated: %q", row)
	}
	if strings.Contains(errOut, "leaving it in place") {
		t.Fatalf("a gone row must stay silent; stderr=%q", errOut)
	}
}

func TestPiReadyUnchangedRowControl(t *testing.T) {
	row, errOut, _ := runPiReadyRace(t, "unchanged")
	if row != "" {
		t.Fatalf("unchanged pi row was not retired: %q", row)
	}
	if strings.Contains(errOut, "leaving it in place") {
		t.Fatalf("unchanged row produced a changed/gone warning: %q", errOut)
	}
}

func TestPiReadyRetiresEveryDuplicate(t *testing.T) {
	sd := t.TempDir()
	row := raceOldRow
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\n"+row+"\n"+row+"\n"+raceOtherRow+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := spawnOptions{name: "worker", pane: "p-worker"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{"SOHO_DIR": sd, "HERDR_WORKSPACE_ID": "ws"}
	oldErr := platform.Stderr
	var warnings bytes.Buffer
	platform.Stderr = &warnings
	defer func() { platform.Stderr = oldErr }()
	removePiReadyRosterRow(sd, o, strings.Split(row, "\t"), ctx, env)
	rows := core.RosterRows(sd)
	if len(rows) != 1 || rows[0] != raceOtherRow {
		t.Fatalf("duplicate readiness rows survived: %q", rows)
	}
}

func TestJailRosterRetiresEveryDuplicate(t *testing.T) {
	sd := t.TempDir()
	row := raceOldRow
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\n"+row+"\n"+row+"\n"+raceOtherRow+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := spawnOptions{name: "worker", pane: "p-worker"}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{"SOHO_DIR": sd, "HERDR_WORKSPACE_ID": "ws"}
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		removeJailRosterRow(sd, o, strings.Split(row, "\t"), ctx, env)
	}()
	if recovered != nil {
		t.Fatalf("jail duplicate removal refused: %v", recovered)
	}
	rows := core.RosterRows(sd)
	if len(rows) != 1 || rows[0] != raceOtherRow {
		t.Fatalf("duplicate jail rows survived: %q", rows)
	}
}
