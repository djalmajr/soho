package cli

import (
	"context"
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

// snapshotOrigin is one source worktree's own administrative Git directory,
// discovered from Git and opened once through openSnapshotRoot. The root
// handle is the only path used for the registration backlink and the instance
// marker: no step reopens the directory by name, so a directory replaced at
// its path mid-operation never redirects them.
//
// Handle ownership: snapshotOriginOpen returns an open origin, and the caller
// that receives it owns it and must Close it on every path after use.
type snapshotOrigin struct {
	root    *os.Root
	admin   string
	source  string
	primary bool
	windows bool
}

// Close releases the confined root. No method may use the origin afterwards.
func (o *snapshotOrigin) Close() error { return o.root.Close() }

// snapshotOriginOpen validates that source is the top-level worktree of the
// repository at main and returns its own administrative Git directory opened
// once and verified. A linked worktree must own a direct entry under the
// canonical common directory's worktrees/ area whose gitdir backlink names
// this source's own .git file; the primary worktree may use the common
// directory itself only when the worktree listing proves it is the
// repository's primary root. No caller supplies this path from a report or
// from capture provenance. It returns nil when any identity cannot be proven.
// It runs its Git probes under a background context; the contextual form is
// snapshotOriginOpenContext.
func snapshotOriginOpen(env platform.Env, main, source string) *snapshotOrigin {
	return snapshotOriginOpenContext(context.Background(), env, main, source)
}

// snapshotOriginOpenContext is snapshotOriginOpen under the caller's context:
// every Git probe of the discovery (top-level, both common directories, the
// administrative directory and the worktree listing) shares that one context
// and its deadline. A canceled or expired context admits no origin: the
// context is checked around each probe and once more after the final
// filesystem validation, and an expired discovery closes any opened root and
// returns nil, so no marker can be created from it.
func snapshotOriginOpenContext(ctx context.Context, env platform.Env, main, source string) *snapshotOrigin {
	windows := runtime.GOOS == "windows"
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return nil
	}
	// The source must be the top-level worktree, not a subdirectory or a
	// nested repository whose Git directory belongs to something else.
	top, err := snapshotGitContext(ctx, env, resolved, "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return nil
	}
	topResolved, err := filepath.EvalSymlinks(strings.TrimSpace(top))
	if err != nil || !snapshotPathsEqual(topResolved, resolved, windows) {
		return nil
	}
	mainCommon, ok := snapshotCommonDirContext(ctx, env, main)
	if !ok {
		return nil
	}
	sourceCommon, ok := snapshotCommonDirContext(ctx, env, resolved)
	if !ok || !snapshotPathsEqual(mainCommon, sourceCommon, windows) {
		return nil
	}
	out, err := snapshotGitContext(ctx, env, resolved, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return nil
	}
	gitDir, err := filepath.EvalSymlinks(strings.TrimSpace(out))
	if err != nil || !filepath.IsAbs(gitDir) {
		return nil
	}
	listing, err := snapshotGitContext(ctx, env, main, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil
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
		return nil
	}
	isPrimary := snapshotPathsEqual(gitDir, sourceCommon, windows)
	if isPrimary {
		// The primary worktree's admin directory is the common one. It is
		// usable only when it is this repository's actual primary root.
		if !sameAuthorWorktree(primary, resolved) {
			return nil
		}
	} else if !snapshotPathsEqual(filepath.Dir(gitDir), filepath.Join(sourceCommon, "worktrees"), windows) || filepath.Base(gitDir) == "" {
		return nil
	}
	// The identity is checked through the same confined root the marker
	// operations use, opened exactly once here.
	root, err := openSnapshotRoot(gitDir)
	if err != nil {
		return nil
	}
	origin := &snapshotOrigin{root: root, admin: gitDir, source: resolved, primary: isPrimary, windows: windows}
	if !origin.verify() {
		origin.Close()
		return nil
	}
	// The caller may have expired while the filesystem checks ran: the
	// handle is a late result then, discarded like one from a Git probe.
	if err := ctx.Err(); err != nil {
		origin.Close()
		return nil
	}
	return origin
}

