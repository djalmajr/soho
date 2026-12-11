package doctor

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// copySetupLockfiles are the dependency lockfiles whose presence makes a
// mutation copy useless without its installed dependencies (SOH-603 D10),
// in the order the warning names the first one found.
var copySetupLockfiles = []string{"bun.lock", "bun.lockb", "package-lock.json", "pnpm-lock.yaml", "yarn.lock"}

// doctorCopySetupWarning warns once when the project root carries a known
// lockfile and the project file declares no copy.setup (read through
// core.CopySetup, so the environment never counts): a mutation copy then
// lacks the installed dependencies unless it is made with --link.
func doctorCopySetupWarning(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if core.CopySetup(ctx) != "" {
		return
	}
	root := platform.ProjectRoot(env, cwd)
	if root == "" {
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
