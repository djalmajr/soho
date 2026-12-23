package setup

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// setup --plan accepts login_shell.<kind> in the three layers and refuses an
// unknown kind and a value other than on and off.
func TestSetupPlanLoginShellKind(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	env["HERDR_WORKSPACE_ID"] = "ws"
	ctx := core.LoadConfig(env, root)
	for _, option := range []string{"--set", "--user-set", "--session-set"} {
		for _, tc := range []struct{ key, value, refusal string }{
			{"login_shell.opencode", "off", ""},
			{"login_shell.pi", "on", ""},
			{"login_shell.nosuch", "on", "setup --plan: unknown key 'login_shell.nosuch'"},
			{"login_shell.pi", "yes", "setup --plan: invalid value 'yes' for login_shell.pi"},
			{"login_shell.gemini", "on", "setup --plan: invalid value 'on' for login_shell.gemini"},
		} {
			code, stdout, message := runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks", option, tc.key, tc.value}, &ctx, env, root)
			if tc.refusal != "" {
				if code != 2 || message != tc.refusal {
					t.Errorf("%s %s=%s: exit=%d message=%q", option, tc.key, tc.value, code, message)
				}
				continue
			}
			if code != 0 || !strings.Contains(stdout, tc.key) {
				t.Errorf("%s %s=%s: exit=%d message=%q stdout=%q", option, tc.key, tc.value, code, message, stdout)
			}
		}
	}
}
