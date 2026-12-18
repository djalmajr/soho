package dispatch

// SOH-585 (stage a): the slice size of a dispatch brief. One test per row of
// the card's Input and response table: the limits pass, the refusals carry
// the numbers and the two ways out, the exception line (with '-', ':' or the
// em dash, outside fenced code, with a reason) lets an oversized brief
// through with a one-line warning, a read-only role and brief_lint=off are
// never refused, and an invalid limit warns and keeps the default. The record
// half asserts what the dispatch sidecar carries (decision 5).

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

func sliceSizeTestEnv(root, mode string) platform.Env {
	return platform.Env{"SOHO_BRIEF_LINT": mode, "HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root}
}

// writeSliceSizeBrief writes a complete brief whose Owned files section holds
// one backticked item per path, with extra body text appended after Report.
func writeSliceSizeBrief(t *testing.T, dir string, paths []string, extra string) string {
	t.Helper()
	var section strings.Builder
	for _, p := range paths {
		section.WriteString("- `" + p + "`\n")
	}
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" + section.String() + "\n# Forbidden\nNo commit or push.\n# Report\nDone.\n" + extra
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return brief
}

// runSliceSizeLint runs BriefLintFindings and recovers the SOH-585 refusal:
// code is 0 when the brief passed, 2 with the refusal message when it died.
func runSliceSizeLint(brief string, ctx *core.Config, env platform.Env, options BriefLintOptions) (code int, msg string, result BriefLintResult) {
	func() {
		defer func() {
			if v := recover(); v != nil {
				err, ok := v.(*platform.ExitError)
				if !ok {
					panic(v)
				}
				code, msg = err.Code, err.Msg
			}
		}()
		result = BriefLintFindings(brief, ctx, env, options)
	}()
	return code, msg, result
}

func sliceSizePaths(n int) []string {
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		paths = append(paths, fmt.Sprintf("internal/%c/%d.go", 'a'+rune(i/4), i%4+1))
	}
	return paths
}

func sliceSizeSidecarObject(t *testing.T, path string) *jsonjs.Object {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonjs.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		t.Fatalf("sidecar %s is not a JSON object", path)
	}
	return obj
}

// TestSliceSizeWithinLimitsPassesAndRecords is the 8-paths-in-3-directories
// row: the brief passes and the sidecar records the two numbers. It is the
// discriminating case for the >= mutant: with >= the limit, 8 paths would be
// refused.
func TestSliceSizeWithinLimitsPassesAndRecords(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		"internal/a/1.go", "internal/a/2.go", "internal/a/3.go",
		"internal/b/1.go", "internal/b/2.go", "internal/b/3.go",
		"internal/c/1.go", "internal/c/2.go",
	}
	brief := writeSliceSizeBrief(t, root, paths, "")
	env := sliceSizeTestEnv(root, "warn")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, BriefLintOptions{})
	if code != 0 {
		t.Fatalf("8 paths in 3 directories must pass: code=%d msg=%s", code, msg)
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "8" {
		t.Errorf("owned_paths=%s, want 8", got)
	}
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_dirs")); got != "3" {
		t.Errorf("owned_dirs=%s, want 3", got)
	}
	if _, present := obj.Get("slice_size_reason"); present {
		t.Error("a brief below the limits records no slice_size_reason")
	}
}

func mustSidecarField(t *testing.T, obj *jsonjs.Object, key string) any {
	t.Helper()
	v, ok := obj.Get(key)
	if !ok {
		t.Fatalf("sidecar has no %s field: %v", key, obj)
	}
	return v
}

// TestSliceSizeOverPathsRefused is the 9-paths row: exit 2 in warn and
// strict alike, the message with the numbers and the two ways out.
func TestSliceSizeOverPathsRefused(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(9), "")
	for _, mode := range []string{"warn", "strict"} {
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{})
		if code != 2 {
			t.Fatalf("%s: 9 paths must be refused: code=%d msg=%s", mode, code, msg)
		}
		for _, want := range []string{"9 paths in 3 directories", "limits of 8 paths and 3 directories", "split the slice into stages", "Slice size: large — <reason>"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: refusal lacks %q: %s", mode, want, msg)
			}
		}
	}
}

