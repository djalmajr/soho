package cli

// SOH-560 dispatch layer: a worker spawned with --ai-jail publishes its
// report through the write grant attached at spawn, which covers the
// private per-agent reports directory the spawn staged under the registry
// (<registry>/reports/<agent>). The dispatch reads that opt-in from the
// worker's own roster row through spawn.RosterAIJail and routes only the
// report target there: the opt-in is never inferred from a brief, a
// previous pointer or any other optional input, and dispatch never
// creates or adopts the directory — a missing, malformed or symlinked
// staged target refuses clearly. Composed briefs, the task-report pointer,
// sidecars and last-report files keep their existing locations; only the
// report directory moves.

import (
	"errors"
	"os"
	"path/filepath"
)

// dispatchJailReportDir returns the staged private report directory of the
// admitted worker: <sd>/reports/<agent>, where sd is the caller's resolved
// registry and agent the admitted roster name (one plain path element).
// The target is accepted only as it already stands: every component below
// the registry is checked with Lstat and must be a real directory, so a
// symlink, a file or a missing level refuses instead of being followed or
// created — the report can never be redirected outside this registry by an
// element planted below it.
func dispatchJailReportDir(sd, agent string) (string, error) {
	if agent == "" || agent != filepath.Base(agent) || agent == "." || agent == ".." {
		return "", errors.New("the admitted worker name is not one plain path element")
	}
	cur := sd
	for _, part := range []string{"reports", agent} {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("the staged report directory below the registry is missing or is not a plain directory")
		}
	}
	return cur, nil
}
