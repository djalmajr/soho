package wait

// SOH-804: a citation that is not a file at the worktree root and that no
// SOH-783 base resolves is matched against the worktree's tracked files by
// unique suffix (git ls-files, once per call): a unique match resolves it
// and keeps the span check, several matches earn one ambiguity warning
// naming up to 3 candidates, zero keep the warning. node_modules and
// ellipsis-elided citations are skipped; a failing git listing behaves as
// today (warn, never crash). The fixtures are temp Git repos under
// t.TempDir() so `git ls-files` lists exactly the staged files.

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh804Repo writes the fixture files and turns root into a Git repository
// with them staged, so `git ls-files` lists exactly the map's keys. The
// fixture git runs carry their own minimal environment (testutil.HostPath,
// a private home, no system config), like observeGit in observe_test.go.
func soh804Repo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = []string{
			"PATH=" + testutil.HostPath(), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "--all")
	return root
}

// soh804Write adds one file to an existing fixture tree without staging
// it, for the tracked-versus-untracked variant.
func soh804Write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh804BareNameResolvesByUniqueSuffix: field cases 1 and 3 — a bare
// base name with a line, a range, or after the full path appeared earlier
// in the same report resolves against the unique tracked match and warns
// nothing.
func TestSoh804BareNameResolvesByUniqueSuffix(t *testing.T) {
	root := soh804Repo(t, map[string]string{
		"internal/wait/caller_check.go": soh783Lines(230),
		"pkg/ui/name.tsx":               soh783Lines(200),
	})
	text := "# Report\n\n" +
		"- full path first `internal/wait/caller_check.go:10`.\n" +
		"- bare range `caller_check.go:213-227`, bare line `name.tsx:124`, bare range `name.tsx:10-20`.\n" +
		"- bare after the full path `caller_check.go:5` and `name.tsx:1`.\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("warnings = %v, want none: every bare name matches exactly one tracked file", got)
	}
}

// TestSoh804SubdirectoryRelativeResolvesWithoutBase: field case 2 — a path
// relative to a package subdirectory that the SOH-783 bases do not resolve
// (no bases, no Files changed section) resolves by unique suffix.
func TestSoh804SubdirectoryRelativeResolvesWithoutBase(t *testing.T) {
	root := soh804Repo(t, map[string]string{
		"packages/ui/tests/foo.ts": soh783Lines(20),
	})
	text := "# Report\n\n- subpackage-relative `tests/foo.ts:12` with no base.\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("warnings = %v, want none: the unique tracked suffix resolves the claim", got)
	}
}

// TestSoh804ZeroMatchesKeepWarning: the [boundary] marker — a citation
// that matches no tracked file keeps today's warning.
func TestSoh804ZeroMatchesKeepWarning(t *testing.T) {
	root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
	text := "# Report\n\n- nowhere `nope/nothere.go:1` and bare `ghost.go:9`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (both citations match nothing tracked)", got)
	}
	joined := ""
	for _, w := range got {
		if w.Kind != WarningCitation {
			t.Fatalf("kind = %q, want %q", w.Kind, WarningCitation)
		}
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`nope/nothere.go:1`", "`ghost.go:9`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack the citation %s", joined, want)
		}
	}
}

// TestSoh804AmbiguousSuffixWarnsWithCandidates: two or more tracked
// matches earn exactly one warning naming up to 3 candidates (the fourth
// tracked file stays unnamed), never the plain "not a file" warning. The
// two-match case is the discriminating one for the unique/ambiguous
// boundary: a unique branch that also accepts two matches resolves it
// silently instead.
func TestSoh804AmbiguousSuffixWarnsWithCandidates(t *testing.T) {
	t.Run("two matches warn", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{
			"alpha/loop.go": soh783Lines(5),
			"beta/loop.go":  soh783Lines(5),
		})
		got := CitationWarnings("worker", "# Report\n\n- ambiguous `loop.go:1`.\n", root)
		if len(got) != 1 {
			t.Fatalf("warnings = %v, want exactly the one ambiguity warning", got)
		}
		msg := got[0].Message
		if !strings.Contains(msg, "which matches several files in the worktree (alpha/loop.go, beta/loop.go)") {
			t.Fatalf("warning %q lacks the candidate preview", msg)
		}
	})
	t.Run("four matches name three", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{
			"alpha/loop.go": soh783Lines(5),
			"beta/loop.go":  soh783Lines(5),
			"gamma/loop.go": soh783Lines(5),
			"delta/loop.go": soh783Lines(5),
		})
		text := "# Report\n\n- ambiguous `loop.go:1`.\n"
		got := CitationWarnings("worker", text, root)
		if len(got) != 1 {
			t.Fatalf("warnings = %v, want exactly the one ambiguity warning", got)
		}
		msg := got[0].Message
		// `git ls-files` lists in sorted order, so the 3-cap drops gamma.
		if !strings.Contains(msg, "which matches several files in the worktree (alpha/loop.go, beta/loop.go, delta/loop.go)") {
			t.Fatalf("warning %q lacks the candidate preview", msg)
		}
		if strings.Contains(msg, "gamma/loop.go") {
			t.Fatalf("warning %q names a fourth candidate past the 3-cap", msg)
		}
	})
}

