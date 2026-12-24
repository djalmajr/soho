package spawn

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-955: agy's folder question and its "Signing in..." frame at the start of
// a worker. Every case runs CmdSpawn over a fake transport that plays a
// sequence of screens, and counts the keys that reached a terminal.

const (
	agySigningScreen = "Welcome to the Antigravity CLI. You are currently not signed in. Signing in...\n"
	agyBlockedRecord = `{"address":"t7","state":"live","reported":true,"status":{"state":"blocked","msg":"prompt"}}`
	agyIdleRecord    = `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"agy"}}`
	agyGoneRecord    = `{"address":"t7","state":"finished"}`
)

// agyReadyScreen is agy 1.6.4 at its composer, recorded on native Core. It is
// read when a test asks: this binary also runs as the fake CLIs, in folders
// where the file is not there.
func agyReadyScreen() string { return agyRecorded("agy-1.6.4-ready-model.txt") }

func agyRecorded(name string) string {
	body, err := os.ReadFile(filepath.Join("..", "startup", "testdata", name))
	if err != nil {
		panic(err)
	}
	return string(body)
}

// shortAgyWindow makes the stable-screen window short. A test never depends on
// a reading that must fall inside it: a slow machine only reads less often.
func shortAgyWindow(t *testing.T) {
	t.Helper()
	old := firstRunReadWindow
	firstRunReadWindow = 150 * time.Millisecond
	t.Cleanup(func() { firstRunReadWindow = old })
}

// agyTrustOn is the recorded block with folder in the place of its path.
func agyTrustOn(t *testing.T, folder string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "startup", "testdata", "agy-folder-trust.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(body), "/work/project", folder, 1)
}

type agyRun struct {
	code        int
	out, stderr string
	calls       []fakecli.Call
	roster      []string
	elapsed     time.Duration
}

func (r agyRun) entersTo(terminal string) (n int) {
	for _, call := range r.calls {
		if slices.Contains(call.Argv, "keys") || slices.Contains(call.Argv, "send-keys") {
			if slices.Contains(call.Argv, terminal) && (slices.Contains(call.Argv, "enter") || slices.Contains(call.Argv, "Enter")) {
				n++
			}
		}
	}
	return n
}

// inputs counts every call that can put something in a terminal.
func (r agyRun) inputs() (n int) {
	for _, call := range r.calls {
		for _, word := range []string{"keys", "send", "send-keys", "send-text", "prompt"} {
			if slices.Contains(call.Argv, word) {
				n++
				break
			}
		}
	}
	return n
}

// reads counts the screen readings on native Core.
func (r agyRun) reads() (n int) {
	for _, call := range r.calls {
		if call.Argv[0] == "read" {
			n++
		}
	}
	return n
}

// startTimeout is the --timeout that "herdr agent start" got.
func (r agyRun) startTimeout(t *testing.T) int {
	t.Helper()
	for _, call := range r.calls {
		if len(call.Argv) > 1 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			if at := slices.Index(call.Argv, "--timeout"); at >= 0 {
				if ms, err := strconv.Atoi(call.Argv[at+1]); err == nil {
					return ms
				}
			}
		}
	}
	t.Fatalf("no agent start with a timeout: %+v", r.calls)
	return 0
}

// agyHcFixture is a native Core session whose worker folder is a repository.
type agyHcFixture struct {
	cwd, bin, state string
	env             platform.Env
	ctx             *core.Config
}

func newAgyHcFixture(t *testing.T) agyHcFixture {
	t.Helper()
	shortAgyWindow(t)
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "agy")
	agyRepo(t, cwd, bin)
	return agyHcFixture{cwd: cwd, bin: bin, state: state, env: env, ctx: ctx}
}

func agyRepo(t *testing.T, cwd, bin string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git missing: real repository fixture unavailable")
	}
	trustGit(t, cwd, "init", "-q")
	if err := os.Symlink(git, filepath.Join(bin, filepath.Base(git))); err != nil {
		t.Skipf("git fixture symlink unavailable: %v", err)
	}
}

// agySequence answers the n-th run of argv with the n-th output and every
// later run with the last one. "!" is a failed call.
func agySequence(argv []string, outputs ...string) (rules []fakecli.Rule) {
	for i, output := range outputs {
		rule := fakecli.Rule{Argv: argv, Stdout: output}
		if output == "!" {
			rule = fakecli.Rule{Argv: argv, Code: 1}
		}
		if i < len(outputs)-1 {
			rule.Call = i + 1
		}
		rules = append(rules, rule)
	}
	return rules
}

func hcScreens(screens ...string) []string {
	out := make([]string, len(screens))
	for i, screen := range screens {
		if out[i] = screen; screen != "!" {
			body, _ := json.Marshal(map[string]string{"text": screen})
			out[i] = string(body)
		}
	}
	return out
}

