package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

func runCwdRuleCommand(t *testing.T, env platform.Env, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := Run(args, env)
	return code, out.String(), stderr.String()
}

func cwdRuleMissingWant(agent, sd, cwd string) string {
	return "soho: agent '" + agent + "' is not in the roster (state dir: " + sd + "); " + releaseCwdRuleWant(cwd) + "\n"
}

func cwdRuleProbe(t *testing.T) (servicesCalled, lockCalled *bool) {
	t.Helper()
	services, locks := false, false
	oldServices := newDispatchServices
	newDispatchServices = func(env platform.Env) transport.Services {
		services = true
		return oldServices(env)
	}
	oldLock := workerLifecycleLock
	workerLifecycleLock = func(sd, agent string) (func(), error) {
		locks = true
		return oldLock(sd, agent)
	}
	t.Cleanup(func() {
		newDispatchServices = oldServices
		workerLifecycleLock = oldLock
	})
	return &services, &locks
}

func assertCwdRuleMissing(t *testing.T, env platform.Env, args []string, cwd, sd string) {
	t.Helper()
	servicesCalled, lockCalled := cwdRuleProbe(t)
	code, stdout, stderr := runCwdRuleCommand(t, env, args...)
	want := cwdRuleMissingWant(args[1], sd, cwd)
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("%s: code=%d stdout=%q stderr=%q; want exit 3, empty stdout, stderr=%q", args[0], code, stdout, stderr, want)
	}
	if *servicesCalled || *lockCalled {
		t.Fatalf("%s touched a dispatch transport service or lifecycle lock: services=%v lock=%v", args[0], *servicesCalled, *lockCalled)
	}
	for _, dir := range []string{sd, filepath.Dir(sd)} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s created state path %s (err=%v)", args[0], dir, err)
		}
	}
}

func TestCwdRuleDispatchMissingStateLegacy(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	root := filepath.Join(t.TempDir(), "missing-state")
	env := f.env.Clone()
	env["SOHO_DIR"] = root
	assertCwdRuleMissing(t, env, []string{"dispatch", "absent", f.brief, "--no-wait"}, f.root, filepath.Join(root, "ws"))
}

func TestCwdRuleDispatchMissingStateHC(t *testing.T) {
	f := newDispatchHcFixture(t, nil)
	root := filepath.Join(t.TempDir(), "missing-state")
	env := f.env.Clone()
	env["SOHO_DIR"] = root
	assertCwdRuleMissing(t, env, []string{"dispatch", "absent", f.brief, "--no-wait"}, f.root, filepath.Join(root, "sX"))
}

func TestCwdRuleCompactMissingStateLegacy(t *testing.T) {
	f := newCompactFixture(t, "pi", nil)
	t.Chdir(f.root)
	root := filepath.Join(t.TempDir(), "missing-state")
	env := f.env.Clone()
	env["SOHO_DIR"] = root
	assertCwdRuleMissing(t, env, []string{"compact", "absent"}, f.root, filepath.Join(root, "ws"))
}

func TestCwdRuleCompactMissingStateHC(t *testing.T) {
	f := newDispatchHcFixture(t, nil)
	root := filepath.Join(t.TempDir(), "missing-state")
	env := f.env.Clone()
	env["SOHO_DIR"] = root
	assertCwdRuleMissing(t, env, []string{"compact", "absent"}, f.root, filepath.Join(root, "sX"))
}

func TestCwdRuleDispatchExistingStateAfterHint(t *testing.T) {
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	code, stdout, stderr := runCwdRuleCommand(t, f.env, "dispatch", "Review", f.brief, "--no-wait")
	want := "soho: agent 'Review' is not in this skill's roster (spawn it first, or pass a name you spawned); 'Review' is not a valid agent name (must start with a lowercase letter), so spawn never opened it; " + releaseCwdRuleWant(f.root) + "\n"
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("dispatch existing state: code=%d stdout=%q stderr=%q; want %q", code, stdout, stderr, want)
	}
}

func TestCwdRuleCompactExistingState(t *testing.T) {
	f := newCompactFixture(t, "pi", nil)
	t.Chdir(f.root)
	code, stdout, stderr := runCwdRuleCommand(t, f.env, "compact", "ghost")
	want := "soho: agent 'ghost' is not in this skill's roster (spawn it first, or pass a name you spawned); " + releaseCwdRuleWant(f.root) + "\n"
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("compact existing state: code=%d stdout=%q stderr=%q; want %q", code, stdout, stderr, want)
	}
}

// TestCwdRuleExistingLegacyStateStillInitialized pins the legacy Run branch
// that skips state creation for dispatch and compact: a state dir that exists
// but was never initialized still goes through core.StateDir before the
// handler, as on the baseline (SOH-877 review F1).
func TestCwdRuleExistingLegacyStateStillInitialized(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func(brief string) []string
	}{
		{"dispatch", func(b string) []string { return []string{"dispatch", "absent", b, "--no-wait"} }},
		{"compact", func(string) []string { return []string{"compact", "absent"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			root := filepath.Join(t.TempDir(), "state")
			sd := filepath.Join(root, "ws")
			if err := os.MkdirAll(sd, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, "session.conf"), []byte("lane.build.kind=pi\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			env := f.env.Clone()
			env["SOHO_DIR"] = root
			t.Chdir(f.root)
			code, _, stderr := runCwdRuleCommand(t, env, tc.args(f.brief)...)
			if code != 3 {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			for _, name := range []string{"briefs", "reports", "wait", "agents.tsv"} {
				if _, err := os.Stat(filepath.Join(sd, name)); err != nil {
					t.Errorf("%s: existing state dir not initialised, %s missing (%v)", tc.name, name, err)
				}
			}
		})
	}
}

func TestCwdRuleDispatchRelativeStateDoesNotWriteGitignore(t *testing.T) {
	env, repo := commandFixture(t)
	env, _ = hcFixture(t, env, repo, "t1")
	env["SOHO_DIR"] = ".state with 'quotes'"
	brief := filepath.Join(repo, "brief.md")
	if err := os.WriteFile(brief, []byte("# Goal\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(repo, ".state with 'quotes'", "ws")
	code, stdout, stderr := runCwdRuleCommand(t, env, "dispatch", "worker", brief, "--no-wait")
	want := cwdRuleMissingWant("worker", sd, repo)
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("dispatch relative state: code=%d stdout=%q stderr=%q; want exit 3 and stderr=%q", code, stdout, stderr, want)
	}
	for _, path := range []string{sd, filepath.Join(repo, ".state with 'quotes'"), filepath.Join(repo, ".gitignore")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("dispatch relative state wrote %s (err=%v)", path, err)
		}
	}
}

func TestCwdRuleCompactRelativeStateDoesNotWriteGitignore(t *testing.T) {
	env, repo := commandFixture(t)
	env, _ = hcFixture(t, env, repo, "t1")
	env["SOHO_DIR"] = ".state with 'quotes'"
	sd := filepath.Join(repo, ".state with 'quotes'", "ws")
	code, stdout, stderr := runCwdRuleCommand(t, env, "compact", "absent")
	want := cwdRuleMissingWant("absent", sd, repo)
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("compact relative state: code=%d stdout=%q stderr=%q; want exit 3 and stderr=%q", code, stdout, stderr, want)
	}
	for _, path := range []string{sd, filepath.Join(repo, ".state with 'quotes'"), filepath.Join(repo, ".gitignore")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("compact relative state wrote %s (err=%v)", path, err)
		}
	}
}
