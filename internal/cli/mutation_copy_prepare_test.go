package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/eval"
	"github.com/djalmajr/soho/internal/platform"
)

// writeMutationCopySetup declares copy.setup in the fixture source's
// project config file — the only layer the prepare run reads.
func writeMutationCopySetup(t *testing.T, f mutationCopyFixture, command string) {
	t.Helper()
	writeConfigFile(t, filepath.Join(f.source, ".agents", "soho.conf"), "copy.setup="+command+"\n")
}

func requirePrepareSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh is not available on PATH: %v", err)
	}
}

// prepareRegistry gives the fixture an existing registry state dir so the
// prepare log lands at <registry>/prepare/<root base>-<hash>.log.
func prepareRegistry(t *testing.T, f *mutationCopyFixture) string {
	t.Helper()
	registry := t.TempDir()
	f.env["SOHO_REGISTRY_DIR"] = registry
	return registry
}

type mutationCopyPrepareResult struct {
	Copy         string `json:"copy"`
	PrepareLog   string `json:"prepare_log"`
	PrepareExit  *int   `json:"prepare_exit"`
	prepareField bool
}

// prepareLogIn extracts the prepare log path a run named on stderr after
// marker (the success line or the failure line).
func prepareLogIn(t *testing.T, stderr, marker string) string {
	t.Helper()
	i := strings.Index(stderr, marker)
	if i < 0 {
		t.Fatalf("stderr=%q; want %q naming the prepare log", stderr, marker)
	}
	rest := stderr[i+len(marker):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	return strings.TrimSpace(rest)
}

// assertPrepareLogShape pins the log's home and unique-per-copy naming
// without mirroring the hash: under <registry>/prepare/, named for the
// lifecycle root base.
func assertPrepareLogShape(t *testing.T, registry, logPath, rootBase string) {
	t.Helper()
	if filepath.Dir(logPath) != filepath.Join(registry, "prepare") {
		t.Fatalf("prepare_log=%q; want it under %q", logPath, filepath.Join(registry, "prepare"))
	}
	if base := filepath.Base(logPath); !strings.HasPrefix(base, rootBase+"-") || !strings.HasSuffix(base, ".log") {
		t.Fatalf("prepare log name %q; want %q prefix and .log suffix", base, rootBase+"-")
	}
}

func decodePrepareResult(t *testing.T, out string) mutationCopyPrepareResult {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &raw); err != nil {
		t.Fatalf("stdout is not the result JSON: %v\n%s", err, out)
	}
	var got mutationCopyPrepareResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	_, got.prepareField = raw["prepare_exit"]
	return got
}

// [E1] A green prepare run: marker inside the copy (not the source), the
// log under the state dir with the command output, stdout exactly the
// path in --print-path mode, and prepare_log/prepare_exit in JSON mode.
func TestMutationCopyPrepareRunsInCopy(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	registry := prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "printf 'prepared\\n' > marker.txt && echo setup-output")
	dest := filepath.Join(f.root, "copy-one")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path", "--prepare")
	if code != 0 || out != dest+"\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 0 and stdout exactly the path", code, out, stderr)
	}
	wantLog := prepareLogIn(t, stderr, "prepare log: ")
	assertPrepareLogShape(t, registry, wantLog, "copy-one")
	if data, err := os.ReadFile(filepath.Join(dest, "marker.txt")); err != nil || string(data) != "prepared\n" {
		t.Fatalf("marker in the copy: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(f.source, "marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("marker exists in the source (the command ran there): %v", err)
	}
	if data, err := os.ReadFile(wantLog); err != nil || !strings.Contains(string(data), "setup-output") {
		t.Fatalf("prepare log %q: %q err=%v", wantLog, data, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(wantLog); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("prepare log mode: %v err=%v; want 0600", info, err)
		}
	}

	destJSON := filepath.Join(f.root, "copy-two")
	code, out, stderr = runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", destJSON, "--prepare")
	got := decodePrepareResult(t, out)
	if code != 0 || got.Copy != destJSON || !got.prepareField || got.PrepareExit == nil || *got.PrepareExit != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want prepare_exit 0 present", code, out, stderr)
	}
	assertPrepareLogShape(t, registry, got.PrepareLog, "copy-two")
	if got.PrepareLog == wantLog {
		t.Fatalf("prepare_log %q shared by two different copies", got.PrepareLog)
	}
	if data, err := os.ReadFile(filepath.Join(destJSON, "marker.txt")); err != nil || string(data) != "prepared\n" {
		t.Fatalf("JSON copy marker: %q err=%v", data, err)
	}
}

