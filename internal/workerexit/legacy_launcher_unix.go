//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"fmt"
	"os"
	"path/filepath"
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

// LegacyChildProgramQualified proves that pid is the still-live direct child
// of the prepared plan. A Node interpreter running a shebang CLI, or a
// version-manager shim that execs one, has a kernel executable that is not the
// selected script: the exact argument vector may still name the prepared
// program. Each candidate is compared by inode, never by basename or label,
// and the identity read is bracketed with two ProcStartIdentity reads. No
// argument text is logged or returned.
func LegacyChildProgramQualified(pid int, program, programID string, env platform.Env) bool {
	if pid <= 0 || program == "" || !filepath.IsAbs(program) {
		return false
	}
	prepared, err := os.Stat(program)
	if err != nil || !prepared.Mode().IsRegular() {
		return false
	}
	if programID != "" && legacyProgramID(prepared) != programID {
		return false
	}
	before, _, beforeLive := platform.ProcStartIdentity(pid, env)
	if before == "" || beforeLive != platform.ProcRunning {
		return false
	}
	exe, argv, err := platform.ProcExec(pid)
	after, _, afterLive := platform.ProcStartIdentity(pid, env)
	if err != nil || after == "" || afterLive != platform.ProcRunning || before != after {
		return false
	}
	if legacySameFile(exe, prepared) {
		return true
	}
	for _, token := range argv {
		if filepath.IsAbs(token) && legacySameFile(token, prepared) {
			return true
		}
	}
	return false
}

func legacySameFile(path string, expected os.FileInfo) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(info, expected)
}
