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
	Value  string `json:"value"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Source string `json:"source"`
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
		want = append(want, staleCLIHit{Value: staleCLIOld, Path: staleCLIDoc, Line: i, Source: "string"})
		if i <= 5 {
			named = append(named, fmt.Sprintf("%s:%d %q", staleCLIDoc, i, staleCLIOld))
		}
	}
	if !reflect.DeepEqual(line.Stale, want) {
		t.Fatalf("stale_values = %+v, want %+v", line.Stale, want)
	}
	if line.Partial != 0 || line.Verdict != "" {
		t.Fatalf("the advisory changed the result: %+v", line)
	}
	warnings := staleCLIWarnings(stderr)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "leaves 7 use(s)") || !strings.Contains(warnings[0], strings.Join(named, ", ")+" and 2 more;") {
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
	if len(warnings) != 1 || !strings.Contains(warnings[0], `guide.md:1 "runs-on: ubuntu-latest"`) {
		t.Fatalf("warnings = %q, want one for guide.md:1", warnings)
	}
	if !strings.Contains(result.out, `"stale_values":[{`) || !strings.Contains(result.out, `"guide.md"`) {
		t.Fatalf("the dispatch result does not carry the leftover: %s", result.out)
	}
}

// The result of a duplicate dispatch keeps the field of the wait it ran.
func TestStaleValuesDuplicateDispatch(t *testing.T) {
	root := t.TempDir()
	last := jsonjs.O("status", "done", "stale_values", []any{jsonjs.O("value", "old", "path", "guide.md", "line", 1, "source", "line")})
	dup := &dispatchDuplicate{composed: filepath.Join(root, "brief.md"), report: filepath.Join(root, "report.md"), taskReport: filepath.Join(root, "task.md"), duplicateOf: "prior-brief"}
	var out bytes.Buffer
	saved := platform.Stdout
	platform.Stdout = &out
	t.Cleanup(func() { platform.Stdout = saved })
	code := emitDuplicateDispatchResult("worker", "implementer", "codex", dup, last, 0, root, dispatchWriter{})
	if code != 0 || !strings.Contains(out.String(), `"stale_values":[{"value":"old","path":"guide.md","line":1,"source":"line"}]`) {
		t.Fatalf("exit=%d stdout=%s", code, out.String())
	}
}

// A password whose key is only on the removed line reaches no output.
func TestStaleValuesSecretReachesNoOutput(t *testing.T) {
	const secret = "correct-horse-battery-staple"
	g := newGuardRepo(t)
	g.env["SOHO_METRICS"] = "on"
	conf := filepath.Join(g.root, "conf.yml")
	for file, body := range map[string]string{conf: "db_password: '" + secret + "'\n", filepath.Join(g.root, "run.sh"): "login " + secret + "\n"} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	headGit(t, g.env, g.root, "add", "conf.yml", "run.sh")
	headGit(t, g.env, g.root, "commit", "-m", "conf")
	_, g.report = firstDispatch(t, g.dispatchArrivalFixture)
	if err := os.WriteFile(conf, []byte("db_password: ''\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.writeReport(t, "# Report\n\n- [done] rotated\n")
	line, out, stderr := staleCLIWait(t, g)
	if want := []staleCLIHit{{Value: "[redacted]", Path: "run.sh", Line: 1, Source: "string"}}; !reflect.DeepEqual(line.Stale, want) {
		t.Fatalf("stale_values = %+v, want %+v", line.Stale, want)
	}
	if warnings := staleCLIWarnings(stderr); len(warnings) != 1 || !strings.Contains(warnings[0], `run.sh:1 "[redacted]"`) {
		t.Fatalf("warnings = %q", warnings)
	}
	if got := staleCLIMetrics(t, g)["stale_values"]; got != float64(1) {
		t.Fatalf("metrics stale_values = %v, want 1", got)
	}
	written := out + stderr
	err := filepath.WalkDir(g.state, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		written += string(raw)
		return err
	})
	if err != nil || strings.Contains(written, secret) {
		t.Fatalf("the secret is in an output or a state file (walk: %v)", err)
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
