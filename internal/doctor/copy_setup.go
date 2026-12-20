package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
)

// copySetupLockfiles are the dependency lockfiles whose presence makes a
// mutation copy useless without its installed dependencies (SOH-603 D10),
// in the order the warning names the first one found.
var copySetupLockfiles = []string{"bun.lock", "bun.lockb", "package-lock.json", "pnpm-lock.yaml", "yarn.lock"}

// doctorCopySetupWarning warns once when the project root carries a known
// lockfile and the project file declares no copy.setup (read through
// core.CopySetup, so the environment never counts): a mutation copy then
// lacks the installed dependencies unless it is made with --link. Outside a
// Git project there is nothing to copy and mutation-copy refuses the
// directory outright, so the warning stays silent there.
func doctorCopySetupWarning(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if core.CopySetup(ctx) != "" {
		return
	}
	root, ok := copySetupGitRoot(env, cwd)
	if !ok {
		return
	}
	for _, name := range copySetupLockfiles {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil || info.IsDir() {
			continue
		}
		s.Warning(fmt.Sprintf("mutation copies of this project will lack its installed dependencies (found %s); set copy.setup in .agents/soho.conf (for example the install command) or use mutation-copy --link", name))
		return
	}
}

// copySetupGitRoot resolves the Git top level of cwd with a status-checked
// `git rev-parse --show-toplevel`: unlike platform.ProjectRoot it does not
// fall back to cwd outside a repository, so a failure (or a missing git)
// reports no project. The returned root is the cleaned native path.
func copySetupGitRoot(env platform.Env, cwd string) (string, bool) {
	// SOH-879: the scrubbed environment (gitenv.Scrub) — an inherited GIT_DIR,
	// GIT_WORK_TREE, GIT_CONFIG_PARAMETERS or GIT_CEILING_DIRECTORIES would
	// resolve the top level to the caller's repository, and the lockfile check
	// would then look in the wrong tree.
	result := platform.RunCli("git", []string{"-C", cwd, "rev-parse", "--show-toplevel"}, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: cwd, TimeoutMs: doctorGitTimeoutMs})
	if result.NotFound || result.Status == nil || *result.Status != 0 {
		return "", false
	}
	value := strings.TrimSpace(result.Stdout)
	if value == "" {
		return "", false
	}
	return filepath.Clean(filepath.FromSlash(value)), true
}
