package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestParseOnceArgs(t *testing.T) {
	cases := []struct {
		args []string
		ok   bool
	}{
		{[]string{"--", "go", "test", "./..."}, true},
		{[]string{"--check", "--", "true"}, true},
		{[]string{"--check", "--json", "--", "true"}, true},
		{[]string{"--again", "why", "--", "true"}, true},
		{[]string{"--again", "", "--", "true"}, false},
		{[]string{"--again"}, false},
		{[]string{"--list"}, true},
		{[]string{"--list", "--json"}, true},
		{[]string{"--list", "--check"}, false},
		{[]string{"--list", "--again", "why"}, false},
		{[]string{"--list", "--", "true"}, false},
		{[]string{"--bogus", "--", "true"}, false},
		{[]string{"true"}, false},
		{[]string{"--"}, false},
		{[]string{}, false},
	}
	for _, tc := range cases {
		_, err := parseOnceArgs(tc.args)
		if (err == nil) != tc.ok {
			t.Fatalf("parseOnceArgs(%v) err=%v, want ok=%v", tc.args, err, tc.ok)
		}
	}
}

func TestOnceCLIHelpAndUsage(t *testing.T) {
	env, cwd := commandFixture(t)
	code, out, errOut := runIn(t, []string{"once", "--help"}, env, cwd)
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "  soho once [--list [--json]] | [--check] [--again <reason>] [--json] -- <command> [args…]") {
		t.Fatalf("once --help code=%d out=%q err=%q", code, out, errOut)
	}
	code, _, _ = runIn(t, []string{"once", "--json", "--", "true"}, env, cwd)
	if code != 2 {
		t.Fatalf("--json without --check code=%d, want 2", code)
	}
	code, _, _ = runIn(t, []string{"once"}, env, cwd)
	if code != 2 {
		t.Fatalf("bare once code=%d, want 2", code)
	}
}

func TestOnceCLINowriteCheckAndRun(t *testing.T) {
	env, cwd := commandFixture(t)
	// A real repository with a committed file.
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd := exec.Command("git", "add", "a.txt")
	gitCmd.Dir = cwd
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %s: %v", out, err)
	}
	gitCmd = exec.Command("git", "-c", "user.email=once@example.invalid", "-c", "user.name=Once Test", "commit", "-q", "-m", "initial")
	gitCmd.Dir = cwd
	if out, err := gitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %s: %v", out, err)
	}
	nowrite := platform.Env{}
	for k, v := range env {
		nowrite[k] = v
	}
	nowrite["SOHO_NOWRITE"] = "1"
	code, out, errOut := runIn(t, []string{"once", "--check", "--json", "--", "true"}, nowrite, cwd)
	if code != 1 {
		t.Fatalf("NOWRITE --check code=%d out=%q err=%q, want 1", code, out, errOut)
	}
	var parsed struct {
		Schema bool `json:"schema"`
	}
	_ = parsed
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
		t.Fatalf("NOWRITE --check out=%q not JSON: %v", out, err)
	}
	if obj["passed"] != false {
		t.Fatalf("NOWRITE --check obj=%v, want passed=false", obj)
	}
	code, _, errOut = runIn(t, []string{"once", "--", "true"}, nowrite, cwd)
	if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
		t.Fatalf("NOWRITE run code=%d err=%q, want generic refusal at 2", code, errOut)
	}
	// A normal run records; the second is answered from the record.
	if code, _, errOut := runIn(t, []string{"once", "--", "true"}, env, cwd); code != 0 {
		t.Fatalf("first run code=%d err=%q", code, errOut)
	}
	code, _, errOut = runIn(t, []string{"once", "--", "true"}, env, cwd)
	if code != 0 || !strings.Contains(errOut, "already passed on this content") {
		t.Fatalf("second run code=%d err=%q, want already passed", code, errOut)
	}
}

func TestOnceMaxAgeConfig(t *testing.T) {
	env, cwd := commandFixture(t)
	userFile := platform.UserConfigPath(platform.Current(), env)
	writeConfigFile(t, userFile, "once_max_age_days=7\n")
	if got := core.OnceMaxAgeDays(env); got != 7 {
		t.Fatalf("onceMaxAgeDays=%d, want 7 from user file", got)
	}
	// Project layer does not supply it.
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "once_max_age_days=30\n")
	if got := core.OnceMaxAgeDays(env); got != 7 {
		t.Fatalf("onceMaxAgeDays=%d, want 7 (project layer ignored)", got)
	}
	writeConfigFile(t, userFile, "once_max_age_days=999\n")
	if got := core.OnceMaxAgeDays(env); got != 14 {
		t.Fatalf("onceMaxAgeDays=%d, want default 14 for out-of-range", got)
	}
}
