package skill

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBundlePublishesExactResourcesWithoutEngines(t *testing.T) {
	cache := t.TempDir()
	dir, err := Materialize(cache)
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := bundledFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file.name)))
		if err != nil || !bytes.Equal(data, file.data) {
			t.Fatalf("resource %s: err=%v", file.name, err)
		}
	}
	for _, name := range []string{"scripts", "assets.go", "assets_test.go"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("bundle contains an engine or build source %s: %v", name, err)
		}
	}
	again, err := Materialize(cache)
	if err != nil || again != dir {
		t.Fatalf("verified reuse: %q %v", again, err)
	}
}

func TestMatchesEmbedded(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"identical", true}, {"changed-role", false}, {"missing", false}, {"extra", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := Materialize(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "changed-role":
				err = os.WriteFile(filepath.Join(dir, "roles", "implementer.md"), []byte("changed"), 0o600)
			case "missing":
				err = os.Remove(filepath.Join(dir, "config.defaults"))
			case "extra":
				err = os.WriteFile(filepath.Join(dir, "user-addition"), []byte("keep"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := MatchesEmbedded(dir)
			if err != nil || got != tc.want {
				t.Fatalf("MatchesEmbedded(%s) = %v, %v; want %v", dir, got, err, tc.want)
			}
		})
	}
}

func TestBundleRefusesCorruptionWithoutOverwriting(t *testing.T) {
	for _, kind := range []string{"changed", "missing", "extra", "extra-directory"} {
		t.Run(kind, func(t *testing.T) {
			cache := t.TempDir()
			dir, err := Materialize(cache)
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "config.defaults")
			switch kind {
			case "changed":
				err = os.WriteFile(file, []byte("foreign content"), 0o600)
			case "missing":
				err = os.Remove(file)
			case "extra":
				err = os.WriteFile(filepath.Join(dir, "foreign"), []byte("keep"), 0o600)
			case "extra-directory":
				err = os.Mkdir(filepath.Join(dir, "foreign"), 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Materialize(cache); err == nil {
				t.Fatal("corrupt cache was accepted")
			}
			if kind == "changed" {
				data, err := os.ReadFile(file)
				if err != nil || string(data) != "foreign content" {
					t.Fatalf("foreign content overwritten: %q %v", data, err)
				}
			}
		})
	}
}

func TestBundleRefusesSymlinkedCacheChild(t *testing.T) {
	cache, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(cache, "soho")); err != nil {
		// Native Windows symlinks need an OS permission; this is a platform
		// capability result, never permission to weaken the production check.
		t.Skipf("native symlink creation denied: %v", err)
	}
	if _, err := Materialize(cache); err == nil {
		t.Fatal("symlinked cache child accepted")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("wrote outside cache: %v %v", entries, err)
	}
}

