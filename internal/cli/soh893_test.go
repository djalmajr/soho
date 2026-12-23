package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

const (
	staleCLIOld = "the worker stopped before its report"
	staleCLIDoc = "docs/guide.md"
)

type staleCLIHit struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Source string `json:"source"`
	From   string `json:"from"`
}

type staleCLILine struct {
	Status  string        `json:"status"`
	Partial int           `json:"partial"`
	Verdict string        `json:"verdict_effective"`
	Stale   []staleCLIHit `json:"stale_values"`
}

// newStaleCLIFixture dispatches one edit task over a real worktree whose
// document repeats, on uses lines, the message that the task then changes.
func newStaleCLIFixture(t *testing.T, uses int) *guardWaitFixture {
	t.Helper()
	return newStaleCLIFixtureAt(t, staleCLIDoc, uses)
}

func newStaleCLIFixtureAt(t *testing.T, doc string, uses int) *guardWaitFixture {
	t.Helper()
	g := newGuardRepo(t)
	g.env["SOHO_METRICS"] = "on"
	write := func(name, body string) {
		t.Helper()
		file := filepath.Join(g.root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("src/msg.go", "package src\n\nconst msg = \""+staleCLIOld+"\"\n")
	write(doc, strings.Repeat("It prints: "+staleCLIOld+".\n", uses))
	headGit(t, g.env, g.root, "add", "src/msg.go", doc)
	headGit(t, g.env, g.root, "commit", "-m", "message")
	if err := os.WriteFile(g.brief, []byte("# Goal\n\nChange the message.\n\n# Owned files\n\n- `src/msg.go`\n\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, g.report = firstDispatch(t, g.dispatchArrivalFixture)
	write("src/msg.go", "package src\n\nconst msg = \"the worker ended with no report\"\n")
	return g
}

func staleCLIWait(t *testing.T, g *guardWaitFixture, extra ...string) (staleCLILine, string, string) {
	t.Helper()
	code, out, stderr := g.runWait(t, extra...)
	if code != 0 {
		t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
	}
	var line staleCLILine
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line); err != nil {
		t.Fatalf("wait JSON %q: %v", out, err)
	}
	if line.Status != "done" {
		t.Fatalf("status = %q, want done", line.Status)
	}
	return line, out, stderr
}

func staleCLIWarnings(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "old value") {
			out = append(out, line)
		}
	}
	return out
}

func staleCLIMetrics(t *testing.T, g *guardWaitFixture) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(g.state, "ws", "metrics.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &line); err != nil {
		t.Fatalf("metrics %q: %v", raw, err)
	}
	if strings.Contains(string(raw), staleCLIOld) || strings.Contains(string(raw), staleCLIDoc) {
		t.Fatalf("metrics line carries the value or the path: %s", raw)
	}
	return line
}

func TestStaleValuesWaitReportsLeftovers(t *testing.T) {
	g := newStaleCLIFixture(t, 7)
	g.writeReport(t, "# Report\n\n- [done] message changed\n")
	line, _, stderr := staleCLIWait(t, g)
	var want []staleCLIHit
	var named []string
	for i := 1; i <= 7; i++ {
		want = append(want, staleCLIHit{Path: staleCLIDoc, Line: i, Source: "string", From: "src/msg.go:3"})
		if i <= 5 {
			named = append(named, fmt.Sprintf("%s:%d still has a text that this change replaced at src/msg.go:3", staleCLIDoc, i))
		}
	}
	if !reflect.DeepEqual(line.Stale, want) {
		t.Fatalf("stale_values = %+v, want %+v", line.Stale, want)
	}
	if line.Partial != 0 || line.Verdict != "" {
		t.Fatalf("the advisory changed the result: %+v", line)
	}
	warnings := staleCLIWarnings(stderr)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "leaves 7 use(s)") || !strings.Contains(warnings[0], strings.Join(named, "; ")+" and 2 more.") {
		t.Fatalf("warnings = %q, want one with five hits and 2 more", warnings)
	}
	if got := staleCLIMetrics(t, g)["stale_values"]; got != float64(7) {
		t.Fatalf("metrics stale_values = %v, want 7", got)
	}
	// The field is there again; the warning belongs to the report, once.
	line, _, stderr = staleCLIWait(t, g)
	if len(line.Stale) != 7 || len(staleCLIWarnings(stderr)) != 0 {
		t.Fatalf("second wait: %d hits, warnings %q; want 7 and none", len(line.Stale), staleCLIWarnings(stderr))
	}
}

