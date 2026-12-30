//go:build !windows

package queue

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// memoryLimitBound bounds every helper run for a memory limit:
// systemd-run --version, the probe, and the systemctl reads and
// resets. None of them holds the slot, so none gets fd 3.
const memoryLimitBound = 2 * time.Second

// memoryLimitPlan is the memory-limit decision made once, before the
// job enters the line: whether the command will start under a
// systemd scope, or run as today with one fallback line. The
// command itself is found only at its start, when the limit
// applies. A limit of 0 means no --memory-max was given.
type memoryLimitPlan struct {
	limit   int64
	text    string // the flag as written, for the over-limit line
	applied bool
	reason  string // when not applied
	systemd string // absolute path of systemd-run
	unit    string // the scope unit for this run, when applied
}

// memoryLimitUnit names the scope of one run: new for each run, from
// this process's PID and start in nanoseconds, never from the label
// or the command path.
func memoryLimitUnit() string {
	return fmt.Sprintf("soho-queue-%d-%d.scope", os.Getpid(), time.Now().UnixNano())
}

// systemdRunArgs builds the argument list after the systemd-run
// binary, exactly as checked on systemd 262: the scope puts itself
// in place and then becomes the command, so the PID, group, open
// descriptors, nice value, environment and terminal stay, and
// --expand-environment=no keeps $ and % in arguments literal. argv
// is a list, never a shell string; its first element is the
// resolved absolute command path.
func systemdRunArgs(unit string, limit int64, argv []string) []string {
	out := []string{
		"--user", "--scope", "--quiet", "--expand-environment=no",
		"--unit=" + unit,
		"-p", fmt.Sprintf("MemoryMax=%d", limit),
		"-p", "MemorySwapMax=0",
		"--",
	}
	return append(out, argv...)
}

// probeArgs builds the one probe argument list: a 64M scope around
// an absolute `true`.
func probeArgs(truePath string) []string {
	return []string{
		"--user", "--scope", "--quiet", "--expand-environment=no",
		"-p", "MemoryMax=64M",
		"-p", "MemorySwapMax=0",
		"--", truePath,
	}
}

// Test seams for the memory-limit decision (tests restore them with
// t.Cleanup; nil/real in production). Each helper run is bounded by
// memoryLimitBound.
var (
	memoryLimitLookup     = exec.LookPath
	memoryLimitVersionOut = func(path string, env []string) (string, error) {
		return memoryLimitHelper(env, path, "--version")
	}
	memoryLimitControllersOut = func() (string, error) {
		data, err := os.ReadFile(memoryLimitControllersPath())
		return string(data), err
	}
	memoryLimitProbeRun = func(systemdRun, truePath string, env []string) error {
		_, err := memoryLimitHelper(env, systemdRun, probeArgs(truePath)...)
		return err
	}
	memoryLimitShowOut = func(unit string, env []string) (string, error) {
		return memoryLimitHelper(env, "systemctl", "--user", "show", unit, "-p", "Result", "--value")
	}
	memoryLimitResetRun = func(unit string, env []string) error {
		_, err := memoryLimitHelper(env, "systemctl", "--user", "reset-failed", unit)
		return err
	}
)

// memoryLimitHelper runs one helper program and returns what it wrote. It
// never takes longer than memoryLimitBound and a short delay: a process that
// the helper started and that keeps the output open does not hold soho.
func memoryLimitHelper(env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), memoryLimitBound)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	return string(out), err
}

// memoryLimitControllersPath is the cgroup.controllers of the user
// manager itself, not of the kernel root: the root says what the
// kernel has, not what the manager may use.
func memoryLimitControllersPath() string {
	uid := os.Getuid()
	return fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/cgroup.controllers", uid, uid)
}

