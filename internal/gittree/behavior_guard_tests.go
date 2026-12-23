package gittree

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// guardTestContext is the context size that makes one Git patch carry the
// whole file. A patch is refused past guardPatchLimit bytes, so no admitted
// file has more lines than this.
const guardTestContext = guardPatchLimit

// guardTestChange is one disabled or removed test: oldLine for a removed
// declaration, newLine for an added skip, and zero for the other one. It keeps
// no name and no line text.
type guardTestChange struct {
	path     string
	oldLine  int
	newLine  int
	category guardCategory
}

// line is the line a disclosure must name.
func (c guardTestChange) line() int {
	if c.category == guardTestSkipped {
		return c.newLine
	}
	return c.oldLine
}

// auditGuardTests runs collectGuardTests in half of the time the audit has
// left. An unavailable collection is no change at all, and false.
func auditGuardTests(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]guardTestChange, bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Until(deadline)/2)
	defer cancel()
	return collectGuardTests(ctx, env, baseline)
}

// undisclosedGuardTests keeps the changes that no citation names by exact path
// and line.
func undisclosedGuardTests(changes []guardTestChange, citations []reportscan.BehaviorChangeCitation) []guardTestChange {
	var out []guardTestChange
	for _, change := range changes {
		if !guardDisclosed(change.path, change.line(), citations) {
			out = append(out, change)
		}
	}
	return out
}

// collectGuardTests lists the tests that the change disabled or removed, from
// the same verified baseline as the guard batch and with its caps: at most
// guardBatchMaxPaths test files, guardPatchLimit bytes for each patch and
// guardBatchMaxRemovals changes. Past a cap, after a failed read or after the
// deadline it is unavailable, never a prefix.
//
// Each changed test file is read once, as one patch with the whole file as
// context, so the scan sees both sides with their comments and split
// declarations. Paths already dirty at dispatch give no change, as in the guard
// audit. They still count as the destination of a move.
//
// A removed name that another file of the change adds is a moved test. Tracked
// files are compared first; untracked files are read only while a removal is
// still unexplained. When one of those reads is cut or refused, the move cannot
// be excluded, so the removals left are dropped and the skips stay.
//
// The names are compared, not the tests: when two files each lose a test of one
// name and the change adds that name once, neither is reported, because nothing
// tells which of them moved.
//
// A skip is paired by the test that holds it: with the skips the same test had
// before, in this file or in the one it came from. Their number and their kind
// count, not their text, so a new reason, a formatter or another condition is
// silent. A skip that now runs always, or covers the whole test, and pairs only
// with a conditional or partial one is reported. When the end of the test cannot
// be told on one of the sides, nothing is reported about its skips. A skip on a test that is new in the change is silent: no
// file loses a test of that name, so nothing got weaker. A suite or class with
// only new tests is the same, and so is a helper in a file that is new. A skipped
// suite or class pairs by its name and the names around it; a renamed one keeps
// its skip. The other skips that belong to no test pair by text, also with a
// test that lost the same line to a helper. .only is always reported.
//
// The reads are not one snapshot. When there is something to report, the
// inventory and, when it was used, the list of untracked files are taken again,
// and a difference in the test files makes the audit unavailable. A rewrite between the two that
// keeps the line counts of every file is not seen.
func collectGuardTests(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]guardTestChange, bool) {
	inventory, ok := guardTestInventory(ctx, env, baseline)
	if !ok {
		return nil, false
	}
	entries, err := parseGuardNumstat(inventory)
	if err != nil {
		return nil, false
	}
	paths, dirty := guardTestPaths(entries, baseline.dirty)
	if len(paths) > guardBatchMaxPaths {
		return nil, false
	}
	files, ok := readGuardTestFiles(ctx, env, baseline, paths)
	if !ok {
		return nil, false
	}
	tests := newChangedTests(files)
	proven := true
	if tests.unexplainedRemoval(files) || tests.skippedNewTest(files) {
		var others []guardTestFile
		if len(dirty) <= guardBatchMaxPaths {
			others, proven = readGuardTestFiles(ctx, env, baseline, dirty)
		} else {
			proven = false
		}
		if proven {
			tests.add(others)
		}
	}
	var disabled []guardTestChange
	untracked, listed := "", false
	if proven && tests.unexplainedRemoval(files) {
		if untracked, proven = guardUntracked(ctx, env, baseline.worktree); proven {
			listed = true
			disabled, proven = tests.addUntracked(ctx, baseline, files, untracked)
		}
	}
	changes := append(tests.changes(files, proven), disabled...)
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].path < changes[j].path })
	if len(changes) > guardBatchMaxRemovals || ctx.Err() != nil {
		return nil, false
	}
	if len(changes) == 0 {
		return changes, true
	}
	if again, ok := guardTestInventory(ctx, env, baseline); !ok || !sameTestFiles(again, inventory) {
		return nil, false
	}
	if listed {
		if again, ok := guardUntracked(ctx, env, baseline.worktree); !ok || !sameTestFiles(again, untracked) {
			return nil, false
		}
	}
	return changes, true
}

