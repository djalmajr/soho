package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

var copiesReleaseLock = core.LockCopies
var copiesReleaseRead = core.ReadCopies
var copiesReleaseDrop = core.DropCopiesLinesHeld
var copiesReleasePending = core.ReadPendingCopiesFor

// restoreDiscard restores the original entry and marker through the checked
// parent after a registry-write failure. Never overwrite an existing entry.
func restoreDiscard(discard, original string, parent fs.FileInfo) error {
	root, err := openVerifiedParent(discard, parent)
	if err != nil {
		return err
	}
	defer root.Close()
	base, old := filepath.Base(discard), filepath.Base(original)
	if _, err := root.Lstat(old); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("original path is occupied or cannot be checked")
	}
	if err := renameCopyFolder(root, base, old); err != nil {
		return err
	}
	if info, err := root.Lstat(originMarkerPath(base)); err == nil && info.Mode().IsRegular() {
		if _, err := root.Lstat(originMarkerPath(old)); errors.Is(err, fs.ErrNotExist) {
			if err := root.Rename(originMarkerPath(base), originMarkerPath(old)); err != nil {
				return fmt.Errorf("copy restored but marker not restored: %w", err)
			}
		} else {
			return fmt.Errorf("copy restored but original marker is occupied or cannot be checked")
		}
	}
	return nil
}

