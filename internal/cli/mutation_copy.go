package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/eval"
	"github.com/djalmajr/soho/internal/platform"
)

// mutationCopyHeavyDependencyBytes is the size over which a dependency
// directory the copy carries earns the SOH-783 item 3a advice line.
const mutationCopyHeavyDependencyBytes = 200 * 1024 * 1024

// mutationCopyDependencyNames are the dependency directory names the
// SOH-783 item 3a advice watches: the directories projects install their
// dependencies into, which bloat a copy whenever the copy carries them.
var mutationCopyDependencyNames = []string{"node_modules", ".venv", "vendor", "target"}

const mutationCopyUsage = "usage: mutation-copy [--source <dir>] [--dest <dir>] [--print-path] [--prepare [--prepare-timeout <seconds>]] [--exclude <glob>]... [--link <relpath>=<target>]..."

// The copy.setup prepare run (SOH-603) is bounded by --prepare-timeout
// (seconds, 1..3600); without the flag the bound is ten minutes.
const mutationCopyPrepareTimeoutDefaultSeconds = 600
const mutationCopyPrepareTimeoutMaxSeconds = 3600

const mutationCopyLinkEscape = "relpath must not escape with '..'"

// mutation-copy builds the throwaway mutation copy of the repository that the
// guard was written for, from the worktree's repository files only (never
// .git, never ignored paths), and validates it with the guard's own checks
// before it returns. A refusal (code 2) or a copy I/O error (code 4) removes
// the copy root this command created; a failing guard removes it and exits
// with the guard's code. With --prepare it also runs the project file's
// copy.setup command in the copy (code 6 when that run fails) and re-runs
// the guard afterwards, because the command could have written anything in.
func runMutationCopy(args []string, env platform.Env) int {
	cwd, err := os.Getwd()
	if err != nil {
		return mutationCopyUsageError()
	}
	parsed, ok := parseMutationCopyArgs(args)
	if !ok {
		return mutationCopyUsageError()
	}
	home := mutationCopyHome(env)

	// 1. Source.
	sourceRaw := parsed.source
	if sourceRaw == "" {
		toplevel, found := gitToplevel(cwd, env)
		if !found {
			return mutationCopyRefuse("source", cwd, "not a git worktree")
		}
		sourceRaw = toplevel
	}
	source, reason := mutationCopyResolveSource(sourceRaw, cwd, home, env)
	if reason != "" {
		// The refusal names the path actually attempted (the git toplevel or
		// the current directory when no --source is given), not the empty
		// parsed value.
		return mutationCopyRefuse("source", sourceRaw, reason)
	}
	ctx := core.LoadConfig(env, source)
	excludes := parsed.excludes
	if configured := core.Cfg(&ctx, "mutation_copy_exclude", "", env); configured != "" {
		for _, pattern := range strings.Split(configured, ",") {
			excludes = append(excludes, strings.TrimSpace(pattern))
		}
	}
	for _, pattern := range excludes {
		if !validMutationCopyExclude(pattern) {
			return mutationCopyUsageError()
		}
	}
	// The prepare contract (SOH-603): the command comes from the project
	// file's copy.setup only (never the environment). --prepare without
	// one, or without sh on PATH, is a refusal before any copy is created;
	// a set copy.setup without --prepare runs nothing and says so once.
	copySetup := core.CopySetup(&ctx)
	shPath := ""
	if parsed.prepare {
		if copySetup == "" {
			_, _ = fmt.Fprintln(platform.Stderr, "mutation-copy: --prepare requires copy.setup in the project config (.agents/soho.conf)")
			return 2
		}
		found := false
		shPath, found = platform.FindExecutable("sh", env, platform.Current())
		if !found {
			_, _ = fmt.Fprintln(platform.Stderr, "mutation-copy: sh not found in PATH (needed to run copy.setup)")
			return 2
		}
	} else if copySetup != "" {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: this project declares copy.setup; add --prepare to run it in the copy")
	}

	// Read the link layout before creating even a configured copies_dir.
	requests := make([]mutationCopyLinkRequest, 0, len(parsed.links))
	depth := 0
	for _, raw := range parsed.links {
		rel, target, ok := strings.Cut(raw, "=")
		if !ok {
			return mutationCopyRefuse("link", raw, "expected <relpath>=<target>")
		}
		up, reason := mutationCopyLinkDepth(rel)
		if reason != "" {
			return mutationCopyRefuse("link", raw, reason)
		}
		if up > 0 && parsed.dest != "" {
			return mutationCopyRefuse("link", raw, "a link above the copy needs the automatic placement (omit --dest)")
		}
		depth = max(depth, up)
		requests = append(requests, mutationCopyLinkRequest{raw: raw, path: filepath.Clean(rel), target: target, up: up})
	}
	var suffix string
	ancestor := source
	for range depth {
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return mutationCopyRefuse("source", source, "not enough path components for the sibling link layout")
		}
		suffix = filepath.Join(filepath.Base(ancestor), suffix)
		ancestor = parent
	}

	root, destGiven, rootCreated, reason := mutationCopyPrepareDest(parsed.dest, cwd, env, home, source, &ctx)
	dest := filepath.Join(root, suffix)
	var markerPath string
	var parentDir *os.Root
	complete := false
	defer func() {
		if parentDir != nil {
			defer parentDir.Close()
		}
		if complete || !rootCreated {
			return
		}
		removeAll, remove := os.RemoveAll, os.Remove
		cleanupRoot, cleanupMarker := root, markerPath
		if parentDir != nil {
			removeAll, remove = parentDir.RemoveAll, parentDir.Remove
			cleanupRoot = filepath.Base(root)
			if markerPath != "" {
				cleanupMarker = filepath.Base(markerPath)
			}
		}
		if err := removeAll(cleanupRoot); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: removing %s: %s\n", root, err)
		}
		if cleanupMarker != "" {
			if err := remove(cleanupMarker); err != nil && !errors.Is(err, fs.ErrNotExist) {
				_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: removing %s: %s\n", markerPath, err)
			}
		}
	}()
	if reason != "" {
		return mutationCopyRefuse("destination", destGiven, reason)
	}
	// A captured path must fit on one line. Check the resolved path (an
	// alias or TMPDIR can introduce a newline), before copy/marker/registry
	// writes, and preserve a destination the caller already owned.
	if parsed.printPath && !mutationCopyPrintablePath(dest) {
		return mutationCopyRefuse("destination", destGiven, "--print-path cannot represent a path containing CR or LF")
	}
	// Refuse a repository destination before copying files, creating links
	// or writing an origin marker. Never remove a caller-owned directory.
	if detail := mutationRepositoryRefusal(root, source, env); detail != "" {
		_, _ = fmt.Fprintln(platform.Stderr, "fail copy-outside-repository: "+detail)
		return 1
	}
	failIO := func(cause string) int {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: %s\n", cause)
		return 4
	}
	var linkRoot *os.Root
	if depth > 0 {
		parentDir, err = os.OpenRoot(filepath.Dir(root))
		if err != nil {
			return failIO(err.Error())
		}
		linkRoot, err = parentDir.OpenRoot(filepath.Base(root))
		if err != nil {
			return failIO(err.Error())
		}
		defer linkRoot.Close()
	}
	// The automatic directory's name identifies the lifecycle root in the
	// marker's filename. Write it before copying so an interrupted copy
	// already carries it; an origin marker error is advisory. The lifecycle
	// lines (project, source, created) go out here; the worker and terminal
	// lines (SOH-553) are appended by the final step of a successful copy,
	// because resolving the attribution reads the state dir and a refusal
	// must never touch it. The marker is written for --dest copies too: a
	// copy's own attribution must survive the loss of its registry row. An
	// existing marker for this same source (a reused --dest) is replaced;
	// an unrelated sibling file is never touched.
	project, projectErr := gitCommonDirResolved(source, env)
	if projectErr != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: origin marker not written (%s); gc will not remove this copy\n", projectErr)
	} else {
		marker := originMarkerPath(root)
		if err := writeCopyLifecycleMarker(marker, project, source); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: origin marker not written (%s); gc will not remove this copy\n", err)
		} else {
			markerPath = marker
		}
	}
	if linkRoot != nil {
		if err := linkRoot.MkdirAll(suffix, 0o755); err != nil {
			return failIO(err.Error())
		}
	}

	// 2. Links: validate up front, create them after the copy.
	links := make([]mutationCopyLink, 0, len(parsed.links))
	explicitLinks := map[string]bool{}
	for _, request := range requests {
		raw, target := request.raw, request.target
		contains := inside
		if request.up > 0 {
			contains = insideFilesystem
		}
		if target == "" {
			return mutationCopyRefuse("link", raw, "target is empty")
		}
		if isFilesystemRoot(target) {
			return mutationCopyRefuse("link", raw, "target is the filesystem root")
		}
		targetPath, err := canonicalPath(resolveRelative(cwd, target))
		if err != nil {
			return mutationCopyRefuse("link", raw, "target cannot be resolved: "+err.Error())
		}
		info, statErr := os.Stat(targetPath)
		if statErr != nil || !info.IsDir() {
			return mutationCopyRefuse("link", raw, "target does not exist or is not a directory")
		}
		if filepath.Dir(targetPath) == targetPath {
			return mutationCopyRefuse("link", raw, "target is the filesystem root")
		}
		if home != "" && contains(targetPath, home) {
			return mutationCopyRefuse("link", raw, "target is HOME or above it")
		}
		if contains(source, targetPath) {
			return mutationCopyRefuse("link", raw, "target is inside the source; install the dependencies in the copy instead (an offline install from the package manager's store)")
		}
		if mutationPathContains(targetPath, dest) || (depth > 0 && insideFilesystem(targetPath, root)) {
			return mutationCopyRefuse("link", raw, "target contains the copy")
		}
		// The standalone guard scans from dest down. Validate source ancestry
		// here for a link that can live beside or above dest.
		if request.up > 0 && contains(targetPath, source) {
			return mutationCopyRefuse("link", raw, "target contains the source")
		}
		links = append(links, mutationCopyLink{Path: request.path, Target: targetPath})
		explicitLinks[request.path] = true
	}

	// 3. The repository's files, from the worktree's disk state.
	listArgs := []string{"-C", source, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "."}
	filteredArgs := append([]string(nil), listArgs...)
	for _, pattern := range excludes {
		filteredArgs = append(filteredArgs, ":(exclude,glob)"+pattern)
	}
	result := platform.RunCli("git", filteredArgs, platform.RunOptions{Env: cliGitEnv(env), Cwd: source, TimeoutMs: 30_000})
	if result.NotFound {
		return failIO("git is not available on PATH")
	}
	if result.Status == nil || *result.Status != 0 {
		return failIO("git ls-files failed: " + strings.TrimSpace(result.Stderr))
	}
	excluded := 0
	if len(excludes) > 0 {
		// This listing is for cardinality only: never visit or log its paths.
		unfiltered := platform.RunCli("git", listArgs, platform.RunOptions{Env: cliGitEnv(env), Cwd: source, TimeoutMs: 30_000})
		if unfiltered.NotFound || unfiltered.Status == nil || *unfiltered.Status != 0 {
			return failIO("git ls-files count failed")
		}
		excluded = strings.Count(unfiltered.Stdout, "\x00") - strings.Count(result.Stdout, "\x00")
	}
	files := 0
	for _, rel := range strings.Split(result.Stdout, "\x00") {
		if rel == "" {
			continue
		}
		srcPath := filepath.Join(source, rel)
		dstPath := filepath.Join(dest, rel)
		// A directory component on the listed path may have been replaced by
		// a symlink to outside the source; lstat every source component before
		// reading through it.
		if component := mutationCopySourceDirSymlink(source, rel); component != "" {
			return mutationCopyRefuse("symlink", component, "symlinked directory on a listed path")
		}
		info, err := os.Lstat(srcPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // tracked but deleted in the worktree
			}
			return failIO(err.Error())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// An explicit dependency link replaces the source link without
			// resolving or reading that source link's target.
			if explicitLinks[filepath.Clean(rel)] {
				continue
			}
			target, err := os.Readlink(srcPath)
			if err != nil {
				return failIO(err.Error())
			}
			if filepath.IsAbs(target) {
				// Index membership is independent of ignore rules: a trailing
				// slash ignore pattern does not hide a directory symlink.
				tracked := platform.RunCli("git", []string{"-C", source, "ls-files", "-z", "--cached", "--", ":(literal)" + rel}, platform.RunOptions{Env: cliGitEnv(env), Cwd: source, TimeoutMs: 30_000})
				if tracked.Status == nil || *tracked.Status != 0 {
					return failIO("git ls-files index check failed: " + strings.TrimSpace(tracked.Stderr))
				}
				if tracked.Stdout != "" {
					return mutationCopyRefuse("symlink", rel, "absolute symlink")
				}
				reads, err := mutationGuardReadPaths(dest, env)
				if err != nil {
					return failIO("guard read paths cannot be resolved: " + err.Error())
				}
				for _, readPath := range reads.paths() {
					if mutationPathContains(dstPath, readPath) {
						return mutationCopyRefuse("symlink", rel, "a path the guard reads")
					}
				}
				resolved, err := canonicalPath(target)
				if err != nil {
					return mutationCopyRefuse("symlink", rel, "absolute symlink target cannot be resolved: "+err.Error())
				}
				if _, err := os.Stat(resolved); err != nil {
					return mutationCopyRefuse("symlink", rel, "absolute symlink target does not exist: "+err.Error())
				}
				if mutationPathContains(source, resolved) || mutationPathContains(resolved, source) {
					return mutationCopyRefuse("symlink", rel, "target contains the source")
				}
				if mutationPathContains(resolved, dest) {
					return mutationCopyRefuse("symlink", rel, "target contains the copy")
				}
				// Recreate the link itself after copying regular files; never
				// visit its target's contents, and preserve its exact text.
				links = append(links, mutationCopyLink{Path: filepath.Clean(rel), Target: target, Implicit: true})
				continue
			}
			// The target is evaluated from the link's place in the copy: it
			// must land inside the copy, not in the source tree.
			resolved, err := canonicalPath(filepath.Join(filepath.Dir(dstPath), target))
			if err != nil {
				return mutationCopyRefuse("symlink", rel, "target cannot be resolved: "+err.Error())
			}
			if !inside(dest, resolved) {
				return mutationCopyRefuse("symlink", rel, "relative target outside the copy")
			}
			if component := mutationCopyDestDirSymlink(dest, rel); component != "" {
				return mutationCopyRefuse("symlink", component, "symlinked directory on a listed path")
			}
			if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
				return failIO(err.Error())
			}
			if err := os.Symlink(target, dstPath); err != nil {
				return failIO(err.Error())
			}
			files++
			continue
		}
		if info.IsDir() {
			continue // ls-files lists files; directories appear through their files
		}
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return failIO(err.Error())
		}
		if component := mutationCopyDestDirSymlink(dest, rel); component != "" {
			return mutationCopyRefuse("symlink", component, "symlinked directory on a listed path")
		}
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return failIO(err.Error())
		}
		if err := os.WriteFile(dstPath, data, info.Mode().Perm()); err != nil {
			return failIO(err.Error())
		}
		// WriteFile applies the umask; re-apply the on-disk mode.
		if err := os.Chmod(dstPath, info.Mode().Perm()); err != nil {
			return failIO(err.Error())
		}
		files++
	}

	// 4. The requested dependency links.
	if linkRoot == nil && len(links) > 0 {
		linkRoot, err = os.OpenRoot(root)
		if err != nil {
			return failIO(err.Error())
		}
		defer linkRoot.Close()
	}
	for _, link := range links {
		rel, err := mutationCopyRootLink(root, dest, link.Path)
		if err != nil {
			if depth == 0 {
				return failIO(err.Error())
			}
			return mutationCopyRefuse("link", link.Path, err.Error())
		}
		if err := mutationCopyCreateLink(linkRoot, root, rel, link); err != nil {
			return failIO(err.Error())
		}
	}

	// 5. The guard's checks, in process.
	report := mutationGuardChecks(dest, source, env, nil)
	if report.failed() {
		for _, line := range report.failingLines() {
			_, _ = fmt.Fprintln(platform.Stderr, line)
		}
		return 1
	}

	// 5b. The prepare run (SOH-603): copy.setup as `sh -c` in the copy (the
	// nested copy when a sibling --link layout placed it), an owned process
	// tree under the --prepare-timeout bound, merged output to the prepare
	// log under the state dir — never stdout. Any failure (non-zero exit, a
	// signal, the timeout, a tree that cannot be proved ended) exits 6; the
	// deferred cleanup removes a command-created copy as on any failure,
	// while a caller-owned --dest is kept. A green run re-runs the guard,
	// because the command could have written anything in the copy.
	var prepareLog string
	var prepareExit *int
	if parsed.prepare {
		logPath, logErr := mutationCopyPrepareLogPath(env, cwd, root, dest)
		if logErr != "" {
			return failIO(logErr)
		}
		prepareLog = logPath
		if info, lerr := os.Lstat(logPath); lerr == nil && !info.IsDir() {
			_ = os.Remove(logPath)
		}
		logFile, err := eval.CreateOwnedOutput(logPath, 0o600)
		if err != nil {
			return failIO("prepare log cannot be created: " + err.Error())
		}
		timeoutSeconds := parsed.prepareTimeoutSeconds
		if timeoutSeconds == 0 {
			timeoutSeconds = mutationCopyPrepareTimeoutDefaultSeconds
		}
		// The run's context carries the timeout and soho's own interruption:
		// a signal to soho (its tree is in its own process group, so a
		// terminal signal would never reach it) cancels the run, the owned
		// runner ends the whole tree, and the failure path below exits 6 so
		// the deferred cleanup removes the command-created copy. Without
		// this, Go's default signal action would exit soho at once and
		// leave the setup tree running unbounded in an orphaned copy.
		baseCtx, cancelBase := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds)*time.Second)
		runCtx, stop := signal.NotifyContext(baseCtx, mutationCopyPrepareSignals()...)
		res, runErr := validateRunOwned(runCtx, shPath, []string{"-c", copySetup}, eval.OwnedProcessOptions{Dir: dest, Env: env.List(), Output: logFile})
		runCtxErr := runCtx.Err()
		stop()
		cancelBase()
		timedOut := errors.Is(runCtxErr, context.DeadlineExceeded)
		interrupted := errors.Is(runCtxErr, context.Canceled)
		_ = logFile.Close()
		prepareFailed := func(reason string) int {
			_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: prepare failed (%s); log: %s\n", reason, logPath)
			return 6
		}
		var exitErr *exec.ExitError
		switch {
		case interrupted:
			return prepareFailed("interrupted")
		case timedOut:
			return prepareFailed(fmt.Sprintf("timed out after %ds", timeoutSeconds))
		case !res.Started:
			reason := "process did not start"
			if runErr != nil {
				reason = "not started: " + printable(runErr.Error())
			}
			return prepareFailed(reason)
		case res.CleanupErr != nil:
			return prepareFailed("could not prove the process tree ended: " + printable(res.CleanupErr.Error()))
		case res.Signaled:
			return prepareFailed(fmt.Sprintf("signal %d", res.Signal))
		case runErr != nil && !errors.As(runErr, &exitErr):
			return prepareFailed(printable(runErr.Error()))
		case res.ExitCode != 0:
			return prepareFailed(fmt.Sprintf("exit %d", res.ExitCode))
		}
		zero := 0
		prepareExit = &zero
		_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: prepare log: %s\n", logPath)
		report = mutationGuardChecks(dest, source, env, nil)
		if report.failed() {
			for _, line := range report.failingLines() {
				_, _ = fmt.Fprintln(platform.Stderr, line)
			}
			return 1
		}
	}

	// 6. The result.
	response := mutationCopyResult{
		Copy:        dest,
		Source:      source,
		Files:       files,
		Excluded:    excluded,
		Links:       links,
		PrepareLog:  prepareLog,
		PrepareExit: prepareExit,
	}
	if depth > 0 {
		response.Root = root
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return failIO(err.Error())
	}
	if parsed.dest != "" {
		warnMutationCopyDest(dest, cwd, env)
	}
	worker, terminal, workspace := registerMutationCopy(env, cwd, source, root)
	finaliseCopyOriginMarker(markerPath, project, source, worker, terminal, workspace)
	// SOH-441: the copy's size goes to stderr, never stdout, so a
	// --print-path consumer still captures exactly one path line.
	_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: copy size %s\n", humanSize(copyDirSize(dest)))
	// SOH-783 item 3a: one advisory line for the heavy dependency
	// directories the copy carries; stderr, like the size line, and never
	// a link or an exclude the caller did not ask for.
	if advice := mutationCopyHeavyDependenciesAdvice(source, mutationCopyCarriedDependencyDirs(result.Stdout, requests), mutationCopyHeavyDependencyBytes); advice != "" {
		_, _ = fmt.Fprintln(platform.Stderr, advice)
	}
	if parsed.printPath {
		_, _ = fmt.Fprintln(platform.Stdout, dest)
	} else {
		_, _ = fmt.Fprintln(platform.Stdout, string(encoded))
	}
	complete = true
	return 0
}