// sameTestFiles compares the entries of two raw lists that name test files. Any
// other file of a shared worktree may change during the audit. An entry of the
// inventory has its path after the last of its two counts.
func sameTestFiles(a, b string) bool {
	tests := func(list string) []string {
		return slices.DeleteFunc(strings.Split(list, "\x00"), func(entry string) bool {
			relPath := entry
			if fields := strings.SplitN(entry, "\t", 3); len(fields) == 3 {
				relPath = fields[2]
			}
			return testLanguageOf(relPath) == nil
		})
	}
	return slices.Equal(tests(a), tests(b))
}

// guardTestInventory is the raw numstat of the change, read whole.
func guardTestInventory(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) (string, bool) {
	capture, ok := captureGuardNumstat(ctx, env, baseline)
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return "", false
	}
	return capture.data, true
}

// guardUntracked is the raw list of the untracked files that Git does not
// ignore, read whole.
func guardUntracked(ctx context.Context, env platform.Env, worktree string) (string, bool) {
	capture, ok := captureGuardCommand(ctx, env, []string{
		"-C", worktree,
		"--no-pager",
		"-c", "core.fsmonitor=false",
		"ls-files", "--others", "--exclude-standard", "-z", "--",
	})
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return "", false
	}
	if capture.data != "" && !strings.HasSuffix(capture.data, "\x00") {
		return "", false
	}
	return capture.data, true
}

// guardTestPaths splits the text entries that are test code into the files the
// task answers for and the files dirty at dispatch, that only tell where a moved
// test went or came from. An addition-only file and a deleted file both qualify. Both lists
// are sorted by literal path.
func guardTestPaths(entries []guardNumstatEntry, dirty []string) (paths, others []string) {
	excluded := make(map[string]bool, len(dirty))
	for _, name := range dirty {
		excluded[name] = true
	}
	for _, entry := range entries {
		if entry.binary || entry.added+entry.deleted == 0 || testLanguageOf(entry.path) == nil {
			continue
		}
		if !excluded[entry.path] {
			paths = append(paths, entry.path)
		} else {
			others = append(others, entry.path)
		}
	}
	sort.Strings(paths)
	sort.Strings(others)
	return paths, others
}

// guardTestFile is the comparison of one file with itself. removed and added
// are the declarations that found no partner in the file. skips are the lines
// that disable a test that stayed. loose and lostLoose are the skips of no test
// that only one side has, and settled the ones of a suite that was in the file
// before without its skip, so they came from nowhere else. decls are the declarations of the new side in source
// order, and stayed tells which of them found a partner. fresh marks a file that
// did not exist before.
type guardTestFile struct {
	path      string
	removed   []testDecl
	added     []testDecl
	skips     []int
	loose     []testSkip
	lostLoose []testSkip
	decls     []testDecl
	stayed    []bool
	settled   []testSkip
	fresh     bool
}

// guardTestReaders is how many Git children read test files at the same time.
// One process for each file, in turn, would spend the budget on starting Git.
const guardTestReaders = 4