// [E2] A setup command that exits 3: exit 6, no path on stdout, the
// command-created copy is gone, and the log is kept and named on stderr. A
// caller-owned --dest directory is kept instead.
func TestMutationCopyPrepareFailureRemovesCopy(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	registry := prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "echo failing-setup; exit 3")
	dest := filepath.Join(f.root, "copy-fail")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path", "--prepare")
	if code != 6 || out != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 6 and empty stdout", code, out, stderr)
	}
	if !strings.Contains(stderr, "prepare failed (exit 3)") {
		t.Fatalf("stderr=%q; want the failure named", stderr)
	}
	wantLog := prepareLogIn(t, stderr, "; log: ")
	assertPrepareLogShape(t, registry, wantLog, "copy-fail")
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("command-created copy remains after prepare failure: %v", err)
	}
	if data, err := os.ReadFile(wantLog); err != nil || !strings.Contains(string(data), "failing-setup") {
		t.Fatalf("kept prepare log: %q err=%v", data, err)
	}

	// A caller-owned --dest (created empty by the caller) is kept.
	callerDest := filepath.Join(f.root, "caller-copy")
	if err := os.Mkdir(callerDest, 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", callerDest, "--prepare")
	if code != 6 || out != "" {
		t.Fatalf("caller dest: exit=%d stdout=%q stderr=%q; want exit 6", code, out, stderr)
	}
	if info, err := os.Stat(callerDest); err != nil || !info.IsDir() {
		t.Fatalf("caller-owned --dest was removed: %v err=%v", info, err)
	}
}

// [E3] A setup command sleeping past --prepare-timeout 1 exits 6 in a
// bounded time and its process tree is ended.
func TestMutationCopyPrepareTimeoutEndsTree(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	pidPath := filepath.Join(f.root, "sleeper.pid")
	writeMutationCopySetup(t, f, "sleep 30 & echo $! > '"+pidPath+"'; wait")
	dest := filepath.Join(f.root, "copy-slow")
	started := time.Now()
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--prepare", "--prepare-timeout", "1")
	elapsed := time.Since(started)
	if code != 6 || out != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 6 and empty stdout", code, out, stderr)
	}
	if !strings.Contains(stderr, "timed out after 1s") {
		t.Fatalf("stderr=%q; want the timeout named", stderr)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("run took %v; the 1s bound was not enforced", elapsed)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("timed-out copy remains: %v", err)
	}
	data, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("sleeper pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("sleeper pid %q: %v", data, err)
	}
	if runtime.GOOS != "windows" {
		// Signal 0 is the existence probe: no error means the sleeper is
		// still running, i.e. the timeout did not end the tree.
		if proc, ferr := os.FindProcess(pid); ferr == nil {
			if err := proc.Signal(syscall.Signal(0)); err == nil {
				t.Fatalf("sleeper process %d is still running after the timeout", pid)
			}
		}
	}
}

// [E4] --prepare without copy.setup refuses (exit 2, no copy); copy.setup
// without --prepare runs nothing and prints the hint (exit 0); a bad or
// unpaired --prepare-timeout is usage (exit 2, no copy).
func TestMutationCopyPrepareOptIn(t *testing.T) {
	requirePrepareSh(t)
	t.Run("prepare without setup refuses", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		prepareRegistry(t, &f)
		dest := filepath.Join(f.root, "copy-nosetup")
		code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--prepare")
		if code != 2 || out != "" || !strings.Contains(stderr, "copy.setup") {
			t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 2 naming copy.setup", code, out, stderr)
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatalf("refused run created a copy: %v", err)
		}
	})
	t.Run("setup without prepare hints and runs nothing", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		prepareRegistry(t, &f)
		writeMutationCopySetup(t, f, "printf 'ran\\n' > marker.txt")
		dest := filepath.Join(f.root, "copy-hint")
		code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path")
		hint := "soho: this project declares copy.setup; add --prepare to run it in the copy"
		if code != 0 || out != dest+"\n" {
			t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 0 with the path", code, out, stderr)
		}
		if !strings.Contains(stderr, hint+"\n") || strings.Count(stderr, hint) != 1 {
			t.Fatalf("stderr=%q; want exactly the one hint line", stderr)
		}
		if _, err := os.Stat(filepath.Join(dest, "marker.txt")); !os.IsNotExist(err) {
			t.Fatalf("copy.setup ran without --prepare: %v", err)
		}
	})
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"zero", []string{"--prepare", "--prepare-timeout", "0"}},
		{"too-large", []string{"--prepare", "--prepare-timeout", "3601"}},
		{"not-a-number", []string{"--prepare", "--prepare-timeout", "soon"}},
		{"negative", []string{"--prepare", "--prepare-timeout", "-1"}},
		{"missing-value", []string{"--prepare", "--prepare-timeout"}},
		{"duplicate", []string{"--prepare", "--prepare", "--prepare-timeout", "5"}},
		{"timeout-without-prepare", []string{"--prepare-timeout", "5"}},
	} {
		t.Run("usage/"+tc.name, func(t *testing.T) {
			f := newMutationCopyFixture(t)
			prepareRegistry(t, &f)
			writeMutationCopySetup(t, f, "true")
			dest := filepath.Join(f.root, "copy-usage")
			args := append([]string{"--source", f.source, "--dest", dest}, tc.args...)
			code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, args...)
			if code != 2 || out != "" || !strings.Contains(stderr, "usage: mutation-copy") {
				t.Fatalf("args=%q exit=%d stdout=%q stderr=%q; want usage exit 2", args, code, out, stderr)
			}
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatalf("usage failure created a copy: %v", err)
			}
		})
	}
}

