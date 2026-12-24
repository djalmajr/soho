package peer_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-997: the receipt of a send to a worker of the caller's own team is read
// in the account the roster row records. Both accounts have a session file;
// only the worker's gets the message.

func soh997Roster(t *testing.T, f *fixture, kind, field string) {
	t.Helper()
	row := []string{"worker", "w0test:p0a", kind, "implementer"}
	for len(row) < 23 {
		row = append(row, "")
	}
	sd := dja651StateDir(f)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	// Another worker of the same kind, with an account of its own, comes first.
	other := append([]string{}, row...)
	other[0], other[1] = "other", "w0test:p0b"
	otherField := "account:v1:" + map[string]string{"codex": "CODEX_HOME", "claude": "CLAUDE_CONFIG_DIR"}[kind] + "=%2Fanother-account"
	roster := strings.Join(append(other, otherField), "\t") + "\n" + strings.Join(append(row, field), "\t") + "\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh997InWorkspace puts the target in the caller's workspace, as herdr does.
func soh997InWorkspace(agent string) string {
	return strings.Replace(agent, `"pane_id":`, `"workspace_id":"ws-test","pane_id":`, 1)
}

func soh997Field(name, folder string) string {
	return "account:v1:" + name + "=" + strings.NewReplacer("%", "%25", "/", "%2F", `\`, "%5C", ":", "%3A", "=", "%3D", ",", "%2C", "+", "%2B").Replace(folder)
}

func TestSoh997SendCodexReceiptOfTheWorkerAccount(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("recorded=%v", recorded), func(t *testing.T) {
			id, prompt := stalledID(t)
			p := dja651PromptRule(prompt)
			p.Delay = 100
			f := newFixture(t, []fakecli.Rule{
				{Argv: []string{"agent", "get", "w0test:p0a"}, Stdout: soh997InWorkspace(dja651Agent(true))},
				{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, Stdout: codexPreScreen(t)},
				{Argv: []string{"agent", "read", "w0test:p0a", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: "earlier history without receipt\n"},
				p,
				{Argv: []string{"agent", "send-keys", "w0test:p0a", "enter"}},
			})
			dja651Isolate(f)
			baseline := fmt.Sprintf("{\"type\":\"session_meta\",\"payload\":{\"id\":%q}}\n", dja651Session)
			dja651Journal(t, f, baseline) // the caller's
			caller, worker := f.env["CODEX_HOME"], filepath.Join(f.dir, "worker-codex")
			f.env["CODEX_HOME"] = worker
			path := dja651Journal(t, f, baseline)
			f.env["CODEX_HOME"] = caller
			field := "account:v1:CODEX_HOME-"
			if recorded {
				field = soh997Field("CODEX_HOME", worker)
			}
			soh997Roster(t, f, "codex", field)
			join := dja651Append(t, f, path, id, dja651Record(t, "user", prompt))
			code, out, stderr := f.run([]string{"send", "w0test:p0a", "--now", "--timeout", "1s", "hello"})
			join()
			if sent := code == 0 && out == "sent to local/w0test:p0a\n"; sent != recorded {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
		})
	}
}

func TestSoh997SendClaudeReceiptOfTheWorkerAccount(t *testing.T) {
	const cwd = "/tmp/claude-work"
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("recorded=%v", recorded), func(t *testing.T) {
			id, prompt := stalledID(t)
			f := newFixture(t, []fakecli.Rule{
				{Argv: []string{"agent", "get", "w0test:p0a"}, ArgvPrefix: true, Stdout: soh997InWorkspace(strings.Replace(claudeSessionAgentJSON("working", "1", cwd), `"workspace_id":"",`, "", 1))},
				{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, ArgvPrefix: true, Stdout: "✻ Cranking out changes…\n"},
				{Argv: []string{"agent", "read", "w0test:p0a", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: "earlier\n"},
				{Argv: []string{"agent", "prompt", "w0test:p0a", prompt}, ArgvPrefix: true, Delay: 100},
			})
			f.env["SOHO_SEND_WINDOW_MS"], f.env["SOHO_SEND_POLL_MS"] = "1", "1"
			caller, worker := filepath.Join(f.dir, "caller-claude"), filepath.Join(f.dir, "worker-claude")
			f.env["CLAUDE_CONFIG_DIR"] = caller
			earlier := `{"type":"user","message":{"content":"earlier conversation"}}` + "\n"
			writeClaudeTranscript(t, claudeTranscriptPath(t, caller, cwd), earlier)
			path := claudeTranscriptPath(t, worker, cwd)
			writeClaudeTranscript(t, path, earlier)
			field := "account:v1:CLAUDE_CONFIG_DIR-"
			if recorded {
				field = soh997Field("CLAUDE_CONFIG_DIR", worker)
			}
			soh997Roster(t, f, "claude", field)
			join := dja651Append(t, f, path, id, transcriptUserLine(t, prompt))
			code, out, stderr := f.run([]string{"send", "w0test:p0a", "--now", "--timeout", "1000", "hello"})
			join()
			if sent := code == 0 && out == "sent to local/w0test:p0a\n"; sent != recorded {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
		})
	}
}
