package cli

// SOH-560 reopen layer: a stored --ai-jail choice is carried to the
// replacement through the optional roster column. A well-formed choice
// re-appears in the replacement's jailed launch and its report directory
// keeps the prior reports; a malformed choice, a kind transition away from
// the jailed shape and an unprepared jail each refuse before the release
// half, leaving the old worker, its roster row and its report history
// untouched. Rows without the column behave exactly as before (the
// codex-row reopen in reopen_hc_test.go is that control).

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const reopenJailCapabilitiesOK = `{"version":"3.6.0","schema_version":1,"request_kinds":["private_host","host","env","secret","agent_state","map"]}`

// jailRow seeds the fixture's worker as a managed native Claude launch
// whose roster row carries the given marker as the optional jail column.
// The worktree carries the .git metadata the jail grant needs; the session
// directory stands whenever the marker names one.
func jailRow(t *testing.T, f *reopenHcFixture, session, marker string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail: the backend admits the launch only on macOS")
	}
	if err := os.MkdirAll(filepath.Join(f.cwd, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	row := []string{"worker", "t7", "claude", "implementer", "anthropic", "1", f.cwd, "now", "", "auto", "implementer", "", "", "", "high", ""}
	row = append(row, "", "", "", "", marker)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// installReopenJailTool answers the real capabilities query through the
// shared fakecli shim as a fixture-local hard link of this test binary.
func installReopenJailTool(t *testing.T, f *reopenHcFixture, capabilities string) {
	t.Helper()
	target, err := fakecli.Install(t, f.bin, "ai-jail", []fakecli.Rule{
		{Argv: []string{"capabilities", "--json"}, Stdout: capabilities},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(exe, target); err != nil {
		data, readErr := os.ReadFile(exe)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err := os.WriteFile(target, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The capabilities probe execs from the test process itself, so the
	// fakecli routing marker must live in this process's environment too.
	t.Setenv("SOHO_FAKECLI_CONFIG", f.bin)
}

func reopenHcVerbLog(t *testing.T, f *reopenHcFixture) string {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	verbs := make([]string, 0, len(calls))
	for _, call := range calls {
		verbs = append(verbs, strings.Join(call.Argv, " "))
	}
	return strings.Join(verbs, "\n")
}

func TestReopenCarriesStoredAiJailAndKeepsReports(t *testing.T) {
	f := newReopenHcFixture(t)
	session := filepath.Join(f.root, "session")
	jailRow(t, f, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f, reopenJailCapabilitiesOK)
	priorReport := filepath.Join(f.sd, "reports", "worker", "old.md")
	if err := os.MkdirAll(filepath.Dir(priorReport), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(priorReport, []byte("# prior task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errText := f.run(t, "reopen", "worker")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	verbs := reopenHcVerbLog(t, f)
	for _, want := range []string{"kill t7 --json", "rm t7 --json"} {
		if !strings.Contains(verbs, want) {
			t.Fatalf("the jailed reopen did not run the release half: %q", verbs)
		}
	}
	request, err := os.ReadFile(f.rpcRequest)
	if err != nil {
		t.Fatalf("no terminal.run request: %v", err)
	}
	run := string(request)
	base, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	canonical := func(p string) string {
		rel, err := filepath.Rel(f.root, p)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(base, rel)
	}
	for _, want := range []string{"--rw-map", canonical(filepath.Join(f.sd, "reports", "worker")), canonical(session), "--env", "CLAUDE_CONFIG_DIR"} {
		if !strings.Contains(run, want) {
			t.Fatalf("the replacement launch is not the admitted jail grant %q:\n%s", want, run)
		}
	}
	if _, err := os.Lstat(priorReport); err != nil {
		t.Fatalf("reopen lost the prior report inside the confined directory: %v", err)
	}
	roster, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roster), "worker\tt7\tclaude") {
		t.Fatalf("roster=%q", roster)
	}
	var last []string
	for _, line := range strings.Split(strings.TrimSuffix(string(roster), "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			last = strings.Split(line, "\t")
		}
	}
	if len(last) != 21 || last[20] != "ai-jail:v1:"+session {
		t.Fatalf("the replacement row lost the stored choice: %q", last)
	}
	probes, err := fakecli.ReadCalls(filepath.Join(f.bin, "ai-jail.calls.jsonl"))
	// The reopen path admits three times: the reopen preflight, the
	// spawn half's own gate and the backend pass before terminal.run.
	if err != nil || len(probes) != 3 {
		t.Fatalf("capabilities probes = %v err=%v, want preflight, spawn gate and launch admission", probes, err)
	}
}

func TestReopenRefusesJailBeforeClosingTheOldWorker(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("worker jail: the backend admits the launch only on macOS")
	}
	for _, tc := range []struct {
		name       string
		session    func(root string) string
		marker     func(session string) string
		args       []string
		toolAnswer string // "" installs the working tool
		dropTool   bool
		seed       func(f *reopenHcFixture) // extra fixture state before the refusal
		wantMsg    string
	}{
		{
			name:    "malformed stored choice",
			session: func(root string) string { return filepath.Join(root, "session") },
			marker: func(session string) string {
				return "ai-jail:v2:" + session
			},
			wantMsg: "reopen: invalid stored --ai-jail session directory",
		},
		{
			name:    "kind transition away from claude",
			session: func(root string) string { return filepath.Join(root, "session") },
			marker: func(session string) string {
				return "ai-jail:v1:" + session
			},
			args:    []string{"--kind", "grok"},
			wantMsg: "reopen: the stored worker jail choice is unsupported for this worker",
		},
		{
			name: "session dir no longer prepared",
			session: func(root string) string {
				return filepath.Join(root, "session")
			},
			marker: func(session string) string {
				return "ai-jail:v1:" + filepath.Join(filepath.Dir(session), "gone")
			},
			wantMsg: "spawn: --ai-jail names a session directory that is not a prepared private directory",
		},
		{
			name:    "tool answer below the minimum",
			session: func(root string) string { return filepath.Join(root, "session") },
			marker: func(session string) string {
				return "ai-jail:v1:" + session
			},
			toolAnswer: `{"version":"1.0.0","schema_version":1,"request_kinds":["private_host","host","env","secret","agent_state","map"]}`,
			wantMsg:    "spawn: worker jail is unavailable",
		},
		{
			name:    "tool absent",
			session: func(root string) string { return filepath.Join(root, "session") },
			marker: func(session string) string {
				return "ai-jail:v1:" + session
			},
			dropTool: true,
			wantMsg:  "spawn: worker jail executable is unavailable",
		},
		{
			// The read-only preflight mirrors staging's boundary: a symlink
			// at the registry's shared reports component refuses the jail
			// before the release half, so the old worker is never closed.
			name:    "stored choice redirects out of the registry",
			session: func(root string) string { return filepath.Join(root, "session") },
			marker: func(session string) string {
				return "ai-jail:v1:" + session
			},
			seed: func(f *reopenHcFixture) {
				elsewhere := filepath.Join(f.root, "elsewhere")
				if err := os.MkdirAll(elsewhere, 0o700); err != nil {
					t.Fatal(err)
				}
				// The fixture's own state seeding created a real reports
				// directory; replace that fixture entry with the symlink.
				if err := os.RemoveAll(filepath.Join(f.sd, "reports")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(elsewhere, filepath.Join(f.sd, "reports")); err != nil {
					t.Fatal(err)
				}
			},
			wantMsg: "spawn: worker jail launch is invalid",
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			session := tc.session(f.root)
			jailRow(t, f, session, tc.marker(session))
			if tc.seed != nil {
				tc.seed(f)
			}
			if !tc.dropTool {
				answer := reopenJailCapabilitiesOK
				if tc.toolAnswer != "" {
					answer = tc.toolAnswer
				}
				installReopenJailTool(t, f, answer)
			}
			before, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, append([]string{"reopen", "worker"}, tc.args...)...)
			if code != 2 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
			}
			if !strings.Contains(errText, tc.wantMsg) {
				t.Fatalf("stderr=%q, want %q", errText, tc.wantMsg)
			}
			after, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil || string(before) != string(after) {
				t.Fatalf("the refusal changed the roster: before %q after %q err=%v", before, after, err)
			}
			verbs := reopenHcVerbLog(t, f)
			if strings.Contains(verbs, "kill") || strings.Contains(verbs, "rm ") {
				t.Fatalf("the refusal closed the old worker: %q", verbs)
			}
		})
	}
}