// [E5] A setup command that creates a symlink escaping into the source:
// the guard re-run after prepare fails (exit 1) and the copy is removed.
func TestMutationCopyPrepareGuardAfterPrepare(t *testing.T) {
	requirePrepareSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("ln -s semantics differ on Windows; the guard re-run is covered on POSIX")
	}
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "printf 'ok\\n' > marker.txt; ln -s '"+f.source+"' escape-link")
	dest := filepath.Join(f.root, "copy-escape")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path", "--prepare")
	if code != 1 || out != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want guard exit 1 and empty stdout", code, out, stderr)
	}
	if !strings.Contains(stderr, "fail no-symlink-into-source") {
		t.Fatalf("stderr=%q; want the guard failure named", stderr)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("copy remains after the post-prepare guard failure: %v", err)
	}
}

// [E6] The environment never supplies the command: SOHO_COPY_SETUP alone
// refuses --prepare and never becomes the hint; config get prints the
// project file's copy.setup, and the config listing has no such row.
func TestMutationCopyPrepareEnvironmentIgnored(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	envCommand := "printf 'env\\n' > env-marker.txt"
	dest := filepath.Join(f.root, "copy-env")
	code, out, stderr := runMutationCopyCmd(t, f, f.root,
		platform.Env{"SOHO_COPY_SETUP": envCommand},
		"--source", f.source, "--dest", dest, "--prepare")
	if code != 2 || out != "" {
		t.Fatalf("env-only --prepare: exit=%d stdout=%q stderr=%q; want refusal exit 2", code, out, stderr)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("env-only --prepare created a copy: %v", err)
	}
	code, out, stderr = runMutationCopyCmd(t, f, f.root,
		platform.Env{"SOHO_COPY_SETUP": envCommand},
		"--source", f.source, "--dest", dest, "--print-path")
	if code != 0 || out != dest+"\n" || strings.Contains(stderr, "copy.setup") {
		t.Fatalf("env-only without --prepare: exit=%d stdout=%q stderr=%q; want exit 0, no hint", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(dest, "env-marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("the env command ran in the copy: %v", err)
	}

	// config get prints what --prepare would run: with only the env value
	// set it prints the empty form, never the env command (F4).
	f.env["SOHO_COPY_SETUP"] = envCommand
	code, out, stderr = runIn(t, []string{"config", "get", "copy.setup"}, f.env, f.source)
	if code != 0 || out != "\n" || stderr != "" {
		t.Fatalf("config get copy.setup with env only: exit=%d stdout=%q stderr=%q; want the empty form", code, out, stderr)
	}
	delete(f.env, "SOHO_COPY_SETUP")

	writeMutationCopySetup(t, f, "echo from-project-file")
	code, out, stderr = runIn(t, []string{"config", "get", "copy.setup"}, f.env, f.source)
	if code != 0 || out != "echo from-project-file\n" || stderr != "" {
		t.Fatalf("config get copy.setup: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	code, out, stderr = runIn(t, []string{"config"}, f.env, f.source)
	if code != 0 || strings.Contains(out, "copy.setup") || strings.Contains(out, "copy_setup") {
		t.Fatalf("config listing changed: exit=%d stderr=%q output has a copy.setup row=%t", code, stderr, strings.Contains(out, "copy"))
	}
}

// [E7] With the sibling --link placement the command runs in the nested
// copy, not in the lifecycle root.
func TestMutationCopyPrepareSiblingPlacement(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "printf 'nested\\n' > marker.txt")
	deps := filepath.Join(f.root, "external dependencies")
	if err := os.Mkdir(deps, 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil,
		"--source", f.source, "--link", "../shared="+deps, "--print-path", "--prepare")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	copyPath := strings.TrimSuffix(out, "\n")
	root := filepath.Dir(copyPath)
	if filepath.Base(copyPath) != filepath.Base(f.source) {
		t.Fatalf("stdout=%q; want the nested copy of %q", copyPath, f.source)
	}
	if data, err := os.ReadFile(filepath.Join(copyPath, "marker.txt")); err != nil || string(data) != "nested\n" {
		t.Fatalf("marker in the nested copy: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("marker exists in the lifecycle root (the command ran there): %v", err)
	}
}

// mutationCopyPidAlive reports whether pid still answers a signal-0 probe (POSIX).
func mutationCopyPidAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// TestMutationCopyPrepareSignalHelper re-runs this test binary as the real
// `soho mutation-copy --prepare` child the signal tests interrupt. Without
// the helper env it is a no-op pass.
func TestMutationCopyPrepareSignalHelper(t *testing.T) {
	source := os.Getenv("SOHO_PREPARE_SIGNAL_SOURCE")
	dest := os.Getenv("SOHO_PREPARE_SIGNAL_DEST")
	if source == "" || dest == "" {
		return
	}
	if os.Getenv("SOHO_PREPARE_SIGNAL_IGNORE_HUP") == "1" {
		signal.Ignore(syscall.SIGHUP)
	}
	env := platform.Env{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	os.Exit(Run([]string{"mutation-copy", "--source", source, "--dest", dest, "--print-path", "--prepare"}, env))
}

// [E1/F1] SIGTERM and SIGHUP to soho during prepare end the setup tree:
// the sleeper child is gone, soho exits 6 with `prepare failed
// (interrupted)`, and the command-created copy and its origin marker are
// removed. Only the soho child this test started is signalled.
func TestMutationCopyPrepareInterruptedBySignal(t *testing.T) {
	requirePrepareSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals; the signal context is exercised on Unix")
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			f := newMutationCopyFixture(t)
			prepareRegistry(t, &f)
			pidPath := filepath.Join(f.root, "sleeper.pid")
			writeMutationCopySetup(t, f, "sleep 30 & echo $! > '"+pidPath+"'; wait")
			dest := filepath.Join(f.root, "copy-signal")
			cmd := exec.Command(os.Args[0], "-test.run=^TestMutationCopyPrepareSignalHelper$", "-test.count=1")
			cmd.Dir = f.root
			cmd.Env = append(withCoverage(f.env.List()),
				"SOHO_PREPARE_SIGNAL_SOURCE="+f.source,
				"SOHO_PREPARE_SIGNAL_DEST="+dest)
			var stdout, stderr strings.Builder
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			childPid := cmd.Process.Pid
			waitErr := make(chan error, 1)
			go func() { waitErr <- cmd.Wait() }()
			stop := func() {
				select {
				case <-waitErr:
				default:
					_ = cmd.Process.Kill()
					<-waitErr
				}
			}
			// Wait (bounded) for the setup to spawn its sleeper.
			sleeperPid := 0
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) && sleeperPid == 0 {
				if data, err := os.ReadFile(pidPath); err == nil {
					sleeperPid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				}
				if sleeperPid == 0 {
					select {
					case err := <-waitErr:
						t.Fatalf("soho child (pid %d) exited before spawning the sleeper: %v stdout=%q stderr=%q", childPid, err, stdout.String(), stderr.String())
					case <-time.After(50 * time.Millisecond):
					}
				}
			}
			if sleeperPid == 0 {
				stop()
				t.Fatalf("sleeper pid file never appeared; stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
			if err := cmd.Process.Signal(sig); err != nil {
				stop()
				t.Fatalf("signal soho child pid %d: %v", childPid, err)
			}
			select {
			case err := <-waitErr:
				code := 0
				if exitErr, ok := err.(*exec.ExitError); ok {
					code = exitErr.ExitCode()
				} else if err != nil {
					t.Fatalf("wait soho child: %v", err)
				}
				if code != 6 {
					t.Fatalf("soho exit=%d stdout=%q stderr=%q; want exit 6 (interrupted)", code, stdout.String(), stderr.String())
				}
			case <-time.After(15 * time.Second):
				_ = cmd.Process.Kill()
				<-waitErr
				t.Fatalf("soho child pid %d did not exit within 15s of %v; stdout=%q stderr=%q", childPid, sig, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("stdout=%q; want empty (--print-path prints nothing on failure)", stdout.String())
			}
			if !strings.Contains(stderr.String(), "prepare failed (interrupted)") {
				t.Fatalf("stderr=%q; want prepare failed (interrupted)", stderr.String())
			}
			if mutationCopyPidAlive(sleeperPid) {
				t.Fatalf("sleeper pid %d still running after soho got %v", sleeperPid, sig)
			}
			if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatalf("command-created copy remains after interruption: %v", err)
			}
			if _, err := os.Stat(originMarkerPath(dest)); !os.IsNotExist(err) {
				t.Fatalf("origin marker remains after interruption: %v", err)
			}
		})
	}
}

// [E1] SOH-693: with SIGHUP ignored in the soho child (started under
// nohup), a SIGHUP does not cancel the prepare; SIGTERM still does. The
// E2 control is TestMutationCopyPrepareInterruptedBySignal's SIGHUP case
// (not ignored, cancels as before).
func TestMutationCopyPrepareSIGHUPIgnoredDoesNotCancel(t *testing.T) {
	requirePrepareSh(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals; the signal context is exercised on Unix")
	}
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	pidPath := filepath.Join(f.root, "sleeper.pid")
	writeMutationCopySetup(t, f, "sleep 30 & echo $! > '"+pidPath+"'; wait")
	dest := filepath.Join(f.root, "copy-hup-ignored")
	cmd := exec.Command(os.Args[0], "-test.run=^TestMutationCopyPrepareSignalHelper$", "-test.count=1")
	cmd.Dir = f.root
	cmd.Env = append(withCoverage(f.env.List()),
		"SOHO_PREPARE_SIGNAL_SOURCE="+f.source,
		"SOHO_PREPARE_SIGNAL_DEST="+dest,
		"SOHO_PREPARE_SIGNAL_IGNORE_HUP=1")
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	stop := func() {
		select {
		case <-waitErr:
		default:
			_ = cmd.Process.Kill()
			<-waitErr
		}
	}
	sleeperPid := 0
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && sleeperPid == 0 {
		if data, err := os.ReadFile(pidPath); err == nil {
			sleeperPid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if sleeperPid == 0 {
			select {
			case err := <-waitErr:
				t.Fatalf("soho child exited before spawning the sleeper: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if sleeperPid == 0 {
		stop()
		t.Fatalf("sleeper pid file never appeared; stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		stop()
		t.Fatalf("signal soho child with SIGHUP: %v", err)
	}
	select {
	case err := <-waitErr:
		t.Fatalf("soho exited (%v) on SIGHUP despite SIGHUP being ignored; stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	case <-time.After(700 * time.Millisecond):
	}
	if !mutationCopyPidAlive(sleeperPid) {
		stop()
		t.Fatalf("sleeper pid %d died after SIGHUP to soho; prepare was cancelled", sleeperPid)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		stop()
		t.Fatalf("signal soho child with SIGTERM: %v", err)
	}
	select {
	case err := <-waitErr:
		code := 0
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else if err != nil {
			t.Fatalf("wait soho child: %v", err)
		}
		if code != 6 {
			t.Fatalf("soho exit=%d stdout=%q stderr=%q; want exit 6 (SIGTERM still interrupts)", code, stdout.String(), stderr.String())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-waitErr
		t.Fatalf("soho child did not exit within 15s of SIGTERM; stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "prepare failed (interrupted)") {
		t.Fatalf("stderr=%q; want prepare failed (interrupted)", stderr.String())
	}
	if mutationCopyPidAlive(sleeperPid) {
		t.Fatalf("sleeper pid %d still running after SIGTERM", sleeperPid)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("command-created copy remains after SIGTERM: %v", err)
	}
}

// [E4] SOH-691 A: the prepare log name is keyed by the copy root the
// registry records. Two roots with the same base (and the same dest)
// get different names; the same root gives the same name; the helper
// matches the path the prepare writes.
func TestMutationCopyPrepareLogNameKeyedByRoot(t *testing.T) {
	base := t.TempDir()
	rootA := filepath.Join(base, "a", "copy")
	rootB := filepath.Join(base, "b", "copy")
	dest := filepath.Join(base, "a", "copy", "worktree")
	nameA := MutationCopyPrepareLogName(rootA)
	nameB := MutationCopyPrepareLogName(rootB)
	if nameA == nameB {
		t.Fatalf("same-base roots %q and %q share log name %q", rootA, rootB, nameA)
	}
	if got := MutationCopyPrepareLogName(rootA); got != nameA {
		t.Fatalf("same root gives %q, want %q", got, nameA)
	}
	sum := sha256.Sum256([]byte(rootA))
	want := "copy-" + hex.EncodeToString(sum[:])[:8] + ".log"
	if nameA != want {
		t.Fatalf("MutationCopyPrepareLogName(%q)=%q; want %q", rootA, nameA, want)
	}
	registry := t.TempDir()
	env := platform.Env{"SOHO_REGISTRY_DIR": registry}
	logPath, reason := mutationCopyPrepareLogPath(env, base, rootA, dest)
	if reason != "" {
		t.Fatalf("mutationCopyPrepareLogPath reason=%q", reason)
	}
	if filepath.Base(logPath) != nameA {
		t.Fatalf("prepare log path base=%q; want MutationCopyPrepareLogName(rootA)=%q (logPath=%q)", filepath.Base(logPath), nameA, logPath)
	}
	if filepath.Dir(logPath) != filepath.Join(registry, "prepare") {
		t.Fatalf("prepare log dir=%q; want %q", filepath.Dir(logPath), filepath.Join(registry, "prepare"))
	}
}

// [E2/F2] Two sibling-layout runs of one source get distinct prepare logs,
// both kept; so do two caller --dest copies with the same base name.
func TestMutationCopyPrepareLogUniquePerCopy(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	registry := prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "echo unique-probe")
	deps := filepath.Join(f.root, "external")
	if err := os.Mkdir(deps, 0o700); err != nil {
		t.Fatal(err)
	}
	runSibling := func() mutationCopyPrepareResult {
		code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--link", "../shared="+deps, "--prepare")
		if code != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
		}
		return decodePrepareResult(t, out)
	}
	first, second := runSibling(), runSibling()
	if first.PrepareLog == second.PrepareLog {
		t.Fatalf("two sibling runs share prepare_log %q; the second overwrote the first run's log", first.PrepareLog)
	}
	for _, got := range []mutationCopyPrepareResult{first, second} {
		if data, err := os.ReadFile(got.PrepareLog); err != nil || !strings.Contains(string(data), "unique-probe") {
			t.Fatalf("prepare log %q: %q err=%v", got.PrepareLog, data, err)
		}
	}
	assertPrepareLogShape(t, registry, first.PrepareLog, "soho-mutation")

	runDest := func(rel string) mutationCopyPrepareResult {
		dest := filepath.Join(f.root, filepath.FromSlash(rel))
		code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--prepare")
		if code != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
		}
		return decodePrepareResult(t, out)
	}
	a, b := runDest("a/copy"), runDest("b/copy")
	if a.PrepareLog == b.PrepareLog {
		t.Fatalf("same-base --dest copies share prepare_log %q", a.PrepareLog)
	}
}

// [E3/F3] A run whose tree cannot be proved ended (CleanupErr from the
// runner) is a prepare failure: exit 6, empty stdout, copy removed.
func TestMutationCopyPrepareCleanupErrorFails(t *testing.T) {
	requirePrepareSh(t)
	f := newMutationCopyFixture(t)
	prepareRegistry(t, &f)
	writeMutationCopySetup(t, f, "true")
	orig := validateRunOwned
	validateRunOwned = func(context.Context, string, []string, eval.OwnedProcessOptions) (eval.OwnedProcessResult, error) {
		return eval.OwnedProcessResult{Started: true, ExitCode: 0, CleanupErr: errors.New("fixture tree still running")}, nil
	}
	t.Cleanup(func() { validateRunOwned = orig })
	dest := filepath.Join(f.root, "copy-cleanup")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path", "--prepare")
	if code != 6 || out != "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want exit 6 and empty stdout", code, out, stderr)
	}
	if !strings.Contains(stderr, "could not prove the process tree ended") {
		t.Fatalf("stderr=%q; want the cleanup failure named", stderr)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("copy remains after the cleanup-error prepare failure: %v", err)
	}
}
