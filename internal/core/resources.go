package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// The resource registries (SOH-581): tmp.tsv holds the task temporary
// directories under <project root>/.tmp/ and worktrees.tsv holds the
// worktrees under <project root>/.worktrees/ that soho created and this
// state directory's session registered. Both follow copies.tsv: one file
// per resource kind, a per-file exclusive-create lock next to it
// (lockRegistry), an atomic write and an upsert by path, so registering a
// path again never duplicates its line. A line whose path is outside the
// project's .tmp/ or .worktrees/ is never written, and a malformed or
// out-of-scope line on read is ignored with a warning and never used.
//
// The lock waits (CopiesLockTimeout) and then reports a
// *RegistryLockedError; there is no pending queue for these registries in
// this slice (the queue of DJA-323 is tied to the copy and process rows),
// so a registration that cannot take the lock fails with that error.

const (
	// tmpHeader and worktreesHeader are the first line of each registry.
	tmpHeader       = "path\towner\tpane\tcreated"
	worktreesHeader = "path\towner\tpane\tcreated\tbranch\tbase"

	// tmpLockName and worktreesLockName sit next to their registries: the
	// exclusive creation of each file is the inter-process lock of that
	// registry's transactions.
	tmpLockName       = "tmp.tsv.lock"
	worktreesLockName = "worktrees.tsv.lock"
)

// LockTmp takes the inter-process tmp.tsv lock; it returns the unlock
// function (defer it, it removes the lock) or a *RegistryLockedError.
func LockTmp(stateDir string) (func(), error) {
	return lockRegistry(stateDir, tmpLockName, "tmp")
}

// LockWorktrees takes the inter-process worktrees.tsv lock; it returns the
// unlock function or a *RegistryLockedError.
func LockWorktrees(stateDir string) (func(), error) {
	return lockRegistry(stateDir, worktreesLockName, "worktrees")
}

// TmpRow is one line of tmp.tsv: a task temporary directory under
// <project root>/.tmp/ and who made it.
type TmpRow struct {
	Path    string // the absolute directory, a direct child of <root>/.tmp/
	Owner   string // the roster name, or "-"
	Pane    string // the pane or terminal id, or "-"
	Created string // RFC 3339 UTC
}

func (r TmpRow) fields() []string { return []string{r.Path, r.Owner, r.Pane, r.Created} }

// WorktreeRow is one line of worktrees.tsv: a worktree under <project
// root>/.worktrees/ and who made it. Branch is the local branch the
// worktree is on, or "" when it is detached; Base is the ref it was
// created from, or "HEAD" when the command resolved the default.
type WorktreeRow struct {
	Path    string // the absolute directory, a direct child of <root>/.worktrees/
	Owner   string // the roster name, or "-"
	Pane    string // the pane or terminal id, or "-"
	Created string // RFC 3339 UTC
	Branch  string // the local branch, or "" for a detached worktree
	Base    string // the base ref, or "HEAD"
}

func (r WorktreeRow) fields() []string {
	return []string{r.Path, r.Owner, r.Pane, r.Created, r.Branch, r.Base}
}

// TmpFile returns the tmp registry path inside the state dir.
func TmpFile(stateDir string) string { return filepath.Join(stateDir, "tmp.tsv") }

// WorktreesFile returns the worktrees registry path inside the state dir.
func WorktreesFile(stateDir string) string { return filepath.Join(stateDir, "worktrees.tsv") }

// ResourceScopeDir is the directory a registry's paths must be strictly
// inside: <root>/.tmp/ for tmp.tsv and <root>/.worktrees/ for worktrees.tsv.
func ResourceScopeDir(kind, root string) (string, error) {
	switch kind {
	case "tmp":
		return filepath.Join(root, ".tmp"), nil
	case "worktree":
		return filepath.Join(root, ".worktrees"), nil
	}
	return "", fmt.Errorf("unknown resource kind %q", kind)
}

// pathInRegistryScope reports whether path is strictly inside scopeDir,
// compared by path component: scopeDir itself, a path above it and a
// spelling like <root>/.tmpx are outside.
func pathInRegistryScope(path, scopeDir string) bool {
	if !filepath.IsAbs(path) || scopeDir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(scopeDir), filepath.Clean(path))
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ReadTmps reads the tmp registry in file order. The header, the empty
// lines and every malformed line are skipped: a line that does not hold
// exactly the four fields, an empty path, a path that is not absolute or a
// path that is not strictly inside <root>/.tmp/ is ignored, and each
// ignored line comes back as one warning string naming the registry and
// the line; an ignored line is never a row and never used for a removal. A
// registry that does not exist yet reads as no rows.
func ReadTmps(stateDir, root string) ([]TmpRow, []string, error) {
	raw, err := platform.ReadTextFile(TmpFile(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []TmpRow{}, nil, nil
		}
		return nil, nil, err
	}
	scope := filepath.Join(root, ".tmp")
	rows := []TmpRow{}
	warnings := []string{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" || line == tmpHeader {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || fields[0] == "" {
			warnings = append(warnings, fmt.Sprintf("tmp.tsv: ignored the malformed line %q", line))
			continue
		}
		if !pathInRegistryScope(fields[0], scope) {
			warnings = append(warnings, fmt.Sprintf("tmp.tsv: ignored the line %q: its path is outside %s", fields[0], scope))
			continue
		}
		rows = append(rows, TmpRow{Path: fields[0], Owner: fields[1], Pane: fields[2], Created: fields[3]})
	}
	return rows, warnings, nil
}

