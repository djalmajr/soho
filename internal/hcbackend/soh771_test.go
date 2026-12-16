package hcbackend

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-771: the three P3 findings of the SOH-770 review. F1: a declared
// directory holding a hard-linked file (or a symlink) refuses whole.
// F2: the non-NFC refusal is the generated-table check of settled
// decision 2, so the Devanagari and Bengali nukta spellings the
// principal-blocks heuristic missed refuse in both spellings. F3:
// discriminating tests for the os.SameFile identity fallback and the
// fold-overlap branch, which the Soh770 suite survived mutants of.
// Like the Soh770 tests these drive the real backend.Start against
// the fake Core unless noted, and skip when the volume does not fold
// a variant pair onto the same file.

func TestSoh771RefusesDirHoldingHardLinkedFile(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	dir := filepath.Join(f.worktree, "acceptance")
	real := filepath.Join(dir, "script.sh")
	soh623Write(t, real)
	mkdirAll(t, filepath.Join(f.worktree, "gate"))
	if err := os.Link(real, filepath.Join(f.worktree, "gate", "alias.sh")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if _, linked := platform.HardlinkIdentity(info); !linked {
		t.Skip("filesystem does not report the second link")
	}
	rep, conn := soh623Launch(t, f, []string{dir})
	soh623Refused(t, rep, conn)
}

func TestSoh771AdmitsDirWithPlainFiles(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	dir := filepath.Join(f.worktree, "acceptance")
	soh623Write(t, filepath.Join(dir, "a.txt"))
	soh623Write(t, filepath.Join(dir, "nested", "b.txt"))
	rep, conn := soh623Launch(t, f, []string{dir})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	count := 0
	for i, token := range tokens {
		if token == "--map" && i+1 < len(tokens) && tokens[i+1] == dir {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("--map %s appears %d times in %q", dir, count, tokens)
	}
}

func TestSoh771RefusesDirHoldingSymlink(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	dir := filepath.Join(f.worktree, "acceptance")
	target := filepath.Join(f.worktree, "gate", "script.sh")
	soh623Write(t, target)
	mkdirAll(t, dir)
	if err := os.Symlink(target, filepath.Join(dir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	rep, conn := soh623Launch(t, f, []string{dir})
	soh623Refused(t, rep, conn)
}

func TestSoh771RefusesDirPastEntryBound(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	dir := filepath.Join(f.worktree, "acceptance")
	mkdirAll(t, dir)
	for i := range jailMaxReadOnlyDirEntries + 1 {
		path := filepath.Join(dir, fmt.Sprintf("f%05d.txt", i))
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, conn := soh623Launch(t, f, []string{dir})
	soh623Refused(t, rep, conn)
}

func TestSoh771RefusesNuktaSpellings(t *testing.T) {
	skipUnlessDarwinJail(t)
	cases := []struct {
		name    string
		single  rune
		letters []rune
	}{
		{"devanagari-qa", '\u0958', []rune{'\u0915', '\u093c'}},
		{"bengali-yya", '\u09df', []rune{'\u09af', '\u09bc'}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newJailFixture(t)
			gate := filepath.Join(f.worktree, "gate")
			single := filepath.Join(gate, "x"+string(tc.single)+".txt")
			sequence := filepath.Join(gate, "x"+string(tc.letters)+".txt")
			soh623Write(t, single)
			if !soh770SameFile(t, single, sequence) {
				t.Skip("filesystem is normalization-sensitive")
			}
			for _, spelling := range []string{sequence, single} {
				rep, conn := soh623Launch(t, f, []string{spelling})
				soh623Refused(t, rep, conn)
			}
		})
	}
}

func TestSoh771AdmitsASCIIAndVariationSelectorPaths(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	plain := filepath.Join(f.worktree, "gate", "plain.txt")
	selector := filepath.Join(f.worktree, "gate", "heart\u2764\ufe0f.txt")
	soh623Write(t, plain)
	soh623Write(t, selector)
	rep, conn := soh623Launch(t, f, []string{plain, selector})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() == 0 {
		t.Fatal("ASCII/variation-selector read-only path never reached terminal.run")
	}
}

func TestSoh771RefusesFoldMissDuplicates(t *testing.T) {
	skipUnlessDarwinJail(t)
	cases := []struct {
		name    string
		real    string
		variant string
	}{
		{"sharp-s", "x\u00df.txt", "xss.txt"},
		{"ligature-ff", "x\ufb00.txt", "xff.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newJailFixture(t)
			real := filepath.Join(f.worktree, "gate", tc.real)
			variant := filepath.Join(f.worktree, "gate", tc.variant)
			soh623Write(t, real)
			if jailFoldKey(real) == jailFoldKey(variant) {
				t.Skip("fold key already folds this pair; the SameFile fallback is not exercised")
			}
			if !soh770SameFile(t, real, variant) {
				t.Skip("filesystem does not fold this pair onto the same file")
			}
			rep, conn := soh623Launch(t, f, []string{real, variant})
			soh623Refused(t, rep, conn)
		})
	}
}

// TestSoh771ZeroCCCPairTableIsSortedAndComplete is the correction
// round for the SOH-771 review: F2 (the pair table was emitted in
// composite order, so the binary search missed 15 of 59 entries) and
// F1 (no test discriminated the zero-ccc pair branch). It asserts the
// table is sorted by (first, second) — the order jailZeroCCCPair's
// binary search assumes — that the lookup finds every entry by
// iterating the table itself, and that each pair's spelling refuses
// as non-NFC.
func TestSoh771ZeroCCCPairTableIsSortedAndComplete(t *testing.T) {
	for i, pair := range jailZeroCCCPairs {
		if i > 0 {
			prev := jailZeroCCCPairs[i-1]
			if prev.first > pair.first || (prev.first == pair.first && prev.second >= pair.second) {
				t.Fatalf("jailZeroCCCPairs[%d] = %U+%U does not sort after [%d] = %U+%U", i, pair.first, pair.second, i-1, prev.first, prev.second)
			}
		}
		if !jailZeroCCCPair(pair.first, pair.second) {
			t.Fatalf("jailZeroCCCPair(%U, %U) = false for table entry %d", pair.first, pair.second, i)
		}
		spelling := "x" + string([]rune{pair.first, pair.second}) + ".txt"
		if !jailRefusesNonNFC(spelling) {
			t.Fatalf("jailRefusesNonNFC(%q) = false for zero-ccc pair %U+%U", spelling, pair.first, pair.second)
		}
	}
}

// TestSoh771RefusesZeroCCCDecomposedAdmission drives the read-only
// admission with a path carrying a zero-ccc decomposed pair (neither
// code point carries a combining class or an exclusion, so only the
// pair branch of jailRefusesNonNFC can refuse it): the previously
// missed Oriya pair U+0B47+U+0B56 (U+0B48) of review F2, and the
// U+0B47+U+0B3E pair (U+0B4B) named in the correction brief. Like the
// nukta test it skips when the volume does not fold the sequence onto
// the single code point.
func TestSoh771RefusesZeroCCCDecomposedAdmission(t *testing.T) {
	skipUnlessDarwinJail(t)
	cases := []struct {
		name    string
		single  rune
		letters []rune
	}{
		{"previously-missed-oriya-0b47-0b56", '\u0b48', []rune{'\u0b47', '\u0b56'}},
		{"zero-ccc-pair-0b47-0b3e", '\u0b4b', []rune{'\u0b47', '\u0b3e'}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newJailFixture(t)
			gate := filepath.Join(f.worktree, "gate")
			single := filepath.Join(gate, "x"+string(tc.single)+".txt")
			sequence := filepath.Join(gate, "x"+string(tc.letters)+".txt")
			soh623Write(t, single)
			if !soh770SameFile(t, single, sequence) {
				t.Skip("filesystem does not fold this pair onto the single code point")
			}
			rep, conn := soh623Launch(t, f, []string{sequence})
			soh623Refused(t, rep, conn)
		})
	}
}

// TestSoh771DirScanRefusesPastInjectedEntryBound is the correction
// round for review F3: the scan used to read and sort every name of
// one directory before the counter refused. The bound is injected
// small through jailMaxReadOnlyDirEntries, so the scan refuses as
// soon as the count passes it — including when the entry that crosses
// the bound arrives in a second ReadDir chunk, which only a scan
// that keeps reading chunks and counting across them can refuse.
func TestSoh771DirScanRefusesPastInjectedEntryBound(t *testing.T) {
	old := jailMaxReadOnlyDirEntries
	t.Cleanup(func() { jailMaxReadOnlyDirEntries = old })
	writePlain := func(dir string, count int) {
		t.Helper()
		mkdirAll(t, dir)
		for i := range count {
			path := filepath.Join(dir, fmt.Sprintf("f%05d.txt", i))
			if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	jailMaxReadOnlyDirEntries = 3
	small := filepath.Join(t.TempDir(), "small")
	writePlain(small, 3)
	if jailDirScanRefuses(small) {
		t.Fatal("directory at the injected bound refused")
	}
	writePlain(small, 4)
	if !jailDirScanRefuses(small) {
		t.Fatal("directory past the injected bound admitted")
	}

	jailMaxReadOnlyDirEntries = jailReadOnlyDirChunk + 1
	chunked := filepath.Join(t.TempDir(), "chunked")
	writePlain(chunked, jailReadOnlyDirChunk+1)
	if jailDirScanRefuses(chunked) {
		t.Fatal("directory at one entry past a chunk refused")
	}
	writePlain(chunked, jailReadOnlyDirChunk+2)
	if !jailDirScanRefuses(chunked) {
		t.Fatal("directory crossing the bound in its second chunk admitted")
	}
}

// TestSoh771RefusesFoldOverlapWithAbsentForbidden drives
// jailAdmitReadOnlyPaths directly (the function jailAdmit calls)
// because its discriminating case needs a forbidden path that does
// not exist at admission — the pending briefs/report coordinates of
// the read-only preflight — so the identity checks have no FileInfo
// and only the fold-overlap branch can refuse a declared directory
// whose folded key contains the folded forbidden path.
func TestSoh771RefusesFoldOverlapWithAbsentForbidden(t *testing.T) {
	skipUnlessDarwinJail(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(base, "worktree")
	declared := filepath.Join(cwd, "safe")
	mkdirAll(t, declared)
	absent := filepath.Join(cwd, "SAFE", "secret")
	if _, err := os.Stat(absent); err == nil {
		t.Skip("forbidden path unexpectedly exists on this volume")
	}
	if _, ok := jailAdmitReadOnlyPaths([]string{declared}, cwd, nil,
		filepath.Join(base, "session-absent"), filepath.Join(base, "report-absent"),
		[]string{absent}); ok {
		t.Fatal("fold-overlap with an absent forbidden path admitted the declared directory")
	}
	// Control: the same directory against a non-overlapping absent
	// forbidden path is admitted, so the refusal above is the
	// fold-overlap branch and nothing else in the setup.
	other := filepath.Join(cwd, "SAFE-other-secret")
	if _, ok := jailAdmitReadOnlyPaths([]string{declared}, cwd, nil,
		filepath.Join(base, "session-absent"), filepath.Join(base, "report-absent"),
		[]string{other}); !ok {
		t.Fatal("control with a non-overlapping absent forbidden path refused the declared directory")
	}
}

// TestSoh771DirScanWalksSubdirectoriesAndCountsGlobally pins the two
// properties of the read-only directory scan the correction review
// found undiscriminated (soh771-rev-20261216T065743.md F1): a hard link
// two levels down refuses, and the entry bound counts every entry of
// the tree, not each directory on its own.
func TestSoh771DirScanWalksSubdirectoriesAndCountsGlobally(t *testing.T) {
	root := t.TempDir()
	deep := filepath.Join(root, "linked", "sub", "deep")
	mkdirAll(t, deep)
	real := filepath.Join(deep, "script.sh")
	if err := os.WriteFile(real, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(real, filepath.Join(root, "alias.sh")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if _, linked := platform.HardlinkIdentity(info); !linked {
		t.Skip("filesystem does not report the second link")
	}
	if !jailDirScanRefuses(filepath.Join(root, "linked")) {
		t.Fatal("hard link two levels down admitted")
	}

	old := jailMaxReadOnlyDirEntries
	t.Cleanup(func() { jailMaxReadOnlyDirEntries = old })
	jailMaxReadOnlyDirEntries = 3
	tree := filepath.Join(root, "tree")
	for _, sub := range []string{"a", "b"} {
		mkdirAll(t, filepath.Join(tree, sub))
		for i := range 2 {
			if err := os.WriteFile(filepath.Join(tree, sub, fmt.Sprintf("f%d.txt", i)), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Two directories of two entries each: every directory stays at the
	// bound of 3, the tree's six entries pass it.
	if !jailDirScanRefuses(tree) {
		t.Fatal("tree past the bound admitted (entries counted per directory)")
	}
}
