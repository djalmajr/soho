package spawn

// Subprocess layer for the SOH-644 OpenCode effective-model check: the
// production Core and legacy transport adapters over real re-executed
// fakecli children. The in-process stub coverage lives in
// opencode_model_integration_test.go.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// TestOpenCodeFooterReadSubprocess proves the subprocess half of F2 for the
// footer read through the real adapters, not an in-process reply: with
// sqlite3 hidden, hcbackend.New(env) and herdr.New(env) run their actual read
// command (Core `hc read t7 --lines 0`; legacy `herdr agent read t7 --source
// visible`) against a fakecli child that records its start and holds a
// conclusive-looking footer past the remaining startup allowance.
//
// expiry: the child must be the one real read, it must start inside the
// allowance, the observation must return shortly after the absolute startup
// deadline (under the runner's one-second WaitDelay escalation grace) instead
// of consuming the fixture's longer hold, the verdict must be unreadable with
// no model or variant, and no second subprocess may start. The child here is
// cooperative: it exits on the runner's SIGTERM. A child that ignored it is
// the separate platform rule proved by internal/platform/waitdelay_test.go.
//
// prompt: a quick matching read inside the allowance still verifies the known
// model and variant, so the fixture is shown to route valid output.
func TestOpenCodeFooterReadSubprocess(t *testing.T) {
	const (
		model       = "testprovider/test-model"
		matchFooter = "Build auto · Test Model Testprovider · high\n"
		// holdMS keeps the child busy well past the startup allowance while
		// it would answer with a conclusive-looking footer; the finite Delay
		// is the fixture's fail-safe when nothing stops it earlier.
		holdMS = 2500
		// startupAllowance is the startup budget left when the footer is read.
		startupAllowance = 900 * time.Millisecond
		// permittedOverrun is the slack accepted after the startup deadline.
		// It stays below the runner's one-second WaitDelay escalation grace:
		// a child that ignored SIGTERM would return only after that grace,
		// and one that is never stopped only after the fixture's hold.
		permittedOverrun = 750 * time.Millisecond
	)
	hcPayload, err := json.Marshal(map[string]any{"text": matchFooter, "complete": true})
	if err != nil {
		t.Fatal(err)
	}

	type adapter struct {
		name    string
		cli     string
		argv    []string
		stdout  string
		runtime func(platform.Env) transport.Transport
	}
	adapters := []adapter{
		{
			name:    "core",
			cli:     "hc",
			argv:    []string{"read", "t7", "--lines", "0", "--json"},
			stdout:  string(hcPayload),
			runtime: func(env platform.Env) transport.Transport { return hcbackend.New(env).Runtime },
		},
		{
			name:    "legacy",
			cli:     "herdr",
			argv:    []string{"agent", "read", "t7", "--source", "visible"},
			stdout:  matchFooter,
			runtime: func(env platform.Env) transport.Transport { return herdr.New(env).Runtime },
		},
	}

	// fixture is the existing hermetic PATH with only the adapter's fake CLI
	// (no sqlite3, so the footer is the only observation), the worker cwd and
	// the production transport built for it.
	fixture := func(t *testing.T, a adapter, delayMS int) (env platform.Env, bin string, rt transport.Transport, cwd string) {
		t.Helper()
		root, env, bin := modelEnvFixture(t, false, "", 0)
		cwd = filepath.Join(root, "repo")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := fakecli.Install(t, bin, a.cli, []fakecli.Rule{{Argv: a.argv, Delay: delayMS, Stdout: a.stdout}}); err != nil {
			t.Fatal(err)
		}
		return env, bin, a.runtime(env), cwd
	}

	// records reads the fake's call and start logs: the argv it really
	// received and the instant the child itself began running.
	records := func(t *testing.T, bin, cli string) ([]fakecli.Call, []time.Time) {
		t.Helper()
		log := filepath.Join(bin, cli+".calls.jsonl")
		calls, err := fakecli.ReadCalls(log)
		if err != nil {
			t.Fatal(err)
		}
		starts, err := fakecli.ReadCallStarts(log)
		if err != nil {
			t.Fatal(err)
		}
		return calls, starts
	}

	// assertNoSqlite proves the footer was the only observation: the hidden
	// database CLI never ran.
	assertNoSqlite := func(t *testing.T, bin string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(bin, "sqlite3.calls.jsonl")); err == nil {
			t.Fatal("sqlite3 ran: the footer must be the only observation")
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	for _, a := range adapters {
		t.Run(a.name+"_expiry", func(t *testing.T) {
			env, bin, rt, cwd := fixture(t, a, holdMS)
			launchedAt := time.Now()
			deadline := launchedAt.Add(startupAllowance)
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, model, launchedAt, deadline)
			returnedAt := time.Now()
			calls, starts := records(t, bin, a.cli)
			if len(calls) != 1 || !slices.Equal(calls[0].Argv, a.argv) {
				t.Fatalf("calls=%v, want exactly the one real read %q", calls, a.argv)
			}
			if len(starts) != 1 {
				t.Fatalf("starts=%v, want the one child's start", starts)
			}
			start := starts[0]
			t.Logf("argv=%q child_start=%s deadline=%s returned=%s overrun=%s",
				a.argv, start.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano),
				returnedAt.Format(time.RFC3339Nano), returnedAt.Sub(deadline))
			if !start.Before(deadline) {
				t.Fatalf("child started at %s, not inside the startup allowance ending at %s", start, deadline)
			}
			if start.After(returnedAt) {
				t.Fatalf("child start %s recorded after the observation returned %s", start, returnedAt)
			}
			overrun := returnedAt.Sub(deadline)
			if overrun < 0 {
				t.Fatalf("returned at %s, before the startup deadline %s: the read did not hold for its allowance", returnedAt, deadline)
			}
			if overrun >= permittedOverrun {
				t.Fatalf("returned %s after the startup deadline, want under %s: the %dms fixture hold or the one-second escalation grace was consumed", overrun, permittedOverrun, holdMS)
			}
			if held := returnedAt.Sub(start); held >= time.Duration(holdMS)*time.Millisecond {
				t.Fatalf("observation held %s from the child start, consuming the fixture's %dms result", held, holdMS)
			}
			if check.state != openCodeModelUnreadable || check.effective != "" || check.variant != "" {
				t.Fatalf("check=%+v, want unreadable with no model and no variant", check)
			}
			assertNoSqlite(t, bin)
		})

		t.Run(a.name+"_prompt", func(t *testing.T) {
			env, bin, rt, cwd := fixture(t, a, 0)
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, model, time.Now().Add(-time.Second), time.Now().Add(10*time.Second))
			if check.state != openCodeModelVerified || check.effective != "Test Model Testprovider" || check.variant != "high" {
				t.Fatalf("check=%+v, want the matching footer's model and variant", check)
			}
			calls, starts := records(t, bin, a.cli)
			if len(calls) != 1 || !slices.Equal(calls[0].Argv, a.argv) {
				t.Fatalf("calls=%v, want exactly the one real read %q", calls, a.argv)
			}
			if len(starts) != 1 {
				t.Fatalf("starts=%v, want the one child's start", starts)
			}
			assertNoSqlite(t, bin)
		})
	}
}
