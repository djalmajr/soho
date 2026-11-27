package launchprofile

import (
	"errors"
	"testing"
)

func TestOMPNativeManagedProfile(t *testing.T) {
	const model = "openrouter/anthropic/claude-test"
	const relativeObserver = "somedir/observer-v1.ts"
	const policy = "/state/templates/omp-managed-v3.yml"

	resolved, err := ResolveOMPNativeManaged(model)
	if err != nil || resolved.Name != OMPNativeManagedProfile ||
		len(resolved.EnvOverrides) != 0 || len(resolved.ExtraArgs) != 0 ||
		len(resolved.ModelArgs) != 2 || resolved.ModelArgs[1] != model {
		t.Fatalf("resolved %+v err=%v", resolved, err)
	}
	if _, err := ResolveOMPNativeManaged("not-a-model"); !errors.Is(err, ErrInvalidNativeProfile) {
		t.Fatalf("malformed model err=%v", err)
	}

	t.Run("status policy admits only the managed profile", func(t *testing.T) {
		if !NativeStatusSupported("omp", OMPNativeManagedProfile) {
			t.Fatal("managed OMP profile refused")
		}
		if NativeStatusSupported("omp", "") || NativeStatusSupported("omp", "opencode-primary-v2") {
			t.Fatal("an ordinary or foreign-profile OMP start was admitted")
		}
		if !NativeStatusSupported("claude", "") || !NativeStatusSupported("opencode", OpenCodePrimaryProfile) {
			t.Fatal("an existing native status case drifted")
		}
	})

	base := []string{"--approval-mode", "always-ask", "--model", model, "--thinking", "high"}
	valid := append(append([]string(nil), base...), "--config", policy)
	withObserver := append(append([]string(nil), valid...), "-e", "/private/state/omp-events/abc/observer-v1.ts")
	cases := []struct {
		name string
		args []string
		env  map[string]string
		ok   bool
	}{
		{"exact base args", base, nil, true},
		{"exact launch args", valid, nil, true},
		{"exact observer pair", withObserver, nil, true},
		{"no approval", []string{"--model", model, "--thinking", "high", "--config", policy}, nil, false},
		{"unknown approval", []string{"--approval-mode", "unsafe", "--model", model, "--thinking", "high", "--config", policy}, nil, false},
		{"wrong model shape", []string{"--approval-mode", "write", "--model", "no-slash", "--thinking", "high", "--config", policy}, nil, false},
		{"unknown effort", []string{"--approval-mode", "write", "--model", model, "--thinking", "off", "--config", policy}, nil, false},
		{"base plus observer pair", []string{"--approval-mode", "write", "--model", model, "--thinking", "high", "-e", "/state/observer-v1.ts"}, nil, true},
		{"foreign policy name", []string{"--approval-mode", "write", "--model", model, "--thinking", "high", "--config", "/state/other.yml"}, nil, false},
		{"reordered", []string{"--model", model, "--approval-mode", "write", "--thinking", "high", "--config", policy}, nil, false},
		{"extra arg", append(append([]string(nil), valid...), "--danger"), nil, false},
		{"observer not absolute", append(append([]string(nil), valid...), "-e", relativeObserver), nil, false},
		{"observer wrong name", append(append([]string(nil), valid...), "-e", "/state/other.ts"), nil, false},
		{"observer line break", append(append([]string(nil), valid...), "-e", "/state/a\nobserver-v1.ts"), nil, false},
		{"environment override", valid, map[string]string{"HOME": "/tmp"}, false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateNativeLaunchProfile("omp", OMPNativeManagedProfile, tc.args, tc.env)
			if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrInvalidNativeProfile)) {
				t.Fatalf("validation err=%v want ok=%v", err, tc.ok)
			}
		})
	}
	if !OMPNativeManagedObserved(OMPNativeManagedProfile, true, "omp", "live", 42) ||
		OMPNativeManagedObserved(OMPNativeManagedProfile, true, "omp", "live", 0) ||
		OMPNativeManagedObserved(OMPNativeManagedProfile, false, "omp", "live", 42) ||
		OMPNativeManagedObserved(OMPNativeManagedProfile, true, "codex", "live", 42) ||
		OMPNativeManagedObserved(OMPNativeManagedProfile, true, "omp", "finished", 42) ||
		OMPNativeManagedObserved("", true, "omp", "live", 42) {
		t.Fatal("managed OMP observation predicate is not strict")
	}
	if !OMPNativeManagedReady(OMPNativeManagedProfile, true, "omp", "live", "idle", 42) ||
		OMPNativeManagedReady(OMPNativeManagedProfile, true, "omp", "live", "working", 42) {
		t.Fatal("managed OMP readiness predicate is not strict")
	}
}
