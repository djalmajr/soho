package gittree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// evidenceFixture is one real Git worktree with a dispatch sidecar. The host
// Git builds it, so the inventory the audit reads is Git's own.
type evidenceFixture struct {
	t       *testing.T
	tree    string
	home    string
	sidecar string
	env     platform.Env
	head    string
}

func newEvidenceFixture(t *testing.T) *evidenceFixture {
	t.Helper()
	home, tree := t.TempDir(), t.TempDir()
	env := platform.Env{}
	testutil.MergeEnv(env, testutil.HermeticGitEnv(testutil.CleanEnv(t)))
	env["HOME"] = home
	env["USERPROFILE"] = home
	env["XDG_CONFIG_HOME"] = filepath.Join(home, "xdg")
	env["TMPDIR"] = filepath.Join(home, "tmp")
	env["GIT_CONFIG_NOSYSTEM"] = "1"
	env["GIT_AUTHOR_NAME"] = "Fixture"
	env["GIT_AUTHOR_EMAIL"] = "fixture@example.invalid"
	env["GIT_COMMITTER_NAME"] = "Fixture"
	env["GIT_COMMITTER_EMAIL"] = "fixture@example.invalid"
	if err := os.MkdirAll(env["TMPDIR"], 0o700); err != nil {
		t.Fatal(err)
	}
	f := &evidenceFixture{t: t, tree: tree, home: home, env: env, sidecar: filepath.Join(home, "state", "worker.dispatch.json")}
	if err := os.MkdirAll(filepath.Dir(f.sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	f.git("init", "-q")
	f.write("pkg/alpha.go", "package alpha\n\nfunc Alpha() int {\n\treturn 1\n}\n")
	f.write("pkg/alpha_test.go", "package alpha\n\nfunc TestAlpha(t *testing.T) {\n}\n\nfunc TestAlphaExtra(t *testing.T) {\n}\n")
	f.write("pkg/sub/nested.go", "package sub\n\nfunc Nested() {}\n")
	f.write("dir with space/name.go", "package spaced\n\nfunc Spaced() {}\n")
	f.write("crlf.go", "package alpha\r\n\r\nfunc TestCRLF(t *testing.T) {\r\n}\r\n")
	f.write("docs/empty.txt", "")
	f.write("docs/gone.go", "package docs\n\nvar Gone = 1\n")
	f.write("docs/binary.bin", "text\x00binary\n")
	f.write("ignored/secret.txt", "not in the inventory\n")
	f.write(".gitignore", "ignored/\n")
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "fixture")
	f.head = f.git("rev-parse", "HEAD")
	f.write("stray.txt", "untracked line\n")
	if err := os.Remove(filepath.Join(tree, "docs", "gone.go")); err != nil {
		t.Fatal(err)
	}
	f.sidecarSet("implementer", tree, f.head)
	return f
}

func (f *evidenceFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.tree}, args...)...)
	cmd.Env = f.env.List()
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *evidenceFixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.tree, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *evidenceFixture) sidecarFields(fields *jsonjs.Object) {
	f.t.Helper()
	if err := core.WriteScratchFile(f.sidecar, jsonjs.Stringify(fields)+"\n"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *evidenceFixture) sidecarSet(role, tree, head string) {
	f.t.Helper()
	f.sidecarFields(jsonjs.O("version", 3, "role", role, "git_tree", tree, "git_head", head, "git_branch", "main"))
}

func (f *evidenceFixture) audit(report string) EvidenceAudit {
	f.t.Helper()
	return AuditEvidenceReferences(f.sidecar, report, f.env)
}

func (f *evidenceFixture) check(report string) EvidenceCheck {
	f.t.Helper()
	audit := f.audit(report)
	if len(audit.Checks) != 1 {
		f.t.Fatalf("checks = %#v, want exactly one", audit.Checks)
	}
	return audit.Checks[0]
}

// fileLine is the one-based line of the first line of a fixture file that
// carries needle.
func (f *evidenceFixture) fileLine(rel, needle string) int {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join(f.tree, filepath.FromSlash(rel)))
	if err != nil {
		f.t.Fatal(err)
	}
	for i, line := range strings.Split(string(body), "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	f.t.Fatalf("%q not found in %s", needle, rel)
	return 0
}

func evidenceReport(tests, mutations []string) string {
	var b strings.Builder
	b.WriteString("## Tests and checks\n\n")
	b.WriteString(strings.Join(tests, "\n"))
	if len(mutations) > 0 {
		b.WriteString("\n\n## Mutations\n\n")
		b.WriteString(strings.Join(mutations, "\n"))
	}
	b.WriteString("\n")
	return b.String()
}

func evidenceTestEntry(path string, line int, name string) string {
	return fmt.Sprintf("- Test reference: `%s:%d` → `%s`", path, line, name)
}

func evidenceMutationEntry(path string, line int) string {
	return fmt.Sprintf("- Mutation reference: `%s:%d`", path, line)
}

func evidenceWantTest(path string, line int, result string) EvidenceCheck {
	return EvidenceCheck{Kind: "test", Path: path, Line: line, Result: result}
}

func evidenceWantMutation(path string, line int, result string) EvidenceCheck {
	return EvidenceCheck{Kind: "mutation", Path: path, Line: line, Result: result}
}

type evidenceCase struct {
	entry string
	want  EvidenceCheck
}

// evidenceCasesAudit renders the entries in report order (tests first, then
// mutations) and assigns each expected check the report line it will occupy:
// the tests section starts at line 3, and the mutations section follows the
// tests, its heading preceded by one blank line and followed by another.
func evidenceCasesAudit(t *testing.T, f *evidenceFixture, tests, mutations []evidenceCase) EvidenceAudit {
	t.Helper()
	testEntries := make([]string, 0, len(tests))
	mutationEntries := make([]string, 0, len(mutations))
	var want []EvidenceCheck
	for i, c := range tests {
		c.want.ReportLine = 3 + i
		want = append(want, c.want)
		testEntries = append(testEntries, c.entry)
	}
	for j, c := range mutations {
		c.want.ReportLine = 6 + len(tests) + j
		want = append(want, c.want)
		mutationEntries = append(mutationEntries, c.entry)
	}
	audit := f.audit(evidenceReport(testEntries, mutationEntries))
	if !reflect.DeepEqual(audit.Checks, want) {
		t.Fatalf("checks = %#v\nwant      %#v", audit.Checks, want)
	}
	return audit
}

func TestAuditEvidenceReferencesResults(t *testing.T) {
	f := newEvidenceFixture(t)
	alpha := f.fileLine("pkg/alpha.go", "func Alpha()")
	alphaTest := f.fileLine("pkg/alpha_test.go", "func TestAlpha(t")
	alphaExtra := f.fileLine("pkg/alpha_test.go", "func TestAlphaExtra(t")
	crlf := f.fileLine("crlf.go", "func TestCRLF(t")
	spaced := f.fileLine("dir with space/name.go", "func Spaced()")
	tests := []evidenceCase{
		{evidenceTestEntry("pkg/alpha_test.go", alphaTest, "TestAlpha"), evidenceWantTest("pkg/alpha_test.go", alphaTest, EvidenceVerified)},
		{evidenceTestEntry("pkg/alpha_test.go", alphaExtra, "TestAlphaExtra"), evidenceWantTest("pkg/alpha_test.go", alphaExtra, EvidenceVerified)},
		{evidenceTestEntry("stray.txt", 1, "untracked line"), evidenceWantTest("stray.txt", 1, EvidenceVerified)},
		{evidenceTestEntry("stray.txt", 1, "untracked line"), evidenceWantTest("stray.txt", 1, EvidenceVerified)},
		{evidenceTestEntry("crlf.go", crlf, "TestCRLF"), evidenceWantTest("crlf.go", crlf, EvidenceVerified)},
		{evidenceTestEntry("dir with space/name.go", spaced, "Spaced"), evidenceWantTest("dir with space/name.go", spaced, EvidenceVerified)},
		{evidenceTestEntry("pkg/alpha.go", alpha, "TestNotOnThatLine"), evidenceWantTest("pkg/alpha.go", alpha, EvidenceTestNameMismatch)},
		{evidenceTestEntry("pkg/alpha.go", 999, "TestAnywhere"), evidenceWantTest("pkg/alpha.go", 999, EvidenceLineNotFound)},
		{evidenceTestEntry("nope.go", 1, "TestNope"), evidenceWantTest("nope.go", 1, EvidenceFileNotFound)},
		{evidenceTestEntry("other/project/file.go", 1, "TestForeign"), evidenceWantTest("other/project/file.go", 1, EvidenceFileNotFound)},
		{evidenceTestEntry("ignored/secret.txt", 1, "not in the inventory"), evidenceWantTest("ignored/secret.txt", 1, EvidenceFileNotFound)},
		{evidenceTestEntry("docs/gone.go", 1, "Gone"), evidenceWantTest("docs/gone.go", 1, EvidenceFileNotFound)},
		{evidenceTestEntry("docs/empty.txt", 1, "anything"), evidenceWantTest("docs/empty.txt", 1, EvidenceLineNotFound)},
		{evidenceTestEntry("docs/binary.bin", 1, "binary"), evidenceWantTest("docs/binary.bin", 1, EvidenceNotChecked)},
	}
	mutations := []evidenceCase{
		{evidenceMutationEntry("pkg/alpha.go", alpha), evidenceWantMutation("pkg/alpha.go", alpha, EvidenceVerified)},
		{evidenceMutationEntry("pkg/alpha.go", alpha+1), evidenceWantMutation("pkg/alpha.go", alpha+1, EvidenceVerified)},
		{evidenceMutationEntry("pkg/alpha.go", 999), evidenceWantMutation("pkg/alpha.go", 999, EvidenceLineNotFound)},
	}
	evidenceCasesAudit(t, f, tests, mutations)
}

func TestAuditEvidenceReferencesTrust(t *testing.T) {
	report := evidenceReport([]string{evidenceTestEntry("pkg/alpha.go", 3, "Alpha")}, nil)
	notChecked := func(t *testing.T, f *evidenceFixture) {
		t.Helper()
		got := f.audit(report)
		if len(got.Checks) != 1 || got.Checks[0].Result != EvidenceNotChecked {
			t.Fatalf("checks = %#v, want one not-checked", got.Checks)
		}
	}
	t.Run("edit role verifies", func(t *testing.T) {
		f := newEvidenceFixture(t)
		if got := f.check(report); got.Result != EvidenceVerified {
			t.Fatalf("result = %q, want verified", got.Result)
		}
	})
	t.Run("non-edit role", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarSet("reviewer", f.tree, f.head)
		notChecked(t, f)
	})
	t.Run("missing sidecar", func(t *testing.T) {
		f := newEvidenceFixture(t)
		got := AuditEvidenceReferences(filepath.Join(f.home, "absent.dispatch.json"), report, f.env)
		if len(got.Checks) != 1 || got.Checks[0].Result != EvidenceNotChecked {
			t.Fatalf("checks = %#v, want one not-checked", got.Checks)
		}
	})
	t.Run("relative root", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarSet("implementer", "pkg", f.head)
		notChecked(t, f)
	})
	t.Run("missing head field", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarFields(jsonjs.O("role", "implementer", "git_tree", f.tree))
		notChecked(t, f)
	})
	t.Run("head is not a Git object", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarSet("implementer", f.tree, strings.Repeat("a", 40))
		notChecked(t, f)
	})
	t.Run("current head descends from the recorded head", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.write("second.txt", "second\n")
		f.git("add", "-A")
		f.git("commit", "-q", "-m", "second")
		f.sidecarSet("implementer", f.tree, f.head)
		if got := f.check(report); got.Result != EvidenceVerified {
			t.Fatalf("result = %q, want verified", got.Result)
		}
	})
	t.Run("current head is unrelated to the recorded head", func(t *testing.T) {
		f := newEvidenceFixture(t)
		orphan := f.git("commit-tree", "HEAD^{tree}", "-m", "orphan")
		f.git("update-ref", "HEAD", orphan)
		f.sidecarSet("implementer", f.tree, f.head)
		notChecked(t, f)
	})
	t.Run("root is not the repository top-level", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarSet("implementer", filepath.Join(f.tree, "pkg"), f.head)
		notChecked(t, f)
	})
	t.Run("root is not a repository", func(t *testing.T) {
		f := newEvidenceFixture(t)
		f.sidecarSet("implementer", t.TempDir(), f.head)
		notChecked(t, f)
	})
	t.Run("overlong sidecar", func(t *testing.T) {
		f := newEvidenceFixture(t)
		padding := strings.Repeat("x", int(sidecarInspectLimit))
		f.sidecarFields(jsonjs.O("role", "implementer", "git_tree", f.tree, "git_head", f.head, "padding", padding))
		notChecked(t, f)
	})
}