// TestSoh804SuffixResolvedPastEndWarns: a unique suffix match keeps the
// span check — a line past the resolved file's end still warns, naming
// the resolved path.
func TestSoh804SuffixResolvedPastEndWarns(t *testing.T) {
	root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
	text := "# Report\n\n- past end `loop.go:9` and range past end `loop.go:3-7`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (both spans past the 5-line file)", got)
	}
	joined := ""
	for _, w := range got {
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`loop.go:9`", "`loop.go:3-7`", "past the end of 'internal/wait/loop.go' (5 lines)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %q", joined, want)
		}
	}
}

// TestSoh804SkipsNodeModulesAndEllipsis: field case 4 — citations under a
// node_modules component (leading and nested) and citations elided with a
// leading ellipsis are skipped, so they warn nothing even when no file
// matches them.
func TestSoh804SkipsNodeModulesAndEllipsis(t *testing.T) {
	root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
	text := "# Report\n\n" +
		"- deps `node_modules/left-pad/index.ts:9` and nested `packages/app/node_modules/dep/x.ts:1`.\n" +
		"- elided `…/x.go:12` and `.../y.go:3`.\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("warnings = %v, want none: node_modules and ellipsis citations are skipped", got)
	}
}

// TestSoh804NonGitRootWarnsAsToday: the E4 mutation control — when git
// cannot list the tree (a plain directory, no repository), resolution
// abstains, a missing citation keeps today's warning and a real root file
// still checks its span; nothing crashes.
func TestSoh804NonGitRootWarnsAsToday(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "# Report\n\n- valid `a.go:2`, missing `gone.go:1`, past end `a.go:9`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (missing and past end; the git failure abstains)", got)
	}
	joined := ""
	for _, w := range got {
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`gone.go:1`", "`a.go:9`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %s", joined, want)
		}
	}
}

// TestSoh804SuffixBoundaryAndCaseVariants: the class variants that warn —
// a citation that is a suffix of a longer file name but not at a `/`
// boundary, a case difference on the byte-exact match, and a slash-bearing
// citation naming a directory instead of a file all keep the warning.
func TestSoh804SuffixBoundaryAndCaseVariants(t *testing.T) {
	root := soh804Repo(t, map[string]string{
		"internal/wait/caller_check.go": soh783Lines(20),
		"docs/guide/intro.md":           "a\nb\nc\n",
	})
	text := "# Report\n\n" +
		"- boundary `ller_check.go:1`, case `Caller_check.go:1`, directory `docs/guide:1`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 3 {
		t.Fatalf("warnings = %v, want 3 (boundary, case and directory variants)", got)
	}
	joined := ""
	for _, w := range got {
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`ller_check.go:1`", "`Caller_check.go:1`", "`docs/guide:1`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %s", joined, want)
		}
	}
	if strings.Contains(joined, "caller_check.go:1") {
		t.Fatalf("warnings %q resolved a non-boundary suffix", joined)
	}
}

// TestSoh804ParserRejectedVariantsStaySilent: the class variants the
// citation parser already rejects — an absolute path, a `./`-prefixed path
// and trailing-slash paths (an empty component) — earn no warning and
// read nothing.
func TestSoh804ParserRejectedVariantsStaySilent(t *testing.T) {
	root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
	text := "# Report\n\n- hostile `/etc/hosts.go:1`, dotted `./internal/wait/loop.go:9`, slashed `loop.go/:1` and `docs/guide/:1`.\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("warnings = %v, want none: the parser rejects these spans outright", got)
	}
}

// TestSoh804UnicodeNameResolves: a Unicode file name resolves by its exact
// tracked suffix.
func TestSoh804UnicodeNameResolves(t *testing.T) {
	root := soh804Repo(t, map[string]string{
		"pkg/direção-ü.go": soh783Lines(5),
	})
	text := "# Report\n\n- unicode `direção-ü.go:3` resolves, past end `direção-ü.go:8` warns.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`direção-ü.go:8`") {
		t.Fatalf("warnings = %v, want exactly the past-end unicode citation", got)
	}
}

