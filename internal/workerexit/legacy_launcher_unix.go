//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/djalmajr/soho/internal/platform"
)

// legacyProgramID is the opaque inode identity of the prepared native plan.
// It is stored in the bounded launch file so a path replaced after preparation
// cannot answer for the selected program.
func legacyProgramID(info os.FileInfo) string {
	if info == nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
}

func legacyProcessField(pid int, field string, env platform.Env) (int, bool) {
	if pid <= 0 {
		return 0, false
	}
	locale := env.Clone()
	locale["LC_ALL"] = "C"
	r := platform.RunCli("ps", []string{"-o", field + "=", "-p", strconv.Itoa(pid)}, platform.RunOptions{Env: locale, TimeoutMs: 5000})
	if r.NotFound || r.TimedOut || r.Error != "" || r.Status == nil || *r.Status != 0 {
		return 0, false
	}
	fields := strings.Fields(r.Stdout)
	if len(fields) != 1 {
		return 0, false
	}
	value, err := strconv.Atoi(fields[0])
	return value, err == nil && value > 0
}

// LegacyChildProgramQualified proves that pid is the still-live direct child
// of the qualified supervisor and was started from the exact prepared plan.
// The proof is a launch-owned start identity written by that supervisor, a
// direct kernel parent and foreground group match, and a stable process
// lifetime bracketed around one executable read. An interpreter that execs
// over the original script is legitimate: no argv token or executable name is
// used as the plan identity. No raw argument text is read or logged.
func LegacyChildProgramQualified(pid, supervisorPID int, program, programID, expectedStart string, env platform.Env) bool {
	if pid <= 0 || supervisorPID <= 0 || pid == supervisorPID || program == "" || !filepath.IsAbs(program) || expectedStart == "" {
		return false
	}
	prepared, err := os.Stat(program)
	if err != nil || !prepared.Mode().IsRegular() {
		return false
	}
	if programID != "" && legacyProgramID(prepared) != programID {
		return false
	}
	if parent, ok := legacyProcessField(pid, "ppid", env); !ok || parent != supervisorPID {
		return false
	}
	if group, ok := legacyProcessField(pid, "pgid", env); !ok || group != supervisorPID {
		return false
	}
	before, _, beforeLive := platform.ProcStartIdentity(pid, env)
	if before == "" || beforeLive != platform.ProcRunning || before != expectedStart {
		return false
	}
	exe, _, exeErr := platform.ProcExec(pid)
	after, _, afterLive := platform.ProcStartIdentity(pid, env)
	if exeErr != nil || exe == "" || after == "" || afterLive != platform.ProcRunning || after != expectedStart {
		return false
	}
	return true
}

func legacySameFile(path string, expected os.FileInfo) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(info, expected)
}

// legacyNodeID returns the immutable dev/inode identity of an owned leaf.
func legacyNodeID(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
}
