// The reopen model's Go tests (SOH-823 stage 5b): the invariants through
// checkReopen — the NoReopenGap known bug (SOH-857) raised only over the
// failed-replacement boundary, the refusal the product gives an unrostered
// name, the replacement's identity and the failed replacement's lifetime —
// the known-bug wire the handler answers, the choices offering and the
// fake core's failure injection through the real built fakehc binary.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------------------------
// The invariants.

// TestReopenGapIsTheKnownBug holds the defect's shape: a reopen of a
// rostered worker whose replacement spawn failed leaves the name rostered
// by neither row, and the check raises it as the declared known bug
// NoReopenGap with issue SOH-857 (E3.3). This is the mutation kill for
// dropping the NoReopenGap check: without it the facts come back clean.
func TestReopenGapIsTheKnownBug(t *testing.T) {
	name, message, _, observed, known, issue := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 1, ReplacementFailed: true, RosterAfter: []string{"soh823-r1"}, SpawnsAfter: 1},
	}})
	if name != reopenKnownBug || !known || issue != reopenKnownIssue {
		t.Fatalf("checkReopen = (%q, known=%v, issue=%q), want (%q, true, %q)", name, known, issue, reopenKnownBug, reopenKnownIssue)
	}
	if message == "" {
		t.Fatal("the known bug carries no message")
	}
	if len(observed.([]string)) != 1 {
		t.Fatalf("observed = %v, want the roster after the reopen", observed)
	}
}

// TestReopenGapWithReplacementSucceedingFailsPlainly holds the other
// direction: a lost name with the replacement succeeding is not the known
// defect — it fails plainly, never masked. The mutation "the failure is
// always the known bug" dies here.
func TestReopenGapWithReplacementSucceedingFailsPlainly(t *testing.T) {
	name, _, _, _, known, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 0, RosterAfter: []string{}, SpawnsAfter: 1},
	}})
	if name != "no-reopen-gap" || known {
		t.Fatalf("checkReopen = (%q, known=%v), want (no-reopen-gap, false)", name, known)
	}
}

// TestReopenHoldsWhenRowKept is the control: the same failed replacement
// with the name still rostered (the fixed product keeps the old row across
// the window) holds NoReopenGap — nothing fails, and the known bug is not
// raised.
func TestReopenHoldsWhenRowKept(t *testing.T) {
	name, _, _, _, known, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 1, ReplacementFailed: true, RosterAfter: []string{"soh823-r0", "soh823-r1"}, SpawnsAfter: 1},
	}})
	if name != "" || known {
		t.Fatalf("checkReopen = (%q, known=%v), want clean", name, known)
	}
}

// TestReopenRefusalExpected holds E3.2 and the boundary: a reopen of a name
// the roster does not hold is refused by the product (exit 3) and rostered
// by nothing. A refusal that answers another code, or that rostered the
// name anyway, fails.
func TestReopenRefusalExpected(t *testing.T) {
	if name, _, _, _, _, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r2", Op: "reopen", Exit: reopenRefusedExit, Refusal: true, RosterAfter: []string{}},
	}}); name != "" {
		t.Fatalf("the refused reopen failed as %q, want clean", name)
	}
	for _, ev := range []reopenEvent{
		{Name: "soh823-r2", Op: "reopen", Exit: 0, Refusal: true, RosterAfter: []string{}},
		{Name: "soh823-r2", Op: "reopen", Exit: reopenRefusedExit, Refusal: true, RosterAfter: []string{"soh823-r2"}},
	} {
		name, _, _, _, _, _ := checkReopen(reopenFacts{Events: []reopenEvent{ev}})
		if name != "reopen-refusal" {
			t.Fatalf("refusal event %+v failed as %q, want reopen-refusal", ev, name)
		}
	}
}