// TestSoh804OnlyTrackedCount: a citation matching both a tracked file and
// an untracked one on disk counts the tracked match only, so it stays
// unique and silent.
func TestSoh804OnlyTrackedCount(t *testing.T) {
	root := soh804Repo(t, map[string]string{"pkg/loop.go": soh783Lines(5)})
	soh804Write(t, root, "stray/loop.go", "x\n")
	text := "# Report\n\n- untracked twin `loop.go:1` counts the tracked file only.\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("warnings = %v, want none: only tracked files count", got)
	}
}

// TestSoh804AmbiguityPerCitationInOneCall: every citation of one call
// goes through the same once-read listing — three ambiguous citations of
// the same call each earn their own ambiguity warning with the same two
// candidates.
func TestSoh804AmbiguityPerCitationInOneCall(t *testing.T) {
	root := soh804Repo(t, map[string]string{
		"one/shared.go": soh783Lines(9),
		"two/shared.go": soh783Lines(9),
	})
	text := "# Report\n\n- first `shared.go:1`, second `shared.go:2`, third `shared.go:3`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 3 {
		t.Fatalf("warnings = %v, want one ambiguity warning per citation (3)", got)
	}
	for _, w := range got {
		if !strings.Contains(w.Message, "which matches several files in the worktree (one/shared.go, two/shared.go)") {
			t.Fatalf("warning %q lacks the candidates", w.Message)
		}
	}
}

// TestSoh804SkippedShapesCheckRealRootFiles: SOH-804 correction F1 — the
// skip rules apply only after the direct root lookup failed to resolve a
// regular file. A real tracked file under node_modules/ or under a
// literal `…/` or `.../` component that resolves at the root keeps its
// span check (a line past its end warns), while the same shapes that do
// not resolve at the root stay silent as today — the [boundary] marker:
// an ellipsis prefix never resolves as written (the ellipsis is only a
// character when no such directory exists), and the skip still applies
// to it.
func TestSoh804SkippedShapesCheckRealRootFiles(t *testing.T) {
	t.Run("node_modules", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"node_modules/owned.go": "one\ntwo\n"})
		got := CitationWarnings("worker", "# Report\n\n- real `node_modules/owned.go:3`.\n", root)
		if len(got) != 1 || !strings.Contains(got[0].Message, "past the end of 'node_modules/owned.go' (2 lines)") {
			t.Fatalf("warnings = %v, want one past-end warning for the real tracked file", got)
		}
	})
	t.Run("unicode_ellipsis", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"…/owned.go": "one\ntwo\n"})
		got := CitationWarnings("worker", "# Report\n\n- real `…/owned.go:3`.\n", root)
		if len(got) != 1 || !strings.Contains(got[0].Message, "past the end of '…/owned.go' (2 lines)") {
			t.Fatalf("warnings = %v, want one past-end warning for the real tracked file", got)
		}
	})
	t.Run("three_dots", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows drops trailing dots, so a directory named ... cannot exist there")
		}
		root := soh804Repo(t, map[string]string{".../owned.go": "one\ntwo\n"})
		got := CitationWarnings("worker", "# Report\n\n- real `.../owned.go:3`.\n", root)
		if len(got) != 1 || !strings.Contains(got[0].Message, "past the end of '.../owned.go' (2 lines)") {
			t.Fatalf("warnings = %v, want one past-end warning for the real tracked file", got)
		}
	})
	t.Run("unresolved stays silent", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
		text := "# Report\n\n" +
			"- deps `node_modules/ghost/index.ts:9` and elided `…/x.go:12`, `.../y.go:3`.\n"
		if got := CitationWarnings("worker", text, root); len(got) != 0 {
			t.Fatalf("warnings = %v, want none: the skip shapes resolve to no file at the root and stay silent", got)
		}
	})
}

