package gittree

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
)

// patchText joins the lines of one patch and ends it with the newline Git
// writes after its last line.
func patchText(lines ...string) string {
	return strings.Join(lines, "\n") + "\n"
}

// e2eAlwaysPatch removes the always() guard from a workflow hunk whose old
// side starts at line 2: the guard sits on old-side line 6, followed by a
// second removed line and its replacement.
var e2eAlwaysPatch = patchText(
	"diff --git a/.github/workflows/e2e.yaml b/.github/workflows/e2e.yaml",
	"index 1111111..2222222 100644",
	"--- a/.github/workflows/e2e.yaml",
	"+++ b/.github/workflows/e2e.yaml",
	"@@ -2,7 +2,6 @@ jobs:",
	"   e2e:",
	"     runs-on: ubuntu-latest",
	"     steps:",
	"       - uses: actions/checkout@v4",
	"-      - if: ${{ always() }}",
	"-        run: echo after failure",
	"+      - run: echo after failure",
	"       - run: make test",
)

// TestRemovedBehaviorGuards pins the single-file patch reader: hunk ranges,
// the old-side line numbers, moved/re-added pairing, and the refusal of
// malformed, overflowing, incomplete and combined input.
func TestRemovedBehaviorGuards(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		patch    string
		want     []removedGuard
		complete bool
		wantErr  bool
	}{
		{
			name:     "workflow removal",
			path:     ".github/workflows/e2e.yaml",
			patch:    e2eAlwaysPatch,
			want:     []removedGuard{{oldLine: 6, category: guardAlways}},
			complete: true,
		},
		{
			name: "caller path decides, metadata path ignored",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --git a/notes.md b/notes.md",
				"--- a/notes.md",
				"+++ b/notes.md",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			want:     []removedGuard{{oldLine: 1, category: guardAlways}},
			complete: true,
		},
		{
			name:     "caller path unrelated to metadata",
			path:     "notes.md",
			patch:    e2eAlwaysPatch,
			complete: true,
		},
		{
			name: "context guard is not a removal",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,3 +1,3 @@",
				" name: ci",
				" if: ${{ always() }}",
				"-run: make test",
				"+run: make test -v",
			),
			complete: true,
		},
		{
			name: "content beginning with dashes stays content",
			path: "internal/x/file.go",
			patch: patchText(
				"diff --git a/internal/x/file.go b/internal/x/file.go",
				"index 1111111..2222222 100644",
				"--- a/internal/x/file.go",
				"+++ b/internal/x/file.go",
				"@@ -1,4 +1,3 @@",
				" package x",
				"--- not a header",
				"+++ not an addition header",
				" if err != nil {",
				"-if err == nil {",
			),
			want:     []removedGuard{{oldLine: 4, category: guardGoIf}},
			complete: true,
		},
		{
			name: "crlf source content",
			path: ".github/workflows/ci.yml",
			patch: "--- a/.github/workflows/ci.yml\n" +
				"+++ b/.github/workflows/ci.yml\n" +
				"@@ -1,2 +1,2 @@\n" +
				" name: ci\r\n" +
				"-if: ${{ always() }}\r\n" +
				"+if: ${{ success() }}\r\n",
			want:     []removedGuard{{oldLine: 2, category: guardAlways}},
			complete: true,
		},
		{
			name: "no newline marker after hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,2 +1,1 @@",
				" name: ci",
				"-if: ${{ always() }}",
				`\ No newline at end of file`,
			),
			want:     []removedGuard{{oldLine: 2, category: guardAlways}},
			complete: true,
		},
		{
			name: "no newline marker inside hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				`\ No newline at end of file`,
				"+if: ${{ success() }}",
				`\ No newline at end of file`,
			),
			want:     []removedGuard{{oldLine: 1, category: guardAlways}},
			complete: true,
		},
		{
			name: "insertion only",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,0 +2,2 @@",
				"+if: ${{ always() }}",
				"+run: make test",
			),
			complete: true,
		},
		{
			name: "multiple hunks with moved guard",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -2,1 +2,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
				"@@ -10,0 +10,1 @@",
				"+if: ${{ always() }}",
			),
			complete: true,
		},
		{
			name: "multiple hunks report in patch order",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -4,1 +4,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ cancelled() }}",
				"@@ -20,1 +20,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ always() && ok }}",
			),
			want: []removedGuard{
				{oldLine: 4, category: guardAlways},
				{oldLine: 20, category: guardAlways},
			},
			complete: true,
		},
		{
			name: "changed condition keeps removal",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -5,1 +5,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ always() && github.event_name == 'push' }}",
			),
			want:     []removedGuard{{oldLine: 5, category: guardAlways}},
			complete: true,
		},
		{
			name: "identical re-addition is still present",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+  if: ${{ always() }}  ",
			),
			complete: true,
		},
		{
			name: "duplicate counts keep the later removal",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,3 +1,2 @@",
				"-if: ${{ always() }}",
				"-if: ${{ always() }}",
				"+if: ${{ always() }}",
				" tail: ok",
			),
			want:     []removedGuard{{oldLine: 2, category: guardAlways}},
			complete: true,
		},
		{
			name: "context does not suppress a removal",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,3 +1,2 @@",
				" if: ${{ always() }}",
				"-if: ${{ always() }}",
				" run: make test",
			),
			want:     []removedGuard{{oldLine: 2, category: guardAlways}},
			complete: true,
		},
		{
			name: "new file zero old range",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml",
				"new file mode 100644",
				"index 0000000..2222222",
				"--- /dev/null",
				"+++ b/.github/workflows/ci.yml",
				"@@ -0,0 +1,2 @@",
				"+name: ci",
				"+if: ${{ always() }}",
			),
			complete: true,
		},
		{
			name: "deleted file zero new range",
			path: "internal/x/file.go",
			patch: patchText(
				"diff --git a/internal/x/file.go b/internal/x/file.go",
				"deleted file mode 100644",
				"index 1111111..0000000",
				"--- a/internal/x/file.go",
				"+++ /dev/null",
				"@@ -1,2 +0,0 @@",
				"-package x",
				"-if err != nil {",
			),
			want:     []removedGuard{{oldLine: 2, category: guardGoIf}},
			complete: true,
		},
		{
			name: "omitted counts mean one",
			path: "internal/x/file.go",
			patch: patchText(
				"--- a/internal/x/file.go",
				"+++ b/internal/x/file.go",
				"@@ -3 +3 @@",
				"-if err != nil {",
				"+if err == nil {",
			),
			want:     []removedGuard{{oldLine: 3, category: guardGoIf}},
			complete: true,
		},
		{
			name: "trailing context",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,4 +1,4 @@",
				" name: ci",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
				" run: make test",
				" on: push",
			),
			want:     []removedGuard{{oldLine: 2, category: guardAlways}},
			complete: true,
		},
		{
			name:     "empty patch",
			path:     ".github/workflows/ci.yml",
			patch:    "",
			complete: true,
		},
		{
			name: "metadata only",
			path: "script.sh",
			patch: patchText(
				"diff --git a/script.sh b/script.sh",
				"old mode 100644",
				"new mode 100755",
			),
			complete: true,
		},
		{
			name: "binary patch",
			path: "image.png",
			patch: patchText(
				"diff --git a/image.png b/image.png",
				"index 1111111..2222222 100644",
				"Binary files a/image.png and b/image.png differ",
			),
		},
		{
			name: "binary patch with payload",
			path: "image.png",
			patch: patchText(
				"diff --git a/image.png b/image.png",
				"index 1111111..2222222 100644",
				"GIT binary patch",
				"literal 4",
				"LcmZQzU|;|M00aO+0RR91",
			),
		},
		{
			name: "binary payload is opaque",
			path: "image.png",
			patch: patchText(
				"diff --git a/image.png b/image.png",
				"index 1111111..2222222 100644",
				"GIT binary patch",
				"literal 4",
				"@@ -1,1 +1,1 @@",
				"--- a/image.png",
				"+++ b/image.png",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
		},
		{
			name: "mixed binary then text",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml",
				"index 1111111..2222222 100644",
				"Binary files a/.github/workflows/ci.yml and b/.github/workflows/ci.yml differ",
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "mixed text then binary",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml",
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
				"Binary files a/.github/workflows/ci.yml and b/.github/workflows/ci.yml differ",
			),
			wantErr: true,
		},

		// Malformed, overflowing, incomplete and combined inputs.

		{
			name: "hunk without a file header",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "truncated hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,2 +1,2 @@",
				"-if: ${{ always() }}",
			),
			wantErr: true,
		},
		{
			name: "hunk overflows its counts",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				" a",
				" b",
			),
			wantErr: true,
		},
		{
			name: "deletion overflows a zero old range",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -0,0 +1,1 @@",
				"-if: ${{ always() }}",
				"+name: ci",
			),
			wantErr: true,
		},
		{
			name: "numeric overflow",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -99999999999999999999,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "range overflow",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -"+strconv.Itoa(math.MaxInt)+",2 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "combined hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --cc .github/workflows/ci.yml",
				"index 1111111,2222222..3333333",
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@@ -1,2 -1,2 +1,3 @@@",
				"  name: ci",
				"- if: ${{ always() }}",
				" +if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "combined hunk after plain header",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@@ -1,2 -1,2 +1,3 @@@",
				"  name: ci",
			),
			wantErr: true,
		},
		{
			name: "invalid marker inside hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"xif: ${{ always() }}",
			),
			wantErr: true,
		},
		{
			name: "duplicate old header",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
			),
			wantErr: true,
		},
		{
			name: "two files in one patch",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml",
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
				"diff --git a/.github/workflows/e2e.yaml b/.github/workflows/e2e.yaml",
				"--- a/.github/workflows/e2e.yaml",
				"+++ b/.github/workflows/e2e.yaml",
				"@@ -1,1 +1,1 @@",
				"-if: ${{ always() }}",
				"+if: ${{ success() }}",
			),
			wantErr: true,
		},
		{
			name: "unfinished file header",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
			),
			wantErr: true,
		},
		{
			name: "blank line outside a hunk",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"",
				"+++ b/.github/workflows/ci.yml",
			),
			wantErr: true,
		},
		{
			name: "unrecognized line",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"not a diff line",
			),
			wantErr: true,
		},
		{
			name: "missing closing marker",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				"@@ -1,1 +1,1",
				"-if: ${{ always() }}",
			),
			wantErr: true,
		},
		{
			name: "no-newline marker without content",
			path: ".github/workflows/ci.yml",
			patch: patchText(
				"--- a/.github/workflows/ci.yml",
				"+++ b/.github/workflows/ci.yml",
				`\ No newline at end of file`,
			),
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := removedBehaviorGuards(tt.path, tt.patch)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("removedBehaviorGuards() = %+v, want an error", got)
				}
				if len(got.removals) != 0 || got.complete {
					t.Fatalf("refused patch returned conclusions: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("removedBehaviorGuards() error: %v", err)
			}
			if !reflect.DeepEqual(got.removals, tt.want) {
				t.Fatalf("removals = %+v, want %+v", got.removals, tt.want)
			}
			if got.complete != tt.complete {
				t.Fatalf("complete = %v, want %v", got.complete, tt.complete)
			}
		})
	}

	// A dense patch with many duplicate removals and additions: the count
	// pass consumes exactly one removal per addition, so the later half of
	// the removals stays visible and no addition counts twice.
	t.Run("dense duplicate counts", func(t *testing.T) {
		const removed, added = 500, 250
		lines := []string{
			"--- a/.github/workflows/ci.yml",
			"+++ b/.github/workflows/ci.yml",
			fmt.Sprintf("@@ -1,%d +1,%d @@", removed, added),
		}
		for i := 0; i < removed; i++ {
			lines = append(lines, "-if: ${{ always() }}")
		}
		for i := 0; i < added; i++ {
			lines = append(lines, "+if: ${{ always() }}")
		}
		got, err := removedBehaviorGuards(".github/workflows/ci.yml", patchText(lines...))
		if err != nil {
			t.Fatal(err)
		}
		if !got.complete {
			t.Fatal("dense patch reported incomplete")
		}
		if len(got.removals) != removed-added {
			t.Fatalf("removals = %d, want %d", len(got.removals), removed-added)
		}
		first, last := got.removals[0].oldLine, got.removals[len(got.removals)-1].oldLine
		if first != added+1 || last != removed {
			t.Fatalf("removals span %d..%d, want %d..%d", first, last, added+1, removed)
		}
	})
}

