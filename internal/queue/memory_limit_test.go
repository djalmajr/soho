//go:build !windows

package queue

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// E1: --memory-max parses like --memory, and together --memory
// above --memory-max is a usage error.
func TestParseRunArgsMemoryMax(t *testing.T) {
	req, problem := parseRunArgs([]string{"run", "--memory-max", "64M", "--label", "app", "--", "npm", "test"})
	if problem != "" {
		t.Fatalf("problem=%q, want none", problem)
	}
	if req.memoryMaxBytes != 64<<20 || req.memoryMaxText != "64M" {
		t.Fatalf("memoryMax=%d text=%q, want 64 MiB and 64M", req.memoryMaxBytes, req.memoryMaxText)
	}
	if req2, _ := parseRunArgs([]string{"run", "--memory-max=1024G", "--", "true"}); req2.memoryMaxBytes != 1024<<30 {
		t.Fatalf("--memory-max=1024G = %d, want 1024 GiB", req2.memoryMaxBytes)
	}
	if req3, _ := parseRunArgs([]string{"run", "--memory-max", "1M", "--", "true"}); req3.memoryMaxBytes != 1<<20 {
		t.Fatalf("--memory-max 1M = %d, want 1 MiB", req3.memoryMaxBytes)
	}
	for _, args := range [][]string{
		{"run", "--memory-max", "6", "--", "true"},
		{"run", "--memory-max", "1025G", "--", "true"},
		{"run", "--memory-max", "0M", "--", "true"},
		{"run", "--memory-max"},
	} {
		if _, problem := parseRunArgs(args); problem == "" {
			t.Fatalf("parseRunArgs(%v) accepted, want a problem", args)
		}
	}
	if _, problem := parseRunArgs([]string{"run", "--memory-max", "6", "--", "true"}); problem != `invalid --memory-max "6": must be a whole number followed by M or G, from 1M to 1024G` {
		t.Fatalf("problem=%q, want the exact --memory-max text", problem)
	}
	// Both together: above is a usage error, equal and below pass.
	if _, problem := parseRunArgs([]string{"run", "--memory", "2G", "--memory-max", "1G", "--", "true"}); problem == "" {
		t.Fatal("--memory above --memory-max accepted, want a usage error")
	}
	if _, problem := parseRunArgs([]string{"run", "--memory-max", "1G", "--memory", "2G", "--", "true"}); problem == "" {
		t.Fatal("--memory-max before --memory above accepted, want a usage error")
	}
	for _, args := range [][]string{
		{"run", "--memory", "1G", "--memory-max", "1G", "--", "true"},
		{"run", "--memory", "512M", "--memory-max", "1G", "--", "true"},
	} {
		if _, problem := parseRunArgs(args); problem != "" {
			t.Fatalf("parseRunArgs(%v) problem=%q, want none", args, problem)
		}
	}
	if !strings.Contains(QueueUsage, "[--memory-max <N>M|G]") {
		t.Fatalf("QueueUsage=%q, want --memory-max listed", QueueUsage)
	}
}

// E2: with a limit, the memory weight is the limit, whatever the
// record or the declaration says.
func TestWeightWithMemoryMax(t *testing.T) {
	rec := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}}
	// No record: the limit replaces the 4 GiB default.
	if mem, cores := WeightWithLimit(nil, 0, 0, 64<<20); mem != 64<<20 || cores != 4 {
		t.Fatalf("WeightWithLimit(no record) = %d, %v, want 64 MiB, 4", mem, cores)
	}
	// Record above the limit (100 MiB -> 150 MiB weight): the limit wins.
	if mem, _ := WeightWithLimit(rec, 0, 0, 64<<20); mem != 64<<20 {
		t.Fatalf("WeightWithLimit(record above) = %d, want the 64 MiB limit", mem)
	}
	// Record below the limit: the measured weight stands.
	if mem, _ := WeightWithLimit(rec, 0, 0, 512<<20); mem != 150<<20 {
		t.Fatalf("WeightWithLimit(record below) = %d, want 150 MiB", mem)
	}
	// With --memory below the limit: the declaration stands.
	if mem, _ := WeightWithLimit(nil, 32<<20, 0, 64<<20); mem != 32<<20 {
		t.Fatalf("WeightWithLimit(declared below) = %d, want 32 MiB", mem)
	}
	// No limit: the plain weight.
	if mem, _ := WeightWithLimit(rec, 0, 0, 0); mem != 150<<20 {
		t.Fatalf("WeightWithLimit(no limit) = %d, want 150 MiB", mem)
	}
}