func TestAuditEvidenceReferencesHostile(t *testing.T) {
	t.Run("metadata path", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			want bool
		}{
			{".git/config", true},
			{"a/.GIT/b", true},
			{"pkg/alpha.go", false},
			{"pkg/.gitignore", false},
		} {
			if got := evidenceMetadataPath(tc.path); got != tc.want {
				t.Fatalf("evidenceMetadataPath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		}
	})
	t.Run("windows alias", func(t *testing.T) {
		for _, tc := range []struct {
			path, goos string
			want       bool
		}{
			{"pkg/alpha.go", "win32", false},
			{"pkg/alpha.go.", "win32", true},
			{"pkg/alpha.go ", "win32", true},
			{"pkg/alpha.go.", "darwin", false},
			{"CON", "win32", true},
			{"pkg/con.txt", "win32", true},
			{"pkg/COM1", "win32", true},
			{"pkg/LPT9.log", "win32", true},
			{"pkg/COM0", "win32", false},
			{"pkg/console.go", "win32", false},
		} {
			if got := evidenceWindowsAlias(tc.path, tc.goos); got != tc.want {
				t.Fatalf("evidenceWindowsAlias(%q, %q) = %v, want %v", tc.path, tc.goos, got, tc.want)
			}
		}
	})
	t.Run("case convention", func(t *testing.T) {
		if platform.CanonPath("A/B.GO", "win32") != platform.CanonPath("a/b.go", "win32") {
			t.Fatal("win32 does not fold case")
		}
		if platform.CanonPath("A/B.GO", "darwin") == platform.CanonPath("a/b.go", "darwin") {
			t.Fatal("darwin folds case")
		}
	})
	t.Run("case spelling outside win32", func(t *testing.T) {
		if platform.Current() == "win32" {
			t.Skip("win32 matches case-insensitively by convention")
		}
		f := newEvidenceFixture(t)
		got := f.check(evidenceReport([]string{evidenceTestEntry("PKG/Alpha.go", 3, "Alpha")}, nil))
		if got.Result != EvidenceFileNotFound {
			t.Fatalf("result = %q, want file-not-found", got.Result)
		}
	})
	t.Run("symlink at the final component", func(t *testing.T) {
		f := newEvidenceFixture(t)
		if err := os.Symlink(filepath.Join(f.tree, "pkg", "alpha.go"), filepath.Join(f.tree, "link.go")); err != nil {
			t.Skipf("symlink: %v", err)
		}
		if got := f.check(evidenceReport([]string{evidenceTestEntry("link.go", 1, "package")}, nil)); got.Result != EvidenceNotChecked {
			t.Fatalf("result = %q, want not-checked", got.Result)
		}
	})
	t.Run("symlink at an intermediate component", func(t *testing.T) {
		f := newEvidenceFixture(t)
		if err := os.Rename(filepath.Join(f.tree, "pkg", "sub"), filepath.Join(f.tree, "pkg", "real")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.tree, "pkg", "real"), filepath.Join(f.tree, "pkg", "sub")); err != nil {
			t.Skipf("symlink: %v", err)
		}
		got := f.check(evidenceReport([]string{evidenceTestEntry("pkg/sub/nested.go", 3, "Nested")}, nil))
		if got.Result != EvidenceNotChecked {
			t.Fatalf("result = %q, want not-checked", got.Result)
		}
	})
	t.Run("directory where the inventory has a file", func(t *testing.T) {
		f := newEvidenceFixture(t)
		file := filepath.Join(f.tree, "pkg", "alpha.go")
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(file, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := f.check(evidenceReport(nil, []string{evidenceMutationEntry("pkg/alpha.go", 1)})); got.Result != EvidenceNotChecked {
			t.Fatalf("result = %q, want not-checked", got.Result)
		}
	})
	t.Run("fifo where the inventory has a file", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no mkfifo")
		}
		f := newEvidenceFixture(t)
		if out, err := exec.Command("mkfifo", filepath.Join(f.tree, "docs", "gone.go")).CombinedOutput(); err != nil {
			t.Skipf("mkfifo: %v: %s", err, out)
		}
		if got := f.check(evidenceReport(nil, []string{evidenceMutationEntry("docs/gone.go", 1)})); got.Result != EvidenceNotChecked {
			t.Fatalf("result = %q, want not-checked", got.Result)
		}
	})
	t.Run("ambiguous name", func(t *testing.T) {
		f := newEvidenceFixture(t)
		ctx := openEvidenceContext(f.sidecar, f.env, map[string]bool{"dup.go": true})
		if ctx == nil {
			t.Fatal("no trusted context")
		}
		defer ctx.close()
		ctx.inventory["dup.go"] = "A.go"
		ctx.ambiguous["dup.go"] = true
		if got := ctx.check(reportscan.EvidenceReference{Kind: "mutation", Path: "dup.go", Line: 1}); got != EvidenceNotChecked {
			t.Fatalf("result = %q, want not-checked", got)
		}
	})
	t.Run("no report line executes", func(t *testing.T) {
		f := newEvidenceFixture(t)
		marker := filepath.Join(t.TempDir(), "executed")
		name := fmt.Sprintf("$(touch %s)", marker)
		line := f.fileLine("pkg/alpha_test.go", "func TestAlpha(t")
		if got := f.check(evidenceReport([]string{evidenceTestEntry("pkg/alpha_test.go", line, name)}, nil)); got.Result != EvidenceTestNameMismatch {
			t.Fatalf("result = %q, want test-name-mismatch", got.Result)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("report text ran: stat(%s) = %v", marker, err)
		}
	})
}

