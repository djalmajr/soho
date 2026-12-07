package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// openCodeTabsMarker is the fragment every line of this check carries.
const openCodeTabsMarker = "may ignore OPENCODE_CLI_CONFIG_CONTENT"

// openCodeTabsFixture builds the DoctorCheck environment this check runs
// in: one role whose kind is opencode sits in SOHO_ROLES, the lanes are off,
// a fake opencode (when installExe) lives in bin with the given rules and a
// temporary XDG_CONFIG_HOME is in place. cliJSON is written to
// <XDG_CONFIG_HOME>/opencode/cli.json when non-empty. It returns the env,
// the project root and the cli.json path the check reads.
func openCodeTabsFixture(t *testing.T, installExe bool, rules []fakecli.Rule, cliJSON string) (platform.Env, string, string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	roles := filepath.Join(root, "roles")
	for _, dir := range []string{bin, roles} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\nkind: opencode\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if installExe {
		if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
			t.Fatal(err)
		}
	}
	xdg := filepath.Join(root, "xdg")
	env := platform.Env{
		"HOME":                root,
		"USERPROFILE":         root,
		"PATH":                bin,
		"SOHO_DIR":            filepath.Join(root, "state"),
		"SOHO_ROLES":          roles,
		"SOHO_LANES":          "off",
		"SOHO_SKILL_DIR":      root,
		"SOHO_FAKECLI_CONFIG": bin,
		"XDG_CONFIG_HOME":     xdg,
	}
	cliPath := filepath.Join(xdg, "opencode", "cli.json")
	if cliJSON != "" {
		if err := os.MkdirAll(filepath.Dir(cliPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cliPath, []byte(cliJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return env, root, cliPath
}

// openCodeTabsCtx is the doctor config with the transport key at value, or
// absent when value is "" (the default, legacy transport).
func openCodeTabsCtx(transport string) *core.Config {
	entries := map[string]core.ConfigEntry{}
	if transport != "" {
		entries["transport"] = core.ConfigEntry{Value: transport}
	}
	return &core.Config{Entries: entries}
}

// openCodeTabsLines returns the doctor lines carrying the tabs warning.
func openCodeTabsLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, openCodeTabsMarker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// openCodeTabsCalls is how many times the fake opencode in bin ran; a
// missing calls log is zero.
func openCodeTabsCalls(t *testing.T, root string) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(root, "bin", "opencode.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read opencode calls: %v", err)
	}
	return len(calls)
}

// TestDoctorOpenCodeTabsOffModeNeverWarns: cli.json with tabs.mode off
// never warns, whatever the installed version is, and the doctor does not
// even probe it.
func TestDoctorOpenCodeTabsOffModeNeverWarns(t *testing.T) {
	for _, tc := range []struct{ name, version string }{
		{"old version", "opencode v2.0.0\n"},
		{"verified version", "opencode v2.4.5\n"},
		{"unreadable version", "not a version\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
				{Argv: []string{"--version"}, Stdout: tc.version},
			}, `{"tabs":{"mode":"off"}}`)
			var out strings.Builder
			DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
			if lines := openCodeTabsLines(out.String()); len(lines) != 0 {
				t.Fatalf("tabs warning printed for mode off: %v", lines)
			}
			if n := openCodeTabsCalls(t, root); n != 0 {
				t.Fatalf("opencode probes = %d, want 0 with mode off", n)
			}
		})
	}
}

// TestDoctorOpenCodeTabsWarnsOldVersionAutoMode: no cli.json and an opencode
// older than the verified version warns one line with the effective mode
// auto and the exact path to set.
func TestDoctorOpenCodeTabsWarnsOldVersionAutoMode(t *testing.T) {
	env, root, cliPath := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.4.4\n"},
	}, "")
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("tabs lines = %d, want 1: %s", len(lines), out.String())
	}
	want := `warn   opencode 2.4.4 may ignore OPENCODE_CLI_CONFIG_CONTENT (verified from 2.4.5) and cli.json tabs.mode is auto: workers on Core may leave TUI tabs; upgrade opencode or set {"tabs":{"mode":"off"}} in ` + cliPath
	if lines[0] != want {
		t.Fatalf("line = %q,\nwant      %q", lines[0], want)
	}
	if cliPath != filepath.Join(root, "xdg", "opencode", "cli.json") {
		t.Fatalf("cli.json path = %q, want the XDG_CONFIG_HOME one", cliPath)
	}
	if n := openCodeTabsCalls(t, root); n != 1 {
		t.Fatalf("opencode calls = %d, want 1 (the version probe)", n)
	}
}

// TestDoctorOpenCodeTabsWarnsLegacyEnabledOn: the legacy tabs.enabled
// boolean resolves like opencode resolves it (true is "on") and an opencode
// older than the verified version warns with that mode.
func TestDoctorOpenCodeTabsWarnsLegacyEnabledOn(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.0.0\n"},
	}, `{"tabs":{"enabled":true}}`)
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 || !strings.Contains(lines[0], "opencode 2.0.0 may ignore") || !strings.Contains(lines[0], "tabs.mode is on:") {
		t.Fatalf("tabs lines = %q, want one line with mode on", lines)
	}
}

