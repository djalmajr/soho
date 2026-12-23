package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
)

const snapshotHeader = "owner\tworktree\tsha\tpatch\tcreated\n"

var snapshotSlug = regexp.MustCompile(`[^a-z0-9]+`)
var snapshotSHA = regexp.MustCompile(`^([a-f0-9]{40}|[a-f0-9]{64})$`)

// snapshotProvenanceVersion is the format of the capture identity written
// beside a snapshot patch. A row without that file (a legacy snapshot) stays
// usable for reviews and cleanup but attributes no author.
const snapshotProvenanceVersion = 1

// snapshotProvenanceLimit bounds the sidecar read; the written record is a
// few hundred bytes.
const snapshotProvenanceLimit = 64 << 10

// snapshotProvenance is the trusted capture record: the source worktree the
// snapshot froze, its HEAD, the dispatch that authored it, and the row and
// artifact identities it belongs to. It is never inferred from a path or a
// name; a review attributes an author only when every field still agrees with
// the registry row, the snapshot worktree, the patch artifact and the recorded
// dispatch.
type snapshotProvenance struct {
	Version    int    `json:"version"`
	Owner      string `json:"owner"`
	Snapshot   string `json:"snapshot"`
	Source     string `json:"source"`
	SourceHead string `json:"source_head"`
	// SourceOrigin is the per-instance marker value read from the source
	// worktree's own administrative Git directory at capture. It is an
	// identity, never a path: a review re-resolves the directory from the
	// verified source worktree and only compares the value.
	SourceOrigin string          `json:"source_origin,omitempty"`
	Base         string          `json:"base"`
	SHA          string          `json:"sha"`
	Patch        string          `json:"patch"`
	PatchSHA256  string          `json:"patch_sha256"`
	Created      string          `json:"created"`
	Author       *snapshotAuthor `json:"author,omitempty"`
}

// snapshotAuthor is the accepted edit-role dispatch that authored the frozen
// tree, selected from the state scope before the capture. It records identity,
// never a path: a review resolves it through the same confined lookup, so no
// worker report chooses where metadata is read. A record that no longer
// matches the brief or the dispatch attributes nothing.
type snapshotAuthor struct {
	Agent       string `json:"agent"`
	Stamp       string `json:"stamp"`
	Suffix      int    `json:"suffix"`
	Kind        string `json:"kind"`
	Model       string `json:"model"`
	Family      string `json:"family,omitempty"`
	Role        string `json:"role"`
	Type        string `json:"type"`
	BriefSHA256 string `json:"brief_sha256"`
}

func snapshotProvenancePath(patch string) string { return patch + ".provenance.json" }

// Test interleaving point immediately before an exclusive artifact create.
var snapshotBeforeArtifact func(*os.Root, string) error

func openSnapshotRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("unsafe snapshot directory %s", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, fmt.Errorf("snapshot directory changed while opening: %s", path)
	}
	return root, nil
}

func snapshotGit(env platform.Env, cwd string, args ...string) (string, error) {
	return snapshotGitIndex(env, cwd, "", args...)
}
func snapshotGitIndex(env platform.Env, cwd, index string, args ...string) (string, error) {
	return snapshotGitIndexContext(context.Background(), env, cwd, index, args...)
}

// snapshotGitContext runs one Git probe under the caller's context. The
// context is checked before the probe starts and after its result, so an
// already canceled or expired caller runs no new probe and a probe that
// answers after the deadline contributes nothing. The existing five-second
// per-probe cap stays, and the caller's deadline bounds it when shorter.
func snapshotGitContext(ctx context.Context, env platform.Env, cwd string, args ...string) (string, error) {
	return snapshotGitIndexContext(ctx, env, cwd, "", args...)
}

