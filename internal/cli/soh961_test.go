package cli

// SOH-961 and SOH-924 over the real commands: a dispatch, the prompt it
// writes and the settle of the report.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/gittree"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

const soh961Title = "Owned files as soho reads them:"

func soh961Fixture(t *testing.T) *dispatchArrivalFixture {
	t.Helper()
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	f.env["PATH"] += string(os.PathListSeparator) + waitingGitOnlyDir(t)
	f.env["SOHO_SETTLED_GRACE"], f.env["SOHO_WAIT_POLL_MS"], f.env["SOHO_METRICS"] = "0", "1", "off"
	f.env["SOHO_PROMPT_CHECK_SECONDS"], f.env["SOHO_BRIEF_LINT"] = "0", "warn"
	headInit(t, f.env, f.root)
	for _, name := range []string{"dir/a.go", "dir/b.go", "dir/a_test.go", "other/z.go"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		reopenDispatchWrite(t, filepath.Join(f.root, name), "base\n")
	}
	headGit(t, f.env, f.root, "add", "dir", "other")
	headGit(t, f.env, f.root, "commit", "-m", "fixture")
	return f
}

func soh961Brief(f *dispatchArrivalFixture, owned string) string {
	return "Worktree: " + f.root + "\n# Goal\nWork.\n# Expected result\nDone.\n# Forbidden\nNo commit or push.\n# Report\nDone.\nTest layers: unit\n# Owned files\n" + owned + "\n"
}

// soh961Dispatch sends the brief and returns the prompt and the report path.
func soh961Dispatch(t *testing.T, f *dispatchArrivalFixture, body string, extra ...string) (prompt, report, stderr string) {
	t.Helper()
	reopenDispatchWrite(t, f.brief, body)
	code, out, stderr := f.run(t, append([]string{"worker", f.brief, "--no-wait"}, extra...)...)
	if code != 0 {
		t.Fatalf("dispatch = %d %s %s", code, out, stderr)
	}
	composed, _ := dispatchOutputField(t, out, "composed_prompt")
	report, _ = dispatchOutputField(t, out, "report")
	raw, err := os.ReadFile(composed)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), report, stderr
}

// soh961Block returns the lines of the prompt block, nil without one.
func soh961Block(prompt string) []string {
	_, rest, ok := strings.Cut(prompt, soh961Title+"\n\n```text\n")
	if !ok {
		return nil
	}
	list, _, _ := strings.Cut(rest, "\n```\n")
	return strings.Split(list, "\n")
}

func soh961Settle(t *testing.T, f *dispatchArrivalFixture, report, body string) string {
	t.Helper()
	reopenDispatchWrite(t, report, body)
	code, out, stderr := reopenDispatchRun(t, f.env, "wait", "worker", "--timeout", "5s")
	if code != 0 {
		t.Fatalf("wait = %d %s %s", code, out, stderr)
	}
	return out + stderr
}

// soh961Outside is the outside-Owned warning. The fixture's brief.md lies in
// the worktree and changes with each dispatch, so the warning always names it.
func soh961Outside(said string) string {
	for _, line := range strings.Split(said, "\n") {
		if strings.Contains(line, "outside its Owned files") {
			return line
		}
	}
	return ""
}

// E1: strict refuses before anything is written or sent; warn sends.
func TestSoh961OwnedStrictRefusesBeforeTheSend(t *testing.T) {
	f := soh961Fixture(t)
	reopenDispatchWrite(t, f.brief, soh961Brief(f, "- dir/ (test files)"))
	f.env["SOHO_BRIEF_LINT"] = "strict"
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || !strings.Contains(stderr, "'dir/ (test files)' is not one path alone") || !strings.Contains(stderr, "'- `dir/*_test.go`'") {
		t.Fatalf("strict = %d %s %s", code, out, stderr)
	}
	if found, _ := filepath.Glob(filepath.Join(f.root, "*", "*", "briefs", "worker-*")); len(found) != 0 {
		t.Fatalf("a refused dispatch wrote %q", found)
	}
	f.env["SOHO_BRIEF_LINT"] = "warn"
	if _, _, stderr := soh961Dispatch(t, f, soh961Brief(f, "- dir/ (test files)")); !strings.Contains(stderr, "'dir/ (test files)' is not one path alone") {
		t.Fatalf("warn said nothing: %s", stderr)
	}
}

