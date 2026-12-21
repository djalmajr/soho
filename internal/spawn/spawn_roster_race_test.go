package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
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
	if count := strings.Count(result.stderr, "stale roster row for 'worker' is already gone"); count != 1 {
		t.Fatalf("gone-row warning count=%d, want one; stderr=%q", count, result.stderr)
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