// E3: the systemd-run argument list, byte for byte, for a command
// with spaces, $HOME, %h, an empty argument and a --.
func TestMemoryMaxSystemdRunArgs(t *testing.T) {
	got := systemdRunArgs("soho-queue-123-456.scope", 64<<20, []string{"/usr/bin/my cmd", "a b", "$HOME", "%h", "", "--", "x"})
	want := []string{
		"--user", "--scope", "--quiet", "--expand-environment=no",
		"--unit=soho-queue-123-456.scope",
		"-p", "MemoryMax=67108864",
		"-p", "MemorySwapMax=0",
		"--", "/usr/bin/my cmd", "a b", "$HOME", "%h", "", "--", "x",
	}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("systemdRunArgs = %q, want %q", got, want)
	}
	if len(probeArgs("/usr/bin/true")) != 10 || probeArgs("/usr/bin/true")[8] != "--" {
		t.Fatalf("probeArgs = %q, want the 64M probe around true", probeArgs("/usr/bin/true"))
	}
	if !strings.Contains(strings.Join(probeArgs("/usr/bin/true"), " "), "MemoryMax=64M") {
		t.Fatalf("probeArgs = %q, want MemoryMax=64M", probeArgs("/usr/bin/true"))
	}
	// The unit name comes only from PID and start: no label, no path.
	unitRe := regexp.MustCompile(`^soho-queue-[0-9]+-[0-9]+\.scope$`)
	if !unitRe.MatchString(memoryLimitUnit()) {
		t.Fatalf("memoryLimitUnit() = %q, want soho-queue-<pid>-<start>.scope", memoryLimitUnit())
	}
}

// E3.1: the command is resolved before wrapping: by PATH, as a link,
// and as a relative path from cwd.
func TestMemoryMaxResolveCommandPath(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "myprog")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + dir + string(os.PathListSeparator) + "/usr/bin"}
	if got, err := resolveCommandPath("myprog", dir, env); err != nil || got != script {
		t.Fatalf("resolveCommandPath(PATH) = %q, %v, want %q", got, err, script)
	}
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(script, link); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCommandPath("linked", dir, env); err != nil || got != link {
		t.Fatalf("resolveCommandPath(link) = %q, %v, want %q", got, err, link)
	}
	if got, err := resolveCommandPath("./myprog", dir, env); err != nil || got != script {
		t.Fatalf("resolveCommandPath(./) = %q, %v, want %q", got, err, script)
	}
	if _, err := resolveCommandPath("no-such-prog-xyz", dir, env); err == nil {
		t.Fatal("resolveCommandPath(missing) succeeded, want an error")
	}
	if _, err := resolveCommandPath("./missing", dir, env); err == nil {
		t.Fatal("resolveCommandPath(./missing) succeeded, want an error")
	}
}

// E6: every reason of the list, by a fake. The seams are restored
// with t.Cleanup; the decision takes goos explicitly so the
// non-Linux case runs on any host.
func TestMemoryMaxDecisionReasons(t *testing.T) {
	oldLookup, oldVersion, oldControllers, oldProbe := memoryLimitLookup, memoryLimitVersionOut, memoryLimitControllersOut, memoryLimitProbeRun
	defer func() {
		memoryLimitLookup, memoryLimitVersionOut, memoryLimitControllersOut, memoryLimitProbeRun = oldLookup, oldVersion, oldControllers, oldProbe
	}()
	env := []string{"XDG_RUNTIME_DIR=/run/user/1000", "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1000/bus", "PATH=/usr/bin"}
	good := func() {
		memoryLimitLookup = func(name string) (string, error) { return "/usr/bin/" + name, nil }
		memoryLimitVersionOut = func(string, []string) (string, error) { return "systemd 262 (262-2)", nil }
		memoryLimitControllersOut = func() (string, error) { return "cpuset cpu memory io", nil }
		memoryLimitProbeRun = func(string, string, []string) error { return nil }
	}
	// Not Linux.
	good()
	if applied, reason, _ := decideMemoryLimit("darwin", env); applied || reason != "not Linux" {
		t.Fatalf("darwin decision = %v, %q, want not applied, not Linux", applied, reason)
	}
	// No systemd-run.
	memoryLimitLookup = func(string) (string, error) { return "", errors.New("nope") }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "systemd-run not found" {
		t.Fatalf("missing decision = %v, %q, want systemd-run not found", applied, reason)
	}
	// No user manager: no XDG_RUNTIME_DIR, then no bus.
	good()
	if applied, reason, _ := decideMemoryLimit("linux", []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/x"}); applied || reason != "no user systemd manager" {
		t.Fatalf("no XDG decision = %v, %q, want no user systemd manager", applied, reason)
	}
	if applied, reason, _ := decideMemoryLimit("linux", []string{"XDG_RUNTIME_DIR=/run/user/1000"}); applied || reason != "no user systemd manager" {
		t.Fatalf("no bus decision = %v, %q, want no user systemd manager", applied, reason)
	}
	// Version older than 254.
	memoryLimitVersionOut = func(string, []string) (string, error) { return "systemd 253 (253-1)", nil }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "systemd version older than 254" {
		t.Fatalf("old version decision = %v, %q, want older than 254", applied, reason)
	}
	// No memory controller.
	good()
	memoryLimitControllersOut = func() (string, error) { return "cpuset cpu io", nil }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "no memory controller" {
		t.Fatalf("no controller decision = %v, %q, want no memory controller", applied, reason)
	}
	// Probe fails.
	good()
	memoryLimitProbeRun = func(string, string, []string) error { return errors.New("boom") }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || !strings.HasPrefix(reason, "probe failed") {
		t.Fatalf("probe decision = %v, %q, want probe failed", applied, reason)
	}
	// All good: applied, with the resolved systemd-run.
	good()
	if applied, reason, path := decideMemoryLimit("linux", env); !applied || reason != "" || path != "/usr/bin/systemd-run" {
		t.Fatalf("good decision = %v, %q, %q, want applied", applied, reason, path)
	}
}

