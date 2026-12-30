package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	skillassets "github.com/djalmajr/soho/skills"
)

// updateFixture is one release list plus the artifacts of every tag, so a
// check and a real install run against the same server. Every request is
// counted: the tests pin the requests each invocation may make, and the
// release downloads none when nothing is installed.
type updateFixture struct {
	srv     *httptest.Server
	apiReqs int32
	dlReqs  int32
	payload map[string][]byte
}

// updateFixtureServer serves the releases API at /api and one verified
// release per tag at /releases/download/<tag>/.
func updateFixtureServer(t *testing.T, tags ...string) *updateFixture {
	t.Helper()
	f := &updateFixture{payload: make(map[string][]byte, len(tags))}
	name := "soho_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&f.apiReqs, 1)
		items := make([]string, 0, len(tags))
		for _, tag := range tags {
			published := "2026-11-20T10:00:00Z"
			if strings.Contains(tag, "-rc.") {
				published = "2026-11-20T10:00:00Z"
			}
			items = append(items, fmt.Sprintf(`{"tag_name":%q,"draft":false,"prerelease":%t,"published_at":%q}`, tag, strings.Contains(tag, "-"), published))
		}
		_, _ = fmt.Fprintf(w, "[%s]", strings.Join(items, ","))
	})
	for _, tag := range tags {
		payload := []byte("soho fixture binary " + tag + "\n")
		f.payload[tag] = payload
		sum := sha256.Sum256(payload)
		sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
		mux.HandleFunc("/releases/download/"+tag+"/"+name, func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&f.dlReqs, 1)
			_, _ = w.Write(payload)
		})
		mux.HandleFunc("/releases/download/"+tag+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&f.dlReqs, 1)
			_, _ = w.Write([]byte(sums))
		})
	}
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *updateFixture) env(t *testing.T, home string) platform.Env {
	t.Helper()
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = f.srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = f.srv.URL + "/releases"
	return env
}

func (f *updateFixture) downloads() int { return int(atomic.LoadInt32(&f.dlReqs)) }
func (f *updateFixture) apiChecks() int { return int(atomic.LoadInt32(&f.apiReqs)) }

// setBuildVersion pins the running binary's version for one test.
func setBuildVersion(t *testing.T, v string) {
	t.Helper()
	old := version
	version = v
	t.Cleanup(func() { version = old })
}

// setSelfExecutable points update's "running binary" at a fixture path.
func setSelfExecutable(t *testing.T, path string) {
	t.Helper()
	old := selfExecutable
	selfExecutable = func() (string, error) { return path, nil }
	t.Cleanup(func() { selfExecutable = old })
}

// runUpdateCLI invokes the production entry with argv (leading "update").
func runUpdateCLI(t *testing.T, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	return runCommandCLI(t, env, "update", argv...)
}

// runCommandCLI runs one command through Run from a fresh cwd, capturing the
// output the command prints.
func runCommandCLI(t *testing.T, env platform.Env, command string, argv ...string) (int, string, string) {
	t.Helper()
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCwd) })
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := Run(append([]string{command}, argv...), env)
	return code, out.String(), errOut.String()
}

// closedUpdatePortURL is an address nothing listens on.
func closedUpdatePortURL(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr + "/api"
}

func TestUpdateCheckText(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.0", "v0.3.1-rc.18", "v0.3.1-rc.19")
	env := f.env(t, t.TempDir())

	t.Run("an rc build is told the newest rc", func(t *testing.T) {
		setBuildVersion(t, "v0.3.1-rc.18")
		code, out, errOut := runUpdateCLI(t, env, "--check")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		want := "soho v0.3.1-rc.18 · newest rc: v0.3.1-rc.19 (2026-11-20) · run: soho update\n"
		if out != want {
			t.Fatalf("stdout=%q\nwant%q", out, want)
		}
		if f.downloads() != 0 {
			t.Fatalf("--check downloaded %d artifacts; it installs nothing", f.downloads())
		}
	})

	t.Run("a stable build ignores the pre-release", func(t *testing.T) {
		setBuildVersion(t, "v0.3.0")
		code, out, _ := runUpdateCLI(t, env, "--check")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		want := "soho v0.3.0 · up to date (stable)\n"
		if out != want {
			t.Fatalf("stdout=%q\nwant%q", out, want)
		}
	})

	t.Run("the newest of the channel is up to date", func(t *testing.T) {
		setBuildVersion(t, "v0.3.1-rc.19")
		code, out, _ := runUpdateCLI(t, env, "--check")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		want := "soho v0.3.1-rc.19 · up to date (rc)\n"
		if out != want {
			t.Fatalf("stdout=%q\nwant%q", out, want)
		}
	})

	t.Run("--channel stable overrides an rc build", func(t *testing.T) {
		setBuildVersion(t, "v0.3.1-rc.18")
		code, out, _ := runUpdateCLI(t, env, "--check", "--channel", "stable")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		want := "soho v0.3.1-rc.18 · up to date (stable)\n"
		if out != want {
			t.Fatalf("stdout=%q\nwant%q", out, want)
		}
	})
}