func TestAuditEvidenceReferencesText(t *testing.T) {
	f := newEvidenceFixture(t)
	firstLine := "// café\tcontrol\r\n"
	cases := []struct {
		path   string
		source string
		result string
	}{
		{"utf8.go", firstLine, EvidenceVerified},
		{"invalid.bin", "\xff\xfe\xfd\n", EvidenceNotChecked},
		{"control.bin", "source\x1b[1m\n", EvidenceNotChecked},
		{"incomplete.go", firstLine + "\xc3", EvidenceNotChecked},
		{"cut-utf8.go", firstLine + strings.Repeat("a", evidenceReadLimit-len(firstLine)-1) + "é\n", EvidenceVerified},
		{"cut-invalid.bin", firstLine + "\xff" + strings.Repeat("a", evidenceReadLimit), EvidenceNotChecked},
	}
	var entries []string
	for _, tc := range cases {
		f.write(tc.path, tc.source)
		entries = append(entries, evidenceMutationEntry(tc.path, 1))
	}
	audit := f.audit(evidenceReport(nil, entries))
	if len(audit.Checks) != len(cases) {
		t.Fatalf("got %d checks, want %d", len(audit.Checks), len(cases))
	}
	for i, tc := range cases {
		if check := audit.Checks[i]; check.Path != tc.path || check.Result != tc.result {
			t.Errorf("check for %s = %#v, want %s", tc.path, check, tc.result)
		}
	}
}