func TestBundleShipsTheValidationTemplateWithItsHeadings(t *testing.T) {
	// DJA-695: templates/VALIDATION.md is part of the bundle and keeps the
	// section order and the exact headings the delivery contract defines.
	data, err := fs.ReadFile(resources, "templates/VALIDATION.md")
	if err != nil {
		t.Fatalf("bundle is missing templates/VALIDATION.md: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	headings := []string{"# Validation", "## Scope", "## Preconditions", "## Test layers", "## Items", "## Evidence", "## Results", "## What this does not prove"}
	next := -1
	for _, heading := range headings {
		i := -1
		for j, line := range lines {
			if j > next && line == heading {
				i = j
				break
			}
		}
		if i < 0 {
			t.Fatalf("template lost the heading %q (or lost it out of order)", heading)
		}
		next = i
	}
	for _, layer := range []string{"- unit:", "- integration:", "- contract:", "- e2e:", "- mutation:"} {
		if !strings.Contains(string(data), layer) {
			t.Fatalf("template lost the %s layer line", layer)
		}
	}
}

func TestCriticalImplementerKeepsTheImplementerBlocks(t *testing.T) {
	// DJA-686: the shipped critical-implementer keeps the implementer's
	// blocks byte-for-byte (the test fails if they drift) and adds the
	// critical self-review; it names no project, machine path, team or model.
	base := roleBody(t, "implementer.md")
	crit := roleBody(t, "critical-implementer.md")
	if !strings.Contains(crit, base) {
		t.Fatal("critical-implementer lost or altered an implementer block")
	}
	if !strings.Contains(crit, "<critical>") || !strings.Contains(crit, "</critical>") {
		t.Fatal("missing the critical self-review block")
	}
	for _, needle := range []string{"interleaves", "idempotency", "swallowed", "The red test existed before the fix"} {
		if !strings.Contains(crit, needle) {
			t.Fatalf("critical block missing %q", needle)
		}
	}
	for _, banned := range []string{"Skedly", "Kashes", "zommehq", "/Users/", "gpt-"} {
		if strings.Contains(crit, banned) {
			t.Fatalf("critical-implementer names %q (machine- or team-specific)", banned)
		}
	}
}

func TestBundleShipsTheDesignTemplateWithItsContract(t *testing.T) {
	// DJA-695: templates/DESIGN.md is part of the bundle, in the format of
	// the DESIGN.md specification: the delimited front matter with the
	// required keys, the prose sections in the specification's order, and
	// the token layers and specs sections after them.
	data, err := fs.ReadFile(resources, "templates/DESIGN.md")
	if err != nil {
		t.Fatalf("bundle is missing templates/DESIGN.md: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	if lines[0] != "---" {
		t.Fatal("template does not open with the front matter fence")
	}
	close := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			close = i
			break
		}
	}
	if close < 0 {
		t.Fatal("the front matter fence never closes")
	}
	fm := strings.Join(lines[1:close], "\n")
	for _, key := range []string{"version:", "name:", "description:", "colors:", "typography:", "rounded:", "spacing:"} {
		if !strings.Contains(fm, key) {
			t.Fatalf("front matter lost the %s key", key)
		}
	}
	body := strings.Join(lines[close+1:], "\n")
	for _, needle := range []string{"fills this file reading", "never copies", "no `<...>` behind"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("opening text lost %q", needle)
		}
	}
	headings := []string{"## Overview", "## Colors", "## Typography", "## Layout", "## Elevation & Depth", "## Shapes", "## Components", "## Do's and Don'ts", "## Token layers", "## Specs"}
	next := -1
	for _, heading := range headings {
		i := -1
		for j, line := range lines {
			if j > next && j > close && line == heading {
				i = j
				break
			}
		}
		if i < 0 {
			t.Fatalf("template lost the heading %q (or lost it out of order)", heading)
		}
		next = i
	}
	layersSection := ""
	for i, line := range lines {
		if line == "## Token layers" {
			layersSection = strings.Join(lines[i+1:], "\n")
			break
		}
	}
	for _, needle := range []string{"origin", "project alias", "component"} {
		if !strings.Contains(layersSection, needle) {
			t.Fatalf("Token layers section lost %q", needle)
		}
	}
}

func TestDesignModelAndLintReferenceNameNoProjectOrMachine(t *testing.T) {
	// DJA-695: the model and the lint reference ship generic English text:
	// no project name, no machine path, no number of the sources.
	for _, path := range []string{"templates/DESIGN.md", "references/design-lint.md"} {
		data, err := fs.ReadFile(resources, path)
		if err != nil {
			t.Fatalf("bundle is missing %s: %v", path, err)
		}
		for _, banned := range []string{"downtv", "cinzel", "dukto", "yatta", "kashes", "skedly", "pinar", "ai-memory", "zommehq", "apigate", "/Users/", "/home/", `C:\Users`, "DJA-", "w6X"} {
			if strings.Contains(string(data), banned) {
				t.Fatalf("%s names %q (project-, machine- or source-specific)", path, banned)
			}
		}
	}
}

func TestDesignerCoversTheDesignFileAndThePrototypePaths(t *testing.T) {
	// DJA-695: the designer names the model, the absent-file cases, the
	// per-component spec path, the prototype paths (the .fig and the
	// static HTML) and the rule against opening the application on its own.
	body := roleBody(t, "designer.md")
	for _, needle := range []string{
		"templates/DESIGN.md",
		"open question",
		"design/<name>.md",
		"prototype-<slice>.fig",
		"prototype-<slice>.html",
		"Never open the application",
		"timeout",
		"prototype: <path>",
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("designer lost %q", needle)
		}
	}
	if !strings.Contains(body, ".fig") {
		t.Fatal("designer lost the .fig case")
	}
}

func TestTesterDeclaresTheDesignLayerWithoutNamingAStack(t *testing.T) {
	// DJA-695: with a DESIGN.md at the root the tester declares the design
	// layer without starting a red gate, and the role points at the skill's
	// lint reference instead of naming a stack.
	body := roleBody(t, "tester.md")
	for _, needle := range []string{
		"DESIGN.md",
		"the `design` layer",
		"references/design-lint.md",
		"A red gate never starts",
		"the correct token",
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("tester lost %q", needle)
		}
	}
	for _, banned := range []string{"shadcn", "Tailwind", "React", "Vue", "Svelte", "Biome"} {
		if strings.Contains(body, banned) {
			t.Fatalf("tester names the stack %q (the reference does that)", banned)
		}
	}
}

