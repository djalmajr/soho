package doctor

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
)

var doctorCopiesSize = core.CopiesDirSize
var doctorCopiesSizeTimeout = 5 * time.Second

// doctorCopiesVolumeLimit is the total size over which doctor names the
// unregistered-copy volume even without pressure (SOH-783 item 3b).
const doctorCopiesVolumeLimit = 1024 * 1024 * 1024

func doctorCopiesPressure(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	svc := backend.New(env)
	workspace := svc.Runtime.Caller().WorkspaceID
	stateDir := filepath.Join(core.StateRootPath(ctx, env, cwd), workspace)
	part, parent := core.CopiesWarningPressure(ctx, env, stateDir)
	if part != "" {
		s.Warning(part + "; 'soho gc --include-unregistered' removes this project's")
	}
	if workspace == "" {
		return
	}
	rows, err := core.ReadCopies(stateDir)
	if err != nil {
		return
	}
	rows = append(rows, core.PendingCopiesFor(stateDir, workspace, env)...)
	now := time.Now()
	dirs := core.CopiesScanDirs(env, cwd)
	// One deadline serves every walk below.
	deadline, cancel := context.WithTimeout(context.Background(), doctorCopiesSizeTimeout)
	defer cancel()
	measured := map[string]core.CopySize{}
	if low := core.CopiesLowDisks(ctx, env, stateDir); len(low) > 0 {
		copies := core.CopiesOnLowDisks(low, dirs, rows, doctorCopiesProject(env, cwd), now)
		for _, line := range core.LowDiskReport(deadline, doctorCopiesSize, low, parent, copies, core.CopyParents(env, svc), env) {
			fmt.Fprintf(s.Out, "  %s\n", line)
		}
		for _, entry := range copies {
			measured[entry.Path] = entry.Size
		}
	}
	// SOH-783 item 3b: the unregistered-copy volume, this project and
	// others, is named even without pressure once it passes 1 GB. The
	// total counts the whole sizes only — a copy that was not read to its end
	// adds to the count, never to the total — so an unmeasured pile stays
	// silent rather than claiming a size it cannot prove.
	parentDevice, parentOK := core.CopiesDevice(parent)
	count, total := 0, int64(0)
	missing := []string{}
	add := func(size core.CopySize) {
		if !size.Partial {
			total += size.Bytes
		}
	}
	for _, entry := range core.UnregisteredCopies(dirs, rows, now, -time.Duration(1<<63-1)) {
		if device, ok := platform.DiskDevice(entry.Path); !parentOK || !ok || device != parentDevice {
			continue
		}
		count++
		if size, ok := measured[entry.Path]; ok {
			add(size)
		} else {
			missing = append(missing, entry.Path)
		}
	}
	core.MeasureCopies(deadline, doctorCopiesSize, missing, func(_ int, size core.CopySize) { add(size) })
	if total > doctorCopiesVolumeLimit {
		fmt.Fprintf(s.Out, "  %d unregistered mutation copies, %s total (this project and others); 'soho gc --include-unregistered' removes them\n", count, platform.HumanSize(total))
	}
}

// doctorCopiesProject is the git common-directory identity stored in origin
// markers, "" when it cannot be read. SOH-879: the scrubbed environment
// (gitenv.Scrub) — an inherited GIT_DIR, GIT_WORK_TREE, GIT_CONFIG_PARAMETERS
// or GIT_CEILING_DIRECTORIES would resolve the identity to the caller's
// repository, mislabeling this project's copies.
func doctorCopiesProject(env platform.Env, cwd string) string {
	result := platform.RunCli("git", []string{"-C", cwd, "rev-parse", "--path-format=absolute", "--git-common-dir"}, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: cwd, TimeoutMs: 2000})
	if result.Status == nil || *result.Status != 0 {
		return ""
	}
	project, _ := filepath.EvalSymlinks(strings.TrimSpace(result.Stdout))
	return project
}