// E6 on this host: --memory-max falls back with one line and runs
// the command as today. On Linux this test is the probe's word:
// when the probe passes the limit applies and no fallback line
// appears, so the test only asserts the run itself.
func TestMemoryMaxFallbackRunsCommand(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	args := append([]string{"run", "--memory-max", "64M", "--label", "fallback"}, append([]string{"--"}, payloadArgv("exit", "7")...)...)
	if code := Run(args, opts, &out, &errBuf); code != 7 {
		t.Fatalf("Run(--memory-max) = %d, want 7 (stderr=%q)", code, errBuf.String())
	}
	if runtime.GOOS == "linux" {
		return // the probe decides; the real Linux tests cover both ways
	}
	if !strings.Contains(errBuf.String(), "soho queue: memory limit not applied: not Linux") {
		t.Fatalf("stderr = %q, want the not-applied line", errBuf.String())
	}
	if strings.Count(errBuf.String(), "memory limit not applied") != 1 {
		t.Fatalf("stderr = %q, want exactly one not-applied line", errBuf.String())
	}
}

// E7: a command that does not exist ends 125 with the present
// message, with --memory-max as well.
func TestMemoryMaxMissingCommand(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	var out, errBuf bytes.Buffer
	missing := filepath.Join(p, "no-such-program-memory-max")
	if code := Run([]string{"run", "--memory-max", "64M", "--", missing}, opts, &out, &errBuf); code != 125 {
		t.Fatalf("Run(missing, --memory-max) = %d, want 125 (stderr=%q)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "cannot run") || !strings.Contains(errBuf.String(), missing) {
		t.Fatalf("stderr = %q, want the present cannot-run message naming the command", errBuf.String())
	}
}

// E5 (unit part): the over-limit check prints only on oom-kill,
// always resets the unit, and stays silent on other results.
func TestMemoryMaxCheckOOM(t *testing.T) {
	oldShow, oldReset := memoryLimitShowOut, memoryLimitResetRun
	defer func() { memoryLimitShowOut, memoryLimitResetRun = oldShow, oldReset }()
	plan := memoryLimitPlan{limit: 64 << 20, text: "64M", applied: true, unit: "soho-queue-1-2.scope"}
	resetCalled := false
	memoryLimitResetRun = func(string, []string) error { resetCalled = true; return nil }
	memoryLimitShowOut = func(string, []string) (string, error) { return "oom-kill\n", nil }
	var errBuf bytes.Buffer
	checkMemoryLimitOOM(plan, nil, &errBuf, "heavy", 137)
	if errBuf.String() != "soho queue: heavy went past its memory limit of 64M\n" || !resetCalled {
		t.Fatalf("oom-kill: stderr=%q reset=%v, want the over-limit line and a reset", errBuf.String(), resetCalled)
	}
	resetCalled = false
	errBuf.Reset()
	memoryLimitShowOut = func(string, []string) (string, error) { return "exit-code", nil }
	checkMemoryLimitOOM(plan, nil, &errBuf, "heavy", 1)
	if errBuf.String() != "" || !resetCalled {
		t.Fatalf("exit-code: stderr=%q reset=%v, want silence and a reset", errBuf.String(), resetCalled)
	}
	// Exit 0: neither call.
	resetCalled = false
	memoryLimitShowOut = func(string, []string) (string, error) { t.Fatal("show called for a zero exit"); return "", nil }
	checkMemoryLimitOOM(plan, nil, &errBuf, "heavy", 0)
	if resetCalled {
		t.Fatal("reset called for a zero exit")
	}
	// Not applied: neither call.
	checkMemoryLimitOOM(memoryLimitPlan{limit: 64 << 20, applied: false, unit: "x"}, nil, &errBuf, "heavy", 137)
	if resetCalled {
		t.Fatal("reset called when the limit was not applied")
	}
}