func snapshotGitIndexContext(ctx context.Context, env platform.Env, cwd, index string, args ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// SOH-879: the full repository-local scrub (cliGitEnv, gitenv), not the
	// four-variable filter it replaces: GIT_CONFIG_PARAMETERS, a
	// GIT_CONFIG_COUNT pair, GIT_OBJECT_DIRECTORY, the discovery guards and
	// the trace family cannot answer from the caller's repository or write
	// trace output. A variable the snapshot sets on purpose (the private
	// index below) is set after the scrub, not removed by it.
	clean := cliGitEnv(env)
	if index != "" {
		clean["GIT_INDEX_FILE"] = index
	}
	r := platform.RunCli("git", args, platform.RunOptions{Context: ctx, Env: clean, Cwd: cwd, TimeoutMs: 5000})
	if r.Status == nil || *r.Status != 0 || r.Error != "" || r.TimedOut {
		return "", fmt.Errorf("git %s: %s %v (timed out: %t)", strings.Join(args, " "), strings.TrimSpace(r.Stderr), r.Error, r.TimedOut)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return r.Stdout, nil
}
func snapshotMain(env platform.Env, cwd string) (string, error) {
	dir, err := snapshotGit(env, cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(strings.TrimSpace(dir))
	if err != nil {
		return "", err
	}
	if filepath.Base(dir) != ".git" {
		return "", fmt.Errorf("repository has no main .git directory")
	}
	return filepath.Dir(dir), nil
}
func ensureReviewSnapshotDir(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return os.MkdirAll(path, 0700)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe snapshot directory %s", path)
	}
	return nil
}
func cmdReviewSnapshot(args []string, ctx *core.Config, env platform.Env, cwd string) int {
	fail := func(code int, err error) int {
		fmt.Fprintln(platform.Stderr, "soho: review-snapshot:", err)
		return code
	}
	if len(args) == 0 {
		return fail(2, fmt.Errorf("usage: review-snapshot <worktree> [--for <agent>] [--name <slug>] [--base <rev>]"))
	}
	sourceArg := args[0]
	if !filepath.IsAbs(sourceArg) {
		sourceArg = filepath.Join(cwd, sourceArg)
	}
	src, err := filepath.Abs(sourceArg)
	if err != nil {
		return fail(2, err)
	}
	owner, name, base := "", filepath.Base(src), "HEAD"
	ownerSpecified := false
	for i := 1; i < len(args); i++ {
		if i+1 >= len(args) {
			return fail(2, fmt.Errorf("missing option value"))
		}
		v := args[i+1]
		switch args[i] {
		case "--for":
			owner = v
			ownerSpecified = true
		case "--name":
			name = v
		case "--base":
			base = v
		default:
			return fail(2, fmt.Errorf("unknown option %s", args[i]))
		}
		i++
	}
	if strings.ContainsAny(src+owner+name+base, "\t\r\n") {
		return fail(2, fmt.Errorf("invalid control character"))
	}
	slug := strings.Trim(snapshotSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if slug == "" {
		return fail(2, fmt.Errorf("empty snapshot slug"))
	}
	sd := ""
	if env.Get("SOHO_TRANSPORT") == "hc" {
		sd = registryDestination(env)
	}
	if sd == "" {
		sd = core.StateDirPath(ctx, env, cwd)
	}
	if !ownerSpecified && env.Get("SOHO_TRANSPORT") == "hc" {
		pane, failed := registrantPane(env)
		owner, _ = registrantFromEnv(sd, env, pane, failed)
		if owner == "-" {
			owner = ""
		}
	}
	if ownerSpecified && (owner == "" || core.RosterLine(sd, owner) == "") {
		return fail(2, fmt.Errorf("agent %q is not in the roster", owner))
	}
	main, err := snapshotMain(env, src)
	if err != nil {
		return fail(4, err)
	}
	baseOut, err := snapshotGit(env, src, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return fail(4, err)
	}
	base = strings.TrimSpace(baseOut)
	// The capture records the source HEAD beside the frozen tree: it is the
	// identity later reads compare, never a path guess.
	headOut, err := snapshotGit(env, src, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fail(4, err)
	}
	sourceHead := strings.TrimSpace(headOut)
	// The capture records the dispatch identity accepted at this moment,
	// through the same confined lookup a review uses. A review then confirms
	// that exact record instead of re-selecting from the dispatches that exist
	// only after the source was frozen: a brief written earlier but accepted
	// later is never credited as its author.
	author := selectSnapshotAuthor(sd, src, env, cwd)
	origin := ""
	if author != nil {
		// The marker identifies the source worktree instance, not its path or
		// HEAD, which Git can reuse: a worktree removed and recreated at the
		// same path and commit loses it. A failure to establish it leaves the
		// snapshot usable without authorship.
		if verified := snapshotOriginOpen(env, main, src); verified != nil {
			var ok bool
			origin, ok = verified.ensure()
			verified.Close()
			if !ok {
				author = nil
			}
		} else {
			author = nil
		}
	}
	temp, err := os.MkdirTemp(env["TMPDIR"], "soho-review-index-")
	if err != nil {
		return fail(4, err)
	}
	defer os.RemoveAll(temp)
	index := filepath.Join(temp, "index")
	for _, argv := range [][]string{{"read-tree", "HEAD"}, {"add", "-A"}} {
		if _, err = snapshotGitIndex(env, src, index, argv...); err != nil {
			return fail(4, err)
		}
	}
	tree, err := snapshotGitIndex(env, src, index, "write-tree")
	if err != nil {
		return fail(4, err)
	}
	// The frozen tree is the capture: a dispatch after this moment is never
	// credited for it, whatever the registry's second-precision row says.
	capturedAt := time.Now().UTC()
	commit, err := snapshotGit(env, src, "commit-tree", strings.TrimSpace(tree), "-p", base, "-m", "soho review snapshot "+slug)
	if err != nil {
		return fail(4, err)
	}
	sha := strings.TrimSpace(commit)
	if !snapshotSHA.MatchString(sha) {
		return fail(4, fmt.Errorf("invalid commit identity"))
	}
	// Recheck the instance around the actual capture: a worktree replaced
	// while the tree was frozen must not keep the attribution verified before
	// it. The recorded identity is only trusted while the same marker is
	// still readable from the same verified instance.
	if snapshotOriginBeforeRecheck != nil {
		snapshotOriginBeforeRecheck()
	}
	if author != nil && !snapshotOriginMatches(env, main, src, origin) {
		author, origin = nil, ""
	}
	label := slug + "-" + sha[:7]
	path := filepath.Join(main, ".worktrees", "snap-"+label)
	if _, err = os.Lstat(path); !os.IsNotExist(err) {
		return fail(2, fmt.Errorf("snapshot path already exists: %s", path))
	}
	if err = ensureReviewSnapshotDir(filepath.Dir(path)); err != nil {
		return fail(4, err)
	}
	patchDir := filepath.Join(sd, "snapshots")
	if err = ensureReviewSnapshotDir(patchDir); err != nil {
		return fail(4, err)
	}
	patch, err := snapshotGit(env, src, "diff", "--binary", base, sha)
	if err != nil {
		return fail(4, err)
	}
	patchPath := filepath.Join(patchDir, label+".patch")
	artifacts, err := openSnapshotRoot(patchDir)
	if err != nil {
		return fail(4, err)
	}
	defer artifacts.Close()
	for _, name := range []string{label + ".patch", label + ".patch.sha256", filepath.Base(snapshotProvenancePath(patchPath))} {
		if _, err = artifacts.Lstat(name); err == nil {
			return fail(2, fmt.Errorf("snapshot artifact already exists: %s", filepath.Join(patchDir, name)))
		} else if !os.IsNotExist(err) {
			return fail(4, err)
		}
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(patch)))
	provenance, err := json.Marshal(snapshotProvenance{
		Version:      snapshotProvenanceVersion,
		Owner:        owner,
		Snapshot:     path,
		Source:       src,
		SourceHead:   sourceHead,
		SourceOrigin: origin,
		Base:         base,
		SHA:          sha,
		Patch:        patchPath,
		PatchSHA256:  sum,
		Created:      capturedAt.Format(time.RFC3339Nano),
		Author:       author,
	})
	if err != nil {
		return fail(4, err)
	}
	unlock, err := core.LockCopies(sd)
	if err != nil {
		return fail(4, err)
	}
	defer unlock()
	rows, err := readReviewSnapshots(sd)
	if err != nil {
		return fail(4, err)
	}
	for _, row := range rows {
		if row[1] == path {
			return fail(2, fmt.Errorf("snapshot already registered"))
		}
	}
	if _, err = snapshotGit(env, src, "worktree", "add", "--detach", path, sha); err != nil {
		return fail(4, err)
	}
	// Keep identities from successful exclusive opens, never from preflight.
	// A replaced or otherwise unidentifiable artifact is left alone.
	type ownedArtifact struct {
		name string
		info os.FileInfo
	}
	var created []ownedArtifact
	rollback := func(cause error) int {
		for _, artifact := range created {
			current, statErr := artifacts.Lstat(artifact.name)
			if statErr == nil && os.SameFile(artifact.info, current) {
				_ = artifacts.Remove(artifact.name)
			}
		}
		_, removeErr := snapshotGit(env, src, "worktree", "remove", "--force", path)
		code := fail(4, cause)
		if removeErr != nil {
			fmt.Fprintf(platform.Stderr, "soho: review-snapshot: rollback left worktree %s: %v\n", path, removeErr)
		}
		return code
	}
	for _, artifact := range []struct{ path, body string }{{patchPath, patch}, {patchPath + ".sha256", sum + "  " + patchPath + "\n"}, {snapshotProvenancePath(patchPath), string(provenance) + "\n"}} {
		name := filepath.Base(artifact.path)
		if snapshotBeforeArtifact != nil {
			if err = snapshotBeforeArtifact(artifacts, name); err != nil {
				return rollback(err)
			}
		}
		file, openErr := artifacts.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if openErr != nil {
			return rollback(openErr)
		}
		info, statErr := file.Stat()
		if statErr != nil {
			_ = file.Close()
			return rollback(statErr)
		}
		created = append(created, ownedArtifact{name, info})
		_, err = file.WriteString(artifact.body)
		closeErr := file.Close()
		if err != nil {
			return rollback(err)
		}
		if closeErr != nil {
			return rollback(closeErr)
		}
	}
	rows = append(rows, []string{owner, path, sha, patchPath, capturedAt.Format(time.RFC3339)})
	if err = writeReviewSnapshots(sd, rows); err != nil {
		return rollback(err)
	}
	returnCode := 0
	if err = json.NewEncoder(platform.Stdout).Encode(map[string]string{"snapshot": path, "base": base, "sha": sha, "patch": patchPath, "patch_sha256": sum, "owner": owner}); err != nil {
		returnCode = 4
	}
	// The snapshot commit sits on the base, so the source HEAD is the head
	// whose history can lack it.
	warnReviewBase("review-snapshot", base, "the source HEAD "+sourceHead, dispatch.BaseAncestry(env, src, base, sourceHead))
	return returnCode
}
func readReviewSnapshots(sd string) ([][]string, error) {
	data, err := core.ReadScratchReport(filepath.Join(sd, "snapshots.tsv"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows := [][]string{}
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if i == 0 {
			if line != strings.TrimSuffix(snapshotHeader, "\n") {
				return nil, fmt.Errorf("invalid snapshot registry header")
			}
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 5 {
			return nil, fmt.Errorf("invalid snapshot registry row")
		}
		rows = append(rows, fields)
	}
	return rows, nil
}
func writeReviewSnapshots(sd string, rows [][]string) error {
	var b strings.Builder
	b.WriteString(snapshotHeader)
	for _, r := range rows {
		b.WriteString(strings.Join(r, "\t"))
		b.WriteByte('\n')
	}
	return core.WriteScratchFile(filepath.Join(sd, "snapshots.tsv"), b.String())
}
func validateReviewSnapshot(sd string, row []string, env platform.Env, cwd string) (bool, error) {
	main, err := snapshotMain(env, cwd)
	if err != nil {
		return false, err
	}
	path, sha := row[1], row[2]
	if !snapshotSHA.MatchString(sha) {
		return false, fmt.Errorf("invalid snapshot sha")
	}
	if filepath.Dir(path) != filepath.Join(main, ".worktrees") || !strings.HasPrefix(filepath.Base(path), "snap-") || !strings.HasSuffix(path, "-"+sha[:7]) {
		return false, fmt.Errorf("outside snapshot prefix")
	}
	if err = snapshotDirExisting(filepath.Dir(path)); err != nil {
		return false, err
	}
	info, err := os.Lstat(path)
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return false, err
	}
	if !missing && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return false, fmt.Errorf("not a snapshot directory")
	}
	expected := filepath.Join(sd, "snapshots", strings.TrimPrefix(filepath.Base(path), "snap-")+".patch")
	if row[3] != expected {
		return false, fmt.Errorf("outside snapshot patch directory")
	}
	if err = snapshotDirExisting(filepath.Dir(expected)); err != nil {
		return false, err
	}
	listing, err := snapshotGit(env, cwd, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	for _, record := range strings.Split(listing, "\x00\x00") {
		fields := strings.Split(record, "\x00")
		if len(fields) > 0 && strings.HasPrefix(fields[0], "worktree ") && snapshotPathsEqual(strings.TrimPrefix(fields[0], "worktree "), path, runtime.GOOS == "windows") {
			if missing {
				return false, fmt.Errorf("missing snapshot worktree is still registered")
			}
			hasHead, detached := false, false
			for _, field := range fields {
				hasHead = hasHead || field == "HEAD "+sha
				detached = detached || field == "detached"
			}
			if hasHead && detached {
				return true, nil
			}
		}
	}
	if missing {
		// Git removal already completed; the retained row can finish artifacts.
		return false, nil
	}
	return false, fmt.Errorf("not a detached snapshot worktree of this repository")
}

// snapshotCapture is a verified snapshot origin: the source worktree whose
// working tree the snapshot froze, the moment it was frozen, and the dispatch
// that authored it (nil for a legacy or interim capture without one).
type snapshotCapture struct {
	source  string
	created time.Time
	author  *snapshotAuthor
}

// snapshotCaptureFor resolves a review brief's Worktree path through the
// snapshot registry of the current state scope. registered reports that the
// path is a snapshot row (legacy or current); ok reports that the row, its
// worktree, artifacts and capture provenance all verified. A registered
// snapshot that does not verify attributes nothing: no fallback guesses from
// its path.
func snapshotCaptureFor(sd, path string, env platform.Env, cwd string) (capture snapshotCapture, registered, ok bool) {
	if sd == "" || path == "" {
		return snapshotCapture{}, false, false
	}
	rows, err := readReviewSnapshots(sd)
	if err != nil {
		return snapshotCapture{}, false, false
	}
	var row []string
	for _, candidate := range rows {
		if !snapshotPathsEqual(candidate[1], path, runtime.GOOS == "windows") {
			continue
		}
		if row != nil {
			// Two rows for one path are ambiguous.
			return snapshotCapture{}, true, false
		}
		row = candidate
	}
	if row == nil {
		return snapshotCapture{}, false, false
	}
	verified, err := validateReviewSnapshot(sd, row, env, cwd)
	if err != nil || !verified {
		return snapshotCapture{}, true, false
	}
	capture, ok = verifiedSnapshotCapture(row, env, cwd)
	return capture, true, ok
}

// verifiedSnapshotCapture checks the capture record against its row and
// artifacts, then confirms the recorded source is still one worktree of the
// same repository. Any mismatch leaves the snapshot usable but unattributed.
func verifiedSnapshotCapture(row []string, env platform.Env, cwd string) (snapshotCapture, bool) {
	rowCreated, err := time.Parse(time.RFC3339, row[4])
	if err != nil {
		return snapshotCapture{}, false
	}
	provenance, ok := readSnapshotProvenance(row)
	if !ok {
		return snapshotCapture{}, false
	}
	created, err := time.Parse(time.RFC3339Nano, provenance.Created)
	if err != nil || !created.Truncate(time.Second).Equal(rowCreated) {
		return snapshotCapture{}, false
	}
	windows := runtime.GOOS == "windows"
	if provenance.Version != snapshotProvenanceVersion ||
		provenance.Owner != row[0] ||
		!snapshotPathsEqual(provenance.Snapshot, row[1], windows) ||
		!snapshotPathsEqual(provenance.Patch, row[3], windows) ||
		provenance.SHA != row[2] {
		return snapshotCapture{}, false
	}
	if !snapshotArtifactHashMatches(row[3], provenance.PatchSHA256) {
		return snapshotCapture{}, false
	}
	// The commit must be the one built on the recorded base.
	parent, err := snapshotGit(env, cwd, "rev-parse", "--verify", row[2]+"^")
	if err != nil || strings.TrimSpace(parent) != provenance.Base {
		return snapshotCapture{}, false
	}
	// A registered snapshot can keep its HEAD, patch and receipts after its
	// worktree changes. The review must still see the captured contents
	// before it is credited to the captured author.
	if !snapshotWorktreeClean(env, row[1]) {
		return snapshotCapture{}, false
	}
	source := filepath.Clean(provenance.Source)
	if !filepath.IsAbs(source) {
		return snapshotCapture{}, false
	}
	resolved, main, identified := snapshotSourceIdentifies(env, cwd, source, provenance.SourceHead, row[1])
	if !identified {
		return snapshotCapture{}, false
	}
	// The instance marker is read only after the source was verified as one
	// registered worktree: a missing, changed or malformed marker, or older
	// provenance without one, attributes nobody.
	if !snapshotOriginMatches(env, main, resolved, provenance.SourceOrigin) {
		return snapshotCapture{}, false
	}
	return snapshotCapture{source: source, created: created, author: provenance.Author}, true
}

// snapshotWorktreeClean proves the review worktree still shows its capture.
// The snapshot's HEAD is the frozen commit, so tracked, staged and untracked
// state must all be empty. Explicit status modes override the repository's
// display settings (untracked, ignored and submodule visibility), fsmonitor is
// disabled so no cached monitor state answers for the worktree, and
// --no-optional-locks keeps Git from writing a refreshed index back. An
// assume-unchanged or skip-worktree entry is cached index state that hides a
// modification from status, so any entry not in its ordinary cached state
// fails closed. Any unavailable check is not clean.
func snapshotWorktreeClean(env platform.Env, path string) bool {
	out, err := snapshotGit(env, path, "-c", "core.fsmonitor=false", "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=normal", "--ignored=no", "--ignore-submodules=none")
	if err != nil || out != "" {
		return false
	}
	listed, err := snapshotGit(env, path, "ls-files", "-v", "-z")
	if err != nil {
		return false
	}
	for _, entry := range strings.Split(listed, "\x00") {
		if entry != "" && entry[0] != 'H' {
			return false
		}
	}
	return true
}

// readSnapshotProvenance reads the capture record through the artifact root,
// so a link at its name is never followed.
func readSnapshotProvenance(row []string) (snapshotProvenance, bool) {
	var provenance snapshotProvenance
	root, err := openSnapshotRoot(filepath.Dir(row[3]))
	if err != nil {
		return provenance, false
	}
	defer root.Close()
	name := filepath.Base(snapshotProvenancePath(row[3]))
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return provenance, false
	}
	file, err := root.Open(name)
	if err != nil {
		return provenance, false
	}
	body, readErr := io.ReadAll(io.LimitReader(file, snapshotProvenanceLimit))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return provenance, false
	}
	if err := json.Unmarshal(body, &provenance); err != nil {
		return snapshotProvenance{}, false
	}
	return provenance, true
}

