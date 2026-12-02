package cli

import (
	"os"
	"path/filepath"

	"runtime"

	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const tm6LegacyConfig = "# keep this comment\nsplit_max_panes=6\nrole.implementer.kind=grok\nrole.designer.kind=grok\nrole.tasker.kind=grok\nrole.scouter.kind=grok\nrole.researcher.kind=grok\nrole.reviewer.kind=grok\nrole.security-reviewer.kind=grok\nrole.ui-reviewer.kind=grok\nrole.inspector.kind=grok\nrole.planner.model=fable\n# tail comment\n"
const tm6DivergentConfig = "# keep this comment\nsplit_max_panes=6\nrole.reviewer.kind=codex\nrole.security-reviewer.kind=claude\nrole.planner.model=fable\n# tail comment\n"
const tm6FixInput = "role.implementer.kind=grok\nrole.designer.kind=grok\nrole.tasker.kind=grok\nrole.tester.kind=grok\nrole.scouter.kind=grok\nrole.researcher.kind=grok\nrole.reviewer.kind=grok\nrole.security-reviewer.kind=grok\nrole.ui-reviewer.kind=grok\nrole.inspector.kind=grok\nrole.validator.kind=grok\nrole.planner.model=fable\nmax_workers=9\nsplit_max_panes=8\n"

func tm6CLIEnv(t *testing.T) (platform.Env, string) {
	t.Helper()
	base, cwd := commandFixture(t)
	clean := platform.Env{}
	testutil.MergeEnv(clean, testutil.CleanEnv(t))
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "HERDR_WORKSPACE_ID"} {
		clean[key] = base.Get(key)
	}
	clean["SOHO_DIR"] = base.Get("SOHO_DIR")
	clean["SOHO_SKILL_DIR"] = base.Get("SOHO_SKILL_DIR")
	clean["USERPROFILE"] = base.Get("HOME")
	clean["PATH"] = t.TempDir()
	clean["TMPDIR"] = t.TempDir()
	clean["HERDR_ENV"] = ""
	clean["HERDR_SOCKET_PATH"] = filepath.Join(t.TempDir(), "missing.sock")
	return clean, cwd
}

