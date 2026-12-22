package dispatch

// SOH-846: the slice size of a dispatch brief. One test per row of the card's
// Input and response table: the limits pass, an oversized brief is never
// refused — one advisory warning names the counts, the limits and the domain
// guidance in warn and strict alike — the exception line (with '-', ':' or the
// em dash, outside fenced code, with a reason) silences the advisory and
// records its reason, an empty reason is a malformed line on the fault
// channel, a read-only role and brief_lint=off stay silent and unmeasured, and
// an invalid limit warns and keeps the default. The record half asserts what
// the dispatch sidecar carries (decision 5).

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

// runSliceSizeLint runs BriefLintFindings and recovers an exit-2 friction, if
// one ever fires: SOH-846 made the slice size advisory, so no size row dies
// here any more, and the recovery keeps the rows honest about it. code is 0
// when the brief passed, 2 with the friction message when it died.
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
// row: the brief passes, records no size warning and the sidecar records the
// two numbers. It is the discriminating case for the >= mutant: with >= at the
// limit, 8 paths would warn.
func TestSliceSizeWithinLimitsPassesAndRecords(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		"internal/a/1.go", "internal/a/2.go", "internal/a/3.go",
		"internal/b/1.go", "internal/b/2.go", "internal/b/3.go",
		"internal/c/1.go", "internal/c/2.go",
	}
	brief := writeSliceSizeBrief(t, root, paths, "")
	env := sliceSizeTestEnv(root, "warn")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, BriefLintOptions{})
	if code != 0 {
		t.Fatalf("8 paths in 3 directories must pass: code=%d msg=%s", code, msg)
	}
	if got := sliceSizeReviewWarnings(result); len(got) != 0 {
		t.Errorf("exactly at the limit the lint is silent, got %q", got)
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

// sliceSizePathsAcrossDirs writes two paths per directory, for the over-both
// row: the slice spans every directory at once.
func sliceSizePathsAcrossDirs(dirs []string) []string {
	var paths []string
	for i, dir := range dirs {
		paths = append(paths, fmt.Sprintf("%s/%d.go", dir, i+1), fmt.Sprintf("%s/%d.go", dir, i+2))
	}
	return paths
}

// sliceSizeWantAdvisory asserts the one SOH-846 advisory warning of a result:
// exactly one size warning, carrying the numbers, the limits and the domain
// guidance, and never on the strict-refusal channel.
func sliceSizeWantAdvisory(t *testing.T, mode string, result BriefLintResult, counts string) {
	t.Helper()
	warnings := sliceSizeReviewWarnings(result)
	if len(warnings) != 1 {
		t.Fatalf("%s: want exactly one size warning, got %q", mode, warnings)
	}
	for _, want := range []string{counts, "advisory slice size limits of 8 paths and 3 directories", "slice by domain", "keep one subject in one slice", "front and back, code and docs, infra"} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("%s: advisory lacks %q: %s", mode, want, warnings[0])
		}
	}
	for _, w := range result.UnseenPaths {
		if strings.Contains(w, "slice size") {
			t.Fatalf("%s: the advisory must never join the strict refusals", mode)
		}
	}
}

// TestSliceSizeOverPathsWarns is the 9-paths row of SOH-846 (F1.1): over the
// path limit the brief is never refused — warn and strict alike pass with
// exit 0 — and one advisory warning names the counts, the limits and the
// domain guidance. It is the discriminating case for the mutant that restores
// the refusal and for the one that drops the warning.
func TestSliceSizeOverPathsWarns(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(9), "")
	for _, mode := range []string{"warn", "strict"} {
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("%s: an oversized brief is never refused: code=%d msg=%s", mode, code, msg)
		}
		sliceSizeWantAdvisory(t, mode, result, "9 paths in 3 directories")
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "9" {
		t.Errorf("owned_paths=%s, want 9", got)
	}
	if _, present := obj.Get("slice_size_reason"); present {
		t.Error("an oversized brief without an exception records no slice_size_reason")
	}
}