// TestDoctorOpenCodeTabsInvalidJSONModeIsAuto: an unreadable or invalid
// cli.json resolves the effective mode to auto.
func TestDoctorOpenCodeTabsInvalidJSONModeIsAuto(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.4.4\n"},
	}, `{"tabs":`)
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 || !strings.Contains(lines[0], "tabs.mode is auto:") {
		t.Fatalf("tabs lines = %q, want one line with mode auto", lines)
	}
}

// TestDoctorOpenCodeTabsVerifiedVersionSilent: an opencode at or above the
// verified version never warns, because the injected variable is honored.
func TestDoctorOpenCodeTabsVerifiedVersionSilent(t *testing.T) {
	for _, tc := range []struct{ name, version string }{
		{"exactly 2.4.5", "opencode v2.4.5\n"},
		{"newer 2.5.1", "opencode v2.5.1\n"},
		{"major jump 3.0.0", "3.0.0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
				{Argv: []string{"--version"}, Stdout: tc.version},
			}, `{"tabs":{"mode":"on"}}`)
			var out strings.Builder
			DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
			if lines := openCodeTabsLines(out.String()); len(lines) != 0 {
				t.Fatalf("tabs warning printed for version %q: %v", tc.version, lines)
			}
			if n := openCodeTabsCalls(t, root); n != 1 {
				t.Fatalf("opencode calls = %d, want 1 (the version probe)", n)
			}
		})
	}
}

// TestDoctorOpenCodeTabsUnreadableVersionWarnsUnknown: a version probe that
// fails or carries no dotted triple warns with "unknown".
func TestDoctorOpenCodeTabsUnreadableVersionWarnsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules []fakecli.Rule
	}{
		{"nonzero exit", []fakecli.Rule{{Argv: []string{"--version"}, Code: 1, Stderr: "boom\n"}}},
		{"no version in output", []fakecli.Rule{{Argv: []string{"--version"}, Stdout: "opencode (dev)\n"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, _ := openCodeTabsFixture(t, true, tc.rules, "")
			var out strings.Builder
			DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
			lines := openCodeTabsLines(out.String())
			if len(lines) != 1 || !strings.Contains(lines[0], "opencode unknown may ignore") || !strings.Contains(lines[0], "tabs.mode is auto:") {
				t.Fatalf("tabs lines = %q, want one line with unknown and mode auto", lines)
			}
		})
	}
}

// TestDoctorOpenCodeTabsLegacyTransportSilent: the legacy transport (the key
// absent, and transport=herdr set explicitly) never warns and never probes
// the executable.
func TestDoctorOpenCodeTabsLegacyTransportSilent(t *testing.T) {
	for _, tc := range []struct{ name, key string }{
		{"absent transport key", ""},
		{"explicit transport=herdr", "herdr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
				{Argv: []string{"--version"}, Stdout: "opencode v2.0.0\n"},
			}, "")
			var out strings.Builder
			DoctorCheck(openCodeTabsCtx(tc.key), env, root, &out)
			if lines := openCodeTabsLines(out.String()); len(lines) != 0 {
				t.Fatalf("tabs warning printed on the legacy transport: %v", lines)
			}
			if n := openCodeTabsCalls(t, root); n != 0 {
				t.Fatalf("opencode probes = %d, want 0 on the legacy transport", n)
			}
		})
	}
}

// TestDoctorOpenCodeTabsMissingExecutableSilent: without the opencode
// executable in PATH this check stays silent (the existing kind check owns
// the missing-executable warning).
func TestDoctorOpenCodeTabsMissingExecutableSilent(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, false, nil, "")
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	if lines := openCodeTabsLines(out.String()); len(lines) != 0 {
		t.Fatalf("tabs warning printed without the executable: %v", lines)
	}
}