func (f agyHcFixture) spawn(t *testing.T, screens, records []string, args ...string) agyRun {
	t.Helper()
	f.install(t, screens, records)
	return f.run(t, args...)
}

// install plays screens and records on t7, the terminal that a start opens and
// that a seeded "reviewer" sits on. extra comes first.
func (f agyHcFixture) install(t *testing.T, screens, records []string, extra ...fakecli.Rule) {
	t.Helper()
	if len(records) == 0 {
		records = []string{managedCoreRecord("t7", "reviewer", "agy", "idle")}
	}
	rules := append(extra, hcFixtureRules()...)
	rules = append(rules, agySequence([]string{"read", "t7", "--lines", "0", "--json"}, hcScreens(screens...)...)...)
	rules = append(rules, agySequence([]string{"get", "t7", "--json"}, records...)...)
	rules = append(rules, agySequence([]string{"get", "reviewer", "--json"}, records[len(records)-1])...)
	rules = append(rules, fakecli.Rule{Argv: []string{"keys", "t7", "enter", "--json"}, Stdout: `{"address":"t7"}`})
	rules = append(rules, soh811CloseRules("t7")...)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
}

func (f agyHcFixture) run(t *testing.T, args ...string) agyRun {
	t.Helper()
	before := len(hcCallLog(t, f.bin))
	if len(args) == 0 {
		args = []string{"--timeout", "60000"}
	}
	start := time.Now()
	exit, out, stderr, calls := spawnHcExitWithLaunch(t, f.bin, append([]string{"reviewer"}, args...), f.ctx, f.env, f.cwd, newFakeSpawnRPCConn(), nil)
	run := agyRun{out: out.String(), stderr: stderr.String(), calls: calls[before:], elapsed: time.Since(start), roster: core.RosterRows(filepath.Join(f.state, "sX"))}
	if exit != nil {
		run.code = exit.Code
		run.stderr += exit.Msg
	}
	return run
}

func (r agyRun) want(t *testing.T, code int, status string, enters, rows int) {
	t.Helper()
	if r.code != code || status != "" && !spawnJSONHasField(t, r.out, `"status": "`+status+`"`) {
		t.Fatalf("exit=%d want %d %s\nstdout=%s\nstderr=%s", r.code, code, status, r.out, r.stderr)
	}
	if r.inputs() != enters {
		t.Fatalf("inputs=%d, want %d: %+v", r.inputs(), enters, r.calls)
	}
	if len(r.roster) != rows {
		t.Fatalf("roster rows=%d, want %d: %q", len(r.roster), rows, r.roster)
	}
}

// [E1]
func TestAgyTrustAcceptedOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		records []string
	}{
		{"Core says idle over the question", nil},
		{"Core says blocked until the answer", []string{agyBlockedRecord, agyBlockedRecord, managedCoreRecord("t7", "reviewer", "agy", "idle")}},
		{"Core says working until the answer", []string{managedCoreRecord("t7", "reviewer", "agy", "working"), managedCoreRecord("t7", "reviewer", "agy", "idle")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgyHcFixture(t)
			question := agyTrustOn(t, f.cwd)
			// The working start spends one reading in the readiness poll.
			run := f.spawn(t, []string{question, question, question, agyReadyScreen()}, tc.records)
			run.want(t, 0, "ready", 1, 1)
			if run.entersTo("t7") != 1 {
				t.Fatalf("the Enter went to another terminal: %+v", run.calls)
			}
			if !strings.Contains(run.stderr, "spawn: trust_cwd: trusted "+f.cwd+" for 'reviewer'") {
				t.Fatalf("no line says that the folder was trusted: %s", run.stderr)
			}
		})
	}
}

// [E2] Each check of the gate is the only one that refuses in its case.
func TestAgyTrustRefusedTypesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		prepare   func(t *testing.T, f *agyHcFixture) string
	}{
		{"trust_cwd off", agyTrustOff, func(t *testing.T, f *agyHcFixture) string {
			f.env["SOHO_TRUST_CWD"] = "off"
			return agyTrustOn(t, f.cwd)
		}},
		{"unsafe root", "repository root is home or an ancestor of home", func(t *testing.T, f *agyHcFixture) string {
			f.env["HOME"] = f.cwd
			return agyTrustOn(t, f.cwd)
		}},
		{"another folder", agyTrustFolder, func(t *testing.T, f *agyHcFixture) string {
			return agyTrustOn(t, f.cwd+"-other")
		}},
		{"another option", agyTrustOption, func(t *testing.T, f *agyHcFixture) string {
			return strings.NewReplacer("> Yes,", "  Yes,", "  No, exit", "> No, exit").Replace(agyTrustOn(t, f.cwd))
		}},
		{"partial block", agyTrustIncomple, func(t *testing.T, f *agyHcFixture) string {
			return strings.Replace(agyTrustOn(t, f.cwd), "  No, exit\n", "", 1)
		}},
		{"block quoted under a composer", agyTrustQuoted, func(t *testing.T, f *agyHcFixture) string {
			return "❯ show agy.txt\n\n" + agyTrustOn(t, f.cwd)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgyHcFixture(t)
			run := f.spawn(t, []string{tc.prepare(t, &f)}, nil)
			run.want(t, 7, "blocked_at_startup", 0, 1)
			line := ""
			for _, l := range strings.Split(run.stderr, "\n") {
				if strings.Contains(l, "startup is blocked") {
					line = l
				}
			}
			for _, part := range []string{"agent 'reviewer'", tc.why, "no input was sent", "accept it with 'hc keys t7 enter', then dispatch"} {
				if !strings.Contains(line, part) {
					t.Fatalf("the line lacks %q: %q", part, line)
				}
			}
		})
	}
}