// verify checks that Git's registration still names the opened directory
// using only filesystem checks. A held root may outlive its original path,
// but a marker from a displaced directory no longer identifies the source.
func (o *snapshotOrigin) verify() bool {
	path := o.admin
	if o.primary {
		path = filepath.Join(o.source, ".git")
	} else if !o.backlink() {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	opened, err := o.root.Stat(".")
	return err == nil && os.SameFile(info, opened)
}

// snapshotOriginGitdirLimit bounds the administrative backlink record: one
// filesystem path and its newline, within the longest path Windows accepts.
const snapshotOriginGitdirLimit = 32 << 10

// backlink proves that the origin's admin directory is source's own
// administrative Git directory and not merely a registered entry of the same
// repository: its gitdir record must be a bounded, regular, non-linked file
// naming the source's own regular .git file. Git writes that record absolute,
// or relative to the admin directory when worktree.useRelativePaths is on, so
// both forms are resolved; spaces are part of the path and only the final
// newline is removed. The record is resolved by the filesystem, never
// lexically, and must land exactly on the canonical .git file, so an alias
// that reaches another worktree or an identity that cannot be proven rejects
// the directory. A missing, malformed, oversized or linked record rejects it
// too. The record is read through the origin's confined root, never reopened by
// name. No marker is read or written here.
func (o *snapshotOrigin) backlink() bool {
	dotGit := filepath.Join(o.source, ".git")
	if info, err := os.Lstat(dotGit); err != nil || !info.Mode().IsRegular() {
		// A linked worktree's .git is a regular file; a link or a directory
		// is not an identity this check can follow.
		return false
	}
	info, err := o.root.Lstat("gitdir")
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := o.root.OpenFile("gitdir", platform.ReadOnlyNonBlocking, 0)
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
	current, err := o.root.Lstat("gitdir")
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
		record = o.admin + string(filepath.Separator) + record
	}
	resolved, err := filepath.EvalSymlinks(record)
	if err != nil {
		return false
	}
	return snapshotPathsEqual(resolved, dotGit, o.windows)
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

// read returns the instance marker only while the origin identity still
// holds: a registration or directory that changed during the read supplies no
// value. A link, a non-regular entry, an oversized or malformed value is
// unavailable: no marker is ever followed or reinterpreted.
func (o *snapshotOrigin) read() (string, bool) {
	value, ok := o.readMarker()
	if !ok || !o.verify() {
		return "", false
	}
	return value, true
}

// readMarker reads the marker through the origin's confined root, comparing
// the entry before and after the bounded read. It does not check the origin
// identity by itself.
func (o *snapshotOrigin) readMarker() (string, bool) {
	info, err := o.root.Lstat(snapshotOriginMarker)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	file, err := o.root.OpenFile(snapshotOriginMarker, platform.ReadOnlyNonBlocking, 0)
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
	current, err := o.root.Lstat(snapshotOriginMarker)
	if readErr != nil || closeErr != nil || err != nil || !os.SameFile(opened, current) {
		return "", false
	}
	return snapshotOriginParse(body)
}

// ensure creates the marker once per worktree instance or reuses the valid
// value an earlier capture wrote, all through the one confined root. It never
// replaces a value: a malformed, linked or unreadable marker, a failure to
// create, a changed registration, or a race it cannot resolve leaves the
// capture without an origin, and the snapshot stays usable without
// authorship.
func (o *snapshotOrigin) ensure() (string, bool) {
	for attempt := 0; attempt < 3; attempt++ {
		if value, ok := o.read(); ok {
			return value, true
		}
		if _, err := o.root.Lstat(snapshotOriginMarker); err == nil {
			// Present but not a valid marker: never overwrite it.
			return "", false
		} else if !os.IsNotExist(err) {
			return "", false
		}
		if snapshotOriginBeforeCreate != nil {
			snapshotOriginBeforeCreate()
		}
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", false
		}
		value := hex.EncodeToString(raw[:])
		// Refuse before creating anything if the registration no longer holds.
		if !o.verify() {
			return "", false
		}
		file, err := o.root.OpenFile(snapshotOriginMarker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				// A concurrent capture won the create: reuse only its valid
				// value, never replace it.
				continue
			}
			return "", false
		}
		_, writeErr := file.WriteString(value + "\n")
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			// The partially written marker is left as it is: it fails closed
			// rather than being replaced under a concurrent reader.
			return "", false
		}
		if got, ok := o.read(); ok && got == value {
			return value, true
		}
		return "", false
	}
	return "", false
}

// matches compares recorded with the marker read through the verified origin.
func (o *snapshotOrigin) matches(recorded string) bool {
	value, ok := o.read()
	return ok && value == recorded
}

// snapshotOriginMatches reads the verified source worktree's marker and
// compares it with the identity a capture recorded. It is read-only, and an
// origin whose registration or directory changed is refused like a capture's.
func snapshotOriginMatches(env platform.Env, main, source, recorded string) bool {
	return snapshotOriginMatchesContext(context.Background(), env, main, source, recorded)
}

// snapshotOriginMatchesContext is snapshotOriginMatches under the caller's
// context: the same context bounds every Git probe of the discovery, without a
// deadline of its own or a reset of the caller's. An invalid recorded marker
// or a canceled context is refused before any probe. The marker is compared
// through the one verified root, which is always closed, and a match is
// returned only while the caller's context is still live after the read and
// the close: a result from a later read is never used. It does not create the
// marker or disclose its value.
func snapshotOriginMatchesContext(ctx context.Context, env platform.Env, main, source, recorded string) bool {
	if recorded == "" || !snapshotOriginValue.MatchString(recorded) {
		return false
	}
	if err := ctx.Err(); err != nil {
		return false
	}
	origin := snapshotOriginOpenContext(ctx, env, main, source)
	if origin == nil {
		return false
	}
	matched := origin.matches(recorded)
	_ = origin.Close()
	if err := ctx.Err(); err != nil {
		return false
	}
	return matched
}
