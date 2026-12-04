package hcbackend

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// startResolvedFixtures installs two distinct executables for the kind: an
// alternate first on PATH and a supplied one outside PATH in a directory
// with spaces and an assignment-like name. The backend must launch the
// supplied path verbatim, never the PATH match.
func startResolvedFixtures(t *testing.T, rules []fakecli.Rule) (alt, supplied string, env platform.Env, conn *fakeRPCConn, calls func() []fakecli.Call) {
	t.Helper()
	altDir := filepath.Join(t.TempDir(), "agents")
	alt = installFakeAgentExecutable(t, altDir, "grok")
	supDir := filepath.Join(t.TempDir(), "resolved=pin start")
	supplied = installFakeAgentExecutable(t, supDir, "grok")
	if alt == supplied {
		t.Fatalf("fixture executables must differ: %q", alt)
	}
	env, conn, calls = startEnv(t, rules)
	env["PATH"] = altDir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	return alt, supplied, env, conn, calls
}

// TestStartResolvedExecutableLaunchesSuppliedPath: when the caller supplies
// a resolved absolute executable and PATH holds another valid executable of
// the same kind, terminal.run argv names the supplied path, element by
// element, and a caller without the field still gets the PATH match.
func TestStartResolvedExecutableLaunchesSuppliedPath(t *testing.T) {
	args := []string{"--model", "m", "two words"}
	t.Run("supplied path wins over PATH", func(t *testing.T) {
		alt, supplied, env, conn, calls := startResolvedFixtures(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
		})
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), transport.Start{
			Name: "w7", Kind: "grok", Cwd: "/tmp/w7", Timeout: "3000", Args: args,
			ResolvedExecutable: supplied,
		}, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
		_, params := parseTerminalRunReq(t, conn.getWritten())
		want := append([]any{supplied}, toAnySlice(args)...)
		if !reflect.DeepEqual(params["argv"], want) {
			t.Fatalf("argv: %#v want %#v (PATH match %q must not be launched)", params["argv"], want, alt)
		}
	})
	t.Run("control: caller without the field uses PATH", func(t *testing.T) {
		alt, _, env, conn, calls := startResolvedFixtures(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
		})
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), transport.Start{
			Name: "w7", Kind: "grok", Cwd: "/tmp/w7", Timeout: "3000", Args: args,
		}, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
		_, params := parseTerminalRunReq(t, conn.getWritten())
		want := append([]any{alt}, toAnySlice(args)...)
		if !reflect.DeepEqual(params["argv"], want) {
			t.Fatalf("argv: %#v want %#v", params["argv"], want)
		}
	})
}

// TestStartResolvedExecutableMissingRefusesNoFallback: the supplied path
// disappeared after the caller probed it and the PATH alternate is still
// available. The start is refused with FailureUnavailable before any
// terminal exists, with the fixed value-free message, and the alternate is
// not launched in its place.
func TestStartResolvedExecutableMissingRefusesNoFallback(t *testing.T) {
	for _, variant := range []string{"missing", "directory", "non-executable"} {
		t.Run(variant, func(t *testing.T) {
			_, fake, env, conn, calls := startResolvedFixtures(t, nil)
			var supplied string
			switch variant {
			case "missing":
				supplied = fake
				if err := os.Remove(supplied); err != nil {
					t.Fatalf("remove supplied executable: %v", err)
				}
			case "directory":
				supplied = fake
				if err := os.Remove(supplied); err != nil {
					t.Fatalf("remove supplied executable: %v", err)
				}
				if err := os.Mkdir(supplied, 0o755); err != nil {
					t.Fatalf("replace with directory: %v", err)
				}
			case "non-executable":
				if runtime.GOOS == "windows" {
					t.Skip("the exec bit is not a usability check on Windows")
				}
				// A fresh regular file: the fake executable is a link to this
				// test binary, so clearing its exec bit would clear the bit
				// of every other fixture using the same binary.
				supplied = filepath.Join(t.TempDir(), "plain grok")
				if err := os.WriteFile(supplied, []byte("#!/bin/sh\n"), 0o644); err != nil {
					t.Fatalf("write non-executable file: %v", err)
				}
			}
			b := newBackend(env, conn)
			rep := b.Start(context.Background(), transport.Start{
				Name: "w7", Kind: "grok", Timeout: "3000", Args: []string{"--model", "m"},
				ResolvedExecutable: supplied,
			}, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable || rep.Valid || rep.Value != "" {
				t.Fatalf("rep: %+v, want value-free FailureUnavailable", rep)
			}
			if !strings.Contains(rep.Err.Error(), "resolved worker executable is unavailable") {
				t.Fatalf("error %q does not name the refused mechanism", rep.Err.Error())
			}
			wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}})
			if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatalf("a refused start reached terminal.run: connect %d", conn.getConnectCount())
			}
		})
	}
}

// TestStartResolvedExecutableRefusesRelative: a supplied path that is not
// absolute fails with FailureCommand before Core is reached, like the login
// shell's shape check.
func TestStartResolvedExecutableRefusesRelative(t *testing.T) {
	for _, path := range []string{"grok", "bin/grok", "./grok"} {
		t.Run(path, func(t *testing.T) {
			env, conn, calls := startEnv(t, nil)
			b := newBackend(env, conn)
			rep := b.Start(context.Background(), transport.Start{
				Name: "w7", Kind: "grok", Timeout: "3000", ResolvedExecutable: path,
			}, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureCommand || rep.Valid {
				t.Fatalf("rep: %+v, want an invalid FailureCommand", rep)
			}
			if len(calls()) != 0 || conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatalf("relative resolved path reached hc or terminal.run: connect %d", conn.getConnectCount())
			}
		})
	}
}

// TestStartResolvedExecutableThroughLoginShellAndEnvDrop: the supplied path
// passes through the login-shell wrapper and the environment-removal helper
// unchanged. The argv keeps each wrapper's exact shape with the supplied
// path as the worker, and the PATH alternate never appears.
func TestStartResolvedExecutableThroughLoginShellAndEnvDrop(t *testing.T) {
	if osName := platform.Current(); osName != "darwin" && osName != "linux" {
		t.Skip("final-exec filtering is available only on macOS and Linux")
	}
	alt, supplied, env, conn, calls := startResolvedFixtures(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
	})
	helper := filepath.Join(t.TempDir(), "soho helper")
	shell := filepath.Join(t.TempDir(), "login shell")
	args := []string{"two words", `' " $(literal)`, "NAME=value"}
	want := []string{shell, "-l", "-c", `exec "$0" "$@"`, helper, platform.WorkerEnvExecMode, "DROP_ONE", "--", supplied}
	want = append(want, args...)
	b := newBackend(env, conn)
	b.envDropExecutable = func() (string, error) { return helper, nil }
	rep := b.Start(context.Background(), transport.Start{
		Name: "w7", Kind: "grok", Cwd: "/tmp/w7", Timeout: "3000", Args: args,
		ResolvedExecutable: supplied, EnvDrop: []string{"DROP_ONE"}, LoginShell: shell,
	}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if !reflect.DeepEqual(params["argv"], toAnySlice(want)) {
		t.Fatalf("argv: %#v want %#v (PATH match %q must not be launched)", params["argv"], want, alt)
	}
	for _, v := range params["argv"].([]any) {
		if s, _ := v.(string); s == alt {
			t.Fatalf("PATH alternate leaked into argv: %#v", params["argv"])
		}
	}
}