// readGuardTestFiles reads the files in the order of paths. One refused read
// refuses all of them, and no further child starts after it.
func readGuardTestFiles(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, paths []string) ([]guardTestFile, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	files := make([]guardTestFile, len(paths))
	var next atomic.Int64
	var refused atomic.Bool
	var readers sync.WaitGroup
	for range min(guardTestReaders, len(paths)) {
		readers.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				file, ok := readGuardTestFile(ctx, env, baseline, paths[i])
				if !ok {
					refused.Store(true)
					cancel()
					return
				}
				files[i] = file
			}
		})
	}
	readers.Wait()
	return files, !refused.Load()
}

// readGuardTestFile reads one whole-file patch and compares its two sides.
func readGuardTestFile(ctx context.Context, env platform.Env, baseline guardDispatchBaseline, relPath string) (guardTestFile, bool) {
	if ctx.Err() != nil {
		return guardTestFile{}, false
	}
	capture, ok := captureGuardCommand(ctx, env, guardPatchArgs(baseline.worktree, baseline.base, relPath, guardTestContext))
	if !ok || capture.waitErr != nil || capture.readErr != nil || capture.over || ctx.Err() != nil {
		return guardTestFile{}, false
	}
	before, after, ok := guardTestSides(relPath, capture.data)
	if !ok {
		return guardTestFile{}, false
	}
	return compareTestSides(ctx, relPath, before, after)
}

// testSide is one side of a changed file: its lines and, for each, the 1-based
// number of the same line on the other side, zero for a line that the patch
// removed (old side) or added (new side).
type testSide struct {
	lines []string
	peers []int
}

// guardTestSides rebuilds both sides of a file from a patch that carries the
// whole file. A patch the parser refuses, a binary one, or one with a gap
// between its hunks is not evidence.
func guardTestSides(relPath, patch string) (before, after testSide, ok bool) {
	whole := true
	peer := func(marker byte, other int) int {
		if marker != ' ' {
			return 0
		}
		return other
	}
	p := guardPatchParser{relPath: relPath}
	p.onLine = func(marker byte, oldLine, newLine int, content string) {
		if marker != '+' {
			whole = whole && oldLine == len(before.lines)+1
			before.lines = append(before.lines, content)
			before.peers = append(before.peers, peer(marker, newLine))
		}
		if marker != '-' {
			whole = whole && newLine == len(after.lines)+1
			after.lines = append(after.lines, content)
			after.peers = append(after.peers, peer(marker, oldLine))
		}
	}
	if err := p.parse(patch); err != nil || p.binary || !whole {
		return testSide{}, testSide{}, false
	}
	return before, after, true
}

// compareTestSides pairs the tests of one file by declared name, one old for
// one new: first the declarations on a line that both sides share, then the rest
// in order. When fewer remain, the later ones are reported. It stops with false
// when the context ends.
func compareTestSides(ctx context.Context, relPath string, before, after testSide) (guardTestFile, bool) {
	oldScan := scanTestSource(relPath, before.lines)
	newScan := scanTestSource(relPath, after.lines)
	file := guardTestFile{path: relPath, decls: newScan.decls, stayed: make([]bool, len(newScan.decls)), fresh: len(before.lines) == 0}

	type place struct {
		name string
		line int
	}
	at := map[place]int{}
	for i, decl := range newScan.decls {
		at[place{decl.name, decl.last}] = i
	}
	partner := make([]int, len(oldScan.decls))
	for i, decl := range oldScan.decls {
		partner[i] = -1
		if j, ok := at[place{decl.name, before.peers[decl.last-1]}]; ok && !file.stayed[j] {
			partner[i], file.stayed[j] = j, true
		}
	}
	free := map[string][]int{}
	for j, decl := range newScan.decls {
		if !file.stayed[j] {
			free[decl.name] = append(free[decl.name], j)
		}
	}
	var freed []testSkip
	for i, decl := range oldScan.decls {
		if ctx.Err() != nil {
			return guardTestFile{}, false
		}
		if partner[i] < 0 && len(free[decl.name]) > 0 {
			partner[i] = free[decl.name][0]
			free[decl.name] = free[decl.name][1:]
			file.stayed[partner[i]] = true
		}
		if partner[i] < 0 {
			file.removed = append(file.removed, decl)
			freed = append(freed, decl.skips...)
			continue
		}
		now := newScan.decls[partner[i]]
		freed = append(freed, goneTexts(decl.skips, now.skips)...)
		if decl.unsure || now.unsure {
			continue
		}
		for _, skip := range gainedSkips(now.skips, decl.skips, before.peers) {
			file.skips = append(file.skips, skip.line)
		}
	}
	for j, decl := range newScan.decls {
		if !file.stayed[j] {
			file.added = append(file.added, decl)
		}
	}
	file.loose, file.settled, file.lostLoose = compareLooseSkips(oldScan, newScan, before, after)
	file.loose = pulledOutSkips(file.loose, append(freed, oldScan.doubt...))
	return file, ctx.Err() == nil
}