// TestSliceSizeOverDirsWarns is the 4-directories row (F1.2): four paths each
// in its own directory exceed the directory limit even below the path limit,
// and the advisory names both numbers. It is the discriminating case for the
// mutant that drops the file's directory from the count.
func TestSliceSizeOverDirsWarns(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, []string{"internal/a/1.go", "internal/b/1.go", "internal/c/1.go", "docs/1.md"}, "")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("4 paths in 4 directories must pass with a warning: code=%d msg=%s", code, msg)
	}
	sliceSizeWantAdvisory(t, "warn", result, "4 paths in 4 directories")
}

// TestSliceSizeOverBothWarns is the SOH-846 [E1] row (F1.3): 12 owned paths
// across 6 directories pass with exit 0 from the lint path under warn and
// strict alike, with the one advisory warning, and the sidecar keeps the
// counts.
func TestSliceSizeOverBothWarns(t *testing.T) {
	root := t.TempDir()
	paths := sliceSizePathsAcrossDirs([]string{"internal/a", "internal/b", "internal/c", "internal/d", "internal/e", "internal/f"})
	brief := writeSliceSizeBrief(t, root, paths, "")
	for _, mode := range []string{"warn", "strict"} {
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("%s: 12 paths in 6 directories must pass: code=%d msg=%s", mode, code, msg)
		}
		sliceSizeWantAdvisory(t, mode, result, "12 paths in 6 directories")
	}
	sidecar := filepath.Join(root, "worker.dispatch.json")
	if err := WriteSidecar(sidecar, "codex", "m1", "high", "accepted", "", ""); err != nil {
		t.Fatal(err)
	}
	obj := sliceSizeSidecarObject(t, sidecar)
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_paths")); got != "12" {
		t.Errorf("owned_paths=%s, want 12", got)
	}
	if got := fmt.Sprint(mustSidecarField(t, obj, "owned_dirs")); got != "6" {
		t.Errorf("owned_dirs=%s, want 6", got)
	}
}

// TestSliceSizeBoundaryAtTheLimit is the [boundary] row: exactly at the limit
// (8 paths, 3 directories) the lint is silent; one path or one directory over
// it warns once. It is the discriminating case for the off-by-one mutant.
func TestSliceSizeBoundaryAtTheLimit(t *testing.T) {
	atLimit := []string{
		"internal/a/1.go", "internal/a/2.go", "internal/a/3.go",
		"internal/b/1.go", "internal/b/2.go", "internal/b/3.go",
		"internal/c/1.go", "internal/c/2.go",
	}
	onePathOver := append([]string{}, atLimit...)
	onePathOver = append(onePathOver, "internal/c/3.go")
	oneDirOver := append([]string{}, atLimit[:7]...)
	oneDirOver = append(oneDirOver, "internal/d/1.go")
	for _, tc := range []struct {
		name  string
		paths []string
		want  string
	}{
		{"at the limit", atLimit, ""},
		{"one path over", onePathOver, "9 paths in 3 directories"},
		{"one directory over", oneDirOver, "8 paths in 4 directories"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			brief := writeSliceSizeBrief(t, root, tc.paths, "")
			code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
			if code != 0 {
				t.Fatalf("an oversized brief is never refused: code=%d msg=%s", code, msg)
			}
			warnings := sliceSizeReviewWarnings(result)
			if tc.want == "" {
				if len(warnings) != 0 {
					t.Fatalf("exactly at the limit the lint is silent, got %q", warnings)
				}
				return
			}
			sliceSizeWantAdvisory(t, "warn", result, tc.want)
		})
	}
}

