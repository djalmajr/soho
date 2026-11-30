package launchprofile

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestOMPNativeManagedProfile(t *testing.T) {
	const model = "openrouter/anthropic/claude-test"
	const relativeObserver = "somedir/observer-v1.ts"
	// The managed assets are absolute native paths: the validator admits an
	// asset only when filepath.IsAbs accepts it and filepath.Join(dir, name)
	// rebuilds it, so the fixture builds them the way the spawn does on the
	// running platform (mirrors TestOMPNativeOrderedExtensions).
	assetRoot, err := filepath.Abs(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(assetRoot, "templates", "omp-managed-v3.yml")
	observerDir := filepath.Join(assetRoot, "omp-events", "abc")
	observer := filepath.Join(observerDir, "observer-v1.ts")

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
	withObserver := append(append([]string(nil), valid...), "-e", observer)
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
		{"base plus observer pair", []string{"--approval-mode", "write", "--model", model, "--thinking", "high", "-e", filepath.Join(assetRoot, "observer-v1.ts")}, nil, true},
		{"foreign policy name", []string{"--approval-mode", "write", "--model", model, "--thinking", "high", "--config", filepath.Join(assetRoot, "other.yml")}, nil, false},
		{"reordered", []string{"--model", model, "--approval-mode", "write", "--thinking", "high", "--config", policy}, nil, false},
		{"extra arg", append(append([]string(nil), valid...), "--danger"), nil, false},
		{"observer not absolute", append(append([]string(nil), valid...), "-e", relativeObserver), nil, false},
		{"observer wrong name", append(append([]string(nil), valid...), "-e", filepath.Join(observerDir, "other.ts")), nil, false},
		{"observer line break", append(append([]string(nil), valid...), "-e", filepath.Join(observerDir, "a\nobserver-v1.ts")), nil, false},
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

func TestOMPNativeOrderedExtensions(t *testing.T) {
	dir, err := filepath.Abs("private/omp-events/fixture")
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "omp-managed-v3.yml")
	observer := filepath.Join(dir, "observer-v1.ts")
	shutdown := filepath.Join(dir, "omp-shutdown-v1.ts")
	decision := filepath.Join(dir, "omp-decision-observer-v1.ts")
	base := []string{"--approval-mode", "always-ask", "--model", "fixture/model",
		"--thinking", "high", "--config", policy}
	for _, tc := range []struct {
		name      string
		arguments []string
		wantValid bool
	}{
		{"observer", []string{"-e", observer}, true},
		{"observer and shutdown", []string{"-e", observer, "-e", shutdown}, true},
		{"all three", []string{"-e", observer, "-e", shutdown, "-e", decision}, true},
		{"decision without shutdown", []string{"-e", observer, "-e", decision}, false},
		{"swapped order", []string{"-e", observer, "-e", decision, "-e", shutdown}, false},
		{"duplicate shutdown", []string{"-e", observer, "-e", shutdown, "-e", shutdown}, false},
		{"foreign shutdown directory", []string{"-e", observer, "-e", filepath.Join(filepath.Dir(dir), filepath.Base(shutdown))}, false},
		{"foreign decision directory", []string{"-e", observer, "-e", shutdown, "-e", filepath.Join(filepath.Dir(dir), filepath.Base(decision))}, false},
		{"unknown trailing flag", []string{"-e", observer, "-e", shutdown, "--extension", decision}, false},
		{"trailing arg", []string{"-e", observer, "-e", shutdown, "-e", decision, "tail"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(append([]string(nil), base...), tc.arguments...)
			err := ValidateNativeLaunchProfile("omp", OMPNativeManagedProfile, args, nil)
			if (err == nil) != tc.wantValid {
				t.Fatalf("validation err=%v want valid=%v", err, tc.wantValid)
			}
		})
	}
}