// TestSliceSizeOverDirsRefused is the 4-directories row: four paths each in
// its own directory exceed the directory limit even below the path limit. It
// is the discriminating case for the mutant that drops the file's directory
// from the count.
func TestSliceSizeOverDirsRefused(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, []string{"internal/a/1.go", "internal/b/1.go", "internal/c/1.go", "docs/1.md"}, "")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 2 {
		t.Fatalf("4 paths in 4 directories must be refused: code=%d msg=%s", code, msg)
	}
	if !strings.Contains(msg, "4 paths in 4 directories") {
		t.Errorf("refusal must carry both numbers: %s", msg)
	}
}

// TestSliceSizeExceptionPassesWithWarning is the 12-paths-with-exception row:
// the brief passes with a one-line warning carrying the numbers and the sidecar
// records the reason. The '-' and ':' separators are accepted too.
func TestSliceSizeExceptionPassesWithWarning(t *testing.T) {
	for _, separator := range []string{"—", "-", ":"} {
		t.Run("separator "+separator, func(t *testing.T) {
			root := t.TempDir()
			reason := "merge de linha já testada"
			brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large "+separator+" "+reason+"\n")
			for _, mode := range []string{"warn", "strict"} {
				code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{})
				if code != 0 {
					t.Fatalf("%s: the valid exception must pass: code=%d msg=%s", mode, code, msg)
				}
				warnings := 0
				for _, w := range result.Warnings {
					if strings.Contains(w, "slice size exception declared") {
						warnings++
						for _, want := range []string{"12 paths in 3 directories", "limits 8 paths and 3 directories"} {
							if !strings.Contains(w, want) {
								t.Errorf("%s: exception warning lacks %q: %s", mode, want, w)
							}
						}
					}
				}
				if warnings != 1 {
					t.Fatalf("%s: want exactly one exception warning, got %d in %q", mode, warnings, result.Warnings)
				}
				for _, w := range result.UnseenPaths {
					if strings.Contains(w, "slice size exception") {
						t.Fatalf("%s: the exception warning must never join the strict refusals", mode)
					}
				}
			}
			sidecar := filepath.Join(root, "worker.dispatch.json")
			if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
				t.Fatal(err)
			}
			obj := sliceSizeSidecarObject(t, sidecar)
			if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "12" {
				t.Errorf("owned_paths=%s, want 12", got)
			}
			if got := fmt.Sprint(mustSidecarField(t, obj, "slice_size_reason")); got != reason {
				t.Errorf("slice_size_reason=%q, want %q", got, reason)
			}
		})
	}
}

// TestSliceSizeExceptionEmptyReasonRefused is the empty-reason row: the same
// refusal plus the mention that the reason is required. It is the discriminating
// case for the mutant that accepts an empty reason.
func TestSliceSizeExceptionEmptyReasonRefused(t *testing.T) {
	for _, name := range []string{"empty", "spaces only", "no separator"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			var extra string
			switch name {
			case "empty":
				extra = "\nSlice size: large —\n"
			case "spaces only":
				extra = "\nSlice size: large —   \n"
			default:
				extra = "\nSlice size: large\n"
			}
			brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), extra)
			code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
			if code != 2 {
				t.Fatalf("%s reason must be refused: code=%d msg=%s", name, code, msg)
			}
			if !strings.Contains(msg, "the exception reason is required") {
				t.Errorf("%s: refusal must say the reason is required: %s", name, msg)
			}
			if !strings.Contains(msg, "12 paths in 3 directories") {
				t.Errorf("%s: refusal must carry the numbers: %s", name, msg)
			}
		})
	}
}

// TestSliceSizeExceptionFencedDoesNotCount is the fenced-block row: the line
// only inside a fenced block does not count, and the brief is refused. It is
// the discriminating case for the mutant that lets a fenced exception stand.
func TestSliceSizeExceptionFencedDoesNotCount(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\n```text\nSlice size: large — motivo\n```\n")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 2 {
		t.Fatalf("a fenced exception line must not count: code=%d msg=%s", code, msg)
	}
	if strings.Contains(msg, "the exception reason is required") {
		t.Errorf("a fenced line is no declaration at all: %s", msg)
	}
}