// mutationCopyRootLink returns a strict descendant of root, expressed relative
// to the directory handle used to prepare and check it.
func mutationCopyRootLink(root, dest, rel string) (string, error) {
	path := filepath.Join(dest, rel)
	if path == root || !inside(root, path) {
		return "", errors.New("link destination is outside the automatic copy root")
	}
	return filepath.Rel(root, path)
}

// mutationCopyCarriedDependencyDirs returns the dependency directories
// (node_modules, .venv, vendor, target) the listing carries files under,
// in sorted order and without duplicates (SOH-783 item 3a): the copy
// copies the listing, so a dependency directory git ignores — and the
// copy never carries — never earns the advice, whatever its size. An
// explicit --link replacing a dependency directory (or a directory above
// it) also never earns the advice: the link stands in for the contents.
// A listed path that is itself a dependency directory (a file or symlink
// named node_modules) contributes nothing; nested dependency directories
// each count on their own.
func mutationCopyCarriedDependencyDirs(listing string, requests []mutationCopyLinkRequest) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, rel := range strings.Split(listing, "\x00") {
		if rel == "" {
			continue
		}
		for dir := path.Dir(filepath.ToSlash(rel)); dir != "."; dir = path.Dir(dir) {
			if seen[dir] || !slices.Contains(mutationCopyDependencyNames, path.Base(dir)) {
				continue
			}
			seen[dir] = true
			linked := false
			for _, request := range requests {
				if request.path == dir || strings.HasPrefix(dir, request.path+"/") {
					linked = true
					break
				}
			}
			if !linked {
				out = append(out, dir)
			}
		}
	}
	sort.Strings(out)
	return out
}