func TestAuditEvidenceReferencesLimits(t *testing.T) {
	t.Run("reference limit", func(t *testing.T) {
		f := newEvidenceFixture(t)
		line := f.fileLine("pkg/alpha.go", "func Alpha()")
		var entries []string
		for i := 0; i < 65; i++ {
			entries = append(entries, evidenceMutationEntry("pkg/alpha.go", line))
		}
		audit := f.audit(evidenceReport(nil, entries))
		if len(audit.Checks) != 64 || !audit.Truncated {
			t.Fatalf("checks = %d truncated = %v, want 64 and true", len(audit.Checks), audit.Truncated)
		}
		for i, check := range audit.Checks {
			if check.Result != EvidenceVerified {
				t.Fatalf("check %d = %#v, want verified", i, check)
			}
		}
	})
	t.Run("file read cap", func(t *testing.T) {
		f := newEvidenceFixture(t)
		var b strings.Builder
		b.WriteString("func TestHead(t *testing.T) {}\n")
		for b.Len() < 140<<10 {
			b.WriteString("// padding padding padding padding padding padding\n")
		}
		tail := strings.Count(b.String(), "\n") + 1
		b.WriteString("func TestTail(t *testing.T) {}\n")
		f.write("big.txt", b.String())
		audit := f.audit(evidenceReport([]string{
			evidenceTestEntry("big.txt", 1, "TestHead"),
			evidenceTestEntry("big.txt", tail, "TestTail"),
		}, nil))
		want := []EvidenceCheck{
			{ReportLine: 3, Kind: "test", Path: "big.txt", Line: 1, Result: EvidenceVerified},
			{ReportLine: 4, Kind: "test", Path: "big.txt", Line: tail, Result: EvidenceNotChecked},
		}
		if !reflect.DeepEqual(audit.Checks, want) {
			t.Fatalf("checks = %#v\nwant      %#v", audit.Checks, want)
		}
	})
	t.Run("repeated file read is reused", func(t *testing.T) {
		f := newEvidenceFixture(t)
		ctx := openEvidenceContext(f.sidecar, f.env, map[string]bool{"pkg/alpha.go": true})
		if ctx == nil {
			t.Fatal("no trusted context")
		}
		defer ctx.close()
		first := ctx.file("pkg/alpha.go")
		second := ctx.file("pkg/alpha.go")
		if first != second || first.result != "" || len(first.lines) == 0 {
			t.Fatalf("repeated read not reused: first=%p second=%p file=%#v", first, second, first)
		}
	})
}