// The block over a live composer is history: ready, and nothing typed.
func TestAgyTrustQuotedOverComposerIsReady(t *testing.T) {
	f := newAgyHcFixture(t)
	run := f.spawn(t, []string{agyTrustOn(t, f.cwd) + "\n❯ describe a task\n"}, nil)
	run.want(t, 0, "ready", 0, 1)
}

// [E3]
func TestAgyTrustStaysAfterEnter(t *testing.T) {
	f := newAgyHcFixture(t)
	run := f.spawn(t, []string{agyTrustOn(t, f.cwd)}, nil, "--timeout", "2500")
	run.want(t, 7, "blocked_at_startup", 1, 1)
	if !strings.Contains(run.stderr, "the question is still on the screen, one Enter was sent") {
		t.Fatalf("the line does not say what was sent: %s", run.stderr)
	}
	if run.elapsed > 12*time.Second {
		t.Fatalf("the start budget of 2.5 s grew to %v", run.elapsed)
	}
}

// The key needs two equal readings, the second right before it.
func TestAgyTrustNeedsTwoEqualReadings(t *testing.T) {
	t.Run("the question leaves before the key", func(t *testing.T) {
		f := newAgyHcFixture(t)
		f.spawn(t, []string{agyTrustOn(t, f.cwd), agyReadyScreen()}, nil).want(t, 0, "ready", 0, 1)
	})
	t.Run("a failed second reading", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, []string{agyTrustOn(t, f.cwd), "!"}, nil, "--timeout", "2500")
		run.want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("the key follows the reading at once", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		run := f.spawn(t, []string{question, question, agyReadyScreen()}, nil)
		run.want(t, 0, "ready", 1, 1)
		at := slices.IndexFunc(run.calls, func(c fakecli.Call) bool { return c.Argv[0] == "keys" })
		if at < 1 || run.calls[at-1].Argv[0] != "read" || (agyRun{calls: run.calls[:at]}).reads() != 2 {
			t.Fatalf("calls before the key: %+v", run.calls[:at+1])
		}
	})
}

// [E4]
func TestAgySigningIn(t *testing.T) {
	idle := managedCoreRecord("t7", "reviewer", "agy", "idle")
	t.Run("then ready", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, []string{agySigningScreen, agySigningScreen, agyReadyScreen()}, []string{agyBlockedRecord, agyBlockedRecord, idle})
		run.want(t, 0, "ready", 0, 1)
	})
	t.Run("then the folder question", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		f.spawn(t, []string{agySigningScreen, question, question, agySigningScreen, agyReadyScreen()}, nil).want(t, 0, "ready", 1, 1)
	})
	t.Run("until the end", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, []string{agySigningScreen}, []string{agyBlockedRecord}, "--timeout", "2500")
		run.want(t, 7, "blocked_at_startup", 0, 1)
		if !strings.Contains(run.stderr, `agy is still showing "Signing in..."`) || !spawnJSONHasField(t, run.out, `"reason": "sign-in-required"`) {
			t.Fatalf("the reason is missing: %s %s", run.out, run.stderr)
		}
	})
	t.Run("the selector blocks at once", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, []string{agySignInScreen}, nil, "--timeout", "20000")
		run.want(t, 7, "blocked_at_startup", 0, 1)
		if reads := run.reads(); reads != 1 {
			t.Fatalf("the selector took %d readings, want 1", reads)
		}
	})
}

// [lifetime] agy that exits after the Enter leaves no row.
func TestAgyExitAfterEnterLeavesNoRow(t *testing.T) {
	f := newAgyHcFixture(t)
	question := agyTrustOn(t, f.cwd)
	run := f.spawn(t, []string{question, question, "bye\n"}, []string{agyIdleRecord, agyIdleRecord, agyGoneRecord})
	run.want(t, 4, "", 1, 0)
}