// TestSliceSizeExceptionPassesWithWarning is the 12-paths-with-exception row
// (SOH-846 [E2]/F1.6): the exception silences the advisory — the only size
// warning is the exception line carrying the numbers — and the sidecar records
// the reason. The '-' and ':' separators are accepted too.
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
				warnings := sliceSizeReviewWarnings(result)
				if len(warnings) != 1 || !strings.Contains(warnings[0], "slice size exception declared") {
					t.Fatalf("%s: want exactly the exception warning and no advisory, got %q", mode, warnings)
				}
				for _, want := range []string{"12 paths in 3 directories", "limits 8 paths and 3 directories"} {
					if !strings.Contains(warnings[0], want) {
						t.Errorf("%s: exception warning lacks %q: %s", mode, want, warnings[0])
					}
				}
				if strings.Contains(warnings[0], "slice by domain") {
					t.Errorf("%s: a valid exception silences the advisory", mode)
				}
				for _, w := range result.UnseenPaths {
					if strings.Contains(w, "slice size") {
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

// TestSliceSizeExceptionEmptyReasonIsMalformed is the empty-reason row of
// SOH-846 (F1.7): a 'Slice size: large' line without a reason is a malformed
// line, not a size refusal — it rides the fault channel (MissingMessage: warn
// warns, strict refuses), the size itself never refuses, and no advisory
// rides beside the fault. It is the discriminating case for the mutant that
// drops the fault and for the one that accepts an empty reason.
func TestSliceSizeExceptionEmptyReasonIsMalformed(t *testing.T) {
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
			for _, mode := range []string{"warn", "strict"} {
				code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{})
				if code != 0 {
					t.Fatalf("%s/%s: a malformed line is no size refusal: code=%d msg=%s", name, mode, code, msg)
				}
				if !strings.Contains(result.MissingMessage, "the exception reason is required") {
					t.Errorf("%s/%s: the fault must say the reason is required: %q", name, mode, result.MissingMessage)
				}
				if !strings.Contains(result.MissingMessage, "12 paths in 3 directories") {
					t.Errorf("%s/%s: the fault must carry the numbers: %q", name, mode, result.MissingMessage)
				}
				if got := sliceSizeReviewWarnings(result); len(got) != 0 {
					t.Errorf("%s/%s: no size warning may ride beside the fault: %q", name, mode, got)
				}
			}
		})
	}
}

// TestSliceSizeExceptionFencedDoesNotCount is the fenced-block row: the line
// only inside a fenced block does not count, so the advisory warns with the
// numbers and no malformed fault stands (a fenced line is no declaration at
// all). It is the discriminating case for the mutant that lets a fenced
// exception stand.
func TestSliceSizeExceptionFencedDoesNotCount(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\n```text\nSlice size: large — motivo\n```\n")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("a fenced exception line counts for no refusal: code=%d msg=%s", code, msg)
	}
	sliceSizeWantAdvisory(t, "warn", result, "12 paths in 3 directories")
	if strings.Contains(result.MissingMessage, "the exception reason is required") {
		t.Errorf("a fenced line is no declaration at all: %s", result.MissingMessage)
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

// TestSliceSizeLintOffNoCheck is the brief_lint=off row (F1.5): no check and
// no warning at all. The record still lands in the sidecar (decision 5 carries
// no mode condition).
func TestSliceSizeLintOffNoCheck(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(9), "")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "off"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("brief_lint=off never refuses: code=%d msg=%s", code, msg)
	}
	if got := sliceSizeReviewWarnings(result); len(got) != 0 {
		t.Errorf("brief_lint=off warns nothing: %q", got)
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
	code9, _, result9 := runSliceSizeLint(brief9, ctx, env, BriefLintOptions{})
	if code9 != 0 {
		t.Fatalf("the default limit 8 is advisory: 9 paths pass with code=%d", code9)
	}
	if got := sliceSizeReviewWarnings(result9); len(got) != 1 {
		t.Errorf("9 paths over the default 8 must warn exactly once: %q", got)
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
// items in 300 directories is counted without panic and warned with the
// numbers — never refused.
func TestSliceSizeHostileSection(t *testing.T) {
	root := t.TempDir()
	paths := make([]string, 0, 300)
	for i := range 300 {
		paths = append(paths, fmt.Sprintf("internal/pkg%03d/file.go", i))
	}
	brief := writeSliceSizeBrief(t, root, paths, "")
	code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
	if code != 0 {
		t.Fatalf("300 paths are never refused: code=%d msg=%s", code, msg)
	}
	warnings := sliceSizeReviewWarnings(result)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "300 paths in 300 directories") {
		t.Errorf("the advisory must carry the hostile counts: %q", warnings)
	}
}

// TestSliceSizeRepeatedExceptionLine pins the one-line rule of the [hostile]
// marker: a repeated exception line does not stack — the first declaration
// outside fenced code decides, even when a later line is the valid one.
func TestSliceSizeRepeatedExceptionLine(t *testing.T) {
	t.Run("empty first decides", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large —\nSlice size: large — motivo valido\n")
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("the first empty declaration decides as malformed, no refusal: code=%d msg=%s", code, msg)
		}
		if !strings.Contains(result.MissingMessage, "the exception reason is required") {
			t.Errorf("the empty first declaration must ask for the reason: %s", result.MissingMessage)
		}
		if got := sliceSizeReviewWarnings(result); len(got) != 0 {
			t.Errorf("the malformed first declaration leaves no size warning: %q", got)
		}
	})
	t.Run("valid first decides", func(t *testing.T) {
		root := t.TempDir()
		brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large — motivo valido\nSlice size: large —\n")
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("the first valid declaration must pass: code=%d msg=%s", code, msg)
		}
		if got := sliceSizeReviewWarnings(result); len(got) != 1 {
			t.Errorf("want exactly the exception warning, got %q", got)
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
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, "warn"), BriefLintOptions{})
		if code != 0 {
			t.Fatalf("a bare root name still counts, and the brief is never refused: code=%d msg=%s", code, msg)
		}
		warnings := sliceSizeReviewWarnings(result)
		if len(warnings) != 1 || !strings.Contains(warnings[0], "9 paths in 3 directories") {
			t.Errorf("the advisory must carry the counted Makefile: %q", warnings)
		}
	})
}