// TestSoh804FailedListingAttemptedOncePerCall: SOH-804 correction F2 — a
// failed `git ls-files` is cached for the rest of the call: two
// unresolved citations in a non-Git root earn today's two warnings from
// exactly one listing attempt. gittree.TrackedFiles has no seam and the
// package is outside this slice's Owned files, so the count is the
// observable effect: a fakecli fake `git` (failing every call, as a
// non-Git root fails the real one) on the test's PATH, whose call log
// records each attempt. The fixture points HOME, USERPROFILE,
// XDG_CONFIG_HOME and TMPDIR at private dirs, like the package's other
// fake-CLI tests.
func TestSoh804FailedListingAttemptedOncePerCall(t *testing.T) {
	bin := t.TempDir()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		t.Setenv(key, home)
	}
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, Code: 128}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOHO_FAKECLI_CONFIG", bin)
	t.Setenv("PATH", bin)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "# Report\n\n- first `gone.go:1`, second `lost.go:2`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (both citations keep the fallback warning)", got)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "git.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("git ls-files calls = %d, want 1: a failed listing is cached for the call", len(calls))
	}
	if argv := strings.Join(calls[0].Argv, " "); !strings.Contains(argv, "ls-files") {
		t.Fatalf("the single call argv = %q, want the ls-files listing", argv)
	}
}

// TestSoh804ListingAttemptedOncePerCallOnSuccess: the [lifetime] marker's
// other half — one listing attempt per call on success too: three
// citations that all need the tracked index (two suffix-resolved, one
// unmatched) still list the tree exactly once, through the same fakecli
// fake `git` counting mechanism as the failure test.
func TestSoh804ListingAttemptedOncePerCallOnSuccess(t *testing.T) {
	bin := t.TempDir()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		t.Setenv(key, home)
	}
	rules := []fakecli.Rule{{AnyArgs: true, StdoutBytes: []byte("pkg/a.go\x00pkg/b.go\x00")}}
	if _, err := fakecli.Install(t, bin, "git", rules); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOHO_FAKECLI_CONFIG", bin)
	t.Setenv("PATH", bin)
	root := t.TempDir()
	soh804Write(t, root, "pkg/a.go", "one\n")
	soh804Write(t, root, "pkg/b.go", "one\ntwo\n")
	text := "# Report\n\n- first `a.go:1`, second `b.go:2`, ghost `ghost.go:1`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`ghost.go:1`") {
		t.Fatalf("warnings = %v, want exactly the unmatched ghost citation", got)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "git.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("git ls-files calls = %d, want 1: the listing is cached for the call", len(calls))
	}
}

// TestSoh804SpacedPathsResolveOrCommandSilence: SOH-804 stage 2
// correction F1 — the whitespace rule lives in the consumer, not the
// parser: a real tracked file whose path carries a space keeps every
// check (an existing line is silent, a line past the end warns), while a
// backticked command whose path part carries whitespace stays silent once
// every resolution (root lookup, bases, tracked suffix) has failed. The
// [boundary] marker: leading and trailing spaces and tabs count as
// whitespace too.
func TestSoh804SpacedPathsResolveOrCommandSilence(t *testing.T) {
	t.Run("F1_1_real_spaced_file_in_range", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"dir with space/file name.go": "one\ntwo\nthree\n"})
		text := "# Report\n\n- real `dir with space/file name.go:2`.\n"
		if got := CitationWarnings("worker", text, root); len(got) != 0 {
			t.Fatalf("warnings = %v, want none: a real tracked file with spaces keeps its in-range citation", got)
		}
	})
	t.Run("F1_2_real_spaced_file_past_end", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"dir with space/file name.go": "one\ntwo\nthree\n"})
		text := "# Report\n\n- past `dir with space/file name.go:9`.\n"
		got := CitationWarnings("worker", text, root)
		if len(got) != 1 || !strings.Contains(got[0].Message, "past the end of 'dir with space/file name.go' (3 lines)") {
			t.Fatalf("warnings = %v, want one past-the-end warning for the real spaced file", got)
		}
	})
	t.Run("F1_3_command_span_stays_silent", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
		text := "# Report\n\n" +
			"- command `go test ./x -run Y foo.go:12` and `go test -run Y foo.go:12` and edges ` a.go:2`, `b.go :3` and `go\tbuild\tfoo.go:5`.\n"
		if got := CitationWarnings("worker", text, root); len(got) != 0 {
			t.Fatalf("warnings = %v, want none: a command span is not a citation of its last word", got)
		}
	})
	t.Run("F1_4_plain_missing_path_keeps_warning", func(t *testing.T) {
		root := soh804Repo(t, map[string]string{"internal/wait/loop.go": soh783Lines(5)})
		text := "# Report\n\n- missing `nope/missing.go:1`.\n"
		got := CitationWarnings("worker", text, root)
		if len(got) != 1 || !strings.Contains(got[0].Message, "but that is not a file in the worktree") {
			t.Fatalf("warnings = %v, want today's not-a-file warning for a plain missing path", got)
		}
	})
}
