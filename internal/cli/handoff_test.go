package cli

// SOH-504 slice 1: `soho handoff <terminal>` under transport=hc. The fake-hc
// technique is the one the bind and init/title tests use (fakecli.Install on
// PATH plus SOHO_FAKECLI_CONFIG): the fake records every call in a JSONL log
// and answers with scripted JSON, so every refusal is proved before the
// first transport call and every mutation through the transport.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	handoffSession       = "hs"
	handoffCaller        = "told"
	handoffTarget        = "tnew"
	handoffWorkerTerm    = "twork"
	handoffWorker2Term   = "twork2"
	handoffWakeTerm      = "t9"
	handoffOtherWakeTerm = "t10"
	handoffChildTerm     = "tchild"
)

// handoffTargetGets scripts the three `get tnew --json` reads the command
// makes: the live/identity pre-check (Carrying precheckLabel when set), the
// root-check detail and the label read-back. stick decides whether the
// read-back record carries the session label — the label that stuck; when it
// does not, the read-back sees the fallback session instead.
func handoffTargetGets(repo string, stick bool, app, cwd, precheckLabel string) []fakecli.Rule {
	if cwd == "" {
		cwd = repo
	}
	record := func(labels map[string]any) string {
		rec := map[string]any{
			"address": handoffTarget,
			"name":    "neworch",
			"state":   "live",
			"cwd":     cwd,
			"status":  map[string]any{"state": "working", "app": app},
		}
		if labels != nil {
			rec["labels"] = labels
		}
		data, _ := json.Marshal(rec)
		return string(data)
	}
	var precheck string
	if precheckLabel != "" {
		precheck = record(map[string]any{"soho.session": precheckLabel})
	} else {
		precheck = record(nil)
	}
	readback := record(nil)
	if stick {
		readback = record(map[string]any{"soho.session": handoffSession})
	}
	return []fakecli.Rule{
		{Argv: []string{"get", handoffTarget, "--json"}, Call: 1, Stdout: precheck},
		{Argv: []string{"get", handoffTarget, "--json"}, Call: 2, Stdout: record(nil)},
		{Argv: []string{"get", handoffTarget, "--json"}, Call: 3, Stdout: readback},
	}
}

type handoffFixtureOpts struct {
	targetApp          string         // the target's status.app (default claude)
	targetCwd          string         // the cwd the target reads carry (default the repo)
	targetNoStick      bool           // the read-back label does not stick
	readbackFinished   bool           // the read-back sees the target finished
	targetPrecheck     string         // the session label the pre-check read carries
	targetGets         []fakecli.Rule // replaces the scripted target reads entirely
	extraRules         []fakecli.Rule // joins the fake hc rule set
	labelFails         bool           // the label call fails (exit 9)
	listing            string         // replaces the default live listing
	noRecord           bool           // skips planting the orchestrator record
	recordTerminal     string         // the terminal of the planted record (default the caller)
	otherSessionRecord bool           // plants another session's record naming the target
	plantWakes         bool           // plants the caller's and another terminal's wake records
	plantSummary       bool           // plants the report/task pointers and the registries
}

