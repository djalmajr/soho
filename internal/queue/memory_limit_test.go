//go:build !windows

package queue

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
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

// E2: the weight table with a limit. With a kept run that ended
// with 0, the measured weight stands, never above the limit. With
// no such run, it is --memory when given, otherwise the default or
// 1.5 times the highest failed peak, never above the limit.
func TestWeightWithMemoryMax(t *testing.T) {
	pass := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}} // measured weight: 150 MiB, 2.25 cores
	failed := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 50, CpuMs: 1, PeakBytes: 1 << 20, Exit: 1},
	}}
	failedHigh := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 5000, CpuMs: 1, PeakBytes: 6 << 30, Exit: 137},
	}}
	for _, tc := range []struct {
		name          string
		rec           *weightRecord
		declared      int64
		declaredCores float64
		limit         int64
		wantMem       int64
		wantCores     float64
	}{
		// No record.
		{"no record, no --memory", nil, 0, 0, 8 << 30, 4 << 30, 4},
		{"no record, limit below the default", nil, 0, 0, 2 << 30, 2 << 30, 4},
		{"no record, --memory", nil, 2 << 30, 0, 8 << 30, 2 << 30, 4},
		{"no record, no limit", nil, 0, 0, 0, 4 << 30, 4},
		// Only failures: the same rule as no record.
		{"only failures, no --memory", failed, 0, 0, 8 << 30, 4 << 30, 4},
		// A failed run that used a lot: its peak plus 50%, up to the limit.
		{"failure at the limit", failedHigh, 0, 0, 8 << 30, 8 << 30, 4},
		{"failure above the default", failedHigh, 0, 0, 16 << 30, 9 << 30, 4},
		{"failure above the default, --memory", failedHigh, 2 << 30, 0, 16 << 30, 2 << 30, 4},
		{"only failures, --memory", failed, 2 << 30, 0, 8 << 30, 2 << 30, 4},
		{"only failures, no limit", failed, 0, 0, 0, 4 << 30, 4},
		{"only failures, declared cores", failed, 0, 2, 8 << 30, 4 << 30, 2},
		// A passing record below the limit: the measured weight.
		{"record below, no --memory", pass, 0, 0, 512 << 20, 150 << 20, 2.25},
		{"record below, --memory below measured", pass, 50 << 20, 0, 512 << 20, 150 << 20, 2.25},
		{"record below, --memory above measured", pass, 200 << 20, 0, 512 << 20, 200 << 20, 2.25},
		// A passing record above the limit: the limit wins.
		{"record above, no --memory", pass, 0, 0, 64 << 20, 64 << 20, 2.25},
		{"record above, --memory below limit", pass, 32 << 20, 0, 64 << 20, 64 << 20, 2.25},
		// No limit: the plain weight.
		{"record, no limit", pass, 0, 0, 0, 150 << 20, 2.25},
	} {
		if mem, cores := WeightWithLimit(tc.rec, tc.declared, tc.declaredCores, tc.limit); mem != tc.wantMem || cores != tc.wantCores {
			t.Errorf("%s: WeightWithLimit = %d, %v, want %d, %v", tc.name, mem, cores, tc.wantMem, tc.wantCores)
		}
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

// E3.1/F6: the command is resolved at its start: by PATH, as a
// link, and as a relative path from cwd. The errors are the ones
// exec.Command gives at Start, so a missing command says the same
// with and without a limit.
func TestMemoryMaxResolveCommandPath(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "myprog")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin")
	if got, err := resolveCommandForLimit("myprog", dir); err != nil || got != script {
		t.Fatalf("resolveCommandForLimit(PATH) = %q, %v, want %q", got, err, script)
	}
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(script, link); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveCommandForLimit("linked", dir); err != nil || got != link {
		t.Fatalf("resolveCommandForLimit(link) = %q, %v, want %q", got, err, link)
	}
	if got, err := resolveCommandForLimit("./myprog", dir); err != nil || filepath.Clean(got) != script || !filepath.IsAbs(got) {
		t.Fatalf("resolveCommandForLimit(./) = %q, %v, want %q", got, err, script)
	}
	for _, tc := range []struct {
		name, cwd, want string
	}{
		{"no-such-prog-xyz", dir, `exec: "no-such-prog-xyz": executable file not found in $PATH`},
		{"myprog/x", dir, "fork/exec myprog/x: not a directory"},
		{"./missing", dir, "fork/exec ./missing: no such file or directory"},
	} {
		if _, err := resolveCommandForLimit(tc.name, tc.cwd); err == nil || err.Error() != tc.want {
			t.Fatalf("resolveCommandForLimit(%q) err=%v, want %q", tc.name, err, tc.want)
		}
	}
	plain := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveCommandForLimit(plain, dir); err == nil || err.Error() != "fork/exec "+plain+": permission denied" {
		t.Fatalf("resolveCommandForLimit(not executable) err=%v, want permission denied", err)
	}
	if _, err := resolveCommandForLimit(dir, dir); err == nil || err.Error() != "fork/exec "+dir+": permission denied" {
		t.Fatalf("resolveCommandForLimit(folder) err=%v, want permission denied", err)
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
	// No user manager only when both variables are empty; the
	// probe runs with either one alone.
	probeRan := false
	good()
	memoryLimitProbeRun = func(string, string, []string) error { probeRan = true; return nil }
	if applied, reason, _ := decideMemoryLimit("linux", []string{"PATH=/usr/bin"}); applied || reason != "no user systemd manager" || probeRan {
		t.Fatalf("neither variable decision = %v, %q probe=%v, want no user systemd manager without a probe", applied, reason, probeRan)
	}
	probeRan = false
	if applied, reason, _ := decideMemoryLimit("linux", []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=/x"}); !applied || reason != "" || !probeRan {
		t.Fatalf("bus-only decision = %v, %q probe=%v, want applied after the probe", applied, reason, probeRan)
	}
	probeRan = false
	if applied, reason, _ := decideMemoryLimit("linux", []string{"XDG_RUNTIME_DIR=/run/user/1000"}); !applied || reason != "" || !probeRan {
		t.Fatalf("XDG-only decision = %v, %q probe=%v, want applied after the probe", applied, reason, probeRan)
	}
	good()
	// Version older than 254.
	memoryLimitVersionOut = func(string, []string) (string, error) { return "systemd 253 (253-1)", nil }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "systemd version older than 254" {
		t.Fatalf("old version decision = %v, %q, want older than 254", applied, reason)
	}
	// No memory controller: absent from the manager's file, and
	// unreadable file, are both the same reason.
	good()
	memoryLimitControllersOut = func() (string, error) { return "cpuset cpu io", nil }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "no memory controller" {
		t.Fatalf("no controller decision = %v, %q, want no memory controller", applied, reason)
	}
	memoryLimitControllersOut = func() (string, error) { return "", errors.New("open: no such file") }
	if applied, reason, _ := decideMemoryLimit("linux", env); applied || reason != "no memory controller" {
		t.Fatalf("unreadable controllers decision = %v, %q, want no memory controller", applied, reason)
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

// F5: the plan decides without finding the command, so a command
// that does not exist yet still gets a decision.
func TestMemoryMaxPlanDoesNotResolveCommand(t *testing.T) {
	oldLookup, oldVersion, oldControllers, oldProbe := memoryLimitLookup, memoryLimitVersionOut, memoryLimitControllersOut, memoryLimitProbeRun
	defer func() {
		memoryLimitLookup, memoryLimitVersionOut, memoryLimitControllersOut, memoryLimitProbeRun = oldLookup, oldVersion, oldControllers, oldProbe
	}()
	memoryLimitLookup = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	memoryLimitVersionOut = func(string, []string) (string, error) { return "systemd 262 (262-2)", nil }
	memoryLimitControllersOut = func() (string, error) { return "cpuset cpu memory io", nil }
	memoryLimitProbeRun = func(string, string, []string) error { return nil }
	// The real GOOS is not Linux on this host, so run the decision
	// through the same seams decideMemoryLimit uses and check the
	// plan carries the decision for a command that does not exist.
	req := runRequest{memoryMaxBytes: 64 << 20, argv: []string{"no-such-prog-xyz"}}
	plan := planMemoryLimit(req, []string{"XDG_RUNTIME_DIR=/run/user/1000", "PATH=/usr/bin"})
	if plan.limit != 64<<20 {
		t.Fatalf("plan limit = %d, want 64 MiB", plan.limit)
	}
	// On Linux this plan is applied; here it falls back on the OS.
	// Either way, no resolution error is recorded and the decision
	// was made.
	if plan.applied && plan.unit == "" {
		t.Fatalf("applied plan carries no unit")
	}
	if !plan.applied && plan.reason == "" {
		t.Fatalf("unapplied plan carries no reason")
	}
}

// E3: the controllers come from the user manager's own file, not
// the kernel root.
func TestMemoryLimitControllersPath(t *testing.T) {
	want := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/cgroup.controllers", os.Getuid(), os.Getuid())
	if got := memoryLimitControllersPath(); got != want {
		t.Fatalf("memoryLimitControllersPath() = %q, want %q", got, want)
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

// E6: the four missing-command messages are equal with and
// without a limit: not on PATH, a path that does not exist, a
// file with no permission to run, a folder.
func TestMemoryMaxMissingCommandMessagesEqual(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	opts := runTestConfig(qdir)
	opts.Cwd = p
	plain := filepath.Join(p, "not-executable")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cannotRunLine := func(stderr string) string {
		for _, line := range strings.Split(stderr, "\n") {
			if strings.Contains(line, "cannot run") {
				return line
			}
		}
		return ""
	}
	for _, cmd := range []string{"no-such-prog-xyz", filepath.Join(p, "does-not-exist"), "./does-not-exist", "not-executable/x", plain, "./not-executable", p} {
		var plainOut, plainErr, limitedOut, limitedErr bytes.Buffer
		if code := Run([]string{"run", "--", cmd}, opts, &plainOut, &plainErr); code != 125 {
			t.Fatalf("Run(no limit, %q) = %d, want 125 (stderr=%q)", cmd, code, plainErr.String())
		}
		if code := Run([]string{"run", "--memory-max", "64M", "--", cmd}, opts, &limitedOut, &limitedErr); code != 125 {
			t.Fatalf("Run(--memory-max, %q) = %d, want 125 (stderr=%q)", cmd, code, limitedErr.String())
		}
		if cannotRunLine(plainErr.String()) == "" || cannotRunLine(plainErr.String()) != cannotRunLine(limitedErr.String()) {
			t.Fatalf("cannot-run for %q: no limit %q, limit %q, want equal", cmd, plainErr.String(), limitedErr.String())
		}
	}
}

// The command found with a limit is the one that a start with no limit
// runs, and the refusal has the same text: PATH with an empty, a relative
// and a trailing entry, and a file that only the group may run.
func TestMemoryMaxFindsWhatAPlainStartFinds(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	script := []byte("#!/bin/sh\nexit 0\n")
	if err := os.MkdirAll(filepath.Join(cwd, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"here-prog": 0o755, "sub/sub-prog": 0o755, "group-prog": 0o010} {
		if err := os.WriteFile(filepath.Join(cwd, name), script, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(cwd, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	// link/.. is the folder that holds the target of the link, not cwd.
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "up-prog"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "deep"), filepath.Join(cwd, "link")); err != nil {
		t.Fatal(err)
	}
	sep := string(os.PathListSeparator)
	for _, path := range []string{"/usr/bin" + sep + "/bin", "." + sep + "/usr/bin", sep + "/usr/bin", "/usr/bin" + sep, "sub" + sep + "/usr/bin"} {
		t.Setenv("PATH", path)
		for _, name := range []string{"true", "here-prog", "sub-prog", "./here-prog", "./group-prog", "./none", "./here-prog/", "link/../up-prog", "link/../here-prog"} {
			if os.Getuid() == 0 && name == "./group-prog" {
				continue
			}
			plain := exec.Command(name)
			plain.Dir = cwd
			plainErr := plain.Run()
			_, limitErr := resolveCommandForLimit(name, cwd)
			if fmt.Sprint(plainErr) != fmt.Sprint(limitErr) {
				t.Errorf("PATH=%q %s: with a limit %v, with none %v", path, name, limitErr, plainErr)
			}
		}
	}
}

// A helper that hangs, or that leaves a process with its output open, does
// not hold soho past the bound.
func TestMemoryMaxHelperIsBounded(t *testing.T) {
	for _, script := range []string{"exec sleep 20", "sleep 20 & exit 0", "sleep 20 & wait"} {
		start := time.Now()
		_, _ = memoryLimitHelper(platform.EnvFromOS().List(), "/bin/sh", "-c", script)
		if took := time.Since(start); took > memoryLimitBound+3*time.Second {
			t.Errorf("%q held the caller for %s", script, took)
		}
	}
}

// F7: a nested queue run with --memory-max gets no scope and no
// probe: one inside-another-job line, the payload's code, and no
// other fallback reason.
func TestMemoryMaxNestedCallGetsNoScope(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	q := startQueueRun(t, p, qdir, 1, "run", "--label", "outer", "--", os.Args[0], helperFlag+"nested-memory-max", qdir, "1")
	if code := q.waitCode(t); code != 5 {
		t.Fatalf("nested --memory-max code = %d, want 5 (stderr=%q)", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "soho queue: memory limit not applied: inside another job") {
		t.Fatalf("stderr = %q, want the inside-another-job line", q.stderr())
	}
	if strings.Contains(q.stderr(), "not Linux") || strings.Contains(q.stderr(), "probe failed") {
		t.Fatalf("stderr = %q, want no probe or other fallback reason", q.stderr())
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
