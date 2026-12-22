package setup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// formerUserConfigDirs and formerProjectConfigNames list the names the
// herdr-soho and herdr-agents generations wrote, in the order the
// migration visits them.
var (
	formerUserConfigDirs   = []string{"herdr-soho", "herdr-agents"}
	formerProjectConfNames = []string{"herdr-soho.conf", "herdr-agents.conf"}
)

// Kinds of a FormerNameAction: what the migration does with one
// former-name artifact — move it to the soho name, remove the emptied
// former directory, or keep it in place with a reason.
const (
	FormerNameMove   = "move"
	FormerNameRemove = "remove"
	FormerNameKeep   = "keep"
)

// FormerNameAction is one planned step of the former-name migration: a
// move (the artifact goes to its soho name, named by To), a remove (the
// emptied former directory goes away), or a keep (setup leaves the
// artifact and states why in Reason). Path names the former artifact.
// The actions are the migration's own decision — the refusal and warning
// of update --project act on them and never re-derive it.
type FormerNameAction struct {
	// Kind is FormerNameMove, FormerNameRemove or FormerNameKeep.
	Kind string
	// Path is the former-name artifact the action acts on.
	Path string
	// To is the soho destination of a move (empty otherwise).
	To string
	// Reason is setup's own keep reason (empty unless Kind is keep).
	Reason string
}

// migrateStep is one step of the name migration: the exact line setup
// prints, plus the structured action the read-only FormerNamePlan
// reports (nil for the ignore-rule and exclude lines, which carry no
// former-name artifact of their own).
type migrateStep struct {
	line   string
	action *FormerNameAction
}

// plainStep renders a migration line with no former-name action.
func plainStep(format string, args ...any) migrateStep {
	return migrateStep{line: fmt.Sprintf(format, args...)}
}

// moveStep renders a move of path to to. The action is recorded for the
// real and the dry run alike: the dry run is the migration's decision
// without the writes, and the detector reads that decision.
func moveStep(dry bool, path, to string) migrateStep {
	verb := "moved"
	if dry {
		verb = "would move"
	}
	act := FormerNameAction{Kind: FormerNameMove, Path: path, To: to}
	return migrateStep{line: fmt.Sprintf("migrate: %s %s to %s", verb, path, to), action: &act}
}

// removeStep renders the removal of an emptied former directory.
func removeStep(dry bool, path string) migrateStep {
	act := FormerNameAction{Kind: FormerNameRemove, Path: path}
	if dry {
		return migrateStep{line: "migrate: would remove the empty " + path, action: &act}
	}
	return migrateStep{line: "migrate: removed the empty " + path, action: &act}
}

// keepStep renders the migration's decision to leave an artifact in
// place, with the one reason the line prints and the plan reports.
func keepStep(path, reason string) migrateStep {
	act := FormerNameAction{Kind: FormerNameKeep, Path: path, Reason: reason}
	return migrateStep{line: fmt.Sprintf("migrate: kept %s: %s", path, reason), action: &act}
}

// linesOf maps the steps to the lines setup prints.
func linesOf(steps []migrateStep) []string {
	lines := make([]string, 0, len(steps))
	for _, step := range steps {
		lines = append(lines, step.line)
	}
	return lines
}

// FormerNamePlan returns the migration's own decision for this project
// and user configuration: one action per former-name artifact, computed
// in dry mode — the same decision `soho setup` prints, with no writes.
// A move or a remove names what `soho setup` would change; a keep names
// an artifact setup deliberately leaves, with setup's own reason. It is
// the single source behind the update --project refusal: the refusal acts
// only on moves and removals, and the warning repeats the keep reasons
// verbatim. The printed text is never parsed: both sides read this list.
func FormerNamePlan(env platform.Env, cwd string) []FormerNameAction {
	ctx, _ := core.LoadLocalConfigReadOnly(env, cwd)
	var out []FormerNameAction
	for _, step := range migrateNameSteps(&ctx, env, cwd, true) {
		if step.action != nil {
			out = append(out, *step.action)
		}
	}
	return out
}

