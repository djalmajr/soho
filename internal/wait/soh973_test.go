package wait

// SOH-973: where an assistant has no verified way to lose its question tool,
// a worker can still stop at a question. `wait --wake` must tell the
// orchestrator: its observer (the `wait --observe` child) ends with the
// status question and exit 7, as a foreground wait does.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestSoh973WakeObserverEndsOnAQuestion(t *testing.T) {
	cases := []struct {
		name, kind, screen, ask, status string
	}{
		{"claude question", "claude", "Which branch should I use?\n> 1. main\n  2. release\nEnter to select · Tab/Arrow keys to navigate · Esc to cancel\n", "Which branch should I use?", "question"},
		{"opencode question", "opencode", "Wait for the clone or build from scratch?\n> 1. Wait\n  2. Build\n↑↓ select  enter submit  esc dismiss\n", "Wait for the clone or build from scratch?", "question"},
		// The control: the same blocked state on a screen that asks no
		// question stays blocked.
		{"claude approval", "claude", "Bash command\n  rm build\nDo you want to proceed?\n> 1. Yes\n  2. No\n", "", "blocked"},
	}
	for _, tc := range cases {
		for _, observe := range []bool{true, false} {
			name := tc.name + " foreground"
			argv := []string{"worker", "--timeout", "5000"}
			if observe {
				name = tc.name + " observe"
				argv = append(argv, "--observe")
			}
			t.Run(name, func(t *testing.T) {
				f := newHcWakeFixture(t, "1", "none")
				if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("worker\tp0a\t"+tc.kind+"\timplementer\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				screen := `{"text":` + strconv.Quote(tc.screen) + `}`
				f.installHc(t,
					fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeBlocked5},
					fakecli.Rule{Argv: []string{"read", "worker", "--lines", "0", "--json"}, Stdout: screen},
					fakecli.Rule{Argv: []string{"read", "worker", "--lines", "40", "--json"}, Stdout: screen},
				)
				code, msg, out, stderr := (&wakeFixture{hcWakeFixture: f}).cmd(t, argv...)
				if code != 7 || msg != "" {
					t.Fatalf("code=%d msg=%q stdout=%q stderr=%q, want exit 7", code, msg, out, stderr)
				}
				line := wakeJSON(t, out)
				if line["status"] != tc.status {
					t.Fatalf("status %v, want %s: %v", line["status"], tc.status, line)
				}
				question, _ := line["question"].(string)
				if tc.ask == "" && question != "" || !strings.Contains(question, tc.ask) {
					t.Fatalf("question=%q, want it to hold %q", question, tc.ask)
				}
			})
		}
	}
}
