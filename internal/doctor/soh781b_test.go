package doctor

// SOH-781 stage b tests: the VALIDATION.md worker PATH check. Every test
// names the card so the acceptance -run selects it, and every test is
// hermetic: HOME, USERPROFILE, XDG_CONFIG_HOME, TMPDIR and PATH point at the
// fixture, the state dir lives outside the project root, and the Core PATH
// probe is a replaced stub — no test reads or writes the real state dir, a
// real Herdr/Core or a real repository outside t.TempDir().

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

const (
	// soh781WarnPrefix and soh781WarnSuffix are the exact warning text of
	// decision 1, around the layer name and the program.
	soh781WarnPrefix = "warn   doctor: VALIDATION.md layer "
	soh781WarnSuffix = ", which is not on the worker PATH; add its directory to worker.path_prepend"
	// soh781UnavailableLine is the exact single line of decision 2.
	soh781UnavailableLine = "warn   doctor: worker PATH unavailable; VALIDATION.md programs not checked"
)

// soh781Warn builds the exact expected warning line.
func soh781Warn(layer, program string) string {
	return soh781WarnPrefix + "'" + layer + "' runs '" + program + "'" + soh781WarnSuffix + "\n"
}

// soh781bFixture builds the hermetic env and the project root: HOME,
// USERPROFILE, XDG_CONFIG_HOME and TMPDIR inside the root, PATH at a bin
// directory of the root returned as the tool fixture dir.
func soh781bFixture(t *testing.T) (platform.Env, string, string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	xdg := filepath.Join(home, ".config")
	tmp := filepath.Join(root, "tmp")
	for _, dir := range []string{bin, home, xdg, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": xdg,
		"TMPDIR":          tmp,
		"PATH":            bin,
		// SOH-805: the fixture PATHEXT the Windows stub programs carry an
		// extension from; inert on other platforms, where the lookup never
		// reads it.
		"PATHEXT": soh781bFixturePathExt,
	}
	return env, root, bin
}

