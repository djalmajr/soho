package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh780Fixture holds the resolved fixture paths of one doctor run over
// fixture configuration files.
type soh780Fixture struct {
	env         platform.Env
	project     string
	userFile    string
	projectFile string
}

// soh780Doctor runs the real configuration loader over the fixture files on
// disk (user, project and defaults layers) and returns the doctor output.
// Empty file bodies leave the file absent. Every fixture stays under
// t.TempDir(): no real state dir, Herdr or repository is read or written.
func soh780Doctor(t *testing.T, user, project, defaults string) (string, soh780Fixture) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projectDir := filepath.Join(root, "project")
	skill := filepath.Join(root, "skill")
	env := platform.Env{
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"PATH": filepath.Join(root, "bin"), "SOHO_DIR": filepath.Join(root, "state"), "SOHO_SKILL_DIR": skill,
	}
	write := func(file, body string) {
		t.Helper()
		if body == "" {
			return
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(skill, "config.defaults"), defaults)
	f := soh780Fixture{
		env:         env,
		project:     projectDir,
		userFile:    core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{}),
		projectFile: filepath.Join(projectDir, ".agents", "soho.conf"),
	}
	write(f.userFile, user)
	write(f.projectFile, project)
	ctx := core.LoadConfig(env, projectDir)
	var out strings.Builder
	DoctorCheck(&ctx, env, projectDir, &out)
	return out.String(), f
}

// soh780CountLines counts the occurrences of one line in the output.
func soh780CountLines(out, line string) int {
	return strings.Count(out, line+"\n")
}

// TestSoh780WarnsWhenProjectHidesUserValues proves E1: every settled family
// key warns with the project and the user value when both layers set it; a
// key outside the families, a project key without a user value and a value
// hidden only from the defaults layer stay silent.
func TestSoh780WarnsWhenProjectHidesUserValues(t *testing.T) {
	for _, tc := range []struct {
		name, user, project, defaults, want string
	}{
		{
			name: "lanes family", user: "lanes=on\n", project: "lanes=off\n",
			want: "sets lanes=off, hiding the user value on (~/.config/soho/config)",
		},
		{
			name: "lane key family", user: "lane.build.kind=pi\n", project: "lane.build.kind=codex\n",
			want: "sets lane.build.kind=codex, hiding the user value pi (~/.config/soho/config)",
		},
		{
			name: "lane key family underscore spelling", user: "lane.build.kind=pi\n", project: "lane_build_kind=codex\n",
			want: "sets lane_build_kind=codex, hiding the user value pi (~/.config/soho/config)",
		},
		{
			name: "lane roles key family", user: "lane.build.roles=implementer\n", project: "lane.build.roles=reviewer\n",
			want: "sets lane.build.roles=reviewer, hiding the user value implementer (~/.config/soho/config)",
		},
		{
			name: "role model family", user: "role.implementer.model=gpt-5.2\n", project: "role.implementer.model=claude-x\n",
			want: "sets role.implementer.model=claude-x, hiding the user value gpt-5.2 (~/.config/soho/config)",
		},
		{
			name: "role kind family", user: "role.reviewer.kind=pi\n", project: "role.reviewer.kind=codex\n",
			want: "sets role.reviewer.kind=codex, hiding the user value pi (~/.config/soho/config)",
		},
		{
			name: "role effort family", user: "role.reviewer.effort=high\n", project: "role.reviewer.effort=low\n",
			want: "sets role.reviewer.effort=low, hiding the user value high (~/.config/soho/config)",
		},
		{
			name: "effort family", user: "effort.claude=high\n", project: "effort.claude=low\n",
			want: "sets effort.claude=low, hiding the user value high (~/.config/soho/config)",
		},
		{
			name: "panes family", user: "panes=4\n", project: "panes=2\n",
			want: "sets panes=2, hiding the user value 4 (~/.config/soho/config)",
		},
		{
			name: "key outside the families stays silent", user: "max_workers=3\n", project: "max_workers=5\n",
			want: "",
		},
		{
			name: "role approvals is outside the families", user: "role.reviewer.approvals=ask\n", project: "role.reviewer.approvals=full\n",
			want: "",
		},
		{
			name: "model keys are outside the families", user: "model.foo.bar=1\n", project: "model.foo.bar=2\n",
			want: "",
		},
		{
			name: "args keys are outside the families", user: "args.foo=1\n", project: "args.foo=2\n",
			want: "",
		},
		{
			name: "project key without a user value stays silent", user: "lanes=on\n", project: "panes=2\n",
			want: "",
		},
		{
			name: "defaults never count as hidden", defaults: "role.implementer.model=gpt-5.2\n", project: "role.implementer.model=claude-x\n",
			want: "",
		},
		{
			name: "empty project value hides nothing", user: "lanes=on\n", project: "lanes=\n",
			want: "",
		},
		{
			name: "empty user value is not hidden", user: "panes=\n", project: "panes=2\n",
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, f := soh780Doctor(t, tc.user, tc.project, tc.defaults)
			if tc.want == "" {
				if strings.Contains(out, "hiding the user value") || strings.Contains(out, "hiding the user's lanes") {
					t.Fatalf("unexpected hiding warning:\n%s", out)
				}
				return
			}
			line := fmt.Sprintf("warn   project config %s %s", f.projectFile, tc.want)
			if got := soh780CountLines(out, line); got != 1 {
				t.Fatalf("want exactly one %q line; got %d in:\n%s", line, got, out)
			}
		})
	}
}

