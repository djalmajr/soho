package hcbackend

// SOH-860: the worker.env.<NAME> family is the base layer of the native
// child-environment merge: the --env-from snapshot rides above it and the
// launch profile's overrides above both, and the merge runs after the
// launch-profile validation saw the profile channel alone. These tests run
// the real backend against the fake hc and read the terminal.run env; the
// family never reaches a warning or a value in any refusal.

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// workerEnvStartRun builds a fresh fake-hc backend and returns the terminal
// run env one Start carries: every run gets its own env, conn and request
// log, so consecutive runs never read each other's request.
func workerEnvStartRun(t *testing.T) func(transport.Start) map[string]any {
	t.Helper()
	agentDir := filepath.Join(t.TempDir(), "agents")
	installFakeAgentExecutable(t, agentDir, "claude")
	return func(start transport.Start) map[string]any {
		env, conn, _ := startEnv(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Stdout: startReadyIdle},
		})
		env["PATH"] = agentDir + string(filepath.ListSeparator) + env["PATH"]
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		_, params := parseTerminalRunReq(t, conn.getWritten())
		envMap, ok := params["env"].(map[string]any)
		if !ok {
			t.Fatalf("terminal.run env is not a map: %#v", params["env"])
		}
		return envMap
	}
}

// workerEnvStart is the plain claude launch the family tests carry.
func workerEnvStart(workerEnv map[string]string) transport.Start {
	return transport.Start{
		Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000",
		Args: []string{"--model", "m", "two words"}, WorkerEnv: workerEnv,
	}
}

// TestWorkerEnvStartMergesTheFamilyIntoTheChildEnv: with Start.WorkerEnv set
// the child environment carries every entry beside the transport marker, a
// value with spaces verbatim, and the rest of the request never changes;
// without it the env is exactly the marker — the pre-SOH-860 launch.
func TestWorkerEnvStartMergesTheFamilyIntoTheChildEnv(t *testing.T) {
	// Mutations: dropping WorkerEnv from the merge lets the entries go;
	// merging them above the profile would flip the precedence test.
	run := workerEnvStartRun(t)
	want := map[string]any{"SOHO_TRANSPORT": "hc", "OPPI_OUTPUT_DIR": "/repo dir/.tmp/oppi output", "PLAIN": "value"}
	got := run(workerEnvStart(map[string]string{"OPPI_OUTPUT_DIR": "/repo dir/.tmp/oppi output", "PLAIN": "value"}))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env: %#v, want %#v", got, want)
	}
	if plain := run(workerEnvStart(nil)); !reflect.DeepEqual(plain, map[string]any{"SOHO_TRANSPORT": "hc"}) {
		t.Fatalf("the absent family changed the child env: %#v", plain)
	}
}

// TestWorkerEnvPrecedenceEnvFromAndProfile is E3's merge contract in one
// launch: ALL sits in all three channels and keeps the launch profile's
// value, SNAP sits in the family and the --env-from snapshot and keeps the
// snapshot's value, FAM stays family-only — so the order is worker.env <
// --env-from < launch profile, exactly the settled precedence.
func TestWorkerEnvPrecedenceEnvFromAndProfile(t *testing.T) {
	// Mutations: swapping any two layers flips the shared name's winner.
	agentDir := filepath.Join(t.TempDir(), "agents")
	installFakeAgentExecutable(t, agentDir, "claude")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: startReadyIdle},
	})
	env["PATH"] = agentDir + string(filepath.ListSeparator) + env["PATH"]
	b := newBackend(env, conn)
	workerEnv := map[string]string{"ALL": "family", "SNAP": "family", "FAM": "family"}
	rep := b.Start(context.Background(), transport.Start{
		Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000",
		Args:         []string{"--model", "m"},
		WorkerEnv:    workerEnv,
		EnvFrom:      map[string]string{"ALL": "snapshot", "SNAP": "snapshot"},
		EnvOverrides: map[string]string{"ALL": "profile"},
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	want := map[string]any{"SOHO_TRANSPORT": "hc", "ALL": "profile", "SNAP": "snapshot", "FAM": "family"}
	if got := params["env"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("env: %#v, want %#v (worker.env < --env-from < launch profile)", got, want)
	}
	// The merge never mutates any input map.
	envFrom := map[string]string{"ALL": "snapshot", "SNAP": "snapshot"}
	envOverrides := map[string]string{"ALL": "profile"}
	start := transport.Start{Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000", Args: []string{"--model", "m"}, WorkerEnv: workerEnv, EnvFrom: envFrom, EnvOverrides: envOverrides}
	run := workerEnvStartRun(t)
	run(start)
	if len(start.WorkerEnv) != 3 || start.WorkerEnv["ALL"] != "family" {
		t.Fatalf("Start.WorkerEnv was mutated: %v", start.WorkerEnv)
	}
	if len(start.EnvFrom) != 2 || start.EnvFrom["ALL"] != "snapshot" {
		t.Fatalf("Start.EnvFrom was mutated: %v", start.EnvFrom)
	}
	if len(start.EnvOverrides) != 1 || start.EnvOverrides["ALL"] != "profile" {
		t.Fatalf("Start.EnvOverrides was mutated: %v", start.EnvOverrides)
	}
}

// TestWorkerEnvRefusesReservedNamesAtTheCoreBoundary: defense in depth for
// the family's reserved-name rule — a SOHO_ name that somehow reached a
// Start is refused by the Core's own override gate before the request
// exists, the refusal names the failure class only (never the name or the
// value), and the fake hc was never connected.
func TestWorkerEnvRefusesReservedNamesAtTheCoreBoundary(t *testing.T) {
	// Mutations: dropping the Core's reserved-name check would carry the
	// name into the request instead of refusing it.
	agentDir := filepath.Join(t.TempDir(), "agents")
	installFakeAgentExecutable(t, agentDir, "claude")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: startReadyIdle},
	})
	env["PATH"] = agentDir + string(filepath.ListSeparator) + env["PATH"]
	b := newBackend(env, conn)
	start := transport.Start{
		Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000",
		Args:      []string{"--model", "m"},
		WorkerEnv: map[string]string{"SOHO_FAKE_NAME": "FAKE never travels"},
	}
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err == nil {
		t.Fatalf("the reserved name reached the child environment: %+v", rep)
	}
	if !strings.Contains(rep.Err.Message, "reserved environment override name") {
		t.Fatalf("refusal = %q, want the fixed reserved-name class", rep.Err.Message)
	}
	if strings.Contains(rep.Err.Message, "SOHO_FAKE_NAME") || strings.Contains(rep.Err.Message, "FAKE never travels") {
		t.Fatalf("the refusal printed the name or the value: %q", rep.Err.Message)
	}
	if n := conn.getConnectCount(); n != 0 {
		t.Fatalf("the refused start connected %d time(s)", n)
	}
}