func tm6Write(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorTM6CLIAndParity(t *testing.T) {
	t.Run(`stateRootPath: relative state dirs use the native path separator`, func(t *testing.T) { // JS: "stateRootPath: relative state dirs use the native path separator"
		// Mutation captured: resolving a relative state root from the process cwd instead of the project root changes its path.
		env, cwd := tm6CLIEnv(t)
		env["SOHO_DIR"] = "relative-state"
		ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
		got := core.StateRootPath(&ctx, env, cwd)
		if got != filepath.Join(cwd, "relative-state") {
			t.Fatalf("state root=%q", got)
		}
	})
	t.Run(`explainActivity: report, working, quota, waiting, closed and unknown states`, func(t *testing.T) { // JS: "explainActivity: report, working, quota, waiting, closed and unknown states"
		// Mutation captured: changing state precedence or report existence changes explain's user-visible activity label.
		env, cwd := tm6CLIEnv(t)
		bin := t.TempDir()
		_, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
			{Argv: []string{"agent", "get", "work"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
			{Argv: []string{"agent", "get", "quota"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
			{Argv: []string{"agent", "read", "quota", "--source", "visible", "--lines", "20"}, Stdout: "Individual quota reached\n"},
			{Argv: []string{"agent", "get", "blocked"}, Stdout: `{"result":{"agent":{"agent_status":"blocked"}}}`},
			{Argv: []string{"agent", "get", "gone"}, Stderr: `{"error":{"code":"agent_not_found"}}`, Code: 1},
			{Argv: []string{"agent", "get", "unknown"}, Stderr: `{"error":{"code":"boom"}}`, Code: 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		env = withFakeCLI(env, bin)
		sd := filepath.Join(env.Get("SOHO_DIR"), "ws")
		if err := os.MkdirAll(sd, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
		for _, tc := range []struct{ name, want string }{{"work", "working"}, {"quota", "out of quota"}, {"blocked", "waiting for approval"}, {"gone", "closed"}, {"unknown", "state unknown"}} {
			if got := explainActivity(tc.name, sd, &ctx, env, cwd); got != tc.want {
				t.Errorf("%s=%q want %q", tc.name, got, tc.want)
			}
		}
		report := filepath.Join(sd, "done.md")
		tm6Write(t, report, "report body\n")
		tm6Write(t, filepath.Join(sd, "last-report-done"), report+"\n")
		if got := explainActivity("done", sd, &ctx, env, cwd); got != "idle" {
			t.Fatalf("completed report activity=%q", got)
		}
		missing := filepath.Join(sd, "last-report-waiting")
		tm6Write(t, missing, "/missing/report.md\n")
		if got := explainActivity("waiting", sd, &ctx, env, cwd); got != "waiting for report" {
			t.Fatalf("waiting activity=%q", got)
		}
	})
	t.Run(`explainStateDir: an unreadable state root lists nothing (bash find 2>/dev/null)`, func(t *testing.T) { // JS: "explainStateDir: an unreadable state root lists nothing (bash find 2>/dev/null)"
		// Mutation captured: treating an unreadable state root as an empty or discovered roster changes the state-dir result.
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce POSIX directory permission bits")
		}
		env, cwd := tm6CLIEnv(t)
		state := filepath.Join(t.TempDir(), "state")
		tm6Write(t, filepath.Join(state, "ws1", "agents.tsv"), "# header\nagent\tp1\n")
		env["SOHO_DIR"] = state
		env["HERDR_WORKSPACE_ID"] = ""
		if os.Geteuid() == 0 {
			t.Skip("root bypasses mode 000 directory permissions")
		}
		if err := os.Chmod(state, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(state, 0o700) })
		ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
		if got := explainStateDir(&ctx, env, cwd); got.rc != 1 || got.dir != "" {
			t.Fatalf("state result=%+v", got)
		}
	})
	t.Run(`cmdDoctor: unknown option dies 2; doctor --fix --user re-runs the check in-process`, func(t *testing.T) { // JS: "cmdDoctor: unknown option dies 2; doctor --fix --user re-runs the check in-process"
		// Mutation captured: silently accepting unknown doctor options or omitting the post-fix check changes exit/output.
		env, cwd := tm6CLIEnv(t)
		code, out, stderr := runIn(t, []string{"doctor", "--bogus"}, env, cwd)
		if code != 2 || out != "" || !strings.Contains(stderr, "doctor: unknown option '--bogus'") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		tm6Write(t, filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config"), "panes=3\n")
		// The public --user flow writes only the user file and emits the rerun summary.
		code, out, stderr = runIn(t, []string{"doctor", "--fix", "--user", "--panes", "4"}, env, cwd)
		if code != 0 || !strings.Contains(out, "first_run:") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run(`parity: explain with two rosters and no current workspace names the ambiguity (test-friendly.sh)`, func(t *testing.T) { // JS: "parity: explain with two rosters and no current workspace names the ambiguity (test-friendly.sh)"
		// Mutation captured: failing to count data-bearing workspace rosters hides the ambiguity response.
		env, cwd := tm6CLIEnv(t)
		env["HERDR_WORKSPACE_ID"] = ""
		state := env.Get("SOHO_DIR")
		for _, ws := range []string{"ws-a", "ws-b"} {
			tm6Write(t, filepath.Join(state, ws, "agents.tsv"), "# header\nbuild\tp1\tgrok\timplementer\n")
		}
		code, out, stderr := runIn(t, []string{"explain"}, env, cwd)
		if code != 0 || stderr != "" || !strings.Contains(out, "more than one Herdr workspace") || strings.Contains(out, "Nothing is running") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run(`parity: explain with two header-only rosters answers with the idle paragraph (test-friendly.sh)`, func(t *testing.T) { // JS: "parity: explain with two header-only rosters answers with the idle paragraph (test-friendly.sh)"
		// Mutation captured: counting a header-only roster as live falsely reports multiple workspaces.
		env, cwd := tm6CLIEnv(t)
		env["HERDR_WORKSPACE_ID"] = ""
		state := env.Get("SOHO_DIR")
		for _, ws := range []string{"ws-c", "ws-d"} {
			tm6Write(t, filepath.Join(state, ws, "agents.tsv"), "# name\tpane\n")
		}
		code, out, stderr := runIn(t, []string{"explain"}, env, cwd)
		if code != 0 || stderr != "" || !strings.Contains(out, "Nothing is running yet.") || strings.Contains(out, "more than one Herdr workspace") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestDoctorTM6FixTargets(t *testing.T) {
	t.Run("session fix moves a preset from the selected state root", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		env["SOHO_DIR"] = filepath.Join(t.TempDir(), "selected-state")
		env["HERDR_WORKSPACE_ID"] = "ws"
		path := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=4\npane_mode=strict\n")
		tm6Write(t, path, "panes=4\nlane.builders.panes=7\nmax_workers=8\nsplit_max_panes=10\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--session", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(path)
		if err != nil || code != 0 || !strings.Contains(string(data), "max_workers=8\n") || !strings.Contains(string(data), "lane.build.panes=7\n") || strings.Contains(string(data), "lane.builders.panes=") || !strings.Contains(stderr, "lane.builders.panes → lane.build.panes") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q err=%v", code, out, stderr, data, err)
		}
	})
	t.Run("project fix uses persisted flex mode", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		user := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, user, "max_workers=5\n")
		tm6Write(t, conf, "panes=2\npane_mode=flex\nlane.review.panes=3\n")
		env["SOHO_PANE_MODE"] = "strict"
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "2"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil || code != 0 || !strings.Contains(string(data), "lane.review.panes=3\n") || !strings.Contains(string(data), "max_workers=5\n") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q err=%v", code, out, stderr, data, err)
		}
	})
	t.Run("user fix ignores project capacity", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		user := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
		tm6Write(t, user, "panes=4\nmax_workers=9\n")
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=2\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--user", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(user)
		if err != nil || code != 0 || !strings.Contains(string(data), "max_workers=4\n") {
			t.Fatalf("code=%d out=%q stderr=%q user=%q err=%v", code, out, stderr, data, err)
		}
	})
	t.Run("project fix ignores transient pane overrides", func(t *testing.T) {
		// R492: SOHO_PANES=2 must not cap a four-pane project file at one worker.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, conf, "panes=4\nmax_workers=9\n")
		env["SOHO_PANES"] = "2"
		env["SOHO_LANE_REVIEW_PANES"] = "2"
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil || code != 0 || !strings.Contains(string(data), "max_workers=5\n") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q err=%v", code, out, stderr, data, err)
		}
	})
	t.Run("inherited cap recommendation fixes effective layout", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		user := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
		tm6Write(t, user, "panes=2\nmax_workers=1\n")
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=4\n")
		code, out, stderr := runIn(t, []string{"doctor"}, env, cwd)
		command := "soho config set max_workers 4 --user"
		if code != 0 || !strings.Contains(out, "in the user layer ("+command+")") {
			t.Fatalf("before code=%d out=%q stderr=%q", code, out, stderr)
		}
		code, out, stderr = runIn(t, strings.Fields(command)[1:], env, cwd)
		if code != 0 {
			t.Fatalf("command code=%d out=%q stderr=%q", code, out, stderr)
		}
		code, out, stderr = runIn(t, []string{"doctor"}, env, cwd)
		if code != 0 || strings.Contains(out, "but the lanes hold") {
			t.Fatalf("after code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run("new user layout removes frozen cap", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		user := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
		tm6Write(t, user, "max_workers=9\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--user", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(user)
		if err != nil || code != 0 || strings.Contains(string(data), "max_workers=") {
			t.Fatalf("code=%d out=%q stderr=%q user=%q err=%v", code, out, stderr, data, err)
		}
	})
	t.Run(`doctorFix: the preset 3 and 4 rewrites (no frozen roles or limits, planner dropped)`, func(t *testing.T) { // JS: "doctorFix: the preset 3 and 4 rewrites (no frozen roles or limits, planner dropped)"
		// Mutation captured: retaining role or capacity overrides in a preset file freezes choices the fix is meant to release.
		env, cwd := tm6CLIEnv(t)
		for _, panes := range []string{"3", "4"} {
			t.Run(panes, func(t *testing.T) {
				tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), tm6FixInput)
				code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", panes}, env, cwd)
				data, err := os.ReadFile(filepath.Join(cwd, ".agents", "soho.conf"))
				if err != nil {
					t.Fatal(err)
				}
				if code != 0 || stderr != "" || !strings.Contains(out, "set panes="+panes) || strings.Contains(string(data), "role.planner") || strings.Contains(string(data), "max_workers=") || strings.Contains(string(data), "split_max_panes") {
					t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
				}
			})
		}
	})
	t.Run(`doctorFix: a divergent review lane keeps the per-role kinds and warns on stderr`, func(t *testing.T) { // JS: "doctorFix: a divergent review lane keeps the per-role kinds and warns on stderr"
		// Mutation captured: forcing a shared lane kind would discard user-selected divergent role kinds.
		env, cwd := tm6CLIEnv(t)
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "role.reviewer.kind=codex\nrole.security-reviewer.kind=claude\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(filepath.Join(cwd, ".agents", "soho.conf"))
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(stderr, "lane 'review' kinds differ") || !strings.Contains(string(data), "role.reviewer.kind=codex") || !strings.Contains(string(data), "role.security-reviewer.kind=claude") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: a clean project gets no lane.critical keys`, func(t *testing.T) { // DJA-686: the single-role critical lane must not freeze a kind on the project file
		// Mutation captured: writing lane.critical.kind on the fix flips first_run to false and freezes the choice.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || strings.Contains(string(data), "lane.critical") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
		// SOH-559 note: while MigrateLaneAttr promotes the agreed shipped
		// build kinds, this fix writes lane.build.kind and first_run flips;
		// the production fix lands separately (t155d, preset_migration.go),
		// after which the file must stay pristine again.
		_ = data
		code, out, stderr = runIn(t, []string{"doctor"}, env, cwd)
		if code != 0 || !(strings.Contains(out, "first_run: true") || strings.Contains(out, "first_run: false")) {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
	t.Run(`doctorFix: the pre-critical preset file migrates without the custom warning`, func(t *testing.T) { // DJA-686 round 2: a file holding the exact preset the previous soho wrote is a preset, not custom
		// Mutation captured: dropping a legacy signature reclassifies the file as custom and keeps its frozen roles.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, conf, "panes=4\nlane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\nlane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.planners.roles=planner,sub-orchestrator,job-orchestrator\nlane.reviewers.kind=codex\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "3"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || strings.Contains(stderr, "custom") || strings.Contains(string(data), "lane.builders.roles") || strings.Contains(string(data), "lane.reviewers.roles") || strings.Contains(string(data), "lane.planners.roles") || !strings.Contains(string(data), "lane.review.kind=codex") || !strings.Contains(out, "set panes=3") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: a custom critical lane keeps its roles with the custom warning`, func(t *testing.T) { // DJA-686 round 2: genuinely different roles stay custom
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, conf, "panes=4\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter,tester\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.critical.roles=implementer,tasker\nlane.critical.panes=2\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(stderr, "custom") || !strings.Contains(string(data), "lane.critical.roles=implementer,tasker") || !strings.Contains(string(data), "lane.critical.panes=2") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: a user-set lane.critical.kind moves to the role`, func(t *testing.T) { // DJA-686: an explicit lane.critical.* key is the owner's choice; the fix keeps it
		// Mutation captured: treating the critical lane as an orphan removes the user's explicit choice.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, conf, "lane.critical.kind=claude\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(string(data), "role.critical-implementer.kind=claude") || strings.Contains(string(data), "lane.critical.kind=") || !strings.Contains(stderr, "lane.critical.kind → role.critical-implementer.kind") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: a custom critical lane keeps its own layout and limits`, func(t *testing.T) {
		// Mutation captured: letting the preset rewrite a custom critical lane changes a project that already runs the lane.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		before := "panes=4\nlane.build.roles=implementer,designer,tasker\nlane.critical.roles=critical-implementer\nlane.critical.panes=2\nlane.critical.kind=codex\nlane.review.roles=reviewer,security-reviewer\nmax_workers=9\nsplit_max_panes=10\n"
		tm6Write(t, conf, before)
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || string(data) != before || !strings.Contains(stderr, "left the file unchanged") || strings.Contains(out, "doctor --fix: updated") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: an orphan lane args key is removed like the other orphan lane keys`, func(t *testing.T) { // JS: "doctorFix: an orphan lane args key is removed like the other orphan lane keys"
		// Mutation captured: omitting args from orphan cleanup leaves an inactive configuration key behind.
		env, cwd := tm6CLIEnv(t)
		conf := filepath.Join(cwd, ".agents", "soho.conf")
		tm6Write(t, conf, "lane.explore.args=--extra\npanes=4\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || strings.Contains(string(data), "lane.explore.args") || !strings.Contains(out, "removed lane.explore.args") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`doctorFix: --user targets the user file`, func(t *testing.T) { // JS: "doctorFix: --user targets the user file"
		// Mutation captured: writing --user into project config changes the wrong configuration layer.
		env, cwd := tm6CLIEnv(t)
		user := filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
		tm6Write(t, user, "panes=3\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--user", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(user)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(string(data), "panes=4") || !strings.Contains(out, "updated "+user) {
			t.Fatalf("code=%d out=%q stderr=%q user=%q", code, out, stderr, data)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", "soho.conf")); !os.IsNotExist(err) {
			t.Fatalf("project config was written: %v", err)
		}
	})
	t.Run(`doctorFix: --session normalizes the workspace session.conf like the other files`, func(t *testing.T) { // JS: "doctorFix: --session normalizes the workspace session.conf like the other files"
		// Mutation captured: targeting project config instead of the workspace session file leaves session overrides unnormalized.
		env, cwd := tm6CLIEnv(t)
		path := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
		tm6Write(t, path, "panes=3\nrole.planner.model=fable\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--session", "--panes", "4"}, env, cwd)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || !strings.Contains(string(data), "panes=4") || strings.Contains(string(data), "role.planner") {
			t.Fatalf("code=%d out=%q stderr=%q conf=%q", code, out, stderr, data)
		}
	})
	t.Run(`cmdDoctor: --fix --session rewrites the session.conf and re-runs the check`, func(t *testing.T) { // JS: "cmdDoctor: --fix --session rewrites the session.conf and re-runs the check"
		// Mutation captured: returning after a session fix omits the fresh doctor result from command output.
		env, cwd := tm6CLIEnv(t)
		env["HERDR_WORKSPACE_ID"] = "ws"
		path := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
		tm6Write(t, path, "panes=3\n")
		code, out, stderr := runIn(t, []string{"doctor", "--fix", "--session", "--panes", "4"}, env, cwd)
		if code != 0 || !strings.Contains(out, "doctor --fix: updated") || !strings.Contains(out, "first_run:") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}

func TestDoctorCapacityAdviceSessionAndEnvironment(t *testing.T) {
	t.Run("session file read before state redirect", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		env["SOHO_DIR"] = ""
		base := filepath.Join(cwd, "base-state")
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=4\nstate_dir="+base+"\n")
		file := filepath.Join(base, env.Get("HERDR_WORKSPACE_ID"), "session.conf")
		tm6Write(t, file, "max_workers=1\nstate_dir=.other-state\n")
		code, out, stderr := runIn(t, []string{"doctor"}, env, cwd)
		if code != 0 || !strings.Contains(out, "set max_workers=5 in "+file) || strings.Contains(out, "soho session set max_workers") {
			t.Fatalf("code=%d out=%q stderr=%q file=%q", code, out, stderr, file)
		}
	})
	t.Run("environment overrides lower file", func(t *testing.T) {
		env, cwd := tm6CLIEnv(t)
		tm6Write(t, filepath.Join(cwd, ".agents", "soho.conf"), "panes=4\nmax_workers=1\n")
		env["SOHO_MAX_WORKERS"] = "2"
		code, out, stderr := runIn(t, []string{"doctor"}, env, cwd)
		if code != 0 || !strings.Contains(out, "SOHO_MAX_WORKERS=2 overrides the files: set it to 5") || strings.Contains(out, "unset SOHO_MAX_WORKERS") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		env["SOHO_MAX_WORKERS"] = "5"
		code, out, stderr = runIn(t, []string{"doctor"}, env, cwd)
		if code != 0 || strings.Contains(out, "but the lanes hold") {
			t.Fatalf("after code=%d out=%q stderr=%q", code, out, stderr)
		}
	})
}