// mutationCopyDependencySize sums the logical sizes of the regular files
// under dir without following symlinked entries, and reports whether the
// total went over limit: the walk stops counting past the limit (the
// bounded size check of SOH-783), so an over-limit directory never costs
// a full walk of it. An unreadable entry contributes nothing and the
// walk goes on.
func mutationCopyDependencySize(dir string, limit int64) (int64, bool) {
	var total int64
	over := false
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		if info, infoErr := entry.Info(); infoErr == nil {
			total += info.Size()
		}
		if total > limit {
			over = true
			return fs.SkipAll
		}
		return nil
	})
	return total, over
}

// mutationCopyHeavyDependenciesAdvice builds the SOH-783 item 3a advice
// line: "" when none of the carried dependency directories is over the
// bounded limit, and one line otherwise, naming each heavy directory and
// the two escapes the command itself never takes — it never excludes a
// directory and never links one on its own.
func mutationCopyHeavyDependenciesAdvice(source string, carried []string, limit int64) string {
	heavy := []string{}
	for _, rel := range carried {
		if _, over := mutationCopyDependencySize(filepath.Join(source, filepath.FromSlash(rel)), limit); over {
			heavy = append(heavy, rel)
		}
	}
	if len(heavy) == 0 {
		return ""
	}
	return fmt.Sprintf("mutation-copy: heavy dependency directories over 200 MB are in the copy: %s; pass --exclude <dir> and install the dependencies in the copy, or --link <dir>=<target> with a target outside the source", strings.Join(heavy, ", "))
}