// TestReopenReplacementIdentity holds the identity risk marker: a reopen
// whose replacement succeeded is matched by name and a new terminal — the
// fake core's registration count rose (the replacement's own) and its
// record is live again.
func TestReopenReplacementIdentity(t *testing.T) {
	if name, _, _, _, _, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 0, RosterAfter: []string{"soh823-r0"}, SpawnsAfter: 2, CoreLive: true},
	}}); name != "" {
		t.Fatalf("the replaced reopen failed as %q, want clean", name)
	}
	// The old terminal only: the replacement never registered.
	name, _, _, _, _, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 0, RosterAfter: []string{"soh823-r0"}, SpawnsAfter: 1, CoreLive: true},
	}})
	if name != "reopen-replacement" {
		t.Fatalf("checkReopen = %q, want reopen-replacement", name)
	}
	// A registration with no live record behind it.
	name, _, _, _, _, _ = checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 0, RosterAfter: []string{"soh823-r0"}, SpawnsAfter: 2, CoreLive: false},
	}})
	if name != "reopen-replacement" {
		t.Fatalf("checkReopen = %q, want reopen-replacement", name)
	}
}

// TestReopenNoLiveBehindFailedReplacement holds the lifetime risk marker:
// a failed replacement leaves no live fake terminal behind the name.
func TestReopenNoLiveBehindFailedReplacement(t *testing.T) {
	name, _, _, _, _, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 1, ReplacementFailed: true, RosterAfter: []string{"soh823-r0"}, SpawnsAfter: 1, CoreLive: true},
	}})
	if name != "reopen-no-live-behind" {
		t.Fatalf("checkReopen = %q, want reopen-no-live-behind", name)
	}
}

// TestReopenActSpawnFailureIsPlainAssertion holds F1.1: a spawn act the
// model expects to succeed that exits nonzero is a named plain assertion,
// never an OK reply — with every spawn failing the trial fails instead of
// passing vacuously. The control keeps exit 0 OK.
func TestReopenActSpawnFailureIsPlainAssertion(t *testing.T) {
	if got := reopenActVerdict("spawn", true, 1, false); got != "act-spawn-failed" {
		t.Fatalf("verdict(spawn, exit 1) = %q, want act-spawn-failed", got)
	}
	if got := reopenActVerdict("spawn", true, 0, false); got != "" {
		t.Fatalf("verdict(spawn, exit 0) = %q, want OK", got)
	}
}

