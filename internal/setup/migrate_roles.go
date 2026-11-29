package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// A rooted native link is the atomic no-replace boundary. Tests interleave a
// destination writer at this operation while retaining its real semantics.
var linkProjectRole = (*os.Root).Link

// migrateProjectRoles moves entries only through a project-rooted handle,
// so a raced or pre-existing symlink cannot redirect a move outside the project.
// Like migrateNames, every line it reports carries its structured action,
// so the read-only FormerNamePlan sees the roles directory too.
func migrateProjectRoles(project string, env platform.Env, dry bool) []migrateStep {
	old, next := filepath.Join(".agents", "herdr-roles"), filepath.Join(".agents", "soho-roles")
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil
	}
	defer root.Close()
	info, err := root.Lstat(old)
	if os.IsNotExist(err) {
		// A previous command may have moved the last role but failed the
		// exclude write. On a real run, retry only that idempotent step when
		// the migrated directory is a valid roles directory. Plans and
		// projects with neither directory stay passive.
		if dry {
			return nil
		}
		if dest, statErr := root.Lstat(next); statErr == nil && dest.IsDir() {
			var steps []migrateStep
			for _, line := range migrateRolesExclude(project, env, dry) {
				steps = append(steps, migrateStep{line: line})
			}
			return steps
		}
		return nil
	}
	kept := func(path string, cause any) migrateStep {
		full := filepath.Join(project, path)
		return migrateStep{
			line:   fmt.Sprintf("migrate: kept %s: %v", full, cause),
			action: &FormerNameAction{Kind: FormerNameKeep, Path: full, Reason: fmt.Sprint(cause)},
		}
	}
	if err != nil {
		return []migrateStep{kept(old, err)}
	}
	if !info.IsDir() {
		return []migrateStep{kept(old, "not a real directory; symlinks are not followed")}
	}
	verb := "moved"
	if dry {
		verb = "would move"
	}
	movedEntry := func(src, dst string) migrateStep {
		srcFull, dstFull := filepath.Join(project, src), filepath.Join(project, dst)
		return migrateStep{
			line:   fmt.Sprintf("migrate: %s %s to %s", verb, srcFull, dstFull),
			action: &FormerNameAction{Kind: FormerNameMove, Path: srcFull, To: dstFull},
		}
	}
	dest, err := root.Lstat(next)
	if os.IsNotExist(err) {
		if !dry {
			if err := root.Mkdir(next, 0o700); err != nil && !os.IsExist(err) {
				return []migrateStep{kept(old, err)}
			}
			dest, err = root.Lstat(next)
		} else {
			err = nil
		}
	}
	if err != nil {
		return []migrateStep{kept(old, err)}
	}
	if dest != nil && !dest.IsDir() {
		return []migrateStep{kept(old, "destination is not a real directory; symlinks are not followed")}
	}
	dir, err := root.Open(old)
	if err != nil {
		return []migrateStep{kept(old, err)}
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return []migrateStep{kept(old, err)}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	steps := []migrateStep{}
	remaining := 0
	moved := false
	for _, entry := range entries {
		src, dst := filepath.Join(old, entry.Name()), filepath.Join(next, entry.Name())
		info, err := root.Lstat(src)
		if err != nil || !info.Mode().IsRegular() {
			remaining++
			steps = append(steps, kept(src, "not a regular file; move by hand"))
			continue
		}
		if dry {
			if _, err := root.Lstat(dst); !os.IsNotExist(err) {
				remaining++
				steps = append(steps, kept(src, fmt.Sprintf("%s already exists; merge by hand", filepath.Join(project, dst))))
				continue
			}
		} else {
			if err := linkProjectRole(root, src, dst); err != nil {
				remaining++
				cause := any(fmt.Sprintf("atomic no-replace move unavailable or destination conflicted (%v); move by hand", err))
				if os.IsExist(err) {
					cause = fmt.Sprintf("%s already exists; merge by hand", filepath.Join(project, dst))
				}
				steps = append(steps, kept(src, cause))
				continue
			}
			if err := root.Remove(src); err != nil {
				remaining++
				steps = append(steps, kept(src, fmt.Sprintf("destination linked, source retained (%v)", err)))
				continue
			}
			moved = true
		}
		steps = append(steps, movedEntry(src, dst))
	}
	if remaining == 0 {
		oldFull := filepath.Join(project, old)
		if dry {
			steps = append(steps, migrateStep{
				line:   "migrate: would remove the empty " + oldFull,
				action: &FormerNameAction{Kind: FormerNameRemove, Path: oldFull},
			})
		} else if err := root.Remove(old); err != nil {
			steps = append(steps, kept(old, err))
		} else {
			steps = append(steps, migrateStep{
				line:   "migrate: removed the empty " + oldFull,
				action: &FormerNameAction{Kind: FormerNameRemove, Path: oldFull},
			})
		}
	}
	// If the former directory was present, an actual move is what
	// warrants extending the exclude. A conflict-only run leaves it alone.
	if moved {
		for _, line := range migrateRolesExclude(project, env, dry) {
			steps = append(steps, migrateStep{line: line})
		}
	}
	return steps
}

