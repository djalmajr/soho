package cli

// SOH-862: a worker released without --close is taken back by dispatch and
// reopen. Every case releases or names the worker through Run, against a fake
// hc or herdr, and reads the roster and the registry back from disk.

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const adoptedLine = "'worker' was outside the team (released without --close) and its terminal t7 is still open; it is back in the team\n"

func adoptRow(name, pane, role, cwd string) string {
	return strings.Join([]string{name, pane, "codex", role, "openai", "1", cwd, "20261223T100000", "gpt-5", "task", role, "build", "", "--no-daemon", "high", "none"}, "\t")
}

func adoptTerminal(address, name, parent, state, app string) string {
	return `{"address":"` + address + `","name":"` + name + `","state":"live","turn":5,"reported":true,"parent":"` + parent + `","labels":{"soho.session":"sX"},"status":{"state":"` + state + `","app":"` + app + `"}}`
}

// adoptRules script a live caller t1, worker at t7 as Core lists it, and a
// send that starts.
func adoptRules(terminals ...string) []fakecli.Rule {
	listing := `{"terminals":[` + strings.Join(terminals, ",") + `]}`
	return append(guardProbeRules(),
		fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: hcDispatchCaller},
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWorkerGet(5, "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcWorkerGet(5, "idle")},
		fakecli.Rule{Argv: []string{"get", "other", "--json"}, Stdout: `{"address":"t8","name":"other","state":"live","turn":1,"reported":true,"status":{"state":"idle"}}`},
		fakecli.Rule{Argv: []string{"get", "t8", "--json"}, Stdout: `{"address":"t8","name":"other","state":"live","turn":1,"reported":true,"status":{"state":"idle"}}`},
		fakecli.Rule{Argv: []string{"get", "t9", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
		fakecli.Rule{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: listing},
		fakecli.Rule{Argv: []string{"send"}, ArgvPrefix: true, Stdout: `{"turn":6,"started":true}`},
		fakecli.Rule{Argv: []string{"read"}, ArgvPrefix: true, Stdout: `{"text":""}`},
		fakecli.Rule{Argv: []string{"kill"}, ArgvPrefix: true, Stdout: `{}`},
		fakecli.Rule{Argv: []string{"rm"}, ArgvPrefix: true, Stdout: `{}`},
	)
}

var adoptIdleWorker = adoptTerminal("t7", "worker", "t1", "idle", "codex")

type adoptFixture struct {
	*dispatchHcFixture
	row string
}

func newAdoptFixture(t *testing.T) *adoptFixture {
	t.Helper()
	f := &adoptFixture{dispatchHcFixture: newDispatchHcFixture(t, nil)}
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
	f.row = adoptRow("worker", "t7", "implementer", f.root)
	f.writeRoster(t, f.row)
	writeLifecycleRules(t, f.bin, adoptRules(adoptIdleWorker))
	return f
}

func (f *adoptFixture) writeRoster(t *testing.T, rows ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(strings.Join(append([]string{"# header"}, rows...), "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// release releases the worker without --close through the command.
func (f *adoptFixture) release(t *testing.T) {
	t.Helper()
	code, out, stderr := runCommandOutput(t, []string{"release", "worker"}, f.env)
	want := "soho: release: terminal t7 stays open outside the roster; close it later with: soho release worker --close, or use it again with: soho dispatch worker <brief>\n"
	if code != 0 || out != "released worker\n" || stderr != want {
		t.Fatalf("release: code=%d out=%q stderr=%q want %q", code, out, stderr, want)
	}
	if rows := core.RosterRows(f.sd); len(rows) != 0 {
		t.Fatalf("rows after release: %q", rows)
	}
}

func (f *adoptFixture) file(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.sd, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func adoptRegistryRow(name, pane, kind, row string) string {
	line := name + "\t" + pane + "\t" + kind + "\t20261223T100000"
	if row != "" {
		line += "\t" + base64.StdEncoding.EncodeToString([]byte(row))
	}
	return line
}

func (f *adoptFixture) assertAdopted(t *testing.T) {
	t.Helper()
	if rows := core.RosterRows(f.sd); len(rows) != 1 || rows[0] != f.row {
		t.Fatalf("roster rows=%q want only %q", rows, f.row)
	}
	if registry := f.file(t, "released-panes.tsv"); strings.Contains(registry, "worker") {
		t.Fatalf("the registry row survived: %q", registry)
	}
}

// Both transports, and every delivery form, go on as if the row had stayed.
func TestDispatchReleasedWorkerComesBack(t *testing.T) {
	oldWait := dispatchWaitFor
	dispatchWaitFor = func([]string, string, *core.Config, platform.Env, float64, bool, string) int { return 0 }
	t.Cleanup(func() { dispatchWaitFor = oldWait })
	for _, tc := range []struct {
		name  string
		flags []string
	}{{"no_wait", []string{"--no-wait"}}, {"queue", []string{"--queue", "--no-wait"}}, {"blocking", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.release(t)
			code, out, stderr := runCommandOutput(t, append([]string{"dispatch", "worker", f.brief}, tc.flags...), f.env)
			if code != 0 || strings.Count(stderr, "soho: dispatch: "+adoptedLine) != 1 {
				t.Fatalf("dispatch: code=%d out=%q stderr=%q", code, out, stderr)
			}
			f.assertAdopted(t)
			sends := hcSends(f.hcCalls(t))
			if len(sends) != 1 || !strings.Contains(strings.Join(sends[0].Argv, " "), " worker Read the file ") {
				t.Fatalf("sends=%#v, want the one task", sends)
			}
		})
	}
	t.Run("legacy", func(t *testing.T) {
		// The listing the adoption reads says idle; the arrival script then
		// shows the turn the prompt started.
		f := newDispatchArrivalFixture(t, "working", 5, 6, "", "0")
		sd := filepath.Join(f.state, "ws")
		row := adoptRow("worker", "w0test:p0a", "implementer", f.root)
		if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(row+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		config := filepath.Join(f.bin, "herdr.json")
		raw, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		var script struct {
			Log   string         `json:"log"`
			Rules []fakecli.Rule `json:"rules"`
		}
		if err := json.Unmarshal(raw, &script); err != nil {
			t.Fatal(err)
		}
		script.Rules = append([]fakecli.Rule{
			{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[{"name":"worker","pane_id":"w0test:p0a","agent_status":"idle","agent":"codex"}]}}`},
			{Argv: []string{"pane", "get", "w0test:p0a"}, Stdout: `{"result":{"pane":{"pane_id":"w0test:p0a"}}}`},
			{Argv: []string{"pane", "list"}, ArgvPrefix: true, Stdout: `{"result":{"panes":[]}}`},
			{Argv: []string{"pane", "report-metadata"}, ArgvPrefix: true},
			{Argv: []string{"tab"}, ArgvPrefix: true, Code: 1},
		}, script.Rules...)
		raw, err = json.Marshal(script)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		// --force skips the state read, which the arrival script counts.
		code, _, stderr := runCommandOutput(t, []string{"release", "worker", "--force"}, f.env)
		if code != 0 || !strings.Contains(stderr, "the pane w0test:p0a stays open; close it later with: soho release worker --close, or use it again with: soho dispatch worker <brief>\n") {
			t.Fatalf("release: code=%d stderr=%q", code, stderr)
		}
		// The read-only commands name the way back and take nothing back.
		code, _, stderr = runCommandOutput(t, []string{"wait", "worker"}, f.env)
		if code != 3 || !strings.Contains(stderr, "or use it again with: soho dispatch worker <brief>") || len(core.RosterRows(sd)) != 0 {
			t.Fatalf("wait: code=%d stderr=%q rows=%q", code, stderr, core.RosterRows(sd))
		}
		code, _, stderr = runCommandOutput(t, []string{"collect", "worker"}, f.env)
		if code != 6 || !strings.Contains(stderr, "soho: collect: terminal w0test:p0a named 'worker' is still open") || !strings.Contains(stderr, "or use it again with: soho dispatch worker <brief>\n") || len(core.RosterRows(sd)) != 0 {
			t.Fatalf("collect: code=%d stderr=%q rows=%q", code, stderr, core.RosterRows(sd))
		}
		code, _, stderr = f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || strings.Count(stderr, "its terminal w0test:p0a is still open; it is back in the team\n") != 1 {
			t.Fatalf("dispatch: code=%d stderr=%q", code, stderr)
		}
		if rows := core.RosterRows(sd); len(rows) != 1 || rows[0] != row {
			t.Fatalf("roster rows=%q want %q", rows, row)
		}
		if registry, err := os.ReadFile(filepath.Join(sd, "released-panes.tsv")); err != nil || strings.Contains(string(registry), "worker") {
			t.Fatalf("registry=%q err=%v", registry, err)
		}
	})
}

func TestDispatchReleasedWorkerRefusals(t *testing.T) {
	const spawnAgain = "soho spawn implementer --name worker (it opens in the current directory with the defaults of the role)"
	const close = "Run: soho release worker --close, then: " + spawnAgain
	const force = "Run: soho release worker --close --force (discards its running work), then: "
	const busy = "Run the same command again when it is idle, or discard its running work with: soho release worker --close --force"
	const closeNoRole = "Run: soho release worker --close, then: soho spawn <role> --name worker"
	row := adoptRow("worker", "t7", "implementer", "/tmp/work")
	fields := strings.Split(row, "\t")
	for _, tc := range []struct {
		name, terminal, kind, stored, want string
		retired                            bool
	}{
		{name: "busy", terminal: adoptTerminal("t7", "worker", "t1", "working", "codex"), stored: row, want: "it is not idle (working); %s. " + busy},
		{name: "blocked", terminal: adoptTerminal("t7", "worker", "t1", "blocked", "codex"), stored: row, want: "it is not idle (blocked); %s. " + busy},
		{name: "other_parent", terminal: adoptTerminal("t7", "worker", "t2", "idle", "codex"), stored: row, want: "not a child of this terminal; %s. " + close},
		// Waiting solves none of these, so the state is not the cause given.
		{name: "busy_other_parent", terminal: adoptTerminal("t7", "worker", "t2", "working", "codex"), stored: row, want: "not a child of this terminal; %s. " + force + spawnAgain},
		{name: "busy_other_kind", terminal: adoptTerminal("t7", "worker", "t1", "working", "claude-code"), stored: row, want: "kind differs (claude vs codex); %s. " + force + spawnAgain},
		{name: "busy_no_stored_row", terminal: adoptTerminal("t7", "worker", "t1", "blocked", "codex"), want: "it was released before its settings were kept; %s. " + force + "soho spawn <role> --name worker"},
		{name: "no_stored_row", terminal: adoptIdleWorker, want: "it was released before its settings were kept; %s. " + closeNoRole},
		{name: "other_kind", terminal: adoptTerminal("t7", "worker", "t1", "idle", "claude-code"), stored: row, want: "kind differs (claude vs codex); %s. " + close},
		{name: "stored_kind_differs", terminal: adoptIdleWorker, stored: strings.Replace(row, "\tcodex\t", "\tgrok\t", 1), want: "kind differs (grok vs codex); %s. " + close},
		{name: "renamed", terminal: adoptTerminal("t7", "someone", "t1", "idle", "codex"), stored: row, want: "its terminal now has another name; %s. Run: " + spawnAgain},
		{name: "fewer_columns", terminal: adoptIdleWorker, stored: strings.Join(fields[:15], "\t"), want: "its stored roster row is malformed; %s. " + closeNoRole},
		{name: "other_identity", terminal: adoptIdleWorker, stored: adoptRow("worker", "t8", "implementer", "/tmp/work"), want: "its stored roster row is malformed; %s. " + closeNoRole},
		{name: "second_line", terminal: adoptIdleWorker, stored: row + "\nevil\tt1\tcodex\timplementer", want: "its stored roster row is malformed; %s. " + closeNoRole},
		{name: "no_role", terminal: adoptIdleWorker, stored: adoptRow("worker", "t7", "", "/tmp/work"), want: "its stored roster row is malformed; %s. " + closeNoRole},
		{name: "gone", terminal: adoptTerminal("t8", "other", "t1", "idle", "codex"), stored: row, want: "its terminal is gone; %s. Run: " + spawnAgain, retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdoptFixture(t)
			for _, command := range []struct {
				name, untouched string
				argv            []string
			}{
				{"dispatch", "nothing was sent", []string{"dispatch", "worker", f.brief, "--no-wait"}},
				{"reopen", "nothing was closed", []string{"reopen", "worker"}},
			} {
				f.writeRoster(t)
				writeHcReleasedPanes(t, f.dispatchHcFixture, adoptRegistryRow("worker", "t7", "codex", tc.stored))
				writeLifecycleRules(t, f.bin, adoptRules(tc.terminal))
				roster, registry := f.file(t, "agents.tsv"), f.file(t, "released-panes.tsv")
				code, _, stderr := runCommandOutput(t, command.argv, f.env)
				want := "soho: " + command.name + ": released worker 'worker' (t7) was not taken back: " + strings.Replace(tc.want, "%s", command.untouched, 1) + "\n"
				if code != 3 || stderr != want {
					t.Fatalf("%s: code=%d stderr=%q want 3 %q", command.name, code, stderr, want)
				}
				if got := f.file(t, "agents.tsv"); got != roster {
					t.Fatalf("%s changed the roster: %q", command.name, got)
				}
				got := f.file(t, "released-panes.tsv")
				if tc.retired && strings.Contains(got, "worker") || !tc.retired && got != registry {
					t.Fatalf("%s registry=%q before=%q", command.name, got, registry)
				}
			}
			for _, call := range f.hcCalls(t) {
				if isRealSend(call.Argv) || call.Argv[0] == "kill" || call.Argv[0] == "rm" || call.Argv[0] == "connect" {
					t.Fatalf("a refused adoption called hc %q", call.Argv)
				}
			}
		})
	}
}

func TestDispatchReleasedWorkerRespectsCapacity(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
		code             int
		want             string
	}{
		{"lane", "SOHO_LANE_BUILD_PANES", "1", 10, "soho: dispatch: lane 'build' is full (1 of 1: other). 'worker' stays released; nothing was sent. Release one (soho release other --close), then retry.\n"},
		{"max_workers", "SOHO_MAX_WORKERS", "1", 8, "soho: dispatch: max_workers=1 reached (1 live: other). 'worker' stays released; nothing was sent. Release a finished worker (release <name> --close) or raise max_workers.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.env["SOHO_LANES"], f.env["SOHO_LANE_BUILD_PANES"], f.env["SOHO_MAX_WORKERS"] = "on", "2", "4"
			f.release(t)
			other := adoptRow("other", "t8", "implementer", f.root)
			f.writeRoster(t, other)
			writeLifecycleRules(t, f.bin, adoptRules(adoptIdleWorker, adoptTerminal("t8", "other", "t1", "idle", "codex")))
			registry, allowed := f.file(t, "released-panes.tsv"), f.env[tc.key]
			f.env[tc.key] = tc.value
			code, _, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
			if code != tc.code || stderr != tc.want {
				t.Fatalf("code=%d stderr=%q want %d %q", code, stderr, tc.code, tc.want)
			}
			if rows := core.RosterRows(f.sd); len(rows) != 1 || rows[0] != other || f.file(t, "released-panes.tsv") != registry || len(hcSends(f.hcCalls(t))) != 0 {
				t.Fatalf("the refusal changed something: rows=%q calls=%#v", rows, f.hcCalls(t))
			}
			// Either way out frees a slot, and the same command works.
			if tc.name == "lane" {
				if code, out, stderr := runCommandOutput(t, []string{"release", "other", "--close"}, f.env); code != 0 {
					t.Fatalf("release other: code=%d out=%q stderr=%q", code, out, stderr)
				}
			} else {
				f.env[tc.key] = allowed
			}
			code, _, stderr = runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
			if code != 0 || !strings.Contains(stderr, adoptedLine) || core.RosterLine(f.sd, "worker") != f.row {
				t.Fatalf("control: code=%d stderr=%q row=%q", code, stderr, core.RosterLine(f.sd, "worker"))
			}
		})
	}
}

func TestDispatchReleasedWorkerRegistryRows(t *testing.T) {
	t.Run("first_gone_second_alive", func(t *testing.T) {
		f := newAdoptFixture(t)
		f.writeRoster(t)
		writeHcReleasedPanes(t, f.dispatchHcFixture,
			adoptRegistryRow("worker", "t9", "codex", adoptRow("worker", "t9", "implementer", f.root)),
			adoptRegistryRow("worker", "t7", "codex", f.row))
		code, _, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
		if code != 0 || strings.Count(stderr, adoptedLine) != 1 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		f.assertAdopted(t)
	})
	// The name has a roster row: a new worker took it, or a crash left the
	// registry row of the same terminal behind.
	for name, pane := range map[string]string{"roster_row_wins": "t6", "crash_between_the_writes": "t7"} {
		t.Run(name, func(t *testing.T) {
			f := newAdoptFixture(t)
			writeHcReleasedPanes(t, f.dispatchHcFixture, adoptRegistryRow("worker", pane, "codex", adoptRow("worker", pane, "implementer", "/tmp/old")))
			registry := f.file(t, "released-panes.tsv")
			code, _, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
			if code != 0 || strings.Contains(stderr, "outside the team") {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			if rows := core.RosterRows(f.sd); len(rows) != 1 || rows[0] != f.row || f.file(t, "released-panes.tsv") != registry {
				t.Fatalf("rows=%q registry=%q", rows, f.file(t, "released-panes.tsv"))
			}
		})
	}
	t.Run("burst_worker_was_closed", func(t *testing.T) {
		f := newAdoptFixture(t)
		fields := strings.Split(f.row, "\t")
		fields[12] = "burst"
		f.writeRoster(t, strings.Join(fields, "\t"))
		if code, out, stderr := runCommandOutput(t, []string{"release", "worker"}, f.env); code != 0 || !strings.Contains(out, "closed terminal t7 (temporary)") || strings.Contains(stderr, "use it again") {
			t.Fatalf("release: code=%d out=%q stderr=%q", code, out, stderr)
		}
		code, _, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief}, f.env)
		if code != 3 || !strings.Contains(stderr, "is not in this skill's roster") || strings.Contains(stderr, "use it again") || len(core.RosterRows(f.sd)) != 0 {
			t.Fatalf("dispatch: code=%d stderr=%q", code, stderr)
		}
	})
}

// Forms that need an open task, and commands that only read, leave the worker
// released and say how to take it back.
func TestDispatchReleasedWorkerFormsThatDoNotAdopt(t *testing.T) {
	const hint = "terminal t7 named 'worker' is still open outside the roster (released without --close); close it with: soho release worker --close, or use it again with: soho dispatch worker <brief>"
	f := newAdoptFixture(t)
	f.release(t)
	roster, registry := f.file(t, "agents.tsv"), f.file(t, "released-panes.tsv")
	for _, tc := range []struct {
		name    string
		argv    []string
		nowrite bool
		code    int
		noHint  bool
	}{
		{name: "amend", argv: []string{"dispatch", "worker", f.brief, "--amend"}, code: 3},
		{name: "redispatch", argv: []string{"reopen", "worker", "--redispatch"}, code: 3},
		{name: "nowrite", argv: []string{"dispatch", "worker", f.brief, "--no-wait"}, nowrite: true, code: 2, noHint: true},
		{name: "nowrite_reopen", argv: []string{"reopen", "worker"}, nowrite: true, code: 2, noHint: true},
		{name: "missing_brief", argv: []string{"dispatch", "worker", f.brief + ".none"}, code: 2, noHint: true},
		{name: "wait", argv: []string{"wait", "worker"}, code: 3},
		{name: "collect", argv: []string{"collect", "worker"}, code: 6},
		{name: "status", argv: []string{"status", "worker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := f.env.Clone()
			if tc.nowrite {
				env["SOHO_NOWRITE"] = "1"
			}
			code, out, stderr := runCommandOutput(t, tc.argv, env)
			if code != tc.code || strings.Contains(stderr, hint) == tc.noHint {
				t.Fatalf("code=%d out=%q stderr=%q want %d", code, out, stderr, tc.code)
			}
			if f.file(t, "agents.tsv") != roster || f.file(t, "released-panes.tsv") != registry || len(hcSends(f.hcCalls(t))) != 0 {
				t.Fatalf("state changed: roster=%q registry=%q", f.file(t, "agents.tsv"), f.file(t, "released-panes.tsv"))
			}
		})
	}
}

// Two processes dispatch the same released worker. The first listing waits on
// a gate, so the second one starts while the first holds the worker's lock.
func TestDispatchReleasedWorkerTwiceAdoptsOnce(t *testing.T) {
	f := newAdoptFixture(t)
	f.release(t)
	gate := filepath.Join(f.root, "list-go")
	rules := adoptRules(adoptIdleWorker)
	for i := range rules {
		if rules[i].Argv[0] == "ls" {
			rules[i].WaitFile = gate
		}
	}
	writeLifecycleRules(t, f.bin, rules)
	listed := len(callsTo(f.hcCalls(t), "ls", "--json"))
	first := startLifecycleCommand(t, f.dispatchHcFixture, "dispatch", "worker", f.brief, "--no-wait")
	awaitLifecycle(t, func() bool { return len(callsTo(f.hcCalls(t), "ls", "--json")) > listed })
	second := startLifecycleCommand(t, f.dispatchHcFixture, "dispatch", "worker", f.brief, "--no-wait")
	callers := len(callsTo(f.hcCalls(t), "get", "t1", "--json"))
	awaitLifecycle(t, func() bool { return len(callsTo(f.hcCalls(t), "get", "t1", "--json")) > callers })
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-first.done
	<-second.done
	out := first.out.String() + second.out.String()
	if strings.Count(out, adoptedLine) != 1 || !strings.Contains(first.out.String(), "lifecycle-code=0") || strings.Contains(second.out.String(), "lifecycle-code=3") {
		t.Fatalf("first:\n%s\nsecond:\n%s", first.out.String(), second.out.String())
	}
	f.assertAdopted(t)
}

func TestReopenReleasedWorkerKeepsItsSettings(t *testing.T) {
	f := newReopenHcFixture(t)
	row := strings.Join([]string{"worker", "t7", "claude", "implementer", "anthropic", "1", f.cwd, "now", "claude-opus-5-5", "ask", "implementer", "build", "", "", "high", "none"}, "\t")
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(f.bin, "hc.json")
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	writeLifecycleRules(t, f.bin, append(script.Rules, fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + adoptTerminal("t7", "worker", "t1", "idle", "claude-code") + `]}`}))
	if code, _, stderr := f.run(t, "release", "worker"); code != 0 || core.RosterLine(f.sd, "worker") != "" {
		t.Fatalf("release: code=%d stderr=%q", code, stderr)
	}
	code, out, stderr := f.run(t, "reopen", "worker")
	if code != 0 || strings.Count(stderr, "soho: reopen: "+adoptedLine) != 1 {
		t.Fatalf("reopen: code=%d out=%q stderr=%q", code, out, stderr)
	}
	for _, want := range []string{`"name": "worker"`, `"kind": "claude"`, `"role": "implementer"`, `"model": "claude-opus-5-5"`, `"effort": "high"`, `"created_pane": true`} {
		if !spawnJSONHasFieldCLI(t, out, want) {
			t.Fatalf("spawn output=%q, missing %s", out, want)
		}
	}
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if kills := callsTo(calls, "kill", "t7", "--json"); len(kills) != 1 {
		t.Fatalf("kill calls=%v, want the old terminal closed once", kills)
	}
	if rows := core.RosterRows(f.sd); len(rows) != 1 || !strings.HasPrefix(rows[0], "worker\tt7\tclaude\timplementer\t") || !strings.HasSuffix(rows[0], "\thigh\tnone\t\t\t\t\t\t\t\taccount:v1:CLAUDE_CONFIG_DIR-") {
		t.Fatalf("roster rows=%q", rows)
	}
	if registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv")); err != nil || strings.Contains(string(registry), "worker") {
		t.Fatalf("registry=%q err=%v", registry, err)
	}
}

// The fake Core refuses to list: the worker may be alive, so its row stays.
// The same command works again once the list does.
func TestDispatchReleasedWorkerListFails(t *testing.T) {
	for _, tc := range []struct{ name, untouched string }{{"dispatch", "nothing was sent"}, {"reopen", "nothing was closed"}} {
		t.Run(tc.name, func(t *testing.T) {
			f, idle := newReleasedJailFixture(t)
			f.runOK(t, "release", "worker")
			registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			writeLifecycleRules(t, f.bin, append([]fakecli.Rule{{Argv: []string{"ls", "--json"}, Code: 1, Stderr: "core down"}}, idle...))
			argv := []string{"reopen", "worker"}
			if tc.name == "dispatch" {
				argv = []string{"dispatch", "worker", f.brief(t), "--no-wait"}
			}
			code, _, stderr := f.run(t, argv...)
			if code != 3 || !strings.HasPrefix(stderr, "soho: "+tc.name+": released worker 'worker' (t7) was not taken back: the terminal list failed (") || !strings.HasSuffix(stderr, "); "+tc.untouched+". Run the same command again when the list works\n") {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			after, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
			if err != nil || string(after) != string(registry) || len(core.RosterRows(f.sd)) != 0 {
				t.Fatalf("registry=%q before=%q rows=%q err=%v", after, registry, core.RosterRows(f.sd), err)
			}
			for _, call := range f.calls(t) {
				if isRealSend(call.Argv) || call.Argv[0] == "kill" || call.Argv[0] == "rm" {
					t.Fatalf("the refusal called hc %q", call.Argv)
				}
			}
			writeLifecycleRules(t, f.bin, idle)
			f.runOK(t, argv...)
		})
	}
}

type releasedJailFixture struct {
	*reopenHcFixture
	sidecar, gate, body string
}

// newReleasedJailFixture is a jailed worker with a recorded read-only path,
// and the hc rules that list it idle under the caller.
func newReleasedJailFixture(t *testing.T) (*releasedJailFixture, []fakecli.Rule) {
	t.Helper()
	f := &releasedJailFixture{reopenHcFixture: newReopenHcFixture(t)}
	session := filepath.Join(f.root, "session")
	jailRow(t, f.reopenHcFixture, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f.reopenHcFixture, reopenJailCapabilitiesOK)
	gate, _ := soh623WriteGateFiles(t, f.reopenHcFixture)
	f.gate, f.body = gate, gate+"\n"
	f.sidecar = soh623SeedSidecar(t, f.reopenHcFixture, f.body)
	rules := append(f.rules(t), fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + adoptTerminal("t7", "worker", "t1", "idle", "claude-code") + `]}`})
	writeLifecycleRules(t, f.bin, rules)
	// The spawn of a jailed worker stages its private report directory.
	if err := os.MkdirAll(filepath.Join(f.sd, "reports", "worker"), 0o700); err != nil {
		t.Fatal(err)
	}
	return f, rules
}

// listInSession puts the worker in the session list too, which release --close
// reads for a worker outside the roster. The fake keeps no state, so a case
// that spawns the name again leaves that list empty.
func listInSession(rules []fakecli.Rule) []fakecli.Rule {
	return append([]fakecli.Rule{{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: rules[len(rules)-1].Stdout}}, rules...)
}

func (f *reopenHcFixture) rules(t *testing.T) []fakecli.Rule {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.bin, "hc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	return script.Rules
}

func (f *reopenHcFixture) calls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func (f *reopenHcFixture) brief(t *testing.T) string {
	t.Helper()
	path := filepath.Join(f.root, "brief.md")
	if err := os.WriteFile(path, []byte("# Goal\n\nDispatch.\n# Expected result\n\nSent.\n# Owned files\n\n- None.\n# Forbidden\n\nNo commit.\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *reopenHcFixture) runOK(t *testing.T, args ...string) {
	t.Helper()
	if code, out, stderr := f.run(t, args...); code != 0 {
		t.Fatalf("%q: code=%d out=%q stderr=%q", args, code, out, stderr)
	}
}

func (f *releasedJailFixture) assertSidecar(t *testing.T, step string, want bool) {
	t.Helper()
	raw, err := os.ReadFile(f.sidecar)
	if want && (err != nil || string(raw) != f.body) || !want && !os.IsNotExist(err) {
		t.Fatalf("%s: read-only file=%q err=%v, want it kept: %v", step, raw, err, want)
	}
}

// The read-only file of a jailed worker lives as long as its terminal.
func TestReleasedWorkerJailReadOnlyPaths(t *testing.T) {
	failClose := func(rules []fakecli.Rule) []fakecli.Rule {
		return append([]fakecli.Rule{{Argv: []string{"kill"}, ArgvPrefix: true, Code: 1, Stderr: "core busy"}}, rules...)
	}
	for _, viaDispatch := range []bool{false, true} {
		name := "released_reopened"
		if viaDispatch {
			name = "released_dispatched_reopened"
		}
		t.Run(name, func(t *testing.T) {
			f, _ := newReleasedJailFixture(t)
			f.runOK(t, "release", "worker")
			f.assertSidecar(t, "release", true)
			if viaDispatch {
				f.runOK(t, "dispatch", "worker", f.brief(t), "--no-wait")
				f.assertSidecar(t, "dispatch", true)
			}
			// The dispatch left an open task; only then does the close need --force.
			argv := []string{"reopen", "worker"}
			if viaDispatch {
				argv = append(argv, "--force")
			}
			f.runOK(t, argv...)
			request, err := os.ReadFile(f.rpcRequest)
			if err != nil || !strings.Contains(string(request), soh623Canonical(t, f.reopenHcFixture, f.gate)) {
				t.Fatalf("the replacement does not map %s: %s err=%v", f.gate, request, err)
			}
			f.assertSidecar(t, "reopen", true)
		})
	}
	t.Run("rostered_close_removes", func(t *testing.T) {
		f, _ := newReleasedJailFixture(t)
		f.runOK(t, "release", "worker", "--close")
		f.assertSidecar(t, "release --close", false)
	})
	t.Run("released_close_removes", func(t *testing.T) {
		f, idle := newReleasedJailFixture(t)
		f.runOK(t, "release", "worker")
		writeLifecycleRules(t, f.bin, listInSession(idle))
		f.runOK(t, "release", "worker", "--close")
		f.assertSidecar(t, "second release", false)
	})
	t.Run("rostered_failed_close_keeps", func(t *testing.T) {
		f, idle := newReleasedJailFixture(t)
		writeLifecycleRules(t, f.bin, failClose(idle))
		if code, out, stderr := f.run(t, "release", "worker", "--close"); code != 4 || core.RosterLine(f.sd, "worker") == "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		f.assertSidecar(t, "failed close", true)
	})
	t.Run("released_failed_close_keeps", func(t *testing.T) {
		f, idle := newReleasedJailFixture(t)
		f.runOK(t, "release", "worker")
		writeLifecycleRules(t, f.bin, failClose(listInSession(idle)))
		if code, out, stderr := f.run(t, "release", "worker", "--close"); code != 4 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		f.assertSidecar(t, "failed close", true)
	})
	t.Run("temporary_failed_close_keeps", func(t *testing.T) {
		f, idle := newReleasedJailFixture(t)
		fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t")
		fields[12] = "burst"
		if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(strings.Join(fields, "\t")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeLifecycleRules(t, f.bin, failClose(idle))
		f.runOK(t, "release", "worker")
		f.assertSidecar(t, "release of a temporary worker", true)
	})
}

// printedCommands reads the soho commands of a refusal the way a shell would:
// each one ends at its note in parentheses or at ", then:".
func printedCommands(t *testing.T, stderr string) [][]string {
	t.Helper()
	parts := strings.Split(strings.TrimSuffix(stderr, "\n"), "soho ")[1:]
	var commands [][]string
	for _, part := range parts {
		part, _, _ = strings.Cut(part, " (")
		part = strings.TrimSuffix(strings.TrimSpace(part), ", then:")
		if strings.HasPrefix(part, "dispatch: ") || strings.HasPrefix(part, "reopen: ") {
			continue
		}
		part = strings.Replace(part, "<role>", "implementer", 1)
		if !strings.Contains(part, "'") {
			commands = append(commands, strings.Fields(part))
			continue
		}
		out, err := exec.Command("/bin/sh", "-c", "printf '%s\\n' "+part).Output()
		if err != nil {
			t.Fatalf("sh cannot read %q: %v", part, err)
		}
		commands = append(commands, strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"))
	}
	if len(commands) == 0 {
		t.Fatalf("no command in %q", stderr)
	}
	return commands
}

// The spawn a refusal prints keeps a jailed worker in its jail, and the row of
// a gone terminal takes the read-only file with it.
func TestReleasedWorkerPrintedSpawnKeepsTheJail(t *testing.T) {
	const jailRow = 20
	gone := adoptTerminal("t8", "other", "t1", "idle", "codex")
	for _, tc := range []struct {
		name, terminal string
		paths          bool
	}{
		{"gone", gone, true},
		{"gone_without_read_only_paths", gone, false},
		{"other_parent", adoptTerminal("t7", "worker", "t2", "idle", "claude-code"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, idle := newReleasedJailFixture(t)
			gate := filepath.Join(f.cwd, "it's a gate.sh")
			if err := os.WriteFile(gate, []byte("fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.body = gate + "\n"
			if tc.paths {
				soh623SeedSidecar(t, f.reopenHcFixture, f.body)
			} else if err := os.Remove(f.sidecar); err != nil {
				t.Fatal(err)
			}
			marker := strings.Split(core.RosterLine(f.sd, "worker"), "\t")[jailRow]
			f.runOK(t, "release", "worker")
			script := func(terminal string) {
				writeLifecycleRules(t, f.bin, append([]fakecli.Rule{{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + terminal + `]}`}}, idle...))
			}
			script(tc.terminal)
			code, _, stderr := f.run(t, "dispatch", "worker", f.brief(t), "--no-wait")
			if code != 3 || !strings.Contains(stderr, "(it opens with the defaults of the role for the rest)") {
				t.Fatalf("dispatch: code=%d stderr=%q", code, stderr)
			}
			f.assertSidecar(t, "refusal", tc.paths && tc.terminal != gone)
			for _, command := range printedCommands(t, stderr) {
				f.runOK(t, command...)
				if command[0] == "release" {
					script("")
				}
			}
			row := strings.Split(core.RosterLine(f.sd, "worker"), "\t")
			if len(row) <= jailRow || row[jailRow] != marker || row[2] != "claude" {
				t.Fatalf("the new worker is not in the jail %q: %q", marker, row)
			}
			request, err := os.ReadFile(f.rpcRequest)
			if err != nil || !strings.Contains(string(request), "ai-jail") || row[6] != f.cwd || strings.Contains(string(request), soh623Canonical(t, f.reopenHcFixture, gate)) != tc.paths {
				t.Fatalf("launch=%s err=%v, want the read-only path: %v", request, err, tc.paths)
			}
			f.assertSidecar(t, "spawn", tc.paths)
		})
	}
	// What cannot be read back is said, never dropped.
	for _, tc := range []struct{ name, note string }{
		{"unreadable_paths", "(it opens with the defaults of the role for the rest and without its read-only paths, which cannot be read back)"},
		{"malformed_jail", "(the old worker ran in a jail that cannot be read back: add --ai-jail to keep the new one in it)"},
		{"malformed_row", "(the old worker ran in a jail that cannot be read back: add --ai-jail to keep the new one in it)"},
		{"no_stored_row", "(the old worker ran in a jail that cannot be read back: add --ai-jail to keep the new one in it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, idle := newReleasedJailFixture(t)
			row := core.RosterLine(f.sd, "worker")
			switch tc.name {
			case "unreadable_paths":
				soh623SeedSidecar(t, f.reopenHcFixture, "relative.sh\n")
			case "malformed_jail":
				row = strings.Replace(row, "ai-jail:v1:", "ai-jail:v1:relative", 1)
			case "malformed_row":
				if err := os.Remove(f.sidecar); err != nil {
					t.Fatal(err)
				}
				row = strings.Replace(row, "\tt7\t", "\tt6\t", 1)
			case "no_stored_row":
				row = ""
			}
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(adoptRegistryRow("worker", "t7", "claude", row)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeLifecycleRules(t, f.bin, append([]fakecli.Rule{{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + gone + `]}`}}, idle...))
			if code, _, stderr := f.run(t, "dispatch", "worker", f.brief(t), "--no-wait"); code != 3 || !strings.HasSuffix(stderr, tc.note+"\n") {
				t.Fatalf("code=%d stderr=%q want the note %q", code, stderr, tc.note)
			}
		})
	}
	// One row is gone, and the other one still names a live terminal.
	t.Run("another_row_is_alive", func(t *testing.T) {
		f, idle := newReleasedJailFixture(t)
		row := core.RosterLine(f.sd, "worker")
		if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rows := adoptRegistryRow("worker", "t9", "claude", strings.Replace(row, "\tt7\t", "\tt9\t", 1)) + "\n" + adoptRegistryRow("worker", "t7", "claude", row) + "\n"
		if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(rows), 0o600); err != nil {
			t.Fatal(err)
		}
		writeLifecycleRules(t, f.bin, append([]fakecli.Rule{
			{Argv: []string{"get", "t9", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
			{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + adoptTerminal("t7", "worker", "t1", "working", "claude-code") + `]}`},
		}, idle...))
		code, _, stderr := f.run(t, "dispatch", "worker", f.brief(t), "--no-wait")
		if code != 3 || !strings.Contains(stderr, "'worker' (t7) was not taken back: it is not idle (working)") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		if registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv")); err != nil || strings.Contains(string(registry), "t9") || !strings.Contains(string(registry), "worker\tt7\t") {
			t.Fatalf("registry=%q err=%v", registry, err)
		}
		f.assertSidecar(t, "refusal", true)
	})
}

// A full lane names a worker that a release can close now, or the wait that
// makes one closable.
func TestDispatchReleasedWorkerFullLaneNamesTheWayOut(t *testing.T) {
	for _, tc := range []struct{ name, other, third, want string }{
		{"all_working", "working", "working", "Wait for one (soho wait other), release it (soho release other --close), then retry.\n"},
		{"one_idle", "working", "idle", "Release one (soho release third --close), then retry.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.env["SOHO_LANES"], f.env["SOHO_LANE_BUILD_PANES"], f.env["SOHO_MAX_WORKERS"] = "on", "2", "4"
			f.release(t)
			f.writeRoster(t, adoptRow("other", "t8", "implementer", f.root), adoptRow("third", "t6", "implementer", f.root))
			writeLifecycleRules(t, f.bin, append([]fakecli.Rule{
				{Argv: []string{"get", "other", "--json"}, Stdout: adoptTerminal("t8", "other", "t1", tc.other, "codex")},
				{Argv: []string{"get", "third", "--json"}, Stdout: adoptTerminal("t6", "third", "t1", tc.third, "codex")},
			}, adoptRules(adoptIdleWorker)...))
			code, _, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
			if want := "soho: dispatch: lane 'build' is full (2 of 2: other third). 'worker' stays released; nothing was sent. " + tc.want; code != 10 || stderr != want {
				t.Fatalf("code=%d stderr=%q want 10 %q", code, stderr, want)
			}
		})
	}
}

// Every command a refusal prints is run as printed, in order.
func TestDispatchReleasedWorkerRemediesWork(t *testing.T) {
	listing := func(state, name, parent, app string) string {
		return adoptTerminal("t7", name, parent, state, app)
	}
	const row = "the whole row"
	for _, tc := range []struct{ name, terminal, stored string }{
		{"busy", listing("working", "worker", "t1", "codex"), row},
		{"blocked", listing("blocked", "worker", "t1", "codex"), row},
		{"other_parent", listing("idle", "worker", "t2", "codex"), row},
		{"other_kind", listing("idle", "worker", "t1", "claude-code"), row},
		{"busy_other_parent", listing("working", "worker", "t2", "codex"), row},
		{"blocked_other_kind", listing("blocked", "worker", "t1", "claude-code"), row},
		{"no_stored_row", listing("idle", "worker", "t1", "codex"), ""},
		{"malformed_row", listing("idle", "worker", "t1", "codex"), "worker\tt7"},
		{"renamed", listing("idle", "someone", "t1", "codex"), row},
		{"gone", adoptTerminal("t8", "other", "t1", "idle", "codex"), row},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			if tc.stored == row {
				tc.stored = adoptRow("worker", "t7", "implementer", f.cwd)
			}
			if err := os.WriteFile(filepath.Join(f.root, "roles", "implementer.md"), []byte("---\nkind: claude\n---\nRole body.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(adoptRegistryRow("worker", "t7", "codex", tc.stored)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			base := f.rules(t)
			script := func(terminals string) {
				state := "idle"
				for _, word := range []string{"working", "blocked"} {
					if strings.Contains(terminals, `"state":"`+word+`"`) {
						state = word
					}
				}
				writeLifecycleRules(t, f.bin, append([]fakecli.Rule{
					{Argv: []string{"get", "worker", "--json"}, Stdout: hcWorkerGet(5, state)},
					{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + terminals + `]}`},
				}, base...))
			}
			script(tc.terminal)
			code, _, stderr := f.run(t, "dispatch", "worker", f.brief(t), "--no-wait")
			if code != 3 {
				t.Fatalf("dispatch: code=%d stderr=%q", code, stderr)
			}
			for _, command := range printedCommands(t, stderr) {
				f.runOK(t, command...)
				if command[0] == "release" {
					script("")
				}
			}
			spawned := strings.HasPrefix(core.RosterLine(f.sd, "worker"), "worker\tt7\tclaude\timplementer\t")
			if waits := strings.Contains(stderr, "Run the same command again when it is idle"); waits == spawned {
				t.Fatalf("stderr=%q roster=%q", stderr, core.RosterLine(f.sd, "worker"))
			} else if waits {
				// The first way out: the same dispatch, now that it is idle.
				if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(adoptRegistryRow("worker", "t7", "codex", tc.stored)+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				script(listing("idle", "worker", "t1", "codex"))
				f.runOK(t, "dispatch", "worker", f.brief(t), "--no-wait")
			}
		})
	}
}
