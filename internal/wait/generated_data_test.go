package wait

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

type generatedDataFixture struct {
	repo, sd, report string
	baseline         string
	env              platform.Env
}

func generatedDataRepo(t *testing.T) generatedDataFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	repo := t.TempDir()
	home := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = []string{
			"PATH=" + testutil.HostPath(), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=false",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("config/app.json", "{}\n")
	write("package.json", "{}\n")
	git("init", "-q")
	git("add", "--all")
	git("commit", "-qm", "init")
	baseline := git("rev-parse", "HEAD")
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "briefs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", "task.md")
	if err := os.WriteFile(filepath.Join(sd, "briefs", "task.dispatch.json"), []byte("{\"git_tree\": \""+repo+"\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := generatedDataFixture{repo: repo, sd: sd, report: report, baseline: baseline, env: platform.Env{
		"PATH": testutil.HostPath(), "HOME": home, "USERPROFILE": home,
		"XDG_CONFIG_HOME": home, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "commit.gpgsign", "GIT_CONFIG_VALUE_0": "false",
	}}
	f.brief(t, baseline)
	return f
}

func (f generatedDataFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.repo}, args...)...)
	cmd.Env = f.env.List()
	cmd.Env = append(cmd.Env,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f generatedDataFixture) brief(t *testing.T, baseline string) {
	t.Helper()
	body := "# Brief\n\nType: backend\nWorktree: " + f.repo + "\nBaseline: " + baseline + "\n\n## Owned files\n- out/\n- config/\n"
	if err := os.WriteFile(filepath.Join(f.sd, "briefs", "task.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f generatedDataFixture) write(t *testing.T, rel, content string) {
	t.Helper()
	p := filepath.Join(f.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f generatedDataFixture) settle(t *testing.T, role, text string) []ReportWarning {
	t.Helper()
	if err := os.WriteFile(f.report, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return SettledGeneratedDataWarnings("worker", role, f.sd, f.report, text, &core.Config{}, f.env, f.repo)
}

func generatedDataReport(files ...string) string {
	var b strings.Builder
	b.WriteString("# Report\n\n## Files changed\n\n")
	for _, file := range files {
		b.WriteString("- `" + file + "` — made\n")
	}
	return b.String()
}

func TestGeneratedDataNewJSONLWithoutSectionWarnsOnce(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	text := generatedDataReport("out/data.jsonl")
	got := f.settle(t, "implementer", text)
	if len(got) != 1 || got[0].Kind != WarningGeneratedData || !strings.Contains(got[0].Message, "out/data.jsonl") {
		t.Fatalf("first settle = %v, want one generated-data warning naming out/data.jsonl", got)
	}
	if again := generatedDataWarningsOnce(f.sd, "worker", f.report, got); len(again) != 1 {
		t.Fatalf("first once-call must publish the warning: %v", again)
	}
	if again := generatedDataWarningsOnce(f.sd, "worker", f.report, got); len(again) != 0 {
		t.Fatalf("second wait on the same report warned again: %v", again)
	}
	other := filepath.Join(f.sd, "reports", "task-2.md")
	if again := generatedDataWarningsOnce(f.sd, "worker", other, got); len(again) != 1 {
		t.Fatalf("a new report path must warn again: %v", again)
	}
}

func TestGeneratedDataOriginSilencesAndPathOnlyWarns(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	withOrigin := generatedDataReport("out/data.jsonl") + "\n## Generated data\n\n- `out/data.jsonl`: from `data/raw.csv`, with `go run ./cmd/convert`\n"
	if got := f.settle(t, "implementer", withOrigin); len(got) != 0 {
		t.Fatalf("origin present: got %v, want none", got)
	}
	pathOnly := generatedDataReport("out/data.jsonl") + "\n## Generated data\n\n- `out/data.jsonl`\n"
	if got := f.settle(t, "implementer", pathOnly); len(got) != 1 {
		t.Fatalf("path-only item: got %v, want one warning", got)
	}
}

func TestGeneratedDataExcludesTestdataAndManifests(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "internal/x/testdata/a.jsonl", "{}\n")
	f.write(t, "package.json", "{}\n")
	f.write(t, "config/app.json", "{}\n")
	text := generatedDataReport("internal/x/testdata/a.jsonl", "package.json", "config/app.json")
	if got := f.settle(t, "implementer", text); len(got) != 0 {
		t.Fatalf("excluded files warned: %v", got)
	}
}

func TestGeneratedDataNewJSONWarnsChangedJSONDoesNot(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "results/run.json", "{}\n")
	f.write(t, "config/app.json", "{\"changed\": true}\n")
	text := generatedDataReport("results/run.json", "config/app.json")
	if got := f.settle(t, "implementer", text); len(got) != 1 || !strings.Contains(got[0].Message, "results/run.json") || strings.Contains(got[0].Message, "config/app.json") {
		t.Fatalf("got %v, want only results/run.json", got)
	}
	// Git cannot answer (bogus baseline): .json abstains, .jsonl still warns.
	f.write(t, "out/data.jsonl", "{}\n")
	f.brief(t, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef")
	if got := f.settle(t, "implementer", generatedDataReport("results/run.json", "out/data.jsonl")); len(got) != 1 || strings.Contains(got[0].Message, "run.json") {
		t.Fatalf("git failure: got %v, want only the .jsonl warning", got)
	}
}

func TestGeneratedDataFourFilesNamesThreeAndCount(t *testing.T) {
	f := generatedDataRepo(t)
	for _, name := range []string{"out/a.jsonl", "out/b.csv", "out/c.tsv", "out/d.ndjson"} {
		f.write(t, name, "x\n")
	}
	got := f.settle(t, "implementer", generatedDataReport("out/a.jsonl", "out/b.csv", "out/c.tsv", "out/d.ndjson"))
	if len(got) != 1 {
		t.Fatalf("got %v, want one warning", got)
	}
	for _, want := range []string{"out/a.jsonl", "out/b.csv", "out/c.tsv", "and 1 more"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("message %q misses %q", got[0].Message, want)
		}
	}
	if strings.Contains(got[0].Message, "out/d.ndjson") {
		t.Fatalf("message %q names the fourth file", got[0].Message)
	}
}

func TestGeneratedDataReadOnlyRoleNeverWarns(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	if got := f.settle(t, "reviewer", generatedDataReport("out/data.jsonl")); len(got) != 0 {
		t.Fatalf("read-only role warned: %v", got)
	}
}

func TestGeneratedDataBlockedMissingInputLongerText(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/results.csv", "x\n")
	text := "- [partial] BLOCKED: missing input `data/raw.csv`\n\n" + generatedDataReport("out/results.csv")
	got := f.settle(t, "implementer", text)
	if len(got) != 1 || !strings.Contains(got[0].Message, "BLOCKED") || !strings.Contains(got[0].Message, "invented") {
		t.Fatalf("got %v, want the longer BLOCKED text", got)
	}
}

func TestGeneratedDataLeavesOutTsconfig(t *testing.T) {
	f := generatedDataRepo(t)
	for _, name := range []string{"tsconfig.json", "web/tsconfig.build.json", "web/app.config.json"} {
		f.write(t, name, "{}\n")
		if got := f.settle(t, "implementer", generatedDataReport(name)); len(got) != 0 {
			t.Fatalf("%s: warnings = %+v, want none", name, got)
		}
	}
	f.write(t, "results/run.json", "{}\n")
	if got := f.settle(t, "implementer", generatedDataReport("results/run.json")); len(got) != 1 {
		t.Fatalf("results/run.json: warnings = %+v, want one", got)
	}
}

func TestGeneratedDataAbsoluteInsideAndOutside(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	inside := filepath.Join(f.repo, "out", "data.jsonl")
	if got := f.settle(t, "implementer", generatedDataReport(inside)); len(got) != 1 || !strings.Contains(got[0].Message, "(out/data.jsonl)") {
		t.Fatalf("absolute inside: got %v, want one warning naming the relative path", got)
	}
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	if got := f.settle(t, "implementer", generatedDataReport(outside)); len(got) != 0 {
		t.Fatalf("absolute outside: got %v, want none", got)
	}
	if got := f.settle(t, "implementer", generatedDataReport("../outside.jsonl")); len(got) != 0 {
		t.Fatalf("relative escape: got %v, want none", got)
	}
}

func TestGeneratedDataDeletedFileDoesNotWarn(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/old.csv", "x\n")
	if err := os.Remove(filepath.Join(f.repo, "out", "old.csv")); err != nil {
		t.Fatal(err)
	}
	if got := f.settle(t, "implementer", generatedDataReport("out/old.csv")); len(got) != 0 {
		t.Fatalf("deleted file: got %v, want none", got)
	}
	// F2.1: a file that is there but was not changed keeps its warning.
	f.write(t, "out/old.csv", "x\n")
	f.git(t, "add", "out/old.csv")
	f.git(t, "commit", "-qm", "add old.csv")
	if got := f.settle(t, "implementer", generatedDataReport("out/old.csv")); len(got) != 1 {
		t.Fatalf("committed, unchanged file: got %v, want one warning", got)
	}
}

func TestGeneratedDataSubfolderTree(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "sub/staged.json", "{}\n")
	f.git(t, "add", "sub/staged.json")
	f.write(t, "sub/committed.json", "{}\n")
	f.git(t, "add", "sub/committed.json")
	f.git(t, "commit", "-qm", "add committed.json")
	f.write(t, "sub/untracked.json", "{}\n")
	f.write(t, "other/outside.json", "{}\n")
	// The tree is the subfolder: the sidecar names it, not the repo root.
	if err := os.WriteFile(filepath.Join(f.sd, "briefs", "task.dispatch.json"), []byte("{\"git_tree\": \""+filepath.Join(f.repo, "sub")+"\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := f.settle(t, "implementer", generatedDataReport("staged.json", "committed.json", "untracked.json"))
	if len(got) != 1 {
		t.Fatalf("subfolder tree: got %v, want one warning", got)
	}
	for _, want := range []string{"(staged.json, committed.json, untracked.json)"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("message %q misses %q", got[0].Message, want)
		}
	}
	// Repo-relative spellings are not tree-relative: no file by that name
	// under the subfolder, so no warning.
	if got := f.settle(t, "implementer", generatedDataReport("sub/staged.json")); len(got) != 0 {
		t.Fatalf("repo-relative spelling under a subfolder tree: got %v, want none", got)
	}
}

func TestGeneratedDataPathLineTail(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	for _, name := range []string{"out/data.jsonl:12", "out/data.jsonl:12-30"} {
		if got := f.settle(t, "implementer", generatedDataReport(name)); len(got) != 1 || !strings.Contains(got[0].Message, "(out/data.jsonl)") {
			t.Fatalf("%s: got %v, want one warning naming out/data.jsonl", name, got)
		}
	}
}

func TestGeneratedDataPlainItems(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	plain := "# Report\n\n## Files changed\n\n- out/data.jsonl — made\n"
	if got := f.settle(t, "implementer", plain); len(got) != 1 || !strings.Contains(got[0].Message, "(out/data.jsonl)") {
		t.Fatalf("plain item: got %v, want one warning", got)
	}
	prose := "# Report\n\n## Files changed\n\n- the conversion finished\n"
	if got := f.settle(t, "implementer", prose); len(got) != 0 {
		t.Fatalf("prose item: got %v, want none", got)
	}
}

func TestGeneratedDataLocalesAndSchemaOnlyForJSON(t *testing.T) {
	f := generatedDataRepo(t)
	for _, name := range []string{"locales/en.json", "locale/en.json", "i18n/en.json", "lang/en.json", "schemas/app.json", "schema/app.json", "npm-shrinkwrap.json"} {
		f.write(t, name, "{}\n")
		if got := f.settle(t, "implementer", generatedDataReport(name)); len(got) != 0 {
			t.Fatalf("%s: warnings = %+v, want none", name, got)
		}
	}
	f.write(t, "locales/words.csv", "x\n")
	if got := f.settle(t, "implementer", generatedDataReport("locales/words.csv")); len(got) != 1 {
		t.Fatalf("locales/words.csv: warnings = %+v, want one", got)
	}
}

func TestGeneratedDataCustomEditRole(t *testing.T) {
	f := generatedDataRepo(t)
	roles := t.TempDir()
	for name, mode := range map[string]string{"custom-edit": "edit", "custom-ro": "read-only"} {
		if err := os.WriteFile(filepath.Join(roles, name+".md"), []byte("---\nmode: "+mode+"\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.env["SOHO_ROLES"] = roles
	f.write(t, "out/data.jsonl", "{}\n")
	if got := f.settle(t, "custom-edit", generatedDataReport("out/data.jsonl")); len(got) != 1 {
		t.Fatalf("custom mode:edit role: got %v, want one warning", got)
	}
	if got := f.settle(t, "custom-ro", generatedDataReport("out/data.jsonl")); len(got) != 0 {
		t.Fatalf("custom mode:read-only role: got %v, want none", got)
	}
}

func TestGeneratedDataFirstPathOfItemOnly(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "src/a.go", "package src\n")
	f.write(t, "data/input.csv", "x\n")
	text := "# Report\n\n## Files changed\n\n- `src/a.go` — reads `data/input.csv`\n"
	if got := f.settle(t, "implementer", text); len(got) != 0 {
		t.Fatalf("second path of an item warned: %v", got)
	}
	f.write(t, "out/a.jsonl", "{}\n")
	f.write(t, "out/b.jsonl", "{}\n")
	text = "# Report\n\n## Files changed\n\n- `out/a.jsonl`, `out/b.jsonl` — made\n"
	got := f.settle(t, "implementer", text)
	if len(got) != 1 || !strings.Contains(got[0].Message, "(out/a.jsonl, out/b.jsonl)") {
		t.Fatalf("comma list: got %v, want one warning naming both", got)
	}
}

func TestGeneratedDataHTMLCommentLinesDoNotCount(t *testing.T) {
	f := generatedDataRepo(t)
	f.write(t, "out/data.jsonl", "{}\n")
	text := "# Report\n\n## Files changed\n\n<!--\n- `out/data.jsonl` — made\n-->\n"
	if got := f.settle(t, "implementer", text); len(got) != 0 {
		t.Fatalf("commented item warned: %v", got)
	}
}

func TestGeneratedDataConfigFoldersOnlyForJSON(t *testing.T) {
	f := generatedDataRepo(t)
	for _, name := range []string{"config/new.json", "configs/new.json"} {
		f.write(t, name, "{}\n")
		if got := f.settle(t, "implementer", generatedDataReport(name)); len(got) != 0 {
			t.Fatalf("%s: warnings = %+v, want none", name, got)
		}
	}
	f.write(t, "config/data.csv", "x\n")
	if got := f.settle(t, "implementer", generatedDataReport("config/data.csv")); len(got) != 1 {
		t.Fatalf("config/data.csv: warnings = %+v, want one", got)
	}
}

func TestGeneratedDataBlockedPhrases(t *testing.T) {
	for _, line := range []string{
		"- [partial] BLOCKED: `data/raw.csv` is missing",
		"- [partial] BLOCKED: missing `data/raw.csv`",
		"- [partial] BLOCKED: `data/raw.csv` is absent",
		"- [partial] BLOCKED: `data/raw.csv` not found",
		"- [partial] BLOCKED: `data/raw.csv` does not exist",
		"- [partial] BLOCKED: no input for `data/raw.csv`",
	} {
		if !reportscanHasBlocked(line) {
			t.Fatalf("%q: want the longer BLOCKED text", line)
		}
	}
	if reportscanHasBlocked("- [partial] BLOCKED: the command failed") {
		t.Fatal("BLOCKED with none of the phrases must not count")
	}
}

func reportscanHasBlocked(line string) bool {
	// Through the production entry point with no tree: the always-data
	// extension warns, and the longer text carries the BLOCKED marker.
	got := GeneratedDataWarnings("worker", line+"\n\n"+generatedDataReport("out/results.csv"), "", nil, false)
	return len(got) == 1 && strings.Contains(got[0].Message, "BLOCKED")
}

// Git is asked only for a .json file that could be data: every other settle
// costs no process.
func TestGeneratedDataAsksGitOnlyForJSON(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake git is a shell script")
	}
	f := generatedDataRepo(t)
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho call >> '"+calls+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = bin
	for _, tc := range []struct {
		file string
		text string
		asks bool
	}{
		{"internal/a.go", generatedDataReport("internal/a.go"), false},
		{"out/data.jsonl", generatedDataReport("out/data.jsonl"), false},
		{"package.json", generatedDataReport("package.json"), false},
		{"results/run.json", generatedDataReport("results/run.json"), true},
		// F8: a .json file already covered by an origin asks no Git.
		{"results/covered.json", generatedDataReport("results/covered.json") + "\n## Generated data\n\n- `results/covered.json`: from `data/raw.csv`, with `go run ./cmd/convert`\n", false},
	} {
		_ = os.Remove(calls)
		f.settle(t, "implementer", tc.text)
		if _, err := os.Stat(calls); (err == nil) != tc.asks {
			t.Fatalf("%s: git was asked = %v, want %v", tc.file, err == nil, tc.asks)
		}
	}
}

func TestGeneratedDataPlainCommaList(t *testing.T) {
	f := generatedDataRepo(t)
	for _, name := range []string{"out/a.jsonl", "out/b.csv", "out/c.csv", "data/input.csv"} {
		f.write(t, name, "x\n")
	}
	if got := f.settle(t, "implementer", "# Report\n\n## Files changed\n\n- see, out/a.jsonl for the shape\n"); len(got) != 0 {
		t.Fatalf("a sentence with a comma: warnings = %+v, want none", got)
	}
	for item, want := range map[string]string{
		"- out/a.jsonl, out/b.csv — made":            "(out/a.jsonl, out/b.csv)",
		"- out/a.jsonl,out/b.csv, src/x.go — made":   "(out/a.jsonl, out/b.csv)",
		"- out/c.csv reads data/input.csv, and more": "(out/c.csv)",
	} {
		got := f.settle(t, "implementer", "# Report\n\n## Files changed\n\n"+item+"\n")
		if len(got) != 1 || !strings.Contains(got[0].Message, want) {
			t.Fatalf("%q: warnings = %+v, want one that names %s", item, got, want)
		}
	}
}