const rolesSetupUsage = "usage: setup --roles [--plan|--dry-run]"

func cmdSetupRoles(args []string, env platform.Env, cwd string) {
	dry := false
	for _, arg := range args {
		switch arg {
		case "--roles":
		case "--plan", "--dry-run":
			dry = true
		default:
			platform.DieFriction(rolesSetupUsage, 2)
		}
	}
	project := platform.ProjectRoot(env, cwd)
	if skill := core.StatePathInSkill(env, project); skill != "" {
		platform.DieFriction(core.StateInSkillMessage("setup", project, skill), 2)
	}
	for _, step := range migrateProjectRoles(project, env, dry) {
		fmt.Fprintln(platform.Stdout, step.line)
	}
}

// Only Git's local exclude is extended; tracked ignore/instruction files are
// never candidates. Git resolves a linked worktree to its common exclude.
func migrateRolesExclude(project string, env platform.Env, dry bool) []string {
	if excludePath(project, env) == "" {
		return nil
	}
	var result []string
	if reason := lockedCommonExclude(project, env, "setup", dry, func(file string) string {
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			return ""
		}
		if err != nil || !info.Mode().IsRegular() {
			result = []string{fmt.Sprintf("migrate: kept %s: not a readable regular exclude file", file)}
			return ""
		}
		data, err := os.ReadFile(file)
		if err != nil {
			result = []string{fmt.Sprintf("migrate: kept %s: %v", file, err)}
			return ""
		}
		updated, rule := rolesExcludeResult(string(data))
		if rule == "" {
			return ""
		}
		if dry {
			result = []string{fmt.Sprintf("migrate: would add %s to %s", rule, file)}
			return ""
		}
		if err := writeSharedExclude(file, string(data), updated, false); err != nil {
			result = []string{fmt.Sprintf("migrate: kept %s: %v", file, err)}
			return ""
		}
		result = []string{fmt.Sprintf("migrate: added %s to %s", rule, file)}
		return ""
	}); reason != "" {
		return []string{"migrate: kept the exclude: " + reason}
	}
	return result
}

func rolesExcludeResult(text string) (string, string) {
	rule := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		plain := strings.TrimSuffix(strings.TrimPrefix(line, "/"), "/")
		if plain == ".agents/soho-roles" {
			return text, ""
		}
		if rule == "" && plain == ".agents/herdr-roles" {
			rule = strings.Replace(line, "herdr-roles", "soho-roles", 1)
		}
	}
	if rule == "" {
		return text, ""
	}
	ending := "\n"
	if strings.Contains(text, "\r\n") {
		ending = "\r\n"
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += ending
	}
	return text + rule + ending, rule
}
