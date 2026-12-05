package cli

// G1 review F3: the three consumers of the setup.block key refuse an
// invalid value with exit 2 and leave their configuration file byte for
// byte intact. The config set and session set consumers validate through
// the core entries (parseConfigSet, CmdSessionSet); the setup consumer is
// the plan path (cmdPlan validates every --set/--user-set/--session-set
// value before it reads or shows anything, and never writes). A refused
// value must not reach a layer: the files below are pre-created with
// content, so "intact" means the bytes are equal.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupBlockConsumersRefuseAnInvalidValue(t *testing.T) {
	env, cwd := commandFixture(t)
	projectFile := filepath.Join(cwd, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(projectFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectFile, []byte("setup.block=full\nmax_workers=5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionFile, []byte("setup.block=full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		file    string
		wantErr string
	}{
		{"config set", []string{"config", "set", "setup.block", "bogus"}, projectFile, "invalid value 'bogus' for setup.block"},
		{"session set", []string{"session", "set", "setup.block", "bogus"}, sessionFile, "invalid value 'bogus' for setup.block"},
		{"setup --plan --set", []string{"setup", "--plan", "--target", "AGENTS.md", "--no-hooks", "--set", "setup.block", "bogus"}, projectFile, "invalid value 'bogus' for setup.block"},
		{"setup --set without --plan", []string{"setup", "--set", "setup.block", "bogus"}, projectFile, "--plan option"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			code, out, errOut := runIn(t, tc.args, env, cwd)
			after, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			if code != 2 {
				t.Fatalf("code=%d stdout=%q stderr=%q, want exit 2", code, out, errOut)
			}
			if !strings.Contains(errOut, tc.wantErr) {
				t.Fatalf("stderr %q lacks %q", errOut, tc.wantErr)
			}
			// The plan prints its migration lines before it parses the
			// arguments, so its stdout is not empty; what must never appear
			// is the plan body itself. The other consumers stay silent.
			if strings.HasPrefix(tc.args[0], "setup") && tc.args[1] == "--plan" {
				if strings.Contains(out, "plan (nothing is written)") {
					t.Fatalf("the refused plan printed the plan body: %q", out)
				}
			} else if out != "" {
				t.Fatalf("the refusal wrote stdout: %q", out)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("the refused command changed %s: %q -> %q", tc.file, before, after)
			}
		})
	}
}