func mutationCopyCreateLink(rootDir *os.Root, root, rel string, link mutationCopyLink) error {
	parent := filepath.Dir(rel)
	if err := rootDir.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	rootedParent, err := rootDir.Stat(parent)
	if err != nil {
		return err
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Join(root, parent))
	if err != nil {
		return err
	}
	if !inside(root, resolvedParent) {
		return fmt.Errorf("link parent is outside the automatic copy root: %s", resolvedParent)
	}
	pathParent, err := os.Stat(resolvedParent)
	if err != nil {
		return err
	}
	if !os.SameFile(rootedParent, pathParent) {
		return fmt.Errorf("link parent changed: %s", resolvedParent)
	}
	path := filepath.Join(resolvedParent, filepath.Base(rel))
	if _, err := rootDir.Lstat(rel); err == nil {
		return fmt.Errorf("link destination already exists: %s", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if mutationCopyLinkBeforeCreateHook != nil {
		mutationCopyLinkBeforeCreateHook()
	}
	return mutationCopyCreateLinkLeaf(rootDir, rel, path, link)
}

// mutationCopyLinkBeforeCreateHook runs between the parent checks above and
// the leaf creation; tests use it to swap the parent in that window. It is
// nil in production.
var mutationCopyLinkBeforeCreateHook func()

// mutationCopyPrepareSignals is the cancel set for a --prepare run:
// Interrupt and SIGTERM always; SIGHUP only when it is not already ignored
// (soho started under nohup), so a hangup does not abort a prepare the
// caller meant to survive it.
func mutationCopyPrepareSignals() []os.Signal {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}

// warnMutationCopyDest reports destinations that gc's unregistered scan
// cannot reach through any prefixed entry in the caller's scan roots.
func warnMutationCopyDest(dest, cwd string, env platform.Env) {
	dirs := core.CopiesScanDirs(env, cwd)
	if copyInfo, err := os.Stat(dest); err == nil && copyInfo.IsDir() {
		found := false
		core.VisitCopyScanEntries(dirs, func(_, _ string, info os.FileInfo) bool {
			found = os.SameFile(copyInfo, info)
			return !found
		})
		if found {
			return
		}
	}
	warning := fmt.Sprintf("mutation-copy: gc does not find --dest copies if their registry row is lost (it looks for soho-mutation-* directly under %s); release or remove %s yourself, or drop --dest to let soho place it", strings.Join(dirs, ", "), dest)
	// JSON mode accepts line breaks in paths. Keep the warning on one line.
	_, _ = fmt.Fprintln(platform.Stderr, strings.NewReplacer("\r", "\\r", "\n", "\\n").Replace(warning))
}

// MutationCopyPrepareLogName names a copy's prepare log from its lifecycle
// root: <root base>-<first 8 hex of sha256(root)>.log. The registry records
// the copy root, so copies release and gc derive the log from that row.
func MutationCopyPrepareLogName(root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Base(root) + "-" + hex.EncodeToString(sum[:])[:8] + ".log"
}

// mutationCopyPrepareLogPath resolves the prepare log for dest:
// <state dir>/prepare/<MutationCopyPrepareLogName(root)>. The name is
// unique per copy root: the lifecycle root's base (soho-mutation-N for
// automatic copies) plus a hash of the root, so two sibling-layout runs
// of one source — whose nested copies share the source's base name — and
// two caller --dest copies with the same base in different directories
// never share (and overwrite) one log. A rerun against the same root
// reuses its name. The state dir is the caller's registry destination when
// spawn forwarded one (the same resolution the registration uses), else
// the resolved state dir for cwd; a resolution that cannot be proved falls
// back to the state root so the log still has its one home. The returned
// reason is "" on success.
func mutationCopyPrepareLogPath(env platform.Env, cwd, root, dest string) (string, string) {
	sd := registryDestination(env)
	if sd == "" {
		sd = mutationCopyStateDir(env, cwd)
	}
	if sd == "" {
		sd = mutationCopyStateRoot(env, cwd)
	}
	if sd == "" {
		return "", "prepare log directory cannot be resolved"
	}
	dir := filepath.Join(sd, "prepare")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "prepare log directory cannot be created: " + err.Error()
	}
	return filepath.Join(dir, MutationCopyPrepareLogName(root)), ""
}

// mutationCopyStateDir resolves the state dir for cwd without dying: a
// dying config or state resolution comes back as "" (the registration
// path recovers the same way).
func mutationCopyStateDir(env platform.Env, cwd string) (sd string) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); ok {
				sd = ""
				return
			}
			panic(value)
		}
	}()
	ctx := core.LoadConfig(env, cwd)
	dir, err := core.StateDirResolved(&ctx, env, cwd)
	if err != nil {
		return ""
	}
	return dir
}

