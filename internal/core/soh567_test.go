package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-567 item 1: an explicit empty args value in a higher layer is a real
// assignment that stops inheritance from lower layers; every other key
// keeps refusing an empty value.
func TestSoh567EmptyArgsValueOverridesUserLayer(t *testing.T) {
	env, repo := fixture(t)
	user := platform.UserConfigPath(platform.Current(), env)
	write(t, user, "args.claude=--settings /user/settings.json\nlane.build.args=--user-lane\nrole.reviewer.args=--user-role\n")
	project := filepath.Join(repo, ".agents", "soho.conf")

	for _, key := range []string{"args.claude", "lane.build.args", "role.reviewer.args"} {
		ctx := LoadConfig(env, repo)
		var out, errOut string
		code, message := panelExit(t, func() {
			out, errOut = capture(t, func() { CmdConfigSet([]string{key, ""}, &ctx, env, repo) })
		})
		if code != 0 || message != "" || errOut != "" {
			t.Fatalf("set %s '' = (%d, %q) err=%q", key, code, message, errOut)
		}
		if want := "set " + key + "= in " + project + "\n"; out != want {
			t.Fatalf("set %s stdout = %q, want %q", key, out, want)
		}
	}

	data, err := os.ReadFile(project)
	if err != nil || string(data) != "args.claude=\nlane.build.args=\nrole.reviewer.args=\n" {
		t.Fatalf("project file = %q err=%v", data, err)
	}

	ctx := LoadConfig(env, repo)
	for key, normalized := range map[string]string{
		"args.claude": "args_claude", "lane.build.args": "lane_build_args", "role.reviewer.args": "role_reviewer_args",
	} {
		entry, present := ctx.Entries[normalized]
		if got := Cfg(&ctx, normalized, "", env); got != "" || !present || entry.Source != "project" || CfgSource(&ctx, normalized, env) != "project" {
			t.Fatalf("%s effective = %q from %q (present=%v entry=%+v), want empty from project", key, got, CfgSource(&ctx, normalized, env), present, entry)
		}
	}

	// The listing shows each empty key with the project layer as its source.
	out, _ := capture(t, func() { CmdConfig(&ctx, env, repo) })
	for _, key := range []string{"args.claude", "lane.build.args", "role.reviewer.args"} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, key) {
				found = true
				if fields := strings.Fields(line); len(fields) != 2 || fields[0] != key || fields[1] != "project" {
					t.Fatalf("listing row for %s = %q, want the key empty from project", key, line)
				}
			}
		}
		if !found {
			t.Fatalf("listing has no row for %s:\n%s", key, out)
		}
	}

	// The inline spelling is the same explicit empty assignment for args keys.
	ctx = LoadConfig(env, repo)
	code, message := panelExit(t, func() {
		capture(t, func() { CmdConfigSet([]string{"args.codex="}, &ctx, env, repo) })
	})
	if code != 0 || message != "" {
		t.Fatalf("set args.codex= = (%d, %q), want accepted", code, message)
	}
}

// SOH-567 item 1, refusal side: a non-args key still refuses an empty value
// (the two-argument form with the empty-value message, the inline form with
// the usage message) and writes nothing.
func TestSoh567EmptyNonArgsValueStillRefused(t *testing.T) {
	env, repo := fixture(t)
	project := filepath.Join(repo, ".agents", "soho.conf")
	ctx := LoadConfig(env, repo)

	code, message := panelExit(t, func() { CmdConfigSet([]string{"layout", ""}, &ctx, env, repo) })
	if code != 2 || message != "config set: empty value" {
		t.Fatalf("set layout '' = (%d, %q), want the empty-value refusal", code, message)
	}
	code, message = panelExit(t, func() { CmdConfigSet([]string{"lane.build.effort", ""}, &ctx, env, repo) })
	if code != 2 || message != "config set: empty value" {
		t.Fatalf("set lane.build.effort '' = (%d, %q), want the empty-value refusal", code, message)
	}
	code, message = panelExit(t, func() { CmdConfigSet([]string{"layout="}, &ctx, env, repo) })
	if code != 2 || !strings.HasPrefix(message, "usage: config set ") {
		t.Fatalf("set layout= = (%d, %q), want the usage refusal", code, message)
	}
	if _, err := os.Stat(project); !os.IsNotExist(err) {
		t.Fatalf("a refused empty set wrote the project file: %v", err)
	}
	if !configEmptyValueOk("args.claude") || !configEmptyValueOk("lane.build.args") || !configEmptyValueOk("role.reviewer.args") {
		t.Fatal("the three args key shapes must accept an empty value")
	}
	for _, key := range []string{"args.", "args.claude.worker", "lane.build.effort", "effort.claude", "model.claude"} {
		if configEmptyValueOk(key) {
			t.Fatalf("configEmptyValueOk(%q) = true, want false", key)
		}
	}
}