// [lifetime] Neither does one that exits before any key, or at the last moment.
func TestAgyExitLeavesNoRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		screen  string
		records []string
	}{
		{"at a screen that looks ready", agyReadyScreen(), []string{agyIdleRecord, agyGoneRecord}},
		{"while it signs in", agySigningScreen, []string{agyBlockedRecord, agyBlockedRecord, agyBlockedRecord, agyGoneRecord}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newAgyHcFixture(t).spawn(t, []string{tc.screen}, tc.records).want(t, 4, "", 0, 0)
		})
	}
}

// [E5] The recorded screens: the question gets the Enter with Core's own
// states, and each ready screen ends the start.
func TestAgyRecordedScreens(t *testing.T) {
	for _, name := range []string{"early", "model", "placeholder"} {
		t.Run(name, func(t *testing.T) {
			f := newAgyHcFixture(t)
			question := strings.Replace(agyRecorded("agy-1.6.4-trust.txt"), "/work/app", f.cwd, 1)
			run := f.spawn(t, []string{question, question, question, agyRecorded("agy-1.6.4-ready-" + name + ".txt")}, []string{agyBlockedRecord, agyBlockedRecord, agyIdleRecord})
			run.want(t, 0, "ready", 1, 1)
		})
	}
}

const agyUpdateScreen = "A new version is available. Update now?\n> Yes\n  No\n"

// [E1] F1: Core or Herdr said not ready, so an unknown screen is not ready,
// whatever the state says next, and the screen is printed.
func TestAgyNotReadyUnknownScreenStaysBlocked(t *testing.T) {
	check := func(t *testing.T, run agyRun, screen string) {
		t.Helper()
		run.want(t, 7, "blocked_at_startup", 0, 1)
		if !strings.Contains(run.out, screen) || !strings.Contains(run.stderr, "its screen does not show a ready agy; no input was sent") {
			t.Fatalf("the screen or the line is missing: %s\n%s", run.out, run.stderr)
		}
	}
	for name, screen := range map[string]string{"update prompt": agyUpdateScreen, "loading": "Loading workspace...\n"} {
		for _, state := range []string{"unknown", "idle", "blocked"} {
			t.Run("legacy, "+name+", "+state, func(t *testing.T) {
				check(t, agyLegacySpawn(t, agyLegacyCase{start: agyNotReady, state: state, screens: func(string) []string { return []string{screen} }}), screen)
			})
		}
		t.Run("Core, "+name+", then idle", func(t *testing.T) {
			check(t, newAgyHcFixture(t).spawn(t, []string{screen}, []string{agyBlockedRecord, agyIdleRecord}), screen)
		})
	}
	t.Run("Core, composer while it says blocked", func(t *testing.T) {
		newAgyHcFixture(t).spawn(t, []string{agyReadyScreen()}, []string{agyBlockedRecord}, "--timeout", "4000").want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("legacy, composer", func(t *testing.T) {
		agyLegacySpawn(t, agyLegacyCase{start: agyNotReady, state: "idle", screens: func(string) []string { return []string{agyReadyScreen()} }}).want(t, 0, "ready", 0, 1)
	})
}

// [E1] F5: after the Enter, a screen that moves is not ready, however long.
func TestAgyAfterEnterNeedsAStableScreen(t *testing.T) {
	loading := func(question string, last ...string) []string {
		screens := []string{question, question}
		for i := range 12 {
			screens = append(screens, fmt.Sprintf("Loading workspace %d%%\n", i*8))
		}
		return append(screens, last...)
	}
	t.Run("moving, then the composer", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, loading(agyTrustOn(t, f.cwd), agyReadyScreen()), nil)
		run.want(t, 0, "ready", 1, 1)
		if n := run.reads(); n != 15 {
			t.Fatalf("%d readings, want 15: the composer is the evidence", n)
		}
	})
	t.Run("moving, then the login", func(t *testing.T) {
		f := newAgyHcFixture(t)
		run := f.spawn(t, loading(agyTrustOn(t, f.cwd), agySignInScreen), nil)
		run.want(t, 7, "blocked_at_startup", 1, 1)
	})
	t.Run("shorter than the window, then the login", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		f.spawn(t, []string{question, question, "Almost ready\n", agySignInScreen}, nil).want(t, 7, "blocked_at_startup", 1, 1)
	})
	t.Run("stable for the window", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		f.spawn(t, []string{question, question, "Welcome\n"}, nil).want(t, 0, "ready", 1, 1)
	})
	t.Run("stable, while Core says blocked", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		f.spawn(t, []string{question, question, "Welcome\n"}, []string{agyIdleRecord, agyBlockedRecord}, "--timeout", "4000").want(t, 7, "blocked_at_startup", 1, 1)
	})
	t.Run("empty until the end", func(t *testing.T) {
		f := newAgyHcFixture(t)
		question := agyTrustOn(t, f.cwd)
		f.spawn(t, []string{question, question, ""}, nil, "--timeout", "2500").want(t, 7, "blocked_at_startup", 1, 1)
	})
}

