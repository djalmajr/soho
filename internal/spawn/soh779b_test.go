package spawn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-779 stage b: the pi spawn readiness deadline. hc readiness reports a
// terminal at rest; a fresh hc pi spawn must additionally see the pi footer
// with the model on the worker's own visible screen, bounded by
// pi_ready_timeout_ms, or close the worker it just opened and exit 7. The
// fixtures never touch the real state dir, a real Herdr/Core or a real
// repository: every screen and terminal lives under t.TempDir().

const (
	soh779NoFooterScreen = "pi is starting up\n"
	soh779FooterScreen   = "model • high\n❯ \n"
	soh779Refusal        = "spawn: pi worker 'worker' showed no ready footer within %d ms; the model or provider may not be answering; check models.json and the provider"
)

func soh779ScreenJSON(t *testing.T, screen string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"text": screen, "complete": true})
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

// soh779CountCalls counts the fake hc calls by argv head.
func soh779CountCalls(calls []fakecli.Call, verb string) int {
	n := 0
	for _, c := range calls {
		if len(c.Argv) > 0 && c.Argv[0] == verb {
			n++
		}
	}
	return n
}

// soh779AssertNoRosterRow proves the deadline path left no roster row: the
// roster file is absent or holds no row but comments.
func soh779AssertNoRosterRow(t *testing.T, state string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			t.Fatalf("surviving roster row %q", line)
		}
	}
}

func TestSoh779PiReadyFooterModel(t *testing.T) {
	for _, tc := range []struct {
		name, screen, want string
	}{
		{"footer with model and level", "model • high\n", "model"},
		{"composer below the footer", soh779FooterScreen, "model"},
		{"footer without a level still names the model", "pi model • unavailable\n", "pi model"},
		{"last bullet line decides, not history", "old • high\nmodel • low\n", "model"},
		{"mid-draw footer counts", "model • hig\n", "model"},
		{"CRLF screen", "model • high\r\n", "model"},
		{"no bullet line", "ready\n", ""},
		{"empty screen", "", ""},
		{"working screen", soh779NoFooterScreen, ""},
		{"bullet without a model", "• high\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := piReadyFooterModel(tc.screen); got != tc.want {
				t.Fatalf("piReadyFooterModel(%q)=%q, want %q", tc.screen, got, tc.want)
			}
		})
	}
}

// soh779FakeReads answers the proof reads from a fixed screen queue and
// records when each read happened; the clock is advanced by the injected
// sleep so the timing runs without a real pause.
type soh779FakeReads struct {
	screens []string
	reads   []time.Time
	clock   time.Time
}

func (f *soh779FakeReads) read() string {
	f.reads = append(f.reads, f.clock)
	if len(f.screens) == 0 {
		return ""
	}
	screen := f.screens[0]
	f.screens = f.screens[1:]
	return screen
}