// migrateNames moves what the herdr-soho and herdr-agents generations
// wrote to the soho names. It returns one line per step; with dry it
// only reports what it would do.
func migrateNames(ctx *core.Config, env platform.Env, cwd string, dry bool) []string {
	return linesOf(migrateNameSteps(ctx, env, cwd, dry))
}

// migrateNameSteps is the migration itself: every line it reports carries
// its structured action, so the real run, the dry run and the read-only
// FormerNamePlan all act on the same decision.
func migrateNameSteps(ctx *core.Config, env platform.Env, cwd string, dry bool) []migrateStep {
	steps := []migrateStep{}
	moved := false

	// User config: each entry of a former config dir goes to the soho
	// config dir; an entry that already exists there is kept for a manual
	// merge, and a former dir left empty is removed. In dry the moves do
	// not happen, so a destination projected earlier in this same run
	// still counts as existing: dry and the real run show the same
	// conflicts.
	novo := filepath.Dir(platform.UserConfigPath(platform.Current(), env))
	projected := map[string]bool{}
	for _, base := range formerUserConfigDirs {
		antigo := filepath.Join(filepath.Dir(novo), base)
		entries, err := os.ReadDir(antigo)
		if err != nil {
			continue
		}
		kept := 0
		for _, entry := range entries {
			src := filepath.Join(antigo, entry.Name())
			dst := filepath.Join(novo, entry.Name())
			_, lerr := os.Lstat(dst)
			if (lerr == nil || !os.IsNotExist(lerr)) || (dry && projected[dst]) {
				kept++
				steps = append(steps, keepStep(src, fmt.Sprintf("%s already exists; merge by hand", dst)))
				continue
			}
			if dry {
				projected[dst] = true
				steps = append(steps, moveStep(true, src, dst))
				continue
			}
			if err := os.MkdirAll(novo, 0o700); err != nil {
				kept++
				steps = append(steps, keepStep(src, err.Error()))
				continue
			}
			if err := os.Rename(src, dst); err != nil {
				kept++
				steps = append(steps, keepStep(src, err.Error()))
				continue
			}
			moved = true
			steps = append(steps, moveStep(false, src, dst))
		}
		if kept == 0 {
			if dry {
				steps = append(steps, removeStep(true, antigo))
				continue
			}
			if err := os.Remove(antigo); err == nil {
				steps = append(steps, removeStep(false, antigo))
			} else {
				steps = append(steps, keepStep(antigo, err.Error()))
			}
		}
	}

	// Project config: each former .agents config moves to the one resolved
	// project config path (ProjectConfigPath): in a linked worktree the main
	// checkout's file, where reads look; outside one, the checkout's own.
	// The former names are read from the checkout being migrated, and the
	// roles move stays on that checkout: roles are checkout-local artifacts.
	root := platform.ProjectRoot(env, cwd)
	steps = append(steps, migrateProjectRoles(root, env, dry)...)
	novoProject := core.ProjectConfigPath(env, cwd)
	for _, base := range formerProjectConfNames {
		antigo := filepath.Join(root, ".agents", base)
		info, err := os.Stat(antigo)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		_, lerr := os.Lstat(novoProject)
		if (lerr != nil && os.IsNotExist(lerr)) && !(dry && projected[novoProject]) {
			if !dry {
				// The destination can sit in another root (a linked worktree
				// migrates into the main checkout's file), so its directory
				// may not exist yet; the setup config writers create it the
				// same way.
				if err := os.MkdirAll(filepath.Dir(novoProject), 0o755); err != nil {
					steps = append(steps, keepStep(antigo, err.Error()))
					continue
				}
				if err := os.Rename(antigo, novoProject); err != nil {
					steps = append(steps, keepStep(antigo, err.Error()))
					continue
				}
				moved = true
			} else {
				projected[novoProject] = true
			}
			steps = append(steps, moveStep(dry, antigo, novoProject))
		} else {
			steps = append(steps, keepStep(antigo, fmt.Sprintf("%s already exists; merge by hand", novoProject)))
		}
	}

	// Ignore rule: once the new project config is in place (or projected
	// in dry), the rule that ignored a former config extends itself with
	// the soho name in the same file, so the migrated file is not left
	// untracked. The rule is checked and added at the root that holds the
	// migrated file (ProjectConfigRoot): in a linked worktree that is the
	// main checkout, where the config lands.
	if lstatExists(novoProject) || projected[novoProject] {
		for _, line := range migrateIgnoreRule(core.ProjectConfigRoot(env, cwd), env, dry) {
			steps = append(steps, migrateStep{line: line})
		}
	}

	// Reload after the config steps so the rest of the command reads the
	// migrated files; a dry run moved nothing, so it never reloads.
	if moved && !dry {
		*ctx = core.LoadConfig(env, cwd)
	}

	// State: the former state dir moves to the soho one only when the state
	// root is the default, the soho dir is absent, and no worker is still
	// listed in a roster. A state dir pinned by the environment or the
	// configuration keeps the former dir even when the pin resolves to the
	// default path.
	stateRoot := platform.StateProjectRoot(env, cwd)
	antigoState := filepath.Join(stateRoot, ".herdr-soho")
	novoState := filepath.Join(stateRoot, ".soho")
	if info, err := os.Stat(antigoState); err == nil && info.IsDir() {
		efetivo := core.StateRootPath(ctx, env, cwd)
		switch {
		case core.StateDirExplicitlyPinned(ctx, env) || efetivo != novoState:
			steps = append(steps, keepStep(antigoState, fmt.Sprintf("the state dir is set to %s", efetivo)))
		case lstatExists(novoState) && !emptyDir(novoState):
			steps = append(steps, keepStep(antigoState, fmt.Sprintf("%s already exists; remove %s once its reports are no longer needed", novoState, antigoState)))
		default:
			hasWorkers, inspectErr := formerRosterInspection(antigoState)
			if inspectErr != nil {
				steps = append(steps, keepStep(antigoState, fmt.Sprintf("could not read its roster (%s); release the workers and run 'soho setup' again", shortRosterError(inspectErr))))
				break
			}
			if hasWorkers {
				steps = append(steps, keepStep(antigoState, "workers are still in its roster; release them with 'soho release <name> --close' and run 'soho setup' again"))
				break
			}
			if !dry {
				if lstatExists(novoState) {
					// An empty soho state dir (for example one the doctor
					// created before the setup) counts as absent: remove it
					// so the rename can land there.
					if err := os.Remove(novoState); err != nil {
						steps = append(steps, keepStep(antigoState, err.Error()))
						break
					}
				}
				if err := os.Rename(antigoState, novoState); err != nil {
					steps = append(steps, keepStep(antigoState, err.Error()))
					break
				}
				// Reload after the move so the rest of the command sees the
				// state in its new place, including the moved session files.
				*ctx = core.LoadConfig(env, cwd)
			}
			steps = append(steps, moveStep(dry, antigoState, novoState))
		}
	}
	return steps
}

func lstatExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// emptyDir reports whether path is a real directory with no entries: the
// Lstat must say directory and not a symlink, and the ReadDir must come
// back clean and empty. Only that case counts as absent for the state
// step.
func emptyDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

// formerRosterInspection inspects the agents.tsv of every workspace under
// the former state dir. It reports whether a worker is listed (a non-empty
// line that does not start with '#') and whether the roster could not be
// inspected at all: a missing agents.tsv counts as empty, but a state dir
// whose entries cannot be listed, or a roster that exists and cannot be
// read, is an inspection failure.
func formerRosterInspection(stateDir string) (bool, error) {
	sub, err := os.ReadDir(stateDir)
	if err != nil {
		return false, err
	}
	for _, entry := range sub {
		data, err := os.ReadFile(filepath.Join(stateDir, entry.Name(), "agents.tsv"))
		if err != nil {
			// A missing agents.tsv (including one behind a non-directory
			// entry) counts as an empty roster; anything else is a
			// roster that exists and cannot be read.
			if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return false, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				return true, nil
			}
		}
	}
	return false, nil
}

// shortRosterError renders the roster failure without the long path: the
// underlying error of a path error, or the whole error when there is no
// path wrapper.
func shortRosterError(err error) string {
	if pe, ok := err.(*fs.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}