// `soho lint` prints the same finding, on one line.
func TestSoh961OwnedLintCommandShowsTheFinding(t *testing.T) {
	f := soh961Fixture(t)
	reopenDispatchWrite(t, f.brief, soh961Brief(f, "- dir/a.go, b.go"))
	code, out, stderr := reopenDispatchRun(t, f.env, "lint", f.brief, "--agent", "worker")
	if code != 1 || !strings.Contains(stderr, "'- `dir/a.go`' '- `dir/b.go`'") {
		t.Fatalf("lint = %d %s %s", code, out, stderr)
	}
}

// E6: clean items leave the prompt as it was; the others get the list.
func TestSoh961OwnedPromptBlock(t *testing.T) {
	for _, tc := range []struct {
		name, owned string
		want        []string
	}{
		{"one path per item", "- dir/a.go — the fix\n- `dir/*_test.go`\n- new tests", nil},
		{"qualifier", "- dir/ (test files)", []string{"dir/"}},
		{"comma list, bare name resolved like the settle", "- dir/a.go, z.go", []string{"dir/a.go", "other/z.go"}},
		{"three forms", "- dir/a.go (parser)\n- new tests\n- `my docs/a.md`", []string{"dir/a.go", "new tests", "my docs/a.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh961Fixture(t)
			body := soh961Brief(f, tc.owned)
			prompt, _, _ := soh961Dispatch(t, f, body)
			got := soh961Block(prompt)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("block = %q, want %q", got, tc.want)
			}
			if tc.want == nil && (strings.Contains(prompt, soh961Title) || !strings.Contains(prompt, "# Brief\n\n"+body+"\n\n# Report contract\n\n- Write your report as Markdown")) {
				t.Fatalf("the prompt changed around a clean brief:\n%s", prompt)
			}
		})
	}
}

// E4: the settle accepts every file the block lists, and only those.
func TestSoh961OwnedSettleAgreesWithTheBlock(t *testing.T) {
	f := soh961Fixture(t)
	prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, "- dir/a.go, z.go"))
	block := soh961Block(prompt)
	if len(block) != 2 {
		t.Fatalf("block = %q", block)
	}
	for _, file := range append(block, "dir/b.go") {
		reopenDispatchWrite(t, filepath.Join(f.root, filepath.FromSlash(file)), "edited\n")
	}
	said := soh961Settle(t, f, report, "- [partial] x blocked-by-scope: other/z.go:1 — edit\n\n## Files changed\n- `dir/a.go`\n- `dir/b.go`\n- `other/z.go`\n")
	outside := soh961Outside(said)
	if !strings.Contains(outside, "dir/b.go") || strings.Contains(outside, "dir/a.go") || strings.Contains(outside, "other/z.go") {
		t.Fatalf("outside warning = %q, want dir/b.go and no listed file\n%s", outside, said)
	}
	if !strings.Contains(said, "marks 'other/z.go' blocked by scope") {
		t.Fatalf("the blocked-by-scope warning does not read the same list:\n%s", said)
	}
}