// TestReviewResponseRolesCarryTheRule (DJA-684 slice C, scenario 15): the
// four edit roles carry the review-response report rule in their report
// block, with the same text, and the critical parity test keeps passing.
func TestReviewResponseRolesCarryTheRule(t *testing.T) {
	const rule = "When the brief names a review with a `Review:` line, the report carries a `## Review responses` section with one line per finding of that review, in one of the exact forms `- F<n>: fixed`, `- F<n>: fixed: <note>`, or `- F<n>: declined: <reason>` — silence is not an answer, `fixed` only after the proof ran, and `declined` with the reason. The `wait` counts the findings left without a response and warns; it only warns: it never blocks and never runs anything."
	for _, name := range []string{"implementer.md", "critical-implementer.md", "tester.md", "designer.md"} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(roleBody(t, name), rule) {
				t.Fatalf("%s lost the review-response report rule", name)
			}
		})
	}
}

// SOH-407: every role that writes a report keeps long logs beside the report
// and cites a short excerpt, so a pasted 400 MB mutant log cannot reach the
// orchestrator through the report.
func TestReportWritingRolesBoundLogCitations(t *testing.T) {
	const rule = "cite at most 40 lines of any log in the report; put the whole log in a .log file beside the report and link it."
	for _, name := range []string{
		"implementer.md", "critical-implementer.md", "tester.md", "tasker.md", "designer.md",
		"documenter.md", "reviewer.md", "security-reviewer.md", "validator.md", "inspector.md",
		"ui-reviewer.md", "scouter.md", "researcher.md", "job-orchestrator.md", "planner.md",
	} {
		t.Run(name, func(t *testing.T) {
			body := roleBody(t, name)
			start := strings.Index(body, "<report>")
			end := strings.Index(body, "</report>")
			if start < 0 || end < start {
				t.Fatalf("%s: no report block", name)
			}
			if !strings.Contains(body[start:end], rule) {
				t.Fatalf("%s: report block lost the log-citation rule", name)
			}
		})
	}
}

// SOH-407: the review roles lacked the Test layers line form the implementer,
// critical-implementer and tester carry, so wait warned about their valid
// report lines. All five roles now use the same paragraph.
func TestReportRolesCarryTheTestLayersRule(t *testing.T) {
	const rule = "When the project has a `VALIDATION.md`, the report carries a `## Test layers` section with one line per layer the file declares, in the form `- <layer>: PASS|FAIL|NOT RUN|BLOCKED|n/a|CI-only`, with `: <reason>` (or ` — <reason>` or ` – <reason>`) after FAIL, NOT RUN and BLOCKED, and an optional note after PASS or n/a using the same separators. `CI-only: <job>` for a layer the project proves only in CI (counted apart, never a non-pass), named by the brief or the project's `test_layers.ci` key; such a layer is reported as `- <layer>: CI-only: <job>` — never `NOT RUN` and never run locally to fill the line. A layer the brief reserves to the orchestrator (the app run of a `UI lifecycle` section, for example) is `n/a: reserved to the orchestrator` with the brief section that reserves it, not `NOT RUN`: `NOT RUN` is for a layer you should have run and did not. A layer line takes no item state: `- unit: [done] PASS` is a line without a result, so item states (`[done]`, `[partial]`, …) stay on the items, not on the layers; and a layer the worker did not run is `NOT RUN`, never `PASS`. The `wait` warns when a layer did not pass, a section line has no result, or the section is missing from a report of a role that declares layers — it only warns: it never blocks and never runs anything."
	for _, name := range []string{"implementer.md", "critical-implementer.md", "reviewer.md", "security-reviewer.md"} {
		t.Run(name, func(t *testing.T) {
			if got := strings.Count(roleBody(t, name), rule); got != 1 {
				t.Fatalf("%s: Test layers rule count = %d, want 1", name, got)
			}
		})
	}
	// tester.md keeps its own shorter wording, but still states the line form.
	if body := roleBody(t, "tester.md"); !strings.Contains(body, "- <layer>: PASS|FAIL|NOT RUN|BLOCKED|n/a|CI-only") {
		t.Fatal("tester.md lost the Test layers line form")
	}
}

// SOH-734B: heavy suites run locally only when the brief or the project's
// role append asks for it; a layer the project proves only in CI is reported
// CI-only, never run locally to fill the line.
func TestHeavySuiteRolesGateLocalRunsOnTheBrief(t *testing.T) {
	old := map[string]string{
		"implementer.md":          "Run heavy suites and other long commands through",
		"critical-implementer.md": "Run heavy suites and other long commands through",
		"tester.md":               "Run heavy test layers through",
		"validator.md":            "Run heavy suites and other long commands the file names through",
	}
	for _, name := range []string{"implementer.md", "critical-implementer.md", "tester.md", "validator.md"} {
		t.Run(name, func(t *testing.T) {
			body := roleBody(t, name)
			if strings.Contains(body, old[name]) {
				t.Fatalf("%s still tells the worker to run heavy suites locally unconditionally", name)
			}
			for _, needle := range []string{"only when the brief", "`test_layers.ci`", "CI-only"} {
				if !strings.Contains(body, needle) {
					t.Fatalf("%s lost %q", name, needle)
				}
			}
		})
	}
	if body := roleBody(t, "reviewer.md"); !strings.Contains(body, "read that layer's result in the PR's CI run") {
		t.Fatal("reviewer.md does not read CI-only layers from the PR's CI run")
	}
	data, err := fs.ReadFile(resources, "SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"CI-only: <job>", "`test_layers.ci`"} {
		if !strings.Contains(string(data), needle) {
			t.Fatalf("SKILL.md lost %q", needle)
		}
	}
}