func TestUpdateCheckJSON(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.1-rc.18", "v0.3.1-rc.19")
	env := f.env(t, t.TempDir())
	setBuildVersion(t, "v0.3.1-rc.18")

	code, out, errOut := runUpdateCLI(t, env, "--check", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	want := `{"schema":1,"current":"v0.3.1-rc.18","channel":"rc","newest":"v0.3.1-rc.19","published":"2026-11-20","update_available":true,"checked":true,"error":null}` + "\n"
	if out != want {
		t.Fatalf("stdout=%q\nwant%q", out, want)
	}

	// Up to date: the same document with update_available false.
	setBuildVersion(t, "v0.3.1-rc.19")
	code, out, _ = runUpdateCLI(t, env, "--check", "--json")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	want = `{"schema":1,"current":"v0.3.1-rc.19","channel":"rc","newest":"v0.3.1-rc.19","published":"2026-11-20","update_available":false,"checked":true,"error":null}` + "\n"
	if out != want {
		t.Fatalf("stdout=%q\nwant%q", out, want)
	}
}

func TestUpdateCheckNetworkFailureIsNotChecked(t *testing.T) {
	// The releases API answers 500: the check is "could not check", exit 1,
	// and never "up to date".
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	env := installTestEnv(t, t.TempDir())
	env["SOHO_RELEASES_API"] = srv.URL
	setBuildVersion(t, "v0.3.1-rc.18")

	code, out, errOut := runUpdateCLI(t, env, "--check")
	if code != 1 {
		t.Fatalf("code=%d, want 1; stderr=%q", code, errOut)
	}
	want := "soho v0.3.1-rc.18 · could not check for updates: update: the releases API answered 500 Internal Server Error\n"
	if out != want {
		t.Fatalf("stdout=%q\nwant%q", out, want)
	}
	if strings.Contains(out, "up to date") {
		t.Fatalf("a failed check reported up to date: %q", out)
	}

	code, out, _ = runUpdateCLI(t, env, "--check", "--json")
	if code != 1 {
		t.Fatalf("json code=%d, want 1", code)
	}
	for _, want := range []string{
		`"current":"v0.3.1-rc.18"`, `"channel":"rc"`, `"newest":null`, `"published":null`,
		`"update_available":false`, `"checked":false`, `"error":"update: the releases API answered 500 Internal Server Error"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("JSON %q misses %q", out, want)
		}
	}
}

func TestUpdateInstallsTheChannelNewest(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.0", "v0.3.1-rc.18", "v0.3.1-rc.19")
	dir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1-rc.18")

	// A home skill that differs from the embedded one: the advice line names
	// the installed tag and is printed only (PATH holds no npx).
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := f.env(t, home)

	code, out, errOut := runUpdateCLI(t, env)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	got, err := os.ReadFile(running)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(f.payload["v0.3.1-rc.19"]) {
		t.Fatalf("installed bytes = %q, want the v0.3.1-rc.19 artifact", got)
	}
	if f.downloads() != 2 {
		t.Fatalf("downloads = %d, want exactly the artifact and SHA256SUMS", f.downloads())
	}
	sum := sha256.Sum256(f.payload["v0.3.1-rc.19"])
	for _, line := range []string{
		"installed " + running,
		"sha256 " + hex.EncodeToString(sum[:]),
		"release " + f.srv.URL + "/releases/download/v0.3.1-rc.19",
		"next: run 'soho setup --local' in each project to refresh the instruction block",
		`update the home skill to this release: npx -y skills add "djalmajr/soho#v0.3.1-rc.19" --global --skill soho -y`,
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("stdout misses %q:\n%s", line, out)
		}
	}
}

// TestUpdateSkillAdviceFollowsTheHomeSkillPresence is the round-2 F4 rule: the
// advice no longer compares with the still-running process's embedded skill,
// so an existing home skill is always told to move to the installed tag, and a
// missing one says nothing.
func TestUpdateSkillAdviceFollowsTheHomeSkillPresence(t *testing.T) {
	const want = `update the home skill to this release: npx -y skills add "djalmajr/soho#v0.3.1-rc.19" --global --skill soho -y`
	t.Run("an existing home skill is told to update, even when it matches the running bundle", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.3.1-rc.19")
		setBuildVersion(t, "v0.3.1-rc.18")
		setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
		home := t.TempDir()
		parent := filepath.Join(home, ".agents", "skills")
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		bundled, err := skillassets.Materialize(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		skillDir := filepath.Join(parent, "soho")
		if err := os.Symlink(bundled, skillDir); err != nil {
			t.Fatal(err)
		}
		if same, err := skillassets.MatchesEmbedded(skillDir); err != nil || !same {
			t.Fatalf("invalid fixture: the home skill matches the running bundle (%t, %v)", same, err)
		}
		code, out, errOut := runUpdateCLI(t, f.env(t, home))
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("stdout misses %q:\n%s", want, out)
		}
	})
	t.Run("no home skill prints nothing about it", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.3.1-rc.19")
		setBuildVersion(t, "v0.3.1-rc.18")
		setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
		code, out, errOut := runUpdateCLI(t, f.env(t, t.TempDir()))
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if strings.Contains(out, "skills add") {
			t.Fatalf("the advice line printed without a home skill:\n%s", out)
		}
	})
}

func TestUpdateAlreadyUpToDateInstallsNothing(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.1-rc.18")
	running := filepath.Join(t.TempDir(), installBinaryName())
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1-rc.18")
	env := f.env(t, t.TempDir())

	code, out, errOut := runUpdateCLI(t, env)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	want := "soho v0.3.1-rc.18 · already up to date (rc)\n"
	if out != want {
		t.Fatalf("stdout=%q\nwant%q", out, want)
	}
	if f.downloads() != 0 {
		t.Fatalf("downloads = %d, want 0 when already up to date", f.downloads())
	}
	if _, err := os.Lstat(running); !os.IsNotExist(err) {
		t.Fatalf("the destination changed when already up to date: %v", err)
	}
}

func TestUpdateRefusesADowngrade(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.0")
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	env := f.env(t, t.TempDir())

	code, _, errOut := runUpdateCLI(t, env)
	if code != 2 {
		t.Fatalf("code=%d, want 2 (the downgrade refusal)", code)
	}
	if !strings.Contains(errOut, "the newest stable release v0.3.0 is lower than the running v0.3.1") ||
		!strings.Contains(errOut, "soho update --version v0.3.0") {
		t.Fatalf("stderr=%q does not explain the refusal and the way out", errOut)
	}
	if f.downloads() != 0 {
		t.Fatalf("downloads = %d, want 0 before the refusal", f.downloads())
	}
	if _, err := os.Lstat(running); !os.IsNotExist(err) {
		t.Fatalf("the refused update wrote the destination: %v", err)
	}
}

func TestUpdateExplicitVersionInstallsIt(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.0")
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	env := f.env(t, t.TempDir())

	code, out, errOut := runUpdateCLI(t, env, "--version", "v0.3.0")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	got, err := os.ReadFile(running)
	if err != nil || string(got) != string(f.payload["v0.3.0"]) {
		t.Fatalf("installed bytes = %q, err=%v; want the v0.3.0 artifact", got, err)
	}
	if f.apiChecks() != 0 {
		t.Fatalf("--version read the releases API %d times; it names the release", f.apiChecks())
	}
	if !strings.Contains(out, "release "+f.srv.URL+"/releases/download/v0.3.0") {
		t.Fatalf("stdout=%q does not name the installed release", out)
	}
}

func TestUpdateRejectsBadInvocationBeforeTheNetwork(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		want string
	}{
		{"--check with --version", []string{"--check", "--version", "v0.3.0"}, "--check installs nothing"},
		{"--json without --check", []string{"--json"}, "--json applies to --check"},
		{"--channel with --version", []string{"--version", "v0.3.0", "--channel", "stable"}, "--version names the release"},
		{"an unknown channel", []string{"--check", "--channel", "beta"}, "unknown channel"},
		{"an invalid --version tag", []string{"--version", "not-a-tag"}, "must begin with v"},
		{"a positional argument", []string{"extra"}, "unexpected arguments"},
		{"an unknown flag", []string{"--bogus"}, "flag provided but not defined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := updateFixtureServer(t, "v0.3.0")
			env := f.env(t, t.TempDir())
			setBuildVersion(t, "v0.3.1-rc.18")
			setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
			code, _, errOut := runUpdateCLI(t, env, tc.argv...)
			if code != 2 {
				t.Fatalf("code=%d, want 2; stderr=%q", code, errOut)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Fatalf("stderr=%q misses %q", errOut, tc.want)
			}
			if f.apiChecks() != 0 || f.downloads() != 0 {
				t.Fatalf("requests = %d api, %d downloads; want none before the refusal", f.apiChecks(), f.downloads())
			}
		})
	}
}

func TestUpdateNowriteAdmitsOnlyTheCheck(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.1-rc.19")
	setBuildVersion(t, "v0.3.1-rc.18")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))

	t.Run("update --check runs read-only", func(t *testing.T) {
		env := f.env(t, t.TempDir())
		env["SOHO_NOWRITE"] = "1"
		code, out, errOut := runUpdateCLI(t, env, "--check")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "newest rc: v0.3.1-rc.19") {
			t.Fatalf("stdout=%q", out)
		}
	})
	t.Run("update --check --json --channel rc runs read-only", func(t *testing.T) {
		env := f.env(t, t.TempDir())
		env["SOHO_NOWRITE"] = "1"
		code, out, _ := runUpdateCLI(t, env, "--check", "--json", "--channel", "rc")
		if code != 0 || !strings.Contains(out, `"checked":true`) {
			t.Fatalf("code=%d stdout=%q", code, out)
		}
	})
	t.Run("update installs nothing under NOWRITE", func(t *testing.T) {
		env := f.env(t, t.TempDir())
		env["SOHO_NOWRITE"] = "1"
		before := f.apiChecks()
		code, _, errOut := runUpdateCLI(t, env)
		if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE") {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if f.apiChecks() != before {
			t.Fatalf("the refused update reached the network")
		}
	})
}

func TestUpdateRunsUnderTransportHc(t *testing.T) {
	// update is in the hc allowlist: it touches no transport.
	if !hcCommandAllowed("update") {
		t.Fatal("hcCommandAllowed(update) = false; update runs outside the transport")
	}
	if !knownCommands["update"] {
		t.Fatal("update is not in knownCommands")
	}
}

func TestUpdateHelpPrintsItsLines(t *testing.T) {
	env := installTestEnv(t, t.TempDir())
	code, out, errOut := runUpdateCLI(t, env, "--help")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	// The three accepted forms are separate synopses (round-2 F7): the flags
	// are not presented as independently optional. help update prints the
	// whole block, continuation lines included.
	for _, line := range []string{
		"soho update --check [--json] [--channel stable|rc]",
		"soho update [--channel stable|rc]",
		"soho update --version vTAG",
		"update available: <tag> (soho update)",
		"update_check=off",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("update --help misses %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "soho update [--check] [--json] [--channel stable|rc] [--version vTAG]") {
		t.Fatalf("update --help still presents the flags as independently optional:\n%s", out)
	}
}

func TestInstallWithoutVersionFollowsTheChannel(t *testing.T) {
	t.Run("an rc build resolves the newest rc", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.3.0", "v0.3.1-rc.19")
		dir := filepath.Join(t.TempDir(), "bin")
		setBuildVersion(t, "v0.3.1-rc.18")
		code, out, errOut := runInstallCLI(t, f.env(t, t.TempDir()), "--dir", dir)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "tag v0.3.1-rc.19 (channel rc)\n") {
			t.Fatalf("stdout=%q does not name the chosen tag", out)
		}
		got, err := os.ReadFile(filepath.Join(dir, installBinaryName()))
		if err != nil || string(got) != string(f.payload["v0.3.1-rc.19"]) {
			t.Fatalf("installed bytes = %q, err=%v", got, err)
		}
	})

	t.Run("a stable build resolves the newest stable", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.3.1", "v0.3.1-rc.19")
		dir := filepath.Join(t.TempDir(), "bin")
		setBuildVersion(t, "v0.3.0")
		code, out, errOut := runInstallCLI(t, f.env(t, t.TempDir()), "--dir", dir)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "tag v0.3.1 (channel stable)\n") {
			t.Fatalf("stdout=%q does not name the chosen tag", out)
		}
		got, err := os.ReadFile(filepath.Join(dir, installBinaryName()))
		if err != nil || string(got) != string(f.payload["v0.3.1"]) {
			t.Fatalf("installed bytes = %q, err=%v", got, err)
		}
	})

	t.Run("a fresh install from dev takes the newest stable", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.9.0", "v1.0.0-rc.1")
		dir := filepath.Join(t.TempDir(), "bin")
		setBuildVersion(t, "dev")
		code, out, errOut := runInstallCLI(t, f.env(t, t.TempDir()), "--dir", dir)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "tag v0.9.0 (channel stable)\n") {
			t.Fatalf("stdout=%q does not name the chosen tag", out)
		}
		got, err := os.ReadFile(filepath.Join(dir, installBinaryName()))
		if err != nil || string(got) != string(f.payload["v0.9.0"]) {
			t.Fatalf("installed bytes = %q, err=%v", got, err)
		}
	})

	t.Run("a lower tag needs --version", func(t *testing.T) {
		f := updateFixtureServer(t, "v0.8.0")
		dir := filepath.Join(t.TempDir(), "bin")
		setBuildVersion(t, "v0.9.0")
		code, _, errOut := runInstallCLI(t, f.env(t, t.TempDir()), "--dir", dir)
		if code != 2 {
			t.Fatalf("code=%d, want 2 (the downgrade refusal)", code)
		}
		if !strings.Contains(errOut, "lower than the running v0.9.0") || !strings.Contains(errOut, "soho install --version v0.8.0") {
			t.Fatalf("stderr=%q does not explain the refusal and the way out", errOut)
		}
		if f.downloads() != 0 {
			t.Fatalf("downloads = %d, want 0 before the refusal", f.downloads())
		}
	})
}

func TestInstallWithVersionNeverReadsTheReleaseList(t *testing.T) {
	f := updateFixtureServer(t, installFixtureTag)
	setBuildVersion(t, "v9.9.9")
	dir := filepath.Join(t.TempDir(), "bin")
	code, _, errOut := runInstallCLI(t, f.env(t, t.TempDir()), "--version", installFixtureTag, "--dir", dir)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if f.apiChecks() != 0 {
		t.Fatalf("install --version read the releases API %d times", f.apiChecks())
	}
}

func TestInstallWithoutVersionReportsAnUnreachableReleaseList(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bin")
	env := installTestEnv(t, t.TempDir())
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	setBuildVersion(t, "v0.9.0")
	code, _, errOut := runInstallCLI(t, env, "--dir", dir)
	if code != 1 {
		t.Fatalf("code=%d, want 1", code)
	}
	if !strings.Contains(errOut, "could not resolve the newest stable release") {
		t.Fatalf("stderr=%q", errOut)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("the install dir was created after a failed resolution: %v", err)
	}
}

func TestUpdateCheckConfigKey(t *testing.T) {
	// The key is settable and readable: ConfigKeyOk accepts it, the embedded
	// defaults ship it as on, and an explicit layer wins.
	if !core.ConfigKeyOk("update_check") {
		t.Fatal("ConfigKeyOk(update_check) = false; config set would refuse the key")
	}
	env := installTestEnv(t, t.TempDir())
	env["SOHO_SKILL_DIR"] = testSkillDir(t)
	code, out, errOut := runCommandCLI(t, env, "config", "get", "update_check")
	if code != 0 || errOut != "" || strings.TrimSpace(out) != "on" {
		t.Fatalf("config get update_check: code=%d out=%q err=%q", code, out, errOut)
	}
	env["SOHO_UPDATE_CHECK"] = "off"
	code, out, errOut = runCommandCLI(t, env, "config", "get", "update_check")
	if code != 0 || errOut != "" || strings.TrimSpace(out) != "off" {
		t.Fatalf("config get update_check with the env layer: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestUpdateChannelComesFromTheBinaryNotTheEnvironment(t *testing.T) {
	// [identity] The channel is the running version's own suffix: an
	// environment variable cannot move an rc build to the stable channel (or
	// the reverse). Only --channel can, and it is an explicit flag.
	f := updateFixtureServer(t, "v0.3.0", "v0.3.1-rc.19")
	env := f.env(t, t.TempDir())
	env["SOHO_CHANNEL"] = "stable"
	env["CHANNEL"] = "stable"
	setBuildVersion(t, "v0.3.1-rc.18")
	code, out, errOut := runUpdateCLI(t, env, "--check")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "newest rc: v0.3.1-rc.19") {
		t.Fatalf("the environment changed the channel: %q", out)
	}

	// The reverse: a stable build stays stable with the env naming rc.
	env["SOHO_CHANNEL"] = "rc"
	setBuildVersion(t, "v0.3.0")
	code, out, _ = runUpdateCLI(t, env, "--check")
	if code != 0 || !strings.Contains(out, "up to date (stable)") {
		t.Fatalf("the environment changed the channel: code=%d out=%q", code, out)
	}
}

// TestUpdateCheckAdviceUsesTheSelectedChannel is the round-2 F3 rule: the
// printed command re-selects the channel the check used, and following it
// installs the advertised tag.
func TestUpdateCheckAdviceUsesTheSelectedChannel(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.0", "v0.3.1-rc.19")
	setBuildVersion(t, "v0.3.0")
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	env := f.env(t, t.TempDir())

	code, out, errOut := runUpdateCLI(t, env, "--check", "--channel", "rc")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	want := "soho v0.3.0 · newest rc: v0.3.1-rc.19 (2026-11-20) · run: soho update --channel rc\n"
	if out != want {
		t.Fatalf("stdout=%q\nwant%q", out, want)
	}
	// Follow the printed command the way a user would.
	_, advice, ok := strings.Cut(strings.TrimSpace(out), " · run: ")
	if !ok {
		t.Fatalf("stdout=%q carries no advice", out)
	}
	fields := strings.Fields(advice)
	if len(fields) != 4 || fields[0] != "soho" || fields[1] != "update" {
		t.Fatalf("advice = %q, want `soho update --channel rc`", advice)
	}
	code, installed, errOut := runUpdateCLI(t, env, fields[2:]...)
	if code != 0 || errOut != "" {
		t.Fatalf("following %q: code=%d stderr=%q", advice, code, errOut)
	}
	if !strings.Contains(installed, "installed "+running) {
		t.Fatalf("stdout=%q does not name the installed destination", installed)
	}
	got, err := os.ReadFile(running)
	if err != nil || string(got) != string(f.payload["v0.3.1-rc.19"]) {
		t.Fatalf("installed bytes = %q, err=%v; want the v0.3.1-rc.19 artifact", got, err)
	}
}

// TestUpdateRefusesANonCanonicalRunningBinary is the round-2 F5 rule: a
// renamed binary next to a canonical installation is refused before any
// request, and neither file is replaced.
func TestUpdateRefusesANonCanonicalRunningBinary(t *testing.T) {
	f := updateFixtureServer(t, "v0.3.1")
	setBuildVersion(t, "v0.3.0")
	dir := t.TempDir()
	running := filepath.Join(dir, "custom-"+installBinaryName())
	canonical := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonical, []byte("separate installation\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(running)
	if err != nil {
		t.Fatal(err)
	}
	resolvedDir := filepath.Dir(resolved)
	setSelfExecutable(t, running)
	env := f.env(t, t.TempDir())

	code, out, errOut := runUpdateCLI(t, env)
	if code != 2 {
		t.Fatalf("code=%d, want 2; stdout=%q stderr=%q", code, out, errOut)
	}
	want := fmt.Sprintf("update: the running binary is %s, not %s; run soho install --dir %s or rename it",
		resolved, filepath.Join(resolvedDir, installBinaryName()), resolvedDir)
	if !strings.Contains(errOut, want) {
		t.Fatalf("stderr=%q misses %q", errOut, want)
	}
	if f.downloads() != 0 || f.apiChecks() != 0 {
		t.Fatalf("requests = %d api, %d downloads; want none before the refusal", f.apiChecks(), f.downloads())
	}
	if got, err := os.ReadFile(running); err != nil || string(got) != "running binary\n" {
		t.Fatalf("the renamed binary changed: %q, %v", got, err)
	}
	if got, err := os.ReadFile(canonical); err != nil || string(got) != "separate installation\n" {
		t.Fatalf("the sibling installation changed: %q, %v", got, err)
	}
}

// runUpdateIn runs `update` with the process cwd set to the prepared root
// (the project root for the new plan/apply tests), capturing the output.
func runUpdateIn(t *testing.T, root string, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCwd) })
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := Run(append([]string{"update"}, argv...), env)
	return code, out.String(), errOut.String()
}

// planFixture builds the home and the project fixture for the plan tests.
func planFixture(t *testing.T) (platform.Env, string, string) {
	t.Helper()
	root := t.TempDir()
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(stale, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A stale block in the project file.
	agents := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(t, home)
	return env, root, home
}

func TestUpdatePlanWritesNothing(t *testing.T) {
	env, root, home := planFixture(t)
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	env["SOHO_RELEASE_BASE"] = "http://127.0.0.1:1/releases"
	beforeSkill := snapshotDir(t, filepath.Join(home, ".agents"))
	beforeRoot := snapshotDir(t, root)
	code, out, errOut := runUpdateIn(t, root, env, "--plan")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if strings.Contains(errOut, "SOHO_NOWRITE") {
		t.Fatalf("stderr=%q", errOut)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "installed ") || strings.HasPrefix(line, "sha256 ") || strings.HasPrefix(line, "release ") {
			t.Fatalf("stdout printed an install:\n%s", out)
		}
	}
	if strings.Contains(out, "block updated") || strings.Contains(out, "hooks written") {
		t.Fatalf("stdout printed a project refresh:\n%s", out)
	}
	if strings.Contains(out, `"checked"`) {
		t.Fatalf("stdout printed the --check JSON:\n%s", out)
	}
	afterSkill := snapshotDir(t, filepath.Join(home, ".agents"))
	afterRoot := snapshotDir(t, root)
	if len(beforeSkill) != len(afterSkill) {
		t.Fatalf("home dir entries: %d before, %d after", len(beforeSkill), len(afterSkill))
	}
	for rel, hash := range beforeSkill {
		if afterSkill[rel] != hash {
			t.Fatalf("home file %s changed (%s before, %s after)", rel, hash, afterSkill[rel])
		}
	}
	if len(beforeRoot) != len(afterRoot) {
		t.Fatalf("project entries: %d before, %d after", len(beforeRoot), len(afterRoot))
	}
	for rel, hash := range beforeRoot {
		if afterRoot[rel] != hash {
			t.Fatalf("project file %s changed (%s before, %s after)", rel, hash, afterRoot[rel])
		}
	}
	// The plan prints one row per part and the binary row reports the
	// resolution failure without blocking the rest.
	for _, line := range []string{"soho update --plan", "binary", "home skill", "marked block", "hooks", "plugin", "could-not-resolve"} {
		if !strings.Contains(out, line) {
			t.Fatalf("stdout misses %q:\n%s", line, out)
		}
	}
}

func TestUpdatePlanJSONIsTheCompanionDocument(t *testing.T) {
	env, root, _ := planFixture(t)
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	env["SOHO_RELEASE_BASE"] = "http://127.0.0.1:1/releases"
	code, out, errOut := runUpdateIn(t, root, env, "--plan", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if !strings.HasPrefix(out, "{\n") {
		t.Fatalf("stdout is not one JSON object:\n%s", out)
	}
	if !strings.Contains(out, `"schema": "1"`) {
		t.Fatalf("stdout misses schema 1:\n%s", out)
	}
	if strings.Contains(out, `"checked"`) || strings.Contains(out, `"newest"`) {
		t.Fatalf("stdout carries the --check shape, not the companion document:\n%s", out)
	}
	if !strings.Contains(out, `"part": "binary"`) || !strings.Contains(out, `"part": "marked_block"`) {
		t.Fatalf("stdout misses the parts:\n%s", out)
	}
}

func TestUpdatePlanWithANamedVersionNeedsNoNetwork(t *testing.T) {
	env, root, _ := planFixture(t)
	// Point the releases API at a closed port: a resolution must never happen.
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	code, out, errOut := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1-rc.19")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "v0.3.1-rc.19") {
		t.Fatalf("stdout misses the named tag:\n%s", out)
	}
	if strings.Contains(out, "could-not-resolve") {
		t.Fatalf("stdout reports a resolution failure with a named tag:\n%s", out)
	}
}

func TestUpdatePlanAdmitsUnderNowrite(t *testing.T) {
	env, root, _ := planFixture(t)
	env["SOHO_NOWRITE"] = "1"
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	code, out, errOut := runUpdateIn(t, root, env, "--plan")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "soho update --plan") {
		t.Fatalf("stdout misses the plan:\n%s", out)
	}
}

func TestUpdateAllSkipsProjectFilesWithoutProject(t *testing.T) {
	// Mutation 5: --all must never touch the marked block without --project.
	if runtime.GOOS == "windows" {
		t.Skip("the fake installed binary is a POSIX shell script")
	}
	payload := []byte("#!/bin/sh\nexit 0\n")
	srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	agg := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(agg, []byte("# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	settingsDir := filepath.Join(root, ".claude")
	if err := os.MkdirAll(settingsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"soho hook doctor"}]}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
	before := snapshotDir(t, root)
	code, out, errOut := runUpdateIn(t, root, env, "--all")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q\n%s", code, errOut, out)
	}
	after := snapshotDir(t, root)
	if len(before) != len(after) {
		t.Fatalf("entries: %d before, %d after", len(before), len(after))
	}
	for rel, hash := range before {
		if after[rel] != hash {
			t.Fatalf("project file %s changed (%s before, %s after)", rel, hash, after[rel])
		}
	}
	if strings.Contains(out, "block updated") || strings.Contains(out, "hooks written") {
		t.Fatalf("stdout printed a project refresh:\n%s", out)
	}
}

// TestUpdateAllWithoutProjectKeepsTheProjectOnARefusedInstall proves the same
// rule applies when the install itself fails: the project is never touched.
func TestUpdateAllWithoutProjectKeepsTheProjectOnARefusedInstall(t *testing.T) {
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1-rc.19")
	home := t.TempDir()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = closedUpdatePortURL(t)
	before := snapshotDir(t, root)
	code, _, _ := runUpdateIn(t, root, env, "--all", "--version", "v0.3.1-rc.19")
	if code != 1 {
		t.Fatalf("code=%d, want 1 (a refused install)", code)
	}
	after := snapshotDir(t, root)
	if len(before) != len(after) {
		t.Fatalf("entries: %d before, %d after", len(before), len(after))
	}
	for rel, hash := range before {
		if after[rel] != hash {
			t.Fatalf("project file %s changed (%s before, %s after)", rel, hash, after[rel])
		}
	}
}

func TestUpdateAllRefreshesTheSkillInProcessWhenUnchanged(t *testing.T) {
	// The binary did not change (already up to date): the running binary
	// refreshes the home skill itself, offline.
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1-rc.19")
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(filepath.Join(home, ".agents", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(t, home)
	f := updateFixtureServer(t, "v0.3.1-rc.19")
	env["SOHO_RELEASES_API"] = f.srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = f.srv.URL + "/releases"
	code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	// The refresh ran in-process: the stale skill is now verified against
	// the embedded bundle.
	same, err := skillassets.MatchesEmbedded(skillDir)
	if err != nil || !same {
		t.Fatalf("skill not refreshed: same=%t err=%v", same, err)
	}
	if !strings.Contains(out, "home skill: refreshed") {
		t.Fatalf("stdout misses the refresh line:\n%s", out)
	}
	if !strings.Contains(out, "soho update --all") {
		t.Fatalf("stdout misses the table:\n%s", out)
	}
}

// fakeBinaryFixture serves one release whose artifact is the given payload.
func fakeBinaryFixture(t *testing.T, tag string, payload []byte) (*httptest.Server, *int32) {
	t.Helper()
	var apiReqs int32
	name := "soho_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	sum := sha256.Sum256(payload)
	sums := hex.EncodeToString(sum[:]) + "  " + name + "\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&apiReqs, 1)
		_, _ = fmt.Fprintf(w, `[{"tag_name":%q,"draft":false,"prerelease":false,"published_at":"2026-11-20T10:00:00Z"}]`, tag)
	})
	mux.HandleFunc("/releases/download/"+tag+"/"+name, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	})
	mux.HandleFunc("/releases/download/"+tag+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sums))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &apiReqs
}

func TestUpdateAllRefreshesTheSkillThroughTheInstalledBinary(t *testing.T) {
	// Mutation 1: skipping the re-exec — the running process refreshes the
	// skill in-process — must fail this test.
	if runtime.GOOS == "windows" {
		t.Skip("the fake installed binary is a POSIX shell script")
	}
	marker := filepath.Join(t.TempDir(), "invoked")
	payload := []byte("#!/bin/sh\nprintf 'invoked\\n' >> \"" + marker + "\"\nexit 0\n")
	tag := "v0.3.2"
	srv, _ := fakeBinaryFixture(t, tag, payload)
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	versionTag := "v0.3.1"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill "+versionTag+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
	root := t.TempDir()
	code, out, errOut := runUpdateIn(t, root, env, "--all")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	// The new binary was re-exec'd: its fake invocation is recorded.
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the installed binary was never invoked (marker %s missing):\n%s", marker, out)
	}
	// The running process did NOT refresh the home skill in-process.
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "stale skill v0.3.1\n" {
		t.Fatalf("the home skill was rewritten by the running process: %q", data)
	}
	// The table prints the installed binary's own result for the home skill:
	// the fake prints no status line, so the row is unknown.
	if !strings.Contains(out, "soho update --all") {
		t.Fatalf("stdout misses the table:\n%s", out)
	}
}

func TestUpdateAllWithProjectRefreshesTheBlockAndHooks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake installed binary is a POSIX shell script")
	}
	payload := []byte("#!/bin/sh\nexit 0\n")
	srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	home := t.TempDir()
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
	skill, err := skillassets.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env["SOHO_SKILL_DIR"] = skill
	root := t.TempDir()
	agents := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q\n%s", code, errOut, out)
	}
	// The project block was refreshed through the setup writers.
	data, err := os.ReadFile(agents)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "<!-- soho:start -->") || !strings.Contains(string(data), "Design") {
		t.Fatalf("the block was not refreshed:\n%s", data)
	}
	if strings.Contains(string(data), "stale rules") {
		t.Fatalf("the stale marker text is still in the block:\n%s", data)
	}
	// The hooks were written: the canonical settings file exists.
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json")); err != nil {
		t.Fatalf("claude settings not written: %v\n%s", err, out)
	}
}

func TestUpdateSkillStandalone(t *testing.T) {
	t.Run("refresh line", func(t *testing.T) {
		home := t.TempDir()
		env := installTestEnv(t, home)
		skillDir := filepath.Join(home, ".agents", "skills", "soho")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setBuildVersion(t, "v0.3.1-rc.19")
		code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--skill")
		if code != 0 || errOut != "" {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "home skill: refreshed") {
			t.Fatalf("stdout misses the refresh line:\n%s", out)
		}
		if same, err := skillassets.MatchesEmbedded(skillDir); err != nil || !same {
			t.Fatalf("skill not refreshed: %t, %v", same, err)
		}
	})
	t.Run("dev build skips", func(t *testing.T) {
		home := t.TempDir()
		env := installTestEnv(t, home)
		skillDir := filepath.Join(home, ".agents", "skills", "soho")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		setBuildVersion(t, "dev")
		code, out, _ := runUpdateIn(t, t.TempDir(), env, "--skill")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if !strings.Contains(out, "skipped") {
			t.Fatalf("stdout misses the skip line:\n%s", out)
		}
		data, _ := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
		if string(data) != "stale\n" {
			t.Fatalf("dev build wrote the skill: %q", data)
		}
	})
	t.Run("missing home skill prints the advice", func(t *testing.T) {
		home := t.TempDir()
		env := installTestEnv(t, home)
		setBuildVersion(t, "v0.3.1-rc.19")
		code, out, _ := runUpdateIn(t, t.TempDir(), env, "--skill")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if !strings.Contains(out, "home skill: missing") {
			t.Fatalf("stdout misses the missing line:\n%s", out)
		}
		if !strings.Contains(out, `npx -y skills add "djalmajr/soho#v0.3.1-rc.19" --global --skill soho -y`) {
			t.Fatalf("stdout misses the npx advice:\n%s", out)
		}
	})
	t.Run("dev build with no home skill skips, never prints a tag", func(t *testing.T) {
		home := t.TempDir()
		env := installTestEnv(t, home)
		setBuildVersion(t, "dev")
		code, out, _ := runUpdateIn(t, t.TempDir(), env, "--skill")
		if code != 0 {
			t.Fatalf("code=%d", code)
		}
		if !strings.Contains(out, "skipped") {
			t.Fatalf("stdout misses the skip line:\n%s", out)
		}
		if strings.Contains(out, "npx") || strings.Contains(out, "#dev") {
			t.Fatalf("stdout prints an advice line with a dev tag:\n%s", out)
		}
	})
}

func TestUpdateSkillIsRefusedUnderNowrite(t *testing.T) {
	env := installTestEnv(t, t.TempDir())
	env["SOHO_NOWRITE"] = "1"
	code, _, errOut := runUpdateIn(t, t.TempDir(), env, "--skill")
	if code != 2 || !strings.Contains(errOut, "SOHO_NOWRITE") {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
}

func TestUpdateHelpPrintsThePlanAndAllLines(t *testing.T) {
	env := installTestEnv(t, t.TempDir())
	code, out, errOut := runUpdateCLI(t, env, "--help")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	for _, line := range []string{
		"soho update --plan [--json] [--channel stable|rc] [--version vTAG]",
		"soho update --all [--channel stable|rc] [--version vTAG] [--project] [--json]",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("update --help misses %q:\n%s", line, out)
		}
	}
}

// TestUpdateAllWithProjectDoesNotMigratePlugin proves F1: an --all --project
// refresh on a legacy project (a former plugin registered, no djalmajr.soho)
// never runs the former-plugin migration — no herdr plugin command, no
// migrate lines, no former-config rename — and still writes the marked block
// and the hooks. A former-name conf or state directory refuses the refresh
// entirely before any write (TestUpdateProjectRefusesFormerNames), so it is
// not in this fixture. The fixture shape follows the reviewer's probe
// (soh523-rev-20261129T140629.probe.go).
func TestUpdateAllWithProjectDoesNotMigratePlugin(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	bin := filepath.Join(root, "bin")
	herdrHome := filepath.Join(root, "herdrhome")
	configDir := filepath.Join(herdrHome, "plugins", "config", "djalmajr.soho")
	for _, dir := range []string{bin, configDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	agents := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(agents, []byte("# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	configToml := filepath.Join(herdrHome, "config.toml")
	if err := os.WriteFile(configToml, []byte("[[keys.command]]\nkey = \"cmd+p\"\ntype = \"plugin_action\"\ncommand = \"djalmajr.herdr-soho.pick\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := `{"id":"cli:plugin","result":{"plugins":[{"plugin_id":"djalmajr.herdr-soho","source":{"kind":"local"},"enabled":true}]}}`
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"plugin", "list", "--json"}, Stdout: list},
		{Argv: []string{"plugin", "config-dir", "djalmajr.soho"}, Stdout: configDir},
		{Argv: []string{"plugin", "install", "djalmajr/soho/plugin", "--ref", "v0.3.1", "--yes"}},
		{Argv: []string{"server", "reload-config"}},
		{Argv: []string{"plugin", "unlink", "djalmajr.herdr-soho"}},
	}); err != nil {
		t.Fatal(err)
	}
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	for _, item := range fakecli.Env(testutil.CleanEnv(t), bin) {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		env[key] = value
	}
	env["HOME"] = home
	env["USERPROFILE"] = home
	env["PATH"] = bin
	env["SOHO_TRANSPORT"] = "herdr"
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(root, installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	calls := []fakecli.Call{}
	if _, err := os.Stat(filepath.Join(bin, "herdr.calls.jsonl")); err == nil {
		calls, err = fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, call := range calls {
		t.Logf("herdr call: %v", call.Argv)
	}
	if code != 0 {
		t.Fatalf("code=%d stderr=%q stdout=%s", code, errOut, out)
	}
	if len(calls) != 0 {
		t.Fatalf("update --all --project ran %d herdr calls; want none: %v", len(calls), calls)
	}
	// The block was refreshed through the setup writers.
	data, err := os.ReadFile(agents)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "<!-- soho:start -->") || !strings.Contains(string(data), "Design") {
		t.Fatalf("the block was not refreshed:\n%s", data)
	}
	if strings.Contains(string(data), "stale rules") {
		t.Fatalf("the stale marker text is still in the block:\n%s", data)
	}
	// The hooks were written.
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json")); err != nil {
		t.Fatalf("claude settings not written: %v\n%s", err, out)
	}
	// No former-plugin or former-name migration.
	if strings.Contains(out, "migrate:") {
		t.Fatalf("stdout printed migration lines:\n%s", out)
	}
}

// TestUpdateAllWithProjectLocalModeRefreshWritesLocalFiles proves the fix for
// F1 round 2: the --all --project refresh on an implicit-local git repository
// writes the local block and the local hooks — never a canonical block or a
// canonical shared settings file — and exits 0.
func TestUpdateAllWithProjectLocalModeRefreshWritesLocalFiles(t *testing.T) {
	root := t.TempDir()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the local-mode refresh test")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	home := t.TempDir()
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{AnyArgs: true}}); err != nil {
		t.Fatal(err)
	}
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["HOME"] = home
	env["USERPROFILE"] = home
	env["PATH"] = bin + string(os.PathListSeparator) + filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	env["SOHO_TRANSPORT"] = "herdr"
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(root, installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q stdout=%s", code, errOut, out)
	}
	local := filepath.Join(root, "CLAUDE.local.md")
	data, err := os.ReadFile(local)
	if err != nil {
		t.Fatalf("CLAUDE.local.md missing after the refresh: %v\n%s", err, out)
	}
	if !strings.Contains(string(data), "<!-- soho:start -->") || !strings.Contains(string(data), "Design") {
		t.Fatalf("the local block was not written:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("a canonical AGENTS.md appeared: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("a canonical .claude/settings.json appeared: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude", "settings.local.json")); err != nil {
		t.Fatalf("the local settings file is missing: %v", err)
	}
}

// TestUpdateAllIsRefusedUnderNowritePinsTheFullMessage proves the refused
// update form prints the full allowlist message, with --plan admitted.
func TestUpdateAllIsRefusedUnderNowritePinsTheFullMessage(t *testing.T) {
	env := installTestEnv(t, t.TempDir())
	env["SOHO_NOWRITE"] = "1"
	code, _, errOut := runUpdateCLI(t, env, "--all")
	if code != 2 {
		t.Fatalf("code=%d, want 2", code)
	}
	want := "soho: soho: SOHO_NOWRITE=1 is read-only: only these invocations run (the plugin's reads): 'doctor', 'roster [--scope workspace|server] [--json]', 'explain', 'config [get <key>]', 'config set <key> <value> --dry-run [--json]', 'inventory --json', 'pressure --json', 'hook reminder|doctor|inbound [--codex|--pi]', 'hook feedback', 'hook stop', 'report <agent>|--file <path> [--json]', 'job status|wait|events|collect --id <id> [flags]', 'job list [--state <state>]', 'review-context <range> [--cwd <dir>] without --out', 'roles [--json]', 'friction' with the read options --since, --level, --command, --agent, --summary, --patterns, --json, 'collect <agent> [--lines N] [--verify]', 'copies', 'procs', 'status [agents...]', 'gc' without --yes [--older-than <hours>] [--include-unregistered] [--verbose], 'collaborate status <assignment> [--json]', 'capabilities --json', 'update --check [--json] [--channel stable|rc]', 'update --plan [--json] [--channel stable|rc] [--version vTAG]', 'release-status [--json] [--branch <name>] [--no-pr]', 'handoff --plan <terminal>', 'task list [--project <dir>] [--all] [--done] [--json]', 'task show <n> [--json]'; rejected: update (1 extra argument not allowed) — unset SOHO_NOWRITE to write\n"
	if errOut != want {
		t.Fatalf("stderr mismatch:\n got: %q\nwant: %q", errOut, want)
	}
}

// TestUpdateApplyAfterInstallNamesTheInstalledHomeSkillRow proves the
// apply table carries the newly installed binary's own home-skill result:
// the child prints its status line and the running process reports that
// line instead of recomputing the comparison against the old bundle.
func TestUpdateApplyAfterInstallNamesTheInstalledHomeSkillRow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake installed binary is a POSIX shell script")
	}
	t.Run("refreshed line", func(t *testing.T) {
		payload := []byte("#!/bin/sh\nprintf 'home skill: refreshed (fake-home-skill-dir)\\n'\nexit 0\n")
		srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
		dir := t.TempDir()
		running := filepath.Join(dir, installBinaryName())
		if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		setSelfExecutable(t, running)
		setBuildVersion(t, "v0.3.1")
		home := t.TempDir()
		skillDir := filepath.Join(home, ".agents", "skills", "soho")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env := installTestEnv(t, home)
		env["SOHO_RELEASES_API"] = srv.URL + "/api"
		env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
		code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "home skill  refreshed") {
			t.Fatalf("table misses the installed binary's refreshed line:\n%s", out)
		}
		if strings.Contains(out, "home skill  differs") {
			t.Fatalf("table reports the old bundle as differing after the installed binary refreshed:\n%s", out)
		}
	})
	t.Run("unparsable line", func(t *testing.T) {
		payload := []byte("#!/bin/sh\nprintf 'home skill: unexpected state char (dir)\n'\nexit 0\n")
		srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
		dir := t.TempDir()
		running := filepath.Join(dir, installBinaryName())
		if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		setSelfExecutable(t, running)
		setBuildVersion(t, "v0.3.1")
		env := installTestEnv(t, t.TempDir())
		env["SOHO_RELEASES_API"] = srv.URL + "/api"
		env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
		code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(out, "home skill  unknown") {
			t.Fatalf("table misses the unknown row for an unparsable line:\n%s", out)
		}
		if !strings.Contains(out, "home skill: unexpected state") {
			t.Fatalf("table misses the raw line as detail:\n%s", out)
		}
	})
}

// TestUpdatePlanAndApplyReportTheSelectedLocalTarget proves the plan and
// apply rows name the same local target the refresh writer uses: with a
// current canonical block and a stale local block, the marked block row
// names the local file in both outputs, and the canonical files are never
// reported.
func TestUpdatePlanAndApplyReportTheSelectedLocalTarget(t *testing.T) {
	root := t.TempDir()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the local-mode target row test")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	file := func(rel, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	canonical := "# Project\n\n" + setuptext.SetupBlock()
	file("AGENTS.md", canonical)
	file(".agents/soho.conf", "setup_target=local\n")
	file("CLAUDE.local.md", "# Project\n\n<!-- soho:start -->\nstale local rules\n<!-- soho:end -->\n")
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  marked block") {
			if !strings.Contains(line, "CLAUDE.local.md") {
				t.Fatalf("plan reports a different block row than the selected local target: %q", line)
			}
			if strings.Contains(line, "AGENTS.md") {
				t.Fatalf("plan reports the untouched canonical file for the block row: %q", line)
			}
		}
		if strings.HasPrefix(line, "  hooks") {
			if strings.Contains(line, "AGENTS.md") || strings.Contains(line, filepath.Join(".claude", "settings.json")) {
				t.Fatalf("plan reports the untouched canonical files: %q", line)
			}
		}
	}
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 0 {
		t.Fatalf("update failed: code=%d stderr=%q", code, errOut)
	}
	afterLocal, err := os.ReadFile(filepath.Join(root, "CLAUDE.local.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterLocal), "stale local rules") {
		t.Fatalf("the local block was not refreshed:\n%s", afterLocal)
	}
	if afterCanonical, err := os.ReadFile(filepath.Join(root, "AGENTS.md")); err != nil || string(afterCanonical) != canonical {
		t.Fatalf("the canonical block changed despite local mode: %q, %v", afterCanonical, err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  marked block") {
			if !strings.Contains(line, "CLAUDE.local.md") {
				t.Fatalf("apply table reports a different block row than the selected local target: %q", line)
			}
			if strings.Contains(line, "AGENTS.md") {
				t.Fatalf("apply table reports the untouched canonical file: %q", line)
			}
		}
		if strings.HasPrefix(line, "  hooks") && strings.Contains(line, filepath.Join(".claude", "settings.json")) {
			t.Fatalf("apply table reports the untouched canonical settings file: %q", line)
		}
	}
}

// TestUpdatePlanAndApplyHooksRowReportsThePiExtension proves the hooks row
// reports the pi extension the writer writes: a missing extension makes the
// plan row differs and names the extension's path.
func TestUpdatePlanAndApplyHooksRowReportsThePiExtension(t *testing.T) {
	root := t.TempDir()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the hooks row test")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	file := func(rel, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file("AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	file(".claude/settings.json", *setuptext.SettingsHooksResult(nil))
	file(".codex/hooks.json", *setuptext.CodexHooksResult(nil))
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".claude/settings.json", ".codex/hooks.json").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  hooks") {
			if !strings.Contains(line, "differs") {
				t.Fatalf("a missing pi extension does not make the hooks row differs: %q", line)
			}
			if !strings.Contains(line, filepath.FromSlash(".pi/extensions/soho-inbound.ts")) {
				t.Fatalf("the hooks row does not name the missing pi extension: %q", line)
			}
		}
	}
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 0 {
		t.Fatalf("update failed: code=%d stderr=%q", code, errOut)
	}
	if after, err := os.ReadFile(filepath.Join(root, ".pi", "extensions", "soho-inbound.ts")); err != nil || string(after) != setuptext.PiInboundExtension() {
		t.Fatalf("the pi extension was not refreshed: %q, %v", after, err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  hooks") {
			if !strings.Contains(line, "unchanged") {
				t.Fatalf("apply table hooks row does not reflect the refreshed extension: %q", line)
			}
		}
	}
}

// TestUpdateProjectRefusesFormerNames proves a project carrying former-name
// configuration or state is refused before any write: exit 2, no files
// changed, and the plan shows the project rows as refused with the same
// reason.
func TestUpdateProjectRefusesFormerNames(t *testing.T) {
	root := t.TempDir()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the former-names refusal test")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	agents := filepath.Join(root, "AGENTS.md")
	stale := "# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"
	if err := os.WriteFile(agents, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "herdr-soho.conf"), []byte("setup_target=local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 2 {
		t.Fatalf("code=%d, want 2 (former-name refusal); stdout=%s", code, out)
	}
	if !strings.Contains(errOut, "former-name configuration or state is present") || !strings.Contains(errOut, "run 'soho setup' once to migrate them") {
		t.Fatalf("refusal message misses the files and the migration hint:\n%s", errOut)
	}
	if !strings.Contains(errOut, ".agents") || !strings.Contains(errOut, "herdr-soho.conf") {
		t.Fatalf("refusal message does not name the former file:\n%s", errOut)
	}
	if data, err := os.ReadFile(agents); err != nil || string(data) != stale {
		t.Fatalf("AGENTS.md changed despite the refusal: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "CLAUDE.local.md")); !os.IsNotExist(err) {
		t.Fatalf("CLAUDE.local.md appeared despite the refusal (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "soho.conf")); !os.IsNotExist(err) {
		t.Fatalf(".agents/soho.conf appeared despite the refusal (err=%v)", err)
	}
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	refused := 0
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  marked block") || strings.HasPrefix(line, "  hooks") {
			if !strings.Contains(line, "refused") {
				t.Fatalf("plan row is not refused: %q", line)
			}
			if !strings.Contains(line, "former-name configuration or state is present") {
				t.Fatalf("plan row misses the reason: %q", line)
			}
			refused++
		}
	}
	if refused != 2 {
		t.Fatalf("plan shows %d refused project rows, want 2:\n%s", refused, planOut)
	}
}

// fix523bGitInit creates a git repository so the tracked-file decision and
// the setup writers behave like a real project.
func fix523bGitInit(t *testing.T, root string) string {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return gitBin
}

// fix523bWriteFile writes a project file, creating parent dirs.
func fix523bWriteFile(t *testing.T, root, rel, text string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fix523bHomeWithSkill builds a home whose home skill is stale, so the
// --all paths have a real home-skill step to run.
func fix523bHomeWithSkill(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// TestUpdateProjectRefusesFormerRolesDirectory proves the artifact the
// path-existence detector missed — .agents/herdr-roles/ with entries the
// migration moves — now refuses update --all --project before any write,
// names the roles paths in the reason, and the plan rows carry the same
// refusal.
func TestUpdateProjectRefusesFormerRolesDirectory(t *testing.T) {
	root := t.TempDir()
	gitBin := fix523bGitInit(t, root)
	stale := "# Project\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n"
	fix523bWriteFile(t, root, "AGENTS.md", stale)
	fix523bWriteFile(t, root, ".agents/herdr-roles/reviewer.md", "# reviewer\n")
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/herdr-roles/reviewer.md").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := fix523bHomeWithSkill(t)
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	t.Logf("apply code=%d stderr=%s", code, errOut)
	if code != 2 {
		t.Fatalf("code=%d, want 2 before any write for former project roles; stdout=%s", code, out)
	}
	if !strings.Contains(errOut, "former-name configuration or state is present") || !strings.Contains(errOut, ".agents/herdr-roles") && !strings.Contains(errOut, filepath.Join(root, ".agents", "herdr-roles")) {
		t.Fatalf("refusal does not name the roles directory:\n%s", errOut)
	}
	if after, err := os.ReadFile(filepath.Join(root, "AGENTS.md")); err != nil || string(after) != stale {
		t.Fatalf("AGENTS.md changed despite the refusal: %q, %v", after, err)
	}
	for _, rel := range []string{"CLAUDE.local.md", ".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s was created despite the refusal (err=%v)", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "soho-roles", "reviewer.md")); !os.IsNotExist(err) {
		t.Fatalf("the roles entry moved despite the refusal (err=%v)", err)
	}
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	refused := 0
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  marked block  ") || strings.HasPrefix(line, "  hooks  ") {
			if !strings.Contains(line, "  refused  ") || !strings.Contains(line, "former-name configuration or state is present") {
				t.Fatalf("plan row is not refused with the former-name reason: %q", line)
			}
			refused++
		}
	}
	if refused != 2 {
		t.Fatalf("plan refused rows=%d, want 2:\n%s", refused, planOut)
	}
}

// TestUpdateProjectProceedsWithWarningOnKeptFormerArtifacts proves a kept
// artifact never refuses the refresh: a former project config that setup
// deliberately keeps (its soho.conf destination exists) proceeds, prints
// one stderr warning carrying setup's own keep reason, and the --plan
// rows are not refused.
func TestUpdateProjectProceedsWithWarningOnKeptFormerArtifacts(t *testing.T) {
	root := t.TempDir()
	gitBin := fix523bGitInit(t, root)
	fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target=canonical\n")
	fix523bWriteFile(t, root, ".agents/herdr-soho.conf", "panes=2\n")
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := fix523bHomeWithSkill(t)
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	t.Logf("apply code=%d stderr=%s", code, errOut)
	if code != 0 {
		t.Fatalf("a kept artifact refused the refresh: code=%d stderr=%q stdout=%s", code, errOut, out)
	}
	if !strings.Contains(errOut, "update: warning: kept") || !strings.Contains(errOut, filepath.FromSlash(".agents/herdr-soho.conf")) || !strings.Contains(errOut, "already exists; merge by hand") {
		t.Fatalf("stderr misses the kept warning with setup's keep reason:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "herdr-soho.conf")); err != nil {
		t.Fatalf("the kept artifact vanished: %v", err)
	}
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  marked block  ") || strings.HasPrefix(line, "  hooks  ") {
			if strings.Contains(line, "  refused  ") || strings.Contains(line, "former-name") {
				t.Fatalf("plan row refused a kept artifact: %q", line)
			}
		}
	}
}

// TestUpdateProjectPinnedFormerStateProceeds proves the class of pinned
// state artifacts end to end: a former state dir that the state-dir pin
// makes soho setup keep forever no longer refuses update --all --project
// (the refusal that never cleared); it proceeds with the keep warning and
// leaves the state in place.
func TestUpdateProjectPinnedFormerStateProceeds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture")
	}
	root := t.TempDir()
	gitBin := fix523bGitInit(t, root)
	fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target=canonical\n")
	fix523bWriteFile(t, root, ".herdr-soho/ws1/agents.tsv", "# roster\n")
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := fix523bHomeWithSkill(t)
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	env["SOHO_STATE_DIR"] = t.TempDir()
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	t.Logf("apply code=%d stderr=%s", code, errOut)
	if code != 0 {
		t.Fatalf("the pinned kept state dir refused the refresh forever: code=%d stderr=%q stdout=%s", code, errOut, out)
	}
	if !strings.Contains(errOut, "update: warning: kept") || !strings.Contains(errOut, ".herdr-soho") || !strings.Contains(errOut, "the state dir is set to") {
		t.Fatalf("stderr misses the pinned-state keep warning:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(root, ".herdr-soho", "ws1", "agents.tsv")); err != nil {
		t.Fatalf("the kept state dir vanished: %v", err)
	}
}

// TestUpdateProjectCleanNamesNoFormerWarning proves the clean case: with
// nothing former-named there is neither a refusal nor a keep warning.
func TestUpdateProjectCleanNamesNoFormerWarning(t *testing.T) {
	root := t.TempDir()
	gitBin := fix523bGitInit(t, root)
	fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target=canonical\n")
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := fix523bHomeWithSkill(t)
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q stdout=%s", code, errOut, out)
	}
	if strings.Contains(errOut, "update: warning: kept") || strings.Contains(errOut, "former-name") {
		t.Fatalf("a clean project got a former-name warning:\n%s", errOut)
	}
}

// TestParseHomeSkillStatusRoundTripsAnyDirectory proves the child's status
// line parses whole for the class of directory names: parentheses, colons,
// spaces, and with the optional reason tail.
func TestParseHomeSkillStatusRoundTripsAnyDirectory(t *testing.T) {
	cases := []struct {
		name, out, state, dir, raw string
	}{
		{name: "plain", out: "home skill: refreshed (/tmp/skill)\n", state: "refreshed", dir: "/tmp/skill"},
		{name: "parenthesized dir", out: "home skill: refreshed (/tmp/home (work)/.agents/skills/soho)\n", state: "refreshed", dir: "/tmp/home (work)/.agents/skills/soho"},
		{name: "colon in dir", out: "home skill: verified (/tmp/we:ird/.agents/skills/soho)\n", state: "verified", dir: "/tmp/we:ird/.agents/skills/soho"},
		{name: "colon in dir with reason", out: "home skill: skipped (/tmp/we:ird/.agents/skills/soho): dev build\n", state: "skipped", dir: "/tmp/we:ird/.agents/skills/soho"},
		{name: "parenthesized dir with reason", out: "home skill: refused (/tmp/home (work)/.agents/skills/soho): symlink\n", state: "refused", dir: "/tmp/home (work)/.agents/skills/soho"},
		{name: "nested parens dir", out: "home skill: refreshed (/a (b) c/d (e (f)) )\n", state: "refreshed", dir: "/a (b) c/d (e (f)) "},
		{name: "extra lines", out: "notice\nhome skill: refreshed (/tmp/skill)\nafter\n", state: "refreshed", dir: "/tmp/skill"},
		{name: "skipped with reason", out: "home skill: skipped (/tmp/skill): dev build\n", state: "skipped", dir: "/tmp/skill"},
		{name: "unparseable status", out: "home skill: unexpected state (dir)\n", state: "unknown", raw: "home skill: unexpected state (dir)"},
		{name: "no status", out: "notice only\n", state: "unknown", raw: "notice only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseHomeSkillStatus(tc.out)
			if got.state != tc.state || got.dir != tc.dir || got.raw != tc.raw {
				t.Fatalf("parseHomeSkillStatus(%q) = %+v, want state=%q dir=%q raw=%q", tc.out, got, tc.state, tc.dir, tc.raw)
			}
		})
	}
}

// TestUpdateAllJSONParsesParenthesizedSkillDir proves the child's status
// line with a parenthesized directory reaches the JSON table whole: the
// home_skill row carries the full directory as its detail.
func TestUpdateAllJSONParsesParenthesizedSkillDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake installed binary is a POSIX shell script")
	}
	payload := []byte("#!/bin/sh\nprintf 'home skill: refreshed (/tmp/home (work)/.agents/skills/soho)\\n'\nexit 0\n")
	srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
	dir := t.TempDir()
	running := filepath.Join(dir, installBinaryName())
	if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	setSelfExecutable(t, running)
	setBuildVersion(t, "v0.3.1")
	home := fix523bHomeWithSkill(t)
	env := installTestEnv(t, home)
	env["SOHO_RELEASES_API"] = srv.URL + "/api"
	env["SOHO_RELEASE_BASE"] = srv.URL + "/releases"
	code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, `"detail": "/tmp/home (work)/.agents/skills/soho"`) {
		t.Fatalf("the JSON home_skill row lost the parenthesized directory:\n%s", out)
	}
}

// TestUpdateAllJSONIsOneJSONObject is the --all sibling of
// TestUpdatePlanJSONIsTheCompanionDocument: with --all --json, stdout
// carries exactly one JSON object on the same-release and the
// post-install paths, while the human lines (resolution, install, skill,
// echoed child status) go to stderr — moved, not dropped.
func TestUpdateAllJSONIsOneJSONObject(t *testing.T) {
	fixAllEnv := func(t *testing.T, srvURL, home string) platform.Env {
		t.Helper()
		env := installTestEnv(t, home)
		env["SOHO_RELEASES_API"] = srvURL + "/api"
		env["SOHO_RELEASE_BASE"] = srvURL + "/releases"
		return env
	}
	t.Run("same release", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the fake installed binary is a POSIX shell script")
		}
		srv, _ := fakeBinaryFixture(t, "v0.3.2", []byte("#!/bin/sh\nexit 0\n"))
		setBuildVersion(t, "v0.3.2")
		setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
		env := fixAllEnv(t, srv.URL, fix523bHomeWithSkill(t))
		code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all", "--json")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if err := json.Unmarshal([]byte(out), new(map[string]any)); err != nil {
			t.Fatalf("stdout is not one JSON object (%v):\n%s", err, out)
		}
		if !strings.Contains(errOut, "already up to date") || !strings.Contains(errOut, "home skill:") {
			t.Fatalf("the resolution line or the skill line was dropped instead of moved to stderr:\n%s", errOut)
		}
	})
	t.Run("after install", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the fake installed binary is a POSIX shell script")
		}
		payload := []byte("#!/bin/sh\nprintf 'home skill: refreshed (/fake/skill)\\n'\nexit 0\n")
		srv, _ := fakeBinaryFixture(t, "v0.3.2", payload)
		dir := t.TempDir()
		running := filepath.Join(dir, installBinaryName())
		if err := os.WriteFile(running, []byte("old running binary\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		setSelfExecutable(t, running)
		setBuildVersion(t, "v0.3.1")
		env := fixAllEnv(t, srv.URL, fix523bHomeWithSkill(t))
		code, out, errOut := runUpdateIn(t, t.TempDir(), env, "--all", "--json")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if err := json.Unmarshal([]byte(out), new(map[string]any)); err != nil {
			t.Fatalf("stdout is not one JSON object (%v):\n%s", err, out)
		}
		for _, want := range []string{"installed ", "sha256 ", "home skill:"} {
			if !strings.Contains(errOut, want) {
				t.Fatalf("stderr misses the human line %q (moved, not dropped):\n%s", want, errOut)
			}
		}
	})
}

// fix523bHooksLine returns the hooks row of a plan or apply table.
func fix523bHooksLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  hooks  ") {
			return line
		}
	}
	return ""
}

// fix523bSettings renders a settings file carrying only the given event
// with the given command, the shape of a hand-split install.
func fix523bSettings(event, command string) string {
	hook := jsonjs.O("type", "command", "command", command)
	row := jsonjs.O("hooks", []any{hook})
	hooks := jsonjs.O(event, []any{row})
	return jsonjs.StringifyIndent(jsonjs.O("hooks", hooks), 2) + "\n"
}

// TestUpdatePlanCountsMissingSelectedHookFiles proves the plan row counts
// every missing selected settings or Codex hooks file as differs (the
// refresh creates it), names the missing files, and the apply then really
// creates them.
func TestUpdatePlanCountsMissingSelectedHookFiles(t *testing.T) {
	cases := []struct {
		name            string
		local           bool
		pi              string
		settings, codex bool
	}{
		{name: "canonical current pi missing settings and codex", pi: "current"},
		{name: "canonical unmarked pi missing settings and codex", pi: "unmarked"},
		{name: "canonical current pi missing codex", pi: "current", settings: true},
		{name: "canonical current pi missing settings", pi: "current", codex: true},
		{name: "local current pi missing settings and codex", local: true, pi: "current"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			gitBin := fix523bGitInit(t, root)
			fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
			mode := "canonical"
			if tc.local {
				mode = "local"
			}
			fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target="+mode+"\n")
			if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v: %s", err, out)
			}
			switch tc.pi {
			case "current":
				fix523bWriteFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
			case "unmarked":
				fix523bWriteFile(t, root, ".pi/extensions/soho-inbound.ts", "// project-owned extension\n")
			}
			settingsRel := ".claude/settings.json"
			if tc.local {
				settingsRel = ".claude/settings.local.json"
			}
			if tc.settings {
				fix523bWriteFile(t, root, settingsRel, *setuptext.SettingsHooksResult(nil))
			}
			if tc.codex {
				fix523bWriteFile(t, root, ".codex/hooks.json", *setuptext.CodexHooksResult(nil))
			}
			home := fix523bHomeWithSkill(t)
			f := updateFixtureServer(t, "v0.3.1")
			env := f.env(t, home)
			env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
			setBuildVersion(t, "v0.3.1")
			setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
			planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
			if planCode != 0 {
				t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
			}
			hooksLine := fix523bHooksLine(planOut)
			t.Logf("plan hooks row: %q", hooksLine)
			if !strings.Contains(hooksLine, "  differs  ") {
				t.Errorf("plan reports hooks unchanged although the refresh creates missing selected hook files: %q", hooksLine)
			}
			if !tc.settings && !strings.Contains(hooksLine, filepath.FromSlash(settingsRel)) {
				t.Errorf("plan differs without naming the missing selected settings file %s: %q", settingsRel, hooksLine)
			}
			if !tc.codex && !strings.Contains(hooksLine, filepath.FromSlash(".codex/hooks.json")) {
				t.Errorf("plan differs without naming the missing codex hooks file: %q", hooksLine)
			}
			code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
			if code != 0 {
				t.Fatalf("apply failed: code=%d stderr=%q stdout=%s", code, errOut, out)
			}
			if !tc.settings {
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(settingsRel))); err != nil {
					t.Errorf("apply did not create %s: %v", settingsRel, err)
				}
			}
			if !tc.codex {
				if _, err := os.Stat(filepath.Join(root, ".codex", "hooks.json")); err != nil {
					t.Errorf("apply did not create .codex/hooks.json: %v", err)
				}
			}
			t.Logf("post-apply hooks row: %q", fix523bHooksLine(out))
		})
	}
}

// TestUpdateHooksRowUsesTheCanonicalWritersLocalHookDecision proves the
// hooks row follows the canonical writer's split decision: when the local
// settings file already carries soho events, the canonical writer leaves
// the shared file untouched and adds only the managed Stop to the local file
// (SOH-920); a second plan then reports the row unchanged — both for a local
// reminder with a shared doctor and for the reverse — and the apply keeps
// the shared file byte-identical while it reports the writer's own note.
// The feedback hook lives only in the user's Claude settings (SOH-896),
// so the shared side of a current split carries just the event the local
// file does not manage.
func TestUpdateHooksRowUsesTheCanonicalWritersLocalHookDecision(t *testing.T) {
	for _, tc := range []struct {
		name, localEvent, localCommand, sharedEvent, sharedCommand string
	}{
		{name: "local reminder shared doctor", localEvent: "UserPromptSubmit", localCommand: setuptext.SetupHookReminder(), sharedEvent: "SessionStart", sharedCommand: setuptext.SetupHookDoctor()},
		{name: "local doctor shared reminder", localEvent: "SessionStart", localCommand: setuptext.SetupHookDoctor(), sharedEvent: "UserPromptSubmit", sharedCommand: setuptext.SetupHookReminder()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			gitBin := fix523bGitInit(t, root)
			fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
			fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target=canonical\n")
			shared := fix523bSettings(tc.sharedEvent, tc.sharedCommand)
			fix523bWriteFile(t, root, ".claude/settings.json", shared)
			fix523bWriteFile(t, root, ".claude/settings.local.json", fix523bSettings(tc.localEvent, tc.localCommand))
			fix523bWriteFile(t, root, ".codex/hooks.json", *setuptext.CodexHooksResult(nil))
			fix523bWriteFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
			if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf", ".claude/settings.json").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v: %s", err, out)
			}
			home := fix523bHomeWithSkill(t)
			f := updateFixtureServer(t, "v0.3.1")
			env := f.env(t, home)
			env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
			setBuildVersion(t, "v0.3.1")
			setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
			planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
			if planCode != 0 {
				t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
			}
			hooksLine := fix523bHooksLine(planOut)
			t.Logf("plan hooks row: %q", hooksLine)
			// A pre-Stop split: the canonical writer adds only the local Stop
			// (SOH-920), so the row names the local file as differing.
			if !strings.Contains(hooksLine, "  differs  ") || !strings.HasSuffix(hooksLine, filepath.Join(".claude", "settings.local.json")) {
				t.Errorf("plan does not report the local Stop write the canonical writer performs: %q", hooksLine)
			}
			code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
			if code != 0 {
				t.Fatalf("apply failed: code=%d stderr=%q stdout=%s", code, errOut, out)
			}
			if after, err := os.ReadFile(filepath.Join(root, ".claude", "settings.json")); err != nil || string(after) != shared {
				t.Errorf("canonical writer changed the shared settings: %q, %v", after, err)
			}
			if !strings.Contains(out, "Stop stays in .claude/settings.local.json") || !strings.Contains(out, "settings.local.json (Stop)") {
				t.Errorf("canonical writer did not report the local Stop decision and write: %s", out)
			}
			t.Logf("post-apply hooks row: %q", fix523bHooksLine(out))
			againCode, againOut, againErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
			if againCode != 0 {
				t.Fatalf("second plan failed: code=%d stderr=%q", againCode, againErr)
			}
			if again := fix523bHooksLine(againOut); !strings.Contains(again, "  unchanged  ") {
				t.Errorf("plan after the apply still reports a hooks difference: %q", again)
			}
		})
	}
}

func TestUpdatePlanLocalStopRefusalIsReported(t *testing.T) {
	root := t.TempDir()
	gitBin := fix523bGitInit(t, root)
	fix523bWriteFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	fix523bWriteFile(t, root, ".agents/soho.conf", "setup_target=canonical\n")
	fix523bWriteFile(t, root, ".claude/settings.json", `{}`)
	fix523bWriteFile(t, root, ".claude/settings.local.json", `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"soho hook reminder"}]}],"Stop":{}}}`)
	if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf", ".claude/settings.json", ".claude/settings.local.json").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := fix523bHomeWithSkill(t)
	f := updateFixtureServer(t, "v0.3.1")
	env := f.env(t, home)
	env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
	setBuildVersion(t, "v0.3.1")
	setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
	code, out, errOut := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if code != 0 {
		t.Fatalf("plan code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "hooks  refused") || !strings.Contains(out, "settings.local.json") {
		t.Fatalf("plan does not report the local Stop refusal: %q", out)
	}
	if strings.Contains(errOut, "could not merge Stop hook") {
		t.Fatalf("preview escaped as a process refusal: %q", errOut)
	}
}

// updateHooksRow returns the plan/apply table's hooks row line.
func updateHooksRow(t *testing.T, out string) string {
	t.Helper()
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "  hooks") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no hooks row in output:\n%s", out)
	}
	return line
}

// TestUpdateTrackedLocalHookFilesAreNotReportedAsDiffers is the CLI-level
// F1 fixture: a local-mode project whose tracked hook files carry stale
// hook text. --local refreshes leave every tracked file as is and print
// their note, so the plan row, the apply table and a post-apply plan must
// never name a tracked file or claim it differs, and the files must stay
// byte-identical on disk.
func TestUpdateTrackedLocalHookFilesAreNotReportedAsDiffers(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the tracked-file fixtures")
	}
	for _, tc := range []struct {
		name      string
		files     []string
		staleRels []string
	}{
		{name: "settings only", files: []string{".claude/settings.local.json"}},
		{name: "codex only", files: []string{".codex/hooks.json"}},
		{name: "pi only", files: []string{".pi/extensions/soho-inbound.ts"}},
		{name: "all three", files: []string{".claude/settings.local.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := t.TempDir()
			f := updateFixtureServer(t, "v0.3.1")
			env := f.env(t, home)
			env["PATH"] = filepath.Dir(gitBin) + string(os.PathListSeparator) + env["PATH"]
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command(gitBin, args...)
				cmd.Env = env.List()
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			git("init", "-q", root)
			write := func(rel, text string) {
				t.Helper()
				p := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(".agents/soho.conf", "setup_target=local\n")
			before := map[string]string{}
			for _, rel := range tc.files {
				switch rel {
				case ".claude/settings.local.json", ".codex/hooks.json":
					before[rel] = "{\"hooks\":{}}\n"
				default:
					before[rel] = setuptext.PiInboundExtension() + "\n// stale\n"
				}
				write(rel, before[rel])
			}
			git("-C", root, "add", "-A")
			skillDir := filepath.Join(home, ".agents", "skills", "soho")
			if err := os.MkdirAll(skillDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("stale skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			setBuildVersion(t, "v0.3.1")
			setSelfExecutable(t, filepath.Join(t.TempDir(), installBinaryName()))
			planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
			if planCode != 0 {
				t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
			}
			hooks := updateHooksRow(t, planOut)
			assertRowSkipsTracked(t, "plan", hooks, tc.files)
			if len(tc.files) == 3 && !strings.Contains(hooks, "unchanged") {
				t.Fatalf("every tracked stale file is skipped, so the row must be unchanged: %q", hooks)
			}
			code, out, errOut := runUpdateIn(t, root, env, "--all", "--project")
			if code != 0 {
				t.Fatalf("update failed: code=%d stderr=%q", code, errOut)
			}
			for _, rel := range tc.files {
				if !strings.Contains(out, filepath.FromSlash(rel)+" is tracked; --local leaves it as is") {
					t.Fatalf("apply did not print the writer's tracked note for %s:\n%s", rel, out)
				}
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != before[rel] {
					t.Fatalf("apply rewrote the tracked file %s: %q", rel, data)
				}
			}
			if applyRow := updateHooksRow(t, out); !strings.Contains(applyRow, "unchanged") {
				t.Fatalf("the apply table hooks row does not report the skipped tracked files as unchanged: %q", applyRow)
			}
			planCode, planOut, planErr = runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
			if planCode != 0 {
				t.Fatalf("post-apply plan failed: code=%d stderr=%q", planCode, planErr)
			}
			assertRowSkipsTracked(t, "post-apply plan", updateHooksRow(t, planOut), tc.files)
		})
	}
}

// assertRowSkipsTracked proves a hooks row never lists a tracked file as
// one the refresh would change. An unchanged row names the selected
// settings file it read (the wording it has always had); what it must
// never do is state differs with a tracked file in the changed list.
func assertRowSkipsTracked(t *testing.T, stage, row string, tracked []string) {
	t.Helper()
	if !strings.Contains(row, "differs") {
		return
	}
	for _, rel := range tracked {
		if strings.Contains(row, filepath.FromSlash(rel)) {
			t.Fatalf("the %s hooks row lists the tracked file %s as changed: %q", stage, rel, row)
		}
	}
}
