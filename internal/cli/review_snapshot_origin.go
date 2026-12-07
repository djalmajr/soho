package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// snapshotOriginMarker is the private per-instance marker written in a source
// worktree's own administrative Git directory. Its name carries the format
// version: a different layout gets a new name instead of reinterpreting an old
// value. The value is random, so a worktree recreated at the same path, commit
// and Git admin spelling is a different instance.
const snapshotOriginMarker = "soho-review-origin-v1"

// snapshotOriginLimit bounds the marker read: the written value plus newline.
const snapshotOriginLimit = 128

// snapshotOriginValue is the only accepted marker shape: 32 random bytes as
// lowercase hex.
var snapshotOriginValue = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Test interleaving point immediately before an exclusive marker create.
var snapshotOriginBeforeCreate func()

// Test interleaving point immediately before the post-freeze identity recheck.
var snapshotOriginBeforeRecheck func()

// snapshotOriginDir validates that source is the top-level worktree of the
// repository at main and returns that worktree's own administrative Git
// directory, the only place its marker is read or written. A linked worktree
// must own a direct entry under the canonical common directory's worktrees/
// area whose gitdir backlink names this source's own .git file; the primary
// worktree may use the common directory itself only when the worktree listing
// proves it is the repository's primary root. No caller supplies this path
// from a report or from capture provenance.
func snapshotOriginDir(env platform.Env, main, source string) (string, bool) {
	windows := runtime.GOOS == "windows"
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", false
	}
	// The source must be the top-level worktree, not a subdirectory or a
	// nested repository whose Git directory belongs to something else.
	top, err := snapshotGit(env, resolved, "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return "", false
	}
	topResolved, err := filepath.EvalSymlinks(strings.TrimSpace(top))
	if err != nil || !snapshotPathsEqual(topResolved, resolved, windows) {
		return "", false
	}
	mainCommon, ok := snapshotCommonDir(env, main)
	if !ok {
		return "", false
	}
	sourceCommon, ok := snapshotCommonDir(env, resolved)
	if !ok || !snapshotPathsEqual(mainCommon, sourceCommon, windows) {
		return "", false
	}
	out, err := snapshotGit(env, resolved, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", false
	}
	gitDir, err := filepath.EvalSymlinks(strings.TrimSpace(out))
	if err != nil || !filepath.IsAbs(gitDir) {
		return "", false
	}
	listing, err := snapshotGit(env, main, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", false
	}
	listed, primary := false, ""
	for _, record := range strings.Split(listing, "\x00\x00") {
		fields := strings.Split(record, "\x00")
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "worktree ") {
			continue
		}
		path := strings.TrimPrefix(fields[0], "worktree ")
		if primary == "" {
			primary = path
		}
		listed = listed || sameAuthorWorktree(path, resolved)
	}
	if !listed {
		return "", false
	}
	if snapshotPathsEqual(gitDir, sourceCommon, windows) {
		// The primary worktree's admin directory is the common one. It is
		// usable only when it is this repository's actual primary root.
		if !sameAuthorWorktree(primary, resolved) {
			return "", false
		}
	} else if !snapshotPathsEqual(filepath.Dir(gitDir), filepath.Join(sourceCommon, "worktrees"), windows) || filepath.Base(gitDir) == "" {
		return "", false
	} else if !snapshotOriginBacklink(gitDir, resolved, windows) {
		// A registered admin entry that does not name this source back is
		// another instance's: no marker may be read or written there.
		return "", false
	}
	dirInfo, err := os.Lstat(gitDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	return gitDir, true
}

// snapshotOriginGitdirLimit bounds the administrative backlink record: one
// filesystem path and its newline, within the longest path Windows accepts.
const snapshotOriginGitdirLimit = 32 << 10

