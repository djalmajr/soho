package wait

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// The missing-key hint names the login_shell key that decides for the worker's
// own assistant, which it reads from the roster row.
func TestWaitMissingKeyHintNamesTheDecidingLoginShellKey(t *testing.T) {
	const msg = "Failed to resolve API key from shell command: printenv OPENCODE_API_KEY"
	const fact = msg + ". no OPENCODE_API_KEY in the worker: native workers skip your shell profile"
	for _, tc := range []struct {
		name, row string
		entries   map[string]string
		env       map[string]string
		want      string
	}{
		{name: "scoped off", row: "worker\tp0a\tpi\timplementer\n", entries: map[string]string{"login_shell": "on", "login_shell_pi": "off"}, want: "; set login_shell.pi=on"},
		{name: "scoped off in the environment", row: "worker\tp0a\tpi\timplementer\n", env: map[string]string{"SOHO_LOGIN_SHELL_PI": "off"}, want: "; set login_shell.pi=on"},
		{name: "general off", row: "worker\tp0a\tpi\timplementer\n", entries: map[string]string{"login_shell": "off"}, want: "; set login_shell=on"},
		{name: "no key", row: "worker\tp0a\tpi\timplementer\n", want: "; set login_shell=on"},
		{name: "key of another assistant", row: "worker\tp0a\tclaude\timplementer\n", entries: map[string]string{"login_shell_pi": "off"}, want: "; set login_shell=on"},
		{name: "row without a kind", row: "worker\tp0a\t\timplementer\n", entries: map[string]string{"login_shell_pi": "off"}, want: "; set login_shell=on"},
		{name: "short row", row: "worker\tp0a\n", entries: map[string]string{"login_shell_pi": "off"}, want: "; set login_shell=on"},
		// opencode cannot use the login shell: no key helps.
		{name: "opencode", row: "worker\tp0a\topencode\timplementer\n", entries: map[string]string{"login_shell": "on"}},
		{name: "opencode scoped off", row: "worker\tp0a\topencode\timplementer\n", entries: map[string]string{"login_shell_opencode": "off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcWakeFixture(t, "1", "none")
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(tc.row), 0o600); err != nil {
				t.Fatal(err)
			}
			for key, value := range tc.entries {
				f.ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "project"}
			}
			for key, value := range tc.env {
				f.env[key] = value
			}
			f.installHc(t, fakecliRuleGetWorker(hcWakeErrorMsg(msg)))
			code, out, stderr := f.runWait(t, true, 0)
			if code != 14 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 14", code, out, stderr)
			}
			if cause, _ := readWaitFile(f.sd, "worker", "provider-cause"); cause != fact+tc.want {
				t.Fatalf("cause=%q\nwant  %q", cause, fact+tc.want)
			}
		})
	}
}
