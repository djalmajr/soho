package spawn

// Unit layer (archtest): pure function calls only — no fixtures, no fake
// CLI, no HTTP, no real transport, except
// TestOpenCodeFooterMismatchNeedsStableFooter, which reuses the in-process
// screen stub from opencode_model_integration_test.go. The rest of the
// integration layer lives there.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
)

// TestOpenCodeSessionModelQueryPinsDirectoryAndFloor proves the query the
// check runs: the worker cwd as a quoted IN list (every quote doubled, so a
// hostile path cannot close its own literal), a floor at the launch instant,
// and the oldest matching row. The cwds are literal paths that do not exist,
// so the resolved-candidate branch is deterministically off and no
// filesystem or sqlite3 binary is involved. The database path is checked
// where the CLI gets it: opencode's XDG data dir under the worker env.
func TestOpenCodeSessionModelQueryPinsDirectoryAndFloor(t *testing.T) {
	launched := time.UnixMilli(1700000000123)
	cases := []struct {
		name string
		dir  string
	}{
		{name: "plain", dir: "/repos/acme/app"},
		{name: "hostile quote in path", dir: `/tmp/Jo's/repo`},
		{name: "windows path", dir: `C:\Users\O'Brien\repo`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sql := opencodeSessionModelSQL(tc.dir, launched)
			if !strings.HasPrefix(sql, "SELECT model FROM session_v2 WHERE directory IN (") {
				t.Fatalf("sql=%q, want the session_v2 model select", sql)
			}
			wantDir := strings.ReplaceAll(tc.dir, "'", "''")
			if !strings.Contains(sql, "('"+wantDir+"')") {
				t.Fatalf("sql=%q, want the closed IN list holding the doubled-quote literal for %q", sql, tc.dir)
			}
			if strings.Contains(tc.dir, "'") && strings.Contains(sql, tc.dir+"'") {
				t.Fatalf("sql=%q leaked the raw path closing its own literal", sql)
			}
			if !strings.Contains(sql, ") AND time_created >= 1700000000123") || !strings.Contains(sql, "ORDER BY time_created ASC LIMIT 1;") {
				t.Fatalf("sql=%q, want the launch floor and the oldest row", sql)
			}
		})
	}
	db := filepath.Join(opencodeDataDir(platform.Env{"HOME": "/home/u", "USERPROFILE": "/home/u"}), "opencode", "opencode.db")
	// The layout is specified independently of opencodeDataDir; filepath
	// .Join only renders it with the separator the platform uses (Windows
	// writes the same layout with backslashes).
	if want := filepath.Join("/home/u", ".local", "share", "opencode", "opencode.db"); db != want {
		t.Fatalf("db=%q, want the XDG data db under HOME (%q)", db, want)
	}
}

