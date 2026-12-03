package hcbackend

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

func managedOMPStart(t *testing.T) transport.Start {
	t.Helper()
	// The managed assets are absolute native paths: the validator admits an
	// asset only when filepath.IsAbs accepts it and filepath.Join rebuilds
	// it exactly (internal/launchprofile/profile.go), so the fixture builds
	// them the way the native spawn does on the running platform.
	assetRoot := filepath.Join(t.TempDir(), "state")
	policy := filepath.Join(assetRoot, "templates", "omp-managed-v3.yml")
	observer := filepath.Join(assetRoot, "omp-events", "abcdef0123456789abcdef0123456789", "observer-v1.ts")
	return transport.Start{
		Name:          "w7",
		Kind:          "omp",
		Timeout:       "3000",
		LaunchProfile: launchprofile.OMPNativeManagedProfile,
		Args: []string{
			"--approval-mode", "always-ask",
			"--model", "provider/model",
			"--thinking", "high",
			"--config", policy,
			"-e", observer,
		},
	}
}

func managedOMPReadyRecord() string {
	return `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":54449}`
}

// managedOMPEditorRead answers the first-use gate's visible read with the
// live OMP composer: the ordinary editor, no first-use evidence.
const managedOMPEditorRead = `{"text":"\n            ████████████\n               ██  ██       ▄▀▀▄ █▀▄▀▄ █▀▄▀▄ █▀▀▄\n\nπ > ◔ Fixture Model > 🗑 work > ⑂ main ▶── 22% ── 33K─\n╰─ ⇧⇥ to change thinking effort\n","complete":true,"how":"screen"}`

// managedOMPRead answers the first-use gate's visible read of t7.
func managedOMPRead(screenJSON string, call int) fakecli.Rule {
	return fakecli.Rule{Argv: []string{"read", "t7"}, ArgvPrefix: true, Call: call, Stdout: screenJSON}
}

func managedOMPEnv(t *testing.T) (platform.Env, *fakeRPCConn, func() []fakecli.Call) {
	t.Helper()
	env, conn, calls := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedOMPReadyRecord()},
		managedOMPRead(managedOMPEditorRead, 0),
	})
	dir := filepath.Join(t.TempDir(), "omp bin")
	installFakeAgentExecutable(t, dir, "omp")
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	return env, conn, calls
}

// TestStartManagedOMP: the only native OMP admission is the versioned managed
// profile. Start validates the exact argv, labels the launch with the managed
// profile and only qualifies readiness on a get record that is the created
// address with live/reported omp, the caller's session and a positive Core PID.
func TestStartManagedOMP(t *testing.T) {
	t.Run("qualified ready start", func(t *testing.T) {
		env, conn, calls := managedOMPEnv(t)
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		// The gate reads the created terminal once after the qualified
		// record, on the ordinary success path.
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}, {"read", "t7", "--lines", "0", "--json"}})
		_, params := parseTerminalRunReq(t, conn.getWritten())
		labels, _ := params["labels"].(map[string]any)
		if labels["soho.launch_profile"] != launchprofile.OMPNativeManagedProfile || labels["soho.session"] != "sX" {
			t.Fatalf("labels %v", labels)
		}
		if params["caller"] != "t1" {
			t.Fatalf("caller %v", params["caller"])
		}
	})

	t.Run("generic OMP start stays unsupported", func(t *testing.T) {
		env, conn, _ := startEnv(t, nil)
		start := managedOMPStart(t)
		start.LaunchProfile = ""
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported ||
			rep.Err.Message != "managed OMP workers require the legacy Herdr transport. Use transport=herdr" {
			t.Fatalf("rep: %+v", rep)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("unsupported OMP start reached terminal.run")
		}
	})

	t.Run("invalid managed argv refuses before terminal.run", func(t *testing.T) {
		env, conn, _ := managedOMPEnv(t)
		start := managedOMPStart(t)
		start.Args = append(start.Args, "--danger")
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), start, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureCommand ||
			rep.Err.Message != "native launch profile is invalid" {
			t.Fatalf("rep: %+v", rep)
		}
		if conn.getConnectCount() != 0 {
			t.Fatal("invalid argv reached terminal.run")
		}
	})

	t.Run("readiness qualification refusals", func(t *testing.T) {
		cases := []struct {
			name string
			json string
		}{
			{"wrong address", `{"address":"t8","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":54449}`},
			{"wrong worker name", `{"address":"t7","name":"other","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":54449}`},
			{"foreign workspace", `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sY","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":54449}`},
			{"no launch profile", `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX"},"status":{"state":"idle","app":"omp"},"pid":54449}`},
			{"wrong app", `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"codex"},"pid":54449}`},
			{"missing PID", `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"}}`},
			{"foreign parent", `{"address":"t7","name":"w7","state":"live","reported":true,"parent":"t9","labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"omp"},"pid":54449}`},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				env, conn, calls := startEnv(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: tc.json}})
				dir := filepath.Join(t.TempDir(), "omp bin")
				installFakeAgentExecutable(t, dir, "omp")
				env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
				b := newBackend(env, conn)
				rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
				if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol ||
					rep.Err.Message != "native managed OMP readiness metadata mismatch" {
					t.Fatalf("rep: %+v", rep)
				}
				if rep.Value != "t7" || rep.Valid {
					t.Fatalf("rep: %+v", rep)
				}
				wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
			})
		}
	})
}

func TestStartManagedOMPRejectsForeignDecisionGeneration(t *testing.T) {
	for _, tc := range []struct {
		name      string
		foreign   bool
		reordered bool
	}{
		{name: "foreign generation", foreign: true},
		{name: "reordered pairs", reordered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, conn, _ := managedOMPEnv(t)
			start := managedOMPStart(t)
			// The observer pair is the last argv pair the fixture built;
			// its directory is the only one allowed to carry the shutdown
			// and decision assets.
			dir := filepath.Dir(start.Args[len(start.Args)-1])
			decisionDir := dir
			if tc.foreign {
				decisionDir = filepath.Join(filepath.Dir(dir), "11111111111111111111111111111111")
			}
			start.Args = append(start.Args, "-e", filepath.Join(dir, "omp-shutdown-v1.ts"),
				"-e", filepath.Join(decisionDir, "omp-decision-observer-v1.ts"))
			if tc.reordered {
				n := len(start.Args)
				start.Args[n-1], start.Args[n-3] = start.Args[n-3], start.Args[n-1]
			}
			b := newBackend(env, conn)
			rep := b.Start(context.Background(), start, transport.Call{})
			if rep.Err == nil || rep.Err.Message != "native launch profile is invalid" {
				t.Fatalf("rep: %+v", rep)
			}
			if conn.getConnectCount() != 0 {
				t.Fatal("invalid argv reached terminal.run")
			}
		})
	}
}
