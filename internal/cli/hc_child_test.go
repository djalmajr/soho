package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestHcChildGuard(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		parentRecord, worker, fail bool
		command                    string
	}{
		{name: "child", parentRecord: true}, {name: "worker", parentRecord: true, worker: true},
		{name: "fresh"}, {name: "get-failure", parentRecord: true, fail: true},
		// The exemptions reach the guard only through a guarded command.
		{name: "worker-init", parentRecord: true, worker: true, command: "init"},
		{name: "fresh-init", command: "init"},
		{name: "get-failure-init", parentRecord: true, fail: true, command: "init"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcGuardFixture(t)
			delete(f.env, "SOHO_DIR")
			f.env["HC_TERMINAL_ID"] = "tchild"
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			f.env["SOHO_FAKECLI_CONFIG"] = filepath.Join(f.root, "bin")
			if tc.worker {
				f.env["SOHO_AGENT"] = "worker"
				f.env["SOHO_REGISTRY_DIR"] = filepath.Join(f.root, ".soho", "hc-tparent")
			}
			rule := fakecli.Rule{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`}
			if tc.fail {
				rule = fakecli.Rule{Argv: []string{"get", "tchild", "--json"}, Code: 3}
			}
			if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", []fakecli.Rule{rule, {Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","state":"live"}`}}); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(f.root, ".soho")
			if tc.parentRecord {
				if err := os.MkdirAll(filepath.Join(state, "hc-tparent"), 0700); err != nil {
					t.Fatal(err)
				}
				_, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: "tparent", Name: "orchestrator", Kind: "claude"})
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "child" {
				for _, command := range []string{"spawn", "init"} {
					code, _, stderr := f.run(t, command)
					want := "soho: " + command + ": this terminal (tchild) is a child of the orchestrator tparent; run soho from the orchestrator's terminal (builds and tests can stay in children)\n"
					if code != 2 || stderr != want {
						t.Fatalf("%s: code=%d stderr=%q want=%q", command, code, stderr, want)
					}
				}
				calls, err := fakecli.ReadCalls(filepath.Join(f.root, "bin", "hc.calls.jsonl"))
				if err != nil || len(calls) != 8 {
					t.Fatalf("two refusals require four lookups each: calls=%v err=%v", calls, err)
				}
				if code, _, stderr := f.run(t, "help"); code != 0 {
					t.Fatalf("help: code=%d stderr=%q", code, stderr)
				}
				if _, err := os.Stat(filepath.Join(state, "hc-tchild")); !os.IsNotExist(err) {
					t.Fatalf("child state exists: %v", err)
				}
				return
			}
			if tc.command == "init" {
				if _, _, stderr := f.run(t, "init"); strings.Contains(stderr, "child of the orchestrator") {
					t.Fatalf("init refused: %q", stderr)
				}
				return
			}
			code, _, stderr := f.run(t, "status")
			if tc.fail {
				if strings.Contains(stderr, "child of the orchestrator") || code != 2 {
					t.Fatalf("lookup failure: code=%d stderr=%q", code, stderr)
				}
				return
			}
			if code != 0 {
				t.Fatalf("status: code=%d stderr=%q", code, stderr)
			}
			if _, err := os.Stat(filepath.Join(state, "hc-tchild")); !os.IsNotExist(err) {
				t.Fatalf("status created own state: %v; stderr=%q", err, stderr)
			}
		})
	}
}

