package spawn

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const claudeTrustScreen = `Do you trust the files in this folder?

❯ Yes, I trust this folder
  No, exit

Enter to confirm · Esc to cancel
`

const claudeComposerScreen = `Claude Code v2.1.0

❯ Try "add a feature" or describe a task

? for shortcuts · ← for agents
`

const claudeRealTrustScreen = `
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
 Accessing workspace:

 /private/var/folders/f2/r857c16x45z6p82wsq_0d_v00000gp/T/soh677-fresh.sPc4Vd

 Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from your team). If not, take a moment to review what's in this
 folder first.

 Claude Code'll be able to read, edit, and execute files here.

 Security guide

 ❯ No, exit
   Yes, I trust this folder

 enter to confirm · esc to cancel
`

func TestClaudeTrustDialog(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		want         bool
	}{
		{"real", claudeTrustScreen, true},
		{"real screen", claudeRealTrustScreen, true},
		{"new question alone", "Quick safety check: Is this a project you created or one you trust? (Like your own code, a well-known open source project, or work from your team). If not, take a moment to review what's in this\n folder first.\n", true},
		{"choices alone with cursor", "No, exit\n❯ Yes, I trust this folder\nEnter to confirm · Esc to cancel\n", true},
		{"choices alone with gt cursor", "> Yes, I trust this folder\n> No, exit\n", true},
		{"question alone", "Do you trust the files in this folder?\n", true},
		{"one choice alone", "❯ Yes, I trust this folder\n", false},
		{"normal composer", claudeComposerScreen, false},
		{"pi trust screen", piTrustScreen, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isClaudeTrustDialog(tc.screen); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestSpawnHcClaudeTrustDialog(t *testing.T) {
	for _, tc := range []struct {
		name, screen, status string
		exit                 int
	}{
		{"blocked", claudeTrustScreen, `{"address":"t7","name":"reviewer","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":null,"pid":54449}`, 7},
		{"ready", claudeComposerScreen, managedCoreRecord("t7", "reviewer", "claude", "idle"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
			body, _ := json.Marshal(map[string]string{"text": tc.screen})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: tc.status},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != tc.exit {
				t.Fatalf("exit=%d want=%d stderr=%s out=%s", code, tc.exit, stderr, out)
			}
			if tc.exit == 7 {
				if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) || !strings.Contains(out.String(), claudeTrustScreen) {
					t.Fatalf("missing status or screen: %s", out)
				}
				warning := fmt.Sprintf("spawn: claude 'reviewer' is waiting at its folder-trust dialog for %s; soho does not answer it: open the worker from a trusted folder, or ask the owner to trust this repository in Claude Code, then retry", cwd)
				if !strings.Contains(stderr.String(), warning) {
					t.Fatalf("missing warning %q: %s", warning, stderr)
				}
				for _, call := range calls {
					switch call.Argv[0] {
					case "send", "keys":
						t.Fatalf("unexpected call (dialog must never be answered): %v", call.Argv)
					}
				}
			} else if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("not ready: %s", out)
			}
		})
	}
}

// TestSpawnHcClaudeTrustStatusBlocked reproduces the real order: the fake
// hc status already reports blocked, so the backend returns before the
// one-per-second StartupDialog read and the claude callback never runs.
// Spawn must name the dialog from the screen it reads to print. A login
// screen under the same blocked status keeps the generic line.
func TestSpawnHcClaudeTrustStatusBlocked(t *testing.T) {
	const statusBlocked = `{"address":"t7","name":"reviewer","state":"live","reported":true,"status":{"state":"blocked","msg":"permission prompt"}}`
	const loginScreen = "Claude Code\n\nPlease sign in to continue.\n"
	for _, tc := range []struct {
		name, screen string
		wantTrust    bool
	}{
		{"real trust screen", claudeRealTrustScreen, true},
		{"login screen", loginScreen, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", "claude")
			body, _ := json.Marshal(map[string]string{"text": tc.screen})
			conn := newFakeSpawnRPCConn()
			seedWorkerExitReceipt(t, conn)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: statusBlocked},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
			code := 0
			if exit != nil {
				code = exit.Code
			}
			if code != 7 {
				t.Fatalf("exit=%d want=7 stderr=%s out=%s", code, stderr, out)
			}
			if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) || !strings.Contains(out.String(), tc.screen) {
				t.Fatalf("missing status or screen: %s", out)
			}
			trust := fmt.Sprintf("spawn: claude 'reviewer' is waiting at its folder-trust dialog for %s; soho does not answer it: open the worker from a trusted folder, or ask the owner to trust this repository in Claude Code, then retry", cwd)
			if tc.wantTrust {
				if !strings.Contains(stderr.String(), "is waiting at its folder-trust dialog") || !strings.Contains(stderr.String(), trust) {
					t.Fatalf("missing folder-trust warning %q: %s", trust, stderr)
				}
				if strings.Contains(stderr.String(), "is blocked during startup (update prompt") {
					t.Fatalf("generic blocked line present: %s", stderr)
				}
			} else {
				if !strings.Contains(stderr.String(), "is blocked during startup (update prompt") {
					t.Fatalf("missing generic blocked line: %s", stderr)
				}
				if strings.Contains(stderr.String(), "is waiting at its folder-trust dialog") {
					t.Fatalf("folder-trust warning present for a login screen: %s", stderr)
				}
			}
			for _, call := range calls {
				switch call.Argv[0] {
				case "send", "keys":
					t.Fatalf("unexpected call (dialog must never be answered): %v", call.Argv)
				}
			}
		})
	}
}