// TestSliceSizeReviewRoundIsNotRefused is SOH-815 [E2], carried by SOH-846
// (F1.9): a brief that carries a Review: line outside fenced code is a
// correction round, so its oversized Owned files are accepted in every
// brief_lint mode with one warning carrying the numbers and the reason, and
// the reopen preflight (SliceSizeAdvisory) says nothing. It is the
// discriminating case for the mutant that ignores the Review: line.
func TestSliceSizeReviewRoundIsNotRefused(t *testing.T) {
	review := "Review: " + soh979AbsolutePath(t, "reports", "round-1.md") + "\n"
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
			if advisory, malformed := SliceSizeAdvisory(brief, string(body), root, ctx, env); advisory != "" || malformed {
				t.Errorf("a correction round must stay silent: %q (malformed=%v)", advisory, malformed)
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
// round, so the advisory warns with the numbers as before, and the brief with
// no Review: line is the control. It is the discriminating case for the mutant
// that accepts a fenced Review: line.
func TestSliceSizeReviewLineMustStandOutsideFencedCode(t *testing.T) {
	// An absolute path of the host: with any other spelling the line would be
	// refused for its path, and the fence would prove nothing.
	review := soh979AbsolutePath(t, "reports", "round-1.md")
	cases := []struct{ name, lines string }{
		{"fenced", "\n```text\nReview: " + review + "\n```\n"},
		{"indented", "\n  Review: " + review + "\n"},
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
			if advisory, _ := SliceSizeAdvisory(brief, string(body), root, ctx, env); advisory == "" {
				t.Errorf("a %s Review: line must not exempt the brief", tc.name)
			}
			code, msg, result := runSliceSizeLint(brief, ctx, env, BriefLintOptions{})
			if code != 0 {
				t.Fatalf("%s: 12 paths pass with the advisory: code=%d msg=%s", tc.name, code, msg)
			}
			warnings := sliceSizeReviewWarnings(result)
			if len(warnings) != 1 || !strings.Contains(warnings[0], "12 paths in 3 directories") || !strings.Contains(warnings[0], "slice by domain") {
				t.Errorf("%s: the advisory must carry the numbers and the domain guidance: %q", tc.name, warnings)
			}
			if strings.Contains(warnings[0], "Review:") {
				t.Errorf("%s: the advisory must not claim a correction round: %s", tc.name, warnings[0])
			}
			// An empty or relative Review: line still carries the SOH-534
			// class-variants fault (any Review: line asks for it); the slice
			// size itself contributes no fault here.
			if strings.Contains(result.MissingMessage, "the exception reason is required") {
				t.Errorf("%s: no slice size fault may stand: %s", tc.name, result.MissingMessage)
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
	review := "Review: " + soh979AbsolutePath(t, "reports", "round-1.md") + "\n"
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

// TestSliceSizeReviewRoundKeepsAMalformedExceptionFault is SOH-815 review
// round 2 F1, carried by SOH-846: a correction round does not rescue a
// 'Slice size: large' line without a reason; the empty-reason malformed fault
// comes first in both paths.
func TestSliceSizeReviewRoundKeepsAMalformedExceptionFault(t *testing.T) {
	review := "Review: " + soh979AbsolutePath(t, "reports", "round-1.md") + "\n"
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
			if advisory, malformed := SliceSizeAdvisory(brief, string(body), root, ctx, env); advisory == "" || !malformed {
				t.Errorf("%q with a Review: line must stay malformed: %q (malformed=%v)", exception, advisory, malformed)
			}
			if code, msg, result := runSliceSizeLint(brief, ctx, env, BriefLintOptions{}); code != 0 {
				t.Fatalf("%q with a Review: line: lint code=%d msg=%s, want 0", exception, code, msg)
			} else if !strings.Contains(result.MissingMessage, "the exception reason is required") {
				t.Errorf("%q with a Review: line: the fault must carry the reason mention: %q", exception, result.MissingMessage)
			}
		})
	}
}

// TestSliceSizeSilentEmitsNothing is the SOH-846 review F1 row at the lint:
// with SliceSizeSilent — the pre-spawn half of `soho run` — no slice-size
// diagnostic is emitted in warn or strict alike, because the final dispatch
// lint is the sole emitter. The measurement stands: every variant still
// records its counts (and a declared exception its reason) in the sidecar
// record, and the silent lint never refuses on the size — the caller owns the
// strict malformed refusal.
func TestSliceSizeSilentEmitsNothing(t *testing.T) {
	review := "Review: " + soh979AbsolutePath(t, "reports", "round-1.md") + "\n"
	for _, row := range []struct {
		name  string
		extra string
	}{
		{name: "plain advisory"},
		{name: "declared exception", extra: "\nSlice size: large — one subject across the merge\n"},
		{name: "review round", extra: "\n" + review},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				root := t.TempDir()
				brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), row.extra)
				code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{SliceSizeSilent: true})
				if code != 0 {
					t.Fatalf("%s: the silent lint refuses nothing: code=%d msg=%s", mode, code, msg)
				}
				if got := sliceSizeReviewWarnings(result); len(got) != 0 {
					t.Fatalf("%s: the silent lint emits no size warning, got %q", mode, got)
				}
				if result.SliceSizeFault != "" {
					t.Errorf("%s: a passing exception carries no fault: %q", mode, result.SliceSizeFault)
				}
				if row.name == "declared exception" && (sidecarSliceRecord == nil || sidecarSliceRecord.Reason != "one subject across the merge") {
					t.Errorf("%s: the record must keep the declared reason: %+v", mode, sidecarSliceRecord)
				}
			}
		})
	}
}