func TestSoh779WaitPiReadyFooter(t *testing.T) {
	start := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)

	newFake := func(screens ...string) (*soh779FakeReads, *[]time.Duration) {
		f := &soh779FakeReads{screens: screens, clock: start}
		return f, &[]time.Duration{}
	}
	sleep := func(f *soh779FakeReads, sleeps *[]time.Duration) func(time.Duration) {
		return func(d time.Duration) {
			*sleeps = append(*sleeps, d)
			f.clock = f.clock.Add(d)
		}
	}

	t.Run("a footer on the first read passes at once", func(t *testing.T) {
		f, sleeps := newFake(soh779FooterScreen)
		got := waitPiReadyFooter(f.read, 30000, func() time.Time { return f.clock }, sleep(f, sleeps))
		if got != "model" || len(f.reads) != 1 || len(*sleeps) != 0 {
			t.Fatalf("model=%q reads=%d sleeps=%v, want one read and no pause", got, len(f.reads), *sleeps)
		}
	})

	t.Run("a footer after a delay below the deadline passes", func(t *testing.T) {
		f, sleeps := newFake(soh779NoFooterScreen, "qwen4 • low\n")
		got := waitPiReadyFooter(f.read, 2000, func() time.Time { return f.clock }, sleep(f, sleeps))
		if got != "qwen4" || len(f.reads) != 2 || len(*sleeps) != 1 {
			t.Fatalf("model=%q reads=%d sleeps=%v, want two reads and one pause", got, len(f.reads), *sleeps)
		}
		if (*sleeps)[0] != piReadyPollInterval {
			t.Fatalf("sleep=%v, want the whole %v interval", (*sleeps)[0], piReadyPollInterval)
		}
		if f.reads[1].Sub(start) != piReadyPollInterval {
			t.Fatalf("second read at +%v, want +%v", f.reads[1].Sub(start), piReadyPollInterval)
		}
	})

	t.Run("the deadline without a footer fails within the bound", func(t *testing.T) {
		f, sleeps := newFake()
		got := waitPiReadyFooter(f.read, 1200, func() time.Time { return f.clock }, sleep(f, sleeps))
		if got != "" {
			t.Fatalf("model=%q, want none", got)
		}
		if len(f.reads) != 3 || len(*sleeps) != 2 {
			t.Fatalf("reads=%d sleeps=%v, want the reads at 0, 500 and 1000 ms", len(f.reads), *sleeps)
		}
		for i, d := range *sleeps {
			if d != piReadyPollInterval {
				t.Fatalf("sleep %d = %v, want %v", i, d, piReadyPollInterval)
			}
		}
		for i := 1; i < len(f.reads); i++ {
			if gap := f.reads[i].Sub(f.reads[i-1]); gap < piReadyPollInterval {
				t.Fatalf("read gap %v is faster than %v", gap, piReadyPollInterval)
			}
		}
		if last := f.reads[len(f.reads)-1].Sub(start); last > 1200*time.Millisecond {
			t.Fatalf("last read at +%v, past the 1200 ms deadline", last)
		}
	})

	t.Run("a deadline below the interval never polls faster than the floor", func(t *testing.T) {
		f, sleeps := newFake()
		got := waitPiReadyFooter(f.read, 300, func() time.Time { return f.clock }, sleep(f, sleeps))
		if got != "" || len(f.reads) != 1 || len(*sleeps) != 0 {
			t.Fatalf("model=%q reads=%d sleeps=%v, want one read and no poll below the floor", got, len(f.reads), *sleeps)
		}
	})

	t.Run("a failed read proves nothing and keeps waiting", func(t *testing.T) {
		// A read error answers "" (the transport reply value on error):
		// the proof treats it like any other screen without the footer.
		f, sleeps := newFake("", soh779FooterScreen)
		got := waitPiReadyFooter(f.read, 2000, func() time.Time { return f.clock }, sleep(f, sleeps))
		if got != "model" || len(f.reads) != 2 {
			t.Fatalf("model=%q reads=%d, want the failed first read and the footer on the retry", got, len(f.reads))
		}
		if len(*sleeps) != 1 || (*sleeps)[0] != piReadyPollInterval {
			t.Fatalf("sleeps=%v, want one %v pause", *sleeps, piReadyPollInterval)
		}
	})
}

func TestSoh779PiReadyTimeoutKey(t *testing.T) {
	if !core.ConfigKeyOk("pi_ready_timeout_ms") {
		t.Fatal("ConfigKeyOk(pi_ready_timeout_ms) = false")
	}
	for _, scalar := range core.ConfigScalarKeys {
		if scalar == "pi_ready_timeout_ms" {
			t.Fatal("pi_ready_timeout_ms joined the frozen scalar listing")
		}
	}
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"0", true},
		{"1", true},
		{"30000", true},
		{"600000", true},
		{"600001", false},
		{"-1", false},
		{"1.5", false},
		{"bogus", false},
		{"", false},
		{" 300", false},
	} {
		if got := core.ConfigValueOk("pi_ready_timeout_ms", tc.value, platform.Env{}, ""); got != tc.ok {
			t.Errorf("ConfigValueOk(pi_ready_timeout_ms, %q) = %v, want %v", tc.value, got, tc.ok)
		}
	}

	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	if got := core.PiReadyTimeoutMS(ctx, platform.Env{}); got != core.PiReadyTimeoutDefault || core.PiReadyTimeoutDefault != 30000 {
		t.Fatalf("default = %d, want %d", got, core.PiReadyTimeoutDefault)
	}
	env := platform.Env{"SOHO_PI_READY_TIMEOUT_MS": "1500"}
	if got := core.PiReadyTimeoutMS(ctx, env); got != 1500 {
		t.Fatalf("env override = %d, want 1500", got)
	}
	ctx.Entries["pi_ready_timeout_ms"] = core.ConfigEntry{Value: "750"}
	if got := core.PiReadyTimeoutMS(ctx, platform.Env{}); got != 750 {
		t.Fatalf("entry = %d, want 750", got)
	}
	// An above-cap value is what config set refuses; a file holding it
	// directly falls back to the default with a warning, like spawn_retries.
	ctx.Entries["pi_ready_timeout_ms"] = core.ConfigEntry{Value: "999999"}
	oldErr := platform.Stderr
	stderr := &bytes.Buffer{}
	platform.Stderr = stderr
	t.Cleanup(func() { platform.Stderr = oldErr })
	if got := core.PiReadyTimeoutMS(ctx, platform.Env{}); got != core.PiReadyTimeoutDefault {
		t.Fatalf("above-cap value = %d, want the default %d", got, core.PiReadyTimeoutDefault)
	}
	if !strings.Contains(stderr.String(), "invalid value '999999' for pi_ready_timeout_ms; using the default 30000") {
		t.Fatalf("missing the invalid-value warning: %q", stderr.String())
	}
}