// TestSoh780WarnsInProjectFileOrder proves the per-key lines follow the
// project file's own order, one line per key.
func TestSoh780WarnsInProjectFileOrder(t *testing.T) {
	out, f := soh780Doctor(t, "lanes=on\npanes=4\n", "panes=2\nlanes=off\n", "")
	panes := fmt.Sprintf("warn   project config %s sets panes=2, hiding the user value 4 (~/.config/soho/config)", f.projectFile)
	lanes := fmt.Sprintf("warn   project config %s sets lanes=off, hiding the user value on (~/.config/soho/config)", f.projectFile)
	if soh780CountLines(out, panes) != 1 || soh780CountLines(out, lanes) != 1 {
		t.Fatalf("missing a hiding warning line:\n%s", out)
	}
	if strings.Index(out, panes) > strings.Index(out, lanes) {
		t.Fatalf("warnings are not in the project file order:\n%s", out)
	}
}

// TestSoh780LanesOffHidesUserLanes proves E2: project lanes=off over the
// user's lane definitions warns even when the user layer has no lanes key,
// and the case with a user lanes key keeps one standard line instead of two.
func TestSoh780LanesOffHidesUserLanes(t *testing.T) {
	t.Run("user lane kinds without a lanes key", func(t *testing.T) {
		out, f := soh780Doctor(t, "lane.build.kind=pi\nlane.review.kind=codex\n", "lanes=off\n", "")
		want := fmt.Sprintf("warn   project config %s sets lanes=off, hiding the user's lanes (lane.build.kind=pi, lane.review.kind=codex in ~/.config/soho/config)", f.projectFile)
		if got := soh780CountLines(out, want); got != 1 {
			t.Fatalf("want exactly one %q line; got %d in:\n%s", want, got, out)
		}
	})
	t.Run("underscore spelling keeps its own spelling", func(t *testing.T) {
		out, f := soh780Doctor(t, "lane_build_kind=pi\n", "lanes=off\n", "")
		want := fmt.Sprintf("warn   project config %s sets lanes=off, hiding the user's lanes (lane_build_kind=pi in ~/.config/soho/config)", f.projectFile)
		if got := soh780CountLines(out, want); got != 1 {
			t.Fatalf("want exactly one %q line; got %d in:\n%s", want, got, out)
		}
	})
	t.Run("a user lanes key warns once through the family line", func(t *testing.T) {
		out, f := soh780Doctor(t, "lanes=on\nlane.build.kind=pi\n", "lanes=off\n", "")
		std := fmt.Sprintf("warn   project config %s sets lanes=off, hiding the user value on (~/.config/soho/config)", f.projectFile)
		if got := soh780CountLines(out, std); got != 1 {
			t.Fatalf("want exactly one %q line; got %d in:\n%s", std, got, out)
		}
		if strings.Contains(out, "hiding the user's lanes") {
			t.Fatalf("the lanes=off line doubled up with the family line:\n%s", out)
		}
	})
	t.Run("no user lanes stays silent", func(t *testing.T) {
		out, _ := soh780Doctor(t, "max_workers=3\n", "lanes=off\n", "")
		if strings.Contains(out, "hiding the user's lanes") || strings.Contains(out, "hiding the user value") {
			t.Fatalf("unexpected hiding warning:\n%s", out)
		}
	})
}