// newHandoffFixture is the handoff project: a Git repo, the fake hc knowing
// the caller, the target, two workers, the caller's wake, another terminal's
// wake and one other child of the caller, and the session's planted state.
func newHandoffFixture(t *testing.T, opts handoffFixtureOpts) (platform.Env, string, string, []byte) {
	t.Helper()
	env, repo := commandFixture(t)
	fakeDir := t.TempDir()
	caller := hcRecord(handoffCaller, "orch", repo, "claude", handoffSession)
	app := opts.targetApp
	if app == "" {
		app = "claude"
	}
	targetGets := opts.targetGets
	if targetGets == nil {
		targetGets = handoffTargetGets(repo, !opts.targetNoStick, app, opts.targetCwd, opts.targetPrecheck)
	}
	if opts.readbackFinished {
		last := &targetGets[len(targetGets)-1]
		last.Stdout = strings.Replace(last.Stdout, `"state":"live"`, `"state":"finished"`, 1)
	}
	listing := opts.listing
	if listing == "" {
		listing = fmt.Sprintf(`{"terminals":[`+
			`{"address":%q,"name":"orch","state":"live","cwd":%q,"labels":{"soho.session":%q},"status":{"state":"working","app":"claude"}},`+
			`{"address":%q,"name":"neworch","state":"live","cwd":%q,"status":{"state":"working","app":"claude"}},`+
			`{"address":%q,"name":"worker1","state":"live","cwd":%q,"labels":{"soho.session":%q},"status":{"state":"idle","app":"claude"}},`+
			`{"address":%q,"name":"worker2","state":"live","cwd":%q,"labels":{"soho.session":%q},"status":{"state":"working","app":"codex"}},`+
			`{"address":%q,"name":"wake-w1","state":"live","parent":%q,"status":{"state":"idle"}},`+
			`{"address":%q,"name":"wake-w3","state":"live","parent":"tother","status":{"state":"idle"}},`+
			`{"address":%q,"name":"prwatch","state":"live","parent":%q,"argv":["node","watch.js"],"status":{"state":"working"}}`+
			`]}`,
			handoffCaller, repo, handoffSession,
			handoffTarget, repo,
			handoffWorkerTerm, repo, handoffSession,
			handoffWorker2Term, repo, handoffSession,
			handoffWakeTerm, handoffCaller,
			handoffOtherWakeTerm,
			handoffChildTerm, handoffCaller)
	}
	labelRule := fakecli.Rule{Argv: []string{"label", handoffTarget, "soho.session=" + handoffSession, "--json"}}
	if opts.labelFails {
		labelRule.Code = 9
		labelRule.Stderr = `{"error":{"kind":"other","message":"label refused"}}`
	}
	rules := []fakecli.Rule{
		{Argv: []string{"get", handoffCaller, "--json"}, Stdout: caller},
	}
	rules = append(rules, targetGets...)
	rules = append(rules,
		fakecli.Rule{Argv: []string{"get", handoffChildTerm, "--json"}, Stdout: fmt.Sprintf(`{"address":%q,"name":"prwatch","state":"live","parent":%q,"argv":["node","watch.js"],"status":{"state":"working"}}`, handoffChildTerm, handoffCaller)},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: listing},
		labelRule,
		fakecli.Rule{Argv: []string{"kill", handoffWakeTerm, "--json"}},
		fakecli.Rule{Argv: []string{"rm", handoffWakeTerm, "--json"}},
	)
	rules = append(rules, opts.extraRules...)
	if _, err := fakecli.Install(t, fakeDir, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, fakeDir, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, fakeDir)
	env = withHostGit(t, env, fakeDir)
	env["SOHO_TRANSPORT"] = "hc"
	env["HC_TERMINAL_ID"] = handoffCaller

	state := env["SOHO_DIR"]
	sess := filepath.Join(state, handoffSession)
	if err := os.MkdirAll(sess, 0o700); err != nil {
		t.Fatal(err)
	}
	terminal := opts.recordTerminal
	if terminal == "" {
		terminal = handoffCaller
	}
	var recordBytes []byte
	if !opts.noRecord {
		rec := recordJSON{Schema: 1, ProjectRoot: repo, SessionID: handoffSession, Terminal: terminal, Name: "orch", Kind: "claude", StartedMS: 42, Task: "objective"}
		recordBytes, _ = json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(sess, "orchestrator.json"), recordBytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if opts.otherSessionRecord {
		other := filepath.Join(state, "hsOther")
		if err := os.MkdirAll(other, 0o700); err != nil {
			t.Fatal(err)
		}
		rec := recordJSON{Schema: 1, ProjectRoot: repo, SessionID: "hsOther", Terminal: handoffTarget, Name: "other", Kind: "claude", StartedMS: 7, Task: "other"}
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(other, "orchestrator.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	roster := "# name\tpane\tkind\trole\nworker1\t" + handoffWorkerTerm + "\tclaude\timplementer\nworker2\t" + handoffWorker2Term + "\tcodex\treviewer\n"
	if err := os.WriteFile(filepath.Join(sess, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	if opts.plantWakes {
		wakes := filepath.Join(sess, "wakes")
		if err := os.MkdirAll(wakes, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wakes, handoffWakeTerm), []byte("worker1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wakes, handoffOtherWakeTerm), []byte("worker3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if opts.plantSummary {
		for name, content := range map[string]string{
			"last-report-worker1":      filepath.Join(sess, "reports", "worker1.md") + "\n",
			"task-worker1":             "implementer: objective\n",
			"task-report-worker1.json": "{}\n",
			"copies.tsv":               "path\towner\tpane\tcreated\tsource\torigin\n/tmp/copy1\tworker1\t" + handoffWorkerTerm + "\t2026-12-05T00:00:00Z\t-\tmutation-copy\n",
			"procs.tsv":                "pid\tstarted\tname\towner\tpane\tcreated\n4242\t10:00:00\tnode\tworker1\t" + handoffWorkerTerm + "\t2026-12-05T00:00:00Z\n",
		} {
			if err := os.WriteFile(filepath.Join(sess, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return env, repo, fakeDir, recordBytes
}

// runHandoff runs `soho handoff <argv...>` capturing the exit code and both
// writers.
func runHandoff(t *testing.T, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := Run(append([]string{"handoff"}, argv...), env.Clone())
	return code, out.String(), errOut.String()
}

// handoffCalls is the joined argv of every recorded fake hc call.
func handoffCalls(t *testing.T, fakeDir string) []string {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(fakeDir, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, call := range calls {
		out = append(out, strings.Join(call.Argv, " "))
	}
	return out
}

// assertHandoffUntouched proves a refusal changed nothing: the planted
// record is byte-identical, no summary exists and no mutating hc call
// (label, kill, rm) was made.
func assertHandoffUntouched(t *testing.T, env platform.Env, fakeDir string, recordBytes []byte) {
	t.Helper()
	assertHandoffRecordIntact(t, env, recordBytes)
	for _, call := range handoffCalls(t, fakeDir) {
		if strings.HasPrefix(call, "label ") || strings.HasPrefix(call, "kill ") || strings.HasPrefix(call, "rm ") {
			t.Fatalf("a mutating hc call was made after a refusal: %s", call)
		}
	}
}

// assertHandoffPartial proves a partial result (exit 6) rewrote nothing:
// the planted record is byte-identical, no summary exists and no wake was
// closed. The label attempt itself is allowed — it is the step that failed.
func assertHandoffPartial(t *testing.T, env platform.Env, fakeDir string, recordBytes []byte) {
	t.Helper()
	assertHandoffRecordIntact(t, env, recordBytes)
	for _, call := range handoffCalls(t, fakeDir) {
		if strings.HasPrefix(call, "kill ") || strings.HasPrefix(call, "rm ") {
			t.Fatalf("a wake was closed after the partial: %s", call)
		}
	}
}

func assertHandoffRecordIntact(t *testing.T, env platform.Env, recordBytes []byte) {
	t.Helper()
	if recordBytes != nil {
		data, err := os.ReadFile(filepath.Join(env["SOHO_DIR"], handoffSession, "orchestrator.json"))
		if err != nil || !bytes.Equal(data, recordBytes) {
			t.Fatalf("the record changed: %q err=%v", data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")); !os.IsNotExist(err) {
		t.Fatalf("a summary exists: %v", err)
	}
}

// assertNoTargetCall fails when the transport was asked about the target or
// mutated a terminal: only the session layer's read of the caller is
// allowed after these refusals.
func assertNoTargetCall(t *testing.T, fakeDir string) {
	t.Helper()
	for _, call := range handoffCalls(t, fakeDir) {
		if call != "get "+handoffCaller+" --json" {
			t.Fatalf("an unexpected hc call: %s", call)
		}
	}
}

// TestHandoffUsageAndTransportRefusals: the invocation refusals come before
// any transport call (a non-hc transport leaves both logs empty).
func TestHandoffUsageAndTransportRefusals(t *testing.T) {
	t.Run("no-argument", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		code, out, stderr := runHandoff(t, env)
		if code != 2 || out != "" || !strings.Contains(stderr, "handoff: usage: soho handoff <terminal>") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("two-arguments", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		code, out, stderr := runHandoff(t, env, handoffTarget, "extra")
		if code != 2 || out != "" || !strings.Contains(stderr, "handoff: usage: soho handoff <terminal>") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("flag-argument", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		code, _, stderr := runHandoff(t, env, "--force")
		if code != 2 || !strings.Contains(stderr, "handoff: usage: soho handoff <terminal>") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("invalid-name", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		code, _, stderr := runHandoff(t, env, "t1; rm")
		if code != 2 || !strings.Contains(stderr, "is not a valid Core terminal name") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
		assertNoTargetCall(t, fakeDir)
	})
	t.Run("non-hc-transport", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		env["SOHO_TRANSPORT"] = "herdr"
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 2 || out != "" || !strings.Contains(stderr, "handoff: needs transport=hc") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		// The refusal comes before any transport call: both logs are empty.
		if calls := handoffCalls(t, fakeDir); len(calls) != 0 {
			t.Fatalf("the non-hc refusal made transport calls: %v", calls)
		}
		if n := herdrCallCount(t, fakeDir); n != 0 {
			t.Fatalf("the non-hc refusal made %d herdr calls", n)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("not-inside-an-hc-terminal", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		delete(env, "HC_TERMINAL_ID")
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 2 || out != "" || !strings.Contains(stderr, "not inside an hc terminal") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("nowrite", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		env["SOHO_NOWRITE"] = "1"
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 2 || out != "" || !strings.Contains(stderr, "SOHO_NOWRITE=1 is read-only") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
}

// TestHandoffCallerRefusals: the caller checks refuse with 4 (state) or 3
// (not the orchestrator), each before any change.
func TestHandoffCallerRefusals(t *testing.T) {
	t.Run("no-record", func(t *testing.T) {
		env, _, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{noRecord: true})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 4 || out != "" || !strings.Contains(stderr, "no initialized orchestrator record") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, nil)
	})
	t.Run("unreadable-record", func(t *testing.T) {
		env, _, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{})
		path := filepath.Join(env["SOHO_DIR"], handoffSession, "orchestrator.json")
		if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 4 || out != "" || !strings.Contains(stderr, "the orchestrator record is unreadable") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, nil)
	})
	t.Run("record-names-another-terminal", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{recordTerminal: "telse"})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "is not the orchestrator of the session") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
}

// TestHandoffTargetRefusals: every target refusal names its cause, exits 3
// and changes nothing.
func TestHandoffTargetRefusals(t *testing.T) {
	t.Run("target-is-the-caller", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		code, out, stderr := runHandoff(t, env, handoffCaller)
		if code != 3 || out != "" || !strings.Contains(stderr, "the target is the caller terminal") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
		assertNoTargetCall(t, fakeDir)
	})
	t.Run("target-not-live", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{
			targetGets: []fakecli.Rule{
				{Argv: []string{"get", handoffTarget, "--json"}, Stdout: `{"address":"tnew","state":"finished","status":{"app":"claude"}}`},
			},
		})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "is not live") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("target-is-a-worker", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		// The target holds a worker row of the session roster.
		rosterPath := filepath.Join(env["SOHO_DIR"], handoffSession, "agents.tsv")
		roster, err := os.ReadFile(rosterPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rosterPath, append(roster, []byte("worker3\t"+handoffTarget+"\tclaude\timplementer\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "holds a worker row of the session roster") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("target-orchestrates-another-session", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{
			targetPrecheck:     "hsOther",
			otherSessionRecord: true,
		})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "already orchestrates the session hsOther") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("target-other-project-root", func(t *testing.T) {
		other, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		git := exec.Command("git", "init", "-q")
		git.Dir = other
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git init: %s: %v", out, err)
		}
		// The target's cwd resolves to another project root.
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetCwd: other})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "project root does not match") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
	t.Run("target-names-no-known-kind", func(t *testing.T) {
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetApp: "zsh"})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 3 || out != "" || !strings.Contains(stderr, "names no known kind") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		assertHandoffUntouched(t, env, fakeDir, record)
	})
}

// handoffSummaryJSON is the <state>/handoff.json document as the test reads
// it.
type handoffSummaryJSON struct {
	Session     string `json:"session"`
	From        string `json:"from"`
	To          string `json:"to"`
	Timestamp   int64  `json:"timestamp"`
	ProjectRoot string `json:"project_root"`
	Workers     []struct {
		Name     string `json:"name"`
		Role     string `json:"role"`
		Terminal string `json:"terminal"`
		State    string `json:"state"`
	} `json:"workers"`
	Reports []string `json:"reports"`
	Tasks   []string `json:"tasks"`
	Wakes   []struct {
		Terminal string   `json:"terminal"`
		Agents   []string `json:"agents"`
		Rearm    string   `json:"rearm"`
	} `json:"wakes"`
	Children []struct {
		Name    string   `json:"name"`
		Address string   `json:"address"`
		Argv    []string `json:"argv"`
	} `json:"children"`
	Resources struct {
		Copies []struct {
			Path  string `json:"path"`
			Owner string `json:"owner"`
		} `json:"copies"`
		Procs []struct {
			Pid   int    `json:"pid"`
			Name  string `json:"name"`
			Owner string `json:"owner"`
		} `json:"procs"`
		CopiesErr string `json:"copies_error"`
		ProcsErr  string `json:"procs_error"`
	} `json:"resources"`
}

// TestHandoffHappyPath: the full handoff — the label call and its read-back,
// the record rewritten with the target's identity and the preserved start,
// the summary published, the caller's wake closed through the transport and
// the other terminal's wake untouched, the one-line JSON plus the guidance
// line.
func TestHandoffHappyPath(t *testing.T) {
	env, repo, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true, plantSummary: true})
	code, out, stderr := runHandoff(t, env, handoffTarget)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout holds %d lines: %q", len(lines), out)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("the stdout JSON line: %v: %s", err, lines[0])
	}
	if parsed["handoff"] != "done" || parsed["session"] != handoffSession || parsed["from"] != handoffCaller || parsed["to"] != handoffTarget {
		t.Fatalf("stdout JSON: %s", lines[0])
	}
	summaryPath := filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")
	if parsed["summary_path"] != summaryPath {
		t.Fatalf("summary_path: %v want %s", parsed["summary_path"], summaryPath)
	}
	if got := parsed["wakes_closed"]; !reflect.DeepEqual(got, []any{handoffWakeTerm}) {
		t.Fatalf("wakes_closed: %v", got)
	}
	// The rearm carries neither --timeout nor --any: the new orchestrator
	// rechooses them.
	if got := parsed["rearm"]; !reflect.DeepEqual(got, []any{"soho wait worker1 --wake --add"}) {
		t.Fatalf("rearm: %v", got)
	}
	children, ok := parsed["children"].([]any)
	if !ok || len(children) != 1 {
		t.Fatalf("children: %v", parsed["children"])
	}
	child, ok := children[0].(map[string]any)
	if !ok || child["name"] != "prwatch" || child["address"] != handoffChildTerm {
		t.Fatalf("child: %v", children[0])
	}
	if argv, _ := child["argv"].([]any); !reflect.DeepEqual(argv, []any{"node", "watch.js"}) {
		t.Fatalf("child argv: %v", child["argv"])
	}
	if !strings.Contains(lines[1], summaryPath) || !strings.Contains(lines[1], "soho wait worker1 --wake --add") {
		t.Fatalf("the guidance line: %q", lines[1])
	}

	// The record: the target's identity, the session start preserved, the
	// task carried over.
	got := readRecordJSON(t, env["SOHO_DIR"], handoffSession)
	want := recordJSON{Schema: 1, ProjectRoot: repo, SessionID: handoffSession, Terminal: handoffTarget, Name: "neworch", Kind: "claude", StartedMS: 42, Task: "objective"}
	if got != want {
		t.Fatalf("record=%+v want %+v", got, want)
	}

	// The summary document.
	data, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	var summary handoffSummaryJSON
	if err := json.Unmarshal(data, &summary); err != nil {
		t.Fatalf("the summary: %v: %s", err, data)
	}
	if summary.Session != handoffSession || summary.From != handoffCaller || summary.To != handoffTarget || summary.ProjectRoot != repo || summary.Timestamp <= 0 {
		t.Fatalf("summary header: %+v", summary)
	}
	if len(summary.Workers) != 2 {
		t.Fatalf("workers: %+v", summary.Workers)
	}
	if summary.Workers[0].Name != "worker1" || summary.Workers[0].Role != "implementer" || summary.Workers[0].Terminal != handoffWorkerTerm || summary.Workers[0].State != "idle" {
		t.Fatalf("worker1: %+v", summary.Workers[0])
	}
	if summary.Workers[1].Name != "worker2" || summary.Workers[1].Role != "reviewer" || summary.Workers[1].Terminal != handoffWorker2Term || summary.Workers[1].State != "working" {
		t.Fatalf("worker2: %+v", summary.Workers[1])
	}
	if !reflect.DeepEqual(summary.Reports, []string{"last-report-worker1"}) {
		t.Fatalf("reports: %v", summary.Reports)
	}
	if !reflect.DeepEqual(summary.Tasks, []string{"task-report-worker1.json", "task-worker1"}) {
		t.Fatalf("tasks: %v", summary.Tasks)
	}
	if len(summary.Wakes) != 1 || summary.Wakes[0].Terminal != handoffWakeTerm || !reflect.DeepEqual(summary.Wakes[0].Agents, []string{"worker1"}) || summary.Wakes[0].Rearm != "soho wait worker1 --wake --add" {
		t.Fatalf("wakes: %+v", summary.Wakes)
	}
	if len(summary.Children) != 1 || summary.Children[0].Name != "prwatch" || summary.Children[0].Address != handoffChildTerm || !reflect.DeepEqual(summary.Children[0].Argv, []string{"node", "watch.js"}) {
		t.Fatalf("children: %+v", summary.Children)
	}
	if len(summary.Resources.Copies) != 1 || summary.Resources.Copies[0].Path != "/tmp/copy1" || summary.Resources.Copies[0].Owner != "worker1" {
		t.Fatalf("copies: %+v", summary.Resources.Copies)
	}
	if len(summary.Resources.Procs) != 1 || summary.Resources.Procs[0].Pid != 4242 || summary.Resources.Procs[0].Name != "node" || summary.Resources.Procs[0].Owner != "worker1" {
		t.Fatalf("procs: %+v", summary.Resources.Procs)
	}
	if summary.Resources.CopiesErr != "" || summary.Resources.ProcsErr != "" {
		t.Fatalf("resource errors: %q %q", summary.Resources.CopiesErr, summary.Resources.ProcsErr)
	}

	// The transport log: the label call, the caller's wake closed through
	// kill then rm, and nothing else touching a terminal: no wake of another
	// parent, no rename, no title, no label on the old terminal.
	calls := handoffCalls(t, fakeDir)
	joined := strings.Join(calls, "|")
	if !strings.Contains(joined, "label "+handoffTarget+" soho.session="+handoffSession+" --json") {
		t.Fatalf("the label call is missing: %v", calls)
	}
	kill, rm := -1, -1
	for i, call := range calls {
		if call == "kill "+handoffWakeTerm+" --json" {
			kill = i
		}
		if call == "rm "+handoffWakeTerm+" --json" {
			rm = i
		}
		if strings.HasPrefix(call, "label "+handoffCaller) || strings.HasPrefix(call, "kill "+handoffOtherWakeTerm) || strings.HasPrefix(call, "rm "+handoffOtherWakeTerm) ||
			strings.Contains(call, "rename") || strings.Contains(call, "title") {
			t.Fatalf("an unexpected mutating call: %s (all: %v)", call, calls)
		}
	}
	if kill < 0 || rm < 0 || kill > rm {
		t.Fatalf("the caller's wake was not closed through kill then rm: %v", calls)
	}
	// The wake records: the caller's closed one is removed, the other
	// terminal's stays.
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffWakeTerm)); !os.IsNotExist(err) {
		t.Fatalf("the closed wake's record remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffOtherWakeTerm)); err != nil {
		t.Fatalf("the other parent's wake record is gone: %v", err)
	}
	// The summary is a regular file on every host; its exact 0600 mode holds
	// where Go reports POSIX mode bits (Windows exposes only the read-only
	// bit, so there it must at least be owner-writable).
	info, err := os.Stat(summaryPath)
	if err != nil {
		t.Fatalf("the summary file: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the summary path is not a regular file: %v", info.Mode())
	}
	if runtime.GOOS == "windows" {
		if info.Mode().Perm()&0o200 == 0 {
			t.Fatalf("summary is not owner-writable on Windows: %v", info.Mode())
		}
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("summary mode: %v want 0600", info.Mode().Perm())
	}
	// The roster is untouched.
	roster, err := os.ReadFile(filepath.Join(env["SOHO_DIR"], handoffSession, "agents.tsv"))
	if err != nil || !strings.Contains(string(roster), "worker1\t"+handoffWorkerTerm) {
		t.Fatalf("the roster changed: %q %v", roster, err)
	}
}

// TestHandoffLabelDoesNotReadBack: when the label does not stick, the run
// answers the partial exit 6 and the record stays intact — the rewrite
// happens only after the read-back proof.
func TestHandoffLabelDoesNotReadBack(t *testing.T) {
	env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetNoStick: true, plantWakes: true})
	code, out, stderr := runHandoff(t, env, handoffTarget)
	if code != 6 || out != "" || !strings.Contains(stderr, "does not read back as session "+handoffSession) || !strings.Contains(stderr, "the orchestrator record was not rewritten") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	assertHandoffPartial(t, env, fakeDir, record)
	// The wake stays armed: nothing past the label was touched.
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffWakeTerm)); err != nil {
		t.Fatalf("the wake record is gone after the partial: %v", err)
	}
}

// TestHandoffTargetEndsBeforeReadBack: a target that was live at the
// pre-check but reads back finished after the label gets the partial exit 6;
// the record and the caller's wake stay intact.
func TestHandoffTargetEndsBeforeReadBack(t *testing.T) {
	env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{readbackFinished: true, plantWakes: true})
	code, out, stderr := runHandoff(t, env, handoffTarget)
	if code != 6 || out != "" || !strings.Contains(stderr, "terminal "+handoffTarget+" is finished after the label") || !strings.Contains(stderr, "the orchestrator record was not rewritten") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	assertHandoffPartial(t, env, fakeDir, record)
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffWakeTerm)); err != nil {
		t.Fatalf("the wake record is gone after the partial: %v", err)
	}
}