// TestOpenCodeFooterModelMatches pins the token rule: the footer matches
// only when it holds every token of the requested id AND of the requested
// provider (a request that named no provider compares the id alone), and a
// request with no tokens to compare never matches.
func TestOpenCodeFooterModelMatches(t *testing.T) {
	cases := []struct {
		name, provider, id, footer string
		want                       bool
	}{
		{name: "id and provider present", provider: "testprovider", id: "test-model", footer: "Test Model Testprovider", want: true},
		{name: "provider missing from the footer", provider: "testprovider", id: "test-model", footer: "Test Model", want: false},
		{name: "id token missing", provider: "testprovider", id: "test-model", footer: "DeepSeek V4.1 Flash OpenCode Go", want: false},
		{name: "provider-less request compares the id alone", id: "hy4-flash-free", footer: "Hy4 Flash Free OpenCode Go", want: true},
		{name: "spelled identity normalizes", provider: "testprovider", id: "test-model", footer: "testprovider/test-model", want: true},
		{name: "token-less request never matches", provider: "", id: "-", footer: "Test Model", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := openCodeFooterModelMatches(tc.provider, tc.id, tc.footer); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

// TestParseOpenCodeModelsList pins the reader of the `opencode models`
// output: one provider/model per line, kept in the printed order; blank
// lines and lines without a provider are not models and are skipped.
func TestParseOpenCodeModelsList(t *testing.T) {
	cases := []struct{ name, out, want string }{
		{name: "listed order kept", out: "opencode-go/glm-5.3\nopencode-go/deepseek-v4.1-flash\n", want: "opencode-go/glm-5.3|opencode-go/deepseek-v4.1-flash"},
		{name: "crlf, blanks and padding", out: "a/b\r\n\r\n  c/d  \n\n", want: "a/b|c/d"},
		{name: "provider-less line skipped", out: "opencode models:\nnot-a-model\nx/y\n", want: "x/y"},
		{name: "empty output", out: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(parseOpenCodeModelsList(tc.out), "|"); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// TestOpenCodeModelNotListedMessage pins the refusal line: it names the
// requested model, the worker name, and the models listed for the requested
// provider, or "none" when the provider has none; a request without a
// provider names the whole listing instead.
func TestOpenCodeModelNotListedMessage(t *testing.T) {
	if got := openCodeModelNotListedMessage("soh42-impl", "opencode-go/hy4-flash-free", []string{"opencode-go/deepseek-v4.1-flash", "opencode-go/glm-5.3"}); got != "spawn: opencode does not list the model 'opencode-go/hy4-flash-free' asked for worker 'soh42-impl'; models listed for provider 'opencode-go': opencode-go/deepseek-v4.1-flash, opencode-go/glm-5.3; opencode opens another model silently for a name it does not know, so nothing was opened" {
		t.Fatalf("got %q", got)
	}
	if got := openCodeModelNotListedMessage("writer", "testprovider/x", nil); got != "spawn: opencode does not list the model 'testprovider/x' asked for worker 'writer'; models listed for provider 'testprovider': none; opencode opens another model silently for a name it does not know, so nothing was opened" {
		t.Fatalf("got %q", got)
	}
	if got := openCodeModelNotListedMessage("writer", "solo", []string{"a/b", "c/d"}); got != "spawn: opencode does not list the model 'solo' asked for worker 'writer'; models listed by opencode: a/b, c/d; opencode opens another model silently for a name it does not know, so nothing was opened" {
		t.Fatalf("got %q", got)
	}
}

// TestOpenCodeModelListUnknownMessage pins the continue-warning line: it
// names the requested model, the worker, the reason, and says the effective
// model is still verified after the start.
func TestOpenCodeModelListUnknownMessage(t *testing.T) {
	if got := openCodeModelListUnknownMessage("writer", "testprovider/x", "'opencode models' exited with status 3"); got != "spawn: could not list the models opencode accepts to check the model 'testprovider/x' asked for worker 'writer' ('opencode models' exited with status 3); the spawn continues and the effective model is still verified after the start" {
		t.Fatalf("got %q", got)
	}
}

// TestOpenCodeCatalogFor pins the launch-derived catalog read: legacy (empty
// profile) keeps the bare `models` call in the spawn environment and the
// historical five-second budget; the primary profile forwards the profile's
// standalone server mode, the autoupdate switch and the configuration the
// worker itself gets (never the approval flag), and gets the separate
// cold-start allowance. The separate allowance is tied to the validated
// primary profile's standalone catalog only: another profile, or the primary
// without its private server mode, keeps five seconds.
func TestOpenCodeCatalogFor(t *testing.T) {
	if openCodeModelQueryTimeoutMS != 5000 || openCodeStandaloneCatalogTimeoutMS != 15000 {
		t.Fatalf("catalog budgets = %d/%d, want the 5 s shared and 15 s standalone contracts", openCodeModelQueryTimeoutMS, openCodeStandaloneCatalogTimeoutMS)
	}
	base := platform.Env{
		"HOME":                    "/home/u",
		"PATH":                    "/bin",
		"OPENCODE_CONFIG_CONTENT": `{"ambient":true}`,
		"OPENCODE_CONFIG_DIR":     "/ambient-dir",
	}
	profile := kinds.LaunchProfile{
		Name:      kinds.OpenCodePrimaryProfile,
		ExtraArgs: []string{"--auto", "--standalone"},
		EnvOverrides: map[string]string{
			"OPENCODE_DISABLE_AUTOUPDATE": "1",
			"OPENCODE_CONFIG_CONTENT":     `{"model":"p/m"}`,
			"OPENCODE_CONFIG_DIR":         "/cfg",
		},
	}
	catalog := openCodeCatalogFor(base, profile)
	if got := strings.Join(catalog.args, " "); got != "--standalone" {
		t.Fatalf("catalog args=%q, want only the standalone server mode", got)
	}
	if catalog.env["OPENCODE_CONFIG_CONTENT"] != `{"model":"p/m"}` || catalog.env["OPENCODE_CONFIG_DIR"] != "/cfg" {
		t.Fatalf("catalog env=%v, want the resolved configuration", catalog.env)
	}
	if catalog.env["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
		t.Fatalf("catalog env=%v, want the worker's autoupdate switch", catalog.env)
	}
	if got := openCodeCatalogBudget(catalog); got != openCodeStandaloneCatalogTimeoutMS {
		t.Fatalf("standalone catalog budget=%d, want %d", got, openCodeStandaloneCatalogTimeoutMS)
	}
	if base["OPENCODE_CONFIG_CONTENT"] != `{"ambient":true}` || base["OPENCODE_CONFIG_DIR"] != "/ambient-dir" || base["OPENCODE_DISABLE_AUTOUPDATE"] != "" {
		t.Fatalf("the caller's environment was mutated: %v", base)
	}
	legacy := openCodeCatalogFor(base, kinds.LaunchProfile{})
	if len(legacy.args) != 0 || legacy.env["OPENCODE_CONFIG_CONTENT"] != `{"ambient":true}` {
		t.Fatalf("legacy catalog=%+v, want the bare models call in the unchanged environment", legacy)
	}
	if got := openCodeCatalogBudget(legacy); got != openCodeModelQueryTimeoutMS {
		t.Fatalf("legacy catalog budget=%d, want the historical %d", got, openCodeModelQueryTimeoutMS)
	}
	other := profile
	other.Name = "some-other-profile"
	if got := openCodeCatalogBudget(openCodeCatalogFor(base, other)); got != openCodeModelQueryTimeoutMS {
		t.Fatalf("another profile's standalone catalog budget=%d, want the historical %d", got, openCodeModelQueryTimeoutMS)
	}
	sharedPrimary := profile
	sharedPrimary.ExtraArgs = []string{"--auto"}
	if got := openCodeCatalogBudget(openCodeCatalogFor(base, sharedPrimary)); got != openCodeModelQueryTimeoutMS {
		t.Fatalf("primary without --standalone budget=%d, want the historical %d", got, openCodeModelQueryTimeoutMS)
	}
}

// TestOpenCodeFooterMismatchNeedsStableFooter is the SOH-574 contract for
// the unreadable-database footer path: a matching footer verifies at once;
// another model counts as a mismatch only after two consecutive reads show
// the same other model; a changed footer restarts the count; and a single
// unconfirmed other-model footer at the end of the window stays unreadable.
// The database is unreadable in every case (no sqlite3 on the fixture PATH),
// so the footer reads alone decide, and reads counts them.
func TestOpenCodeFooterMismatchNeedsStableFooter(t *testing.T) {
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()

	const (
		otherA = "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n"
		otherB = "Build auto · Hy4 Flash Free OpenCode Go · high\n"
		match  = "Build auto · Test Model Testprovider · high\n"
	)
	cases := []struct {
		name          string
		screens       []string
		interval      time.Duration
		window        time.Duration
		wantState     openCodeModelState
		wantEffective string
		wantVariant   string
		wantReads     int
	}{
		{name: "E1 other model then requested model verifies", screens: []string{otherA, match}, interval: 5 * time.Millisecond, window: 200 * time.Millisecond, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantReads: 2},
		{name: "E2 same other model twice mismatches", screens: []string{otherA, otherA}, interval: 5 * time.Millisecond, window: 200 * time.Millisecond, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go", wantReads: 2},
		{name: "E3 changed other model restarts the count", screens: []string{otherA, otherB, otherB}, interval: 5 * time.Millisecond, window: 200 * time.Millisecond, wantState: openCodeModelMismatch, wantEffective: "Hy4 Flash Free OpenCode Go", wantReads: 3},
		{name: "E4 one other model and the window ends unreadable", screens: []string{otherA}, interval: 50 * time.Millisecond, window: 20 * time.Millisecond, wantState: openCodeModelUnreadable, wantReads: 1},
		{name: "E5 requested model first verifies in one read", screens: []string{match}, interval: 5 * time.Millisecond, window: 200 * time.Millisecond, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantReads: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openCodeModelRetryInterval, openCodeModelRetryWindow = tc.interval, tc.window
			root, env, _ := modelEnvFixture(t, false, "", 0)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &screenStubTransport{screens: tc.screens}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Second))
			if check.state != tc.wantState || check.effective != tc.wantEffective || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v want state=%d effective=%q variant=%q", check, tc.wantState, tc.wantEffective, tc.wantVariant)
			}
			if rt.reads != tc.wantReads {
				t.Fatalf("footer reads=%d want %d", rt.reads, tc.wantReads)
			}
		})
	}
}