// [E4] F4: after an Enter no line says that nothing was sent.
func TestAgyLineSaysThatTheEnterWasSent(t *testing.T) {
	for _, tc := range []struct{ name, last, says string }{
		{"login", agySignInScreen, "agy requires Google OAuth sign-in; one Enter was sent"},
		{"unknown screen", agyUpdateScreen, "its screen does not show a ready agy; one Enter was sent"},
		{"signing in", agySigningScreen, `agy is still showing "Signing in..."; one Enter was sent`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgyHcFixture(t)
			question := agyTrustOn(t, f.cwd)
			run := f.spawn(t, []string{question, question, tc.last}, []string{agyBlockedRecord, agyBlockedRecord, agyIdleRecord}, "--timeout", "2500")
			run.want(t, 7, "blocked_at_startup", 1, 1)
			if !strings.Contains(run.stderr, tc.says) || strings.Contains(run.stderr, "no input was sent") {
				t.Fatalf("the line does not say %q: %s", tc.says, run.stderr)
			}
		})
	}
}

// [E2] F2: "herdr agent start" can hold a start on the question until its own
// time ends. The Enter still has time, inside the same --timeout.
func TestAgyLegacyStartLeavesTimeForTheEnter(t *testing.T) {
	const total, part = 6000, 3000
	accepted := func(q string) []string { return []string{q, q, agyReadyScreen()} }
	for name, delay := range map[string]int{"near its end": part - 200, "at its end": part} {
		t.Run(name, func(t *testing.T) {
			start := agyNotReady
			start.Delay = delay
			run := agyLegacySpawn(t, agyLegacyCase{start: start, timeout: total, screens: accepted})
			run.want(t, 0, "ready", 1, 1)
			// The fake cannot read its own timeout, so check what it was given.
			if given := run.startTimeout(t); given > part || given < part-500 {
				t.Fatalf("agent start got %d ms of %d, want about %d", given, total, part)
			}
		})
	}
	t.Run("still opening at its end", func(t *testing.T) {
		start := agyNotReady
		start.Delay = 2000
		agyLegacySpawn(t, agyLegacyCase{start: start, timeout: 4000, state: "unknown", screens: func(string) []string {
			return []string{"", "Loading\n", "Loading\n", "Loading\n", "Loading\n", "Loading\n", agyReadyScreen()}
		}}).want(t, 0, "ready", 0, 1)
	})
	for total, part := range map[time.Duration]time.Duration{
		time.Minute: 45 * time.Second, 20 * time.Second: 15 * time.Second, 12 * time.Second: 7 * time.Second, 4 * time.Second: 2 * time.Second,
	} {
		if got := total - agyLoopShare(total); got != part {
			t.Fatalf("agent start gets %v of %v, want %v", got, total, part)
		}
	}
}

// The check of the root takes no more than the time that is left.
func TestAgyRootCheckIsBounded(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	gate := &agyTrustGate{on: true, cwd: "/work/project", check: func() (string, string) { <-release; return "/work/project", "" }}
	start := time.Now()
	if got := gate.refusal(agyTrustOn(t, "/work/project"), 50*time.Millisecond); got != agyTrustSlow {
		t.Fatalf("refusal=%q, want %q", got, agyTrustSlow)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the check took %v", took)
	}
}