// gainedSkips lists the skips by which now exceeds before, two states of one
// test. They pair inside their kind: first the ones on a shared line, then the
// same text, then the rest in order. A conditional skip that is left may take
// the place of one that ran always, because the test got no weaker; the other
// way round is a gain. peers maps the lines of before, and is nil when the test
// came from another file.
func gainedSkips(now, before []testSkip, peers []int) []testSkip {
	if len(now) == 0 {
		return nil
	}
	type line struct {
		kind skipKind
		n    int
	}
	type text struct {
		kind skipKind
		s    string
	}
	lines, texts := map[line]int{}, map[text]int{}
	for _, skip := range now {
		lines[line{skip.kind, skip.line}]++
	}
	shared := map[line]int{}
	var spare [skipKinds]int
	for _, old := range before {
		if peers != nil && peers[old.line-1] != 0 {
			if at := (line{old.kind, peers[old.line-1]}); lines[at] > 0 {
				lines[at]--
				shared[at]++
				continue
			}
		}
		texts[text{old.kind, old.text}]++
		spare[old.kind]++
	}
	left := slices.DeleteFunc(slices.Clone(now), func(skip testSkip) bool {
		at := line{skip.kind, skip.line}
		if shared[at] == 0 {
			return false
		}
		shared[at]--
		return true
	})
	left = slices.DeleteFunc(left, func(skip testSkip) bool {
		same := text{skip.kind, skip.text}
		if texts[same] == 0 {
			return false
		}
		texts[same]--
		spare[skip.kind]--
		return true
	})
	pair := func(from, to skipKind) {
		left = slices.DeleteFunc(left, func(skip testSkip) bool {
			if skip.kind != from || spare[to] == 0 {
				return false
			}
			spare[to]--
			return true
		})
	}
	for kind := range skipKinds {
		pair(kind, kind)
	}
	pair(skipSometimes, skipAlways)
	return left
}

// goneTexts lists the skips of before whose text is not in now, one for one.
func goneTexts(before, now []testSkip) []testSkip {
	count := map[string]int{}
	for _, skip := range now {
		count[skip.text]++
	}
	return slices.DeleteFunc(slices.Clone(before), func(skip testSkip) bool {
		if count[skip.text] == 0 {
			return false
		}
		count[skip.text]--
		return true
	})
}

// compareLooseSkips compares the skips that no test holds. A suite or class
// pairs by its key. What is left pairs again when it was only renamed: the old
// key is gone, the new one was not there, and the name is the same (it moved
// into another suite) or the place is. The other skips pair by their text, on
// the lines that the patch changed.
//
// Only a suite that left the file can carry its skip to another file, and only
// a suite that is new in the file can receive it; settled are the gains of the
// suites that were there.
func compareLooseSkips(oldScan, newScan testScan, before, after testSide) (gained, settled, lost []testSkip) {
	split := func(skips []testSkip, side testSide) (suites, others []testSkip) {
		for _, skip := range skips {
			if skip.key != 0 {
				suites = append(suites, skip)
			} else if side.peers[skip.line-1] == 0 {
				others = append(others, skip)
			}
		}
		return suites, others
	}
	oldSuites, oldOthers := split(oldScan.loose, before)
	newSuites, newOthers := split(newScan.loose, after)
	gained, lost = pairSkips(newOthers, oldOthers, looseKey)
	newSuites, oldSuites = pairSkips(newSuites, oldSuites, looseKey)

	known := func(suites []testSuite) map[uint64]bool {
		keys := map[uint64]bool{}
		for _, suite := range suites {
			keys[suite.key] = true
		}
		return keys
	}
	wasThere, isThere := known(oldScan.suites), known(newScan.suites)
	oldSuites = slices.DeleteFunc(oldSuites, func(skip testSkip) bool { return isThere[skip.key] })
	newSuites = slices.DeleteFunc(newSuites, func(skip testSkip) bool {
		if wasThere[skip.key] {
			settled = append(settled, skip)
		}
		return wasThere[skip.key]
	})
	newSuites, oldSuites = pairSkips(newSuites, oldSuites, func(skip testSkip) string { return skip.title })
	oldPlaces, newPlaces := sharedAbove(before, false), sharedAbove(after, true)
	for i := range oldSuites {
		oldSuites[i].place = oldPlaces[oldSuites[i].line]
	}
	for i := range newSuites {
		newSuites[i].place = newPlaces[newSuites[i].line]
	}
	newSuites, oldSuites = pairSkips(newSuites, oldSuites, func(skip testSkip) string { return strconv.Itoa(skip.place) })
	return append(gained, newSuites...), settled, append(lost, oldSuites...)
}