// soh781bWriteValidation writes the project's VALIDATION.md.
func soh781bWriteValidation(t *testing.T, root, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "VALIDATION.md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh781bFixturePathExt is the PATHEXT the doctor fixtures carry (SOH-805):
// the Windows win32 lookup tries the PATHEXT extensions and discards the
// extensionless candidate, so a stub program looked up by its bare name only
// resolves when it carries one of these extensions.
const soh781bFixturePathExt = ".EXE"

// soh781bStubName returns the file name of a stub program the check finds on
// the worker PATH (SOH-805): on Windows the stub carries the fixture PATHEXT
// extension (go.exe); on other platforms the name is unchanged and the tests
// keep their current assertions. A name that already carries an extension
// keeps it — those stubs are referenced by their literal path and never
// looked up.
func soh781bStubName(name string) string {
	if runtime.GOOS != "windows" || filepath.Ext(name) != "" {
		return name
	}
	return name + strings.ToLower(soh781bFixturePathExt)
}

// soh781bTool creates an executable file named name inside dir — carrying the
// fixture program extension on Windows (SOH-805) — and returns its path.
func soh781bTool(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, soh781bStubName(name))
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// soh781bRun calls the check directly and returns its output.
func soh781bRun(t *testing.T, ctx *core.Config, env platform.Env, cwd string) string {
	t.Helper()
	var out strings.Builder
	doctorValidationPath(ctx, env, cwd, &Say{Out: &out})
	return out.String()
}

// stubWorkerCorePath replaces the Core PATH probe for one test and counts
// its calls through *calls when non-nil.
func stubWorkerCorePath(t *testing.T, path string, ok bool, calls *int) {
	t.Helper()
	old := workerCorePathProbe
	workerCorePathProbe = func(platform.Env) (string, bool) {
		if calls != nil {
			*calls++
		}
		return path, ok
	}
	t.Cleanup(func() { workerCorePathProbe = old })
}

// soh781bEmptyConfig is the empty config layer set the direct-call tests
// start from.
func soh781bEmptyConfig() *core.Config {
	return &core.Config{Entries: map[string]core.ConfigEntry{}}
}

// TestSoh781MissingProgramWarnsExactText covers E1: a missing program warns
// with the exact text; a present program, an assignment prefix, a builtin
// and a "/"-path that exists stay silent. The legacy transport resolves
// against the caller's PATH and never probes the Core (decision 2).
func TestSoh781MissingProgramWarnsExactText(t *testing.T) {
	env, root, bin := soh781bFixture(t)
	soh781bTool(t, bin, "soh781-present-tool")
	pathTool := filepath.ToSlash(soh781bTool(t, root, "soh781-path-tool"))
	soh781bWriteValidation(t, root, "## Test layers\n"+
		"- unit: `soh781-missing-tool test`\n"+
		"- integration: `soh781-present-tool`\n"+
		"- contract: `SOHO_FIXTURE=1 soh781-present-tool`\n"+
		"- e2e: `cd "+filepath.ToSlash(root)+"`\n"+
		"- mutation: `true`\n"+
		"- design: `"+pathTool+"`\n")
	calls := 0
	stubWorkerCorePath(t, "", false, &calls)
	got := soh781bRun(t, soh781bEmptyConfig(), env, root)
	if calls != 0 {
		t.Fatalf("the legacy transport probed the Core %d times, want 0", calls)
	}
	want := soh781Warn("unit", "soh781-missing-tool")
	if got != want {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

// TestSoh781WrapperTokensAndDedupe covers the first-program-token rules of
// decision 1 beyond E1: the env/exec/sudo wrappers and their assignment
// prefixes are skipped, a missing "/"-path warns as written, one warning per
// missing program keeps the first layer's name, and a command with no
// program token stays silent.
func TestSoh781WrapperTokensAndDedupe(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n"+
		"- unit: `env SOHO_X=1 soh781-absent-alpha`\n"+
		"- integration: `exec soh781-absent-alpha`\n"+
		"- contract: `sudo soh781-absent-beta`\n"+
		"- e2e: `/nonexistent/soh781-path-tool`\n"+
		"- mutation: `soh781-absent-alpha`\n"+
		"- design: `env SOHO_X=1`\n")
	got := soh781bRun(t, soh781bEmptyConfig(), env, root)
	want := soh781Warn("unit", "soh781-absent-alpha") +
		soh781Warn("contract", "soh781-absent-beta") +
		soh781Warn("e2e", "/nonexistent/soh781-path-tool")
	if got != want {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

// TestSoh781BuiltinFirstTokenEndsScan covers correction round decision 5: a
// command whose first program token is a shell builtin is not checked and
// draws no warning — `echo ok` is silent, and the operand after the builtin
// is never looked up. The operand rows are the discriminating case: under a
// scan that skips the builtin and continues, they warn about the operand.
func TestSoh781BuiltinFirstTokenEndsScan(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n"+
		"- unit: `echo ok`\n"+
		"- integration: `echo soh781-operand-tool ok`\n"+
		"- contract: `env echo soh781-env-operand`\n"+
		"- e2e: `cd "+filepath.ToSlash(root)+"`\n"+
		"- mutation: `[ -f "+filepath.ToSlash(root)+"/VALIDATION.md ]`\n")
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("builtin lines = %q, want none", got)
	}
}

// TestSoh781PathPrependMakesProgramSilent covers E2: under transport=hc the
// worker PATH is the probed Core PATH with worker.path_prepend in front; a
// program found only in a prepend directory is silent, and without the key
// the same program warns. Both config layers carry the key, ~/ expands
// against the caller's HOME the way stage a expands it at spawn, and a
// relative entry is skipped (the spawn refuses it with its own exit-2 line).
func TestSoh781PathPrependMakesProgramSilent(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `soh781-prepended-tool test`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	env["SOHO_TRANSPORT"] = "hc"
	prepend := filepath.Join(root, "prepend")
	if err := os.MkdirAll(prepend, 0o700); err != nil {
		t.Fatal(err)
	}
	soh781bTool(t, prepend, "soh781-prepended-tool")

	// Control: no key — the Core PATH carries no such program, the check
	// warns and the probe ran exactly once.
	calls := 0
	stubWorkerCorePath(t, "/usr/bin:/bin", true, &calls)
	got := soh781bRun(t, soh781bEmptyConfig(), env, root)
	want := soh781Warn("unit", "soh781-prepended-tool")
	if got != want {
		t.Fatalf("control lines = %q, want %q", got, want)
	}
	if calls != 1 {
		t.Fatalf("the hc transport probed the Core %d times, want 1", calls)
	}

	// The environment layer: SOHO_WORKER_PATH_PREPEND makes it silent.
	env["SOHO_WORKER_PATH_PREPEND"] = prepend
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("env-layer prepend lines = %q, want none", got)
	}

	// The config layer: worker.path_prepend makes it silent.
	delete(env, "SOHO_WORKER_PATH_PREPEND")
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{"worker_path_prepend": {Value: prepend}}}
	if got := soh781bRun(t, ctx, env, root); got != "" {
		t.Fatalf("config-layer prepend lines = %q, want none", got)
	}

	// ~/ expands against the caller's HOME.
	homePrepend := filepath.Join(env.Get("HOME"), "soh781-home-prepend")
	if err := os.MkdirAll(homePrepend, 0o700); err != nil {
		t.Fatal(err)
	}
	soh781bTool(t, homePrepend, "soh781-prepended-tool")
	env["SOHO_WORKER_PATH_PREPEND"] = "~/soh781-home-prepend"
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("home-prepended lines = %q, want none", got)
	}

	// A relative entry is skipped: the program is missing again.
	env["SOHO_WORKER_PATH_PREPEND"] = "soh781-relative-prepend"
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != want {
		t.Fatalf("relative-entry lines = %q, want %q", got, want)
	}
}

