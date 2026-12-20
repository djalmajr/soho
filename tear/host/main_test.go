package main

// The host's own tests (SOH-853, SOH-858): close's fallback path over the
// real fake core (the live record's child and supervisor gone when close
// returns, the finished record's supervisor gone by verified identity, an
// unverified pid never signalled) and the roster release act's verdict over
// the handler path with a failing dependency. Every child environment here
// is built through testutil.CleanEnv (the internal/archtest environment
// boundary) by the shared launch helpers.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------------------------
// Close's fallback path (SOH-853).

// TestCloseFallbackWaitsForWakeChildren holds SOH-853's live-record rule on
// the supported fallback paths — no fake hc built, and the fake hc's kill
// failing: close signals the wake child and its supervisor and then waits,
// bounded, for both to leave the process table, so nothing of the trial
// outlives close. The probe that found the defect recorded both processes
// alive immediately after close on exactly these variants.
func TestCloseFallbackWaitsForWakeChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	for _, mode := range []string{"no_fakehc", "failing_kill"} {
		t.Run(mode, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "fakehc.log")
			core := t.TempDir()
			argv := []string{"/bin/sh", "-c", "echo child-ran; sleep 30"}
			stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", wakeRunParamsRaw(t, "wake-w0", argv))
			if code, _, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json"); code != 0 {
				t.Fatalf("connect exited %d", code)
			}
			waitFor(t, "the child's pid", func() bool {
				rec, ok := coreRecordOf(core, "wake-w0")
				return ok && rec.State == "live" && rec.Pid > 0
			})
			rec, _ := coreRecordOf(core, "wake-w0")
			supPid := supervisorSidecarPid(t, core, "wake-w0")
			h := &host{hcBin: bin}
			if mode == "no_fakehc" {
				h.hcBin = ""
			} else {
				// The fake kill fails: a stand-in for the fake hc that
				// refuses every command, so close falls back to its own
				// signals exactly as it does when the kill errors.
				script := filepath.Join(t.TempDir(), "refusing-hc")
				if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				h.hcBin = script
			}
			h.trial = &trial{coreDir: core}
			h.closeTrial()
			if processAlive(rec.Pid) || processAlive(supPid) {
				t.Fatalf("close returned with child alive=%v supervisor alive=%v (mode %s)", processAlive(rec.Pid), processAlive(supPid), mode)
			}
		})
	}
}

// TestCloseFinishedRecordSupervisorGone holds SOH-853's finished-record rule
// on the fallback path: a finished record's supervisor may still be exiting,
// and close answers only once it is gone — signalled by its verified
// identity, the lock it holds. The lingering window here is the fake core's
// own (the supervisor held 1.5 s past its finished record).
func TestCloseFinishedRecordSupervisorGone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	supPid := startFinishedLingering(t, bin, log, core)
	h := &host{hcBin: ""} // the fallback: no fake hc to kill with
	h.trial = &trial{coreDir: core}
	h.closeTrial()
	if processAlive(supPid) {
		t.Fatalf("close returned while the finished record's supervisor (pid %d) was alive", supPid)
	}
}