// TestHandoffLabelCallFails: a refused label call is the same partial exit
// 6 with its own cause, and the record stays intact.
func TestHandoffLabelCallFails(t *testing.T) {
	env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{labelFails: true})
	code, out, stderr := runHandoff(t, env, handoffTarget)
	if code != 6 || out != "" || !strings.Contains(stderr, "could not label "+handoffTarget) || !strings.Contains(stderr, "label refused") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	assertHandoffPartial(t, env, fakeDir, record)
}

// TestHandoffHelp: the registered command answers its usage line.
func TestHandoffHelp(t *testing.T) {
	env, _ := commandFixture(t)
	code, out, stderr := runHandoff(t, env, "--help")
	if code != 0 || stderr != "" || !strings.Contains(out, "soho handoff <terminal>") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
}

// TestSoh814HandoffWakeAgentsSkipOwnerLine: a wake record written since
// SOH-814 starts with its owner line, which is metadata, never an agent, so
// a handoff lists and rearms only the agents.
func TestSoh814HandoffWakeAgentsSkipOwnerLine(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"owned": "owner t1\nworker1\nworker2\n", "legacy": "worker1\n"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := handoffWakeAgents(filepath.Join(dir, "owned")); strings.Join(got, ",") != "worker1,worker2" {
		t.Fatalf("owned record agents=%q, want worker1,worker2", got)
	}
	if got := handoffWakeAgents(filepath.Join(dir, "legacy")); strings.Join(got, ",") != "worker1" {
		t.Fatalf("legacy record agents=%q, want worker1", got)
	}
	if got := handoffWakeAgents(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("missing record agents=%q, want nil", got)
	}
}