// mutationCopyStateRoot is the pure-arithmetic state root for cwd, used
// only when the workspace state dir cannot be resolved.
func mutationCopyStateRoot(env platform.Env, cwd string) (root string) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); ok {
				root = ""
				return
			}
			panic(value)
		}
	}()
	ctx := core.LoadConfig(env, cwd)
	return core.StateRootPath(&ctx, env, cwd)
}

func mutationCopyPrintablePath(path string) bool {
	return !strings.ContainsAny(path, "\r\n")
}

// Mirror dispatch.SamePath's case folding, extending it to Darwin as required
// by this refusal policy, with component containment and no symlink resolution.
func mutationPathContains(parent, child string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		parent, child = strings.ToLower(parent), strings.ToLower(child)
	}
	return inside(parent, child)
}

// registerMutationCopy records the finished copy in the per-workspace
// registry so the copies commands know who made it, and returns the worker,
// the terminal and the workspace the caller appends to the copy's origin
// marker ("-", "-", "-" when the attribution could not be resolved). The
// workspace is the id the copy registry itself resolves: the state dir's own
// name. It never changes the command's
// stdout or exit code: when the state dir cannot be resolved or the registry
// cannot be written, the copy stays unregistered, with a stderr warning (the
// origin marker still carries the attribution, so release --close can find
// the copy even when its row never reached the releasing state dir). A
// registry the sandbox cannot write (a permission error) sends the row to
// the copy queue instead (queueCopy), and only a failed queue leaves the
// copy unregistered. A dying config or state resolution is caught the same
// way: the command must not die over the registration.
func registerMutationCopy(env platform.Env, cwd, source, dest string) (worker, terminal, workspace string) {
	worker, terminal, workspace = "-", "-", "-"
	defer func() {
		if value := recover(); value != nil {
			if exitErr, ok := value.(*platform.ExitError); ok {
				mutationCopyNotRegistered(exitErr.Msg)
				worker, terminal, workspace = "-", "-", "-"
				return
			}
			panic(value)
		}
	}()
	ctx := core.LoadConfig(env, cwd)
	sd := registryDestination(env)
	if sd == "" {
		var err error
		sd, err = core.StateDirResolved(&ctx, env, cwd)
		if err != nil {
			mutationCopyNotRegistered(err.Error())
			return
		}
	}
	workspace = filepath.Base(sd)
	callerPane, lookupFailed := registrantPane(env)
	owner, pane := registrantFromEnv(sd, env, callerPane, lookupFailed)
	task, report := copyTaskColumns(sd, owner)
	row := core.CopyRow{
		Path:    dest,
		Owner:   owner,
		Pane:    pane,
		Created: core.FrictionISO(platform.Now()),
		Source:  source,
		Origin:  "mutation-copy",
		Task:    task,
		Report:  report,
	}
	if err := upsertCopies(sd, row); err != nil {
		var removing *core.CopiesRemovingError
		if errors.As(err, &removing) {
			// A removal path claims its copy and every registration inside
			// it while the claim is live (SOH-865 slice 2): the copy stays
			// unregistered, with the same warning as every other refused
			// registration, and the origin marker still carries the
			// attribution.
			mutationCopyNotRegistered(removing.Cause)
			return owner, pane, workspace
		}
		if err = queueCopy("mutation-copy", sd, row, err, env); err != nil {
			mutationCopyNotRegistered(err.Error())
			return
		}
	}
	registrantOwnerlessLine("mutation-copy", owner, pane, "copy", env)
	warnLiveCopies(sd, owner, owner, env)
	return owner, pane, workspace
}