func TestHcChildGuardExemptions(t *testing.T) {
	for _, mode := range []string{"existing-own-state", "explicit-dir", "explicit-setting", "project-setting", "other-record", "no-record"} {
		t.Run(mode, func(t *testing.T) {
			f := newHcGuardFixture(t)
			delete(f.env, "SOHO_DIR")
			f.env["HC_TERMINAL_ID"], f.env["SOHO_FAKECLI_CONFIG"] = "tchild", filepath.Join(f.root, "bin")
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", []fakecli.Rule{{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`}, {Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","state":"live"}`}}); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(f.root, ".soho")
			if mode == "explicit-dir" || mode == "explicit-setting" || mode == "project-setting" {
				state = filepath.Join(f.root, "custom")
			}
			if err := os.MkdirAll(filepath.Join(state, "hc-tparent"), 0700); err != nil {
				t.Fatal(err)
			}
			if mode != "no-record" {
				terminal := "tparent"
				if mode == "other-record" {
					terminal = "tother"
				}
				_, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: terminal, Name: "orchestrator", Kind: "claude"})
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "existing-own-state" {
				if err := os.MkdirAll(filepath.Join(state, "hc-tchild"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "explicit-dir" {
				f.env["SOHO_DIR"] = filepath.Join(f.root, "custom")
			}
			if mode == "explicit-setting" {
				f.env["SOHO_STATE_DIR"] = filepath.Join(f.root, "custom")
			}
			if mode == "project-setting" {
				if err := os.MkdirAll(filepath.Join(f.root, ".agents"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.root, ".agents", "soho.conf"), []byte("state_dir=custom\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := f.run(t, "init")
			if strings.Contains(stderr, "child of the orchestrator") {
				t.Fatalf("%s: code=%d stderr=%q", mode, code, stderr)
			}
		})
	}
}

func TestHcChildAllowedCommands(t *testing.T) {
	child := fakecli.Rule{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live","labels":{"soho.session":"hc-tparent"}}`}
	worker := fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"tworker","name":"worker","state":"live","status":{"state":"idle","turn":7},"labels":{"soho.session":"hc-tparent"}}`}
	f := newHcGuardFixture(t)
	delete(f.env, "SOHO_DIR")
	f.env["HC_TERMINAL_ID"], f.env["SOHO_FAKECLI_CONFIG"] = "tchild", filepath.Join(f.root, "bin")
	f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
	if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", []fakecli.Rule{child, worker}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(f.root, ".soho")
	sd := filepath.Join(state, "hc-tparent")
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: "tparent", Name: "orchestrator", Kind: "claude"}); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", "worker.md")
	for path, body := range map[string]string{report: "Done.\n", filepath.Join(sd, "last-report-worker"): report + "\n", filepath.Join(sd, "agents.tsv"): "worker\ttworker\tclaude\timplementer\n"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("wake-observer", func(t *testing.T) {
		code, out, stderr := f.run(t, "wait", "worker", "--timeout", "5000", "--observe")
		if code != 0 || !strings.Contains(out, `"observe":true`) || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("hook", func(t *testing.T) {
		old := hookStdin
		defer func() { hookStdin = old }()
		hookStdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","prompt":"ordinary prompt"}`)
		code, _, stderr := f.run(t, "hook", "inbound", "--codex")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
	t.Run("gate", func(t *testing.T) {
		prefix := filepath.Join(f.root, "evidence")
		t.Setenv("SOHO_GATE_CLI_TEST_EXIT", "0")
		code, _, stderr := f.run(t, append([]string{"gate", prefix, "5s", "--"}, gateProgram()...)...)
		if _, err := os.Stat(prefix + ".result.json"); code != 0 || err != nil {
			t.Fatalf("code=%d stderr=%q result=%v", code, stderr, err)
		}
	})
}

