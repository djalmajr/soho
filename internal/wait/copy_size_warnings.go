package wait

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-994: when a report settles, each registered copy of its worker over
// copy_warn_mb gives one warning, once per report. It only warns: nothing is
// removed, and the status, the exit code and the JSON line stay as they are.

// copySizeMarker is the wait file that keeps the report already warned about.
const copySizeMarker = "copy-size-warned"

var (
	// settledCopySizeTimeout bounds all the walks of one settle together.
	settledCopySizeTimeout = 2 * time.Second
	settledCopySize        = core.CopiesDirSize
)

// copyWarnLimit is copy_warn_mb in bytes; 0 is off, and an invalid value is
// reported and reads as the default.
func copyWarnLimit(ctx *core.Config, env platform.Env) int64 {
	raw := core.Cfg(ctx, "copy_warn_mb", fmt.Sprint(core.CopyWarnDefaultMB), env)
	megabytes, ok := core.CopyWarnMB(raw)
	if !ok {
		sendWarning(fmt.Sprintf("invalid value '%s' for copy_warn_mb; using the default %d", raw, core.CopyWarnDefaultMB))
		megabytes = core.CopyWarnDefaultMB
	}
	return megabytes << 20
}

func warnLargeCopies(sd, agent, report string, ctx *core.Config, env platform.Env) {
	if warned, _ := readWaitFile(sd, agent, copySizeMarker); warned == report {
		return
	}
	paths := settledCopyPaths(sd, agent, env)
	if len(paths) == 0 {
		return
	}
	limit := copyWarnLimit(ctx, env)
	if limit == 0 {
		return
	}
	deadline, cancel := context.WithTimeout(context.Background(), settledCopySizeTimeout)
	defer cancel()
	warned := false
	core.MeasureCopies(deadline, settledCopySize, paths, func(i int, size core.CopySize) {
		// A partial size is a lower bound: over the limit it is proof, under
		// it nothing is known and nothing is said.
		if size.Bytes <= limit {
			return
		}
		warned = true
		sendWarning(fmt.Sprintf("the mutation copy %s of '%s' has %s, over copy_warn_mb=%d; when it is not needed any more, '%s' releases it from outside with '%s' ('soho release %s' removes it too)",
			core.PrintableText(paths[i]), agent, size, limit>>20, agent, core.CopyReleaseCommand(paths[i]), agent))
	})
	if warned {
		writeWaitFile(sd, agent, copySizeMarker, report+"\n")
	}
}

// settledCopyPaths is the copies on disk registered to agent, the
// registrations still queued for this state folder included. A registry that
// cannot be read gives none.
func settledCopyPaths(sd, agent string, env platform.Env) []string {
	rows, err := core.ReadCopiesLimited(sd, 1<<20)
	if err != nil {
		return nil
	}
	if workspace := settledWorkspaceID(sd); workspace != "" {
		rows = append(rows, core.PendingCopiesFor(sd, workspace, env)...)
	}
	paths := []string{}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Owner != agent || seen[row.Path] {
			continue
		}
		seen[row.Path] = true
		if info, err := os.Lstat(row.Path); err == nil && info.IsDir() {
			paths = append(paths, row.Path)
		}
	}
	sort.Strings(paths)
	return paths
}