// TestEditRolesListChangedFilesUnderFilesChanged (DJA-666): every edit role
// tells the worker the changed-file list belongs in a `## Files changed`
// section of the report, with the reason the wait audit reads only that
// section; the critical parity test keeps passing because the implementer
// text is the shared one.
func TestEditRolesListChangedFilesUnderFilesChanged(t *testing.T) {
	const core = "The `wait` reads only the `## Files changed` section when it checks the report's changed-file claims against the recorded tree, so a file the report merely reads or cites elsewhere is never flagged."
	for _, name := range []string{"implementer.md", "critical-implementer.md", "tester.md", "tasker.md", "designer.md", "documenter.md"} {
		t.Run(name, func(t *testing.T) {
			body := roleBody(t, name)
			if !strings.Contains(body, "## Files changed") {
				t.Fatalf("%s lost the Files changed section instruction", name)
			}
			if !strings.Contains(body, core) {
				t.Fatalf("%s lost the Files changed reason", name)
			}
		})
	}
}

// roleBody returns the markdown body of a shipped role file (everything
// after its closing frontmatter ---).
func roleBody(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("soho", "roles", name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		t.Fatalf("%s: missing frontmatter", name)
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			return strings.Join(lines[i+1:], "\n")
		}
	}
	t.Fatalf("%s: unterminated frontmatter", name)
	return ""
}

func TestBundleConcurrentPublishCleansOwnedStages(t *testing.T) {
	cache := t.TempDir()
	var wg sync.WaitGroup
	results := make(chan string, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dir, err := Materialize(cache)
			if err != nil {
				t.Errorf("concurrent materialize: %v", err)
			}
			results <- dir
		}()
	}
	wg.Wait()
	close(results)
	var want string
	for dir := range results {
		if want == "" {
			want = dir
		} else if dir != want {
			t.Errorf("different published paths: %q / %q", dir, want)
		}
	}
	entries, err := os.ReadDir(filepath.Join(cache, "soho", "bundled"))
	if err != nil || len(entries) != 1 || strings.HasPrefix(entries[0].Name(), ".staging-") {
		t.Fatalf("left owned staging directories: %v %v", entries, err)
	}
}

func TestBundleInvalidCacheDoesNotWrite(t *testing.T) {
	for _, path := range []string{"", "relative-cache"} {
		if _, err := Materialize(path); err == nil {
			t.Fatalf("accepted invalid cache %q", path)
		}
	}
}