// TestReopenActReleaseFailureIsPlainAssertion holds the release act's
// contract through the handler path the reopen trial runs (the review's
// follow-up): the trial releases a freshly spawned worker, and the product's
// working refusal of the closing form — a still working worker with no
// report on disk (exit 3, internal/cli/release.go:358-364) — is the
// expected reply the model keeps, recorded as the act's evidence. Every
// other nonzero (exit 4 and its kind) is the plain assertion
// act-release-failed, never an OK reply, and records nothing; a successful
// release (exit 0) records the act too. The suppression mutant (fail exit 3
// again) turns the refusal reply into the assertion and this test fails;
// the widening mutant (accept any nonzero) turns the exit-4 reply OK and
// this test fails.
func TestReopenActReleaseFailureIsPlainAssertion(t *testing.T) {
	for _, tc := range []struct {
		code   int
		assert string // the named assertion the reply must carry ("" = OK)
		record bool   // whether the act's evidence records the run
	}{
		{3, "", true},
		{4, "act-release-failed", false},
		{25, "act-release-failed", false},
		{0, "", true},
	} {
		h := fakeSohoHost(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"reopen"`),
		}}); err != nil {
			t.Fatal(err)
		}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": "soh823-r0"})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		switch {
		case tc.assert != "":
			if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != tc.assert {
				t.Fatalf("reopen release exit %d = %+v, want the %q assertion", tc.code, reply, tc.assert)
			}
		case !reply.OK:
			t.Fatalf("reopen release exit %d = %+v, want the expected reply to stay OK", tc.code, reply)
		}
		events := h.trial.reopen.events
		if tc.record {
			if len(events) != 1 || events[0].Op != "release" || events[0].Exit != tc.code {
				t.Fatalf("reopen release exit %d recorded %+v, want one release event carrying the exit", tc.code, events)
			}
		} else if len(events) != 0 {
			t.Fatalf("reopen release exit %d recorded %+v, want nothing recorded", tc.code, events)
		}
		h.closeTrial()
	}
}

// TestReopenActVerdictExpectedNonzeroStaysOK holds the two nonzero exits
// the model expects (the F1.3 boundary of the contract): the product's
// refusal of an unrostered reopen (exit 3) and the rostered reopen whose
// replacement spawn failed (the SOH-857 known-bug boundary, raised by the
// check). A rostered reopen that failed outside both — the release half
// itself failing — is a plain assertion.
func TestReopenActVerdictExpectedNonzeroStaysOK(t *testing.T) {
	if got := reopenActVerdict("reopen", false, reopenRefusedExit, false); got != "" {
		t.Fatalf("the refused reopen answered %q, want OK", got)
	}
	if got := reopenActVerdict("reopen", true, 1, true); got != "" {
		t.Fatalf("the known-bug reopen answered %q, want OK (the check raises it)", got)
	}
	if got := reopenActVerdict("reopen", true, 1, false); got != "act-reopen-failed" {
		t.Fatalf("the unexpected reopen failure answered %q, want act-reopen-failed", got)
	}
}

// TestReopenGapWithLiveTerminalIsPlainLifetimeFailure holds F3/E3: the
// review's lifetime probe — the empty roster after a failed replacement
// with a live terminal in the fake core — is the plain
// reopen-no-live-behind failure, checked before the known-bug return so a
// live terminal behind the gap is never masked.
func TestReopenGapWithLiveTerminalIsPlainLifetimeFailure(t *testing.T) {
	name, _, _, _, known, _ := checkReopen(reopenFacts{Events: []reopenEvent{
		{Name: "soh823-r0", Op: "reopen", Exit: 1, ReplacementFailed: true, RosterAfter: []string{}, SpawnsAfter: 1, CoreLive: true},
	}})
	if name != "reopen-no-live-behind" || known {
		t.Fatalf("checkReopen = (%q, known=%v), want (reopen-no-live-behind, false)", name, known)
	}
}

// TestReopenChoicesOfferFromRoster holds the offering: an empty roster gets
// spawns and the refused reopen only; a rostered name gets its release and
// both reopens (the replacement succeeding and failing); a released name is
// back to spawns and the refusal.
func TestReopenChoicesOfferFromRoster(t *testing.T) {
	m := newReopenModel()
	ops := func(choices []any) []string {
		out := []string{}
		for _, c := range choices {
			a := c.(map[string]any)["action"].(map[string]any)
			out = append(out, a["op"].(string))
		}
		return out
	}
	for _, op := range ops(m.choices(nil)) {
		if op != "spawn" && op != "reopen" {
			t.Fatalf("the empty roster offers %q, want spawn or the refused reopen", op)
		}
	}
	live := []string{"soh823-r1"}
	seen := map[string]bool{}
	for _, op := range ops(m.choices(live)) {
		seen[op] = true
	}
	if !seen["release"] || !seen["reopen"] || !seen["spawn"] {
		t.Fatalf("the rostered trial offers %v, want spawn, release and reopen", seen)
	}
	// The rostered name's reopens carry both replacement outcomes.
	failTrue, failFalse := false, false
	for _, c := range m.choices(live) {
		a := c.(map[string]any)["action"].(map[string]any)
		if a["op"] == "reopen" && a["name"] == "soh823-r1" {
			if fail, ok := a["fail"].(bool); ok && fail {
				failTrue = true
			} else {
				failFalse = true
			}
		}
	}
	if !failTrue || !failFalse {
		t.Fatal("the rostered name's reopens must offer both the failing and the succeeding replacement")
	}
}

// TestReopenSpawnCount reads the fake core's registration counter: absent
// is zero, one registration is one, a re-registration two; a malformed
// counter is zero, never a panic.
func TestReopenSpawnCount(t *testing.T) {
	dir := t.TempDir()
	if n := reopenSpawnCount(dir, "w0"); n != 0 {
		t.Fatalf("absent counter = %d, want 0", n)
	}
	if err := os.MkdirAll(filepath.Join(dir, "spawns"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spawns", "w0"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := reopenSpawnCount(dir, "w0"); n != 1 {
		t.Fatalf("counter = %d, want 1", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "spawns", "w1"), []byte("not-a-number\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := reopenSpawnCount(dir, "w1"); n != 0 {
		t.Fatalf("malformed counter = %d, want 0", n)
	}
}

// ---------------------------------------------------------------------------------------------
// The handler wiring and the known-bug wire.

// TestReopenOpenTrial holds the reopen wiring through the handler: open
// builds the trial with its model, a planted bug is refused (the test
// declares none), the empty trial offers spawns and refusals, check before
// any action is clean and settle reports the empty roster.
func TestReopenOpenTrial(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, err := h.handle(Request{ID: 2, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"reopen"`),
	}})
	if err != nil || !reply.OK {
		t.Fatalf("open = %+v err=%v", reply, err)
	}
	if h.trial == nil || h.trial.kind != reopenTestID || h.trial.reopen == nil {
		t.Fatalf("open built %+v", h.trial)
	}
	h.closeTrial()
	// A planted bug is refused: the reopen test carries none (no trial is
	// open, so the refusal is the bug's, not the open guard's).
	reply, _ = h.handle(Request{ID: 3, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"reopen"`),
		"bug":  json.RawMessage(`"stale-roster"`),
	}})
	if reply.OK || !strings.Contains(reply.Error.Message, "plants no bug") {
		t.Fatal("open admitted a bug the reopen test does not plant")
	}

	// A fresh trial: choices before any action, check clean, settle empty.
	reply, _ = h.handle(Request{ID: 4, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"reopen"`),
	}})
	if !reply.OK {
		t.Fatalf("open = %+v", reply)
	}
	reply, _ = h.handle(Request{ID: 5, Op: "choices", Raw: map[string]json.RawMessage{}})
	choices, ok := reply.Result.(map[string]any)["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("choices = %v", reply.Result)
	}
	for _, c := range choices {
		if op := c.(map[string]any)["action"].(map[string]any)["op"]; op != "spawn" && op != "reopen" {
			t.Fatalf("the empty trial offers %v", op)
		}
	}
	reply, _ = h.handle(Request{ID: 6, Op: "check", Raw: map[string]json.RawMessage{}})
	if !reply.OK {
		t.Fatalf("check before any action = %+v", reply.Error)
	}
	reply, _ = h.handle(Request{ID: 7, Op: "settle", Raw: map[string]json.RawMessage{"node": json.RawMessage(`"soho"`)}})
	if names := stringList(reply.Result.(map[string]any)["names"]); len(names) != 0 {
		t.Fatalf("settle = %v, want the empty roster", reply.Result)
	}
	h.closeTrial()
}

