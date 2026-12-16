package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestExplainTextAndRecommendation(t *testing.T) {
	t.Run("explainRecommendation: the 2, 3 and 4 panel texts and the lanes-off note", func(t *testing.T) { // JS: "explainRecommendation: the 2, 3 and 4 panel texts and the lanes-off note"
		// Mutation captured: replacing the 2-panel recommendation or omitting the lanes-off note changes the asserted output.
		repo, home := t.TempDir(), t.TempDir()
		env := platform.Env{
			"SOHO_SKILL_DIR": testSkillDir(t), "HERDR_WORKSPACE_ID": "ws",
			"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": home,
			"TMPDIR": home, "PATH": home, "SOHO_DIR": filepath.Join(home, "state"),
		}
		if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		userConfig := core.ConfigFileFor("user", env, repo)
		if err := os.MkdirAll(filepath.Dir(userConfig), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(userConfig, []byte("lane.build.model=group-model\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeExplain := func(conf string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{
			"Recommendation: 2 panels - one builder and one reviewer. The lightest choice. 3 panels give room for two builders and one reviewer.",
			"Recommendation: 3 panels - two builders and one reviewer. With 2 panels there is room for one builder and one reviewer.",
			"Recommendation: 4 panels - three builders and one reviewer. With 3 panels there is room for two builders and one reviewer.",
		}
		for i, panes := range []string{"2", "3", "4"} {
			conf := "panes=" + panes + "\nlane.build.kind=grok\n"
			if panes != "2" {
				conf += "lane.review.kind=codex\n"
			}
			if panes == "4" {
				conf += "lane.review.model=gpt-5\n"
			}
			writeExplain(conf)
			ctx := core.LoadConfig(env, repo)
			rec := explainRecommendation(&ctx, env)
			if len(rec) == 0 || rec[0] != want[i] || !containsLocal(rec, "Chosen for build: grok, model group-model.") {
				t.Fatalf("panes=%s recommendation=%#v", panes, rec)
			}
			if panes == "3" && !containsLocal(rec, "Chosen for review: codex.") {
				t.Fatalf("3-panel recommendation=%#v", rec)
			}
			if panes == "4" && !containsLocal(rec, "Chosen for review: codex, model gpt-5.") {
				t.Fatalf("4-panel recommendation=%#v", rec)
			}
		}
		writeExplain("lanes=off\n")
		ctx := core.LoadConfig(env, repo)
		rec := explainRecommendation(&ctx, env)
		if !containsLocal(rec, "Each agent keeps its own assistant instead of sharing one panel.") {
			t.Fatalf("lanes-off recommendation=%#v", rec)
		}
	})
	t.Run("explainPrintRunning: the panel count, the preset order and the idle paragraph", func(t *testing.T) { // JS: "explainPrintRunning: the panel count, the preset order and the idle paragraph"
		env := platform.Env{"SOHO_SKILL_DIR": testSkillDir(t), "HERDR_WORKSPACE_ID": "ws"}
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte("panes=4\nlane.build.kind=grok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := core.LoadConfig(env, repo)
		rows := []explainRow{
			{lane: "build", role: "implementer", kind: "grok", model: "grok-4.7", activity: "working"},
			{lane: "review", role: "reviewer", kind: "codex", model: "gpt-5", activity: "idle"},
		}
		lines := explainPrintRunning(rows, "", &ctx, env, "")
		for _, line := range []string{"Panels: 4.", "build: implementer, grok, model grok-4.7, working", "review: reviewer, codex, model gpt-5, idle"} {
			if !containsLocal(lines, line) {
				t.Fatalf("running explanation missing %q: %#v", line, lines)
			}
		}
		headers := []struct{ conf, want string }{
			{conf: "panes=3\nlane.build.kind=grok\n", want: "Panels: 3."},
			{conf: "panes=2\nlane.build.kind=grok\n", want: "Panels: 2."},
			{conf: "panes=2\nlane.critical.panes=1\nlane.build.kind=grok\n", want: "Panels: 2."},
			{conf: "panes=4\npane_mode=flex\nlane.build.kind=grok\n", want: "Panels: 4 (+1 temporary)."},
			{conf: "panes=2\npane_mode=flex\nlane.build.kind=grok\n", want: "Panels: 2 (+1 temporary)."},
			{conf: "panes=4\nlane.build.roles=implementer\nlane.review.roles=reviewer\n", want: "Panels: 4."},
			{conf: "lanes=off\npanes=4\n", want: "Panels: 4."},
		}
		for _, h := range headers {
			t.Run(h.want, func(t *testing.T) {
				if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte(h.conf), 0o600); err != nil {
					t.Fatal(err)
				}
				ctx := core.LoadConfig(env, repo)
				lines := explainPrintRunning(nil, "", &ctx, env, "")
				if lines[0] != h.want {
					t.Fatalf("header = %q, want %q (all: %#v)", lines[0], h.want, lines)
				}
			})
		}
		if got := strings.Join(explainIdleParagraph(), "\n"); !strings.Contains(got, "Nothing is running yet.") || !strings.Contains(got, "Four panels are recommended:") {
			t.Fatalf("idle text changed: %s", got)
		}
	})
}

func TestExplainCommandRosterActivity(t *testing.T) {
	t.Run("parity: explain idle, roster, waiting-for-report and quota (test-friendly.sh)", func(t *testing.T) { // JS: "parity: explain idle, roster, waiting-for-report and quota (test-friendly.sh)"
		// Mutation captured: forcing explain activities to idle hides waiting-for-report and out-of-quota rows.
		env, cwd := tm6CLIEnv(t)
		bin := env.Get("PATH")
		if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
			{Argv: []string{"agent", "get", "build"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
			{Argv: []string{"agent", "get", "review"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
			{Argv: []string{"agent", "read", "review", "--source", "visible", "--lines", "20"}},
			{Argv: []string{"agent", "get", "queued"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
			{Argv: []string{"agent", "read", "queued", "--source", "visible", "--lines", "20"}},
			{Argv: []string{"agent", "get", "capped"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
			{Argv: []string{"agent", "read", "capped", "--source", "visible", "--lines", "20"}, Stdout: "Individual quota reached\n"},
		}); err != nil {
			t.Fatal(err)
		}
		env = withFakeCLI(env, bin)
		sd := filepath.Join(env.Get("SOHO_DIR"), env.Get("HERDR_WORKSPACE_ID"))
		check := func(want ...string) {
			t.Helper()
			code, out, stderr := runIn(t, []string{"explain"}, env, cwd)
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
			for _, text := range want {
				if !strings.Contains(out, text) {
					t.Fatalf("explain output missing %q: %s", text, out)
				}
			}
		}
		check("Nothing is running yet.", "never commit", "Four panels are recommended")
		tm6Write(t, filepath.Join(sd, "agents.tsv"), "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n"+
			"build\tp1\tgrok\timplementer\txai\t1\t/work\tt1\tgrok-4.7\tfull\timplementer\tbuild\n"+
			"review\tp2\tcodex\treviewer\topenai\t1\t/work\tt2\tgpt-5\ttask\treviewer\treview\n")
		// SOH-559: the shipped preset has no planners lane, so the planners
		// group line is gone from the explain listing.
		check("build: implementer, grok, model grok-4.7, working", "review: reviewer, codex, model gpt-5, idle", "Panels: 4.", "Recommendation: 4 panels", "You lead and plan in this session.")
		tm6Write(t, filepath.Join(sd, "agents.tsv"), "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nqueued\tp1\tgrok\timplementer\txai\t1\t/work\tt1\tgrok-4.7\tfull\timplementer\tbuild\n")
		tm6Write(t, filepath.Join(sd, "last-report-queued"), filepath.Join(sd, "reports", "queued.md")+"\n")
		check("build: implementer, grok, model grok-4.7, waiting for report")
		tm6Write(t, filepath.Join(sd, "agents.tsv"), "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n"+
			"capped\tp2\tcodex\treviewer\topenai\t1\t/work\tt2\tgpt-5\ttask\treviewer\treview\n")
		_ = os.Remove(filepath.Join(sd, "last-report-capped"))
		check("review: reviewer, codex, model gpt-5, out of quota")
	})
	t.Run("parity: explain with two panels recommends one builder and one reviewer", func(t *testing.T) { // JS: "parity: explain with two panels recommends one builder and one reviewer"
		// Mutation captured: restoring the old two-panel sentence ("the review
		// happens here") fails the recommendation and the absence assertions.
		env, cwd := tm6CLIEnv(t)
		bin := env.Get("PATH")
		if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
			{Argv: []string{"agent", "get", "build"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
			{Argv: []string{"agent", "get", "review"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
			{Argv: []string{"agent", "read", "review", "--source", "visible", "--lines", "20"}},
		}); err != nil {
			t.Fatal(err)
		}
		env = withFakeCLI(env, bin)
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=2\nlane.build.kind=grok\nlane.review.kind=codex\n")
		sd := filepath.Join(env.Get("SOHO_DIR"), env.Get("HERDR_WORKSPACE_ID"))
		tm6Write(t, filepath.Join(sd, "agents.tsv"), "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n"+
			"build\tp1\tgrok\timplementer\txai\t1\t/work\tt1\tgrok-4.7\tfull\timplementer\tbuild\n"+
			"review\tp2\tcodex\treviewer\topenai\t1\t/work\tt2\tgpt-5\ttask\treviewer\treview\n")
		code, out, stderr := runIn(t, []string{"explain"}, env, cwd)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
		for _, text := range []string{"Panels: 2.", "Recommendation: 2 panels - one builder and one reviewer.", "You lead and plan in this session."} {
			if !strings.Contains(out, text) {
				t.Fatalf("two-panel explain output missing %q: %s", text, out)
			}
		}
		for _, gone := range []string{"Planners", "review happens"} {
			if strings.Contains(out, gone) {
				t.Fatalf("two-panel explain output still mentions %q: %s", gone, out)
			}
		}
	})
	t.Run("parity: explain --json dies 2 (test-friendly.sh)", func(t *testing.T) { // JS: "parity: explain --json dies 2 (test-friendly.sh)"
		root := t.TempDir()
		env := platform.Env{"SOHO_SKILL_DIR": testSkillDir(t), "SOHO_DIR": filepath.Join(root, "state"), "HERDR_WORKSPACE_ID": "ws", "HOME": root}
		code, out, stderr := runIn(t, []string{"explain", "--json"}, env, root)
		if code != 2 || out != "" || !strings.Contains(stderr, "explain: takes no arguments") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
		}
	})
}

func containsLocal(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func TestExplainRecommendationShowsModelListAndCap(t *testing.T) {
	env := platform.Env{"SOHO_SKILL_DIR": testSkillDir(t), "HERDR_WORKSPACE_ID": "ws"}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(conf string) *core.Config {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := core.LoadConfig(env, repo)
		return &ctx
	}
	ctx := write("panes=4\nlane.build.kind=grok\nlane.build.models=m1,m2\nmodel_cap=2\n")
	rec := explainRecommendation(ctx, env)
	if !containsLocal(rec, "Chosen for build: grok, models m1,m2 (model_cap 2 live workers per model).") {
		t.Fatalf("models/cap recommendation=%#v", rec)
	}
	ctx = write("panes=4\nlane.build.kind=grok\nlane.build.model=m1\n")
	rec = explainRecommendation(ctx, env)
	if !containsLocal(rec, "Chosen for build: grok, model m1.") {
		t.Fatalf("single-model recommendation=%#v", rec)
	}
}

func TestUsageExit13CoversTheModelCap(t *testing.T) {
	code, help, stderr := runIn(t, []string{"--help"}, platform.Env{}, t.TempDir())
	if code != 0 || stderr != "" {
		t.Fatalf("--help exit=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"10 lane busy (including a full lane with only working workers)",
		"13 an idle worker of a full lane has different settings than the request",
		"or opening on an inherited lane.<name>.models list with every model at model_cap",
		"picks the first model below the cap when opening for a role that inherits the list",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("--help lacks %q", want)
		}
	}
}

func TestLintUsageNamesAgent(t *testing.T) {
	want := "  soho lint <brief.md> [--role <role>] [--agent <name>]\n"
	if !strings.Contains(usage, want) {
		t.Fatalf("usage lacks %q", want)
	}
}

// SOH-633: explain names the workers' hooks_off value when it is set, and
// says nothing about it otherwise.
func TestSoh633ExplainHooksOff(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	env := platform.Env{
		"SOHO_SKILL_DIR": testSkillDir(t), "HERDR_WORKSPACE_ID": "ws",
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": home,
		"TMPDIR": home, "PATH": home, "SOHO_DIR": filepath.Join(home, "state"),
	}
	if err := os.MkdirAll(filepath.Join(repo, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	const want = "Hooks turned off in the workers: checklist (worker.hooks_off; a role.<role>.hooks_off key changes one role)."
	for _, tc := range []struct {
		conf string
		show bool
	}{{"lane.build.kind=grok\n", false}, {"lane.build.kind=grok\nworker.hooks_off=checklist\n", true}, {"lanes=off\nworker.hooks_off=checklist\n", true}} {
		if err := os.WriteFile(filepath.Join(repo, ".agents", "soho.conf"), []byte(tc.conf), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx := core.LoadConfig(env, repo)
		rec := explainRecommendation(&ctx, env)
		if containsLocal(rec, want) != tc.show {
			t.Fatalf("conf %q: recommendation=%#v; want the hooks_off line=%v", tc.conf, rec, tc.show)
		}
	}
}