// snapshotArtifactHashMatches streams the patch through SHA-256 and reads the
// published hash line, both through the artifact root.
func snapshotArtifactHashMatches(patch, want string) bool {
	if want == "" {
		return false
	}
	root, err := openSnapshotRoot(filepath.Dir(patch))
	if err != nil {
		return false
	}
	defer root.Close()
	name := filepath.Base(patch)
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := root.Open(name)
	if err != nil {
		return false
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return false
	}
	sum := fmt.Sprintf("%x", hash.Sum(nil))
	if sum != want {
		return false
	}
	hashInfo, err := root.Lstat(name + ".sha256")
	if err != nil || !hashInfo.Mode().IsRegular() {
		return false
	}
	hashFile, err := root.Open(name + ".sha256")
	if err != nil {
		return false
	}
	line, readErr := io.ReadAll(io.LimitReader(hashFile, snapshotProvenanceLimit))
	closeErr = hashFile.Close()
	if readErr != nil || closeErr != nil {
		return false
	}
	return string(line) == sum+"  "+patch+"\n"
}

// snapshotSourceIdentifies proves the recorded source is one worktree of the
// snapshot's repository whose history still contains the recorded HEAD, not a
// path that merely looks close or one reused for another task. It never
// follows the source into the snapshot itself. It returns the resolved source
// worktree and the repository's main worktree, both verified, so the origin
// marker is read from the instance these checks accepted.
func snapshotSourceIdentifies(env platform.Env, cwd, source, sourceHead, snapshot string) (string, string, bool) {
	// The recorded HEAD reaches Git only as a full object ID.
	if !snapshotSHA.MatchString(sourceHead) {
		return "", "", false
	}
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return "", "", false
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", "", false
	}
	snapshotResolved, err := filepath.EvalSymlinks(snapshot)
	if err != nil {
		return "", "", false
	}
	if dispatch.PathWithin(resolved, snapshotResolved, runtime.GOOS) {
		return "", "", false
	}
	head, err := snapshotGit(env, resolved, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", false
	}
	if strings.TrimSpace(head) != sourceHead {
		// A source that advanced keeps the capture in its history; one reset
		// or reused for another task does not.
		if _, err := snapshotGit(env, resolved, "merge-base", "--is-ancestor", sourceHead, "HEAD"); err != nil {
			return "", "", false
		}
	}
	main, err := snapshotMain(env, cwd)
	if err != nil {
		return "", "", false
	}
	mainCommon, ok := snapshotCommonDir(env, main)
	if !ok {
		return "", "", false
	}
	sourceCommon, ok := snapshotCommonDir(env, resolved)
	if !ok || !snapshotPathsEqual(mainCommon, sourceCommon, runtime.GOOS == "windows") {
		return "", "", false
	}
	listing, err := snapshotGit(env, main, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", "", false
	}
	for _, record := range strings.Split(listing, "\x00\x00") {
		fields := strings.Split(record, "\x00")
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "worktree ") {
			continue
		}
		if sameAuthorWorktree(strings.TrimPrefix(fields[0], "worktree "), resolved) {
			return resolved, main, true
		}
	}
	return "", "", false
}