func TestBundleCachedIsStrictlyReadOnly(t *testing.T) {
	t.Run("a missing cache or bundle is a not-exist error", func(t *testing.T) {
		cache := t.TempDir()
		if _, err := Cached(filepath.Join(cache, "missing")); !os.IsNotExist(err) {
			t.Fatalf("missing cache: err=%v; want os.IsNotExist", err)
		}
		if _, err := Cached(cache); !os.IsNotExist(err) {
			t.Fatalf("cache without a bundle: err=%v; want os.IsNotExist", err)
		}
	})
	t.Run("a completed bundle is found without creating or repairing anything", func(t *testing.T) {
		cache := t.TempDir()
		dir, err := Materialize(cache)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Cached(cache)
		if err != nil || got != dir {
			t.Fatalf("Cached() = %q %v; want %q", got, err, dir)
		}
		// The lookup must not write: with the cache read-only it still
		// succeeds, while any mkdir/write/repair would fail.
		if err := os.Chmod(cache, 0o500); err != nil {
			t.Skip("the cache cannot be made read-only on this platform")
		}
		t.Cleanup(func() { _ = os.Chmod(cache, 0o700) })
		if _, err := Cached(cache); err != nil {
			t.Fatalf("Cached on a read-only cache: %v; the lookup must not write", err)
		}
	})
	t.Run("corrupt content fails closed without repair", func(t *testing.T) {
		cache := t.TempDir()
		dir, err := Materialize(cache)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "config.defaults")
		if err := os.WriteFile(file, []byte("foreign"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Cached(cache); err == nil || os.IsNotExist(err) {
			t.Fatalf("corrupt cache: err=%v; want a fail-closed error, not not-exist", err)
		}
		data, err := os.ReadFile(file)
		if err != nil || string(data) != "foreign" {
			t.Fatalf("Cached repaired the cache: %q %v", data, err)
		}
	})
	t.Run("a symlinked bundle is refused", func(t *testing.T) {
		cache, outside := t.TempDir(), t.TempDir()
		good, err := Materialize(outside)
		if err != nil {
			t.Fatal(err)
		}
		_, digest, err := bundledFiles()
		if err != nil {
			t.Fatal(err)
		}
		parent := filepath.Join(cache, "soho", "bundled")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(good, filepath.Join(parent, digest)); err != nil {
			// Native Windows symlinks need an OS permission; this is a
			// platform capability result, never permission to weaken the check.
			t.Skipf("native symlink creation denied: %v", err)
		}
		if _, err := Cached(cache); err == nil {
			t.Fatal("symlinked bundle accepted")
		}
	})
}

// TestReviewRolesCarryTheFindingMarks (DJA-684 slice B, scenario 13): the
// five review roles carry the exact finding-mark form and the two new
// rules; implementer and critical-implementer are untouched (the byte
// parity test keeps them matching).
func TestReviewRolesCarryTheFindingMarks(t *testing.T) {
	for _, name := range []string{"reviewer", "security-reviewer", "validator", "ui-reviewer", "inspector"} {
		t.Run(name, func(t *testing.T) {
			body := roleBody(t, name+".md")
			for _, needle := range []string{
				`[F<n>]`,
				"starting at 1",
				`[origin: brief|impl|unknown]`,
				"does not name the implementer's brief",
				`[class: <slug>]`,
				"the class of the error, not the symptom",
				`^[a-z0-9][a-z0-9-]{0,40}$`,
				"race-read-write",
				"missing-bound",
				"follows-link",
				"error-swallowed",
				"doc-drift",
				"the list is open",
				"list the places in one finding",
				`declined: <reason>`,
				"new evidence",
			} {
				if !strings.Contains(body, needle) {
					t.Fatalf("%s.md missing the finding-marks %s", name, needle)
				}
			}
		})
	}
}

// TestResearchRolesCarryTheBugVerdict (DJA-684 slice B, scenario 13): the
// research roles carry the bug/symptom verdict block.
func TestResearchRolesCarryTheBugVerdict(t *testing.T) {
	for _, name := range []string{"researcher", "scouter"} {
		t.Run(name, func(t *testing.T) {
			body := roleBody(t, name+".md")
			for _, needle := range []string{
				"a bug or a symptom",
				"verdict: one-off|pattern|known|needs-info",
				"the cause",
				"the trigger",
				"the discarded hypotheses",
				"the level of each piece of evidence",
			} {
				if !strings.Contains(body, needle) {
					t.Fatalf("%s.md missing the bug verdict %s", name, needle)
				}
			}
		})
	}
}

// DJA-693: the shipped mcp choices of the roles. ui-reviewer and planner
// carry mcp: none; designer carries the open-pencil list and inspector the
// two browser servers. job-orchestrator keeps inheriting (it reads memory
// only when the brief lists the scopes).
func TestShippedRolesCarryTheMcpChoice(t *testing.T) {
	want := map[string]string{
		"ui-reviewer": "none",
		"planner":     "none",
		"designer":    "open-pencil",
		"inspector":   "playwright,chrome-devtools",
	}
	for role, value := range want {
		if got := roleFm(t, role+".md", "mcp"); got != value {
			t.Fatalf("%s mcp frontmatter=%q, want %q", role, got, value)
		}
	}
	if got := roleFm(t, "job-orchestrator.md", "mcp"); got != "" {
		t.Fatalf("job-orchestrator gained a mcp key %q, want none (it inherits)", got)
	}
}

// roleFm returns one frontmatter key of a shipped role file ("" when absent).
func roleFm(t *testing.T, file, key string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("soho", "roles", file))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		t.Fatalf("%s: missing frontmatter", file)
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			return ""
		}
		if line, ok := strings.CutPrefix(lines[i], key+": "); ok {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("%s: unterminated frontmatter", file)
	return ""
}

func TestBundleBriefTemplateCitesTheAuthorMeasurement(t *testing.T) {
	// DJA-684: the template's Worktree: line says the line feeds the review
	// author measurement and belongs in both briefs, the project root when
	// the slice has no worktree of its own.
	data, err := fs.ReadFile(resources, "templates/brief.md")
	if err != nil {
		t.Fatalf("bundle is missing templates/brief.md: %v", err)
	}
	lines := strings.Split(string(data), "\n")
	var worktreeLine string
	for _, line := range lines {
		if strings.HasPrefix(line, "Worktree:") {
			worktreeLine = line
			break
		}
	}
	if worktreeLine == "" {
		t.Fatal("template lost its Worktree: line")
	}
	for _, want := range []string{"author-model", "implementer", "root"} {
		if !strings.Contains(worktreeLine, want) {
			t.Fatalf("Worktree: line must cite the author measurement and the root declaration, lost %q: %s", want, worktreeLine)
		}
	}
}

