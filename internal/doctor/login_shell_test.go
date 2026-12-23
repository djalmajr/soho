package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

const loginShellDoctorLanes = "lanes=on\nlane.build.roles=implementer,scouter\nlane.review.roles=reviewer\nlane.review.kind=pi\n"

func loginShellDoctorLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "login_shell") {
			lines = append(lines, line)
		}
	}
	return lines
}

// loginShellDoctor runs the doctor over files in the user and project layers
// with the shipped roles.
func loginShellDoctor(t *testing.T, user, project string, extra platform.Env) (string, workerEnvFixture) {
	t.Helper()
	roles := t.TempDir()
	for _, role := range []string{"implementer", "scouter", "reviewer", "documenter"} {
		if err := os.WriteFile(filepath.Join(roles, role+".md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{"SOHO_TRANSPORT": "hc", "SOHO_ROLES": roles}
	for key, value := range extra {
		env[key] = value
	}
	return workerEnvDoctor(t, user, project, "", env)
}

// [E6] One line per kind names the roles, both sides with layer and file, and
// the fix.
func TestDoctorLoginShellConflictBetweenLayers(t *testing.T) {
	out, f := loginShellDoctor(t, "lane.build.kind=opencode\n", loginShellDoctorLanes+"login_shell=on\n", nil)
	lines := loginShellDoctorLines(out)
	user := "~/" + strings.TrimPrefix(filepath.ToSlash(f.userFile), filepath.ToSlash(f.env["HOME"])+"/")
	want := "config: login_shell=on (project, " + f.projectFile + ") does not apply to opencode workers (implementer, scouter from lane.build.kind (user, " + user +
		")); they start without the login shell and each spawn warns. Set login_shell.opencode=off"
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "warn") || !strings.HasSuffix(lines[0], want) {
		t.Fatalf("lines=%q\nwant one %q", lines, want)
	}
}

func TestDoctorLoginShellVariants(t *testing.T) {
	for _, tc := range []struct {
		name, user, project string
		env                 platform.Env
		want                []string // empty: silent
	}{
		{name: "scoped off", user: "lane.build.kind=opencode\n", project: loginShellDoctorLanes + "login_shell=on\nlogin_shell.opencode=off\n"},
		{name: "general off", user: "lane.build.kind=opencode\n", project: loginShellDoctorLanes + "login_shell=off\n"},
		{name: "no opencode role", user: "lane.build.kind=codex\n", project: loginShellDoctorLanes + "login_shell=on\n"},
		{name: "legacy transport", user: "lane.build.kind=opencode\n", project: loginShellDoctorLanes + "login_shell=on\n", env: platform.Env{"SOHO_TRANSPORT": "herdr"}},
		// With lanes on, a role outside every lane cannot be spawned.
		{name: "role outside the lanes", project: loginShellDoctorLanes + "login_shell=on\nrole.documenter.kind=opencode\n"},
		{name: "scoped on", project: loginShellDoctorLanes + "login_shell.opencode=on\nrole.reviewer.kind=opencode\n",
			want: []string{"login_shell.opencode=on (project, ", "(reviewer from role.reviewer.kind (project, ", "the spawn refuses them with exit 2", "Set login_shell.opencode=off"}},
		{name: "two origins", user: "lane.build.kind=opencode\n", project: loginShellDoctorLanes + "login_shell=on\nrole.reviewer.kind=opencode\n",
			want: []string{"implementer, scouter from lane.build.kind (user, ", "; reviewer from role.reviewer.kind (project, "}},
		{name: "lanes off", project: "lanes=off\nlogin_shell=on\nrole.documenter.kind=opencode\n",
			want: []string{"(documenter from role.documenter.kind (project, "}},
		{name: "environment", project: loginShellDoctorLanes, env: platform.Env{"SOHO_LOGIN_SHELL": "on", "SOHO_LANE_BUILD_KIND": "opencode"},
			want: []string{"login_shell=on (env, SOHO_LOGIN_SHELL)", "from lane.build.kind (env, SOHO_LANE_BUILD_KIND)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := loginShellDoctor(t, tc.user, tc.project, tc.env)
			lines := loginShellDoctorLines(out)
			if len(tc.want) == 0 {
				if len(lines) != 0 {
					t.Fatalf("want no login_shell line, got %q", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("want one login_shell line, got %q", lines)
			}
			for _, want := range tc.want {
				if !strings.Contains(lines[0], want) {
					t.Errorf("missing %q in %q", want, lines[0])
				}
			}
		})
	}
}

// [E7] The bare printenv check of pi keys follows login_shell.pi.
func TestDoctorPiPrintenvFollowsLoginShellPi(t *testing.T) {
	for _, tc := range []struct {
		general, pi string
		warn        bool
	}{{"off", "on", false}, {"on", "off", true}} {
		t.Run("general "+tc.general+", pi "+tc.pi, func(t *testing.T) {
			env, root := tm6DoctorEnv(t)
			env["SOHO_TRANSPORT"], env["SOHO_LOGIN_SHELL"], env["SOHO_LOGIN_SHELL_PI"] = "hc", tc.general, tc.pi
			file := filepath.Join(env.Get("HOME"), ".pi", "agent", "models.json")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(`{"providers":{"vendor":{"apiKey":"!printenv OPENCODE_API_KEY","models":[{"id":"model"}]}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			out := tm6DoctorOutput(t, tm6DoctorConfig(nil, "defaults"), env, root)
			if got := strings.Contains(out, "pi provider 'vendor'"); got != tc.warn {
				t.Fatalf("pi key warning=%t, want %t: %s", got, tc.warn, out)
			}
			if tc.warn && !strings.Contains(out, "Set login_shell.pi=on") {
				t.Errorf("the remedy does not name login_shell.pi: %s", out)
			}
		})
	}
}