// TestSliceSizeSilentMalformedKeepsTheFaultForTheCaller is the review F1 row
// for the malformed exception: with SliceSizeSilent the fault leaves the
// emitted channels — no warning and no MissingMessage, so nothing prints
// twice — and rides SliceSizeFault alone. The caller's strict refusal before
// the spawn keeps its signal from that field, while the non-silent dispatch
// lint keeps carrying the fault on MissingMessage (warn warns, strict
// refuses) as the sole emitter.
func TestSliceSizeSilentMalformedKeepsTheFaultForTheCaller(t *testing.T) {
	root := t.TempDir()
	brief := writeSliceSizeBrief(t, root, sliceSizePaths(12), "\nSlice size: large —\n")
	for _, mode := range []string{"warn", "strict"} {
		code, msg, result := runSliceSizeLint(brief, &core.Config{Entries: map[string]core.ConfigEntry{}}, sliceSizeTestEnv(root, mode), BriefLintOptions{SliceSizeSilent: true})
		if code != 0 {
			t.Fatalf("%s: the silent lint refuses nothing; the caller does: code=%d msg=%s", mode, code, msg)
		}
		if !strings.Contains(result.SliceSizeFault, "the exception reason is required") || !strings.Contains(result.SliceSizeFault, "12 paths in 3 directories") {
			t.Errorf("%s: the fault must carry the reason mention and the counts: %q", mode, result.SliceSizeFault)
		}
		if got := sliceSizeReviewWarnings(result); len(got) != 0 {
			t.Errorf("%s: no size warning may ride beside the fault: %q", mode, got)
		}
		if strings.Contains(result.MissingMessage, "exception reason") {
			t.Errorf("%s: the fault must stay off MissingMessage for a silent lint: %q", mode, result.MissingMessage)
		}
	}
}
