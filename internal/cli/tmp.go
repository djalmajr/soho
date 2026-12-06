package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// resourceDirNamePattern is the name rule of the task temporary directories
// (SOH-581, decision 1) and of the soho worktrees (decision 2): a lowercase
// letter or digit first, then up to 63 more lowercase letters, digits, dots,
// underscores or hyphens, at most 64 characters. The rule refuses an empty
// name, an uppercase name, "..", any "/" or separator, and every traversal
// spelling, so nothing is ever created outside <root>/.tmp/ and
// <root>/.worktrees/.
var resourceDirNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

const tmpUsage = "usage: soho tmp <task>\n<task> matches ^[a-z0-9][a-z0-9._-]{0,63}$ (a lowercase letter or digit first, then lowercase letters, digits, dots, underscores or hyphens; at most 64 characters)"

// cmdTmp creates <project root>/.tmp/<task>/ (mode 0700), prints its
// absolute path on stdout and registers the line in tmp.tsv (SOH-581,
// decision 1). Calling it again with the same task prints the same path and
// the upsert does not duplicate the line. A task outside the name rule exits
// 2 with the rule in the message and creates nothing; a destination that
// exists and is not a directory (a file or a link) refuses with exit 2.
func cmdTmp(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if len(argv) != 1 || !resourceDirNamePattern.MatchString(argv[0]) {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", tmpUsage)
		return 2
	}
	task := argv[0]
	root := platform.ProjectRoot(env, cwd)
	dir := filepath.Join(root, ".tmp", task)
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: tmp: refusing '%s': %s exists and is not a directory (nothing created)\n", task, dir)
			return 2
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		core.DieFriction(fmt.Sprintf("tmp: cannot inspect %s (%v)", dir, err), 4, frictionLogPath, "tmp")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		core.DieFriction(fmt.Sprintf("tmp: could not create %s (%v)", dir, err), 4, frictionLogPath, "tmp")
	}
	_, _ = fmt.Fprintln(platform.Stdout, dir+string(filepath.Separator))
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	pane, lookupFailed := registrantPane(env)
	owner, pane := registrantFromEnv(sd, env, pane, lookupFailed)
	row := core.TmpRow{Path: dir, Owner: owner, Pane: pane, Created: core.FrictionISO(platform.Now())}
	warnings, err := core.UpsertTmp(sd, root, row)
	for _, warning := range warnings {
		core.Warn(warning, frictionLogPath, "tmp")
	}
	if err != nil {
		var locked *core.RegistryLockedError
		if errors.As(err, &locked) {
			core.DieFriction(err.Error(), 4, frictionLogPath, "tmp")
		}
		core.DieFriction(fmt.Sprintf("tmp: created %s but could not register it (%v)", dir, err), 4, frictionLogPath, "tmp")
	}
	return 0
}