// snapshotOriginBacklink proves that admin is source's own administrative Git
// directory and not merely a registered entry of the same repository: its
// gitdir record must be a bounded, regular, non-linked file naming the
// source's own regular .git file. Git writes that record absolute, or relative
// to the admin directory when worktree.useRelativePaths is on, so both forms
// are resolved; spaces are part of the path and only the final newline is
// removed. The record is resolved by the filesystem, never lexically, and must
// land exactly on the canonical .git file, so an alias that reaches another
// worktree or an identity that cannot be proven rejects the directory. A
// missing, malformed, oversized or linked record rejects it too. No marker is
// read or written here.
func snapshotOriginBacklink(admin, source string, windows bool) bool {
	dotGit := filepath.Join(source, ".git")
	if info, err := os.Lstat(dotGit); err != nil || !info.Mode().IsRegular() {
		// A linked worktree's .git is a regular file; a link or a directory
		// is not an identity this check can follow.
		return false
	}
	root, err := openSnapshotRoot(admin)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat("gitdir")
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := root.OpenFile("gitdir", platform.ReadOnlyNonBlocking, 0)
	if err != nil {
		return false
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		file.Close()
		return false
	}
	body, readErr := io.ReadAll(io.LimitReader(file, snapshotOriginGitdirLimit+1))
	closeErr := file.Close()
	current, err := root.Lstat("gitdir")
	if readErr != nil || closeErr != nil || err != nil || !os.SameFile(opened, current) {
		return false
	}
	if len(body) > snapshotOriginGitdirLimit {
		return false
	}
	record, found := strings.CutSuffix(string(body), "\n")
	if !found || record == "" || strings.ContainsAny(record, "\x00\r\n") {
		return false
	}
	if filepath.VolumeName(record) != "" && !filepath.IsAbs(record) {
		// A drive-relative spelling has no single meaning.
		return false
	}
	if !filepath.IsAbs(record) {
		record = admin + string(filepath.Separator) + record
	}
	resolved, err := filepath.EvalSymlinks(record)
	if err != nil {
		return false
	}
	return snapshotPathsEqual(resolved, dotGit, windows)
}

// snapshotOriginParse accepts exactly the written marker: 64 lowercase hex
// characters and a newline.
func snapshotOriginParse(body []byte) (string, bool) {
	if len(body) > snapshotOriginLimit {
		return "", false
	}
	value, found := strings.CutSuffix(string(body), "\n")
	if !found || !snapshotOriginValue.MatchString(value) {
		return "", false
	}
	return value, true
}

// snapshotOriginRead reads the marker through a confined root of the verified
// admin directory. A link, a non-regular entry, an oversized or malformed value
// is unavailable: no marker is ever followed or reinterpreted.
func snapshotOriginRead(dir string) (string, bool) {
	root, err := openSnapshotRoot(dir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	info, err := root.Lstat(snapshotOriginMarker)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	file, err := root.OpenFile(snapshotOriginMarker, platform.ReadOnlyNonBlocking, 0)
	if err != nil {
		return "", false
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		file.Close()
		return "", false
	}
	body, readErr := io.ReadAll(io.LimitReader(file, snapshotOriginLimit+1))
	closeErr := file.Close()
	current, err := root.Lstat(snapshotOriginMarker)
	if readErr != nil || closeErr != nil || err != nil || !os.SameFile(opened, current) {
		return "", false
	}
	return snapshotOriginParse(body)
}

// snapshotOriginEnsure creates the marker once per worktree instance or
// reuses the valid value an earlier capture wrote. It never replaces a value:
// a malformed, linked or unreadable marker, a failure to create, or a race it
// cannot resolve leaves the capture without an origin, and the snapshot stays
// usable without authorship.
func snapshotOriginEnsure(dir string) (string, bool) {
	for attempt := 0; attempt < 3; attempt++ {
		if value, ok := snapshotOriginRead(dir); ok {
			return value, true
		}
		root, err := openSnapshotRoot(dir)
		if err != nil {
			return "", false
		}
		if _, err := root.Lstat(snapshotOriginMarker); err == nil {
			// Present but not a valid marker: never overwrite it.
			root.Close()
			return "", false
		} else if !os.IsNotExist(err) {
			root.Close()
			return "", false
		}
		if snapshotOriginBeforeCreate != nil {
			snapshotOriginBeforeCreate()
		}
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			root.Close()
			return "", false
		}
		value := hex.EncodeToString(raw[:])
		file, err := root.OpenFile(snapshotOriginMarker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			root.Close()
			if errors.Is(err, os.ErrExist) {
				// A concurrent capture won the create: reuse only its valid
				// value, never replace it.
				continue
			}
			return "", false
		}
		_, writeErr := file.WriteString(value + "\n")
		closeErr := file.Close()
		root.Close()
		if writeErr != nil || closeErr != nil {
			// The partially written marker is left as it is: it fails closed
			// rather than being replaced under a concurrent reader.
			return "", false
		}
		if got, ok := snapshotOriginRead(dir); ok && got == value {
			return value, true
		}
		return "", false
	}
	return "", false
}

// snapshotOriginMatches reads the verified source worktree's marker and
// compares it with the identity a capture recorded. It is read-only.
func snapshotOriginMatches(env platform.Env, main, source, recorded string) bool {
	if recorded == "" || !snapshotOriginValue.MatchString(recorded) {
		return false
	}
	dir, ok := snapshotOriginDir(env, main, source)
	if !ok {
		return false
	}
	value, ok := snapshotOriginRead(dir)
	return ok && value == recorded
}