// TestSliceSizeReadOnlyRoleNotMeasured is the read-only row: a reviewer with
// 20 paths is never refused and never recorded. It is the discriminating case
// for the mutant that measures read-only roles too.
func TestSliceSizeReadOnlyRoleNotMeasured(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(20), "")
	for _, mode := range []string{"warn", "strict"} {
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{ReadOnly: true})
		if code != 0 {
			t.Fatalf("%s: a read-only role is never refused: code=%d msg=%s", mode, code, msg)
		}
	}
	if sidecarSliceRecord != nil {
		t.Fatalf("a read-only role is never measured: record=%+v", *sidecarSliceRecord)
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if _, present := obj.Get("owned_paths"); present {
		t.Error("a read-only role records no owned_paths")
	}
}

// TestSliceSizeLintOffNoCheck is the brief_lint=off row: no check at all. The
// record still lands in the sidecar (decision 5 carries no mode condition).
func TestSliceSizeLintOffNoCheck(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(9), "")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "off"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("brief_lint=off never refuses: code=%d msg=%s", code, msg)
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "9" {
		t.Errorf("owned_paths=%s, want 9", got)
	}
}

// TestSliceSizeInvalidLimitWarnsAndDefaults is the brief_max_owned=abc row:
// the configuration warning on stderr and the default limit 8.
func TestSliceSizeInvalidLimitWarnsAndDefaults(t *testing.T) {
	root := t.TempDir()
	old := platform.Stderr
	var stderr bytes.Buffer
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = old })
	env := sliceSizeTestEnv(root, "warn")
	env["SOHO_BRIEF_MAX_OWNED"] = "abc"
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	brief8 := writeSliceSizeBrief(t, root, sliceSizePaths(8), "")
	if code, msg, _ := runSliceSizeLint(brief8, ctx, env, BriefLintOptions{}); code != 0 {
		t.Fatalf("the default limit 8 must pass 8 paths: code=%d msg=%s", code, msg)
	}
	if got := stderr.String(); !strings.Contains(got, "invalid value 'abc' for brief_max_owned; using the default 8") {
		t.Errorf("missing configuration warning: %q", got)
	}
	stderr.Reset()
	nine := filepath.Join(root, "nine")
	if err := os.MkdirAll(nine, 0o700); err != nil {
		t.Fatal(err)
	}
	brief9 := writeSliceSizeBrief(t, nine, sliceSizePaths(9), "")
	if code, _, _ := runSliceSizeLint(brief9, ctx, env, BriefLintOptions{}); code != 2 {
		t.Fatalf("the default limit 8 must refuse 9 paths: code=%d", code)
	}
}

// TestSliceSizePathDir is the directory rule of decision 1: a file counts its
// directory, a folder entry and a glob count the prefix before the glob, and a
// bare name is the file at the worktree root.
func TestSliceSizePathDir(t *testing.T) {
	cases := []struct{ path, dir string }{
		{"internal/a/1.go", "internal/a"},
		{"internal/a/", "internal/a"},
		{"internal/a/*.go", "internal/a"},
		{"internal/*.go", "internal"},
		{"*.go", "."},
		{"a/**/b.go", "a"},
		{"Makefile", "."},
	}
	for _, tc := range cases {
		if got := slicePathDir(tc.path); got != tc.dir {
			t.Errorf("slicePathDir(%q)=%q, want %q", tc.path, got, tc.dir)
		}
	}
	if got := sliceOwnedDirs([]string{"internal/a/1.go", "internal/a/2.go", "internal/b/1.go", "docs/x.md"}); got != 3 {
		t.Errorf("sliceOwnedDirs=3 distinct directories got %d", got)
	}
}

// TestSliceSizeRecordLifecycle guards the record the sidecar reads: the edit
// lint sets it, the read-only and the amendment (PathsOnly) lints clear it, so
// a sidecar never carries another brief's counts.
func TestSliceSizeRecordLifecycle(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(2), "")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := sliceSizeTestEnv(root, "warn")
	runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
	if sidecarSliceRecord == nil || sidecarSliceRecord.Paths != 2 || sidecarSliceRecord.Dirs != 1 {
		t.Fatalf("the edit lint must record 2 paths in 1 directory: %+v", sidecarSliceRecord)
	}
	runSliceSizeLint(brief, ctx, env, BriefLintOptions{ReadOnly: true})
	if sidecarSliceRecord != nil {
		t.Fatalf("the read-only lint must clear the record: %+v", *sidecarSliceRecord)
	}
	runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
	if sidecarSliceRecord == nil {
		t.Fatal("the edit lint must set the record again")
	}
	runSliceSizeLint(brief, ctx, env, BriefLintOptions{PathsOnly: true})
	if sidecarSliceRecord != nil {
		t.Fatalf("the amendment lint must clear the record: %+v", *sidecarSliceRecord)
	}
}