func TestBundleBriefTemplateCarriesTheTypeSections(t *testing.T) {
	// DJA-685: the template carries the per-Type sections and the Mutations
	// section, each with its deletion comment and the marker meanings; a
	// filled brief generated from it (every section kept, a Type: line
	// added) produces no warning from this slice.
	data, err := fs.ReadFile(resources, "templates/brief.md")
	if err != nil {
		t.Fatalf("bundle is missing templates/brief.md: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"## Risk markers (Type: backend)",
		"<!-- Delete this section for every Type but backend. -->",
		"## Input and response (Type: security)",
		"<!-- Delete this section for every Type but security. -->",
		"## UI lifecycle (Type: ui)",
		"<!-- Delete this section for every Type but ui. -->",
		"## Mutations (Type: backend or security)",
		"<!-- Delete this section for every Type but backend and security. -->",
		"- [boundary] limits, empty input, sizes, encodings at the edge of the slice",
		"- [lifetime] what the slice opens or starts, who closes it, and what happens on timeout",
		"- [shared] state other processes or callers touch, and how it stays consistent",
		"- [identity] who owns each thing, how the caller is checked, and what a reused id does",
		"- [hostile] input built to break it: links, paths outside the tree, control characters",
		"- [async] loading, late, failed and repeated states",
		"- [test-env] what the test environment does not reproduce",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("template lost %q", want)
		}
	}
	// The filled-brief proof (no warning from this slice) runs in
	// internal/dispatch, where the lint is importable without a cycle.
	if !strings.Contains(body, "An unfinished item is [skipped], never silence.") {
		t.Fatal("template Report section lost the skipped-item rule")
	}
}

// DJA-683: the "soho" GitHub label does not exist in the feedback repo, so
// the issue template and the skill instructions must not ask for it; the
// brief template must not name this repository or its Go commands, and the
// orchestration reference must not claim the removed model-family rule.
func TestSkillAssetsDropTheSoHoIssueLabelAndRepoLeftovers(t *testing.T) {
	cases := []struct {
		path   string
		absent []string
	}{
		{"templates/issue.md", []string{"labels: soho", "--label soho"}},
		{"SKILL.md", []string{"--label soho"}},
		{"templates/brief.md", []string{"herdr-soho", "go test"}},
		{"references/orchestration.md", []string{"different model families"}},
	}
	for _, tc := range cases {
		data, err := fs.ReadFile(resources, tc.path)
		if err != nil {
			t.Fatalf("bundle is missing %s: %v", tc.path, err)
		}
		for _, needle := range tc.absent {
			if strings.Contains(string(data), needle) {
				t.Fatalf("%s still carries %q: %s", tc.path, needle, firstLineContaining(string(data), needle))
			}
		}
	}
}

func firstLineContaining(body, needle string) string {
	for i, line := range strings.Split(body, "\n") {
		if strings.Contains(line, needle) {
			return fmt.Sprintf("line %d: %s", i+1, line)
		}
	}
	return ""
}

// TestJobOrchestratorLeavesThePushToTheSupervisor: an orchestrator that listed
// the push as its own item and marked it partial failed a job that had done
// everything right (DJA-712).
func TestJobOrchestratorLeavesThePushToTheSupervisor(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("soho", "roles", "job-orchestrator.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"The supervisor owns the push",
		"your report carries no item about the push unless the brief asks for one",
		"not being able to see the remote never makes such an item partial",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("job-orchestrator.md lost %q", want)
		}
	}
}

// SOH-272: the two review roles that judge a change carry the same stop
// criterion, and it keeps the three cases that decide what is a finding. The
// reviewer keeps its `test-gap` category as a finding; the security reviewer
// reports a reachable vulnerability whether or not a test fails.
func TestReviewRolesCarryTheStopCriterion(t *testing.T) {
	const base = "Stop criterion: report as a defect finding only what makes a correct product fail, an incorrect one pass, a user be told something false, a process or resource be left behind or wrongly used, or a published instruction contradict another."
	const tight = "A tighter bound on a test that already discriminates the behavior is a note, not a finding, and does not change the verdict."
	extra := map[string]string{
		"reviewer.md":          "A `test-gap`, as the report contract below defines it (the code is right but a test does not prove it, or changed code has no test in a layer VALIDATION.md declares with a command), remains a finding whether or not the product fails.",
		"security-reviewer.md": "A reachable vulnerability or a violation of a security policy is a finding whether or not a test fails.",
	}
	for _, name := range []string{"reviewer.md", "security-reviewer.md"} {
		body := roleBody(t, name)
		want := base + " " + extra[name] + " " + tight
		if got := strings.Count(body, want); got != 1 {
			t.Fatalf("%s: stop criterion paragraph count = %d, want 1", name, got)
		}
		if got := strings.Count(body, "Stop criterion:"); got != 1 {
			t.Fatalf("%s: stop criterion count = %d, want 1", name, got)
		}
	}
	// The reviewer's own report contract still defines the test-gap kind the
	// stop criterion keeps as a finding.
	if body := roleBody(t, "reviewer.md"); !strings.Contains(body, "`test-gap` where the code is right but a test does not prove it") {
		t.Fatal("reviewer.md lost the test-gap kind that the stop criterion points to")
	}
}