func TestAuditEvidenceReferencesLegacy(t *testing.T) {
	t.Run("text without references", func(t *testing.T) {
		if got := AuditEvidenceReferences("", "just prose\n", platform.Env{}); !reflect.DeepEqual(got, EvidenceAudit{}) {
			t.Fatalf("audit = %#v, want empty", got)
		}
	})
	t.Run("malformed entries do no Git work", func(t *testing.T) {
		path, env, _ := audit338Fixture(t)
		if err := core.WriteScratchFile(path, jsonjs.Stringify(jsonjs.O("role", "implementer", "git_tree", filepath.Dir(path), "git_head", strings.Repeat("a", 40)))+"\n"); err != nil {
			t.Fatal(err)
		}
		text := "## Tests and checks\n\n- Test reference: `only-a-path`\n\n## Mutations\n\n- Mutation reference: `a.go:0`\n"
		got := AuditEvidenceReferences(path, text, env)
		if len(got.Checks) != 0 || !reflect.DeepEqual(got.MalformedLines, []int{3, 7}) || got.Truncated {
			t.Fatalf("audit = %#v, want malformed lines 3 and 7 only", got)
		}
		if calls := audit338Calls(t, path); calls != 0 {
			t.Fatalf("a report without references ran %d Git calls", calls)
		}
	})
}

// evidenceFakeGit replaces the fixture's Git with a fake serving rules: the
// inventory fixtures need streams Git itself never produces (an oversized
// entry, a cut tail, two spellings of one key). It returns the fake's config
// file, whose call log records every invocation.
func evidenceFakeGit(t *testing.T, f *evidenceFixture, rules ...fakecli.Rule) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin")
	if _, err := fakecli.Install(t, bin, "git", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		env[key] = f.home
	}
	env["PATH"] = bin
	f.env = env
	return filepath.Join(bin, "git.json")
}