// sharedAbove gives, for each 1-based line, the new-side number of the closest
// line at or above it that both sides share. It names the place of a change.
func sharedAbove(side testSide, isNew bool) []int {
	places := make([]int, len(side.peers)+1)
	for i, peer := range side.peers {
		places[i+1] = places[i]
		if peer != 0 {
			if places[i+1] = peer; isNew {
				places[i+1] = i + 1
			}
		}
	}
	return places
}

// looseKey pairs a skip that no test holds: a suite by its identity, everything
// else by the text of the line.
func looseKey(skip testSkip) string {
	if skip.key != 0 {
		return "suite\x00" + strconv.FormatUint(skip.key, 16)
	}
	return "text\x00" + skip.text
}

// pairSkips compares two lists of loose skips key by key, as gainedSkips does
// for one test, and returns what only one of them has.
func pairSkips(now, before []testSkip, key func(testSkip) string) (gained, lost []testSkip) {
	group := func(skips []testSkip) map[string][]testSkip {
		groups := map[string][]testSkip{}
		for _, skip := range skips {
			groups[key(skip)] = append(groups[key(skip)], skip)
		}
		return groups
	}
	newGroups, oldGroups := group(now), group(before)
	for name, skips := range newGroups {
		gained = append(gained, gainedSkips(skips, oldGroups[name], nil)...)
	}
	for name, skips := range oldGroups {
		if extra := len(skips) - len(newGroups[name]); extra > 0 {
			lost = append(lost, skips[len(skips)-extra:]...)
		}
	}
	byOffset := func(a, b testSkip) int { return a.offset - b.offset }
	slices.SortStableFunc(gained, byOffset)
	slices.SortStableFunc(lost, byOffset)
	return gained, lost
}

// pulledOutSkips drops the skips of a helper that a test of the file had with
// the same text and no longer has: the condition moved out of the test. A skip
// of a suite, a class or the file is never one of them, because it reaches more
// tests, nor is one that lost its condition on the way.
func pulledOutSkips(loose, freed []testSkip) []testSkip {
	type form struct {
		kind skipKind
		text string
	}
	forms := map[form]int{}
	for _, skip := range freed {
		forms[form{skip.kind, skip.text}]++
	}
	return slices.DeleteFunc(loose, func(skip testSkip) bool {
		if skip.kind == skipFocus || skip.scopeEnd > 0 {
			return false
		}
		same := form{skip.kind, skip.text}
		if forms[same] == 0 && skip.kind == skipSometimes {
			same.kind = skipAlways
		}
		if forms[same] == 0 {
			return false
		}
		forms[same]--
		return true
	})
}

// changedTests is what the whole change did to the test names: the names that a
// file gained, and the skips that the tests a file lost had there. unsure are
// the lost names whose skips are not all known.
type changedTests struct {
	added  map[string]bool
	lost   map[string][]testSkip
	unsure map[string]bool
}

func newChangedTests(files []guardTestFile) *changedTests {
	tests := &changedTests{added: map[string]bool{}, lost: map[string][]testSkip{}, unsure: map[string]bool{}}
	tests.add(files)
	return tests
}

