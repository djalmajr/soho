package spawn

// Unit layer (archtest): pure function calls only — no fixtures, no fake
// CLI, no HTTP, no real transport, except
// TestOpenCodeFooterMismatchNeedsStableFooter, which uses the in-process
// time-based footer transport defined below. The rest of the integration
// layer lives in opencode_model_integration_test.go.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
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

// TestOpenCodeFooterModelMatches pins the field-run rule: the footer matches
// when the requested id and provider each have a non-overlapping run of
// consecutive fields (a request that named no provider compares the id alone),
// and a request with no fields to compare never matches.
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

// TestOpenCodeFooterModelMatchesLetterDigitBoundaries pins display-name
// field alignment as well as punctuation. The requested id and footer go
// through the same field splitter, so a footer such as "Qwen 3.8" can verify
// a request such as "qwen3.8" without making a different model or a missing
// provider match.
func TestOpenCodeFooterModelMatchesLetterDigitBoundaries(t *testing.T) {
	cases := []struct {
		name, requested, footer string
		want                    bool
	}{
		{name: "qwen 3.8 display", requested: "ai-eveo/qwen3.8-flash-next", footer: "Qwen 3.8 Flash-Next ai-eveo", want: true},
		{name: "mistral 5 nano display", requested: "ai-01/mistral-5-nano", footer: "Mistral 5 Nano ai-01", want: true},
		{name: "qwen4 35b a3b display", requested: "ai-eveo/qwen4-35b-a3b", footer: "Qwen4 35B-A3B ai-eveo", want: true},
		{name: "different qwen model refuses", requested: "ai-eveo/qwen3.8-flash-next", footer: "Qwen4 35B-A3B ai-eveo", want: false},
		{name: "different mistral variant refuses", requested: "ai-01/mistral-5-nano", footer: "Mistral 5 Medium ai-01", want: false},
		{name: "missing provider refuses", requested: "ai-eveo/qwen3.8-flash-next", footer: "Qwen 3.8 Flash-Next", want: false},
		{name: "qwen3-8b digit to letter display", requested: "ai-eveo/qwen3-8b", footer: "Qwen 3 8 B ai-eveo", want: true},
		{name: "qwen3-8b compact display", requested: "ai-eveo/qwen3-8b", footer: "Qwen3 8B ai-eveo", want: true},
		{name: "qwen4 35b missing a3b digit", requested: "ai-eveo/qwen4-35b-a3b", footer: "Qwen4 35B-A3 ai-eveo", want: false},
		{name: "qwen4 35b swapped a3b", requested: "ai-eveo/qwen4-35b-a3b", footer: "Qwen4 3B-A35B ai-eveo", want: false},
		{name: "qwen3 30b missing a3b digit", requested: "ai-eveo/qwen3-30b-a3b", footer: "Qwen3 30B-A3 ai-eveo", want: false},
		{name: "qwen3 30b swapped a3b", requested: "ai-eveo/qwen3-30b-a3b", footer: "Qwen3 3B-A30B ai-eveo", want: false},
		{name: "v2 3b swapped digits", requested: "ai-eveo/v2-3b", footer: "V3 2B ai-eveo", want: false},
		{name: "model 1a 2b swapped digits", requested: "ai-eveo/model-1a-2b", footer: "Model 2A 1B ai-eveo", want: false},
		{name: "qwen3 7b swapped digits", requested: "ai-eveo/qwen3-7b", footer: "Qwen 7 3B ai-eveo", want: false},
		{name: "mistral 5.5nano refuses", requested: "ai-01/mistral-5-nano", footer: "Mistral 5.5Nano ai-01", want: false},
		{name: "gpt-4 vs gpt-4o refuses", requested: "openai/gpt-4", footer: "GPT-4o openai", want: false},
		{name: "provider cannot overlap id run", requested: "nano/mistral-5-nano", footer: "Mistral 5 Nano", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, id := splitOpenCodeModelID(tc.requested)
			if got := openCodeFooterModelMatches(provider, id, tc.footer); got != tc.want {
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

// timedFooterTransport chooses the footer by elapsed time since the first
// read (and, for the alternating case, by read index), like the review
// probe: a stale footer that lasts 300 or 600 ms is read several times
// before the requested model appears, so a read count cannot tell it from
// a stable wrong model — only elapsed time can.
type timedFooterTransport struct {
	transport.Transport
	screenFor func(elapsed time.Duration, read int) string
	first     time.Time
	reads     int
}

func (s *timedFooterTransport) Read(_ context.Context, _ transport.Target, _ transport.Read, _ transport.Call) transport.Reply[string] {
	now := time.Now()
	if s.reads == 0 {
		s.first = now
	}
	screen := s.screenFor(now.Sub(s.first), s.reads)
	s.reads++
	return transport.Reply[string]{Value: screen, Valid: true}
}

// TestOpenCodeFooterMismatchNeedsStableFooter is the SOH-574 and SOH-938
// contract for the unreadable-database footer path: a matching footer verifies
// at once; another model counts as a mismatch only when the same other model
// has been seen on every read for at least openCodeModelMismatchStable (5 s,
// measured from the first read that showed it), because OpenCode 2.6.6 shows
// its placeholder or last-used model for about 2 s; a changed footer or an
// unreadable read restarts that clock; and a candidate the window ends on
// stays unreadable. The database is unreadable in every case (no sqlite3 on
// the fixture PATH), so the footer reads alone decide. The interval is shrunk
// to 50 ms so the boundaries below are sampled finely; the stability bound
// itself stays the production 5 s, so the flips are timed in real elapsed
// time, not in reads.
func TestOpenCodeFooterMismatchNeedsStableFooter(t *testing.T) {
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()

	const (
		otherA = "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n"
		otherB = "Build auto · Hy4 Flash Free OpenCode Go · high\n"
		blank  = "Build auto · \n"
		match  = "Build auto · Test Model Testprovider · high\n"
	)
	cases := []struct {
		name           string
		screenFor      func(elapsed time.Duration, read int) string
		window         time.Duration
		wantState      openCodeModelState
		wantEffective  string
		wantVariant    string
		wantMinElapsed time.Duration
		wantReads      int // exact, when positive
		wantMinReads   int
		deadline       time.Duration // startup deadline from now; zero means 10s
	}{
		{name: "E1 stale other model 600ms then requested verifies", screenFor: func(elapsed time.Duration, _ int) string {
			if elapsed < 600*time.Millisecond {
				return otherA
			}
			return match
		}, window: 2 * time.Second, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantMinElapsed: 600 * time.Millisecond, wantMinReads: 3},
		{name: "E2 stale other model 300ms then requested verifies", screenFor: func(elapsed time.Duration, _ int) string {
			if elapsed < 300*time.Millisecond {
				return otherA
			}
			return match
		}, window: 2 * time.Second, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantMinElapsed: 300 * time.Millisecond, wantMinReads: 3},
		{name: "E3 other model whole window mismatches after at least 5s", screenFor: func(time.Duration, int) string { return otherA }, window: 6 * time.Second, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go", wantMinElapsed: 5 * time.Second, wantMinReads: 3},
		{name: "E4 other model and blank alternating never mismatches", screenFor: func(_ time.Duration, read int) string {
			if read%2 == 1 {
				return blank
			}
			return otherA
		}, window: 6 * time.Second, wantState: openCodeModelUnreadable, wantMinElapsed: 5 * time.Second, wantMinReads: 3},
		{name: "E5 A then B restarts the clock and B stable mismatches after 5s", screenFor: func(elapsed time.Duration, _ int) string {
			if elapsed < 300*time.Millisecond {
				return otherA
			}
			return otherB
		}, window: 6 * time.Second, wantState: openCodeModelMismatch, wantEffective: "Hy4 Flash Free OpenCode Go", wantMinElapsed: 5300 * time.Millisecond, wantMinReads: 3},
		{name: "E6 requested model first read verifies in one read", screenFor: func(time.Duration, int) string { return match }, window: 2 * time.Second, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantReads: 1},
		// Review 2 F1: a window or deadline that ends before the stability time
		// leaves the stale footer unconfirmed: unreadable, never mismatch.
		{name: "E7 window shorter than the stability time stays unreadable", screenFor: func(time.Duration, int) string { return otherA }, window: 700 * time.Millisecond, wantState: openCodeModelUnreadable, wantMinElapsed: 600 * time.Millisecond, wantMinReads: 3},
		{name: "E8 deadline shorter than the stability time stays unreadable", screenFor: func(time.Duration, int) string { return otherA }, window: 2 * time.Second, deadline: 900 * time.Millisecond, wantState: openCodeModelUnreadable, wantMinElapsed: 800 * time.Millisecond, wantMinReads: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openCodeModelRetryInterval, openCodeModelRetryWindow = 50*time.Millisecond, tc.window
			root, env, _ := modelEnvFixture(t, false, "", 0)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &timedFooterTransport{screenFor: tc.screenFor}
			started := time.Now()
			deadline := tc.deadline
			if deadline == 0 {
				deadline = 10 * time.Second
			}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), started.Add(deadline))
			elapsed := time.Since(started)
			if check.state != tc.wantState || check.effective != tc.wantEffective || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v want state=%d effective=%q variant=%q", check, tc.wantState, tc.wantEffective, tc.wantVariant)
			}
			if elapsed < tc.wantMinElapsed {
				t.Fatalf("elapsed=%s want at least %s (reads=%d)", elapsed, tc.wantMinElapsed, rt.reads)
			}
			if tc.wantReads > 0 && rt.reads != tc.wantReads {
				t.Fatalf("footer reads=%d want %d", rt.reads, tc.wantReads)
			}
			if tc.wantMinReads > 0 && rt.reads < tc.wantMinReads {
				t.Fatalf("footer reads=%d want at least %d", rt.reads, tc.wantMinReads)
			}
		})
	}
}

// TestOpenCodeStartupPlaceholderFooter covers the OpenCode 2.6.6 startup
// placeholders. The transport supplies a screen sequence, while the real
// production check decides when each sequence becomes readable or a mismatch.
func TestOpenCodeStartupPlaceholderFooter(t *testing.T) {
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()

	const (
		kimi       = "Build auto · Kimi K3.1 Pro Fast OpenCode Go · high\n"
		noProvider = "Build auto · No provider selected Connect a provider\n"
		match      = "Build auto · Test Model Testprovider · high\n"
		wrong      = "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n"
	)
	cases := []struct {
		name           string
		screenFor      func(elapsed time.Duration, read int) string
		window         time.Duration
		wantState      openCodeModelState
		wantEffective  string
		wantVariant    string
		wantMinElapsed time.Duration
	}{
		{name: "E9 Kimi placeholder for two seconds then requested model", screenFor: func(elapsed time.Duration, _ int) string {
			if elapsed < 2*time.Second {
				return kimi
			}
			return match
		}, window: 3 * time.Second, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantMinElapsed: 2 * time.Second},
		{name: "E10 No provider selected then requested model", screenFor: func(elapsed time.Duration, _ int) string {
			if elapsed < 2*time.Second {
				return noProvider
			}
			return match
		}, window: 3 * time.Second, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high", wantMinElapsed: 2 * time.Second},
		{name: "E11 No provider selected for the whole window", screenFor: func(time.Duration, int) string { return noProvider }, window: 6 * time.Second, wantState: openCodeModelUnreadable, wantMinElapsed: 5 * time.Second},
		{name: "E12 wrong model stable for the whole window", screenFor: func(time.Duration, int) string { return wrong }, window: 6 * time.Second, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go", wantMinElapsed: 5 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			openCodeModelRetryInterval, openCodeModelRetryWindow = 50*time.Millisecond, tc.window
			root, env, _ := modelEnvFixture(t, false, "", 0)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &timedFooterTransport{screenFor: tc.screenFor}
			started := time.Now()
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), started.Add(10*time.Second))
			elapsed := time.Since(started)
			if check.state != tc.wantState || check.effective != tc.wantEffective || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v want state=%d effective=%q variant=%q", check, tc.wantState, tc.wantEffective, tc.wantVariant)
			}
			if elapsed < tc.wantMinElapsed {
				t.Fatalf("elapsed=%s want at least %s (reads=%d)", elapsed, tc.wantMinElapsed, rt.reads)
			}
		})
	}
}