// TestSoh779RefusesWhenNoFooter is SOH-779 E1: a fake pi that never shows
// the footer is closed and the spawn exits 7 with the exact text within the
// deadline. The worker leaves no roster row and no terminal, and no input is
// ever sent to it.
func TestSoh779RefusesWhenNoFooter(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	env["SOHO_PI_READY_TIMEOUT_MS"] = "1200"
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, soh779NoFooterScreen)},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
	if exit == nil || exit.Code != 7 {
		t.Fatalf("exit=%+v out=%q stderr=%q, want the deadline refusal", exit, out, stderr)
	}
	if want := fmt.Sprintf(soh779Refusal, 1200); exit.Msg != want {
		t.Fatalf("message=%q, want exactly %q", exit.Msg, want)
	}
	if strings.Contains(out.String(), `"status"`) {
		t.Fatalf("refused spawn printed a ready JSON: %s", out)
	}
	reads, kills, rms := 0, 0, 0
	killAt, rmAt := -1, -1
	for i, c := range calls {
		switch c.Argv[0] {
		case "read":
			reads++
			if len(c.Argv) < 2 || c.Argv[1] != "t7" {
				t.Fatalf("wrong read target: %v", c.Argv)
			}
		case "kill":
			kills++
			killAt = i
			if len(c.Argv) < 2 || c.Argv[1] != "t7" {
				t.Fatalf("wrong kill target: %v", c.Argv)
			}
		case "rm":
			rms++
			rmAt = i
			if len(c.Argv) < 2 || c.Argv[1] != "t7" {
				t.Fatalf("wrong rm target: %v", c.Argv)
			}
		case "send", "keys":
			t.Fatalf("spawn acted on the terminal: %v", c.Argv)
		}
	}
	// The start read plus at least one bounded proof read; the deadline
	// caps the polls, and a slow host may spend fewer.
	if reads < 2 || reads > 4 {
		t.Fatalf("reads=%d, want the start read plus bounded proof reads: %v", reads, calls)
	}
	if kills != 1 || rms != 1 || killAt >= 0 && rmAt >= 0 && rmAt <= killAt {
		t.Fatalf("close calls=%v, want one kill then one rm", calls)
	}
	soh779AssertNoRosterRow(t, state)
	// SOH-800: the deadline path retires the jail read-only sidecar beside
	// the roster row, like the SOH-623c fail-closed path. The CLI cannot
	// combine --ai-jail with a pi launch (the jail preflight refuses it
	// before any terminal), so the proof runs here directly, through the
	// same call spawn.go makes: the writer stages the sidecar, the refusal
	// drops it, and the spawn still dies exit 7 with the fixed message. A
	// worker with no sidecar exits 7 exactly as before (the run above).
	t.Run("jail read-only sidecar removed with the roster row", func(t *testing.T) {
		root := t.TempDir()
		sd := filepath.Join(root, "sX")
		if err := os.MkdirAll(sd, 0o700); err != nil {
			t.Fatal(err)
		}
		gate := filepath.Join(root, "gate.sh")
		if err := os.WriteFile(gate, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		o := &spawnOptions{
			name:         "worker",
			pane:         "t7",
			cwd:          root,
			registryDir:  root,
			aiJail:       "wx-jail",
			jailReadOnly: []string{gate},
		}
		if err := writeJailReadOnlySidecar(o, sd); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(JailReadOnlySidecarPath(sd, "worker")); err != nil {
			t.Fatalf("sidecar not staged: %v", err)
		}
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		env := platform.Env{"SOHO_PI_READY_TIMEOUT_MS": "200"}
		var exit *platform.ExitError
		func() {
			defer func() {
				if r := recover(); r != nil {
					e, ok := r.(*platform.ExitError)
					if !ok {
						panic(r)
					}
					exit = e
				}
			}()
			proofPiReadyStartup(transport.Services{Runtime: &fakeUncertainTransport{}}, o, sd, ctx, env)
		}()
		if exit == nil || exit.Code != 7 {
			t.Fatalf("exit=%+v, want the deadline refusal exit 7", exit)
		}
		if want := fmt.Sprintf(soh779Refusal, 200); exit.Msg != want {
			t.Fatalf("message=%q, want exactly %q", exit.Msg, want)
		}
		soh623SidecarAbsent(t, sd, "worker")
		if _, err := os.Lstat(filepath.Join(sd, "jail-readonly")); err != nil {
			t.Fatalf("sidecar directory absent: the writer never ran, so the missing sidecar proves nothing: %v", err)
		}
	})
}