// WriteTmps rewrites the tmp registry atomically (temporary file plus
// rename, like the other state files).
func WriteTmps(stateDir string, rows []TmpRow) error {
	lines := []string{tmpHeader}
	for _, row := range rows {
		lines = append(lines, strings.Join(row.fields(), "\t"))
	}
	return platform.AtomicWrite(TmpFile(stateDir), strings.Join(lines, "\n")+"\n")
}

// UpsertTmp records row under the tmp registry lock, replacing the line
// with the same path when it exists, so registering a path again never
// duplicates it. A row whose path is not strictly inside <root>/.tmp/ is
// refused with an error and nothing is written. The ignored lines of the
// read come back as warnings for the caller to print.
func UpsertTmp(stateDir, root string, row TmpRow) ([]string, error) {
	scope := filepath.Join(root, ".tmp")
	if !pathInRegistryScope(row.Path, scope) {
		return nil, fmt.Errorf("tmp: refusing to register %q: the path is outside %s", row.Path, scope)
	}
	unlock, err := LockTmp(stateDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, warnings, err := ReadTmps(stateDir, root)
	if err != nil {
		return nil, err
	}
	for i, existing := range rows {
		if existing.Path == row.Path {
			rows[i] = row
			return warnings, WriteTmps(stateDir, rows)
		}
	}
	return warnings, WriteTmps(stateDir, append(rows, row))
}

// ReadWorktrees reads the worktrees registry with the rule of ReadTmps:
// exactly the six fields, an absolute path strictly inside <root>/.worktrees/,
// and every other line ignored with one warning each.
func ReadWorktrees(stateDir, root string) ([]WorktreeRow, []string, error) {
	raw, err := platform.ReadTextFile(WorktreesFile(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []WorktreeRow{}, nil, nil
		}
		return nil, nil, err
	}
	scope := filepath.Join(root, ".worktrees")
	rows := []WorktreeRow{}
	warnings := []string{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" || line == worktreesHeader {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 6 || fields[0] == "" {
			warnings = append(warnings, fmt.Sprintf("worktrees.tsv: ignored the malformed line %q", line))
			continue
		}
		if !pathInRegistryScope(fields[0], scope) {
			warnings = append(warnings, fmt.Sprintf("worktrees.tsv: ignored the line %q: its path is outside %s", fields[0], scope))
			continue
		}
		rows = append(rows, WorktreeRow{Path: fields[0], Owner: fields[1], Pane: fields[2], Created: fields[3], Branch: fields[4], Base: fields[5]})
	}
	return rows, warnings, nil
}

// WriteWorktrees rewrites the worktrees registry atomically.
func WriteWorktrees(stateDir string, rows []WorktreeRow) error {
	lines := []string{worktreesHeader}
	for _, row := range rows {
		lines = append(lines, strings.Join(row.fields(), "\t"))
	}
	return platform.AtomicWrite(WorktreesFile(stateDir), strings.Join(lines, "\n")+"\n")
}

// UpsertWorktree records row under the worktrees registry lock, replacing
// the line with the same path when it exists. A row whose path is not
// strictly inside <root>/.worktrees/ is refused with an error and nothing
// is written. The ignored lines of the read come back as warnings.
func UpsertWorktree(stateDir, root string, row WorktreeRow) ([]string, error) {
	scope := filepath.Join(root, ".worktrees")
	if !pathInRegistryScope(row.Path, scope) {
		return nil, fmt.Errorf("worktree: refusing to register %q: the path is outside %s", row.Path, scope)
	}
	unlock, err := LockWorktrees(stateDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rows, warnings, err := ReadWorktrees(stateDir, root)
	if err != nil {
		return nil, err
	}
	for i, existing := range rows {
		if existing.Path == row.Path {
			rows[i] = row
			return warnings, WriteWorktrees(stateDir, rows)
		}
	}
	return warnings, WriteWorktrees(stateDir, append(rows, row))
}

// DropWorktrees re-reads the worktrees registry under its lock and
// rewrites it without the line whose path is path, keeping every other
// line, including lines added meanwhile and the ignored ones the rewrite
// leaves out. The caller finds path through a scoped read, so only a line
// inside <root>/.worktrees/ is ever dropped.
func DropWorktrees(stateDir, root, path string) error {
	unlock, err := LockWorktrees(stateDir)
	if err != nil {
		return err
	}
	defer unlock()
	rows, _, err := ReadWorktrees(stateDir, root)
	if err != nil {
		return err
	}
	out := make([]WorktreeRow, 0, len(rows))
	for _, row := range rows {
		if row.Path != path {
			out = append(out, row)
		}
	}
	return WriteWorktrees(stateDir, out)
}