// TestReopenCheckAnswersTheKnownBugWire holds the wire the handler answers
// a known-bug fact with: an assert-kind failure carrying knownBug true and
// the issue SOH-857 — the fields tear's mask reads. The mutation "the wire
// drops knownBug" (the suite would go red on the defect) dies here.
func TestReopenCheckAnswersTheKnownBugWire(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"reopen"`),
	}}); err != nil {
		t.Fatal(err)
	}
	h.trial.reopen.events = append(h.trial.reopen.events, reopenEvent{
		Name: "soh823-r0", Op: "reopen", Exit: 1, ReplacementFailed: true,
		RosterAfter: []string{}, SpawnsAfter: 1,
	})
	reply, _ := h.handle(Request{ID: 2, Op: "check", Raw: map[string]json.RawMessage{}})
	if reply.OK || reply.Error == nil || reply.Error.Kind != "assert" || reply.Error.Failure == nil {
		t.Fatalf("check = %+v, want an assert failure", reply)
	}
	f := reply.Error.Failure
	if !f.KnownBug || f.Issue != reopenKnownIssue || f.Name != reopenKnownBug {
		t.Fatalf("failure = %+v, want knownBug true, issue %s, name %s", f, reopenKnownIssue, reopenKnownBug)
	}
	// The wire carries the fields exactly as the reference decoder reads
	// them: knownBug true, the issue, and nothing invented beside them.
	body, err := json.Marshal(reply.Error)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"knownBug":true`) || !strings.Contains(string(body), `"issue":"SOH-857"`) {
		t.Fatalf("failure wire = %s, want knownBug and issue", body)
	}
	h.closeTrial()
}

