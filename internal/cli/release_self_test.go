package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-921: release, accept and reopen refuse the terminal they run in.

var releaseForms = [][]string{{}, {"--close"}, {"--force"}, {"--close", "--force"}}

// treeState maps every path below root to its content, so a test can prove
// that a command wrote and removed nothing.
func treeState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			out[path] = entry.Type().String()
			return nil
		}
		raw, err := os.ReadFile(path)
		out[path] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func wantSameTree(t *testing.T, root string, before map[string]string) {
	t.Helper()
	after := treeState(t, root)
	for path, content := range before {
		if got, ok := after[path]; !ok || got != content {
			t.Errorf("%s changed: present=%v content=%q; want %q", path, ok, got, content)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("%s was created", path)
		}
	}
}

func wantSelfRefusal(t *testing.T, code int, out, stderr, command, name, terminal string) {
	t.Helper()
	for _, part := range []string{command + ": '" + name + "'", "(" + terminal + ")", "ends by writing its report", "the orchestrator releases it"} {
		if !strings.Contains(stderr, part) {
			t.Errorf("stderr=%q; want it to hold %q", stderr, part)
		}
	}
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q; want exit 2 and no stdout", code, out, stderr)
	}
}

// wantOnlyReads fails when the fake CLI log at path holds a call whose verb
// closes, stops or writes to a terminal.
func wantOnlyReads(t *testing.T, path string) {
	t.Helper()
	calls, err := fakecli.ReadCalls(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, call := range calls {
		line := strings.Join(call.Argv, " ")
		for _, verb := range []string{"kill", "rm", "send", "pane close", "pane report-metadata", "agent start", "pane split"} {
			if line == verb || strings.HasPrefix(line, verb+" ") {
				t.Errorf("the refused command called %q", line)
			}
		}
	}
}

const hcSelfWorker = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"labels":{"soho.session":"sX"},"status":{"state":"idle"}}`

func TestReleaseRefusesItsOwnTerminal(t *testing.T) {
	for _, form := range releaseForms {
		name := "plain"
		if len(form) > 0 {
			name = strings.Join(form, " ")
		}
		t.Run("legacy "+name, func(t *testing.T) {
			f := newProcsFixture(t)
			pid := f.sleeper(t)
			if code, _, errOut := f.run(t, "procs", "add", itoa(pid)); code != 0 {
				t.Fatalf("procs add: code=%d err=%q", code, errOut)
			}
			dir := filepath.Join(f.env["TMPDIR"], "copy")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := core.WriteCopies(f.state, []core.CopyRow{{Path: dir, Owner: "worker", Pane: "p-worker", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "add"}}); err != nil {
				t.Fatal(err)
			}
			addReleaseReport(t, f.state, "worker", false)
			before := treeState(t, f.state)
			code, out, stderr := runIn(t, append([]string{"release", "worker"}, form...), f.env, f.cwd)
			wantSelfRefusal(t, code, out, stderr, "release", "worker", "p-worker")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.fakeDir, "herdr.calls.jsonl"))
			if _, err := os.Stat(dir); err != nil {
				t.Errorf("the copy is gone: %v", err)
			}
			if _, _, live := platform.ProcStartIdentity(pid, f.env); live != platform.ProcRunning {
				t.Errorf("the process of the worker was stopped (%v)", live)
			}
		})
		t.Run("hc "+name, func(t *testing.T) {
			f := newReleaseHcFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"kill"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
				{Argv: []string{"rm"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
			})
			addReleaseReport(t, f.sd, "worker", false)
			f.env["HC_TERMINAL_ID"] = "t7"
			before := treeState(t, f.state)
			code, out, stderr := f.run(t, append([]string{"worker"}, form...)...)
			wantSelfRefusal(t, code, out, stderr, "release", "worker", "t7")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.bin, "hc.calls.jsonl"))
		})
	}
}

// A nested orchestrator has a roster row of its own and releases its worker
// in each form; so does a caller whose SOHO_AGENT is the worker's name but
// whose terminal is another one. Only the terminal decides.
func TestReleaseFromAnotherTerminalStillWorks(t *testing.T) {
	for _, form := range releaseForms {
		name := strings.Join(append([]string{"release"}, form...), " ")
		t.Run("legacy "+name, func(t *testing.T) {
			f := newReleaseFixture(t, "idle", "")
			f.appendRow(t, releaseRow("nested", "p-nested", "1", "implementer", false, "/tmp/work"))
			f.env["HERDR_PANE_ID"], f.env["SOHO_AGENT"] = "p-nested", "worker"
			addReleaseReport(t, f.state, "worker", false)
			r := f.run(t, append([]string{"worker"}, form...)...)
			if r.code != 0 || !strings.Contains(r.stdout, "released worker\n") {
				t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
			}
			if core.RosterLine(f.state, "worker") != "" || core.RosterLine(f.state, "nested") == "" {
				t.Fatalf("roster=%q; want only the worker gone", core.RosterRows(f.state))
			}
		})
		t.Run("hc "+name, func(t *testing.T) {
			f := newReleaseHcFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"kill"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
				{Argv: []string{"rm"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
			})
			roster := filepath.Join(f.sd, "agents.tsv")
			raw, err := os.ReadFile(roster)
			if err != nil {
				t.Fatal(err)
			}
			// The kind has no managed exit, so --close is kill plus rm.
			rows := strings.Replace(string(raw), "\tcodex\t", "\tcrush\t", 1) + "nested\tt1\tcodex\timplementer\topenai\t1\t" + f.root + "\tnow\tgpt-5\ttask\timplementer\t\n"
			if err := os.WriteFile(roster, []byte(rows), 0o600); err != nil {
				t.Fatal(err)
			}
			f.env["SOHO_AGENT"] = "worker"
			addReleaseReport(t, f.sd, "worker", false)
			code, out, stderr := f.run(t, append([]string{"worker"}, form...)...)
			if code != 0 || !strings.Contains(out, "released worker\n") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if core.RosterLine(f.sd, "worker") != "" || core.RosterLine(f.sd, "nested") == "" {
				t.Fatalf("roster=%q; want only the worker gone", core.RosterRows(f.sd))
			}
		})
	}
}

// The identity of the caller, on the legacy transport: a name that is in the
// roster twice is refused from either terminal; without a pane, or when the
// plugin panel acts for the focused pane, release works as before.
func TestReleaseSelfIdentity(t *testing.T) {
	run := func(t *testing.T, setup func(f *releaseFixture)) releaseRun {
		f := newReleaseFixture(t, "idle", "")
		addReleaseReport(t, f.state, "worker", false)
		setup(f)
		return f.run(t, "worker", "--close")
	}
	for _, pane := range []string{"p-first", "p-worker"} {
		t.Run("the name twice, from "+pane, func(t *testing.T) {
			r := run(t, func(f *releaseFixture) {
				rows := "# header\n" + releaseRow("worker", "p-first", "1", "implementer", false, "/tmp/work") + "\n" + releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work") + "\n"
				if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte(rows), 0o600); err != nil {
					t.Fatal(err)
				}
				f.env["HERDR_PANE_ID"] = pane
			})
			wantSelfRefusal(t, r.code, r.stdout, r.stderr, "release", "worker", pane)
		})
	}
	for name, env := range map[string]map[string]string{
		"no pane":                            {"HERDR_PANE_ID": ""},
		"only the id of the other transport": {"HERDR_PANE_ID": "", "HC_TERMINAL_ID": "p-worker"},
		"the panel acts for the pane":        {"HERDR_PANE_ID": "p-worker", "SOHO_DELEGATED_PANE": "p-worker"},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, func(f *releaseFixture) {
				for key, value := range env {
					f.env[key] = value
				}
			})
			if r.code != 0 || !strings.Contains(r.stdout, "released worker\n") {
				t.Fatalf("code=%d stdout=%q stderr=%q; want the release of before", r.code, r.stdout, r.stderr)
			}
		})
	}
}

func TestReleaseRefusesAReleasedTerminalClosingItself(t *testing.T) {
	for _, form := range [][]string{{"--close"}, {"--close", "--force"}} {
		t.Run("legacy "+strings.Join(form, " "), func(t *testing.T) {
			f := newOrphanReleaseFixture(t, orphanAgents, orphanPanes, "ws:p2", []string{releasedRow("review-3", "ws:p2")}, nil)
			before := treeState(t, f.state)
			r := f.run(t, append([]string{"review-3"}, form...)...)
			wantSelfRefusal(t, r.code, r.stdout, r.stderr, "release", "review-3", "ws:p2")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.fakeDir, "herdr.calls.jsonl"))
		})
		t.Run("hc "+strings.Join(form, " "), func(t *testing.T) {
			f := newReleaseHcFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + hcSelfWorker + `]}`},
			})
			for file, body := range map[string]string{"agents.tsv": "# header\n", "released-panes.tsv": "# header\n" + releasedRow("worker", "t7") + "\n"} {
				if err := os.WriteFile(filepath.Join(f.sd, file), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f.env["HC_TERMINAL_ID"] = "t7"
			before := treeState(t, f.state)
			code, out, stderr := f.run(t, append([]string{"worker"}, form...)...)
			wantSelfRefusal(t, code, out, stderr, "release", "worker", "t7")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.bin, "hc.calls.jsonl"))
		})
	}
	// Released as one worker, the terminal now closes another released one.
	t.Run("another released worker", func(t *testing.T) {
		f := newOrphanReleaseFixture(t, orphanAgents, orphanPanes, "ws:p7", []string{releasedRow("mine", "ws:p7"), releasedRow("review-3", "ws:p2")}, []fakecli.Rule{
			{Argv: []string{"agent", "get", "review-3"}, Stdout: `{"result":{"agent":{"name":"review-3","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "close", "ws:p2"}},
			{Argv: []string{"pane", "get"}, ArgvPrefix: true, Stdout: `{"result":{"pane":{"pane_id":"ws:p2"}}}`},
		})
		r := f.run(t, "review-3", "--close")
		if r.code != 0 || len(callsTo(r.calls, "pane", "close", "ws:p2")) != 1 || len(releasedPanesRows(t, f.state, "mine")) != 1 {
			t.Fatalf("code=%d stdout=%q stderr=%q calls=%v; want only review-3 closed", r.code, r.stdout, r.stderr, r.calls)
		}
	})
	// The name was given to a new worker: the command targets that one.
	t.Run("a new worker has the name", func(t *testing.T) {
		f := newReleaseFixture(t, "idle", "")
		addReleaseReport(t, f.state, "worker", false)
		if err := os.WriteFile(filepath.Join(f.state, "released-panes.tsv"), []byte("# header\n"+releasedRow("worker", "p-old")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.env["HERDR_PANE_ID"] = "p-old"
		if r := f.run(t, "worker", "--close"); r.code != 0 || !strings.Contains(r.stdout, "released worker\n") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})
}

func TestAcceptRefusesItsOwnTerminal(t *testing.T) {
	for _, args := range [][]string{{"accept", "worker"}, {"accept", "worker", "--keep", "next round"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f := soh768HcAcceptFixture(t, soh768FinishedReport)
			f.env["HC_TERMINAL_ID"] = "t7"
			setHcRules(t, f.bin, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcSelfWorker},
				{Argv: []string{"read", "worker", "--lines", "0", "--json"}, ArgvPrefix: true, Stdout: `{"text":""}`},
				{Argv: []string{"kill"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
				{Argv: []string{"rm"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
			})
			before := treeState(t, f.sd)
			code, out, stderr := runIn(t, args, f.env, f.cwd)
			wantSelfRefusal(t, code, out, stderr, "accept", "worker", "t7")
			wantSameTree(t, f.sd, before)
			wantOnlyReads(t, filepath.Join(f.bin, "hc.calls.jsonl"))
		})
	}
}

func TestReopenRefusesItsOwnTerminal(t *testing.T) {
	for _, form := range [][]string{{}, {"--force"}, {"--redispatch"}} {
		t.Run("hc "+strings.Join(form, " "), func(t *testing.T) {
			f := newReopenHcFixture(t)
			f.env["HC_TERMINAL_ID"] = "t7"
			before := treeState(t, f.state)
			code, out, stderr := f.run(t, append([]string{"reopen", "worker"}, form...)...)
			wantSelfRefusal(t, code, out, stderr, "reopen", "worker", "t7")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.bin, "hc.calls.jsonl"))
		})
		t.Run("legacy "+strings.Join(form, " "), func(t *testing.T) {
			f := newReopenFixture(t, "idle")
			setReopenRules(t, f)
			f.env["HERDR_PANE_ID"] = "p-worker"
			before := treeState(t, f.state)
			r := f.reopen(t, append([]string{"worker"}, form...)...)
			wantSelfRefusal(t, r.code, r.stdout, r.stderr, "reopen", "worker", "p-worker")
			wantSameTree(t, f.state, before)
			wantOnlyReads(t, filepath.Join(f.fakeDir, "herdr.calls.jsonl"))
		})
	}
}

// A worker that was released without --close is out of the roster, and reopen
// takes such a worker back before it closes it: from its own terminal the
// command is refused all the same.
func TestReopenRefusesItsOwnReleasedTerminal(t *testing.T) {
	f := newReopenFixture(t, "idle")
	setReopenRules(t, f)
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# roster\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "released-panes.tsv"), []byte("# header\n"+releasedRow("worker", "p-worker")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["HERDR_PANE_ID"] = "p-worker"
	before := treeState(t, f.state)
	r := f.reopen(t, "worker")
	wantSelfRefusal(t, r.code, r.stdout, r.stderr, "reopen", "worker", "p-worker")
	wantSameTree(t, f.state, before)
	wantOnlyReads(t, filepath.Join(f.fakeDir, "herdr.calls.jsonl"))
}
