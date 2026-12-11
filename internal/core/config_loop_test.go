package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-683: loop_detect_minutes is a known nudgeKeys-style key outside the
// frozen scalar listing, validated as a non-negative integer (0 turns
// loop detection off), with its bundled default carried by
// config.defaults.
func TestLoopDetectMinutesConfigKey(t *testing.T) {
	if !ConfigKeyOk("loop_detect_minutes") {
		t.Fatal("ConfigKeyOk(loop_detect_minutes) = false")
	}
	for _, scalar := range ConfigScalarKeys {
		if scalar == "loop_detect_minutes" {
			t.Fatal("loop_detect_minutes joined the frozen scalar listing")
		}
	}
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"0", true},
		{"10", true},
		{"600", true},
		{"-1", false},
		{"bogus", false},
		{"1.5", false},
		{"", false},
	} {
		if got := ConfigValueOk("loop_detect_minutes", tc.value, platform.Env{}, ""); got != tc.ok {
			t.Errorf("ConfigValueOk(loop_detect_minutes, %q) = %v, want %v", tc.value, got, tc.ok)
		}
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "config.defaults"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range strings.Split(string(data), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok && key == "loop_detect_minutes" {
			got = append(got, value)
		}
	}
	if len(got) != 1 || got[0] != "10" {
		t.Fatalf("config.defaults loop_detect_minutes = %v, want exactly one line =10", got)
	}
}

func TestLoopDetectMinutesConfigSetWritesAndRefuses(t *testing.T) {
	root := t.TempDir()
	env := platform.Env{"SOHO_DIR": filepath.Join(root, ".soho")}
	project := filepath.Join(root, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	CmdConfigSet([]string{"loop_detect_minutes", "0"}, nil, env, root)
	raw, err := os.ReadFile(project)
	if err != nil || !strings.Contains(string(raw), "loop_detect_minutes=0") {
		t.Fatalf("config=%q err=%v", raw, err)
	}
	func() {
		defer func() {
			value := recover()
			exit, ok := value.(*platform.ExitError)
			if !ok || exit.Code != 2 || !strings.Contains(exit.Msg, "invalid value '-3' for loop_detect_minutes") {
				t.Fatalf("invalid loop refusal=%#v", value)
			}
		}()
		CmdConfigSet([]string{"loop_detect_minutes", "-3"}, nil, env, root)
		t.Fatal("loop_detect_minutes=-3 was accepted")
	}()
	raw2, err := os.ReadFile(project)
	if err != nil || string(raw2) != string(raw) {
		t.Fatalf("a refused config set changed the file: %q -> %q (err %v)", raw, raw2, err)
	}
}
