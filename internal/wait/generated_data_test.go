package wait

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	return SettledGeneratedDataWarnings("worker", role, f.sd, f.report, text, f.env)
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
		asks bool
	}{{"internal/a.go", false}, {"out/data.jsonl", false}, {"package.json", false}, {"results/run.json", true}} {
		_ = os.Remove(calls)
		f.settle(t, "implementer", generatedDataReport(tc.file))
		if _, err := os.Stat(calls); (err == nil) != tc.asks {
			t.Fatalf("%s: git was asked = %v, want %v", tc.file, err == nil, tc.asks)
		}
	}
}