// SOH-567 item 2: unset names the value and layer that still apply from
// another layer, and is silent on stderr when nothing else defines the key.
func TestSoh567UnsetNamesStillEffectiveValue(t *testing.T) {
	t.Run("project unset falls back to the user layer", func(t *testing.T) {
		env, repo := fixture(t)
		write(t, platform.UserConfigPath(platform.Current(), env), "args.claude=--settings /user/settings.json\n")
		project := filepath.Join(repo, ".agents", "soho.conf")
		write(t, project, "args.claude=--settings /project/settings.json\n")

		out, errOut := capture(t, func() { CmdConfigUnset([]string{"args.claude"}, env, repo) })
		if want := "unset args.claude in " + project + "\n"; out != want {
			t.Fatalf("unset stdout = %q, want %q", out, want)
		}
		wantErr := "config unset: args.claude still applies from user: --settings /user/settings.json\n"
		if errOut != wantErr {
			t.Fatalf("unset stderr = %q, want %q", errOut, wantErr)
		}
	})

	t.Run("silent when nothing else defines the key", func(t *testing.T) {
		env, repo := fixture(t)
		project := filepath.Join(repo, ".agents", "soho.conf")
		write(t, project, "args.claude=--settings /project/settings.json\n")

		out, errOut := capture(t, func() { CmdConfigUnset([]string{"args.claude"}, env, repo) })
		if want := "unset args.claude in " + project + "\n"; out != want {
			t.Fatalf("unset stdout = %q, want %q", out, want)
		}
		if errOut != "" {
			t.Fatalf("unset stderr = %q, want silence", errOut)
		}
	})

	t.Run("an explicit empty user value still defines the key", func(t *testing.T) {
		env, repo := fixture(t)
		write(t, platform.UserConfigPath(platform.Current(), env), "args.claude=\n")
		project := filepath.Join(repo, ".agents", "soho.conf")
		write(t, project, "args.claude=--settings /project/settings.json\n")

		_, errOut := capture(t, func() { CmdConfigUnset([]string{"args.claude"}, env, repo) })
		wantErr := "config unset: args.claude still applies from user: \n"
		if errOut != wantErr {
			t.Fatalf("unset stderr = %q, want %q", errOut, wantErr)
		}
	})

	t.Run("a non-args key still applies from the user layer", func(t *testing.T) {
		env, repo := fixture(t)
		write(t, platform.UserConfigPath(platform.Current(), env), "layout=split\n")
		project := filepath.Join(repo, ".agents", "soho.conf")
		write(t, project, "layout=tab\n")

		_, errOut := capture(t, func() { CmdConfigUnset([]string{"layout"}, env, repo) })
		if errOut == "" || !strings.Contains(errOut, "still applies from user") {
			t.Fatalf("unset layout stderr = %q, want a still-applies line from user", errOut)
		}
	})

	t.Run("the environment still applies", func(t *testing.T) {
		env, repo := fixture(t)
		env["SOHO_ARGS_CLAUDE"] = "--settings /env/settings.json"
		project := filepath.Join(repo, ".agents", "soho.conf")
		write(t, project, "args.claude=--settings /project/settings.json\n")

		_, errOut := capture(t, func() { CmdConfigUnset([]string{"args.claude"}, env, repo) })
		wantErr := "config unset: args.claude still applies from env: --settings /env/settings.json\n"
		if errOut != wantErr {
			t.Fatalf("unset stderr = %q, want %q", errOut, wantErr)
		}
	})
}

// SOH-567 correction (review decision 5): session set accepts an explicit
// empty value for the same args keys config set accepts (reusing
// configEmptyValueOk), in both spellings, while every other key keeps
// refusing an empty value and writes nothing.
func TestSoh567SessionSetEmptyArgsValue(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	sessionFile := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")

	for _, argv := range []string{"args.claude", "lane.build.args", "role.reviewer.args"} {
		code, message := panelExit(t, func() {
			capture(t, func() { CmdSessionSet([]string{argv, ""}, &ctx, env, repo) })
		})
		if code != 0 || message != "" {
			t.Fatalf("session set %s '' = (%d, %q), want accepted", argv, code, message)
		}
	}
	// The inline spelling is the same explicit empty assignment for args keys.
	code, message := panelExit(t, func() {
		capture(t, func() { CmdSessionSet([]string{"args.codex="}, &ctx, env, repo) })
	})
	if code != 0 || message != "" {
		t.Fatalf("session set args.codex= = (%d, %q), want accepted", code, message)
	}
	data, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatalf("session file: %v", err)
	}
	for _, want := range []string{"args.claude=\n", "lane.build.args=\n", "role.reviewer.args=\n", "args.codex=\n"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("session file = %q, want it to contain %q", data, want)
		}
	}

	if !configEmptyValueOk("args.claude") {
		t.Fatal("session parity must reuse configEmptyValueOk for the args keys")
	}
}

// SOH-567 correction (review decision 5), refusal side: a non-args key
// still refuses an empty session value and writes nothing.
func TestSoh567SessionSetEmptyNonArgsStillRefused(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	sessionFile := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
	write(t, sessionFile, "layout=tab\n")
	before, err := os.ReadFile(sessionFile)
	if err != nil {
		t.Fatalf("session file: %v", err)
	}

	for _, key := range []string{"layout", "lane.build.effort"} {
		code, message := panelExit(t, func() {
			capture(t, func() { CmdSessionSet([]string{key, ""}, &ctx, env, repo) })
		})
		if code != 2 || message != "session set: empty value" {
			t.Fatalf("session set %s '' = (%d, %q), want the empty-value refusal", key, code, message)
		}
	}
	after, err := os.ReadFile(sessionFile)
	if err != nil || string(after) != string(before) {
		t.Fatalf("a refused empty session set changed the session file: %q err=%v", after, err)
	}
}
