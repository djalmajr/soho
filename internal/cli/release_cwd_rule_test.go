package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

func releaseCwdRuleWant(cwd string) string {
	return "the session comes from the current directory (" + cwd + "); run it from the project that spawned the worker"
}

func runReleaseCwdRuleCommand(t *testing.T, env platform.Env, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := Run(args, env)
	return code, out.String(), stderr.String()
}

func releaseCwdRuleProbe(t *testing.T) (servicesCalled, lockCalled *bool) {
	t.Helper()
	services, locks := false, false
	oldServices := newReleaseServices
	newReleaseServices = func(env platform.Env) transport.Services {
		services = true
		return oldServices(env)
	}
	oldLock := workerLifecycleLock
	workerLifecycleLock = func(sd, agent string) (func(), error) {
		locks = true
		return oldLock(sd, agent)
	}
	t.Cleanup(func() {
		newReleaseServices = oldServices
		workerLifecycleLock = oldLock
	})
	return &services, &locks
}

func assertReleaseCwdRuleMissing(t *testing.T, env platform.Env, cwd, stateDir string, args ...string) {
	t.Helper()
	servicesCalled, lockCalled := releaseCwdRuleProbe(t)
	code, stdout, stderr := runReleaseCwdRuleCommand(t, env, append([]string{"release"}, args...)...)
	want := "soho: agent 'absent' is not in the roster (state dir: " + stateDir + "); " + releaseCwdRuleWant(cwd) + "\n"
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("release: code=%d stdout=%q stderr=%q; want exit 3, empty stdout, stderr=%q", code, stdout, stderr, want)
	}
	if *servicesCalled || *lockCalled {
		t.Fatalf("release touched a transport service or lifecycle lock: services=%v lock=%v", *servicesCalled, *lockCalled)
	}
	for _, dir := range []string{stateDir, filepath.Dir(stateDir)} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("release created state path %s (err=%v)", dir, err)
		}
	}
}

func TestReleaseCwdRuleMissingStateLegacy(t *testing.T) {
	for _, withClose := range []bool{false, true} {
		withClose := withClose
		name := "plain"
		if withClose {
			name = "close"
		}
		t.Run(name, func(t *testing.T) {
			f := newReleaseFixture(t, "", "")
			root := filepath.Join(t.TempDir(), "missing-state")
			env := f.env.Clone()
			env["SOHO_DIR"] = root
			args := []string{"absent"}
			if withClose {
				args = append(args, "--close")
			}
			assertReleaseCwdRuleMissing(t, env, f.cwd, filepath.Join(root, "ws"), args...)
		})
	}
}

func TestReleaseCwdRuleMissingStateHC(t *testing.T) {
	for _, withClose := range []bool{false, true} {
		withClose := withClose
		name := "plain"
		if withClose {
			name = "close"
		}
		t.Run(name, func(t *testing.T) {
			f := newDispatchHcFixture(t, nil)
			root := filepath.Join(t.TempDir(), "missing-state")
			env := f.env.Clone()
			env["SOHO_DIR"] = root
			args := []string{"absent"}
			if withClose {
				args = append(args, "--close")
			}
			assertReleaseCwdRuleMissing(t, env, f.root, filepath.Join(root, "sX"), args...)
		})
	}
}

func TestReleaseCwdRuleExistingStateAfterHintHC(t *testing.T) {
	f := newDispatchHcFixture(t, nil)
	code, stdout, stderr := runReleaseCwdRuleCommand(t, f.env, "release", "Review")
	want := "soho: agent 'Review' is not in the roster (state dir: " + f.sd + ")" +
		"; 'Review' is not a valid agent name (must start with a lowercase letter), so spawn never opened it; " +
		releaseCwdRuleWant(f.root) + "\n"
	if code != 3 || stdout != "" || stderr != want {
		t.Fatalf("release: code=%d stdout=%q stderr=%q; want exit 3, empty stdout, stderr=%q", code, stdout, stderr, want)
	}
}

func TestReleaseCwdRuleFoundRowUnaffected(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker")
	if r.code != 0 || !strings.Contains(r.stdout, "released worker\n") || strings.Contains(r.stderr, "the session comes from the current directory") {
		t.Fatalf("release found row: code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
}
