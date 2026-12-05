package launchprofile

import (
	"errors"
	"strings"
	"testing"
)

func TestFxNativeProfile(t *testing.T) {
	t.Run("status policy admits only the fx profile", func(t *testing.T) {
		if !NativeStatusSupported("fx", FxNativeProfile) {
			t.Fatal("fx native profile refused")
		}
		if NativeStatusSupported("fx", "") || NativeStatusSupported("fx", OpenCodePrimaryProfile) {
			t.Fatal("an empty or foreign-profile fx start was admitted")
		}
		if NativeStatusSupported("claude", FxNativeProfile) || NativeStatusSupported("omp", FxNativeProfile) {
			t.Fatal("the fx profile leaked to another kind")
		}
	})

	t.Run("resolver carries only the model pair", func(t *testing.T) {
		p, err := ResolveFxNative("vercel/gpt-5")
		if err != nil || p.Name != FxNativeProfile || len(p.ExtraArgs) != 0 || len(p.EnvOverrides) != 0 ||
			len(p.ModelArgs) != 2 || p.ModelArgs[0] != "--model" || p.ModelArgs[1] != "vercel/gpt-5" {
			t.Fatalf("resolved %+v err=%v", p, err)
		}
		if p, err := ResolveFxNative(""); err != nil || p.Name != FxNativeProfile || len(p.ModelArgs) != 0 {
			t.Fatalf("empty model resolved %+v err=%v (no flag may be invented)", p, err)
		}
		for _, bad := range []string{"-x", "a\nb", "a\x00b", strings.Repeat("x", 1025)} {
			if _, err := ResolveFxNative(bad); !errors.Is(err, ErrInvalidNativeProfile) {
				t.Fatalf("model %q err=%v, want the fixed refusal", bad, err)
			}
		}
	})

	t.Run("the validator admits the pinned interactive grammar", func(t *testing.T) {
		home := t.TempDir()
		for _, args := range [][]string{
			{},
			{"--model", "vercel/gpt-5"},
			{"--effort", "high"},
			{"--permission-mode", "auto"},
			{"--ask"},
			{"--full-access"},
			{"--fast", "--ultrafast", "--provider-strict"},
			{"--context-limit", "a=1", "--context-limit", "b=off", "--add-dir", "/tmp/x", "--add-dir", "/tmp/y"},
			{"--provider", "gateway", "--provider-order", "a,b", "--instances", "2", "--profile", "rev", "--tool-placement", "web=direct"},
		} {
			if err := ValidateNativeLaunchProfile("fx", FxNativeProfile, args, nil); err != nil {
				t.Fatalf("args %q refused: %v", args, err)
			}
		}
		if err := ValidateNativeLaunchProfile("fx", FxNativeProfile, []string{"--model", "x"}, map[string]string{"FX_HOME": home}); err != nil {
			t.Fatalf("private FX_HOME refused: %v", err)
		}
	})

	t.Run("the validator refuses anything else, value-free", func(t *testing.T) {
		home := t.TempDir()
		for _, tc := range []struct {
			name      string
			args      []string
			overrides map[string]string
		}{
			{"positional prompt", []string{"hello"}, nil},
			{"subcommand", []string{"ask"}, nil},
			{"end-of-options", []string{"--", "prompt"}, nil},
			{"continue", []string{"-c"}, nil},
			{"resume", []string{"--resume"}, nil},
			{"resume short", []string{"-r", "last"}, nil},
			{"attached form", []string{"--model=x"}, nil},
			{"missing value", []string{"--model"}, nil},
			{"option-shaped value", []string{"--model", "-x"}, nil},
			{"empty value", []string{"--effort", ""}, nil},
			{"control-char value", []string{"--model", "a\nb"}, nil},
			{"unknown flag", []string{"--nope"}, nil},
			{"help flag", []string{"--help"}, nil},
			{"help short", []string{"-h"}, nil},
			{"version flag", []string{"--version"}, nil},
			{"version short", []string{"-v"}, nil},
			{"duplicate model", []string{"--model", "a", "--model", "b"}, nil},
			{"two shortcuts", []string{"--ask", "--auto"}, nil},
			{"flag and shortcut", []string{"--permission-mode", "ask", "--yolo"}, nil},
			{"FX_HOME relative", []string{}, map[string]string{"FX_HOME": "relative/dir"}},
			{"FX_HOME empty", []string{}, map[string]string{"FX_HOME": ""}},
			{"FX_HOME control", []string{}, map[string]string{"FX_HOME": home + "\nx"}},
			{"second override", []string{}, map[string]string{"FX_HOME": home, "PATH": "/bin"}},
			{"other override only", []string{}, map[string]string{"HOME": home}},
		} {
			if err := ValidateNativeLaunchProfile("fx", FxNativeProfile, tc.args, tc.overrides); !errors.Is(err, ErrInvalidNativeProfile) {
				t.Errorf("%s: err=%v, want the fixed value-free refusal", tc.name, err)
			}
		}
	})

	t.Run("readiness reads the app's own observed identity", func(t *testing.T) {
		if !FxNativeObserved(FxNativeProfile, true, "fx", "live") {
			t.Fatal("the fx self-report was refused")
		}
		if FxNativeObserved(FxNativeProfile, true, "crush", "live") || FxNativeObserved(FxNativeProfile, false, "fx", "live") ||
			FxNativeObserved("", true, "fx", "live") || FxNativeObserved(FxNativeProfile, true, "fx", "dead") {
			t.Fatal("a foreign or unreported observation was admitted")
		}
		if !FxNativeReady(FxNativeProfile, true, "fx", "live", "idle") || !FxNativeReady(FxNativeProfile, true, "fx", "live", "done") {
			t.Fatal("a settled fx session was refused")
		}
		if FxNativeReady(FxNativeProfile, true, "fx", "live", "busy") {
			t.Fatal("an unsettled fx session was admitted")
		}
	})
}