// evidenceInventoryRule is the fixed inventory invocation on f's tree.
func evidenceInventoryRule(f *evidenceFixture, rule fakecli.Rule) fakecli.Rule {
	rule.Argv = []string{"-C", f.tree, "ls-files", "--cached", "--others", "--exclude-standard", "-z"}
	return rule
}

// evidenceTrustRules answer the context's trust calls for f's real tree and
// recorded head.
func evidenceTrustRules(f *evidenceFixture) []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"-C", f.tree, "rev-parse", "--show-toplevel"}, Stdout: f.tree + "\n"},
		{Argv: []string{"-C", f.tree, "rev-parse", "--verify", "HEAD"}, Stdout: f.head + "\n"},
	}
}

func TestAuditEvidenceReferencesInventoryRetention(t *testing.T) {
	f := newEvidenceFixture(t)
	for i := 0; i < 200; i++ {
		f.write(fmt.Sprintf("unrelated/%03d.txt", i), "x\n")
	}
	ctx := openEvidenceContext(f.sidecar, f.env, map[string]bool{"pkg/alpha.go": true})
	if ctx == nil {
		t.Fatal("no trusted context")
	}
	defer ctx.close()
	if len(ctx.inventory) != 1 || ctx.inventory["pkg/alpha.go"] != "pkg/alpha.go" {
		t.Fatalf("inventory = %#v, want only pkg/alpha.go", ctx.inventory)
	}
	if len(ctx.ambiguous) != 0 {
		t.Fatalf("ambiguous = %#v, want none", ctx.ambiguous)
	}
}

func TestAuditEvidenceReferencesInventoryStream(t *testing.T) {
	f := newEvidenceFixture(t)
	var names []string
	for i := 0; i < 200; i++ {
		names = append(names, fmt.Sprintf("unrelated/%03d.txt", i))
	}
	// Two Git spellings of one canonical key cannot be told apart by the
	// report's path, so the key is ambiguous. Git itself normalizes a ".."
	// away; a hostile stream can still emit it.
	names = append(names, "pkg/alpha.go", "x/../pkg/alpha.go", "crlf.go")
	stream := strings.Join(names, "\x00") + "\x00"
	evidenceFakeGit(t, f, append(evidenceTrustRules(f), evidenceInventoryRule(f, fakecli.Rule{Stdout: stream}))...)
	crlf := f.fileLine("crlf.go", "func TestCRLF(t")
	audit := f.audit(evidenceReport([]string{
		evidenceTestEntry("pkg/alpha.go", 3, "Alpha"),
		evidenceTestEntry("crlf.go", crlf, "TestCRLF"),
	}, nil))
	want := []EvidenceCheck{
		{ReportLine: 3, Kind: "test", Path: "pkg/alpha.go", Line: 3, Result: EvidenceNotChecked},
		{ReportLine: 4, Kind: "test", Path: "crlf.go", Line: crlf, Result: EvidenceVerified},
	}
	if !reflect.DeepEqual(audit.Checks, want) {
		t.Fatalf("checks = %#v\nwant      %#v", audit.Checks, want)
	}
}

func TestAuditEvidenceReferencesInventoryFailures(t *testing.T) {
	report := evidenceReport([]string{evidenceTestEntry("pkg/alpha.go", 3, "Alpha")}, nil)
	cases := []struct {
		name string
		rule fakecli.Rule
	}{
		{"nonzero exit after a matching record", fakecli.Rule{Stdout: "pkg/alpha.go\x00", Code: 1}},
		{"cut tail after a matching record", fakecli.Rule{Stdout: "pkg/alpha.go\x00partial"}},
		{"oversized entry", fakecli.Rule{Stdout: strings.Repeat("a", evidenceInventoryEntryLimit+1) + "\x00"}},
		{"empty entry", fakecli.Rule{Stdout: "\x00"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newEvidenceFixture(t)
			evidenceFakeGit(t, f, append(evidenceTrustRules(f), evidenceInventoryRule(f, tc.rule))...)
			if got := f.check(report); got.Result != EvidenceNotChecked {
				t.Fatalf("result = %q, want not-checked", got.Result)
			}
		})
	}
	t.Run("complete stream verifies", func(t *testing.T) {
		f := newEvidenceFixture(t)
		evidenceFakeGit(t, f, append(evidenceTrustRules(f), evidenceInventoryRule(f, fakecli.Rule{Stdout: "pkg/alpha.go\x00"}))...)
		if got := f.check(report); got.Result != EvidenceVerified {
			t.Fatalf("result = %q, want verified", got.Result)
		}
	})
	t.Run("entry at the bound is accepted", func(t *testing.T) {
		f := newEvidenceFixture(t)
		stream := "pkg/alpha.go\x00" + strings.Repeat("a", evidenceInventoryEntryLimit) + "\x00"
		evidenceFakeGit(t, f, append(evidenceTrustRules(f), evidenceInventoryRule(f, fakecli.Rule{Stdout: stream}))...)
		if got := f.check(report); got.Result != EvidenceVerified {
			t.Fatalf("result = %q, want verified", got.Result)
		}
	})
}