func TestHcChildLabelledSessions(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprint(own), func(t *testing.T) {
			f := newHcGuardFixture(t)
			delete(f.env, "SOHO_DIR")
			f.env["HC_TERMINAL_ID"], f.env["SOHO_FAKECLI_CONFIG"] = "tchild", filepath.Join(f.root, "bin")
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			rules := []fakecli.Rule{{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","labels":{"soho.session":"nested-session"}}`}, {Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","labels":{"soho.session":"team-session"}}`}}
			if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", rules); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(f.root, ".soho")
			if err := os.MkdirAll(filepath.Join(state, "team-session"), 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := (sessionmeta.Store{StateBase: state, SessionID: "team-session"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "team-session", Terminal: "tparent", Name: "orchestrator", Kind: "claude"}); err != nil {
				t.Fatal(err)
			}
			if own {
				if err := os.MkdirAll(filepath.Join(state, "nested-session"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := f.run(t, "init")
			refused := strings.Contains(stderr, "child of the orchestrator")
			if refused == own || (!own && code != 2) {
				t.Fatalf("own=%t code=%d stderr=%q", own, code, stderr)
			}
		})
	}
}

func TestHcChildWakeObserverWithoutOwnState(t *testing.T) {
	f := newHcGuardFixture(t)
	delete(f.env, "SOHO_DIR")
	f.env["HC_TERMINAL_ID"], f.env["SOHO_FAKECLI_CONFIG"] = "tchild", filepath.Join(f.root, "bin")
	f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
	rules := []fakecli.Rule{{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`}, {Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","state":"live"}`}}
	if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", rules); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(f.root, ".soho")
	if err := os.MkdirAll(filepath.Join(state, "hc-tparent"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: "tparent", Name: "orchestrator", Kind: "claude"}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "wait", "missing", "--timeout", "1", "--observe")
	if strings.Contains(stderr, "child of the orchestrator") {
		t.Fatalf("observer intercepted: code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// TestHcChildGuardSessionLayerTransport covers SOH-569: the child guard
// resolves the transport through the session layer (core.LoadConfigFor,
// the loader spawn/init use), so a transport set only in the session's
// session.conf governs — hc refuses a child spawn, herdr does not.
func TestHcChildGuardSessionLayerTransport(t *testing.T) {
	for _, mode := range []string{"hc", "herdr"} {
		t.Run(mode, func(t *testing.T) {
			f := newHcGuardFixture(t)
			delete(f.env, "SOHO_DIR")
			delete(f.env, "SOHO_TRANSPORT")
			f.env["HC_TERMINAL_ID"] = "tchild"
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			f.env["SOHO_FAKECLI_CONFIG"] = filepath.Join(f.root, "bin")
			f.env["HERDR_WORKSPACE_ID"] = "hc-tparent"
			if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", []fakecli.Rule{{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`}, {Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","state":"live"}`}}); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(f.root, ".soho")
			sd := filepath.Join(state, "hc-tparent")
			if err := os.MkdirAll(sd, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: "tparent", Name: "orchestrator", Kind: "claude"}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, "session.conf"), []byte("transport="+mode+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := f.run(t, "spawn")
			refused := strings.Contains(stderr, "child of the orchestrator")
			if mode == "hc" {
				want := "soho: spawn: this terminal (tchild) is a child of the orchestrator tparent; run soho from the orchestrator's terminal (builds and tests can stay in children)\n"
				if code != 2 || stderr != want {
					t.Fatalf("session transport=hc: code=%d stderr=%q want=%q", code, stderr, want)
				}
			} else if refused {
				t.Fatalf("session transport=herdr: child spawn refused: code=%d stderr=%q", code, stderr)
			}
		})
	}
}

// soh545DispatchRules are the fake-Core rules of one child dispatch: the
// child reports parent tparent, and the parent is the live tparent of
// session sX (parentStdout overrides the parent record for the gone
// case). The worker delivery rules mirror TestDispatchHcPreviousReportDone.
func soh545DispatchRules(parentStdout string) []fakecli.Rule {
	if parentStdout == "" {
		parentStdout = `{"address":"tparent","state":"live","labels":{"soho.session":"sX"}}`
	}
	rules := []fakecli.Rule{
		{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`},
		{Argv: []string{"get", "tparent", "--json"}, Stdout: parentStdout},
	}
	return append(rules, guardProbeRules()...)
}

func soh545DispatchWorkerRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, Stdout: hcWorkerGet(7, "done")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
		{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
	}
}

func soh545RegisterParent(t *testing.T, stateBase, terminal string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(stateBase, "sX"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionmeta.Store{StateBase: stateBase, SessionID: "sX"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: filepath.Dir(stateBase), SessionID: "sX", Terminal: terminal, Name: "orchestrator", Kind: "claude"}); err != nil {
		t.Fatal(err)
	}
}

// TestSoh545DispatchFromChildAdoptsOrchestratorSession is E4: a dispatch
// from a roster-less child of the registered orchestrator uses the
// parent's session (the task lands in the parent's state dir), says so
// once on stderr, and creates no child state.
func TestSoh545DispatchFromChildAdoptsOrchestratorSession(t *testing.T) {
	rules := append(soh545DispatchRules(""), soh545DispatchWorkerRules()...)
	f := newDispatchHcFixture(t, rules)
	f.env["HC_TERMINAL_ID"] = "tchild"
	soh545RegisterParent(t, f.state, "tparent")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
	line := "soho: dispatch: this terminal (tchild) is a child of the orchestrator tparent; using the orchestrator's session sX\n"
	if strings.Count(stderr, line) != 1 {
		t.Fatalf("adoption line count=%d stderr=%q", strings.Count(stderr, line), stderr)
	}
	briefs, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	if err != nil || len(briefs) == 0 {
		t.Fatalf("task briefs in parent session: %v err=%v", briefs, err)
	}
	if _, err := os.Lstat(filepath.Join(f.state, "hc-tchild")); !os.IsNotExist(err) {
		t.Fatalf("child state was created: %v", err)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestSoh545DispatchFromChildRefusesUnregisteredParent is E5: a child
// whose parent is not a live registered orchestrator exits 4 naming the
// parent, with nothing written in the parent session.
func TestSoh545DispatchFromChildRefusesUnregisteredParent(t *testing.T) {
	for _, tc := range []struct {
		name         string
		parentStdout string
		terminal     string // "" registers no record at all
	}{
		{name: "no record", terminal: ""},
		{name: "other terminal record", terminal: "tother"},
		{name: "parent finished", terminal: "tparent", parentStdout: `{"address":"tparent","state":"finished","labels":{"soho.session":"sX"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := append(soh545DispatchRules(tc.parentStdout), soh545DispatchWorkerRules()...)
			f := newDispatchHcFixture(t, rules)
			f.env["HC_TERMINAL_ID"] = "tchild"
			if tc.terminal != "" {
				soh545RegisterParent(t, f.state, tc.terminal)
			} else if err := os.MkdirAll(filepath.Join(f.state, "sX"), 0700); err != nil {
				t.Fatal(err)
			}
			before := treePaths(t, f.sd)
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			want := "soho: dispatch: this terminal (tchild) is a child of tparent, which is not a live registered orchestrator of a soho session; run soho dispatch from the orchestrator's terminal\n"
			if code != 4 || stderr != want {
				t.Fatalf("code=%d out=%q stderr=%q, want 4 %q", code, out, stderr, want)
			}
			after := treePaths(t, f.sd)
			if strings.Join(before, "\n") != strings.Join(after, "\n") {
				t.Fatalf("parent session changed: before=%v after=%v", before, after)
			}
			for _, c := range f.hcCalls(t) {
				if len(c.Argv) > 0 && c.Argv[0] == "send" && !(len(c.Argv) == 2 && c.Argv[1] == "--help") {
					t.Fatalf("a send reached the worker: %q", c.Argv)
				}
			}
		})
	}
}

// TestSoh545SpawnInChildStillRefuses is the E6 control: adoption applies
// only to dispatch; spawn in the same child still refuses with exit 2.
func TestSoh545SpawnInChildStillRefuses(t *testing.T) {
	f := newHcGuardFixture(t)
	delete(f.env, "SOHO_DIR")
	f.env["HC_TERMINAL_ID"] = "tchild"
	f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
	f.env["SOHO_FAKECLI_CONFIG"] = filepath.Join(f.root, "bin")
	if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", []fakecli.Rule{
		{Argv: []string{"get", "tchild", "--json"}, Stdout: `{"address":"tchild","parent":"tparent","state":"live"}`},
		{Argv: []string{"get", "tparent", "--json"}, Stdout: `{"address":"tparent","state":"live"}`},
	}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(f.root, ".soho")
	if err := os.MkdirAll(filepath.Join(state, "hc-tparent"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := (sessionmeta.Store{StateBase: state, SessionID: "hc-tparent"}).Register(sessionmeta.Record{Schema: 1, ProjectRoot: f.root, SessionID: "hc-tparent", Terminal: "tparent", Name: "orchestrator", Kind: "claude"}); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.run(t, "spawn")
	want := "soho: spawn: this terminal (tchild) is a child of the orchestrator tparent; run soho from the orchestrator's terminal (builds and tests can stay in children)\n"
	if code != 2 || stderr != want {
		t.Fatalf("spawn: code=%d stderr=%q, want 2 %q", code, stderr, want)
	}
}