func TestReviewRolesCarryTheRecurringChecks(t *testing.T) {
	checksByRole := map[string][]string{
		"reviewer.md": {
			"New assertions and parameters need a discriminating mutation",
			"New external provider calls must capture or propagate failure",
			"Read the expected value before a preservation operation",
			"Exercise the symmetric variant of a race",
			"Mutate changed behavior beyond the brief's suspected failures",
			"Type: security.",
			"Type: ui.",
			"Acceptance validation.",
		},
		"security-reviewer.md": {
			"New external provider calls must capture or propagate failure",
			"Read the expected value before a preservation operation",
			"Exercise the symmetric variant of a race",
		},
	}
	for role, checks := range checksByRole {
		_, procedure, _ := strings.Cut(roleBody(t, role), "<procedure>")
		procedure, _, _ = strings.Cut(procedure, "</procedure>")
		for _, check := range checks {
			if !strings.Contains(procedure, "\n   - **"+check) {
				t.Errorf("%s: missing recurring check %q", role, check)
			}
		}
	}
}

// SOH-390: both review roles make their throwaway copies registered, so
// release and gc remove them; an unregistered clone fills a shared /tmp.
func TestReviewRolesRegisterTheirCopies(t *testing.T) {
	for _, name := range []string{"reviewer.md", "security-reviewer.md"} {
		if body := roleBody(t, name); !strings.Contains(body, "register it with `soho copies add <copy>` so that `release` and `gc` remove it") {
			t.Fatalf("%s: no registered-copy rule", name)
		}
	}
	if body := roleBody(t, "security-reviewer.md"); !strings.Contains(body, "soho copies release <path>") {
		t.Fatal("security-reviewer.md: no rule to release a replaced copy")
	}
}

func TestMutationCopyRolesForbidGit(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("soho", "roles"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		body := roleBody(t, entry.Name())
		if strings.Contains(body, "mutation-copy") && !strings.Contains(body, "Never create Git metadata inside a mutation copy (no git init, no clone into it): gc refuses to remove a copy that has a .git at its top level, as if it were another repository; compare with the source by diff or by the recorded sha256 instead.") {
			t.Errorf("%s: missing mutation copy rule", entry.Name())
		}
	}
}

// SOH-459: the implementer role and the brief template both bind each mutant
// run and its control to a timeout and to stopping its processes first.
func TestMutationRunsCarryPerRunTimeout(t *testing.T) {
	role := roleBody(t, "implementer.md")
	data, err := fs.ReadFile(resources, "templates/brief.md")
	if err != nil {
		t.Fatalf("bundle is missing templates/brief.md: %v", err)
	}
	template := string(data)
	for _, phrase := range []string{"per-run timeout", "about twice the control's time", "killed by timeout"} {
		if !strings.Contains(role, phrase) {
			t.Errorf("implementer.md: missing %q", phrase)
		}
		if !strings.Contains(template, phrase) {
			t.Errorf("templates/brief.md: missing %q", phrase)
		}
	}
	if !strings.Contains(role, "go test -timeout 5m") {
		t.Error("implementer.md: missing the Go per-run timeout command")
	}
	if !strings.Contains(template, "five minutes") {
		t.Error("templates/brief.md: missing the stack-neutral per-run timeout")
	}
	if !strings.Contains(role, "you stop that run's processes before the next one") {
		t.Error("implementer.md: missing the rule to stop the run's processes before the next")
	}
	if !strings.Contains(template, "its processes are stopped before the next run") {
		t.Error("templates/brief.md: missing the rule to stop the run's processes before the next")
	}
}

// The count and required paths guard the embedded package boundary, including
// the OMP policies, both native lifecycle extensions added after the move, and
// the two references SOH-765 stage b moved the SKILL.md bodies into.
func TestEmbeddedTreeBeforePackageMove(t *testing.T) {
	files, _, err := bundledFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 47 {
		t.Fatalf("embedded file count = %d, want 47", len(files))
	}
	found := map[string]bool{
		"SKILL.md":                               false,
		"roles/implementer.md":                   false,
		"references/commands.md":                 false,
		"references/configuration.md":            false,
		"references/tasks.md":                    false,
		"templates/omp-managed-v2.yml":           false,
		"templates/omp-managed-v3.yml":           false,
		"templates/omp-managed-read-only-v1.yml": false,
		"templates/omp-event-observer-v1.ts":     false,
		"templates/omp-shutdown-v1.ts":           false,
		"templates/omp-decision-observer-v1.ts":  false,
	}
	for _, file := range files {
		if _, ok := found[file.name]; ok {
			found[file.name] = true
		}
	}
	for name, ok := range found {
		if !ok {
			t.Errorf("missing pre-move resource %s", name)
		}
	}
}

