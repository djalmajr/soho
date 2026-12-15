package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/spawn"
)

// SOH-567 items 1 and 2 through the CLI: an empty args value in the project
// layer overrides the user layer (`config` shows it empty from project,
// spawn passes no args from the user layer), and unset names the
// still-effective value and layer on stderr.
func TestSoh567ConfigEmptyArgsOverridesUserLayer(t *testing.T) {
	env, cwd := commandFixture(t)
	userFile := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("args.claude=--settings /user/settings.json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(cwd, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(projectFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectFile, []byte("lane.build.kind=claude\nlane.build.args=--project-lane\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runIn(t, []string{"config", "set", "args.claude", ""}, env, cwd)
	if code != 0 || errOut != "" || !strings.Contains(out, "set args.claude= in "+projectFile) {
		t.Fatalf("set empty args.claude code=%d out=%q err=%q", code, out, errOut)
	}
	data, err := os.ReadFile(projectFile)
	if err != nil || string(data) != "lane.build.kind=claude\nlane.build.args=--project-lane\nargs.claude=\n" {
		t.Fatalf("project file = %q err=%v", data, err)
	}

	code, out, errOut = runIn(t, []string{"config"}, env, cwd)
	if code != 0 || errOut != "" {
		t.Fatalf("config code=%d err=%q", code, errOut)
	}
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "args.claude") {
			found = true
			if fields := strings.Fields(line); len(fields) != 2 || fields[0] != "args.claude" || fields[1] != "project" {
				t.Fatalf("args.claude row = %q, want the key empty from project", line)
			}
		}
	}
	if !found {
		t.Fatalf("config listing has no args.claude row:\n%s", out)
	}

	code, out, errOut = runIn(t, []string{"config", "get", "args.claude"}, env, cwd)
	if code != 0 || errOut != "" || out != "\n" {
		t.Fatalf("config get args.claude code=%d out=%q err=%q, want the empty value", code, out, errOut)
	}

	// E4: a spawn for a claude worker in the build lane gets the project lane
	// args and no args from the user layer.
	ctx := core.LoadConfig(env, cwd)
	if got := spawn.ConfigNativeArgs("claude", "build", "implementer", &ctx, env, cwd, nil); got != "--project-lane" {
		t.Fatalf("spawn native args = %q, want only the project lane args", got)
	}
	if got := spawn.ConfigNativeArgs("claude", "", "implementer", &ctx, env, cwd, nil); got != "" {
		t.Fatalf("spawn native args without a lane = %q, want none from the user layer", got)
	}
}

func TestSoh567ConfigUnsetNamesStillEffectiveValue(t *testing.T) {
	env, cwd := commandFixture(t)
	userFile := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("args.claude=--settings /user/settings.json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projectFile := filepath.Join(cwd, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(projectFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectFile, []byte("args.claude=--settings /project/settings.json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runIn(t, []string{"config", "unset", "args.claude"}, env, cwd)
	if code != 0 || out != "unset args.claude in "+projectFile+"\n" {
		t.Fatalf("unset code=%d out=%q err=%q", code, out, errOut)
	}
	wantErr := "config unset: args.claude still applies from user: --settings /user/settings.json\n"
	if errOut != wantErr {
		t.Fatalf("unset stderr = %q, want %q", errOut, wantErr)
	}

	// Removing the last definition is silent on stderr.
	code, out, errOut = runIn(t, []string{"config", "unset", "args.claude", "--user"}, env, cwd)
	if code != 0 || !strings.HasPrefix(out, "unset args.claude in "+userFile) || errOut != "" {
		t.Fatalf("unset --user code=%d out=%q err=%q, want silence", code, out, errOut)
	}
}

func TestSoh567ConfigEmptyNonArgsStillRefused(t *testing.T) {
	env, cwd := commandFixture(t)
	code, out, errOut := runIn(t, []string{"config", "set", "layout", ""}, env, cwd)
	if code != 2 || out != "" || errOut != "soho: config set: empty value\n" {
		t.Fatalf("set layout '' code=%d out=%q err=%q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".agents", "soho.conf")); !os.IsNotExist(err) {
		t.Fatalf("a refused empty set wrote the project file: %v", err)
	}
}