// copiesRelease validates under the registry lock before renaming any entry;
// removal happens after unlock. It returns the post-incorporation rows (F2).
func copiesRelease(paths []string, ctx *core.Config, env platform.Env, cwd string) (int, []core.CopyRow) {
	if len(paths) == 0 {
		_, _ = fmt.Fprintln(platform.Stderr, "soho: usage: soho copies release <path>...")
		return 2, nil
	}
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	caller := env.Get("SOHO_AGENT")
	orch := core.Cfg(ctx, "orchestrator_name", "orchestrator", env)
	// A caller that is no worker owns only the ownerless copies that its own
	// terminal registered (SOH-994), and the terminal is proved here, before
	// anything is read or changed.
	worker := caller != "" && caller != orch
	var terminal *callerTerminal
	if !worker {
		proved, unproved := provedCallerTerminal(ctx, env, cwd)
		if proved == nil {
			_, _ = fmt.Fprintln(platform.Stderr, copiesReleaseNotOwner)
			if unproved != "" {
				_, _ = fmt.Fprintf(platform.Stderr, "copies release: %s\n", unproved)
			}
			return 2, nil
		}
		terminal = proved
	}
	// owns is the one ownership rule of this command.
	owns := func(row core.CopyRow) bool {
		if row.Owner == "" || row.Owner == "-" {
			return !worker && terminal.registered(row)
		}
		return worker && row.Owner == caller
	}
	res, err := incorporateCopies(sd, filepath.Base(sd), env, func(row core.CopyRow) (core.CopyRow, string) {
		resolved, cause := checkCopyPath(row.Path, env, cwd)
		if cause != "" {
			return row, cause
		}
		if !isExistingDir(resolved) {
			return row, "not an existing directory"
		}
		row.Path = resolved
		return row, ""
	})
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "copies release: cannot incorporate pending registrations (%v); nothing removed\n", err)
		return 4, nil
	}
	pendingResultLines("copies release", "copy", res, nil)
	// Each requested path is resolved once (SOH-464): the queued-registration
	// checks below and the row selection under the lock use this same result,
	// so a parent link that changes in between cannot make them disagree.
	canonicals := make([]string, len(paths))
	spellings := make([][]string, len(paths))
	for i, path := range paths {
		spellings[i] = []string{path}
		if !filepath.IsAbs(path) {
			continue
		}
		if canonical, ok := canonicalCopyPath(path); ok {
			canonicals[i] = canonical
			if canonical != path {
				spellings[i] = append(spellings[i], canonical)
			}
		}
	}
	for _, dropped := range res.Dropped {
		for i := range paths {
			for _, path := range spellings[i] {
				if dropped.Malformed || dropped.What == path || inside(path, dropped.What) || inside(dropped.What, path) {
					_, _ = fmt.Fprintf(platform.Stderr, "copies release: unresolved queued registration %q (%s); nothing removed\n", dropped.What, dropped.Cause)
					return 4, nil
				}
			}
		}
	}
	unlock, err := copiesReleaseLock(sd)
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "copies release: cannot lock registry (%v); nothing removed\n", err)
		return 4, nil
	}
	rows, err := copiesReleaseRead(sd)
	if err != nil {
		unlock()
		_, _ = fmt.Fprintf(platform.Stderr, "copies release: cannot read registry (%v); nothing removed\n", err)
		return 4, rows
	}
	pendingRows, err := copiesReleasePending(sd, filepath.Base(sd), env)
	if err != nil {
		unlock()
		_, _ = fmt.Fprintf(platform.Stderr, "copies release: cannot read pending registrations (%v); nothing removed\n", err)
		return 4, rows
	}
	for _, pending := range pendingRows {
		for i := range paths {
			for _, path := range spellings[i] {
				if pending.Path == path || inside(path, pending.Path) || inside(pending.Path, path) {
					unlock()
					_, _ = fmt.Fprintf(platform.Stderr, "copies release: pending registration %q overlaps request; nothing removed\n", pending.Path)
					return 4, rows
				}
			}
		}
	}
	byPath := map[string]core.CopyRow{}
	for _, row := range rows {
		byPath[row.Path] = row
	}
	// A row can hold a path resolved through a symlinked parent (SOH-464).
	// When the path as typed misses, look up its canonical spelling and use
	// the registered path for every later step. The typed path stays in the
	// refusal lines, with the resolved spelling when one was computed.
	effective := make([]string, len(paths))
	resolvedNote := make([]string, len(paths))
	for i, typed := range paths {
		effective[i] = typed
		if _, ok := byPath[typed]; ok {
			continue
		}
		canonical := canonicals[i]
		if canonical == "" {
			continue
		}
		if canonical != typed {
			resolvedNote[i] = " (resolved: " + canonical + ")"
		}
		if _, ok := byPath[canonical]; ok {
			effective[i] = canonical
		}
	}
	seen := map[string]bool{}
	for i, typed := range paths {
		path := effective[i]
		row, ok := byPath[path]
		reason := ""
		switch {
		case !filepath.IsAbs(typed) || strings.HasPrefix(typed, "-"):
			reason = "not an absolute path"
		case !ok:
			reason = "not registered"
		case owns(row):
		case !worker:
			unlock()
			_, _ = fmt.Fprintf(platform.Stderr, "%s; '%s' is not a copy of this terminal, nothing removed\n", copiesReleaseNotOwner, core.PrintableText(typed))
			return 2, rows
		case row.Owner == "" || row.Owner == "-":
			reason = "ownerless copy; use soho gc"
		default:
			reason = "owned by another agent"
		}
		if reason == "" && !worker {
			// Ownerless rows all have the owner "-", so the guard below cannot
			// tell the copy of another terminal: it is looked for here, by
			// filesystem identity.
			canonical, canonicalOK := canonicalCopyPath(path)
			for _, nested := range rows {
				if nested.Path != path && nestedCopyInside(path, canonical, canonicalOK, nested.Path) && !owns(nested) {
					reason = "contains a copy of another owner"
					break
				}
			}
		}
		if reason == "" {
			// Left lexical on purpose: the identity guard below (copyDeletionGuard
			// → copyIdentityInside) already refuses an alias- or case-spelled
			// foreign child with its own line, and the refusal text stays as it is
			// (SOH-865 review round 2 F1 sweep).
			for _, nested := range rows {
				if nested.Path != path && inside(path, nested.Path) && nested.Owner != row.Owner {
					reason = "contains a copy owned by another agent"
					break
				}
			}
		}
		if reason != "" {
			unlock()
			_, _ = fmt.Fprintf(platform.Stderr, "copies release: refusing '%s': %s%s; nothing removed\n", typed, reason, resolvedNote[i])
			return 2, rows
		}
		if _, err := os.Lstat(path); err == nil {
			if _, _, cause := checkedCopy(path, env, cwd); cause == "" {
				held, guardErr := copyDeletionGuard(path, row.Owner, sd, env, cwd)
				if guardErr != nil {
					unlock()
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", path, guardErr)
					return 4, rows
				}
				if held != "" {
					unlock()
					_, _ = fmt.Fprintf(platform.Stderr, "copies release: refusing '%s': %s%s; nothing removed\n", typed, held, resolvedNote[i])
					return 2, rows
				}
			}
		}
		seen[path] = true
	}
	outer := make([]string, 0, len(seen))
	for _, path := range effective {
		if !seen[path] {
			continue
		}
		seen[path] = false
		covered := false
		for _, other := range effective {
			if other != path && inside(other, path) {
				covered = true
				break
			}
		}
		if !covered {
			outer = append(outer, path)
		}
	}
	type removal struct {
		path, discard string
		missing       bool
		parent        fs.FileInfo
		children      []string
	}
	removals := []removal{}
	failed := false
	for _, path := range outer {
		children := []string{}
		pathCanonical, pathOK := canonicalCopyPath(path)
		for _, row := range rows {
			if row.Path != path && nestedCopyInside(path, pathCanonical, pathOK, row.Path) {
				children = append(children, row.Path)
			}
		}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			removals = append(removals, removal{path: path, missing: true, children: children})
			continue
		}
		resolved, parent, cause := checkedCopy(path, env, cwd)
		if cause != "" {
			gcKeptGuardLine(path, cause)
			failed = true
			continue
		}
		held, guardErr := copyDeletionGuard(path, byPath[path].Owner, sd, env, cwd)
		if guardErr != nil {
			unlock()
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", path, guardErr)
			return 4, rows
		}
		if held != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, held)
			failed = true
			continue
		}
		if scan := liveHerdrCoreScan(resolved); scan.kept() {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, scan.keptLine(resolved))
			failed = true
			continue
		}
		// A registered copy nested under this one hosts its own core: the
		// recursive removal would delete it with the parent (SOH-865
		// F3). The parent is kept and the line names the child; the run
		// continues with the other requests (a nested keep is a kept
		// line, not a failed run, as the review probe settles). The read
		// is fresh at removal time and the containment runs by filesystem
		// identity (SOH-865 review round 2 F1), under the lock this path
		// already holds.
		// The claim makes every registration inside the copy fail from the
		// last nested check on, until the removal finishes or is abandoned
		// (SOH-865 slice 2). The section holds the registry lock: the claim
		// is written held, like the rest of the section.
		if err := claimRemovingHeld(sd, resolved, env); err != nil {
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v\n", path, err)
			failed = true
			continue
		}
		if cause := liveNestedCoreKeptFresh(resolved, sd, rows, nil); cause != "" {
			_ = core.ClearCopiesRemovingHeld(sd, resolved)
			_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s\n", path, cause)
			continue
		}
		discard, err := renameToDiscard(resolved, parent)
		if err != nil {
			_ = core.ClearCopiesRemovingHeld(sd, resolved)
			keptCopyError(path, err)
			failed = true
			continue
		}
		// The tree moved to its discard name: from here the removal claims
		// the discard itself (SOH-865 slice 2), so a registration spelled
		// through the discard fails like one inside the original path, and
		// phase two finds the claim it must keep on.
		if err := claimRemovingHeld(sd, discard, env); err != nil {
			if restoreErr := restoreDiscard(discard, resolved, parent); restoreErr != nil {
				gcDiscardLeft(discard, "removal claim failed; restore failed: "+restoreErr.Error(), env, cwd)
			}
			_ = core.ClearCopiesRemovingHeld(sd, resolved)
			keptCopyError(path, err)
			failed = true
			continue
		}
		removals = append(removals, removal{path: path, discard: discard, parent: parent, children: children})
	}

	drop := map[string]bool{}
	for _, r := range removals {
		drop[r.path] = true
		for _, child := range r.children {
			drop[child] = true
		}
	}
	if len(drop) > 0 {
		if err := copiesReleaseDrop(sd, drop); err != nil {
			for i := len(removals) - 1; i >= 0; i-- {
				r := removals[i]
				if r.discard != "" {
					if restoreErr := restoreDiscard(r.discard, r.path, r.parent); restoreErr != nil {
						gcDiscardLeft(r.discard, "registry update failed; restore failed: "+restoreErr.Error(), env, cwd)
					} else {
						_, _ = fmt.Fprintf(platform.Stdout, "kept %s (registry update failed; restored)\n", r.path)
					}
					// The removal is abandoned with the restore: neither
					// the original path nor the discard stays claimed
					// (SOH-865 slice 2).
					_ = core.ClearCopiesRemovingHeld(sd, r.path)
					_ = core.ClearCopiesRemovingHeld(sd, r.discard)
				}
			}
			unlock()
			_, _ = fmt.Fprintf(platform.Stderr, "copies release: cannot update registry (%v)\n", err)
			return 4, rows
		}
	}
	unlock()
	sizer := copySizer{}
	for _, r := range removals {
		size := core.CopySize{}
		if !r.missing {
			resolved, parent, cause := checkedCopy(r.discard, env, cwd)
			if cause != "" {
				clearRemovingClaim(sd, r.path)
				clearRemovingClaim(sd, r.discard)
				gcDiscardLeft(r.discard, cause, env, cwd)
				failed = true
				continue
			}
			held, guardErr := copyDeletionGuard(r.discard, byPath[r.path].Owner, sd, env, cwd)
			if guardErr != nil {
				clearRemovingClaim(sd, r.path)
				clearRemovingClaim(sd, r.discard)
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %v; %s\n", r.discard, guardErr, discardNext(r.discard, env, cwd))
				failed = true
				continue
			}
			if held != "" {
				clearRemovingClaim(sd, r.path)
				clearRemovingClaim(sd, r.discard)
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; %s\n", r.discard, held, discardNext(r.discard, env, cwd))
				failed = true
				continue
			}
			// The tree moved to its discard name after the first check:
			// a core started in between reads here, at the resolved
			// discard, and keeps the copy (SOH-865 F5). Nested children
			// moved with the tree, so their registered paths are remapped
			// into the discard before the scan (SOH-865 F3). The read is
			// fresh at removal time and the containment runs by filesystem
			// identity (SOH-865 review round 2 F1).
			if scan := liveHerdrCoreScan(resolved); scan.kept() {
				clearRemovingClaim(sd, r.path)
				clearRemovingClaim(sd, r.discard)
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; the copy stays at %s; %s\n", r.path, scan.keptLine(resolved), r.discard, discardNext(r.discard, env, cwd))
				continue
			}
			if cause := liveNestedCoreKeptFresh(r.path, sd, rows, func(p string) string { return r.discard + strings.TrimPrefix(p, r.path) }); cause != "" {
				clearRemovingClaim(sd, r.path)
				clearRemovingClaim(sd, r.discard)
				_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; the copy stays at %s; %s\n", r.path, cause, r.discard, discardNext(r.discard, env, cwd))
				continue
			}
			size = sizer.size(resolved)
			if err := removeCopy(resolved, parent, removalGate{sd: sd, snapshot: rows, env: env, cwd: cwd, owner: byPath[r.path].Owner, remap: remapRenamed(r.path, r.discard)}); err != nil {
				var nested *nestedKeepError
				if errors.As(err, &nested) && nested.kind == keptByPath {
					// The path check and the deletion guard fail the run, as they do in the
					// checks above.
					clearRemovingClaim(sd, r.path)
					gcDiscardLeft(r.discard, nested.cause, env, cwd)
					failed = true
					continue
				}
				if errors.As(err, &nested) && (nested.kind == keptByGuard || nested.kind == keptByRead) {
					clearRemovingClaim(sd, r.path)
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; %s\n", r.discard, nested.cause, discardNext(r.discard, env, cwd))
					failed = true
					continue
				}
				if errors.As(err, &nested) {
					// The gate kept the copy: a registration landed or was
					// refused inside it while it was being removed (SOH-865
					// slice 2) — the same kept line as the checks above, a
					// kept line and not a failed run.
					clearRemovingClaim(sd, r.path)
					_, _ = fmt.Fprintf(platform.Stderr, "%s: kept: %s; the copy stays at %s; %s\n", r.path, nested.cause, r.discard, discardNext(r.discard, env, cwd))
					continue
				}
				clearRemovingClaim(sd, r.path)
				gcDiscardLeft(r.discard, copyErrorCause(err), env, cwd)
				failed = true
				continue
			}
			clearRemovingClaim(sd, r.path)
		}
		if r.missing {
			_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s (already gone from disk)\n", r.path, humanSize(0))
		} else {
			_, _ = fmt.Fprintf(platform.Stdout, "removed %s  %s\n", r.path, size)
		}
		for _, child := range r.children {
			_, _ = fmt.Fprintf(platform.Stdout, "removed %s (with %s)\n", child, r.path)
		}
	}
	if failed {
		return 4, rows
	}
	return 0, rows
}

