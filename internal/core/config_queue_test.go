package core

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestQueueNiceKnownAndValidated(t *testing.T) {
	if !ConfigKeyOk("queue_nice") {
		t.Fatal("ConfigKeyOk(queue_nice) = false, want a known machine key")
	}
	for _, scalar := range ConfigScalarKeys {
		if scalar == "queue_nice" {
			t.Fatal("queue_nice joined ConfigScalarKeys; machine keys stay out of the frozen listing")
		}
	}
	for _, v := range []string{"0", "1", "10", "19"} {
		if !ConfigValueOk("queue_nice", v, nil, "") {
			t.Fatalf("ConfigValueOk(queue_nice, %q) = false, want valid", v)
		}
	}
	for _, v := range []string{"", "-1", "20", "1.5", "high"} {
		if ConfigValueOk("queue_nice", v, nil, "") {
			t.Fatalf("ConfigValueOk(queue_nice, %q) = true, want invalid", v)
		}
	}
}

func TestQueueMachineKeysKnownAndValidated(t *testing.T) {
	for _, key := range []string{"queue_dir", "queue_slots", "queue_aging_minutes", "queue_max_hold_minutes", "queue_max_load_per_core", "queue_min_memory_percent", "queue_pressure_wait_minutes", "queue_nice", "queue_reserve_percent", "queue_start_gap_seconds"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = false, want a known machine key", key)
		}
		for _, scalar := range ConfigScalarKeys {
			if scalar == key {
				t.Fatalf("%q joined ConfigScalarKeys; machine keys stay out of the frozen listing", key)
			}
		}
	}

	// An absolute path in the host's own form: "/tmp/queue" has no volume
	// and is not absolute on Windows.
	absolute := "/tmp/queue"
	if runtime.GOOS == "windows" {
		absolute = `C:\queue`
	}
	valid := map[string][]string{
		"queue_dir":                   {"", absolute, "~/queue", "~", `~\queue`},
		"queue_slots":                 {"0", "1", "2", "16"},
		"queue_aging_minutes":         {"0", "1", "60", "1440"},
		"queue_max_hold_minutes":      {"0", "1", "60", "1440"},
		"queue_max_load_per_core":     {"0", "1", "1.5", ".5", "100"},
		"queue_min_memory_percent":    {"0", "1", "10", "90"},
		"queue_pressure_wait_minutes": {"0", "1", "5", "1440"},
		"queue_nice":                  {"0", "1", "10", "19"},
		"queue_reserve_percent":       {"0", "1", "20", "90"},
		"queue_start_gap_seconds":     {"0", "1", "30", "600"},
	}
	for key, values := range valid {
		for _, v := range values {
			if !ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = false, want valid", key, v)
			}
		}
	}
	invalid := map[string][]string{
		"queue_dir":                   {"relative/path", "queue", "./queue"},
		"queue_slots":                 {"", "-1", "1.5", "two"},
		"queue_aging_minutes":         {"", "-1", "1.5", "soon"},
		"queue_max_hold_minutes":      {"", "-1", "1441", "1.5"},
		"queue_max_load_per_core":     {"", "-1", "1,5", "nan", "inf", "+Inf", "999999999999999999999", "101"},
		"queue_min_memory_percent":    {"", "-1", "91", "1.5", "soon"},
		"queue_pressure_wait_minutes": {"", "-1", "1441", "1.5"},
		"queue_nice":                  {"", "-1", "20", "1.5"},
		"queue_reserve_percent":       {"", "-1", "91", "1.5", "soon"},
		"queue_start_gap_seconds":     {"", "-1", "601", "1.5", "soon"},
	}
	for key, values := range invalid {
		for _, v := range values {
			if ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = true, want invalid", key, v)
			}
		}
	}
}

// The queue reads its keys only from the user file, so config set and config
// unset work there, and an explicit --project is refused: in the project file
// the value would look set and change nothing.
func TestQueueMachineKeysGoToTheUserFile(t *testing.T) {
	root := t.TempDir()
	// USERPROFILE and LOCALAPPDATA are where Windows looks for the home and the
	// cache of the skill; without them there is no skill directory.
	env := platform.Env{"SOHO_DIR": filepath.Join(root, ".soho"), "XDG_CONFIG_HOME": filepath.Join(root, "xdg"), "HOME": root,
		"USERPROFILE": root, "LOCALAPPDATA": filepath.Join(root, "local")}
	project := filepath.Join(root, ".agents", "soho.conf")
	user := ConfigFileFor("user", env, root)
	if !strings.HasPrefix(user, root) {
		t.Fatalf("user file %q is outside the folder of the test", user)
	}
	refusal := func(run func()) (msg string) {
		defer func() {
			if exit, ok := recover().(*platform.ExitError); ok && exit.Code == 2 {
				msg = exit.Msg
			}
		}()
		run()
		return ""
	}
	for _, key := range queueMachineKeys {
		value := "1"
		if key == "queue_dir" {
			value = "~/queue"
		}
		CmdConfigSet([]string{key + "=" + value}, nil, env, root)
		raw, err := os.ReadFile(user)
		if err != nil || !strings.Contains(string(raw), key+"="+value) {
			t.Fatalf("%s: user file=%q err=%v, want the value there", key, raw, err)
		}
		if _, err := os.Stat(project); !os.IsNotExist(err) {
			t.Fatalf("%s: the project file was written (err=%v)", key, err)
		}
		if msg := refusal(func() { CmdConfigSet([]string{key, value, "--project"}, nil, env, root) }); !strings.Contains(msg, key+" is read only from the user file") {
			t.Fatalf("%s --project: refusal=%q, want exit 2 naming the user file", key, msg)
		}
		CmdConfigUnset([]string{key}, env, root)
		if raw, err := os.ReadFile(user); err == nil && strings.Contains(string(raw), key+"=") {
			t.Fatalf("%s: still in the user file after config unset: %q", key, raw)
		}
	}
	// Any other key still goes to the project file by default.
	CmdConfigSet([]string{"nudge_max", "1"}, nil, env, root)
	if raw, err := os.ReadFile(project); err != nil || !strings.Contains(string(raw), "nudge_max=1") {
		t.Fatalf("nudge_max: project file=%q err=%v", raw, err)
	}
}

// config unset says that a value "still applies" only for the user file: the
// queue reads no other.
func TestQueueUnsetNamesOnlyTheUserFile(t *testing.T) {
	root := t.TempDir()
	env := platform.Env{"SOHO_DIR": filepath.Join(root, ".soho"), "XDG_CONFIG_HOME": filepath.Join(root, "xdg"), "HOME": root,
		"USERPROFILE": root, "LOCALAPPDATA": filepath.Join(root, "local"), configEnvName("queue_slots"): "7"}
	user, project := ConfigFileFor("user", env, root), ConfigFileFor("project", env, root)
	for _, file := range []string{user, project} {
		if !strings.HasPrefix(file, root) {
			t.Fatalf("%q is outside the folder of the test", file)
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(project, []byte("queue_slots=3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if line := configUnsetStillAppliesLine("queue_slots", "user", env, root); line != "" {
		t.Fatalf("after the user file: %q, want nothing", line)
	}
	if err := os.WriteFile(user, []byte("queue_slots=2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if line := configUnsetStillAppliesLine("queue_slots", "project", env, root); line != "config unset: queue_slots still applies from user: 2\n" {
		t.Fatalf("after the project file: %q, want the user value", line)
	}
}