func (t *changedTests) add(files []guardTestFile) {
	for _, file := range files {
		for _, decl := range file.added {
			t.added[decl.name] = true
		}
		for _, decl := range file.removed {
			t.lost[decl.name] = append(t.lost[decl.name], decl.skips...)
			t.unsure[decl.name] = t.unsure[decl.name] || decl.unsure
		}
	}
}

// isNew reports a name that no file of the change loses.
func (t *changedTests) isNew(name string) bool {
	_, lost := t.lost[name]
	return !lost
}

// gained lists the skips that a test new in its file did not have where it came
// from: its focus only, when it is new in the change.
func (t *changedTests) gained(decl testDecl) []testSkip {
	if decl.unsure || t.unsure[decl.name] {
		return nil
	}
	skips := gainedSkips(decl.skips, t.lost[decl.name], nil)
	if t.isNew(decl.name) {
		skips = slices.DeleteFunc(skips, func(skip testSkip) bool { return skip.kind != skipFocus })
	}
	return skips
}

// unexplainedRemoval reports whether a removed name is still in no other file
// of the change.
func (t *changedTests) unexplainedRemoval(files []guardTestFile) bool {
	for _, file := range files {
		for _, decl := range file.removed {
			if !t.added[decl.name] {
				return true
			}
		}
	}
	return false
}

// skippedNewTest reports whether a skip depends on a test that looks new, so
// the files dirty at dispatch must say whether it came from one of them.
func (t *changedTests) skippedNewTest(files []guardTestFile) bool {
	for _, file := range files {
		for _, decl := range file.added {
			if len(decl.skips) > 0 && t.isNew(decl.name) {
				return true
			}
		}
		for _, skip := range file.loose {
			if skip.scopeEnd > 0 {
				return true
			}
		}
	}
	return false
}

// addUntracked adds the names declared in the untracked test files of a raw
// list. The files together stay inside guardPatchLimit bytes. False means that
// one file was not read whole: past a cap, unreadable, or not a regular file. A
// symlink is never followed.
//
// The changes are the tests that moved here and are disabled here, one for each
// test. A file that was already untracked at dispatch does not count, nor does a
// name that is also declared here without a new skip.
func (t *changedTests) addUntracked(ctx context.Context, baseline guardDispatchBaseline, files []guardTestFile, list string) ([]guardTestChange, bool) {
	moved := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.removed {
			if !t.added[decl.name] {
				moved[decl.name] = true
			}
		}
	}
	enabled := map[string]bool{}
	disabled := map[string]guardTestChange{}
	read, budget := 0, int64(guardPatchLimit)
	for _, relPath := range strings.Split(list, "\x00") {
		if relPath == "" || testLanguageOf(relPath) == nil {
			continue
		}
		if read++; read > guardBatchMaxPaths || ctx.Err() != nil || !validGuardRelativePath(relPath) {
			return nil, false
		}
		text, ok := readGuardUntracked(filepath.Join(baseline.worktree, filepath.FromSlash(relPath)), budget)
		if !ok {
			return nil, false
		}
		budget -= int64(len(text))
		atDispatch := untrackedAtDispatch(relPath, baseline.dirty)
		for _, decl := range scanTestSource(relPath, strings.Split(text, "\n")).decls {
			t.added[decl.name] = true
			if !moved[decl.name] {
				continue
			}
			gained := slices.DeleteFunc(t.gained(decl), func(skip testSkip) bool { return skip.kind == skipFocus })
			if len(gained) == 0 || atDispatch {
				enabled[decl.name] = true
			} else if _, found := disabled[decl.name]; !found {
				disabled[decl.name] = guardTestChange{path: relPath, newLine: gained[0].line, category: guardTestSkipped}
			}
		}
	}
	var changes []guardTestChange
	for name, change := range disabled {
		if !enabled[name] {
			changes = append(changes, change)
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		return a.path < b.path || a.path == b.path && a.newLine < b.newLine
	})
	return slices.Compact(changes), ctx.Err() == nil
}

// untrackedAtDispatch reports a file that the dispatch snapshot already held,
// by its own path or by the untracked directory that Git lists instead of it.
func untrackedAtDispatch(relPath string, dirty []string) bool {
	return slices.ContainsFunc(dirty, func(name string) bool {
		return name == relPath || strings.HasSuffix(name, "/") && strings.HasPrefix(relPath, name)
	})
}

