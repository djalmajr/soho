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
	if code != 2 || !strings.Contains(stderr, "'dir/ (test files)' is not one path alone") || !strings.Contains(stderr, "'- dir/*_test.go'") {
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
	if code != 1 || !strings.Contains(stderr, "'- dir/a.go' '- dir/b.go'") {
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
		{"three forms", "- dir/a.go (new)\n- new tests\n- `my docs/a.md`", []string{"dir/a.go", "new tests", "my docs/a.md"}},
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
	if got := soh961Block(prompt); strings.Join(got, "|") != "other/z.go|dir/a.go" {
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
	} {
		t.Run(tc.item, func(t *testing.T) {
			body := "Worktree: " + tree + "\n\n# Owned files\n" + tc.item + "\n"
			lint, _ := gittree.OwnedItemLintTokensAnchored(tc.item, tree)
			readers := map[string][]string{
				"lint":    lint,
				"overlap": ownedPathsIn(body, nil, tree, false),
				"audit":   gittree.OwnedSectionPaths([]string{tc.item}, tree),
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