// snapshotCommonDir resolves a directory's Git common directory with the
// inherited Git redirects removed, so a caller's GIT_DIR cannot answer.
func snapshotCommonDir(env platform.Env, dir string) (string, bool) {
	return snapshotCommonDirContext(context.Background(), env, dir)
}

// snapshotCommonDirContext is snapshotCommonDir as one contextual Git probe:
// an expired caller context answers no directory.
func snapshotCommonDirContext(ctx context.Context, env platform.Env, dir string) (string, bool) {
	out, err := snapshotGitContext(ctx, env, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", false
	}
	path := strings.TrimSpace(out)
	if path == "" || !filepath.IsAbs(path) {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path), true
}

func snapshotDirExisting(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("unsafe snapshot parent")
	}
	return nil
}
func cleanupReviewSnapshots(sd, owner string, gc, yes bool, env platform.Env, cwd string) bool {
	// Even acquiring and removing a lock changes the state directory's mtime.
	if core.Nowrite(env) {
		return false
	}
	unlock, err := core.LockCopies(sd)
	if err != nil {
		var locked *core.CopiesLockedError
		if gc && errors.As(err, &locked) {
			// The copies sweep owns the command's lock refusal and exit code.
			return false
		}
		fmt.Fprintln(platform.Stderr, "soho: snapshot registry:", err)
		return false
	}
	rows, err := readReviewSnapshots(sd)
	unlock()
	if err != nil {
		fmt.Fprintln(platform.Stderr, "soho: snapshot registry:", err)
		return false
	}
	activity := false
	for _, row := range rows {
		if gc && row[0] == "" {
			fmt.Fprintf(platform.Stdout, "kept snapshot %s (orchestrator-owned)\n", row[1])
			activity = true
			continue
		}
		if gc && core.RosterLine(sd, row[0]) != "" || !gc && row[0] != owner {
			continue
		}
		activity = true
		if !yes {
			// The same validation the removal runs: a snapshot it refuses
			// is a kept line with its own reason, so the preview promises
			// nothing --yes will not do.
			if _, err := validateReviewSnapshot(sd, row, env, cwd); err != nil {
				fmt.Fprintf(platform.Stdout, "kept snapshot %s (%v)\n", row[1], err)
				continue
			}
			fmt.Fprintf(platform.Stdout, "would remove snapshot %s\n", row[1])
			continue
		}
		if err := removeReviewSnapshot(sd, row, env, cwd); err != nil {
			fmt.Fprintf(platform.Stderr, "soho: kept snapshot %s: %v\n", row[1], err)
		} else {
			fmt.Fprintf(platform.Stdout, "removed snapshot %s\n", row[1])
		}
	}
	return activity
}