// changes joins the files into the final list, in path order, with the removals
// of a file before its skips and one entry for each skipped line. A removal is
// reported only when no file of the change adds its name and every possible
// destination was read (proven).
func (t *changedTests) changes(files []guardTestFile, proven bool) []guardTestChange {
	var lost []testSkip
	for _, file := range files {
		lost = append(lost, file.lostLoose...)
	}
	changes := []guardTestChange{}
	for _, file := range files {
		for _, decl := range file.removed {
			if proven && !t.added[decl.name] {
				changes = append(changes, guardTestChange{path: file.path, oldLine: decl.line, category: guardTestRemoved})
			}
		}
		lines := slices.Clone(file.skips)
		for _, decl := range file.added {
			for _, skip := range t.gained(decl) {
				lines = append(lines, skip.line)
			}
		}
		var loose []testSkip
		loose, lost = pairSkips(file.loose, lost, looseKey)
		weakened := t.weakenedBefore(file)
		for _, skip := range append(loose, file.settled...) {
			if !newScope(file, skip, weakened) {
				lines = append(lines, skip.line)
			}
		}
		slices.Sort(lines)
		for _, line := range slices.Compact(lines) {
			changes = append(changes, guardTestChange{path: file.path, newLine: line, category: guardTestSkipped})
		}
	}
	return changes
}

// weakenedBefore counts, for each prefix of the declarations of a file, the
// tests that are not new in the change.
func (t *changedTests) weakenedBefore(file guardTestFile) []int {
	counts := make([]int, len(file.decls)+1)
	for i, decl := range file.decls {
		counts[i+1] = counts[i]
		if file.stayed[i] || !t.isNew(decl.name) {
			counts[i+1]++
		}
	}
	return counts
}

// newScope reports a skip outside the tests that weakens nothing: every test in
// its suite, class or file is new in the change. A file that did not exist needs
// no test there, so a new helper is silent with it.
func newScope(file guardTestFile, skip testSkip, weakened []int) bool {
	if skip.kind == skipFocus {
		return false
	}
	offset := func(end int) int {
		return sort.Search(len(file.decls), func(i int) bool { return file.decls[i].at >= end })
	}
	first, last := offset(skip.scopeFrom), offset(skip.scopeEnd)
	if last < first {
		last = first
	}
	return weakened[last] == weakened[first] && (last > first || file.fresh)
}

// readGuardUntracked reads one regular file of at most limit bytes, refusing a
// symlink in its last component.
func readGuardUntracked(file string, limit int64) (string, bool) {
	f, err := openGuardNoFollow(file)
	if errors.Is(err, errors.ErrUnsupported) {
		f, err = openGuardChecked(file)
	}
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", false
	}
	return string(data), true
}

// openGuardNoFollow is a seam: a system without an atomic no-follow open
// (Windows) answers errors.ErrUnsupported.
var openGuardNoFollow = platform.OpenRegularFileNoFollow

// openGuardChecked is the open of such a system: the name must be a regular
// file, and the opened file must be that same one.
func openGuardChecked(file string) (*os.File, error) {
	before, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, platform.ErrNotRegular
	}
	f, err := platform.OpenRegularFile(file)
	if err != nil {
		return nil, err
	}
	if opened, err := f.Stat(); err != nil || !os.SameFile(before, opened) {
		_ = f.Close()
		return nil, platform.ErrNotRegular
	}
	return f, nil
}

// guardPatchArgs is the read-only single-file diff of the guard collectors,
// with the given number of context lines.
func guardPatchArgs(tree, base, relPath string, contextLines int) []string {
	return []string{
		"--no-replace-objects",
		"-C", tree,
		"--literal-pathspecs",
		"--no-pager",
		"-c", "color.ui=false",
		"-c", "core.autocrlf=false",
		"diff",
		"--no-color",
		"--no-ext-diff",
		"--no-textconv",
		"--no-renames",
		"--ignore-submodules=all",
		"--inter-hunk-context=0",
		"-U" + strconv.Itoa(contextLines),
		base,
		"--",
		relPath,
	}
}
