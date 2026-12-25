package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// LargestCopiesShown is how many copies the list under disk pressure names.
const LargestCopiesShown = 5

// GoCacheWarnBytes is the size over which the Go build cache is named while
// the disk is under pressure.
const GoCacheWarnBytes = int64(10) << 30

const (
	largestCopiesHeader = "largest mutation copies on the low disk%s (all projects):"
	largestCopiesFooter = "soho does not remove a copy of another project: ask its owner, or check it and remove it by hand"
)

// PrintableText is text from a marker or a registry made safe to print:
// every control or invisible character becomes its escape.
func PrintableText(value string) string {
	var out strings.Builder
	for _, r := range value {
		if strconv.IsPrint(r) {
			out.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRuneToASCII(r)
		out.WriteString(quoted[1 : len(quoted)-1])
	}
	return out.String()
}

// MarkerField is PrintableText for a value that shares its line with others:
// one with a space or a quote is quoted, so that it cannot look like two.
func MarkerField(value string) string {
	if strings.ContainsAny(value, ` "`) {
		return strconv.Quote(value)
	}
	return PrintableText(value)
}

// CopyReleaseCommand is the command that releases the copy at path, ready to
// paste: a path with other than plain characters is quoted.
func CopyReleaseCommand(path string) string {
	shown := PrintableText(path)
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(`/._-+:@%,=\`, r)
	}
	if strings.ContainsFunc(shown, func(r rune) bool { return !plain(r) }) {
		shown = "'" + strings.ReplaceAll(shown, "'", `'\''`) + "'"
	}
	return "soho copies release " + shown
}

// CopyOwner is who a copy belongs to, as far as its registry line and its
// marker tell. An empty field is not known.
type CopyOwner struct {
	Project  string
	Source   string
	Worker   string
	Terminal string
	Parent   string
}

func knownOwnerField(value string) string {
	if value == "-" || value == "unverified" {
		return ""
	}
	return value
}

// ReadCopyOwner reads the marker beside the copy. row, when the copy is
// registered here, wins over the marker for the fields that it has.
func ReadCopyOwner(path string, row *CopyRow) CopyOwner {
	var owner CopyOwner
	if marker, ok := ReadCopyOriginMarkerFull(path + ".soho-origin"); ok {
		owner = CopyOwner{Project: marker.Project, Source: marker.Source, Worker: knownOwnerField(marker.Worker), Terminal: knownOwnerField(marker.Terminal)}
	}
	if row != nil {
		for _, field := range []struct {
			to   *string
			from string
		}{{&owner.Source, row.Source}, {&owner.Worker, row.Owner}, {&owner.Terminal, row.Pane}} {
			if value := knownOwnerField(field.from); value != "" {
				*field.to = value
			}
		}
	}
	return owner
}

// Fields prints the owner. project= shows only when the source is not the
// main checkout of the project (a worktree), and parent= only when known.
func (o CopyOwner) Fields() string {
	show := func(value string) string {
		if value == "" {
			return "unknown"
		}
		return MarkerField(value)
	}
	text := fmt.Sprintf("source=%s  worker=%s  terminal=%s", show(o.Source), show(o.Worker), show(o.Terminal))
	if o.Parent != "" {
		text += "  parent=" + show(o.Parent)
	}
	if o.Project != "" && o.Project != o.Source && o.Project != filepath.Join(o.Source, ".git") {
		text += "  project=" + show(o.Project)
	}
	return text
}

// CopyParents gives the parent of a terminal from one listing of the
// machine, read at the first question. Only native Core has parents; a
// failed listing, or a terminal that is not in it, gives "".
func CopyParents(env platform.Env, svc transport.Services) func(string) string {
	var parents map[string]string
	return func(terminal string) string {
		if terminal == "" || env.Get("SOHO_TRANSPORT") != "hc" || svc.Runtime == nil {
			return ""
		}
		if parents == nil {
			parents = map[string]string{}
			reply := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: 5 * time.Second})
			if reply.Err == nil && reply.Valid {
				for _, listed := range reply.Value {
					if listed.ParentKnown {
						parents[listed.PaneID] = listed.Parent
					}
				}
			}
		}
		return parents[terminal]
	}
}

// LowDisks is the devices, among the ones of the state folder and of the
// copies folder, that are under the warning limit of disk space, each with
// that folder.
type LowDisks map[string]string

// Holds reports whether path is on one of the devices.
func (d LowDisks) Holds(path string) bool {
	device, ok := platform.DiskDevice(path)
	return ok && d[device] != ""
}

// header is the first line of the list. It names every low disk but the one
// of pressureFolder, which the pressure line of the same command names.
func (d LowDisks) header(pressureFolder string) string {
	pressureDevice, _ := CopiesDevice(pressureFolder)
	folders := []string{}
	for device, folder := range d {
		if device != pressureDevice {
			folders = append(folders, PrintableText(folder))
		}
	}
	sort.Strings(folders)
	named := ""
	if len(folders) > 0 {
		named = " of " + strings.Join(folders, " and of ")
		if len(folders) < len(d) {
			named = "s, with the one" + named
		}
	}
	return fmt.Sprintf(largestCopiesHeader, named)
}

// CopiesLowDisks applies the limits of the pressure warning. It prints
// nothing: the pressure line of the same command already reports an invalid
// value.
func CopiesLowDisks(ctx *Config, env platform.Env, stateDir string) LowDisks {
	limit := pressureDiskDefault
	if raw := Cfg(ctx, pressureDiskKey, "", env); decimalRE.MatchString(raw) {
		if value, err := strconv.Atoi(raw); err == nil {
			limit = value
		}
	}
	floor := int64(pressureDiskFloorDefault) * pressureGiB
	if value, ok := pressureDiskFloorValue(Cfg(ctx, pressureDiskFloorKey, "", env)); ok {
		floor = value * pressureGiB
	}
	folders := []string{stateDir}
	if parent, _, err := CopiesParent(ctx, env, ""); err == nil {
		folders = append(folders, parent)
	}
	low, sampled := LowDisks{}, map[string]bool{}
	for _, folder := range folders {
		device, known := CopiesDevice(folder)
		if !known || sampled[device] {
			continue
		}
		sampled[device] = true
		if free, total, ok := platform.DiskFree(folder); ok && total > 0 && DiskUnderPressure(free, free*100/total, limit, floor) {
			low[device] = folder
		}
	}
	return low
}

// ListedCopy is one copy on a low disk.
type ListedCopy struct {
	Path        string
	Age         time.Duration
	Row         *CopyRow
	ThisProject bool
	Size        CopySize
}

// CopiesOnLowDisks finds the copies of all projects on the low disks: the
// registered ones of rows, wherever they are, and every soho-mutation-*
// folder of dirs. project is the git folder of the current project, "" when
// not known. A copy found in both ways is listed once.
func CopiesOnLowDisks(low LowDisks, dirs []string, rows []CopyRow, project string, now time.Time) []ListedCopy {
	out := []ListedCopy{}
	seen := map[string]bool{}
	for i := range rows {
		row := rows[i]
		info, err := os.Stat(row.Path)
		if err != nil || !info.IsDir() {
			continue
		}
		resolved, err := filepath.EvalSymlinks(row.Path)
		if err != nil || seen[resolved] {
			continue
		}
		seen[resolved] = true
		if !low.Holds(row.Path) {
			continue
		}
		age := now.Sub(info.ModTime())
		if created, err := time.Parse(time.RFC3339, row.Created); err == nil {
			age = now.Sub(created)
		}
		out = append(out, ListedCopy{Path: row.Path, Age: max(age, 0), Row: &row, ThisProject: true})
	}
	VisitCopyScanEntries(dirs, func(path, resolved string, info os.FileInfo) bool {
		if seen[resolved] {
			return true
		}
		seen[resolved] = true
		if low.Holds(path) {
			marker, _, ok := ReadCopyOriginMarker(path + ".soho-origin")
			out = append(out, ListedCopy{Path: path, Age: max(now.Sub(info.ModTime()), 0), ThisProject: ok && SameCopyProject(marker, project)})
		}
		return true
	})
	return out
}

// SameCopyProject compares the project= of a marker with the current one.
func SameCopyProject(marker, current string) bool {
	if current == "" {
		return false
	}
	if platform.Current() == "win32" {
		return strings.EqualFold(marker, current)
	}
	return marker == current
}

// LowDiskReport measures the copies and the Go build cache together, under
// the deadline of ctx, and returns the lines to print. The sizes are left in
// copies. No copy gives no list; a cache on another disk, not over the limit,
// or not proved over it, gives no line. pressureFolder is the folder whose
// disk the pressure line of the command names.
func LowDiskReport(ctx context.Context, measure func(context.Context, string) (int64, bool), low LowDisks, pressureFolder string, copies []ListedCopy, parents func(string) string, env platform.Env) []string {
	cache := GoCacheDir(env)
	// The walk does not follow a link at its root, so it gets the folder that
	// a linked cache leads to.
	resolved, err := filepath.EvalSymlinks(cache)
	if cache == "" || err != nil || !low.Holds(resolved) {
		resolved = ""
	}
	// The cache goes first, so that many copies do not take its time.
	paths := []string{resolved}
	for _, entry := range copies {
		paths = append(paths, entry.Path)
	}
	var cacheSize CopySize
	MeasureCopies(ctx, measure, paths, func(i int, size CopySize) {
		if i == 0 {
			cacheSize = size
			return
		}
		copies[i-1].Size = size
	})
	lines := largestCopiesLines(low.header(pressureFolder), copies, parents)
	if cacheSize.Bytes > GoCacheWarnBytes {
		lines = append(lines, fmt.Sprintf("Go build cache: %s in %s; 'go clean -cache' empties it for every project (soho never runs it)", cacheSize, PrintableText(cache)))
	}
	return lines
}

func largestCopiesLines(header string, copies []ListedCopy, parents func(string) string) []string {
	present := make([]ListedCopy, 0, len(copies))
	partial := 0
	for _, entry := range copies {
		// A copy removed during the walk is not on the disk any more.
		if _, err := os.Lstat(entry.Path); os.IsNotExist(err) {
			continue
		}
		if entry.Size.Partial {
			partial++
		}
		present = append(present, entry)
	}
	if len(present) == 0 {
		return nil
	}
	sort.SliceStable(present, func(i, j int) bool {
		a, b := present[i], present[j]
		if a.Size.Bytes != b.Size.Bytes {
			return a.Size.Bytes > b.Size.Bytes
		}
		if a.Size.Partial != b.Size.Partial {
			return b.Size.Partial
		}
		return a.Path < b.Path
	})
	lines := []string{header}
	for _, entry := range present[:min(LargestCopiesShown, len(present))] {
		label := "other project"
		owner := ReadCopyOwner(entry.Path, entry.Row)
		switch {
		case entry.ThisProject:
			label = "this project"
		case owner.Project == "":
			label = "unknown project"
		}
		owner.Parent = parents(owner.Terminal)
		lines = append(lines, fmt.Sprintf("  %s  %s  %s  age=%s  %s", entry.Size, PrintableText(entry.Path), label, HumanAge(entry.Age), owner.Fields()))
	}
	if partial > 0 {
		lines = append(lines, fmt.Sprintf("  %d of %d sizes are partial (the time to measure ended, or a folder could not be read): a larger copy can be missing from this list", partial, len(present)))
	}
	return append(lines, largestCopiesFooter)
}

// HumanAge renders an age for the copies, gc and doctor output: 0m, 3h, 2d.
func HumanAge(d time.Duration) string {
	if d < time.Minute {
		return "0m"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int64(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int64(d.Hours()))
	}
	return fmt.Sprintf("%dd", int64(d.Hours())/24)
}

// GoCacheDir is the folder of the Go build cache: GOCACHE, or the default
// folder of the system for Go. It never starts go, so a GOCACHE that only
// `go env -w` recorded is not seen. "" is no cache (GOCACHE=off) or a folder
// that cannot be told.
func GoCacheDir(env platform.Env) string {
	if dir := env.Get("GOCACHE"); dir != "" {
		if !filepath.IsAbs(dir) {
			return ""
		}
		return dir
	}
	base := ""
	switch platform.Current() {
	case "win32":
		base = env.Get("LocalAppData")
		if base == "" {
			base = env.Get("LOCALAPPDATA")
		}
	case "darwin":
		if home := env.Get("HOME"); home != "" {
			base = filepath.Join(home, "Library", "Caches")
		}
	default:
		base = env.Get("XDG_CACHE_HOME")
		if base == "" && env.Get("HOME") != "" {
			base = filepath.Join(env.Get("HOME"), ".cache")
		}
	}
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, "go-build")
}