// TestSliceSizeHostileSection is the [hostile] marker: a section with 300
// items in 300 directories is counted without panic and refused with the
// numbers.
func TestSliceSizeHostileSection(t *testing.T) {
	root := t.TempDir()
	paths := make([]string, 0, 300)
	for i := range 300 {
		paths = append(paths, fmt.Sprintf("internal/pkg%03d/file.go", i))
	}
	brief := writeSliceSizeBrief(t, root, paths, "")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 2 {
		t.Fatalf("300 paths must be refused: code=%d", code)
	}
	if !strings.Contains(msg, "300 paths in 300 directories") {
		t.Errorf("refusal must carry the hostile counts: %s", msg)
	}
}

// TestSliceSizeRepeatedExceptionLine pins the one-line rule of the [hostile]
// marker: a repeated exception line does not stack — the first declaration
// outside fenced code decides, even when a later line is the valid one.
func TestSliceSizeRepeatedExceptionLine(t *testing.T) {
	t.Run("empty first decides", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large —\nSlice size: large — motivo valido\n")
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 2 {
			t.Fatalf("the first empty declaration must decide: code=%d msg=%s", code, msg)
		}
		if !strings.Contains(msg, "the exception reason is required") {
			t.Errorf("the empty first declaration must ask for the reason: %s", msg)
		}
	})
	t.Run("valid first decides", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large — motivo valido\nSlice size: large —\n")
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("the first valid declaration must pass: code=%d msg=%s", code, msg)
		}
		if sidecarSliceRecord == nil || sidecarSliceRecord.Reason != "motivo valido" {
			t.Fatalf("the record must carry the first reason: %+v", sidecarSliceRecord)
		}
	})
}

// TestSliceSizeReasonIsText is the [identity] marker: the reason goes into
// the sidecar as plain text, never interpreted — markup, quotes and a long
// line included, recorded verbatim.
func TestSliceSizeReasonIsText(t *testing.T) {
	root := t.TempDir()
	reason := strings.Repeat("`Slice size: large — outro` **negrito** \"aspas\" \\ barra ", 200)
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large — "+reason+"\n")
	code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("the verbatim reason must pass: code=%d msg=%s", code, msg)
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "slice_size_reason")); got != strings.TrimSpace(reason) {
		t.Errorf("slice_size_reason must be the verbatim text: got %d bytes, want %d", len(got), len(strings.TrimSpace(reason)))
	}
}

// TestSliceSizeItemsWithoutPathCount is the item rule of decision 1: prose,
// inherit, new-tests and no-files items contribute no path, a glob counts
// once, and the inherit directive never refuses the brief.
func TestSliceSizeItemsWithoutPathCount(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ws")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" +
		"- Os da rodada 12.\n" +
		"- inherit: previous brief\n" +
		"- new tests\n" +
		"- None.\n" +
		"- `internal/**/*.go`\n" +
		"\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	env := sliceSizeTestEnv(root, "warn")
	code, _, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, BriefLintOptions{})
	if code != 0 {
		t.Fatalf("one glob counts once, under the limit: code=%d", code)
	}
	if sidecarSliceRecord == nil || sidecarSliceRecord.Paths != 1 || sidecarSliceRecord.Dirs != 1 {
		t.Fatalf("the section must count exactly the glob: %+v", sidecarSliceRecord)
	}
	_ = result
}

// writeSliceSizeReviewBrief writes the oversized brief with the given brief
// lines right after the title, where a brief carries its Review: line.
func writeSliceSizeReviewBrief(t *testing.T, dir string, paths []string, lines string) string {
	t.Helper()
	var section strings.Builder
	for _, p := range paths {
		section.WriteString("- `" + p + "`\n")
	}
	body := "# Brief\n" + lines + "# Goal\nDo it.\n# Expected result\nDone.\n# Owned files\n" +
		section.String() + "\n# Forbidden\nNo commit or push.\n# Report\nDone.\n"
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return brief
}

