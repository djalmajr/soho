package launchprofile

// Issue 565: the crush native profile's validator and readiness policy. The
// validator admits only the interactive argv the spawn generates (at most
// one approval flag, at most one absolute --data-dir pair, and the two
// CRUSH_GLOBAL_* overrides exactly when the pair is present), so a one-shot
// run-syntax model or effort flag can never reach the TUI through a Start.

import (
	"errors"
	"path/filepath"
	"testing"
)

func crushProfile() string { return CrushNativeProfile }

func TestCrushNativeStatusSupported(t *testing.T) {
	for _, tc := range []struct {
		kind, profile string
		want          bool
	}{
		{"crush", CrushNativeProfile, true},
		{"crush", "", false},
		{"crush", OpenCodePrimaryProfile, false},
		{"crush", OMPNativeManagedProfile, false},
		{"omp", CrushNativeProfile, false},
		{"opencode", CrushNativeProfile, false},
	} {
		if got := NativeStatusSupported(tc.kind, tc.profile); got != tc.want {
			t.Fatalf("NativeStatusSupported(%q,%q)=%v", tc.kind, tc.profile, got)
		}
	}
}

func TestValidateCrushNativeLaunch(t *testing.T) {
	// The validator checks every isolation path with filepath.IsAbs, so a
	// fixture path whose premise is an absolute operand must be absolute on
	// the platform running the test: the old /iso/... literals are absolute
	// only on POSIX, which refused both isolated success cases on Windows
	// and mixed the rejection reasons of the other cases. Each absolute
	// operand is built independently here; the relative inputs that exercise
	// a rejection reason stay relative, so every case keeps exactly its
	// intended reason.
	root := t.TempDir()
	ws := filepath.Join(root, "workspace")
	config := filepath.Join(root, "config")
	data := filepath.Join(root, "data")
	bothOverrides := map[string]string{"CRUSH_GLOBAL_CONFIG": config, "CRUSH_GLOBAL_DATA": data}
	for _, tc := range []struct {
		name      string
		args      []string
		overrides map[string]string
		wantOK    bool
	}{
		{name: "ask bare", wantOK: true},
		{name: "auto", args: []string{"-y"}, wantOK: true},
		{name: "full", args: []string{"-yy"}, wantOK: true},
		{name: "isolated auto", args: []string{"-y", "--data-dir", ws}, overrides: bothOverrides, wantOK: true},
		{name: "isolated ask", args: []string{"--data-dir", ws}, overrides: bothOverrides, wantOK: true},
		{name: "one-shot model flag refuses", args: []string{"-m", "openai/gpt-5"}},
		{name: "long model flag refuses", args: []string{"--model", "openai/gpt-5"}},
		{name: "reasoning effort refuses", args: []string{"--reasoning-effort", "high"}},
		{name: "both approval tiers refuse", args: []string{"-y", "-yy"}},
		{name: "data-dir without value", args: []string{"--data-dir"}},
		{name: "data-dir repeated", args: []string{"--data-dir", filepath.Join(root, "a"), "--data-dir", filepath.Join(root, "b")}},
		{name: "relative data dir", args: []string{"--data-dir", "workspace"}},
		{name: "empty data dir", args: []string{"--data-dir", ""}},
		{name: "half override", args: []string{"--data-dir", ws}, overrides: map[string]string{"CRUSH_GLOBAL_CONFIG": config}},
		{name: "overrides without pair", overrides: bothOverrides},
		{name: "pair without overrides", args: []string{"--data-dir", ws}},
		{name: "foreign override key", args: []string{"--data-dir", ws}, overrides: map[string]string{"CRUSH_GLOBAL_CONFIG": config, "CRUSH_GLOBAL_DATA": data, "CRUSH_DATA_DIR": data}},
		{name: "relative override path", args: []string{"--data-dir", ws}, overrides: map[string]string{"CRUSH_GLOBAL_CONFIG": "config", "CRUSH_GLOBAL_DATA": data}},
		{name: "positional token", args: []string{"resume"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateNativeLaunchProfile("crush", crushProfile(), tc.args, tc.overrides)
			if tc.wantOK && err != nil {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if !tc.wantOK && !errors.Is(err, ErrInvalidNativeProfile) {
				t.Fatalf("err=%v, want the fixed value-free refusal", err)
			}
		})
	}
	if err := ValidateNativeLaunchProfile("crush", "", nil, nil); !errors.Is(err, ErrInvalidNativeProfile) {
		t.Fatalf("empty crush profile must refuse: %v", err)
	}
}

func TestCrushNativeObservedReady(t *testing.T) {
	if !CrushNativeObserved(CrushNativeProfile, true, "crush", "live") {
		t.Fatal("the exact observation must qualify")
	}
	for _, tc := range []struct {
		name                    string
		profile                 string
		reported                bool
		app, nativeState, state string
	}{
		{name: "foreign profile", profile: OpenCodePrimaryProfile, reported: true, app: "crush", nativeState: "live", state: "idle"},
		{name: "unreported", profile: CrushNativeProfile, reported: false, app: "crush", nativeState: "live", state: "idle"},
		{name: "foreign app", profile: CrushNativeProfile, reported: true, app: "opencode", nativeState: "live", state: "idle"},
		{name: "dead lifecycle", profile: CrushNativeProfile, reported: true, app: "crush", nativeState: "exited", state: "idle"},
		{name: "working not ready", profile: CrushNativeProfile, reported: true, app: "crush", nativeState: "live", state: "working"},
		{name: "blocked not ready", profile: CrushNativeProfile, reported: true, app: "crush", nativeState: "live", state: "blocked"},
	} {
		if CrushNativeObserved(tc.profile, tc.reported, tc.app, tc.nativeState) && tc.name != "working not ready" && tc.name != "blocked not ready" {
			t.Fatalf("%s: observed", tc.name)
		}
		if CrushNativeReady(tc.profile, tc.reported, tc.app, tc.nativeState, tc.state) {
			t.Fatalf("%s: ready", tc.name)
		}
	}
	if !CrushNativeReady(CrushNativeProfile, true, "crush", "live", "idle") {
		t.Fatal("idle ready")
	}
	if !CrushNativeReady(CrushNativeProfile, true, "crush", "live", "done") {
		t.Fatal("done ready")
	}
}
