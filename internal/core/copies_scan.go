package core

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// UnregisteredCopy is a mutation directory absent from the supplied registry.
type UnregisteredCopy struct {
	Path string
	Age  time.Duration
}

// UnregisteredCopies shares gc's read-only directory and registry scan.
func UnregisteredCopies(dirs []string, rows []CopyRow, now time.Time, threshold time.Duration) []UnregisteredCopy {
	registered := map[string]bool{}
	for _, row := range rows {
		registered[row.Path] = true
		if resolved, err := filepath.EvalSymlinks(row.Path); err == nil {
			registered[resolved] = true
		}
	}
	var out []UnregisteredCopy
	VisitCopyScanEntries(dirs, func(path, resolved string, info os.FileInfo) bool {
		if registered[resolved] {
			return true
		}
		age := now.Sub(info.ModTime())
		if age <= threshold {
			return true
		}
		out = append(out, UnregisteredCopy{Path: path, Age: age})
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// VisitCopyScanEntries visits direct soho-mutation-* entries that resolve
// to directories. The callback receives the scanned path, resolved path
// and target metadata. Returning false stops the scan.
func VisitCopyScanEntries(dirs []string, visit func(path, resolved string, info os.FileInfo) bool) {
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "soho-mutation-") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				continue
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				continue
			}
			if !visit(path, resolved, info) {
				return
			}
		}
	}
}

// CopyOriginMarker is the attributions a copy's `.soho-origin` marker
// carries: the project (the source's git common dir), the source root, the
// creation time and, since SOH-553, the roster worker that made the copy
// and the terminal it ran in, and since the SOH-553 fix the workspace the
// copy registry resolved. A marker written by an earlier soho carries only
// the first three (or five); its missing optional lines read as "".
type CopyOriginMarker struct {
	Project   string
	Source    string
	Created   string
	Worker    string
	Terminal  string
	Workspace string
}

// ReadCopyOriginMarker validates the marker used by gc and doctor.
func ReadCopyOriginMarker(markerPath string) (project, source string, ok bool) {
	marker, ok := ReadCopyOriginMarkerFull(markerPath)
	if !ok {
		return "", "", false
	}
	return marker.Project, marker.Source, true
}

// ReadCopyOriginMarkerFull reads the whole marker. It is valid only when it
// is a regular file (not a symlink) holding the lines project=, source= and
// created= in that order, with non-empty project and source values, and at
// most one worker= line, one terminal= line and one workspace= line after
// them, in that writer order (SOH-553, SOH-553 fix); a marker without those
// lines is the earlier three-line form and reads with empty Worker,
// Terminal and Workspace. Anything else — missing, unreadable, an unknown
// line or an out-of-order one — reads as no origin marker, so a malformed
// marker never attributes a copy.
func ReadCopyOriginMarkerFull(markerPath string) (CopyOriginMarker, bool) {
	info, err := os.Lstat(markerPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return CopyOriginMarker{}, false
	}
	data, err := os.ReadFile(markerPath)
	if err != nil {
		return CopyOriginMarker{}, false
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 3 || len(lines) > 6 {
		return CopyOriginMarker{}, false
	}
	var marker CopyOriginMarker
	var p, q, r bool
	marker.Project, p = strings.CutPrefix(lines[0], "project=")
	marker.Source, q = strings.CutPrefix(lines[1], "source=")
	marker.Created, r = strings.CutPrefix(lines[2], "created=")
	if !p || !q || !r || marker.Project == "" || marker.Source == "" {
		return CopyOriginMarker{}, false
	}
	seenWorker, seenTerminal, seenWorkspace := false, false, false
	for _, line := range lines[3:] {
		value, isWorker := strings.CutPrefix(line, "worker=")
		if isWorker {
			if seenWorker || seenTerminal || seenWorkspace || value == "" {
				return CopyOriginMarker{}, false
			}
			seenWorker, marker.Worker = true, value
			continue
		}
		value, isTerminal := strings.CutPrefix(line, "terminal=")
		if isTerminal {
			if seenTerminal || seenWorkspace || value == "" {
				return CopyOriginMarker{}, false
			}
			seenTerminal, marker.Terminal = true, value
			continue
		}
		value, isWorkspace := strings.CutPrefix(line, "workspace=")
		if isWorkspace {
			if seenWorkspace || value == "" {
				return CopyOriginMarker{}, false
			}
			seenWorkspace, marker.Workspace = true, value
			continue
		}
		return CopyOriginMarker{}, false
	}
	if seenTerminal && !seenWorker {
		// worker= must come before terminal= (the writer's order).
		return CopyOriginMarker{}, false
	}
	if seenWorkspace && (!seenWorker || !seenTerminal) {
		// workspace= only follows worker= and terminal= (the writer's order).
		return CopyOriginMarker{}, false
	}
	return marker, true
}

// CopiesScanDirs returns gc's deduplicated temporary and configured roots.
func CopiesScanDirs(env platform.Env, cwd string) []string {
	tmp := env.Get("TMPDIR")
	if tmp == "" {
		tmp = os.TempDir()
	}
	dirs := []string{filepath.Clean(tmp)}
	ctx := LoadConfig(env, cwd)
	configured, set, err := CopiesParent(&ctx, env, cwd)
	if err != nil || !set {
		return dirs
	}
	configured = filepath.Clean(configured)
	if configured == dirs[0] {
		return dirs
	}
	if a, e := os.Stat(dirs[0]); e == nil {
		if b, e := os.Stat(configured); e == nil && os.SameFile(a, b) {
			return dirs
		}
	}
	return append(dirs, configured)
}