// evidenceHeldStreamEnv turns a re-executed test binary into the inventory
// child of the deadline tests: it writes first and then holds stdout open for
// evidenceHeldHold. fakecli's Delay and WaitFile run before the write, so
// they cannot hold a stream open after a record, and this stays portable
// where a shell script does not.
const evidenceHeldStreamEnv = "SOHO_EVIDENCE_HELD_STREAM"

// evidenceHeldHold outlives the prompt bound of the deadline test: a read
// that waits for the held stream's EOF cannot return inside that bound.
const evidenceHeldHold = 10 * time.Second

func init() {
	held := os.Getenv(evidenceHeldStreamEnv)
	if held == "" || len(os.Args) == 0 || os.Args[len(os.Args)-1] != "-z" {
		return
	}
	var writeErr error
	switch held {
	case "record":
		_, writeErr = os.Stdout.WriteString("pkg/alpha.go\x00")
	case "oversized":
		_, writeErr = os.Stdout.WriteString(strings.Repeat("a", evidenceInventoryEntryLimit+1))
	default:
		os.Exit(0)
	}
	if writeErr != nil {
		os.Exit(1)
	}
	// Bounded: a regression that waits for EOF fails after this, not never.
	time.Sleep(evidenceHeldHold)
	os.Exit(0)
}

// TestAuditEvidenceReferencesInventoryDeadline drives the real inventory
// command and sink with a context the test controls. It acts only after the
// sink itself reports receipt or refusal, so a slow startup or an early
// child failure cannot pass as held-stream behavior; the startup wait and
// the return of the stopped read are bounded separately.
func TestAuditEvidenceReferencesInventoryDeadline(t *testing.T) {
	const startupBound = 5 * time.Second
	const promptBound = 2 * time.Second

	// A plausible matching record is parsed, then the child holds stdout
	// open: cancellation must not wait for EOF and the stream must not be
	// accepted, even though the record reached the sink.
	t.Run("no EOF after a matching record", func(t *testing.T) {
		f := newEvidenceFixture(t)
		evidenceFakeGit(t, f, evidenceTrustRules(f)...)
		f.env[evidenceHeldStreamEnv] = "record"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		inventory := map[string]string{}
		recorded := make(chan struct{})
		sink := &inventorySink{
			requested: map[string]bool{"pkg/alpha.go": true},
			inventory: inventory,
			ambiguous: map[string]bool{},
			goos:      platform.Current(),
			stop:      cancel,
			recorded:  recorded,
		}
		done := make(chan bool, 1)
		start := time.Now()
		go func() { done <- sink.run(ctx, f.env, f.tree) }()
		select {
		case <-recorded:
			t.Logf("the sink reported a matching record after %v", time.Since(start))
		case <-time.After(startupBound):
			t.Fatal("the matching record never reached the sink: startup or the child failed")
		}
		cancel()
		cancelled := time.Now()
		select {
		case accepted := <-done:
			if accepted {
				t.Fatal("the held stream was accepted")
			}
			t.Logf("the stopped read returned %v after cancellation, while the child held stdout", time.Since(cancelled))
		case <-time.After(promptBound):
			t.Fatal("cancellation waited for the held stream's EOF")
		}
		if got := inventory["pkg/alpha.go"]; got != "pkg/alpha.go" {
			t.Fatalf("inventory record = %q, want the parsed matching record", got)
		}
	})

	// A stream refused by the single-entry bound stays open: the refusal
	// must be reached and stop the child promptly. sink.failed is only set
	// after more than the entry limit reached the sink, so it is also the
	// sink-side evidence that the fixture's oversized write arrived.
	t.Run("oversized entry stays open", func(t *testing.T) {
		f := newEvidenceFixture(t)
		evidenceFakeGit(t, f, evidenceTrustRules(f)...)
		f.env[evidenceHeldStreamEnv] = "oversized"
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		refused := make(chan struct{})
		sink := &inventorySink{
			requested: map[string]bool{"pkg/alpha.go": true},
			inventory: map[string]string{},
			ambiguous: map[string]bool{},
			goos:      platform.Current(),
			stop: func() {
				select {
				case <-refused:
				default:
					close(refused)
				}
				cancel()
			},
		}
		done := make(chan bool, 1)
		start := time.Now()
		go func() { done <- sink.run(ctx, f.env, f.tree) }()
		select {
		case <-refused:
			t.Logf("sink refused the oversized entry after %v", time.Since(start))
		case <-time.After(startupBound):
			t.Fatal("the oversized entry never reached the sink's refusal")
		}
		refusedAt := time.Now()
		select {
		case accepted := <-done:
			if accepted {
				t.Fatal("the refused stream was accepted")
			}
			t.Logf("the stopped child was waited out %v after the refusal, while the stream stayed open", time.Since(refusedAt))
		case <-time.After(promptBound):
			t.Fatal("the child was not stopped promptly after the refusal")
		}
		if !sink.failed {
			t.Fatal("the sink did not refuse the oversized entry")
		}
	})
}

