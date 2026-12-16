//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const launcherTestArg = "SOHO_TEST_GEMINI_LAUNCHER_ARG"

func TestLegacyGeminiLauncherEntry(t *testing.T) {
	arg, selected := os.LookupEnv(launcherTestArg)
	if !selected {
		return
	}
	argv := []string{os.Args[0]}
	if arg != "" {
		argv = append(argv, arg)
	}
	handled, code, err := RunLegacyGeminiLauncher(argv)
	if !handled {
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func runLegacyGeminiProbeFixture(args []string) {
	if filepath.Base(os.Args[0]) != "gemini-probe" || len(args) != 1 {
		return
	}
	switch args[0] {
	case "--version", "--help", "-h":
		if os.Getenv(LegacyGeminiLauncherEnv) != "" ||
			os.Getenv("PATH") != "/bin:/usr/bin" ||
			os.Getenv("HC_TERMINAL_ID") != "original-core-id" {
			os.Exit(3)
		}
		fmt.Println("native probe", args[0])
		os.Exit(0)
	}
}

func legacyLauncherFixture(t *testing.T) (root, executable, probe string) {
	t.Helper()
	root = ownedRoot(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probe = filepath.Join(root, "gemini-probe")
	in, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		t.Fatal(err)
	}
	return root, executable, probe
}

func TestLegacyGeminiLauncherRouting(t *testing.T) {
	t.Setenv(LegacyGeminiLauncherEnv, "")
	if handled, _, _ := RunLegacyGeminiLauncher([]string{"gemini"}); handled {
		t.Fatal("an alias without a launch directory entered the supervisor")
	}
	root, executable, probe := legacyLauncherFixture(t)
	t.Setenv(LegacyGeminiLauncherEnv, root)
	if handled, _, _ := RunLegacyGeminiLauncher([]string{"soho"}); handled {
		t.Fatal("an ordinary soho invocation entered the supervisor")
	}
	if err := PrepareLegacyGeminiLauncher(root, executable, executable); err == nil {
		t.Fatal("the launcher accepted the supervisor as its own native child")
	}
	if err := PrepareLegacyGeminiLauncher(root, probe, executable); err != nil {
		t.Fatal(err)
	}
	if handled, code, err := RunLegacyGeminiLauncher([]string{"gemini"}); !handled || code != 125 || !errors.Is(err, ErrInvalid) {
		t.Fatalf("a foreign alias was not refused: handled=%t code=%d err=%v", handled, code, err)
	}
}

func TestLegacyGeminiLauncherProbesPreserveNativeOutput(t *testing.T) {
	root, executable, probe := legacyLauncherFixture(t)
	if err := PrepareLegacyGeminiLauncher(root, executable, probe); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--version", "--help", "-h"} {
		out, code := runLegacyLauncherTest(t, root, "wrong-pane", arg)
		if code != 0 || strings.TrimSpace(out) != "native probe "+arg {
			t.Fatalf("probe %s code=%d out=%q", arg, code, out)
		}
	}
	for _, leaf := range []string{claimName, ReceiptFile, SocketFile} {
		if _, err := os.Lstat(filepath.Join(root, leaf)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a capability probe created %s: %v", leaf, err)
		}
	}
}

func TestLegacyGeminiLauncherRefusesInvalidPaneAndClaimedRoot(t *testing.T) {
	root, executable, probe := legacyLauncherFixture(t)
	if err := PrepareLegacyGeminiLauncher(root, executable, probe); err != nil {
		t.Fatal(err)
	}
	if out, code := runLegacyLauncherTest(t, root, "t7", ""); code != 125 || !strings.Contains(out, ErrInvalid.Error()) {
		t.Fatalf("invalid pane code=%d out=%q", code, out)
	}
	claim := filepath.Join(root, claimName)
	if _, err := os.Lstat(claim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid pane left a claim: %v", err)
	}
	if err := os.Mkdir(claim, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, code := runLegacyLauncherTest(t, root, legacyTerminal, ""); code != 125 || out == "" {
		t.Fatalf("claimed root code=%d out=%q", code, out)
	}
	if _, err := os.Lstat(filepath.Join(root, ReceiptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the second launch created a receipt: %v", err)
	}
}

func runLegacyLauncherTest(t *testing.T, root, pane, arg string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(root, "gemini"), "-test.run=^TestLegacyGeminiLauncherEntry$")
	cmd.Env = []string{
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(),
		LegacyGeminiLauncherEnv + "=" + root, launcherTestArg + "=" + arg,
		"HERDR_PANE_ID=" + pane, "HC_TERMINAL_ID=original-core-id", "PATH=/bin:" + root + ":/usr/bin:" + root,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatalf("starting Go launcher: %v", err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// TestLegacyChildProgramQualifiedInterpreterScript proves a real interpreter-
// backed CLI qualifies: the kernel executable is /bin/sh, while the exact
// prepared script path appears in the bracketed argument vector.
func TestLegacyChildProgramQualifiedInterpreterScript(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "gemini-script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec /bin/sleep 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "child.pid")
	supervisorScript := filepath.Join(dir, "supervisor")
	scriptBody := fmt.Sprintf("#!/bin/sh\n%s &\necho $! > %s\nwait\n", strconv.Quote(script), strconv.Quote(pidFile))
	if err := os.WriteFile(supervisorScript, []byte(scriptBody), 0o700); err != nil {
		t.Fatal(err)
	}
	supervisor := exec.Command(supervisorScript)
	supervisor.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := supervisor.Start(); err != nil {
		t.Fatalf("starting owned supervisor: %v", err)
	}
	t.Cleanup(func() {
		_ = supervisor.Process.Kill()
		_ = supervisor.Wait()
	})

	var childPID int
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			childPID, err = strconv.Atoi(strings.TrimSpace(string(data)))
			if err == nil && childPID > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("owned supervisor did not publish its direct child")
		}
		time.Sleep(5 * time.Millisecond)
	}
	env := platform.Env{"PATH": "/bin:/usr/bin"}
	// Wait until the shebang script has actually exec'd its final interpreter.
	deadline = time.Now().Add(3 * time.Second)
	for {
		exe, _, err := platform.ProcExec(childPID)
		if err == nil && strings.HasSuffix(exe, "/sleep") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the child never exec'd the final interpreter")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start, _, live := platform.ProcStartIdentity(childPID, env)
	if start == "" || live != platform.ProcRunning {
		t.Fatal("direct child start identity unavailable")
	}
	id := legacyProgramIDFromPath(script)
	if !LegacyChildProgramQualified(childPID, supervisor.Process.Pid, script, id, start, env) {
		t.Fatal("the prepared interpreter-backed CLI was not qualified")
	}
	if LegacyChildProgramQualified(childPID, supervisor.Process.Pid, script, strings.Repeat("0", len(id)), start, env) {
		t.Fatal("a substituted prepared plan qualified")
	}
	if LegacyChildProgramQualified(childPID, supervisor.Process.Pid+1, script, id, start, env) {
		t.Fatal("a foreign supervisor qualified")
	}
	if LegacyChildProgramQualified(childPID, supervisor.Process.Pid, script, id, strings.Repeat("0", len(start)), env) {
		t.Fatal("a changed child start identity qualified")
	}
}

func TestLegacyGeminiPreparesRefusingPreExistingProofDirectory(t *testing.T) {
	root, executable, probe := legacyLauncherFixture(t)
	// A pre-existing private proof directory must never be adopted: the
	// producer refuses and leaves the foreign directory untouched.
	preExisting := filepath.Join(root, ".proof")
	if err := os.Mkdir(preExisting, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(preExisting, "foreign")
	if err := os.WriteFile(foreign, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareLegacyGeminiLauncher(root, executable, probe); err == nil {
		t.Fatal("prepare adopted a pre-existing proof directory")
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the pre-existing proof directory was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, legacyGeminiLaunchFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused prepare published the launcher plan: %v", err)
	}
}

func TestLegacyGeminiIndexKeepsReplacementAfterUnlink(t *testing.T) {
	t.Setenv(testRootPrefixEnv, "wx-test-")
	_, executable, probe := legacyLauncherFixture(t)
	stateDir := t.TempDir()
	launch, err := PrepareLegacyLaunch(stateDir, "workspace", executable, probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(launch.Root) })
	launch.Identity = legacyCompletionFixture().Identity
	launch.PGID = launch.Identity.SupervisorPID
	pane := launch.Identity.Terminal
	if err := RecordLegacyLaunch(stateDir, pane, launch); err != nil {
		t.Fatal(err)
	}
	index, err := openLegacyIndex(stateDir, pane)
	if err != nil {
		t.Fatal(err)
	}
	defer index.file.Close()
	if err := os.Remove(index.path); err != nil {
		t.Fatal(err)
	}
	if err := RecordLegacyLaunch(stateDir, pane, launch); err != nil {
		t.Fatal(err)
	}
	pinned, err := index.file.Stat()
	if err != nil || !os.SameFile(pinned, index.info) {
		t.Fatalf("the decoded index was not pinned after unlink: %v", err)
	}
	if err := index.remove(); !errors.Is(err, ErrMismatched) {
		t.Fatalf("removing a replaced index: got %v, want ErrMismatched", err)
	}
	if current, err := LookupLegacyLaunch(stateDir, pane); err != nil || current.ID != launch.ID {
		t.Fatalf("qualified replacement was not preserved: %v", err)
	}
}