// decideMemoryLimit decides, from the OS, the caller's environment
// and the seams above, whether a limit can be enforced. The probe
// runs only when every earlier check passes, and only once.
func decideMemoryLimit(goos string, env []string) (applied bool, reason string, systemdRun string) {
	if goos != "linux" {
		return false, "not Linux", ""
	}
	path, err := memoryLimitLookup("systemd-run")
	if err != nil {
		return false, "systemd-run not found", ""
	}
	// systemd-run --user works with only one of the two: no manager
	// is the reason only when both are empty; the probe decides
	// the rest.
	if envValue(env, "XDG_RUNTIME_DIR") == "" && envValue(env, "DBUS_SESSION_BUS_ADDRESS") == "" {
		return false, "no user systemd manager", path
	}
	version, err := memoryLimitVersionOut(path, env)
	if err != nil {
		return false, "systemd version unreadable", path
	}
	if v, ok := parseSystemdVersion(version); !ok {
		return false, "systemd version unreadable", path
	} else if v < 254 {
		return false, "systemd version older than 254", path
	}
	controllers, err := memoryLimitControllersOut()
	if err != nil {
		return false, "no memory controller", path
	}
	hasMemory := false
	for _, tok := range strings.Fields(controllers) {
		if tok == "memory" {
			hasMemory = true
			break
		}
	}
	if !hasMemory {
		return false, "no memory controller", path
	}
	truePath, err := memoryLimitLookup("true")
	if err != nil {
		return false, "true not found", path
	}
	if err := memoryLimitProbeRun(path, truePath, env); err != nil {
		return false, sanitizeForLine(fmt.Sprintf("probe failed: %v", err)), path
	}
	return true, "", path
}

// parseSystemdVersion reads the first number of the first line of
// `systemd-run --version` output ("systemd 262 (...)").
func parseSystemdVersion(out string) (int, bool) {
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		for _, tok := range strings.Fields(line) {
			if n, err := strconv.Atoi(tok); err == nil {
				return n, true
			}
		}
		return 0, false
	}
	return 0, false
}

func envValue(env []string, key string) string {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix)
		}
	}
	return ""
}

// planMemoryLimit runs the decision (the one probe) for a
// --memory-max run. The command is not found here: it is found at
// its start, so a program built while the job waits still runs.
func planMemoryLimit(req runRequest, env []string) memoryLimitPlan {
	plan := memoryLimitPlan{limit: req.memoryMaxBytes, text: req.memoryMaxText}
	if plan.limit <= 0 || len(req.argv) == 0 {
		return plan
	}
	applied, reason, systemd := decideMemoryLimit(runtime.GOOS, env)
	plan.applied = applied
	plan.reason = reason
	plan.systemd = systemd
	if applied {
		plan.unit = memoryLimitUnit()
	}
	return plan
}

// resolveCommandForLimit finds the command at its start and gives its
// absolute path. The search is the one of exec.Command itself, so the same
// program is found, or refused with the same text, with and without a
// limit: an empty or a relative entry of PATH included. What exec.Command
// leaves to the start (a path that is missing, a folder, no permission) is
// asked here, because systemd-run would answer it with its own text and
// code.
func resolveCommandForLimit(name, cwd string) (string, error) {
	cmd := exec.Command(name)
	if cmd.Err != nil {
		return "", cmd.Err
	}
	path := cmd.Path
	if !filepath.IsAbs(path) {
		// Not filepath.Join: it would take "link/.." away, which the
		// system follows, and the slash at the end of a file.
		path = cwd + string(os.PathSeparator) + path
	}
	err := syscall.Access(path, 1) // X_OK
	if err == nil {
		if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
			err = syscall.EACCES
		}
	}
	if err != nil {
		return "", &os.PathError{Op: "fork/exec", Path: name, Err: err}
	}
	return path, nil
}

// checkMemoryLimitOOM runs after the slot is free and before soho
// ends by the command's signal: for an applied limit and a non-zero
// end, it reads the unit's Result and, on oom-kill, prints the
// over-limit line, then resets the failed unit. Any error in the
// two calls changes nothing.
func checkMemoryLimitOOM(plan memoryLimitPlan, env []string, stderr io.Writer, label string, code int) {
	if !plan.applied || code == 0 {
		return
	}
	if result, err := memoryLimitShowOut(plan.unit, env); err == nil && strings.TrimSpace(result) == "oom-kill" {
		limitText := plan.text
		if limitText == "" {
			limitText = formatBytes(plan.limit)
		}
		_, _ = fmt.Fprintf(stderr, "soho queue: %s went past its memory limit of %s\n", sanitizeForLine(label), limitText)
	}
	_ = memoryLimitResetRun(plan.unit, env)
}