// SOH-387: the cache key is the digest of the skill tree with names relative
// to the skill root (SKILL.md, roles/implementer.md), as before the package
// moved to skills/. Recompute it from the files on disk, independently of
// bundledFiles, so a prefix leaking into the hashed names (soho/SKILL.md)
// fails here instead of making Cached miss every existing cache.
func TestEmbeddedDigestUsesSkillRelativeNames(t *testing.T) {
	_, digest, err := bundledFiles()
	if err != nil {
		t.Fatal(err)
	}
	root := os.DirFS("soho")
	hash := sha256.New()
	for _, top := range []string{"README.md", "SKILL.md", "agents", "config.defaults", "references", "roles", "templates"} {
		err := fs.WalkDir(root, top, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			base := filepath.Base(name)
			if name != top && (strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			// go:embed skips a symlink or other non-regular file found
			// inside an embedded directory.
			if name != top && !entry.Type().IsRegular() {
				return nil
			}
			data, err := fs.ReadFile(root, name)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			fmt.Fprintf(hash, "%s\x00%x\n", name, sum)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := hex.EncodeToString(hash.Sum(nil)); digest != want {
		t.Fatalf("bundled digest = %s, want %s (names relative to the skill root)", digest, want)
	}
}

// SOH-702: the temporaries rule lives in every edit-mode and checking role and
// in the default lane roles (inspector, scouter), so it holds when a brief's
// own fragments drop the template line about it.
func TestRolesKeepTemporariesOutOfSystemTemp(t *testing.T) {
	const rule = "never elsewhere in the system temp directory (`/tmp`, `$TMPDIR`) unless the report names a concrete reason"
	for _, name := range []string{"implementer.md", "critical-implementer.md", "reviewer.md", "security-reviewer.md", "tester.md", "validator.md", "inspector.md", "scouter.md", "designer.md", "tasker.md"} {
		if body := roleBody(t, name); !strings.Contains(body, rule) {
			t.Errorf("%s: no temporaries rule", name)
		}
	}
}

// SOH-607: the codex section on another provider keeps its transport split,
// its model-id rewrite rule and its MCP switch, once each.
func TestSkillAssetsKeepCodexProviderSection(t *testing.T) {
	data, err := fs.ReadFile(resources, "references/kinds.md")
	if err != nil {
		t.Fatalf("bundle is missing references/kinds.md: %v", err)
	}
	for _, needle := range []string{
		"## Codex workers on another provider",
		"**On native Core the profile flag carries no provider.**",
		"**A separate home instead of a profile.**",
		"as an unanchored pattern and, on a match, replaces it with the highest matching id without a warning",
		"**A profile for a small context window does not turn the base config's MCP servers off.**",
		"`--mcp none` (or `role.<role>.mcp=none`",
		"without spaces in a configuration line",
		"such as `gpt-5` or the bare `mini`",
	} {
		if n := strings.Count(string(data), needle); n != 1 {
			t.Fatalf("references/kinds.md carries %q %d times, want once", needle, n)
		}
	}
	if !strings.Contains(string(data), "`passing it through unchanged`") {
		t.Fatalf("references/kinds.md no longer names the pass-through warning of an unmatched codex model id")
	}
}

// SOH-774, SOH-777 and SOH-782 (lot D of 0.8.8): the secrets gate, the runner
// proof and the model test rounds rules must stay in every role and template
// that carries them, once each.
func TestSkillAssetsKeepLotDRules(t *testing.T) {
	const (
		gitleaks = "When the project has a gitleaks gate"
		runner   = "lists in the report, under `## Runner proof`"
		rounds   = "A test slice against an engine, e2e or a model"
	)
	cases := []struct {
		path    string
		present []string
	}{
		{"roles/implementer.md", []string{gitleaks, runner, rounds}},
		{"roles/critical-implementer.md", []string{gitleaks, runner, rounds}},
		{"roles/tasker.md", []string{gitleaks}},
		{"roles/tester.md", []string{gitleaks, rounds}},
		{"roles/reviewer.md", []string{"**CI-job slices.**", "**Engine, e2e or model test slices.**"}},
		{"SKILL.md", []string{"For a slice that touches CI, open the PR as a draft before the review", "becomes a card only after a point check confirms the path in the app"}},
		{"templates/brief.md", []string{"## Runner proof (only when the slice creates or edits a CI job)", "## Model test rounds (only when the slice tests against an engine, e2e or a model)"}},
	}
	for _, tc := range cases {
		data, err := fs.ReadFile(resources, tc.path)
		if err != nil {
			t.Fatalf("bundle is missing %s: %v", tc.path, err)
		}
		for _, needle := range tc.present {
			if n := strings.Count(string(data), needle); n != 1 {
				t.Fatalf("%s carries %q %d times, want once", tc.path, needle, n)
			}
		}
	}
}