// Test interleaving point immediately before Git removes the snapshot worktree.
var snapshotCleanupBeforeRemove func()

// Test interleaving point after root identity validation, before rooted removal.
var snapshotCleanupAfterIdentity func()

func removeReviewSnapshot(sd string, row []string, env platform.Env, cwd string) error {
	unlock, err := core.LockCopies(sd)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := readReviewSnapshots(sd)
	if err != nil {
		return err
	}
	for i, current := range rows {
		if strings.Join(current, "\t") != strings.Join(row, "\t") {
			continue
		}
		removeWorktree, err := validateReviewSnapshot(sd, row, env, cwd)
		if err != nil {
			return err
		}
		artifactDir := filepath.Dir(row[3])
		artifacts, err := openSnapshotRoot(artifactDir)
		if err != nil {
			return err
		}
		defer artifacts.Close()
		if removeWorktree {
			if snapshotCleanupBeforeRemove != nil {
				snapshotCleanupBeforeRemove()
			}
			if _, err = snapshotGit(env, cwd, "worktree", "remove", "--force", row[1]); err != nil {
				return err
			}
		}
		currentDir, err := os.Lstat(artifactDir)
		if err != nil {
			return err
		}
		openedDir, err := artifacts.Stat(".")
		if err != nil || !currentDir.IsDir() || !os.SameFile(currentDir, openedDir) {
			return fmt.Errorf("snapshot artifact directory changed during cleanup: %s", artifactDir)
		}
		if snapshotCleanupAfterIdentity != nil {
			snapshotCleanupAfterIdentity()
		}
		for _, name := range []string{filepath.Base(row[3]), filepath.Base(row[3]) + ".sha256", filepath.Base(snapshotProvenancePath(row[3]))} {
			if err = artifacts.Remove(name); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return writeReviewSnapshots(sd, append(rows[:i], rows[i+1:]...))
	}
	return nil
}
func releaseReviewSnapshots(sd, agent string, keep bool, env platform.Env, cwd string) {
	if !keep {
		cleanupReviewSnapshots(sd, agent, false, true, env, cwd)
	}
}
func sweepReviewSnapshots(sd string, yes bool, env platform.Env, cwd string) bool {
	return cleanupReviewSnapshots(sd, "", true, yes, env, cwd)
}

// snapshotPathsEqual normalizes Git's slash spelling without resolving a leaf
// that may already be absent. windows also makes the platform rule testable.
func snapshotPathsEqual(a, b string, windows bool) bool {
	normalize := func(p string) string {
		if windows {
			p = strings.ReplaceAll(p, "\\", "/")
		}
		return filepath.Clean(filepath.FromSlash(p))
	}
	a, b = normalize(a), normalize(b)
	if windows {
		return strings.EqualFold(a, b)
	}
	return a == b
}