func mutationCopyNotRegistered(cause string) {
	_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: copy not registered (%s); remove it yourself when done\n", cause)
}

type mutationCopyArgs struct {
	source                string
	dest                  string
	printPath             bool
	prepare               bool
	prepareTimeoutSeconds int
	links                 []string
	excludes              []string
}

func parseMutationCopyArgs(args []string) (mutationCopyArgs, bool) {
	var parsed mutationCopyArgs
	sourceSeen := false
	destSeen := false
	prepareTimeoutSeen := false
	positionalSeen := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--print-path" {
			if parsed.printPath {
				return mutationCopyArgs{}, false
			}
			parsed.printPath = true
			continue
		}
		if arg == "--prepare" {
			if parsed.prepare {
				return mutationCopyArgs{}, false
			}
			parsed.prepare = true
			continue
		}
		if arg == "--prepare-timeout" {
			if prepareTimeoutSeen || i+1 >= len(args) || args[i+1] == "" {
				return mutationCopyArgs{}, false
			}
			seconds, ok := parseMutationCopyPrepareTimeout(args[i+1])
			if !ok {
				return mutationCopyArgs{}, false
			}
			prepareTimeoutSeen = true
			parsed.prepareTimeoutSeconds = seconds
			i++
			continue
		}
		if arg == "--source" || arg == "--dest" || arg == "--link" || arg == "--exclude" {
			if i+1 >= len(args) || args[i+1] == "" {
				return mutationCopyArgs{}, false
			}
			value := args[i+1]
			i++
			switch arg {
			case "--source":
				if sourceSeen || strings.HasPrefix(value, "-") {
					return mutationCopyArgs{}, false
				}
				sourceSeen = true
				parsed.source = value
			case "--dest":
				if destSeen || strings.HasPrefix(value, "-") {
					return mutationCopyArgs{}, false
				}
				destSeen = true
				parsed.dest = value
			case "--link":
				parsed.links = append(parsed.links, value)
			case "--exclude":
				if !validMutationCopyExclude(value) {
					return mutationCopyArgs{}, false
				}
				parsed.excludes = append(parsed.excludes, value)
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return mutationCopyArgs{}, false
		}
		positionalSeen = true
	}
	// The legacy JSON grammar ignores positional tokens. Preserve that
	// behavior there, but refuse values for the new boolean in any order.
	if parsed.printPath && positionalSeen {
		return mutationCopyArgs{}, false
	}
	// --prepare-timeout bounds the prepare run; without --prepare it would
	// bound nothing, so the pairing the usage line shows is enforced.
	if prepareTimeoutSeen && !parsed.prepare {
		return mutationCopyArgs{}, false
	}
	return parsed, true
}

