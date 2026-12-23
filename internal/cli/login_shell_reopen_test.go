package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// loginShellReopenRow records the fixture's worker with another kind and
// returns its roster row.
func loginShellReopenRow(t *testing.T, f *reopenHcFixture, kind, model string) string {
	t.Helper()
	row := strings.Join([]string{"worker", "t7", kind, "implementer", "x", "1", f.cwd, "now", model, "auto", "implementer", "", "", "", "high", "inherit"}, "\t")
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "opencode", nil); err != nil {
		t.Fatal(err)
	}
	return row
}

// A login shell that the replacement cannot use refuses the reopen before the
// release half: the worker keeps its roster row and its terminal.
func TestReopenLoginShellRefusesBeforeClosing(t *testing.T) {
	for _, tc := range []struct{ name, kind, model, key, shell, want string }{
		{"opencode on", "opencode", "p/m", "SOHO_LOGIN_SHELL_OPENCODE", "/bin/zsh", "login_shell.opencode=on is not supported for opencode workers"},
		{"bad SHELL", "claude", "", "SOHO_LOGIN_SHELL_CLAUDE", "zsh", "login_shell.claude=on needs SHELL to be an absolute path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.kind != "opencode" && runtime.GOOS == "windows" {
				t.Skip("login_shell=on is refused on Windows before SHELL is read")
			}
			f := newReopenHcFixture(t)
			row := loginShellReopenRow(t, f, tc.kind, tc.model)
			f.env[tc.key], f.env["SHELL"] = "on", tc.shell
			code, _, stderr := f.run(t, "reopen", "worker")
			if code != 2 || !strings.Contains(stderr, tc.want) {
				t.Errorf("exit=%d stderr=%q, want exit 2 with %q", code, stderr, tc.want)
			}
			if got := core.RosterLine(f.sd, "worker"); got != row {
				t.Errorf("roster row=%q, want %q", got, row)
			}
			for _, call := range strings.Split(reopenHcVerbLog(t, f), "\n") {
				if verb, _, _ := strings.Cut(call, " "); verb == "kill" || verb == "rm" {
					t.Errorf("the reopen touched the terminal: %q", call)
				}
			}
		})
	}
}

// The opencode warning tells a kind asked with --kind from the recorded one.
func TestReopenLoginShellWarningNamesTheKindOrigin(t *testing.T) {
	for _, tc := range []struct {
		name, recorded string
		args           []string
		want           string
	}{
		{"another kind asked", "claude", []string{"--kind", "opencode", "--model", "p/m"}, "(kind from --kind)"},
		{"the same kind asked", "opencode", []string{"--kind", "opencode"}, "(kind from --kind)"},
		{"no kind asked", "opencode", nil, "(kind from the reopened worker)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			loginShellReopenRow(t, f, tc.recorded, "p/m")
			f.env["SOHO_LOGIN_SHELL"], f.env["SHELL"] = "on", "/bin/zsh"
			_, _, stderr := f.run(t, append([]string{"reopen", "worker"}, tc.args...)...)
			if strings.Count(stderr, "does not apply to opencode workers "+tc.want) != 1 || strings.Count(stderr, "(kind from ") != 1 {
				t.Errorf("stderr=%q, want one warning with %q", stderr, tc.want)
			}
		})
	}
}