// TestAuditEvidenceReferencesInventoryProductionDeadline drives
// streamEvidenceInventory, the production wrapper that creates the five-second
// deadline. The held child emits a matching record and keeps stdout open past
// the bound, so only expiry of the production deadline can refuse a stream the
// sink already parsed: an early child failure returns before the deadline with
// no record, and a removed deadline waits for the child's EOF and accepts the
// stream. The child self-terminates after its hold, so a removed deadline
// fails the test instead of hanging it.
func TestAuditEvidenceReferencesInventoryProductionDeadline(t *testing.T) {
	f := newEvidenceFixture(t)
	evidenceFakeGit(t, f, evidenceTrustRules(f)...)
	f.env[evidenceHeldStreamEnv] = "record"
	inventory := map[string]string{}
	ambiguous := map[string]bool{}
	start := time.Now()
	accepted := streamEvidenceInventory(f.env, f.tree, map[string]bool{"pkg/alpha.go": true}, inventory, ambiguous)
	elapsed := time.Since(start)
	if accepted {
		t.Fatalf("the held stream was accepted after %v: the production deadline did not bound the inventory", elapsed)
	}
	if got := inventory["pkg/alpha.go"]; got != "pkg/alpha.go" {
		t.Fatalf("the sink kept %q, want the matching record: an early child failure is not deadline proof", got)
	}
	if len(ambiguous) != 0 {
		t.Fatalf("ambiguous = %#v, want none", ambiguous)
	}
	if elapsed < evidenceGitTimeout {
		t.Fatalf("the wrapper returned after %v, before the %v production deadline", elapsed, evidenceGitTimeout)
	}
	if limit := evidenceGitTimeout + evidenceGitWaitDelay + 2*time.Second; elapsed > limit {
		t.Fatalf("the wrapper returned after %v, beyond the %v deadline plus the process cleanup allowance", elapsed, limit)
	}
	t.Logf("the production deadline refused the held stream after %v, with the matching record kept", elapsed)
}

func TestAuditEvidenceReferencesInventoryReadOnly(t *testing.T) {
	t.Run("one fixed invocation", func(t *testing.T) {
		f := newEvidenceFixture(t)
		log := evidenceFakeGit(t, f, append(evidenceTrustRules(f), evidenceInventoryRule(f, fakecli.Rule{Stdout: "pkg/alpha.go\x00"}))...)
		// The marker is tree-relative with a forward slash: an absolute path
		// carries a drive letter and backslashes on Windows, which the
		// reference parser rejects before the audit reads any inventory. A
		// shell evaluating the entry in the fixture tree would write it there.
		marker := "pkg/executed"
		hostile := fmt.Sprintf("pkg/alpha.go; touch %s", marker)
		if got := f.check(evidenceReport([]string{evidenceTestEntry(hostile, 1, "X")}, nil)); got.Result != EvidenceFileNotFound {
			t.Fatalf("result = %q, want file-not-found", got.Result)
		}
		observed := filepath.Join(f.tree, filepath.FromSlash(marker))
		if _, err := os.Stat(observed); !os.IsNotExist(err) {
			t.Fatalf("report text ran: stat(%s) = %v", observed, err)
		}
		calls, err := fakecli.ReadCallsForConfig(log)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"-C", f.tree, "ls-files", "--cached", "--others", "--exclude-standard", "-z"}
		found := 0
		for _, call := range calls {
			if reflect.DeepEqual(call.Argv, want) {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("inventory calls = %d, want exactly one %#v; calls = %#v", found, want, calls)
		}
	})
	t.Run("no tree or index writes", func(t *testing.T) {
		f := newEvidenceFixture(t)
		// Warm any index refresh the status command itself does, then
		// compare around the audit only.
		_ = f.git("status", "--porcelain=v1", "-z")
		status := f.git("status", "--porcelain=v1", "-z")
		index := filepath.Join(f.tree, ".git", "index")
		before, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.audit(evidenceReport([]string{evidenceTestEntry("pkg/alpha.go", 3, "Alpha")}, nil))
		after, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Fatal("the audit rewrote the Git index")
		}
		if got := f.git("status", "--porcelain=v1", "-z"); got != status {
			t.Fatalf("status changed: %q -> %q", status, got)
		}
	})
}
