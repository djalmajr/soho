package hcbackend

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

func TestStartWorkerExitWrapperOrder(t *testing.T) {
	const root = "/tmp/wx-0123456789abcdef"
	dir := filepath.Join(t.TempDir(), "claude bin")
	exePath := installFakeAgentExecutable(t, dir, "claude")
	env, conn, calls := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: `{"address":"t7","state":"live","reported":true,"status":{"state":"idle","app":"claude"}}`},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	start := transport.Start{
		Name: "w7", Kind: "claude", Timeout: "3000",
		Args:       []string{"--model", "provider/model"},
		EnvDrop:    []string{"HOME"},
		LoginShell: "/bin/sh",
		WorkerExit: &transport.WorkerExitLaunch{Root: root},
	}
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, ok := params["argv"].([]any)
	if !ok {
		t.Fatalf("argv %v", params["argv"])
	}
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	joined := strings.Join(tokens, "\x00")
	shell := tokens[0]
	if shell != "/bin/sh" || tokens[1] != "-l" || tokens[2] != "-c" || tokens[3] != `exec "$0" "$@"` {
		t.Fatalf("login shell prefix %q", tokens[:4])
	}
	if len(tokens) < 9 || tokens[5] != platform.WorkerEnvExecMode || tokens[6] != "HOME" || tokens[7] != "--" {
		t.Fatalf("env filter layer is not second: %q", joined)
	}
	markerAt := -1
	for i, token := range tokens {
		if token == workerexit.Mode {
			markerAt = i
			break
		}
	}
	if markerAt != 9 {
		t.Fatalf("supervisor marker does not follow the env filter: %q", joined)
	}
	if markerAt < 2 || tokens[markerAt+1] != "--root" || tokens[markerAt+2] != root || tokens[markerAt+3] != "--" || tokens[markerAt+4] != exePath {
		t.Fatalf("supervisor argv shape: %q", joined)
	}
	if strings.Join(tokens[markerAt+5:], "\x00") != "--model\x00provider/model" {
		t.Fatalf("assistant argv changed: %q", tokens[markerAt+5:])
	}
}

func TestStartWorkerExitRefusesInvalidRootBeforeTerminal(t *testing.T) {
	env, conn, _ := startEnv(t, nil)
	start := transport.Start{
		Name:       "w7",
		Kind:       "claude",
		Args:       []string{"--model", "provider/model"},
		WorkerExit: &transport.WorkerExitLaunch{Root: "relative"},
	}
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Err.Message != "worker exit launch is invalid" {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() != 0 {
		t.Fatal("invalid wrapper root reached terminal.run")
	}
}

func TestWorkerExitExecutableContract(t *testing.T) {
	exe, err := platform.WorkerExecutable()
	if err != nil || !filepath.IsAbs(exe) {
		t.Fatalf("worker executable %q err=%v", exe, err)
	}
	if !workerexit.ValidRoot("/tmp/wx-abc") || workerexit.ValidRoot("/tmp/other") {
		t.Fatal("wrapper root shape drifted")
	}
}