// TestTrialEnvDropsInheritedFakehcKnobs holds F2/E2: every FAKEHC_*/
// FAKECORE_ key the host inherited is scrubbed from the trial environment —
// the fake core's knobs are the trial's own. Each subtest is one class
// variant of the finding (F2.1 the reopen-only failure knob, F2.2 the
// registration knob, F2.3 the other fake keys): with all of them in the
// host's environment, a wake trial inherits none and a reopen trial inherits
// none while keeping the registration knob the trial itself sets.
func TestTrialEnvDropsInheritedFakehcKnobs(t *testing.T) {
	value := func(env []string, key string) (string, bool) {
		prefix := key + "="
		for _, kv := range env {
			if strings.HasPrefix(kv, prefix) {
				return strings.TrimPrefix(kv, prefix), true
			}
		}
		return "", false
	}
	// The inherited values tell an inherited knob from the trial's own: the
	// registration knob is inherited as "0" and the trial sets "1", so a
	// leak is a wrong value, never a missing key.
	t.Setenv("FAKEHC_FAIL_REOPEN_SPAWN", "1")
	t.Setenv("FAKEHC_REGISTER_SPAWNS", "0")
	t.Setenv("FAKEHC_EXIT_DELAY_MS", "9")
	t.Setenv("FAKEHC_LOG", "/inherited/fakehc.log")
	t.Setenv("FAKECORE_DIR", "/inherited/core")
	h := &host{tmp: t.TempDir()}
	previous := theHost
	theHost = h
	defer func() { theHost = previous }()
	openEnv := func(kind string) []string {
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"` + kind + `"`),
		}}); err != nil {
			t.Fatal(err)
		}
		env := h.trial.env()
		return env
	}
	t.Run("fail_reopen_spawn_knob_is_never_inherited", func(t *testing.T) {
		for _, kind := range []string{wakeTestID, reopenTestID} {
			env := openEnv(kind)
			if v, ok := value(env, "FAKEHC_FAIL_REOPEN_SPAWN"); ok {
				t.Fatalf("the %s trial inherited the reopen-only knob: %s", kind, v)
			}
			h.closeTrial()
		}
	})
	t.Run("register_spawns_knob_is_the_trial_s_own", func(t *testing.T) {
		for _, kind := range []string{wakeTestID, reopenTestID} {
			env := openEnv(kind)
			v, ok := value(env, "FAKEHC_REGISTER_SPAWNS")
			wantOwn := kind == reopenTestID
			if ok != wantOwn || (wantOwn && v != "1") {
				t.Fatalf("the %s trial's FAKEHC_REGISTER_SPAWNS = %q (ok %v), want ok %v with the trial's own value 1, never the inherited 0", kind, v, ok, wantOwn)
			}
			h.closeTrial()
		}
	})
	t.Run("other_fakehc_keys_are_never_inherited", func(t *testing.T) {
		for _, kind := range []string{wakeTestID, reopenTestID} {
			env := openEnv(kind)
			if v, ok := value(env, "FAKEHC_EXIT_DELAY_MS"); ok {
				t.Fatalf("the %s trial inherited FAKEHC_EXIT_DELAY_MS: %s", kind, v)
			}
			if v, ok := value(env, "FAKECORE_DIR"); !ok || v != h.trial.coreDir {
				t.Fatalf("the %s trial's FAKECORE_DIR = %q (ok %v), want the trial's own %q", kind, v, ok, h.trial.coreDir)
			}
			if v, ok := value(env, "FAKEHC_LOG"); !ok || v != filepath.Join(h.trial.dir, "fakehc.log") {
				t.Fatalf("the %s trial's FAKEHC_LOG = %q (ok %v), want the trial's own", kind, v, ok)
			}
			h.closeTrial()
		}
	})
}

// TestReopenActRejectsNamesOutsidePool holds the pool boundary through the
// handler: an action naming a worker outside the pool is a defect, never a
// command.
func TestReopenActRejectsNamesOutsidePool(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"reopen"`),
	}}); err != nil {
		t.Fatal(err)
	}
	action, _ := json.Marshal(map[string]any{"op": "spawn", "name": "somebody-else"})
	reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
		"node":   json.RawMessage(`"soho"`),
		"action": action,
	}})
	if reply.OK {
		t.Fatal("act admitted a name outside the pool")
	}
	h.closeTrial()
}