// TestSoh781PathPrependSplitsOnListSeparator covers SOH-805:
// worker.path_prepend splits on the platform list separator, not on ":" only
// — a ":"-only split breaks a Windows ";"-separated value, leaving a
// "C:\bin"-style entry non-absolute and silently skipped. The two-entry
// value is built with filepath.ListSeparator and the program sits in the
// second entry, which only the separator-aware split reaches; under a
// ":"-only split on Windows both entries drop and the program warns again.
func TestSoh781PathPrependSplitsOnListSeparator(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `soh781-second-tool test`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	env["SOHO_TRANSPORT"] = "hc"
	first := filepath.Join(root, "soh781-first-prepend")
	second := filepath.Join(root, "soh781-second-prepend")
	for _, dir := range []string{first, second} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	soh781bTool(t, first, "soh781-first-tool")
	soh781bTool(t, second, "soh781-second-tool")
	stubWorkerCorePath(t, "/usr/bin:/bin", true, nil)

	// Control: without the key the Core PATH carries no such program and the
	// check warns.
	got := soh781bRun(t, soh781bEmptyConfig(), env, root)
	want := soh781Warn("unit", "soh781-second-tool")
	if got != want {
		t.Fatalf("control lines = %q, want %q", got, want)
	}

	// The two-entry value: the split reaches the second entry, where the
	// program sits, and the check stays silent.
	value := first + string(filepath.ListSeparator) + second
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{"worker_path_prepend": {Value: value}}}
	if got := soh781bRun(t, ctx, env, root); got != "" {
		t.Fatalf("two-entry prepend lines = %q, want none", got)
	}
}