const copiesReleaseNotOwner = "copies release: caller must be a copy owner; orchestrators use soho release <agent> or soho gc"

// callerTerminal is the terminal that this process was proved to run in.
type callerTerminal struct {
	address   string
	createdMS int64
}

// provedCallerTerminal proves the terminal of the caller on native Core: the
// caller check of the other commands must say "verified" (an unknown answer
// is enough for them, not for a removal), and a Claude Code background job
// must hold a binding. nil is not proved, with the reason when the caller
// names a terminal at all. The legacy transport has no such copies: gc takes
// every ownerless one there.
func provedCallerTerminal(ctx *core.Config, env platform.Env, cwd string) (*callerTerminal, string) {
	if env.Get("SOHO_TRANSPORT") != "hc" || env.Get("HC_TERMINAL_ID") == "" {
		return nil, ""
	}
	check := backend.New(env).Runtime.CheckCaller(context.Background(), transport.Call{})
	if check.Err != nil || !check.Valid || check.Value.State != string(herdr.CallerVerified) {
		return nil, "this process is not proved to run in the terminal of HC_TERMINAL_ID (" + core.PrintableText(check.Value.Reason) + ")"
	}
	if core.BackgroundJob(env) {
		if bound, ok := core.BoundTerminal(core.StateRootPath(ctx, env, cwd), env); !ok || bound != check.Value.Pane {
			return nil, "this background job is not bound to a terminal (soho bind)"
		}
	}
	info, err := hcbackend.Inspect(env, check.Value.Pane)
	if err != nil || info.State != "live" || info.CreatedMS <= 0 {
		return nil, "the terminal of HC_TERMINAL_ID could not be read"
	}
	return &callerTerminal{address: info.Address, createdMS: info.CreatedMS}, ""
}