// sliceSizeReviewWarnings counts the slice size warnings of one lint result.
func sliceSizeReviewWarnings(result BriefLintResult) []string {
	var out []string
	for _, w := range result.Warnings {
		if strings.Contains(w, "slice size") {
			out = append(out, w)
		}
	}
	return out
}

// TestSliceSizeLoneProseTokenCountsNoPath is SOH-815 [E1] on the counter: the
// shared rule drops a prose phrase, so the 8-path brief beside
// '- `ask the owner`' still passes and records 8 paths, while the same 8 paths
// beside '- `Makefile`' are refused at 9 — the bare root name keeps counting.
// It is the discriminating case for the mutant that counts spaced tokens again
// and for the one that drops the lone-token exception altogether.
func TestSliceSizeLoneProseTokenCountsNoPath(t *testing.T) {
	t.Run("prose phrase adds no path", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, append(sliceSizePaths(8), "ask the owner"), "")
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("a prose phrase must add no path: code=%d msg=%s", code, msg)
		}
		if sidecarSliceRecord == nil || sidecarSliceRecord.Paths != 8 || sidecarSliceRecord.Dirs != 2 {
			t.Fatalf("the section must count the 8 real paths: %+v", sidecarSliceRecord)
		}
	})
	t.Run("bare root name still counts", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, append(sliceSizePaths(8), "Makefile"), "")
		code, msg, _ := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 2 {
			t.Fatalf("a bare root name must still count: code=%d msg=%s", code, msg)
		}
		if !strings.Contains(msg, "9 paths in 3 directories") {
			t.Errorf("the refusal must carry the counted Makefile: %s", msg)
		}
	})
}

// TestSliceSizeReviewRoundIsNotRefused is SOH-815 [E2]: a brief that carries a
// Review: line outside fenced code is a correction round, so its oversized
// Owned files are accepted in every brief_lint mode with one warning carrying
// the numbers and the reason, and the reopen preflight (SliceSizeRefusal)
// refuses nothing. It is the discriminating case for the mutant that ignores
// the Review: line.
func TestSliceSizeReviewRoundIsNotRefused(t *testing.T) {
	review := "Review: " + filepath.Join(string(filepath.Separator), "reports", "round-1.md") + "\n"
	for _, mode := range []string{"warn", "strict", "off"} {
		t.Run("mode "+mode, func(t *testing.T) {
			root := t.TempDir()
			brief := writeSliceSizeReviewBrief(t, root, sliceSizePaths(12), review)
			body, err := os.ReadFile(brief)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
			env := sliceSizeTestEnv(root, mode)
			if got := SliceSizeRefusal(brief, string(body), root, ctx, env); got != "" {
				t.Errorf("a correction round must not be refused: %s", got)
			}
			code, msg, result := runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
			if code != 0 {
				t.Fatalf("a correction round must pass: code=%d msg=%s", code, msg)
			}
			if mode == "off" {
				if got := sliceSizeReviewWarnings(result); len(got) != 0 {
					t.Errorf("brief_lint=off warns nothing: %q", got)
				}
				return
			}
			warnings := sliceSizeReviewWarnings(result)
			if len(warnings) != 1 {
				t.Fatalf("want exactly one slice size warning, got %q", warnings)
			}
			for _, want := range []string{"12 paths in 3 directories", "limits 8 paths and 3 directories", "Review:"} {
				if !strings.Contains(warnings[0], want) {
					t.Errorf("the warning lacks %q: %s", want, warnings[0])
				}
			}
			for _, w := range result.UnseenPaths {
				if strings.Contains(w, "slice size") {
					t.Errorf("the correction warning must never join the strict refusals: %s", w)
				}
			}
			sidecar := filepath.Join(root, "worker.dispatch.json")
			if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
				t.Fatal(err)
			}
			obj := sliceSizeSidecarObject(t, sidecar)
			if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "12" {
				t.Errorf("owned_paths=%s, want 12", got)
			}
			if _, present := obj.Get("slice_size_reason"); present {
				t.Error("a correction round declares no exception, so no reason is recorded")
			}
		})
	}
}