// [E5]
// The check of the root is not one transport call: a slow Git gets the time
// that the start has left.
func TestAgyRootCheckGetsTheTimeLeft(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the slow git is a shell script")
	}
	f := newAgyHcFixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	slow := filepath.Join(f.bin, "git")
	if err := os.Remove(slow); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(slow, []byte("#!/bin/sh\n/bin/sleep 1\nexec '"+git+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	limit := agyReadCap
	agyReadCap = 1500 * time.Millisecond
	t.Cleanup(func() { agyReadCap = limit })
	question := agyTrustOn(t, f.cwd)
	f.spawn(t, []string{question, question, agyReadyScreen()}, nil, "--timeout", "60000").want(t, 0, "ready", 1, 1)
}

func TestAgyBlockedWorkerIsNotDuplicated(t *testing.T) {
	t.Run("a retry of the blocked spawn", func(t *testing.T) {
		f := newAgyHcFixture(t)
		f.env["SOHO_TRUST_CWD"] = "off"
		f.install(t, []string{agyTrustOn(t, f.cwd)}, []string{agyBlockedRecord})
		f.run(t).want(t, 7, "blocked_at_startup", 0, 1)
		run := f.run(t)
		run.want(t, 7, "blocked_at_startup", 0, 1)
		if !strings.Contains(run.stderr, "worker 'reviewer' of this session is blocked at its start; no other worker was opened") {
			t.Fatalf("the retry does not say why it opened nothing: %s", run.stderr)
		}
	})
	idle := managedCoreRecord("t5", "reviewer", "agy", "idle")
	blocked := strings.Replace(agyBlockedRecord, "t7", "t5", 1)
	// A worker sits on t5, and a new one would open on t7. The effort differs,
	// so the request cannot reuse the row.
	beside := func(t *testing.T, role, screen, record string, args ...string) agyRun {
		f := newAgyHcFixture(t)
		f.seedRow(t, "existing", role, "t5", f.cwd)
		if screen == "question" {
			screen = agyTrustOn(t, f.cwd)
		}
		return f.beside(t, hcScreens(screen)[0], record, args...)
	}
	for _, tc := range []struct{ name, screen, record, want string }{
		{"folder question, Core blocked", "question", blocked, "accept it with 'hc keys t5 enter', then dispatch"},
		{"folder question, Core idle", "question", idle, "accept it with 'hc keys t5 enter', then dispatch"},
		{"sign-in", agySigningScreen, blocked, "wait for the sign-in to end"},
		{"unknown screen, Core blocked", "Something else\n", blocked, "look at it with 'hc read t5'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := beside(t, "reviewer", tc.screen, tc.record)
			run.want(t, 7, "blocked_at_startup", 0, 1)
			if !strings.Contains(run.stderr, "agent 'existing' (agy)") || !strings.Contains(run.stderr, tc.want) {
				t.Fatalf("the line does not name the worker and the step %q: %s", tc.want, run.stderr)
			}
		})
	}
	t.Run("a full lane", func(t *testing.T) {
		f := newAgyHcFixture(t)
		f.env["SOHO_LANES"], f.env["SOHO_LANE_REVIEW_PANES"] = "on", "1"
		f.seedRow(t, "existing", "reviewer", "t5", f.cwd)
		f.install(t, []string{agyReadyScreen()}, nil,
			fakecli.Rule{Argv: []string{"read", "t5", "--lines", "0", "--json"}, Stdout: hcScreens(agyTrustOn(t, f.cwd))[0]},
			fakecli.Rule{Argv: []string{"get", "t5", "--json"}, Stdout: blocked},
			fakecli.Rule{Argv: []string{"get", "existing", "--json"}, Stdout: blocked})
		f.run(t).want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("--fresh opens another", func(t *testing.T) {
		beside(t, "reviewer", "question", blocked, "--fresh").want(t, 0, "ready", 0, 2)
	})
	t.Run("another role opens its own", func(t *testing.T) {
		beside(t, "implementer", "question", blocked).want(t, 0, "ready", 0, 2)
	})
	t.Run("another folder", func(t *testing.T) {
		f := newAgyHcFixture(t)
		f.seedRow(t, "existing", "reviewer", "t5", filepath.Dir(f.cwd))
		f.beside(t, hcScreens(agyUpdateScreen)[0], blocked).want(t, 0, "ready", 0, 2)
	})
	t.Run("a worker in the middle of a task", func(t *testing.T) {
		f := newAgyHcFixture(t)
		f.seedRow(t, "existing", "reviewer", "t5", f.cwd)
		if err := os.WriteFile(core.LastReportPath(filepath.Join(f.state, "sX"), "existing"), []byte(filepath.Join(f.state, "r.md")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.beside(t, hcScreens("Allow this command?\n")[0], blocked).want(t, 0, "ready", 0, 2)
	})
	t.Run("the legacy TUI", func(t *testing.T) {
		run := agyLegacySpawn(t, agyLegacyCase{start: agyReadyStart, seed: true, screens: func(string) []string { return []string{agyReadyScreen()} }})
		run.want(t, 7, "blocked_at_startup", 0, 1)
		if !strings.Contains(run.stderr, "accept it with 'herdr agent send-keys existing enter'") {
			t.Fatalf("the line does not name the worker and the step: %s", run.stderr)
		}
	})
	t.Run("a worker past its start does not refuse", func(t *testing.T) {
		beside(t, "reviewer", agyReadyScreen(), idle).want(t, 0, "ready", 0, 2)
	})
}

// beside runs a spawn that would open on t7 while a worker sits on t5. The
// effort differs, so the request cannot reuse that worker's row.
func (f agyHcFixture) beside(t *testing.T, screen, record string, args ...string) agyRun {
	t.Helper()
	f.install(t, []string{agyReadyScreen()}, nil,
		fakecli.Rule{Argv: []string{"read", "t5", "--lines", "0", "--json"}, Stdout: screen},
		fakecli.Rule{Argv: []string{"get", "t5", "--json"}, Stdout: record},
		fakecli.Rule{Argv: []string{"get", "existing", "--json"}, Stdout: record})
	return f.run(t, append([]string{"--effort", "low", "--timeout", "60000"}, args...)...)
}

func (f agyHcFixture) seedRow(t *testing.T, name, role, pane, cwd string) {
	t.Helper()
	dir := filepath.Join(f.state, "sX")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	row := strings.Join([]string{name, pane, "agy", role, "google", "1", cwd, "now", "", "auto", role, "", "", "", "high", "inherit"}, "\t")
	if err := os.WriteFile(filepath.Join(dir, "agents.tsv"), []byte(row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// [E6]
func TestAgyReuseReadsTheScreen(t *testing.T) {
	reuse := func(t *testing.T, trust string, screens ...string) agyRun {
		f := newAgyHcFixture(t)
		f.env["SOHO_TRUST_CWD"] = trust
		f.seedRow(t, "reviewer", "reviewer", "t7", f.cwd)
		for i, screen := range screens {
			if screen == "question" {
				screens[i] = agyTrustOn(t, f.cwd)
			}
		}
		run := f.spawn(t, screens, nil, "--effort", "high", "--timeout", "2500")
		if run.code != 4 && !spawnJSONHasField(t, run.out, `"reused": true`) {
			t.Fatalf("the worker was not reused: %s %s", run.out, run.stderr)
		}
		return run
	}
	t.Run("question accepted", func(t *testing.T) {
		reuse(t, "on", "question", "question", agyReadyScreen()).want(t, 0, "ready", 1, 1)
	})
	t.Run("question refused", func(t *testing.T) {
		reuse(t, "off", "question").want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("signing in, then ready", func(t *testing.T) {
		reuse(t, "on", agySigningScreen, agyReadyScreen()).want(t, 0, "ready", 0, 1)
	})
	t.Run("signing in until the end", func(t *testing.T) {
		reuse(t, "on", agySigningScreen).want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("composer", func(t *testing.T) {
		reuse(t, "on", agyReadyScreen()).want(t, 0, "ready", 0, 1)
	})
}

// The control characters of a screen never reach the output.
func TestAgyScreenControlsAreEscaped(t *testing.T) {
	f := newAgyHcFixture(t)
	run := f.spawn(t, []string{"\x1b]0;owned\x07\n" + agySignInScreen}, nil)
	run.want(t, 7, "blocked_at_startup", 0, 1)
	if strings.ContainsAny(run.out+run.stderr, "\x1b\x07") || !strings.Contains(run.out, `\x1b]0;owned\x07`) {
		t.Fatalf("raw control characters in the output: %q", run.out)
	}
}

var (
	agyReadyStart = fakecli.Rule{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stdout: `{"result":{"started":true}}`}
	agyNotReady   = fakecli.Rule{Argv: []string{"agent", "start"}, ArgvPrefix: true, Code: 1, Stdout: `{"error":{"code":"agent_not_ready"}}`}
)

type agyLegacyCase struct {
	start fakecli.Rule
	// trust is trust_cwd, "" for on; state is what agent get says, "" for idle.
	trust, state string
	// timeout is in milliseconds, 0 for 6000.
	timeout int
	// seed puts an agy worker "existing" of the role on the question.
	seed    bool
	screens func(question string) []string
	args    []string
}

func agyLegacySpawn(t *testing.T, c agyLegacyCase) agyRun {
	t.Helper()
	shortAgyWindow(t)
	f := newSpawnFixture(t, nil)
	configureSpawnFixture(t, &f)
	agyRepo(t, f.cwd, f.bin)
	if _, err := fakecli.Install(t, f.bin, "agy", nil); err != nil {
		t.Fatal(err)
	}
	question := agyTrustOn(t, f.cwd)
	state := strings.Replace(agyIdleState, "idle", cmp.Or(c.state, "idle"), 1)
	rules := []fakecli.Rule{c.start, {Argv: []string{"pane", "send-keys"}, ArgvPrefix: true}, {Argv: []string{"pane", "send-text"}, ArgvPrefix: true}, {Argv: []string{"agent", "get", "worker"}, Stdout: state}}
	for _, pane := range []string{"p-new", "p-given"} {
		rules = append(rules, agySequence([]string{"pane", "read", pane, "--source", "visible"}, c.screens(question)...)...)
	}
	if c.seed {
		f.roster(t, strings.Join([]string{"existing", "p-existing", "agy", "worker", "google", "1", f.cwd, "now", "", "auto", "worker", "", "", "", "low"}, "\t"))
		rules = append(rules,
			fakecli.Rule{Argv: []string{"agent", "get", "existing"}, Stdout: strings.Replace(agyIdleState, "idle", "blocked", 1)},
			fakecli.Rule{Argv: []string{"agent", "read", "existing", "--source", "visible"}, Stdout: question})
	}
	// The screens name the folder, which exists only now.
	old, err := filepath.Glob(filepath.Join(f.bin, "herdr*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range old {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fakecli.Install(t, f.bin, "herdr", append(rules, freshSpawnRules()...)); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_TRUST_CWD"] = cmp.Or(c.trust, "on")
	args := append([]string{"worker", "--kind", "agy", "--timeout", strconv.Itoa(cmp.Or(c.timeout, 6000))}, c.args...)
	code, out, stderr, calls := runCmdSpawn(t, f, args)
	return agyRun{code: code, out: out, stderr: stderr, calls: calls, roster: core.RosterRows(filepath.Join(f.state, "ws"))}
}

// The legacy TUI: the pane that this spawn opened gets the key.
func TestAgyLegacyStart(t *testing.T) {
	const launch = "❯ agy --mode auto --effort high\n"
	for name, start := range map[string]fakecli.Rule{"start says ready": agyReadyStart, "start says not ready": agyNotReady} {
		t.Run(name, func(t *testing.T) {
			got := agyLegacySpawn(t, agyLegacyCase{start: start, screens: func(q string) []string { return []string{launch + q, launch + q, launch + agyReadyScreen()} }})
			got.want(t, 0, "ready", 1, 1)
			if got.entersTo("p-new") != 1 {
				t.Fatalf("the Enter did not go to the pane of this start: %+v", got.calls)
			}
		})
	}
	t.Run("trust_cwd off", func(t *testing.T) {
		got := agyLegacySpawn(t, agyLegacyCase{start: agyNotReady, trust: "off", screens: func(q string) []string { return []string{q} }})
		got.want(t, 7, "blocked_at_startup", 0, 1)
		if !strings.Contains(got.stderr, "accept it with 'herdr agent send-keys worker enter', then dispatch") {
			t.Fatalf("the line lacks the legacy command: %s", got.stderr)
		}
	})
	t.Run("a composer over the block", func(t *testing.T) {
		got := agyLegacySpawn(t, agyLegacyCase{start: agyReadyStart, screens: func(q string) []string { return []string{"❯ show the file\n\n" + q} }})
		got.want(t, 7, "blocked_at_startup", 0, 1)
	})
	t.Run("a shell launch line in a given pane is not ours", func(t *testing.T) {
		got := agyLegacySpawn(t, agyLegacyCase{start: agyReadyStart, screens: func(q string) []string { return []string{launch + q} }, args: []string{"--pane", "p-given"}})
		if got.code != 7 || got.entersTo("p-given") != 0 {
			t.Fatalf("exit=%d calls=%+v", got.code, got.calls)
		}
	})
	t.Run("signing in, then ready", func(t *testing.T) {
		agyLegacySpawn(t, agyLegacyCase{start: agyNotReady, screens: func(string) []string { return []string{agySigningScreen, agyReadyScreen()} }}).want(t, 0, "ready", 0, 1)
	})
}

// The folder on the screen: a linked worktree, a symlink, a path with spaces
// that wraps. All of them name the worker's folder or its root.
func TestAgyTrustFolderVariants(t *testing.T) {
	f := newAgyHcFixture(t)
	trustGit(t, f.cwd, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x")
	base := filepath.Dir(f.cwd)
	linked := filepath.Join(base, "linked tree with spaces")
	trustGit(t, f.cwd, "worktree", "add", "-q", "-b", "side", linked)
	link := filepath.Join(base, "link")
	if err := os.Symlink(linked, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	realRoot, err := filepath.EvalSymlinks(f.cwd)
	if err != nil {
		t.Fatal(err)
	}
	realLinked, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := strings.Replace(linked, " with ", " with\n", 1)
	for _, tc := range []struct {
		name, cwd, shown string
		enters           int
	}{
		{"linked worktree", linked, linked, 1},
		{"linked worktree, main root shown", linked, realRoot, 1},
		{"wrapped path with spaces", linked, wrapped, 1},
		{"symlink shown as given", link, link, 1},
		{"symlink shown resolved", link, realLinked, 1},
		{"path without its spaces", linked, strings.ReplaceAll(linked, " ", ""), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := &agyTrustGate{on: true, cwd: tc.cwd, env: f.env}
			got := gate.refusal(agyTrustOn(t, tc.shown), time.Minute)
			if (got == "") != (tc.enters == 1) {
				t.Fatalf("refusal=%q for %s", got, fmt.Sprintf("cwd %q shown %q", tc.cwd, tc.shown))
			}
		})
	}
	t.Run("through spawn", func(t *testing.T) {
		q := agyTrustOn(t, wrapped)
		f.spawn(t, []string{q, q, agyReadyScreen()}, nil, "--cwd", linked).want(t, 0, "ready", 1, 1)
	})
}