// TestSoh780QuietKey proves E3: config_override_warnings=off in the user
// layer silences the hiding lines only; set in the project layer it has no
// effect and the doctor says so once; an invalid user value does not
// silence.
func TestSoh780QuietKey(t *testing.T) {
	t.Run("user off silences the hiding lines", func(t *testing.T) {
		out, _ := soh780Doctor(t, "config_override_warnings=off\nrole.reviewer.kind=pi\n", "role.reviewer.kind=codex\n", "")
		if strings.Contains(out, "hiding the user value") || strings.Contains(out, "hiding the user's lanes") {
			t.Fatalf("the quiet key did not silence the hiding lines:\n%s", out)
		}
		if strings.Contains(out, "the key is user-only") {
			t.Fatalf("a project-layer note appeared without a project setting:\n%s", out)
		}
	})
	t.Run("project off does not silence and gets one note", func(t *testing.T) {
		out, f := soh780Doctor(t, "role.reviewer.kind=pi\n", "role.reviewer.kind=codex\nconfig_override_warnings=off\n", "")
		hiding := fmt.Sprintf("warn   project config %s sets role.reviewer.kind=codex, hiding the user value pi (~/.config/soho/config)", f.projectFile)
		if got := soh780CountLines(out, hiding); got != 1 {
			t.Fatalf("the project setting silenced the hiding line; want exactly one %q; got %d in:\n%s", hiding, got, out)
		}
		note := fmt.Sprintf("warn   project config %s sets config_override_warnings=off; the key is user-only and has no effect", f.projectFile)
		if got := soh780CountLines(out, note); got != 1 {
			t.Fatalf("want exactly one %q line; got %d in:\n%s", note, got, out)
		}
	})
	t.Run("the user value wins over the project setting", func(t *testing.T) {
		out, f := soh780Doctor(t, "config_override_warnings=off\nrole.reviewer.kind=pi\n", "config_override_warnings=on\nrole.reviewer.kind=codex\n", "")
		if strings.Contains(out, "hiding the user value") {
			t.Fatalf("the project setting overrode the user quiet key:\n%s", out)
		}
		note := fmt.Sprintf("warn   project config %s sets config_override_warnings=on; the key is user-only and has no effect", f.projectFile)
		if got := soh780CountLines(out, note); got != 1 {
			t.Fatalf("want exactly one %q line; got %d in:\n%s", note, got, out)
		}
	})
	t.Run("an invalid user value does not silence", func(t *testing.T) {
		out, f := soh780Doctor(t, "config_override_warnings=maybe\nrole.reviewer.kind=pi\n", "role.reviewer.kind=codex\n", "")
		hiding := fmt.Sprintf("warn   project config %s sets role.reviewer.kind=codex, hiding the user value pi (~/.config/soho/config)", f.projectFile)
		if got := soh780CountLines(out, hiding); got != 1 {
			t.Fatalf("an invalid quiet value silenced the hiding line; want exactly one %q; got %d in:\n%s", hiding, got, out)
		}
	})
}

// TestSoh780QuietKeyRegistration proves the new key is known and validated
// like the other on/off keys, and stays out of the frozen scalar listing.
func TestSoh780QuietKeyRegistration(t *testing.T) {
	if !core.ConfigKeyOk("config_override_warnings") {
		t.Fatal("ConfigKeyOk(config_override_warnings) = false; want true")
	}
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{"on", true},
		{"off", true},
		{"maybe", false},
		{"ON", false},
		{"", false},
	} {
		if got := core.ConfigValueOk("config_override_warnings", tc.value, platform.Env{}, ""); got != tc.ok {
			t.Fatalf("ConfigValueOk(config_override_warnings, %q) = %v; want %v", tc.value, got, tc.ok)
		}
	}
	for _, key := range core.ConfigScalarKeys {
		if key == "config_override_warnings" {
			t.Fatal("config_override_warnings joined the frozen scalar listing")
		}
	}
}