// parseMutationCopyPrepareTimeout reads a --prepare-timeout value: decimal
// seconds in the contract range 1..3600 (the default is applied when the
// flag is absent).
func parseMutationCopyPrepareTimeout(value string) (int, bool) {
	if value == "" {
		return 0, false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	seconds, err := strconv.Atoi(value)
	if err != nil || seconds < 1 || seconds > mutationCopyPrepareTimeoutMaxSeconds {
		return 0, false
	}
	return seconds, true
}

func validMutationCopyExclude(pattern string) bool {
	return pattern != "" && !strings.HasPrefix(pattern, ":")
}

type mutationCopyLink struct {
	Path     string `json:"path"`
	Target   string `json:"target"`
	Implicit bool   `json:"implicit,omitempty"`
}

type mutationCopyLinkRequest struct {
	raw, path, target string
	up                int
}

type mutationCopyResult struct {
	Copy        string             `json:"copy"`
	Root        string             `json:"root,omitempty"`
	Source      string             `json:"source"`
	Files       int                `json:"files"`
	Excluded    int                `json:"excluded"`
	Links       []mutationCopyLink `json:"links"`
	PrepareLog  string             `json:"prepare_log,omitempty"`
	PrepareExit *int               `json:"prepare_exit,omitempty"`
}

func mutationCopyUsageError() int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", mutationCopyUsage)
	return 2
}