// TestRemovedBehaviorGuardPatch runs the reader on one-file Git diffs the Git
// CLI produces in a disposable tree: the workflow always() regression with
// ordinary context and with zero context (-U0), the shape the later caller
// feeds. The production reader stays pure; only the fixture runs Git.
func TestRemovedBehaviorGuardPatch(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + filepath.Dir(gitBin),
		"HOME=" + root,
		"USERPROFILE=" + root,
		"XDG_CONFIG_HOME=" + root,
		"TMPDIR=" + root,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=Fixture",
		"GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture",
		"GIT_COMMITTER_EMAIL=fixture@example.invalid",
	}
	if runtime.GOOS == "windows" {
		// Git for Windows needs SystemRoot, which this minimal environment
		// lacks.
		env = append(env, "SystemRoot="+testutil.HostSystemRoot())
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-C", repo}, args...)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q", "-b", "main")
	const workflowPath = ".github/workflows/e2e.yaml"
	file := filepath.Join(repo, filepath.FromSlash(workflowPath))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	before := "name: e2e\n" +
		"on: push\n" +
		"jobs:\n" +
		"  e2e:\n" +
		"    runs-on: ubuntu-latest\n" +
		"    steps:\n" +
		"      - uses: actions/checkout@v4\n" +
		"      - if: ${{ always() }}\n" +
		"        run: echo after failure\n" +
		"      - run: make test\n"
	if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-qm", "fixture")
	after := strings.Replace(before, "      - if: ${{ always() }}\n", "", 1)
	if err := os.WriteFile(file, []byte(after), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "context", args: []string{"diff", "--", workflowPath}},
		{name: "zero context", args: []string{"diff", "-U0", "--", workflowPath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := run(tc.args...)
			got, err := removedBehaviorGuards(workflowPath, patch)
			if err != nil {
				t.Fatalf("removedBehaviorGuards() error: %v\npatch:\n%s", err, patch)
			}
			if !got.complete {
				t.Fatalf("patch reported incomplete:\n%s", patch)
			}
			want := []removedGuard{{oldLine: 8, category: guardAlways}}
			if !reflect.DeepEqual(got.removals, want) {
				t.Fatalf("removals = %+v, want %+v\npatch:\n%s", got.removals, want, patch)
			}
		})
	}
}