// TestCloseUnverifiedSupervisorNotSignalled holds SOH-853's identity rule: a
// finished record whose sidecar names a live process that holds no lock —
// a record written without a verified supervisor — is never signalled. The
// pid may belong to any process by now, so close leaves it and the signal
// seam records nothing.
func TestCloseUnverifiedSupervisorNotSignalled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the unverified stand-in runs sleep; Windows has no such program here (SOH-848)")
	}
	original := killProcess
	var signaled []*os.Process
	killProcess = func(p *os.Process) error {
		signaled = append(signaled, p)
		return nil
	}
	t.Cleanup(func() { killProcess = original })
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatalf("start the unverified stand-in: %v", err)
	}
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	core := t.TempDir()
	if err := os.MkdirAll(filepath.Join(core, "terminals"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{"name": "wake-orphan", "state": "finished", "pid": 0})
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-orphan.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	// The sidecar names a live process; no lock file stands behind it.
	if err := os.WriteFile(filepath.Join(core, "terminals", "wake-orphan.sup"), []byte(itoa(other.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &host{hcBin: ""}
	h.trial = &trial{coreDir: core}
	h.closeTrial()
	if len(signaled) != 0 {
		t.Fatalf("close signalled %d process(es) without a verified supervisor, want none", len(signaled))
	}
	if !processAlive(other.Process.Pid) {
		t.Fatalf("close ended the unverified pid %d", other.Process.Pid)
	}
}

// ---------------------------------------------------------------------------------------------
// The roster release act's verdict (SOH-858).

// TestRosterReleaseFailureIsPlainAssertion holds SOH-858: a roster release —
// the handler path the roster trial runs, always in the closing form — that
// exits nonzero is a plain named assertion, never an OK reply, with the one
// input the product genuinely answers differently: a name this trial never
// spawned while no session state directory stands is refused before the
// worker lifecycle lock (exit 3, internal/cli/release.go:297-303, SOH-854),
// so exactly 3 is the expected answer there, and no other code (the old
// lock failure 4 and the vacuous 0 included) passes. Once a spawn has created the session directory the same
// never-spawned release reaches the product's not-in-roster refusal (exit 3,
// internal/cli/release.go:306-312), and the working refusal of the closing
// form (exit 3) stays expected for a rostered name, whose successful release
// (exit 0) records it. The suppression mutant (accept any nonzero again)
// turns the failing replies OK and this test fails; the over-strict mutants
// (refuse the exit the product gives in either state) fail the expected
// cases; the state-blind mutant (expect exactly 3 with or without the session state)
// fails the in-state refusal cases.
func TestRosterReleaseFailureIsPlainAssertion(t *testing.T) {
	// Fresh trial: no spawn ever ran and no session state directory stands —
	// the CI shape where the release is the trial's first act.
	for _, tc := range []struct {
		code   int
		assert string // the named assertion the reply must carry ("" = OK)
	}{
		{3, ""},
		{4, "act-release-failed"},
		{25, "act-release-failed"},
		{0, "act-release-failed"},
	} {
		h := fakeSohoHost(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"roster"`),
		}}); err != nil {
			t.Fatal(err)
		}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": "soh823-w0"})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		if tc.assert != "" {
			if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != tc.assert {
				t.Fatalf("fresh-trial release exit %d = %+v, want the %q assertion", tc.code, reply, tc.assert)
			}
		} else if !reply.OK {
			t.Fatalf("fresh-trial release exit %d = %+v, want the product's answer to stay OK", tc.code, reply)
		}
		if slices.Contains(h.trial.released, "soh823-w0") {
			t.Fatalf("fresh-trial release exit %d recorded the release, want nothing recorded", tc.code)
		}
		// The settle and the check hold over the roster the act left: the
		// never-spawned name was never rostered, live or released.
		if reply, _ := h.handle(Request{ID: 3, Op: "settle", Raw: map[string]json.RawMessage{"node": json.RawMessage(`"soho"`)}}); !reply.OK {
			t.Fatalf("settle after fresh-trial release exit %d: %+v", tc.code, reply)
		}
		if reply, _ := h.handle(Request{ID: 4, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
			t.Fatalf("check after fresh-trial release exit %d: %+v", tc.code, reply)
		}
		h.closeTrial()
	}
	// Session state in place: one successful spawn — the fake creates the
	// session directory the product's spawn writes — stands before each act.
	for _, tc := range []struct {
		name   string
		code   int
		assert string // the named assertion the reply must carry ("" = OK)
		record bool   // whether the release is recorded
	}{
		{"soh823-w0", 0, "", true},  // the rostered name releases for real
		{"soh823-w0", 3, "", false}, // the working refusal: OK, name stays live
		{"soh823-w3", 3, "", false}, // never spawned, state stands: not-in-roster
		{"soh823-w3", 4, "act-release-failed", false},
		{"soh823-w3", 25, "act-release-failed", false},
	} {
		h := fakeSohoHostSpawnFirst(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"roster"`),
		}}); err != nil {
			t.Fatal(err)
		}
		spawn, _ := json.Marshal(map[string]any{"op": "spawn", "name": "soh823-w0"})
		if reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": spawn,
		}}); !reply.OK || !slices.Contains(h.trial.live, "soh823-w0") {
			t.Fatalf("spawn before the %q release = %+v live=%v, want OK and the name rostered", tc.name, reply, h.trial.live)
		}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": tc.name})
		reply, _ := h.handle(Request{ID: 3, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		switch {
		case tc.assert != "":
			if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != tc.assert {
				t.Fatalf("in-state release %s exit %d = %+v, want the %q assertion", tc.name, tc.code, reply, tc.assert)
			}
			if slices.Contains(h.trial.released, tc.name) {
				t.Fatalf("in-state release %s exit %d recorded the release, want nothing recorded", tc.name, tc.code)
			}
		case tc.record:
			if !reply.OK || !slices.Contains(h.trial.released, tc.name) {
				t.Fatalf("exit 0 release %s = %+v released %v, want OK and the name recorded", tc.name, reply, h.trial.released)
			}
		default:
			// The product's expected refusal: an OK reply over the state
			// the act left unchanged.
			if !reply.OK {
				t.Fatalf("in-state release %s exit %d = %+v, want the expected refusal to stay OK", tc.name, tc.code, reply)
			}
			if slices.Contains(h.trial.released, tc.name) {
				t.Fatalf("the refusal recorded the release: %v", h.trial.released)
			}
		}
		// The settle and the check hold over the roster the act left.
		if reply, _ := h.handle(Request{ID: 4, Op: "settle", Raw: map[string]json.RawMessage{"node": json.RawMessage(`"soho"`)}}); !reply.OK {
			t.Fatalf("settle after in-state release %s exit %d: %+v", tc.name, tc.code, reply)
		}
		if reply, _ := h.handle(Request{ID: 5, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
			t.Fatalf("check after in-state release %s exit %d: %+v", tc.name, tc.code, reply)
		}
		h.closeTrial()
	}
}

// TestTrialEnvScrubsWindowsHomeAndCacheRoots holds F3 through trial.env:
// the parent's Windows home/cache roots, including different casing, never
// reach a child; each root is replaced by a path below the trial directory.
func TestTrialEnvScrubsWindowsHomeAndCacheRoots(t *testing.T) {
	root := t.TempDir()
	previous := theHost
	theHost = &host{root: root, tmp: filepath.Join(root, ".tmp", "soh823")}
	defer func() { theHost = previous }()
	dir := filepath.Join(root, "state-fixture")
	tr := &trial{
		dir: dir, stateDir: filepath.Join(dir, "state"), coreDir: filepath.Join(dir, "fakecore"),
		homeDir: filepath.Join(dir, "home"), tmpHome: filepath.Join(dir, "tmp"), projDir: filepath.Join(dir, "proj"),
	}
	parentValues := map[string]string{}
	for _, name := range []string{"LOCALAPPDATA", "USERPROFILE", "APPDATA"} {
		parent := filepath.Join(root, "parent-"+name)
		parentValues[name] = parent
		t.Setenv(name, parent)
		t.Setenv(strings.ToLower(name), parent+"-lower")
	}
	env := tr.env()
	wantValues := map[string]string{
		"LOCALAPPDATA": filepath.Join(tr.homeDir, "AppData", "Local"),
		"USERPROFILE":  tr.homeDir,
		"APPDATA":      filepath.Join(tr.homeDir, "AppData", "Roaming"),
	}
	for _, name := range []string{"LOCALAPPDATA", "USERPROFILE", "APPDATA"} {
		var values []string
		for _, kv := range env {
			key, value, _ := strings.Cut(kv, "=")
			if strings.EqualFold(key, name) {
				values = append(values, value)
			}
		}
		if len(values) != 1 {
			t.Fatalf("trial env holds %d %s entries, want one replacement: %v", len(values), name, values)
		}
		if values[0] != wantValues[name] {
			t.Fatalf("trial env %s=%q, want exact %q", name, values[0], wantValues[name])
		}
		rel, err := filepath.Rel(dir, values[0])
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			t.Fatalf("trial env %s=%q is not under %s (rel %q, err %v)", name, values[0], dir, rel, err)
		}
		for _, parent := range []string{parentValues[name], parentValues[name] + "-lower"} {
			if values[0] == parent {
				t.Fatalf("trial env retained parent %s=%q", name, parent)
			}
		}
	}
}