// An inherited list is shown expanded, in a correction brief and in an
// amendment, and it is the scope that the settle reads.
func TestSoh961OwnedInheritedListIsShown(t *testing.T) {
	f := soh961Fixture(t)
	_, report, _ := soh961Dispatch(t, f, soh961Brief(f, "- dir/a.go"))
	soh961Settle(t, f, report, "## Files changed\nNone.\n")
	prompt, _, _ := soh961Dispatch(t, f, soh961Brief(f, "- inherit: previous brief\n- dir/b.go"))
	if got := soh961Block(prompt); strings.Join(got, "|") != "dir/b.go|dir/a.go" {
		t.Fatalf("correction block = %q", got)
	}
	prompt, report, _ = soh961Dispatch(t, f, "# Owned files\n- inherit: previous brief\n- other/z.go\n", "--amend")
	if got := soh961Block(prompt); strings.Join(got, "|") != "other/z.go|dir/b.go|dir/a.go" {
		t.Fatalf("amendment block = %q", got)
	}
	for _, file := range []string{"dir/a.go", "other/z.go"} {
		reopenDispatchWrite(t, filepath.Join(f.root, file), "edited\n")
	}
	said := soh961Settle(t, f, report, "- [partial] x blocked-by-scope: dir/a.go:1 — edit\n\n## Files changed\n- `dir/a.go`\n- `other/z.go`\n")
	outside := soh961Outside(said)
	if !strings.HasSuffix(outside, "Owned files: brief.md") || !strings.Contains(said, "marks 'dir/a.go' blocked by scope") {
		t.Fatalf("settle disagrees with the block:\n%s", said)
	}
}

// TestSoh961OwnedReadersAgreeOnEachItem is E7: for one item, every reader
// gives the list written here. The slice size and the scope check count the
// lint's tokens (dispatch.sliceOwnedItemTokens), so the lint column covers
// them. The overlap reader keeps an absolute path as written: it compares
// briefs of different trees and converts later (ownedPathForOverlap).
func TestSoh961OwnedReadersAgreeOnEachItem(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "Makefile"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		item string
		want []string
	}{
		{"- internal/x/a.go, b.go, c.go", []string{"internal/x/a.go", "b.go", "c.go"}},
		{"- dir/ (test files)", []string{"dir/"}},
		{"- dir/ only the tests", []string{"dir/"}},
		{"- `a.go`, `b.go`, `c.go`", []string{"a.go", "b.go", "c.go"}},
		{"- `a.go, b.go, c.go`", []string{"a.go, b.go, c.go"}},
		{"- internal/x/a.go — note", []string{"internal/x/a.go"}},
		{"- a/x.go — like `b/y.go`", []string{"a/x.go"}},
		{"- `a/x.go` — like b/y.go", []string{"a/x.go"}},
		{"- helpers — `x.go`", nil},
		{"- none_test.go", []string{"none_test.go"}},
		{"- a.go\nDo not edit `b.go`.", []string{"a.go"}},
		{"- a.go\n\nc.go", []string{"a.go"}},
		{"- `a.go`,\n  `b.go`", []string{"a.go", "b.go"}},
		{"- a.go — long,\n  like `b.go`", []string{"a.go"}},
		{"a.go\nThe rest is in `b.go`.", []string{"a.go"}},
		{"- a.go - note", []string{"a.go"}},
		{"- internal/**/*.go", []string{"internal/**/*.go"}},
		{"- `my docs/a.md`", []string{"my docs/a.md"}},
		{"- app/(group)/page.tsx", []string{"app/(group)/page.tsx"}},
		{"- app/[id].ts", []string{"app/[id].ts"}},
		{"- src/{a,b}.go", []string{"src/{a,b}.go"}},
		{"- dir/ and x/a.go", []string{"dir/", "x/a.go"}},
		{"  - x/a.go", []string{"x/a.go"}},
		{"- `Makefile` and `x/a.go`", []string{"Makefile", "x/a.go"}},
		{"- inherit: previous brief", nil},
		{"- new tests", nil},
		{"- n/a", nil},
		{"- None.", nil},
		{"<!-- like `src/lib/a.ts` -->", nil},
		{"- dir/a.go\n### More\ndir/b.go", []string{"dir/a.go"}},
		{"dir/b.go\n### More\n- dir/a.go", []string{"dir/a.go"}},
	} {
		t.Run(tc.item, func(t *testing.T) {
			body := "Worktree: " + tree + "\n\n# Owned files\n" + tc.item + "\n"
			var lint []string
			lines, _ := gittree.OwnedLines(body, nil)
			for _, line := range lines {
				read, _ := gittree.OwnedItemLintTokensAnchored(line, tree)
				lint = append(lint, read...)
			}
			readers := map[string][]string{
				"lint":    lint,
				"overlap": ownedPathsIn(body, nil, tree, false),
				"audit":   gittree.OwnedSectionPaths(strings.Split(tc.item, "\n"), tree),
				"wait":    waitpkg.OwnedFilesFromBrief(body),
			}
			for name, got := range readers {
				if strings.Join(got, "|") != strings.Join(tc.want, "|") {
					t.Errorf("%s reads %q, want %q", name, got, tc.want)
				}
			}
		})
	}
}

