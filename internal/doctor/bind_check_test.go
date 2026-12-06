package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	bindDoctorA = "0a1b2c3d-1111-4222-8333-444455556666"
	bindDoctorB = "0a1b2c3d-7777-4888-8999-aaaabbbbcccc"
)

func bindDoctorFixture(t *testing.T, rules ...fakecli.Rule) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "PATH": bin, "SOHO_FAKECLI_CONFIG": bin, "SOHO_DIR": filepath.Join(root, "state"), "SOHO_TRANSPORT": "hc"}
	return env, root
}

func writeBinding(t *testing.T, env platform.Env, session, terminal string, created int64) {
	t.Helper()
	if err := core.WriteBind(env["SOHO_DIR"], core.BindRecord{SessionID: session, Terminal: terminal, TerminalCreatedMS: created}); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorWarnsStaleBindings(t *testing.T) {
	env, root := bindDoctorFixture(t,
		fakecli.Rule{Argv: []string{"get", "tlive", "--json"}, Stdout: `{"address":"tlive","state":"live","created_ms":10}`},
		fakecli.Rule{Argv: []string{"get", "treused", "--json"}, Stdout: `{"address":"treused","state":"live","created_ms":99}`},
		fakecli.Rule{Argv: []string{"get", "tdead", "--json"}, Stdout: `{"address":"tdead","state":"finished","created_ms":10}`})
	// The stale-binding diagnosis runs inside a Claude Code background job:
	// a foreground session makes no external call for a binding at all
	// (TestDoctorForegroundMakesNoBindingCall).
	env["CLAUDE_JOB_DIR"] = filepath.Join(root, "job")
	sessions := map[string]string{
		"0a1b2c3d-0000-4000-8000-000000000001": "tlive",
		"0a1b2c3d-0000-4000-8000-000000000002": "treused",
		"0a1b2c3d-0000-4000-8000-000000000003": "tdead",
		"0a1b2c3d-0000-4000-8000-000000000004": "tmissing",
	}
	for session, terminal := range sessions {
		writeBinding(t, env, session, terminal, 10)
	}
	corrupt := filepath.Join(core.BindsDir(env["SOHO_DIR"]), bindDoctorB+".json")
	if err := os.WriteFile(corrupt, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	doctorBackgroundBinding(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, root, &Say{Out: &out})
	got := out.String()
	for _, want := range []string{
		"warn   bind 0a1b2c3d-0000-4000-8000-000000000002: terminal treused is gone; run soho bind again\n",
		"warn   bind 0a1b2c3d-0000-4000-8000-000000000003: terminal tdead is gone; run soho bind again\n",
		"warn   bind 0a1b2c3d-0000-4000-8000-000000000004: terminal tmissing is gone; run soho bind again\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "000000000001") || strings.Count(got, "warn") != 4 || !strings.Contains(got, "bind "+bindDoctorB+": ") {
		t.Fatalf("one warning per stale or unreadable binding, none for the live one: %q", got)
	}
	// Nothing is removed.
	if entries, _ := os.ReadDir(core.BindsDir(env["SOHO_DIR"])); len(entries) != 5 {
		t.Fatalf("doctor removed a binding: %d entries", len(entries))
	}
}

func TestDoctorBackgroundJobWithoutBinding(t *testing.T) {
	env, root := bindDoctorFixture(t)
	env["CLAUDE_JOB_DIR"], env["CLAUDE_CODE_SESSION_ID"], env["HC_TERMINAL_ID"] = filepath.Join(root, "job"), bindDoctorA, "t13ss"
	cfg := &core.Config{Entries: map[string]core.ConfigEntry{}}
	var out strings.Builder
	doctorBackgroundBinding(cfg, env, root, &Say{Out: &out})
	want := "warn   bind: this process is a Claude Code background job; HC_TERMINAL_ID='t13ss' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session\n"
	if out.String() != want {
		t.Fatalf("got %q want %q", out.String(), want)
	}
	// A foreground session, caller_check=off and transport=herdr say nothing.
	for name, mutate := range map[string]func(platform.Env){
		"foreground": func(e platform.Env) { delete(e, "CLAUDE_JOB_DIR") },
		"empty-dir":  func(e platform.Env) { e["CLAUDE_JOB_DIR"] = "" },
		"off":        func(e platform.Env) { e["SOHO_CALLER_CHECK"] = "off" },
		"legacy":     func(e platform.Env) { e["SOHO_TRANSPORT"] = "herdr" },
	} {
		t.Run(name, func(t *testing.T) {
			e := env.Clone()
			mutate(e)
			var quiet strings.Builder
			doctorBackgroundBinding(cfg, e, root, &Say{Out: &quiet})
			if quiet.String() != "" {
				t.Fatalf("expected silence: %q", quiet.String())
			}
		})
	}
}

func TestDoctorBackgroundJobWithValidBindingIsQuiet(t *testing.T) {
	env, root := bindDoctorFixture(t, fakecli.Rule{Argv: []string{"get", "tshow", "--json"}, Stdout: `{"address":"tshow","state":"live","created_ms":10}`})
	env["CLAUDE_JOB_DIR"], env["CLAUDE_CODE_SESSION_ID"], env["HC_TERMINAL_ID"] = filepath.Join(root, "job"), bindDoctorA, "t13ss"
	writeBinding(t, env, bindDoctorA, "tshow", 10)
	var out strings.Builder
	doctorBackgroundBinding(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, root, &Say{Out: &out})
	if out.String() != "" {
		t.Fatalf("expected silence: %q", out.String())
	}
}

// A foreground session — no CLAUDE_JOB_DIR — makes no external call for a
// binding: the fake answers no rule at all, so any hc read both fails and is
// recorded, and the doctor stays silent about stale, missing and unreadable
// bindings alike.
func TestDoctorForegroundMakesNoBindingCall(t *testing.T) {
	env, root := bindDoctorFixture(t)
	for session, terminal := range map[string]string{
		"0a1b2c3d-0000-4000-8000-000000000001": "tdead",
		"0a1b2c3d-0000-4000-8000-000000000002": "tmissing",
	} {
		writeBinding(t, env, session, terminal, 10)
	}
	corrupt := filepath.Join(core.BindsDir(env["SOHO_DIR"]), bindDoctorB+".json")
	if err := os.WriteFile(corrupt, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	doctorBackgroundBinding(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, root, &Say{Out: &out})
	if out.String() != "" {
		t.Fatalf("a foreground doctor said about bindings: %q", out.String())
	}
	calls, err := fakecli.ReadCalls(filepath.Join(root, "bin", "hc.calls.jsonl"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("a foreground doctor made hc calls: %+v", calls)
	}
}