// fakeSohoHostSpawnFirst is fakeSohoHost for the spawn-then-release shape:
// the script admits the spawn (exit 0) and writes the two side effects the
// product's spawn leaves and the trial's check reads — the session state
// directory under SOHO_STATE_DIR and the name's roster row — then answers a
// successful release (exit 0) by dropping the name's row, as the product
// does, and every other invocation with code. The act runs through the real
// handler path (open → spawn act → release act) with a failing dependency.
func fakeSohoHostSpawnFirst(t *testing.T, code int) *host {
	t.Helper()
	h := &host{tmp: t.TempDir()}
	script := filepath.Join(h.tmp, "spawn-then-soho")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"spawn\" ]; then\n" +
		"  mkdir -p \"$SOHO_STATE_DIR/fake-session\"\n" +
		"  printf '%s\\n' \"$6\" >> \"$SOHO_STATE_DIR/fake-session/agents.tsv\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"release\" ] && [ \"" + itoa(code) + "\" = \"0\" ]; then\n" +
		"  f=\"$SOHO_STATE_DIR/fake-session/agents.tsv\"\n" +
		"  if [ -f \"$f\" ]; then\n" +
		"    grep -vx \"$2\" \"$f\" > \"$f.tmp\" || true\n" +
		"    mv \"$f.tmp\" \"$f\"\n" +
		"  fi\n" +
		"fi\n" +
		"exit " + itoa(code) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	h.sohoBin = script
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	return h
}
