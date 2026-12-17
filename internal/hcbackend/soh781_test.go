package hcbackend

// SOH-781: worker.path_prepend reaches the native worker's PATH at exec.
// The backend wraps the launch the way the login shell does —
// `/bin/sh -c 'PATH=<dirs>:$PATH; export PATH; exec "$0" "$@"'` — with
// every directory single-quoted into the command string, so a hostile name
// survives verbatim. These tests run the real backend against the fake hc
// and read the terminal.run params; the wrap's shell safety is proved by
// execing it with a directory that carries spaces, quotes and a command
// substitution attempt.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// TestSoh781StartPrependsPathPrependToTheLaunchArgv: with Start.PathPrepend
// set the terminal.run program is /bin/sh and the argv is `-c` followed by
// the fixed prepend script, the resolved agent executable and the agent's
// own args, element by element; without it the argv is byte-identical to
// the unwrapped launch, and the rest of the request never changes.
func TestSoh781StartPrependsPathPrependToTheLaunchArgv(t *testing.T) {
	agentDir := filepath.Join(t.TempDir(), "agents")
	exe := installFakeAgentExecutable(t, agentDir, "claude")
	args := []string{"--model", "m", "two words", `it's "q" $(id)`, "a\nb"}
	start := func(t *testing.T, prepend []string) (map[string]any, string) {
		t.Helper()
		env, conn, calls := startEnv(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
		})
		env["PATH"] = agentDir + string(filepath.ListSeparator) + env["PATH"]
		if runtime.GOOS == "windows" {
			env["PATHEXT"] = ".exe"
		}
		b := newBackend(env, conn)
		rep := b.Start(context.Background(), transport.Start{Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000", Args: args, PathPrepend: prepend}, transport.Call{})
		if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
		_, params := parseTerminalRunReq(t, conn.getWritten())
		return params, exe
	}

	t.Run("with the key the argv wraps with the prepend", func(t *testing.T) {
		params, exe := start(t, []string{"/opt/my dir", "/opt/it's"})
		// The exact fixed script: each directory single-quoted (the literal
		// quote in the second name becomes the quote-escape sequence), the
		// child's own $PATH kept after the prepended entries.
		wantScript := `PATH='/opt/my dir':'/opt/it'\''s':$PATH; export PATH; exec "$0" "$@"`
		want := append([]any{"/bin/sh", "-c", wantScript, exe}, toAnySlice(args)...)
		if !reflect.DeepEqual(params["argv"], want) {
			t.Fatalf("argv: %#v want %#v", params["argv"], want)
		}
		if params["cwd"] != "/tmp/w7" || params["name"] != "w7" || params["caller"] != "t1" ||
			params["no_notify"] != true || params["outlive_parent"] != true || params["wait"] != false {
			t.Fatalf("request changed by the wrap: %v", params)
		}
		if !reflect.DeepEqual(params["env"], map[string]any{"SOHO_TRANSPORT": "hc"}) ||
			!reflect.DeepEqual(params["labels"], map[string]any{"soho.session": "sX"}) {
			t.Fatalf("env/labels changed by the wrap: %v / %v", params["env"], params["labels"])
		}
	})
	t.Run("without the key the argv is byte-identical", func(t *testing.T) {
		params, exe := start(t, nil)
		want := append([]any{exe}, toAnySlice(args)...)
		if !reflect.DeepEqual(params["argv"], want) {
			t.Fatalf("argv: %#v want %#v", params["argv"], want)
		}
	})
}

// TestSoh781PathPrependAppliesInsideTheLoginShell: with both keys the
// login shell stays the outermost wrapper — the profile loads first — and
// the prepend wrap runs inside it, so the prepend applies after the
// profile.
func TestSoh781PathPrependAppliesInsideTheLoginShell(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "zsh")
	agentDir := filepath.Join(t.TempDir(), "agents")
	exe := installFakeAgentExecutable(t, agentDir, "claude")
	args := []string{"--flag"}
	env, conn, calls := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: startReadyIdle},
	})
	env["PATH"] = agentDir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), transport.Start{Name: "w7", Kind: "claude", Cwd: "/tmp/w7", Timeout: "3000", Args: args, LoginShell: shell, PathPrepend: []string{"/opt/bin"}}, transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v", rep)
	}
	wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}, {"get", "t7", "--json"}})
	_, params := parseTerminalRunReq(t, conn.getWritten())
	want := append([]any{
		shell, "-l", "-c", `exec "$0" "$@"`,
		"/bin/sh", "-c", `PATH='/opt/bin':$PATH; export PATH; exec "$0" "$@"`,
		exe,
	}, toAnySlice(args)...)
	if !reflect.DeepEqual(params["argv"], want) {
		t.Fatalf("argv: %#v want %#v", params["argv"], want)
	}
}

// TestSoh781PathPrependWrapSurvivesHostileDirectoryNames execs the real
// wrap with a directory whose name carries spaces, single quotes, double
// quotes, a dollar sign and a command-substitution attempt: the child's
// PATH must gain exactly that directory, verbatim, and the exec must
// succeed. A broken quoting breaks both the exec and the first PATH entry.
func TestSoh781PathPrependWrapSurvivesHostileDirectoryNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the wrap runs /bin/sh; Windows never receives PathPrepend (the caller warns)")
	}
	root := t.TempDir()
	name := `bin with'quote"and$(id)`
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The program the wrap execs prints its own PATH and nothing else.
	prog := filepath.Join(root, "print-path")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nprintf '%s' \"$PATH\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(prog, 0o700); err != nil {
		t.Fatal(err)
	}
	sh, argv := pathPrependLaunch([]string{dir}, prog, nil)
	if sh != "/bin/sh" {
		t.Fatalf("wrap program=%q, want /bin/sh", sh)
	}
	out, err := exec.Command(sh, argv...).CombinedOutput()
	if err != nil {
		t.Fatalf("wrap exec: %v; output %q", err, out)
	}
	gotPath := strings.TrimRight(string(out), "\n")
	first, _, _ := strings.Cut(gotPath, ":")
	if first != dir {
		t.Fatalf("PATH first entry %q, want the hostile directory %q (full PATH %q)", first, dir, gotPath)
	}
	if !strings.Contains(gotPath, dir+":") {
		t.Fatalf("PATH %q does not carry %q verbatim", gotPath, dir)
	}
}