// ---------------------------------------------------------------------------------------------
// The fake core's failure injection.

// TestFakehcReopenSpawnKnob drives the injection through the real fakehc
// binary: with FAKEHC_FAIL_REOPEN_SPAWN the worker-shaped terminal.run is
// refused (the RPC error kind, no record, no counter) and without it the
// spawn registers — the counter counting the reopen replacement's own
// registration up.
func TestFakehcReopenSpawnKnob(t *testing.T) {
	fakehcExtraEnv = []string{"FAKEHC_REGISTER_SPAWNS=1"}
	t.Cleanup(func() { fakehcExtraEnv = nil })
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	spawnParams, err := json.Marshal(map[string]any{
		"argv": []string{"/bin/sh", "-c", "echo worker"}, "caller": "t-caller", "cwd": t.TempDir(),
		"env": map[string]string{"SOHO_TRANSPORT": "hc"}, "labels": map[string]string{"soho.session": "tear-fake-session"},
		"name": "soh823-r0", "no_notify": true, "outlive_parent": true, "wait": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The knob on: the replacement is refused before any record changes.
	fakehcExtraEnv = append(fakehcExtraEnv, "FAKEHC_FAIL_REOPEN_SPAWN=1")
	stdin := connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(spawnParams))
	_, stdout, _ := runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"kind":"fakehc-spawn-failed"`) {
		t.Fatalf("knobbed spawn answer = %q, want the refusal", stdout)
	}
	if _, ok := coreRecordOf(core, "soh823-r0"); ok {
		t.Fatal("the refused spawn left a record behind")
	}
	if n := reopenSpawnCount(core, "soh823-r0"); n != 0 {
		t.Fatalf("the refused spawn counted %d registrations, want 0", n)
	}
	// The knob off: the spawn registers, and the reopen replacement's own
	// registration counts up (the identity: name and a new terminal).
	fakehcExtraEnv = fakehcExtraEnv[:len(fakehcExtraEnv)-1]
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(spawnParams))
	_, stdout, _ = runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"address":"soh823-r0"`) {
		t.Fatalf("spawn answer = %q, want the address", stdout)
	}
	if n := reopenSpawnCount(core, "soh823-r0"); n != 1 {
		t.Fatalf("first registration = %d, want 1", n)
	}
	// kill ends the old terminal (the release half), the replacement
	// re-registers the name: the counter reads the new allocation.
	if code, _, _ := runFakehcCore(t, bin, log, core, "", "kill", "soh823-r0", "--json"); code != 0 {
		t.Fatalf("kill exited %d", code)
	}
	stdin = connectFrame(1, "hello", "") + connectFrame(2, "terminal.run", string(spawnParams))
	_, stdout, _ = runFakehcCore(t, bin, log, core, stdin, "connect", "--json")
	if !strings.Contains(stdout, `"address":"soh823-r0"`) {
		t.Fatalf("replacement answer = %q, want the address", stdout)
	}
	if n := reopenSpawnCount(core, "soh823-r0"); n != 2 {
		t.Fatalf("replacement registration = %d, want 2", n)
	}
	rec, ok := coreRecordOf(core, "soh823-r0")
	if !ok || rec.State != "live" {
		t.Fatalf("record = %+v ok=%v, want the replacement live", rec, ok)
	}
}
