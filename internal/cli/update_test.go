package cli

import (
	"crypto/sha256"
	"encoding/hex"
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
	setSelfExecutable(t, filepath.Join(root, "soho"))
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
	setSelfExecutable(t, filepath.Join(root, "soho"))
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
	want := "soho: soho: SOHO_NOWRITE=1 is read-only: only these invocations run (the plugin's reads): the exact 'doctor', 'roster [--scope workspace|server] [--json]', 'explain', 'config [get <key>]', 'roles [--json]', 'friction' with the read options --since, --level, --command, --agent, --summary, --patterns, --json, 'collect <agent> [--lines N] [--verify]', 'copies', 'procs', 'status [agents...]', 'gc' without --yes, 'collaborate status <assignment> [--json]', 'capabilities --json', 'update --check [--json] [--channel stable|rc]', 'update --plan [--json] [--channel stable|rc] [--version vTAG]'; rejected: update (1 extra argument not allowed) — unset SOHO_NOWRITE to write\n"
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
	setSelfExecutable(t, filepath.Join(t.TempDir(), "soho"))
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
			if strings.Contains(line, "AGENTS.md") || strings.Contains(line, ".claude/settings.json") {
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
		if strings.HasPrefix(line, "  hooks") && strings.Contains(line, ".claude/settings.json") {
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
	setSelfExecutable(t, filepath.Join(t.TempDir(), "soho"))
	planCode, planOut, planErr := runUpdateIn(t, root, env, "--plan", "--version", "v0.3.1")
	if planCode != 0 {
		t.Fatalf("plan failed: code=%d stderr=%q", planCode, planErr)
	}
	for _, line := range strings.Split(planOut, "\n") {
		if strings.HasPrefix(line, "  hooks") {
			if !strings.Contains(line, "differs") {
				t.Fatalf("a missing pi extension does not make the hooks row differs: %q", line)
			}
			if !strings.Contains(line, ".pi/extensions/soho-inbound.ts") {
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
	setSelfExecutable(t, filepath.Join(t.TempDir(), "soho"))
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
