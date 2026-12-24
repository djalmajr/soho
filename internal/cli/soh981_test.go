package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// recordWorkerConfigDir writes dir into the roster row of "worker", where a
// spawn with a config_dir records it (column 21). An empty dir records none.
func recordWorkerConfigDir(t *testing.T, roster, dir string) {
	t.Helper()
	if dir == "" {
		return
	}
	data, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "worker\t") {
			continue
		}
		row := strings.Split(line, "\t")
		for len(row) < 22 {
			row = append(row, "")
		}
		row[21] = "config-dir:v1:" + dir
		lines[i] = strings.Join(row, "\t")
	}
	writeCLIFile(t, roster, strings.Join(lines, "\n"))
}

func writeCLIFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestDispatchDisplayFollowsTheWorkerAccount (SOH-981): the config.toml that
// decides the warning is the one of the recorded config_dir.
func TestDispatchDisplayFollowsTheWorkerAccount(t *testing.T) {
	const drops = "[shell_environment_policy]\ninclude_only = [\"PATH\"]\n"
	const admits = "[shell_environment_policy]\ninclude_only = [\"WAYLAND_DISPLAY\"]\n"
	for _, tc := range []struct {
		name, caller, worker string
		recorded, warn       bool
	}{
		{"the worker's account drops", admits, drops, true, true},
		{"only the caller's account drops", drops, admits, true, false},
		{"no recorded folder reads the caller's", drops, admits, false, true},
		{"the worker's account has no file", drops, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			f.env["WAYLAND_DISPLAY"] = "secret-display-value"
			f.env["CODEX_HOME"] = filepath.Join(f.root, "caller-codex")
			writeCLIFile(t, filepath.Join(f.env["CODEX_HOME"], "config.toml"), tc.caller)
			worker := filepath.Join(f.root, "worker-codex")
			if tc.worker != "" {
				writeCLIFile(t, filepath.Join(worker, "config.toml"), tc.worker)
			}
			writeCLIFile(t, f.brief, "Type: ui\n\n# Goal\n\nDispatch.\n")
			if tc.recorded {
				recordWorkerConfigDir(t, filepath.Join(f.state, "ws", "agents.tsv"), worker)
			}
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			got := strings.Contains(stderr, "'worker' (codex) does not receive WAYLAND_DISPLAY")
			if code != 0 || got != tc.warn || strings.Contains(out+stderr, "secret-display-value") {
				t.Fatalf("exit=%d warned=%v want %v: %s%s", code, got, tc.warn, out, stderr)
			}
		})
	}
}

// TestDispatchDisplayHelpProbeUsesTheWorkerAccount: the `codex --help` probe
// gets the environment of the recorded account.
func TestDispatchDisplayHelpProbeUsesTheWorkerAccount(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		f.env["CODEX_HOME"] = filepath.Join(f.root, "caller-codex")
		dir, want := "", f.env["CODEX_HOME"]
		if recorded {
			dir = filepath.Join(f.root, "worker-codex")
			want = dir
		}
		recordWorkerConfigDir(t, filepath.Join(f.state, "ws", "agents.tsv"), dir)
		var asked []string
		old := dispatchCodexSupportsNoDaemon
		dispatchCodexSupportsNoDaemon = func(env platform.Env, _ string) bool {
			asked = append(asked, env.Get("CODEX_HOME"))
			return false
		}
		t.Cleanup(func() { dispatchCodexSupportsNoDaemon = old })
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || len(asked) != 1 || asked[0] != want {
			t.Fatalf("recorded=%v: exit=%d asked=%q want %q: %s%s", recorded, code, asked, want, out, stderr)
		}
	}
}

// TestDispatchDisplayClaudeTranscriptOfTheWorkerAccount: the arrival proof
// reads the transcript in the recorded folder. The caller's own folder has a
// transcript of the same session without the prompt.
func TestDispatchDisplayClaudeTranscriptOfTheWorkerAccount(t *testing.T) {
	pinDispatchClock(t)
	f := newClaudeDispatchFixture(t, "working", 5, "id", claudeTranscriptSession, "0")
	f.seedTranscript(t, claudeTranscriptLine("user", "earlier"))
	worker := f.env["CLAUDE_CONFIG_DIR"]
	relative, err := filepath.Rel(worker, f.transcript)
	if err != nil {
		t.Fatal(err)
	}
	f.env["CLAUDE_CONFIG_DIR"] = t.TempDir()
	writeCLIFile(t, filepath.Join(f.env["CLAUDE_CONFIG_DIR"], relative), claudeTranscriptLine("user", "earlier")+"\n")
	recordWorkerConfigDir(t, filepath.Join(f.state, "ws", "agents.tsv"), worker)
	withEarlierReport(t, f)
	appendTranscriptLine(t, f, claudeTranscriptLine("user", claudeDispatchText(f.composed, f.report, true)))
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "queued" {
		t.Fatalf("the transcript in the recorded folder did not prove the arrival: exit=%d %s%s", code, out, stderr)
	}
}

// TestCompactClaudeTranscriptOfTheWorkerAccount: the transcript is looked for
// in the recorded folder, and in the caller's when none is recorded.
func TestCompactClaudeTranscriptOfTheWorkerAccount(t *testing.T) {
	const cwd = "/tmp/dot_work_1"
	for _, tc := range []struct {
		name                   string
		recorded, fileInWorker bool
		want                   string
	}{
		{"recorded folder", true, true, "counted"},
		{"recorded folder without the file", true, false, "missing"},
		{"no recorded folder", false, false, "counted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCompactFixture(t, "claude", []fakecli.Rule{
				{Argv: []string{"agent", "get", "worker"}, Stdout: claudeAgentGetJSON("idle", cwd)},
				{Argv: []string{"pane", "send-text", "p1", "/compact"}, Stdout: `{"result":{}}`},
				{Argv: []string{"pane", "send-keys", "p1", "Enter"}, Stdout: `{"result":{}}`},
				{Argv: compactReadArgv("worker"), ArgvPrefix: true, Stdout: "older conversation\n"},
			})
			caller, worker := filepath.Join(f.root, "caller"), filepath.Join(f.root, "worker")
			f.env["CLAUDE_CONFIG_DIR"] = caller
			holder := caller
			if tc.fileInWorker {
				holder = worker
			}
			writeCLIFile(t, filepath.Join(holder, "projects", herdr.ClaudeProjectDir(cwd), transcriptTestUUID+".jsonl"), `{"type":"user","content":"x"}`+"\n")
			if tc.recorded {
				recordWorkerConfigDir(t, filepath.Join(f.env["SOHO_DIR"], "ws", "agents.tsv"), worker)
			}
			code, out, stderr := f.run(t, "compact", "worker", "--timeout", "3000")
			if code != 9 || compactJSON(t, out)["transcript"] != tc.want {
				t.Fatalf("exit=%d want the timeout with transcript %s: %s%s", code, tc.want, out, stderr)
			}
		})
	}
}