// TestSoh781SplitPathPrepend covers the SOH-805 correction F1: the list
// split takes its separator as a parameter, and both ';' and ':' are pinned
// on every host, so a colon-only split mutant dies on darwin and linux too.
// The fixtures are absolute on the running host — drive-letter paths on
// Windows — so the expected entries never depend on the platform, and the
// Windows drive-letter case is the F1.2 fixture there.
func TestSoh781SplitPathPrepend(t *testing.T) {
	root := t.TempDir()
	abs := func(name string) string {
		if runtime.GOOS == "windows" {
			return `C:\soh781\` + name
		}
		return string(filepath.Separator) + "soh781" + string(filepath.Separator) + name
	}
	// colonFree is absolute with no colon on every host — a UNC path on
	// Windows — so the ':' separator case never splits a drive letter.
	colonFree := func(name string) string {
		if runtime.GOOS == "windows" {
			return `\\soh781\share\` + name
		}
		return abs(name)
	}
	tests := []struct {
		name  string
		sep   rune
		value string
		want  []string
	}{
		// F1.1: ';' splits the value into two entries.
		{"F1.1_semicolon_split_two_entries", ';', abs("a") + ";" + abs("b"), []string{abs("a"), abs("b")}},
		// ':' splits too when it is the separator, on every host.
		{"F1.1_colon_split_two_entries", ':', colonFree("a") + ":" + colonFree("b"), []string{colonFree("a"), colonFree("b")}},
		// F1.2: with ';' the separator ':' does not split — the whole value
		// stays one entry (a Windows drive letter survives it).
		{"F1.2_colon_not_split_on_semicolon", ';', abs("a") + ":" + abs("b"), []string{abs("a") + ":" + abs("b")}},
		// F1.3: empty entries are dropped, a trailing separator included.
		{"F1.3_empty_entries_dropped", ';', abs("a") + ";;" + abs("b") + ";", []string{abs("a"), abs("b")}},
		{"F1.3_empty_value_no_entries", ';', "", []string{}},
		// Boundary: a relative entry is skipped, the absolute one kept.
		{"boundary_relative_entry_skipped", ';', "soh781-rel;" + abs("b"), []string{abs("b")}},
		// Boundary: ~/ expands against the caller home.
		{"boundary_tilde_expands_against_home", ';', "~/soh781-tools;" + abs("b"), []string{filepath.Join(root, "soh781-tools"), abs("b")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := splitPathPrepend(tt.value, tt.sep, root)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("splitPathPrepend(%q, %q) = %q, want %q", tt.value, tt.sep, got, tt.want)
			}
		})
	}
}

// TestSoh781UnavailablePathPrintsSingleLine covers E3: when the worker PATH
// cannot be obtained — the Core probe fails or returns nothing under hc, an
// empty PATH on the legacy transport — one line prints and no program is
// checked.
func TestSoh781UnavailablePathPrintsSingleLine(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `soh781-any-tool test`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")

	// hc, the probe fails: one line, no program warning.
	env["SOHO_TRANSPORT"] = "hc"
	stubWorkerCorePath(t, "", false, nil)
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != soh781UnavailableLine+"\n" {
		t.Fatalf("probe-failure lines = %q, want %q", got, soh781UnavailableLine+"\n")
	}

	// hc, the probe exits 0 with an empty PATH: the same single line.
	stubWorkerCorePath(t, "", true, nil)
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != soh781UnavailableLine+"\n" {
		t.Fatalf("empty-Core-PATH lines = %q, want %q", got, soh781UnavailableLine+"\n")
	}

	// legacy, an empty PATH: the same single line.
	delete(env, "SOHO_TRANSPORT")
	env["PATH"] = ""
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != soh781UnavailableLine+"\n" {
		t.Fatalf("empty-caller-PATH lines = %q, want %q", got, soh781UnavailableLine+"\n")
	}
}

// TestSoh781NoValidationPrintsNothing covers E3: no VALIDATION.md, no
// command layer and a template-only command layer print nothing — even
// under hc with a failing probe, which proves the file read precedes the
// worker PATH computation.
func TestSoh781NoValidationPrintsNothing(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	env["SOHO_TRANSPORT"] = "hc"
	calls := 0
	stubWorkerCorePath(t, "", false, &calls)

	// No VALIDATION.md at all.
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("absent file lines = %q, want none", got)
	}
	// A file without command layers.
	soh781bWriteValidation(t, root, "## Test layers\n- unit: n/a: none\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("no-command-layer lines = %q, want none", got)
	}
	// A file whose only command layer is still the template placeholder.
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `<command>`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("placeholder lines = %q, want none", got)
	}
	if calls != 0 {
		t.Fatalf("the check computed the worker PATH %d times without a command layer, want 0", calls)
	}
}

// TestSoh781SilentUnderSetupTargetLocal covers correction round decision 6:
// under setup_target=local the new check is silent too, following the other
// VALIDATION.md checks — no program warning on the legacy transport and no
// unavailable line under hc with a failing probe, which also proves the gate
// precedes the worker PATH computation. The control is the same root without
// the key.
func TestSoh781SilentUnderSetupTargetLocal(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `soh781-any-tool test`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	want := soh781Warn("unit", "soh781-any-tool")

	// legacy: the missing program would warn without the key.
	env["SOHO_SETUP_TARGET"] = "local"
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("setup_target=local lines = %q, want none", got)
	}

	// hc, the probe fails: still silent — the unavailable line stays quiet.
	env["SOHO_TRANSPORT"] = "hc"
	calls := 0
	stubWorkerCorePath(t, "", false, &calls)
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("setup_target=local hc lines = %q, want none", got)
	}
	if calls != 0 {
		t.Fatalf("the local gate computed the worker PATH %d times, want 0", calls)
	}

	// Control: without the key, the same root warns.
	delete(env, "SOHO_TRANSPORT")
	delete(env, "SOHO_SETUP_TARGET")
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != want {
		t.Fatalf("control lines = %q, want %q", got, want)
	}
}

// soh781bGitRoot returns a fresh temporary root that is a git repository:
// platform.ProjectRoot resolves the fixture root through git, and git
// reports the resolved spelling on macOS, so the root is returned resolved.
// The init runs under the hermetic git environment.
func soh781bGitRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved // git reports the resolved spelling on macOS
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required for the project root test: %v", err)
	}
	cmd := exec.Command(git, "init", "-q", root)
	cmd.Env = testutil.HermeticGitEnv(testutil.CleanEnv(t))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %s: %v", out, err)
	}
	return root
}

// TestSoh781RelativeProgramResolvesAgainstProjectRoot covers review F1: a
// program token with a path separator that is not absolute resolves against
// the project root, never against the process cwd. The check runs with the
// process cwd in a subdirectory of the root — the way `soho doctor` from a
// subdirectory was probed: the existing ./scripts/check.sh stays silent and
// the missing ./scripts/soh781-absent-tool still warns. The old cwd stat
// warned for the existing script from the subdirectory.
func TestSoh781RelativeProgramResolvesAgainstProjectRoot(t *testing.T) {
	root := soh781bGitRoot(t)
	bin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	xdg := filepath.Join(home, ".config")
	tmp := filepath.Join(root, "tmp")
	scripts := filepath.Join(root, "scripts")
	sub := filepath.Join(root, "sub")
	for _, dir := range []string{bin, home, xdg, tmp, scripts, sub} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	soh781bTool(t, scripts, "check.sh")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git is required for the project root test: %v", err)
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": xdg,
		"TMPDIR":          tmp,
		// ProjectRoot resolves the root through git, so git must sit on the
		// fixture PATH beside the tool directory.
		"PATH": bin + string(filepath.ListSeparator) + filepath.Dir(git),
	}
	soh781bWriteValidation(t, root, "## Test layers\n"+
		"- unit: `./scripts/check.sh`\n"+
		"- integration: `./scripts/soh781-absent-tool`\n"+
		"- contract: n/a: none\n"+
		"- e2e: n/a: none\n"+
		"- mutation: n/a: none\n")
	// The process cwd is a subdirectory of the root: the check must resolve
	// the relative tokens against the project root, not against it.
	t.Chdir(sub)
	got := soh781bRun(t, soh781bEmptyConfig(), env, sub)
	want := soh781Warn("integration", "./scripts/soh781-absent-tool")
	if got != want {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

// TestSoh781ShellExpandedTokensStaySilent covers the review F1 variants and
// SOH-798: a token the shell would expand — one starting with "$" or "~" —
// is never looked up, with or without a "/", and draws no warning, because
// the literal token proves nothing about the expansion. No file exists for
// any of these tokens: a check that stat'd or looked up the literal token
// would warn for every variant — the bare ones under a lookup that stayed
// nested in the "/" branch (SOH-798's mutant).
func TestSoh781ShellExpandedTokensStaySilent(t *testing.T) {
	for _, tc := range []struct{ name, command string }{
		{"tilde token", "~/bin/soh781-home-tool x"},
		{"dollar home token", "$HOME/bin/soh781-home-tool x"},
		{"bare dollar token", "$GO test ./..."},
		{"bare tilde token", "~ x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, _ := soh781bFixture(t)
			soh781bWriteValidation(t, root, "## Test layers\n- unit: `"+tc.command+"`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
			if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
				t.Fatalf("lines = %q, want none", got)
			}
		})
	}
}

// TestSoh781OversizeValidationPrintsNothing covers review F2: the 1 MiB
// read bound — a VALIDATION.md above the bound is not parsed, so its command
// layers draw no warning even when they name a missing program. The
// review's M5 mutant (the bound check removed) parses the file and warns
// for the missing program, failing this test.
func TestSoh781OversizeValidationPrintsNothing(t *testing.T) {
	env, root, _ := soh781bFixture(t)
	content := "## Test layers\n" +
		"- unit: `soh781-oversize-tool test`\n" +
		"- integration: n/a: none\n" +
		"- contract: n/a: none\n" +
		"- e2e: n/a: none\n" +
		"- mutation: n/a: none\n" +
		strings.Repeat("s", validationPathReadLimit+1) + "\n"
	if len(content) <= validationPathReadLimit {
		t.Fatalf("fixture size %d does not exceed the read bound %d", len(content), validationPathReadLimit)
	}
	soh781bWriteValidation(t, root, content)
	if got := soh781bRun(t, soh781bEmptyConfig(), env, root); got != "" {
		t.Fatalf("oversize lines = %q, want none", got)
	}
}

// TestSoh781DoctorCheckWiresTheCheck proves the one call site: DoctorCheck
// on a fixture project prints the check's line exactly once, and a retry
// prints the same output (the retry rule of the VALIDATION.md check family).
func TestSoh781DoctorCheckWiresTheCheck(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	soh781bWriteValidation(t, root, "## Test layers\n- unit: `soh781-e2e-absent-tool`\n- integration: n/a: none\n- contract: n/a: none\n- e2e: n/a: none\n- mutation: n/a: none\n")
	env := platform.Env{
		"HOME":           home,
		"USERPROFILE":    home,
		"SOHO_SKILL_DIR": root,
		"PATH":           bin,
		"SOHO_DIR":       t.TempDir(),
	}
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	var first, second strings.Builder
	DoctorCheck(&ctx, env, root, &first)
	DoctorCheck(&ctx, env, root, &second)
	want := soh781Warn("unit", "soh781-e2e-absent-tool")
	if !strings.Contains(first.String(), want) {
		t.Fatalf("the doctor output lacks the check line:\n%s", first.String())
	}
	if n := strings.Count(first.String(), "which is not on the worker PATH"); n != 1 {
		t.Fatalf("worker PATH lines = %d, want 1", n)
	}
	if first.String() != second.String() {
		t.Fatalf("retry differs:\nfirst:\n%s\nsecond:\n%s", first.String(), second.String())
	}
}