// registered reports whether this terminal registered the row. Core can give
// the address of a closed terminal to a new one, so the row must also be from
// this terminal's life: not older than its creation, compared in the whole
// seconds that the row keeps.
func (t *callerTerminal) registered(row core.CopyRow) bool {
	if t == nil || row.Pane != t.address {
		return false
	}
	created, err := time.Parse(copiesTimeLayout, row.Created)
	return err == nil && created.Unix() >= t.createdMS/1000
}

// canonicalCopyPath is the registry spelling of a requested path, resolved
// the way copies add resolves the path it registers (SOH-464): a path that
// is itself a symlink has none, since add refuses a symlink as the copy and a
// link named like a copy must never redirect a release to its target;
// otherwise filepath.EvalSymlinks of the whole path, exactly the value add
// stores, so `link/../copy`, `copy/.` and `copy/inner/..` name the row add
// wrote. A copy that is already gone cannot be resolved whole; its parent is
// then cut from the text as typed, before any cleaning, resolved, and joined
// with the last element, which may not be "." or "..". A parent that cannot
// be resolved has no canonical form.
func canonicalCopyPath(path string) (string, bool) {
	if isFinalSymlink(path) {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, true
	}
	trimmed := withoutTrailingSeparators(path)
	volume := filepath.VolumeName(trimmed)
	cut := -1
	for i := len(trimmed) - 1; i >= len(volume); i-- {
		if os.IsPathSeparator(trimmed[i]) {
			cut = i
			break
		}
	}
	if cut < 0 {
		return "", false
	}
	base := trimmed[cut+1:]
	if base == "" || base == "." || base == ".." {
		return "", false
	}
	parentText := trimmed[:cut]
	if len(parentText) <= len(volume) {
		parentText = trimmed[:cut+1]
	}
	parent, err := filepath.EvalSymlinks(parentText)
	if err != nil {
		return "", false
	}
	return filepath.Join(parent, base), true
}