// TestDoctorOpenCodeTabsHomeConfigFallback: without XDG_CONFIG_HOME the
// check reads ~/.config/opencode/cli.json (the same home resolution
// internal/kinds/ownproviders.go applies to opencode.json) and names that
// path in the warning.
func TestDoctorOpenCodeTabsHomeConfigFallback(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.4.4\n"},
	}, "")
	delete(env, "XDG_CONFIG_HOME")
	homeCLI := filepath.Join(root, ".config", "opencode", "cli.json")
	if err := os.MkdirAll(filepath.Dir(homeCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeCLI, []byte(`{"tabs":{"mode":"on"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("tabs lines = %d, want 1: %s", len(lines), out.String())
	}
	want := `warn   opencode 2.4.4 may ignore OPENCODE_CLI_CONFIG_CONTENT (verified from 2.4.5) and cli.json tabs.mode is on: workers on Core may leave TUI tabs; upgrade opencode or set {"tabs":{"mode":"off"}} in ` + homeCLI
	if lines[0] != want {
		t.Fatalf("line = %q,\nwant      %q", lines[0], want)
	}
}

// TestOpenCodeTabsModeTable pins the effective-mode table: the legacy
// tabs.enabled decides only when the mode key is absent; a mode the cli.json
// schema does not admit (any other value or type, the empty string included)
// reads as auto and never falls through to the legacy key. Any known tabs
// field with an out-of-schema type (enabled of a non-boolean type included)
// invalidates the whole document, so the effective mode reads as auto even
// when the other known field is valid; unknown tabs fields change nothing.
func TestOpenCodeTabsModeTable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cliJSON string
		want    string
	}{
		// Mode absent: the legacy enabled key decides, as today.
		{"absent mode, enabled true", `{"tabs":{"enabled":true}}`, "on"},
		{"absent mode, enabled false", `{"tabs":{"enabled":false}}`, "off"},
		{"absent mode, enabled absent", `{"tabs":{}}`, "auto"},
		// The sweep class: an out-of-schema enabled also reads as auto —
		// the same answer the absent key gives, so nothing leaks.
		{"absent mode, enabled wrong type", `{"tabs":{"enabled":"true"}}`, "auto"},
		// Mode present with a schema value.
		{"mode auto", `{"tabs":{"mode":"auto"}}`, "auto"},
		{"mode on", `{"tabs":{"mode":"on"}}`, "on"},
		{"mode off", `{"tabs":{"mode":"off"}}`, "off"},
		// Mode present with an unexpected value or type: auto, ignoring
		// enabled even when it would say off.
		{"mode false boolean", `{"tabs":{"mode":false,"enabled":false}}`, "auto"},
		{"mode 23 number", `{"tabs":{"mode":23,"enabled":false}}`, "auto"},
		{"mode empty string", `{"tabs":{"mode":"","enabled":false}}`, "auto"},
		{"mode OFF wrong case", `{"tabs":{"mode":"OFF","enabled":false}}`, "auto"},
		// A known field with an out-of-schema type invalidates the whole
		// document even when the other known field is valid: enabled of a
		// non-boolean type reads as auto whatever the mode says.
		{"mode off with enabled string", `{"tabs":{"mode":"off","enabled":"false"}}`, "auto"},
		{"mode off with enabled number", `{"tabs":{"mode":"off","enabled":0}}`, "auto"},
		{"mode on with enabled null", `{"tabs":{"mode":"on","enabled":null}}`, "auto"},
		// Control: both known fields valid keep mode winning.
		{"mode off with enabled false", `{"tabs":{"mode":"off","enabled":false}}`, "off"},
		{"mode on with enabled true", `{"tabs":{"mode":"on","enabled":true}}`, "on"},
		// mode of the wrong type on its own reads as auto.
		{"mode 1 number alone", `{"tabs":{"mode":1}}`, "auto"},
		// Unknown tabs fields change nothing, valid values or not.
		{"unknown field with mode off", `{"tabs":{"mode":"off","future":true}}`, "off"},
		{"unknown field wrong type with mode on", `{"tabs":{"mode":"on","theme":123}}`, "on"},
		{"unknown field only", `{"tabs":{"theme":"x"}}`, "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cli.json")
			if err := os.WriteFile(path, []byte(tc.cliJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := openCodeTabsMode(path); got != tc.want {
				t.Fatalf("openCodeTabsMode(%s) = %q, want %q", tc.cliJSON, got, tc.want)
			}
		})
	}
}

// TestDoctorOpenCodeTabsWarnsInvalidModeWithLegacyOff is the warning-level
// proof of the fix: an out-of-schema tabs.mode invalidates the cli.json
// document, so the effective mode reads as auto even with the legacy
// enabled:false, and an opencode older than the verified version warns.
func TestDoctorOpenCodeTabsWarnsInvalidModeWithLegacyOff(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.4.4\n"},
	}, `{"tabs":{"mode":false,"enabled":false}}`)
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("tabs lines = %d, want 1: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "opencode 2.4.4 may ignore") || !strings.Contains(lines[0], "tabs.mode is auto:") {
		t.Fatalf("line = %q, want mode auto", lines[0])
	}
}

// TestDoctorOpenCodeTabsWarnsInvalidEnabledWithModeOff is the warning-level
// proof of the enabled fix: tabs.enabled of a non-boolean type invalidates
// the cli.json document even with a valid tabs.mode off, so the effective
// mode reads as auto and an opencode older than the verified version warns
// with the existing auto message.
func TestDoctorOpenCodeTabsWarnsInvalidEnabledWithModeOff(t *testing.T) {
	env, root, _ := openCodeTabsFixture(t, true, []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "opencode v2.4.4\n"},
	}, `{"tabs":{"mode":"off","enabled":"false"}}`)
	var out strings.Builder
	DoctorCheck(openCodeTabsCtx("hc"), env, root, &out)
	lines := openCodeTabsLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("tabs lines = %d, want 1: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "opencode 2.4.4 may ignore") || !strings.Contains(lines[0], "tabs.mode is auto:") {
		t.Fatalf("line = %q, want mode auto", lines[0])
	}
}