// The review's first case: a sentence under the list gives the worker nothing
// and the settle does not say that it had permission.
func TestSoh961OwnedSentenceIsNoPermission(t *testing.T) {
	f := soh961Fixture(t)
	prompt, report, _ := soh961Dispatch(t, f, soh961Brief(f, "- dir/a.go\n\nDo not edit `dir/a_test.go`: another worker owns it."))
	if strings.Contains(prompt, soh961Title) {
		t.Fatalf("block = %q, want none", soh961Block(prompt))
	}
	reopenDispatchWrite(t, filepath.Join(f.root, "dir/a.go"), "edited\n")
	reopenDispatchWrite(t, filepath.Join(f.root, "dir/a_test.go"), "edited\n")
	said := soh961Settle(t, f, report, "- [partial] x blocked-by-scope: dir/a_test.go:1 — edit\n\n## Files changed\n- `dir/a.go`\n- `dir/a_test.go`\n")
	if strings.Contains(said, "had permission to edit it") {
		t.Fatalf("the settle reads the sentence as permission:\n%s", said)
	}
	if outside := soh961Outside(said); !strings.Contains(outside, "dir/a_test.go") || strings.Contains(outside, "dir/a.go") {
		t.Fatalf("outside warning = %q, want dir/a_test.go and not dir/a.go", outside)
	}
}

// An alias heading, built-in or configured, is one section for the lint, the
// block and the settle.
func TestSoh961OwnedAliasHeading(t *testing.T) {
	for _, heading := range []string{"# Arquivos", "# My paths"} {
		t.Run(heading, func(t *testing.T) {
			f := soh961Fixture(t)
			f.env["SOHO_BRIEF_LINT_ALIASES"] = "Owned files=My paths"
			body := strings.Replace(soh961Brief(f, "- dir/a.go, z.go"), "# Owned files", heading, 1)
			prompt, report, stderr := soh961Dispatch(t, f, body)
			if got := strings.Join(soh961Block(prompt), "|"); got != "dir/a.go|other/z.go" {
				t.Fatalf("block = %q", got)
			}
			if !strings.Contains(stderr, "names more than one path") {
				t.Fatalf("the lint is silent: %s", stderr)
			}
			for _, file := range []string{"dir/a.go", "dir/b.go", "other/z.go"} {
				reopenDispatchWrite(t, filepath.Join(f.root, file), "edited\n")
			}
			said := soh961Settle(t, f, report, "## Files changed\n- `dir/a.go`\n- `dir/b.go`\n- `other/z.go`\n")
			outside := soh961Outside(said)
			if !strings.Contains(outside, "dir/b.go") || strings.Contains(outside, "dir/a.go") || strings.Contains(outside, "other/z.go") {
				t.Fatalf("outside warning = %q, want dir/b.go and no listed file\n%s", outside, said)
			}
		})
	}
}