// TestSliceSizeReviewLineMustStandOutsideFencedCode is the [hostile] marker of
// SOH-815 [E2]: a Review: line inside a fenced block is not a correction
// round, so the brief is refused as before, and the brief with no Review: line
// is the control. It is the discriminating case for the mutant that accepts a
// fenced Review: line.
func TestSliceSizeReviewLineMustStandOutsideFencedCode(t *testing.T) {
	cases := []struct{ name, lines string }{
		{"fenced", "\n```text\nReview: /reports/round-1.md\n```\n"},
		{"indented", "\n  Review: /reports/round-1.md\n"},
		{"none", ""},
		// SOH-815 review F1: only an absolute review path is a correction
		// round, as DeclaredReview reads it.
		{"empty", "\nReview:\n"},
		{"relative", "\nReview: ../round-1.md\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			brief := writeSliceSizeReviewBrief(t, root, sliceSizePaths(12), tc.lines)
			body, err := os.ReadFile(brief)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
			env := sliceSizeTestEnv(root, "warn")
			if got := SliceSizeRefusal(brief, string(body), root, ctx, env); got == "" {
				t.Errorf("a %s Review: line must not exempt the brief", tc.name)
			}
			code, msg, result := runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
			if code != 2 {
				t.Fatalf("%s: 12 paths must still be refused: code=%d msg=%s", tc.name, code, msg)
			}
			if !strings.Contains(msg, "12 paths in 3 directories") || !strings.Contains(msg, "split the slice into stages") {
				t.Errorf("%s: the refusal must carry the numbers and the ways out: %s", tc.name, msg)
			}
			if strings.Contains(msg, "Review:") {
				t.Errorf("%s: the refusal must not claim a correction round: %s", tc.name, msg)
			}
			if got := sliceSizeReviewWarnings(result); len(got) != 0 {
				t.Errorf("%s: no slice size warning may pass with the refusal: %q", tc.name, got)
			}
		})
	}
}

// TestSliceSizeReviewRoundKeepsTheDeclaredException is the precedence row of
// SOH-815 [E2]: a correction round that also declares 'Slice size: large —
// <reason>' keeps today's exception warning and the recorded reason, so the
// Review: line adds no second warning.
func TestSliceSizeReviewRoundKeepsTheDeclaredException(t *testing.T) {
	root := t.TempDir()
	review := "Review: /reports/round-1.md\n"
	brief := writeSliceSizeReviewBrief(t, root, sliceSizePaths(12), review+"Slice size: large — merge da linha revisada\n")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("the declared exception must pass: code=%d msg=%s", code, msg)
	}
	if got := sliceSizeReviewWarnings(result); len(got) != 1 || !strings.Contains(got[0], "slice size exception declared") {
		t.Fatalf("want only the exception warning, got %q", got)
	}
	if sidecarSliceRecord == nil || sidecarSliceRecord.Reason != "merge da linha revisada" {
		t.Fatalf("the record must keep the declared reason: %+v", sidecarSliceRecord)
	}
}

// TestSliceSizeReviewRoundKeepsAMalformedExceptionRefused is SOH-815 review
// round 2 F1: a correction round does not rescue a 'Slice size: large' line
// without a reason; the empty-reason refusal comes first in both paths.
func TestSliceSizeReviewRoundKeepsAMalformedExceptionRefused(t *testing.T) {
	review := "Review: " + filepath.Join(string(filepath.Separator), "reports", "round-1.md") + "\n"
	for _, exception := range []string{"Slice size: large —\n", "Slice size: large —   \n", "Slice size: large\n"} {
		t.Run(strings.TrimSpace(exception), func(t *testing.T) {
			root := t.TempDir()
			brief := writeSliceSizeReviewBrief(t, root, sliceSizePaths(12), "\n"+review+exception)
			body, err := os.ReadFile(brief)
			if err != nil {
				t.Fatal(err)
			}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
			env := sliceSizeTestEnv(root, "warn")
			if got := SliceSizeRefusal(brief, string(body), root, ctx, env); got == "" {
				t.Errorf("%q with a Review: line must still be refused", exception)
			}
			if code, msg, _ := runSliceSizeLint(brief, ctx, env, BriefLintOptions{}); code != 2 {
				t.Fatalf("%q with a Review: line: lint code=%d msg=%s, want 2", exception, code, msg)
			}
		})
	}
}