func TestStaleValuesWaitSilent(t *testing.T) {
	const plain = "# Report\n\n- [done] message changed\n"
	for _, tc := range []struct {
		name, report string
		prepare      func(t *testing.T, g *guardWaitFixture)
		extra        []string
	}{
		{name: "the report answers the hit", report: "# Report\n\n## Sweep\n\n- `" + staleCLIDoc + ":1`: quotes the old release\n"},
		{name: "observe", report: plain, extra: []string{"--observe"}},
		{name: "no origin proof", report: plain, prepare: func(t *testing.T, g *guardWaitFixture) {
			if err := os.Remove(filepath.Join(g.root, ".git", snapshotOriginMarker)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a read-only role", report: plain, prepare: func(t *testing.T, g *guardWaitFixture) {
			names, err := filepath.Glob(filepath.Join(g.state, "ws", "briefs", "worker-*.dispatch.json"))
			if err != nil || len(names) != 1 {
				t.Fatalf("sidecars %v: %v", names, err)
			}
			raw, err := os.ReadFile(names[0])
			if err != nil {
				t.Fatal(err)
			}
			var side map[string]any
			if err := json.Unmarshal(raw, &side); err != nil {
				t.Fatal(err)
			}
			if side["role"] != "implementer" {
				t.Fatalf("fixture role = %v, want implementer", side["role"])
			}
			side["role"] = "scouter"
			if raw, err = json.Marshal(side); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(names[0], raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newStaleCLIFixture(t, 1)
			if tc.prepare != nil {
				tc.prepare(t, g)
			}
			g.writeReport(t, tc.report)
			_, out, stderr := staleCLIWait(t, g, tc.extra...)
			if strings.Contains(out, "stale_values") || len(staleCLIWarnings(stderr)) != 0 {
				t.Fatalf("unexpected advisory: out=%s stderr=%s", out, stderr)
			}
			if tc.extra == nil {
				if got, ok := staleCLIMetrics(t, g)["stale_values"]; ok {
					t.Fatalf("metrics stale_values = %v, want no field", got)
				}
			}
		})
	}
}

// A blocking dispatch settles through its own writer: its result stays the
// only JSON line and the warning still goes out.
func TestStaleValuesBlockingDispatch(t *testing.T) {
	g := newGuardRepo(t)
	doc := filepath.Join(g.root, "guide.md")
	if err := os.WriteFile(doc, []byte("The job uses runs-on: ubuntu-latest today.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	headGit(t, g.env, g.root, "add", "guide.md")
	headGit(t, g.env, g.root, "commit", "-m", "guide")
	result := runBlockingGuardDispatch(t, g, func(t *testing.T, report string) {
		body := strings.Replace(guardWorkflow, "runs-on: ubuntu-latest", "runs-on: macos-latest", 1)
		if err := os.WriteFile(g.workflow, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, []byte("# Report\n\n- [done] runner\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if result.code != 0 || dispatchOutputStatus(t, result.out) != "done" {
		t.Fatalf("dispatch = %d; out=%s stderr=%s", result.code, result.out, result.stderr)
	}
	if lines := strings.Split(strings.TrimSpace(result.out), "\n"); len(lines) != 1 {
		t.Fatalf("stdout has %d lines, want the one dispatch result: %s", len(lines), result.out)
	}
	warnings := staleCLIWarnings(result.stderr)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "guide.md:1 still has a text that this change replaced at "+guardWorkflowPath+":6") {
		t.Fatalf("warnings = %q, want one for guide.md:1", warnings)
	}
	if !strings.Contains(result.out, `"stale_values":[{`) || !strings.Contains(result.out, `"guide.md"`) {
		t.Fatalf("the dispatch result does not carry the leftover: %s", result.out)
	}
}

// The result of a duplicate dispatch keeps the field of the wait it ran.
func TestStaleValuesDuplicateDispatch(t *testing.T) {
	root := t.TempDir()
	last := jsonjs.O("status", "done", "stale_values", []any{jsonjs.O("path", "guide.md", "line", 1, "source", "line", "from", "a.yml:2")})
	dup := &dispatchDuplicate{composed: filepath.Join(root, "brief.md"), report: filepath.Join(root, "report.md"), taskReport: filepath.Join(root, "task.md"), duplicateOf: "prior-brief"}
	var out bytes.Buffer
	saved := platform.Stdout
	platform.Stdout = &out
	t.Cleanup(func() { platform.Stdout = saved })
	code := emitDuplicateDispatchResult("worker", "implementer", "codex", dup, last, 0, root, dispatchWriter{})
	if code != 0 || !strings.Contains(out.String(), `"stale_values":[{"path":"guide.md","line":1,"source":"line","from":"a.yml:2"}]`) {
		t.Fatalf("exit=%d stdout=%s", code, out.String())
	}
}

// staleSecretForms are the ways to write a secret of the two reviews of
// SOH-893. "@" is the place of the value.
var staleSecretForms = []struct{ name, text string }{
	{"kubernetes.yml", "- name: DB_PASSWORD\n  value: '@'\n"},
	{"terraform.tf", "variable \"db_password\" {\n  default = \"@\"\n}\n"},
	{"table.toml", "[password]\nvalue = \"@\"\n"},
	{"create.sql", "CREATE USER app WITH PASSWORD '@';\n"},
	{"identified.sql", "CREATE USER app IDENTIFIED BY '@';\n"},
	{"Dockerfile", "ENV DB_PASSWORD \"@\"\n"},
	{"netrc.conf", "machine db login app password \"@\"\n"},
	{"property.xml", "<property name=\"password\">@</property>\n"},
	{"key.xml", "<add key=\"DbPassword\" value=\"@\" />\n"},
	{"short.env", "DB_PASS='@'\n"},
	{"mysql.env", "MYSQL_PWD='@'\n"},
	{"long.env", "DB_PASSWORD=\"@\"\n"},
	{"camel.yml", "dbPass: '@'\n"},
	{"pass.yml", "pass: '@'\n"},
	{"pwd.yml", "pwd: '@'\n"},
	{"plain.yml", "db_password: '@'\n"},
	{"object.json", "{\"name\": \"DB_PASSWORD\", \"value\": \"@\"}\n"},
	{"code.go", "package conf\n\nconst dbPassword = \"@\"\n"},
	{"connection.ini", "db = \"Server=db;Pwd=@;Database=app\"\n"},
	{"connection2.ini", "db = \"Server=db;Password=@;Database=app\"\n"},
	{"url.ini", "db = \"postgres://app:@/app\"\n"},
	{"header.sh", "curl -H 'X-Auth: @'\n"},
	{"cookie.sh", "curl -H 'Cookie: session=@'\n"},
	{"user.sh", "curl -u admin:'@'\n"},
	{"authorization.sh", "curl -H 'Authorization: Basic @'\n"},
	{"open.ts", "const password = `first\nsecond\n@`\n"},
	{"next.ts", "const password =\n  `@`\n"},
	{"key.pem", "-----BEGIN PRIVATE " + "KEY-----\nMIIE@\n-----END PRIVATE " + "KEY-----\n"},
}

func staleSecretOf(form int) string { return fmt.Sprintf("correct-horse-%c-battery-staple", 'a'+form) }

// writeStaleSecrets commits every form with its secret and, for each one, an
// unchanged file that keeps the text and the bare secret. The name of the
// first of these files holds its secret (F1.3). It returns the brief's report
// and what the task does: every form loses its text.
func writeStaleSecrets(t *testing.T, g *guardWaitFixture) (report string, change func(t *testing.T)) {
	t.Helper()
	write := func(t *testing.T, name, body string) {
		t.Helper()
		file := filepath.Join(g.root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, form := range staleSecretForms {
		secret := staleSecretOf(i)
		text := strings.ReplaceAll(form.text, "@", secret)
		write(t, "settings/"+form.name, "keep\n"+text)
		name := fmt.Sprintf("kept/%d.txt", i)
		if i == 0 {
			name = "kept/0-" + secret + ".txt"
		}
		write(t, name, text+"run "+secret+"\n")
	}
	headGit(t, g.env, g.root, "add", "settings", "kept")
	headGit(t, g.env, g.root, "commit", "-m", "secrets")
	if err := os.WriteFile(g.brief, []byte("# Goal\n\nRotate.\n\n# Owned files\n\n- `settings/`\n\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// F1.1: the report declares one of the secrets.
	report = "# Report\n\n- [done] rotated\n\n## Changed values\n\n- removed `" + staleSecretOf(1) + "`\n"
	return report, func(t *testing.T) {
		for _, form := range staleSecretForms {
			write(t, "settings/"+form.name, "keep\n")
		}
	}
}

// assertNoStaleSecret looks for every secret in the outputs and in every file
// of the state directory. Only the report itself may hold the one it declares.
func assertNoStaleSecret(t *testing.T, g *guardWaitFixture, report string, outputs ...string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(g.state, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if string(raw) != report {
			outputs = append(outputs, path+"\n"+string(raw))
		}
		files++
		return err
	})
	if err != nil || files < 3 {
		t.Fatalf("read %d state files: %v", files, err)
	}
	for _, text := range outputs {
		if strings.Contains(text, "correct-horse") || strings.Contains(text, "battery-staple") {
			t.Fatalf("a secret is in an output or a state file:\n%s", text)
		}
	}
}

// assertStaleForms proves that every form gave a hit, so that a silent audit
// cannot pass for a clean one.
func assertStaleForms(t *testing.T, hits []staleCLIHit) {
	t.Helper()
	found := map[string]string{}
	for _, hit := range hits {
		if found[hit.Path] == "" {
			found[hit.Path] = hit.From
		}
	}
	for i, form := range staleSecretForms {
		path, from := fmt.Sprintf("kept/%d.txt", i), "settings/"+form.name+":"
		switch i {
		case 0:
			path = "kept/0-*.txt"
		case 1:
			from = "report"
		}
		if !strings.HasPrefix(found[path], from) {
			t.Errorf("%s: from = %q, want %s…", path, found[path], from)
		}
	}
}

func TestStaleValuesSecretReachesNoOutput(t *testing.T) {
	g := newGuardRepo(t)
	g.env["SOHO_METRICS"] = "on"
	report, change := writeStaleSecrets(t, g)
	_, g.report = firstDispatch(t, g.dispatchArrivalFixture)
	change(t)
	g.writeReport(t, report)
	line, out, stderr := staleCLIWait(t, g)
	assertStaleForms(t, line.Stale)
	if len(staleCLIWarnings(stderr)) != 1 {
		t.Fatalf("stderr = %s, want one warning", stderr)
	}
	staleCLIMetrics(t, g)
	assertNoStaleSecret(t, g, report, out, stderr)
}

func TestStaleValuesSecretReachesNoDispatchOutput(t *testing.T) {
	g := newGuardRepo(t)
	report, change := writeStaleSecrets(t, g)
	result := runBlockingGuardDispatch(t, g, func(t *testing.T, path string) {
		change(t)
		if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	var line staleCLILine
	if err := json.Unmarshal([]byte(strings.TrimSpace(result.out)), &line); err != nil || result.code != 0 {
		t.Fatalf("dispatch = %d %v; out=%s stderr=%s", result.code, err, result.out, result.stderr)
	}
	assertStaleForms(t, line.Stale)
	if len(staleCLIWarnings(result.stderr)) != 1 {
		t.Fatalf("stderr = %s, want one warning", result.stderr)
	}
	assertNoStaleSecret(t, g, report, result.out, result.stderr)
}

// F1.2: an audit that fails or runs out of time after it found the hits says
// nothing about them. The origin check after the search is where it ends.
func TestStaleValuesSecretWhenTheAuditEnds(t *testing.T) {
	for name, late := range map[string]bool{"error": false, "time limit": true} {
		t.Run(name, func(t *testing.T) {
			g := newGuardRepo(t)
			g.env["SOHO_METRICS"] = "on"
			report, change := writeStaleSecrets(t, g)
			_, g.report = firstDispatch(t, g.dispatchArrivalFixture)
			change(t)
			g.writeReport(t, report)
			// The behavior audit asks twice, this one before and after.
			calls := 0
			matches := func(ctx context.Context, _ platform.Env, _, _, _ string) bool {
				calls++
				if calls == 4 && late {
					<-ctx.Done()
				}
				return calls < 4
			}
			var out, stderr bytes.Buffer
			oldOut, oldErr := platform.Stdout, platform.Stderr
			platform.Stdout, platform.Stderr = &out, &stderr
			code := waitpkg.WaitForWithGuardOrigin([]string{"worker"}, filepath.Join(g.state, "ws"), g.config, g.env, 60000, false, g.root, matches)
			platform.Stdout, platform.Stderr = oldOut, oldErr
			if code != 0 || calls != 4 || strings.Contains(out.String(), "stale") || len(staleCLIWarnings(stderr.String())) != 0 {
				t.Fatalf("wait = %d after %d checks; out=%s stderr=%s", code, calls, out.String(), stderr.String())
			}
			if got := staleCLIMetrics(t, g)["stale_skipped"]; (got == "timeout") != late {
				t.Fatalf("stale_skipped = %v, want timeout: %v", got, late)
			}
			assertNoStaleSecret(t, g, report, out.String(), stderr.String())
		})
	}
}

// When the time limit ends the audit, only the metrics line says so. The
// origin check is the last step that the test can hold back.
func TestStaleValuesTimeoutIsInTheMetrics(t *testing.T) {
	g := newStaleCLIFixture(t, 1)
	g.writeReport(t, "# Report\n\n- [done] message changed\n")
	slow := func(ctx context.Context, _ platform.Env, _, _, _ string) bool {
		<-ctx.Done()
		return false
	}
	var out, stderr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &out, &stderr
	code := waitpkg.WaitForWithGuardOrigin([]string{"worker"}, filepath.Join(g.state, "ws"), g.config, g.env, 60000, false, g.root, slow)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 0 || strings.Contains(out.String(), "stale") || strings.Contains(stderr.String(), "old value") {
		t.Fatalf("wait = %d; out=%s stderr=%s", code, out.String(), stderr.String())
	}
	line := staleCLIMetrics(t, g)
	if _, ok := line["stale_values"]; ok || line["stale_skipped"] != "timeout" {
		t.Fatalf("metrics = %v, want stale_skipped timeout and no count", line)
	}
}

// The JSON line goes raw to the terminal: a control character in a path is
// written as an escape there and in the warning.
func TestStaleValuesPathWithControlCharacter(t *testing.T) {
	g := newStaleCLIFixtureAt(t, "docs/a\u009bb.md", 1)
	g.writeReport(t, "# Report\n\n- [done] message changed\n")
	line, out, stderr := staleCLIWait(t, g)
	if len(line.Stale) != 1 || line.Stale[0].Path != `docs/a\u009bb.md` || strings.Contains(out+stderr, "\u009b") {
		t.Fatalf("stale_values = %+v; out=%q stderr=%q", line.Stale, out, stderr)
	}
}
