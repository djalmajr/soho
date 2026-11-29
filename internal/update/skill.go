package update

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	skillassets "github.com/djalmajr/soho/skills"
)

// ReleaseBuildPattern is the released shape the home skill refresh may
// write from (vMAJOR.MINOR.PATCH[-rc.N]).
var releaseBuildPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$`)

// ReleaseVersion reports whether version names a release build that the
// home skill refresh may write from. A dev build never refreshes.
func ReleaseVersion(version string) bool {
	return releaseBuildPattern.MatchString(version)
}

// RefreshStateMissing is the outcome when the home skill directory does not
// exist (a fresh setup creates it).
const (
	RefreshStateMissing   = "missing"
	RefreshStateVerified  = "verified"
	RefreshStateRefreshed = "refreshed"
	RefreshStateRefused   = "refused"
	RefreshStateSkipped   = "skipped"
)

// HomeSkillRefresh describes the outcome of one home skill refresh.
type HomeSkillRefresh struct {
	// State is one of RefreshStateMissing, RefreshStateVerified,
	// RefreshStateRefreshed, RefreshStateRefused or RefreshStateSkipped.
	State string
	// Dir is the resolved home skill directory.
	Dir string
	// Reason is the refusal detail when State is RefreshStateRefused, and
	// the skip reason when State is RefreshStateSkipped.
	Reason string
	// Files is the number of embedded files rewritten (0 when none).
	Files int
}

// HomeSkillDir resolves the home skill directory <home>/.agents/skills/soho
// through the platform home helpers (HOME, USERPROFILE on Windows). It dies
// with the same message as the existing advice when the home cannot be
// resolved.
func HomeSkillDir(env platform.Env) string {
	home := platform.HomeDir(platform.Current(), env)
	return filepath.Join(home, ".agents", "skills", "soho")
}

// NpxAdviceLine is the exact npx command line the plan, the apply output
// and the skill step name when a home skill is missing: printed, never run.
func NpxAdviceLine(tag string) string {
	return fmt.Sprintf("update the home skill to this release: npx -y skills add %q --global --skill soho -y", "djalmajr/soho#"+tag)
}

// RefreshHomeSkill writes the embedded bundle into the home skill directory
// that already exists (installed by the user). A dir that is a symlink or a
// non-directory is refused, never followed; files that are not in the
// bundle are preserved; bundled files that differ are rewritten in place;
// the result is re-verified with MatchesEmbedded before anything is
// reported as refreshed. A dev build never writes: it reports skipped before any state is decided.
func RefreshHomeSkill(env platform.Env, version string) HomeSkillRefresh {
	dir := HomeSkillDir(env)
	res := HomeSkillRefresh{Dir: dir}
	if !ReleaseVersion(version) {
		res.State = RefreshStateSkipped
		res.Reason = "dev build — the home skill refresh is release-only; the bundle is not written"
		return res
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			res.State = RefreshStateMissing
			return res
		}
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	if info.Mode()&os.ModeSymlink != 0 {
		res.State = RefreshStateRefused
		res.Reason = "the home skill directory is a symlink; refusing to write through it"
		return res
	}
	if !info.IsDir() {
		res.State = RefreshStateRefused
		res.Reason = "the home skill path is not a directory"
		return res
	}
	if err := checkHomeAncestors(platform.HomeDir(platform.Current(), env), dir); err != nil {
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	same, err := skillassets.MatchesEmbedded(dir)
	if err != nil {
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	if same {
		res.State = RefreshStateVerified
		return res
	}
	bundle, cleanup, err := verifiedBundle()
	if err != nil {
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	defer cleanup()
	count, err := writeBundle(dir, bundle)
	if err != nil {
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	same, err = skillassets.MatchesEmbedded(dir)
	if err != nil {
		res.State = RefreshStateRefused
		res.Reason = err.Error()
		return res
	}
	if !same {
		res.State = RefreshStateRefused
		res.Reason = "the written home skill did not verify against the embedded bundle"
		return res
	}
	res.State = RefreshStateRefreshed
	res.Files = count
	return res
}

// verifiedBundle materializes the embedded bundle into a fresh temp cache
// and returns the verified root. The caller removes the cache.
func verifiedBundle() (string, func(), error) {
	cache, err := os.MkdirTemp("", "soho-skill-refresh-*")
	if err != nil {
		return "", nil, err
	}
	bundle, err := skillassets.Materialize(cache)
	if err != nil {
		os.RemoveAll(cache)
		return "", nil, err
	}
	return bundle, func() { os.RemoveAll(cache) }, nil
}

// checkHomeAncestors refuses a symlink or a non-directory between the home
// directory and the skill directory: a link anywhere in the way is never
// followed.
func checkHomeAncestors(home, dir string) error {
	rel, err := filepath.Rel(home, dir)
	if err != nil {
		return err
	}
	if rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("the home skill path is outside the home directory")
	}
	cur := home
	for _, component := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, component)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("missing home skill parent: %s", cur)
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinked home skill parent: %s", cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("not a directory: %s", cur)
		}
	}
	return nil
}

// writeBundle copies every verified embedded file into dir, never touching
// unknown files, and never writing through a symlink. Parent directories
// under the skill dir are created as needed.
func writeBundle(dir, bundle string) (int, error) {
	count := 0
	err := filepath.WalkDir(bundle, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(bundle, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, rel)
		if err := ensureParent(dir, dst); err != nil {
			return err
		}
		info, err := os.Lstat(dst)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if exists {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to overwrite a symlink: %s", dst)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("refusing to overwrite a non-regular file: %s", dst)
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if exists {
			mode = info.Mode().Perm()
		}
		if err := writeFileAtomic(dst, data, mode); err != nil {
			return err
		}
		count++
		return nil
	})
	return count, err
}

// ensureParent creates the parent of dst inside root, never following a link.
func ensureParent(root, dst string) error {
	parent := filepath.Dir(dst)
	if parent == root {
		return nil
	}
	rel, err := filepath.Rel(root, parent)
	if err != nil {
		return err
	}
	if strings.HasPrefix(rel, "..") {
		return fmt.Errorf("home skill path escapes its directory: %s", dst)
	}
	cur := root
	for _, component := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, component)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				if err := os.Mkdir(cur, 0o755); err != nil {
					return err
				}
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through a symlink: %s", cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("not a directory: %s", cur)
		}
	}
	return nil
}

// writeFileAtomic writes data to dst through a temp file in the same
// directory, then renames it over dst.
func writeFileAtomic(dst string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".soho-skill-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	failed := true
	defer func() {
		tmp.Close()
		if failed {
			os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	failed = false
	return nil
}