// writeOriginMarker writes the copy's origin marker file. Tests swap it to
// prove a write failure does not change the command's stdout or exit.
var writeOriginMarker = func(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(content)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

// writeCopyLifecycleMarker writes (or, for a reused --dest, replaces) the
// marker's lifecycle lines beside the copy: the source's git common
// directory (project=, shared by every worktree of the repository), the
// source root as reported in the result JSON (source=) and the creation
// time in the registry's created format (created=) — one key=value line per
// field, in that order. An existing file is replaced only when it parses as
// a marker for the same source (this copy's own marker from an earlier run
// against the same destination and source): an unrelated sibling file is
// never touched, and the write error is returned for it, as before.
func writeCopyLifecycleMarker(markerPath, project, source string) error {
	content := "project=" + project + "\nsource=" + source + "\ncreated=" + core.FrictionISO(platform.Now()) + "\n"
	err := writeOriginMarker(markerPath, content)
	if err == nil {
		return nil
	}
	existing, ok := core.ReadCopyOriginMarkerFull(markerPath)
	if !ok || existing.Source != source {
		return err
	}
	return replaceOriginMarker(markerPath, content)
}

// finaliseCopyOriginMarker appends the attribution lines (SOH-553, SOH-553
// fix): the worker, the terminal and the workspace that made the copy, after
// the lifecycle lines, keeping the marker's original created value. It acts
// only on a marker it recognises as this copy's own (it parses, and its
// project and source match) or on a marker that never got written (its
// earlier write failed and nothing unrelated appeared since). An unrelated
// sibling file is never touched. Every failure is silent here: the pre-copy
// write already warned when the marker could not be written, and the copy
// itself succeeded.
func finaliseCopyOriginMarker(markerPath, project, source, worker, terminal, workspace string) {
	if markerPath == "" || project == "" {
		return
	}
	if worker == "" || strings.ContainsAny(worker, "\r\n") {
		worker = "-"
	}
	if terminal == "" || strings.ContainsAny(terminal, "\r\n") {
		terminal = "-"
	}
	if workspace == "" || strings.ContainsAny(workspace, "\r\n") {
		workspace = "-"
	}
	content := func(created string) string {
		return "project=" + project + "\nsource=" + source + "\ncreated=" + created + "\nworker=" + worker + "\nterminal=" + terminal + "\nworkspace=" + workspace + "\n"
	}
	info, statErr := os.Lstat(markerPath)
	if statErr == nil && !info.Mode().IsRegular() {
		return
	}
	if statErr == nil {
		existing, ok := core.ReadCopyOriginMarkerFull(markerPath)
		if !ok || existing.Project != project || existing.Source != source {
			return
		}
		created := existing.Created
		if created == "" {
			created = core.FrictionISO(platform.Now())
		}
		_ = replaceOriginMarker(markerPath, content(created))
		return
	}
	if !errors.Is(statErr, fs.ErrNotExist) {
		return
	}
	_ = writeOriginMarker(markerPath, content(core.FrictionISO(platform.Now())))
}

// replaceOriginMarker rewrites a marker atomically through a temporary file
// in its own directory, with the marker's mode.
func replaceOriginMarker(markerPath, content string) error {
	dir := filepath.Dir(markerPath)
	tmp, err := os.CreateTemp(dir, ".soho-origin-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	discard := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return discard(err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		return discard(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, markerPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// gitCommonDirResolved runs git rev-parse --path-format=absolute
// --git-common-dir in dir and resolves symlinks. Every worktree of a
// repository returns the same value (the main repository's .git), which
// makes it the project identity the origin marker and the gc compare. The
// error is non-nil when git cannot answer (missing git, not a repository,
// an unreadable result).
func gitCommonDirResolved(dir string, env platform.Env) (string, error) {
	result := platform.RunCli("git", []string{"-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir"}, platform.RunOptions{Env: cliGitEnv(env), Cwd: dir, TimeoutMs: 30_000})
	if result.NotFound {
		return "", errors.New("git is not available on PATH")
	}
	if result.Status == nil || *result.Status != 0 {
		return "", errors.New("git rev-parse --git-common-dir failed: " + strings.TrimSpace(result.Stderr))
	}
	value := strings.TrimSpace(result.Stdout)
	if value == "" {
		return "", errors.New("git rev-parse --git-common-dir returned no path")
	}
	return canonicalPath(value)
}

func mutationCopyRefuse(what, value, reason string) int {
	_, _ = fmt.Fprintf(platform.Stderr, "mutation-copy: refusing %s '%s': %s\n", what, value, reason)
	return 2
}

// mutationCopyResolveSource applies Abs + EvalSymlinks to the source value and
// checks the refusal rules; the reason is "" on success.
func mutationCopyResolveSource(raw, cwd, home string, env platform.Env) (string, string) {
	if raw == "" {
		return "", "source is empty"
	}
	if isFilesystemRoot(raw) {
		return "", "the filesystem root"
	}
	resolved, err := canonicalPath(resolveRelative(cwd, raw))
	if err != nil {
		return "", "cannot be resolved"
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", "not a directory"
	}
	if filepath.Dir(resolved) == resolved {
		return "", "the filesystem root"
	}
	if home != "" && inside(resolved, home) {
		return "", "HOME or above it"
	}
	if _, found := gitToplevel(resolved, env); !found {
		return "", "not a git worktree"
	}
	return resolved, ""
}

func mutationCopyHome(env platform.Env) string {
	home := ""
	if platform.Current() == "win32" {
		home = env.Get("USERPROFILE")
	} else {
		home = env.Get("HOME")
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	resolved, err := canonicalPath(home)
	if err != nil {
		return home
	}
	return resolved
}

// mutationCopyPrepareDest resolves and creates the destination; on success it
// returns the path, the value as given, whether this command created it, and
// a "" reason.
func mutationCopyPrepareDest(raw, cwd string, env platform.Env, home, source string, ctx *core.Config) (string, string, bool, string) {
	created := false
	if raw == "" {
		tmpDir, configured, err := core.CopiesParent(ctx, env, cwd)
		if err != nil {
			return "", core.Cfg(ctx, "copies_dir", "", env), false, err.Error()
		}
		if configured {
			if err := os.MkdirAll(tmpDir, 0o700); err != nil {
				return "", tmpDir, false, "copies_dir cannot be created: " + err.Error()
			}
		}
		made, err := os.MkdirTemp(tmpDir, "soho-mutation-")
		if err != nil {
			return "", raw, false, "cannot be created: " + err.Error()
		}
		raw = made
		created = true
	}
	if raw == "" {
		return "", raw, created, "destination is empty"
	}
	if isFilesystemRoot(raw) {
		return "", raw, created, "the filesystem root"
	}
	resolved, err := canonicalPath(resolveRelative(cwd, raw))
	if err != nil {
		if created {
			return raw, raw, true, "cannot be resolved: " + err.Error()
		}
		return "", raw, created, "cannot be resolved: " + err.Error()
	}
	if filepath.Dir(resolved) == resolved {
		return resolved, raw, created, "the filesystem root"
	}
	if home != "" && inside(resolved, home) {
		return resolved, raw, created, "HOME or above it"
	}
	if inside(source, resolved) {
		return resolved, raw, created, "destination is inside the source"
	}
	if inside(resolved, source) {
		return resolved, raw, created, "source is inside the destination"
	}
	info, err := os.Stat(resolved)
	if err == nil {
		if !info.IsDir() {
			return resolved, raw, created, "not a directory"
		}
		entries, readErr := os.ReadDir(resolved)
		if readErr != nil {
			return resolved, raw, created, "cannot be read: " + readErr.Error()
		}
		if len(entries) > 0 {
			return resolved, raw, created, "not empty"
		}
		return resolved, raw, created, ""
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return resolved, raw, created, "cannot be read: " + err.Error()
	}
	if err := os.MkdirAll(resolved, 0o755); err != nil {
		return resolved, raw, created, "cannot be created: " + err.Error()
	}
	return resolved, raw, true, ""
}

func gitToplevel(dir string, env platform.Env) (string, bool) {
	result := platform.RunCli("git", []string{"-C", dir, "rev-parse", "--show-toplevel"}, platform.RunOptions{Env: cliGitEnv(env), Cwd: dir, TimeoutMs: 30_000})
	if result.NotFound || result.Status == nil || *result.Status != 0 {
		return "", false
	}
	value := strings.TrimSpace(result.Stdout)
	if value == "" {
		return "", false
	}
	// git prints forward slashes on Windows; report the native path.
	return filepath.Clean(filepath.FromSlash(value)), true
}

func hasDotDot(rel string) bool {
	for _, part := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if part == ".." {
			return true
		}
	}
	return false
}

func mutationCopyLinkDepth(rel string) (int, string) {
	if rel == "" {
		return 0, "relpath is empty"
	}
	suffix := filepath.ToSlash(rel)
	if strings.HasPrefix(suffix, "/") || (platform.Current() == "win32" && isWindowsAbsPath(rel)) {
		return 0, "relpath must be relative"
	}
	up := 0
	for strings.HasPrefix(suffix, "../") {
		up++
		suffix = strings.TrimPrefix(suffix, "../")
	}
	if up == 0 {
		if rel == "." || hasDotDot(rel) {
			return 0, mutationCopyLinkEscape
		}
		return 0, ""
	}
	if up > 3 || !filepath.IsLocal(filepath.FromSlash(suffix)) {
		return 0, mutationCopyLinkEscape
	}
	for _, part := range strings.Split(suffix, "/") {
		if part == "" || part == "." || part == ".." {
			return 0, mutationCopyLinkEscape
		}
	}
	return up, ""
}

// isFilesystemRoot reports whether value is the filesystem root or a volume
// root (C:\ on Windows). It runs on the raw value, before resolution, because
// on Windows resolving "/" falls back to the current directory.
func isFilesystemRoot(value string) bool {
	cleaned := filepath.Clean(value)
	return filepath.VolumeName(cleaned)+string(filepath.Separator) == cleaned
}

// mutationCopySourceDirSymlink returns the relative slash-separated directory
// component of the listed rel path under source that is a symlink, or "" when
// none of the path's directory components is a symlink.
func mutationCopySourceDirSymlink(source, rel string) string {
	parts := strings.Split(rel, "/")
	dir := source
	component := ""
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		if component == "" {
			component = part
		} else {
			component += "/" + part
		}
		info, err := os.Lstat(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // the component is gone; the file check skips the path
			}
			return "" // the read below reports the real error
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return component
		}
	}
	return ""
}

// mutationCopyDestDirSymlink returns the destination's parent directory for
// the listed rel path (relative to dest, slash-separated) when that parent is
// a symlink, or "" when it is not.
func mutationCopyDestDirSymlink(dest, rel string) string {
	dirRel := "."
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		dirRel = rel[:i]
	}
	info, err := os.Lstat(filepath.Join(dest, dirRel))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	return dirRel
}

func isWindowsAbsPath(value string) bool {
	return len(value) >= 2 && value[1] == ':'
}