// TestSoh779PassesWhenFooterAppears is SOH-779 E2 (first clause): a fake pi
// that shows the footer after a delay below the deadline passes — the proof
// waits for it and the spawn stays ready, with the worker left open.
func TestSoh779PassesWhenFooterAppears(t *testing.T) {
	for _, tc := range []struct {
		name    string
		screens []string
	}{
		{"footer at the first proof read", []string{soh779FooterScreen}},
		{"footer after one poll", []string{soh779NoFooterScreen, soh779FooterScreen}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
			env["SOHO_PI_READY_TIMEOUT_MS"] = "2000"
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
			)
			// fakecli Call is 1-based and includes the current call: the
			// start read spends call 1, so the queued proof screens
			// answer calls 2 onward; the catch-all keeps the start read
			// footer-less so the proof must wait.
			for i, screen := range tc.screens {
				rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: i + 2, Stdout: soh779ScreenJSON(t, screen)})
			}
			rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, soh779NoFooterScreen)})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
			if exit != nil {
				t.Fatalf("exit=%+v out=%q stderr=%q, want ready", exit, out, stderr)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("not ready: %s", out)
			}
			if soh779CountCalls(calls, "kill") != 0 || soh779CountCalls(calls, "rm") != 0 {
				t.Fatalf("ready spawn closed the worker: %v", calls)
			}
			_ = rosterRow(t, state, "sX")
		})
	}
}

// TestSoh779SkipsProofWhenTimeoutZero is SOH-779 E2 (second clause):
// pi_ready_timeout_ms=0 turns the proof off — even a screen that never shows
// the footer stays ready, and the proof spends no screen read at all.
func TestSoh779SkipsProofWhenTimeoutZero(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	env["SOHO_PI_READY_TIMEOUT_MS"] = "0"
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
	if exit != nil {
		t.Fatalf("exit=%+v out=%q stderr=%q, want ready", exit, out, stderr)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("not ready: %s", out)
	}
	// Exactly the start read: the proof off means no proof read.
	if reads := soh779CountCalls(calls, "read"); reads != 1 {
		t.Fatalf("reads=%d, want only the start read: %v", reads, calls)
	}
	if soh779CountCalls(calls, "kill") != 0 || soh779CountCalls(calls, "rm") != 0 {
		t.Fatalf("proof off closed the worker: %v", calls)
	}
	_ = rosterRow(t, state, "sX")
}

// TestSoh779PassesWhenFooterAlreadyVisible is SOH-779 decision 3: a footer
// already visible passes at once — the screen the start already read decides
// and the proof spends no new read, under the default deadline.
func TestSoh779PassesWhenFooterAlreadyVisible(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, soh779FooterScreen)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
	if exit != nil {
		t.Fatalf("exit=%+v out=%q stderr=%q, want ready", exit, out, stderr)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("not ready: %s", out)
	}
	if reads := soh779CountCalls(calls, "read"); reads != 1 {
		t.Fatalf("reads=%d, want the start read only: %v", reads, calls)
	}
	if soh779CountCalls(calls, "kill") != 0 || soh779CountCalls(calls, "rm") != 0 {
		t.Fatalf("visible footer closed the worker: %v", calls)
	}
	_ = rosterRow(t, state, "sX")
}

// TestSoh779FooterFixturePassesAtOnce is the correction round's fixture
// proof (decision 5): the ready-path fixture screens the existing pi
// startup tests now carry — prior content plus the pi footer line, with no
// thinking level — pass the readiness proof at once. The screen the start
// already read decides, so the proof spends no read and no poll wait, under
// the default deadline.
func TestSoh779FooterFixturePassesAtOnce(t *testing.T) {
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "pi")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"worker"}, ctx, env, cwd, newFakeSpawnRPCConn())
	if exit != nil {
		t.Fatalf("exit=%+v out=%q stderr=%q, want ready", exit, out, stderr)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("not ready: %s", out)
	}
	// Every poll of the wait spends a screen read, so the start read only
	// proves the proof passed at once — without a poll wait.
	if reads := soh779CountCalls(calls, "read"); reads != 1 {
		t.Fatalf("reads=%d, want the start read only: %v", reads, calls)
	}
	if soh779CountCalls(calls, "kill") != 0 || soh779CountCalls(calls, "rm") != 0 {
		t.Fatalf("ready spawn closed the worker: %v", calls)
	}
	_ = rosterRow(t, state, "sX")
}

// TestSoh779LegacyTransportUnchanged is SOH-779 decision 3: the legacy
// transport never runs the proof — a legacy pi without the footer keeps its
// ready result.
func TestSoh779LegacyTransportUnchanged(t *testing.T) {
	f := piSpawnFixture(t, fakecli.Rule{Argv: piVisibleReadArgv("worker"), Stdout: "working\n"})
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want the legacy ready path unchanged", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"status": "ready"`) {
		t.Fatalf("not ready: %s", stdout)
	}
}
