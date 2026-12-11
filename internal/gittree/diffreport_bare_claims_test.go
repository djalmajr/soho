package gittree

// SOH-684: inside a recognized Files changed section, a list item whose
// first token is a bare path counts as a claim, exactly like a backticked
// path. Outside the section, in prose, or as a plain first word, it does
// not.

import (
	"path/filepath"
	"reflect"
	"testing"
)

func bareClaimRels(t *testing.T, tree, report string) []string {
	t.Helper()
	claims, recognized := diffFileClaims(tree, report)
	if !recognized {
		t.Fatalf("section not recognized in %q", report)
	}
	rels := []string{}
	for _, c := range claims {
		rels = append(rels, c.rel)
	}
	return rels
}

func TestDiffBareClaimTokenSkedlyItems(t *testing.T) {
	lines := []string{
		"- playwright.config.ts — added the e2e config",
		"- package.json — added the test script",
		"- .github/workflows/e2e.yaml — runs e2e in CI",
	}
	want := []string{"playwright.config.ts", "package.json", ".github/workflows/e2e.yaml"}
	for i, line := range lines {
		if got := diffBareClaimToken(line, "darwin"); got != want[i] {
			t.Fatalf("[E1] diffBareClaimToken(%q) = %q, want %q", line, got, want[i])
		}
	}
	report := "Completed.\n\n## Files changed\n" + lines[0] + "\n" + lines[1] + "\n" + lines[2] + "\n"
	if got := bareClaimRels(t, t.TempDir(), report); !reflect.DeepEqual(got, want) {
		t.Fatalf("[E1] claims = %v, want %v", got, want)
	}
}

func TestDiffBareClaimTokenVariants(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		{"- src/a.go — changed", "src/a.go"},
		{"* src/a.go — changed", "src/a.go"},
		{"1. src/a.go — changed", "src/a.go"},
		{"  - src/a.go - changed", "src/a.go"},
		{"- src/a.go – changed", "src/a.go"},
		{"- src/a.go: changed", "src/a.go"},
		{"- src/a.go:", "src/a.go"},
		{"- src/a.go, changed", "src/a.go"},
		{"- src/a.go,", "src/a.go"},
		{"- src/", "src/"},
		{"- `src/a.go` — changed", ""},
		{"See src/a.go for details", ""},
		{"- Updated the README to explain setup", ""},
	}
	for _, tc := range cases {
		if got := diffBareClaimToken(tc.line, "darwin"); got != tc.want {
			t.Fatalf("diffBareClaimToken(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestDiffFileClaimsBareSentenceIsNoClaim(t *testing.T) {
	report := "Completed.\n\n## Files changed\n- Updated the README to explain setup\n- `src/b.go`\n"
	if got := bareClaimRels(t, t.TempDir(), report); !reflect.DeepEqual(got, []string{"src/b.go"}) {
		t.Fatalf("[E2] claims = %v, want only src/b.go", got)
	}
}

func TestDiffFileClaimsBareOutsideSectionIsNoClaim(t *testing.T) {
	report := "Intro mentions playwright.config.ts here.\n\n## Files changed\n" +
		"playwright.config.ts mentioned in prose inside the section.\n" +
		"- `src/b.go`\n\n## Next section\n- playwright.config.ts — outside, after the section ended\n"
	if got := bareClaimRels(t, t.TempDir(), report); !reflect.DeepEqual(got, []string{"src/b.go"}) {
		t.Fatalf("[E3] claims = %v, want only src/b.go", got)
	}
}

func TestDiffBareClaimTokenURLIsNoClaim(t *testing.T) {
	line := "- https://example.com/a.b — documentation"
	if got := diffBareClaimToken(line, "darwin"); got != "" {
		t.Fatalf("[E4] diffBareClaimToken(%q) = %q, want empty", line, got)
	}
	report := "Completed.\n\n## Files changed\n" + line + "\n- `src/b.go`\n"
	if got := bareClaimRels(t, t.TempDir(), report); !reflect.DeepEqual(got, []string{"src/b.go"}) {
		t.Fatalf("[E4] claims = %v, want only src/b.go", got)
	}
}

func TestDiffFileClaimsBacktickStillWorks(t *testing.T) {
	report := "Completed.\n\n## Files changed\n- `src/a.go` — backticked first\n- see `src/b.go` for details\n- src/c.go — bare after backticked items\n"
	want := []string{"src/a.go", "src/b.go", "src/c.go"}
	if got := bareClaimRels(t, t.TempDir(), report); !reflect.DeepEqual(got, want) {
		t.Fatalf("[E5] claims = %v, want %v", got, want)
	}
}

func TestDiffFileClaimsBareHostileAndAbsolute(t *testing.T) {
	tree := filepath.Join(t.TempDir(), "tree")
	report := "Completed.\n\n## Files changed\n" +
		"- ../../etc/passwd — escapes the tree\n" +
		"- /outside-tree/src/a.go — absolute outside\n" +
		"- " + filepath.Join(tree, "src", "a.go") + " — absolute inside\n"
	want := []string{"src/a.go"}
	if got := bareClaimRels(t, tree, report); !reflect.DeepEqual(got, want) {
		t.Fatalf("claims = %v, want %v (hostile bare tokens handled like backticked ones)", got, want)
	}
}

// SOH-684 review F1: the folder marker, the win32 backslash separator and
// an unspaced em/en dash each change what a bare claim covers.
func TestDiffBareClaimTokenWin32AndDash(t *testing.T) {
	cases := []struct{ line, goos, want string }{
		{`- src\a — x`, "win32", `src\a`},
		{`- src\a — x`, "darwin", ""},
		{"- a.go—b", "darwin", "a.go"},
		{"- a.go–b", "darwin", "a.go"},
	}
	for _, tc := range cases {
		if got := diffBareClaimToken(tc.line, tc.goos); got != tc.want {
			t.Fatalf("diffBareClaimToken(%q, %q) = %q, want %q", tc.line, tc.goos, got, tc.want)
		}
	}
}

func TestDiffFileClaimsBareFolderMarker(t *testing.T) {
	tree := t.TempDir()
	claims, recognized := diffFileClaims(tree, "## Files changed\n- src/ — whole folder\n- main.go — one file\n")
	if !recognized || len(claims) != 2 {
		t.Fatalf("claims = %+v, recognized = %v; want two claims", claims, recognized)
	}
	if claims[0].rel != "src" || !claims[0].folder {
		t.Fatalf("folder claim = %+v, want rel src with the folder marker", claims[0])
	}
	if claims[1].rel != "main.go" || claims[1].folder {
		t.Fatalf("file claim = %+v, want rel main.go without the folder marker", claims[1])
	}
}