// An amendment without Worktree: reads its items in the tree of the task, not
// in the folder of the worker, which can be another checkout.
func TestSoh961OwnedAmendmentKeepsTheTaskTree(t *testing.T) {
	f := soh961Fixture(t)
	other := t.TempDir()
	roster := filepath.Join(f.root, "state", "ws", "agents.tsv")
	raw, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(string(raw), "\n")
	moved := false
	for i, row := range rows {
		if cols := strings.Split(row, "\t"); cols[0] == "worker" && len(cols) > 6 {
			cols[6], moved = other, true
			rows[i] = strings.Join(cols, "\t")
		}
	}
	if !moved {
		t.Fatalf("no worker row with a folder: %q", raw)
	}
	reopenDispatchWrite(t, roster, strings.Join(rows, "\n"))
	soh961Dispatch(t, f, soh961Brief(f, "- dir/a.go"))
	prompt, _, _ := soh961Dispatch(t, f, "# Owned files\n- "+filepath.ToSlash(f.root)+"/dir/b.go (parser)\n- z.go\n", "--amend")
	if got := strings.Join(soh961Block(prompt), "|"); got != "dir/b.go|other/z.go" {
		t.Fatalf("block = %q, want the paths of the task's tree", got)
	}
}

// Of two sections that the lint accepts, every reader takes the exact title.
func TestSoh961OwnedReadersTakeTheExactTitle(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"a Portuguese title first", "## Arquivos (lidos)\n- dir/b.go\n## Owned files\n- dir/a.go\n", "dir/a.go"},
		{"another worker first", "## Owned by another worker\n- dir/b.go\n## Owned files\n- dir/a.go\n", "dir/a.go"},
		{"another worker alone", "## Forbidden\nNo push.\n### Owned by another worker\n- dir/b.go\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sidecar := filepath.Join(dir, "w.dispatch.json")
			reopenDispatchWrite(t, sidecar, "{}")
			reopenDispatchWrite(t, filepath.Join(dir, "w.brief.md"), tc.body)
			audit, _ := gittree.EffectiveOwned(sidecar, "w")
			lint, _ := gittree.OwnedLines(tc.body, nil)
			for name, got := range map[string][]string{
				"lint":    gittree.OwnedSectionPaths(lint, ""),
				"overlap": ownedPaths(tc.body, nil),
				"audit":   audit,
				"wait":    waitpkg.OwnedFilesFromBrief(tc.body),
			} {
				if strings.Join(got, "|") != tc.want {
					t.Errorf("%s reads %q, want %q", name, got, tc.want)
				}
			}
		})
	}
}

// An amendment that lists files of another worker, or whose title goes on in
// words, keeps the scope of the task.
func TestSoh961OwnedAmendmentHeadingKeepsTheScope(t *testing.T) {
	for _, heading := range []string{"## Owned by another worker", "## Owned files added by this amendment", "## Note"} {
		t.Run(heading, func(t *testing.T) {
			f := soh961Fixture(t)
			f.env["SOHO_BRIEF_LINT_ALIASES"] = "Owned files=My paths"
			// The scope is the one of the latest brief with a section: the first
			// amendment, under a configured heading.
			soh961Dispatch(t, f, strings.Replace(soh961Brief(f, "- dir/b.go"), "# Owned files", "# My paths", 1))
			soh961Dispatch(t, f, "## My paths\n- dir/a.go\n", "--amend")
			_, report, stderr := soh961Dispatch(t, f, heading+"\n- other/z.go\n", "--amend")
			if named := strings.Contains(stderr, "is not read as the Owned files section"); named != strings.Contains(heading, "Owned files") {
				t.Fatalf("named = %t: %s", named, stderr)
			}
			for _, file := range []string{"dir/a.go", "dir/b.go", "other/z.go"} {
				reopenDispatchWrite(t, filepath.Join(f.root, file), "edited\n")
			}
			outside := soh961Outside(soh961Settle(t, f, report, "## Files changed\n- `dir/a.go`\n- `dir/b.go`\n- `other/z.go`\n"))
			if strings.Contains(outside, "dir/a.go") || !strings.Contains(outside, "dir/b.go") || !strings.Contains(outside, "other/z.go") {
				t.Fatalf("outside warning = %q, want dir/b.go and other/z.go", outside)
			}
		})
	}
}
