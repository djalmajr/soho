package spawn

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const soh965Model = "ai-01/mistral-5-nano"

// The catalogs of the tests: one with the requested model, one with its
// provider but not the model, and one without the provider at all.
const (
	soh965Listed  = "opencode-go/glm-5.3\nai-01/mistral-5-nano\n"
	soh965NoModel = "opencode-go/glm-5.3\nai-01/other\n"
	soh965NoProv  = "opencode-go/glm-5.3\nopencode-go/x\n"
)

const soh965WarnHead = "spawn: could not list the models opencode accepts to check the model 'ai-01/mistral-5-nano' asked for worker 'writer' ("

// soh965ReadHead opens the warning of a listing that was read and could not
// confirm the model.
const soh965ReadHead = "spawn: could not confirm the model 'ai-01/mistral-5-nano' asked for worker 'writer' in opencode's list ("
const soh965WarnTail = "); the spawn continues and the effective model is still verified after the start"
const soh965Refusal = "spawn: opencode does not list the model 'ai-01/mistral-5-nano' asked for worker 'writer'; models listed for provider 'ai-01': ai-01/other; opencode opens another model silently for a name it does not know, so nothing was opened"

func soh965Pause(t *testing.T, d time.Duration) {
	t.Helper()
	old := openCodeCatalogRetryPause
	openCodeCatalogRetryPause = d
	t.Cleanup(func() { openCodeCatalogRetryPause = old })
}

func soh965Argv(transport string) []string {
	if transport == "hc" {
		return []string{"models", "--standalone"}
	}
	return []string{"models"}
}

// soh965Reads turns the answers of successive reads into fake rules.
func soh965Reads(transport string, answers ...fakecli.Rule) []fakecli.Rule {
	for i := range answers {
		answers[i].Argv = soh965Argv(transport)
		if i < len(answers)-1 {
			answers[i].Call = i + 1
		}
	}
	return answers
}

// soh965Guard runs the real guard on one transport and returns its exit code,
// everything it printed or died with, and the fake's calls.
func soh965Guard(t *testing.T, transport, requested string, rules []fakecli.Rule) (code int, output string, calls []fakecli.Call) {
	t.Helper()
	cwd, bin, env := listedModelFixture(t, false, fakecli.Rule{})
	if rules != nil {
		if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
			t.Fatal(err)
		}
	}
	o := spawnOptions{model: requested, name: "writer", cwd: cwd}
	if transport == "hc" {
		env["SOHO_TRANSPORT"] = "hc"
		o.launchProfile = kinds.LaunchProfile{Name: kinds.OpenCodePrimaryProfile, ExtraArgs: []string{"--standalone"}}
	}
	env["SOHO_DIR"], env["HERDR_WORKSPACE_ID"] = filepath.Join(cwd, "state"), "ws"
	old := platform.Stderr
	var stderr bytes.Buffer
	platform.Stderr = &stderr
	defer func() { platform.Stderr = old }()
	code, message := configuredExit(func() {
		guardOpenCodeListedModel(&o, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, "opencode")
	})
	if rules != nil {
		logged, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		calls = logged
	}
	return code, stderr.String() + message, calls
}

func soh965AssertReads(t *testing.T, calls []fakecli.Call, transport string, want int) {
	t.Helper()
	if len(calls) != want {
		t.Fatalf("opencode reads=%d (%v), want %d", len(calls), calls, want)
	}
	for _, call := range calls {
		if got, argv := strings.Join(call.Argv, " "), strings.Join(soh965Argv(transport), " "); got != argv {
			t.Fatalf("opencode argv=%q, want %q", got, argv)
		}
	}
}

// TestSoh965CatalogDecision is E1 to E5 and the provider classes on both
// transports: the number of reads, the exit code and the whole line.
func TestSoh965CatalogDecision(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	ok := func(stdout string) fakecli.Rule { return fakecli.Rule{Stdout: stdout} }
	cases := []struct {
		name      string
		requested string
		answers   []fakecli.Rule
		reads     int
		code      int
		// want is the exact output; "" means nothing at all.
		want string
	}{
		{name: "E1 missing once then listed", answers: []fakecli.Rule{ok(soh965NoProv), ok(soh965Listed)}, reads: 2},
		{name: "E2 missing twice warns", answers: []fakecli.Rule{ok(soh965NoProv), ok(soh965NoProv)}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 2 models and none of provider 'ai-01', twice; exit code 0" + soh965WarnTail},
		{name: "one listed model is singular", answers: []fakecli.Rule{ok("a/b\n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 1 model and none of provider 'ai-01', twice; exit code 0" + soh965WarnTail},
		{name: "different counts, more in the second read", answers: []fakecli.Rule{ok(soh965NoProv), ok("a/1\na/2\na/3\na/4\na/5\n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed no model of provider 'ai-01' in two reads (2 models, then 5); exit code 0" + soh965WarnTail},
		{name: "different counts, one in the second read", answers: []fakecli.Rule{ok(soh965NoProv), ok("a/1\n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed no model of provider 'ai-01' in two reads (2 models, then 1); exit code 0" + soh965WarnTail},
		{name: "different counts, one in the first read", answers: []fakecli.Rule{ok("a/1\n"), ok(soh965NoProv)}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed no model of provider 'ai-01' in two reads (1 model, then 2); exit code 0" + soh965WarnTail},
		{name: "E3 provider listed without the model", answers: []fakecli.Rule{ok(soh965NoModel), ok(soh965Listed)}, reads: 1, code: 7,
			want: soh965Refusal + " ('opencode models' exit code 0)"},
		{name: "E4 missing once then without the model", answers: []fakecli.Rule{ok(soh965NoProv), ok(soh965NoModel)}, reads: 2, code: 7,
			want: soh965Refusal + " ('opencode models' exit code 0)"},
		{name: "E5 second read fails", answers: []fakecli.Rule{ok(soh965NoProv), {Code: 3, Stderr: "boom\n"}}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 2 models and none of provider 'ai-01', and the second try failed: 'opencode models' exited with status 3; stderr: boom" + soh965WarnTail},
		{name: "E5 second listing is empty", answers: []fakecli.Rule{ok(soh965NoProv), ok("")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 2 models and none of provider 'ai-01', and the second try failed: 'opencode models' printed no models; exit code 0" + soh965WarnTail},
		{name: "E5 second listing is blank lines", answers: []fakecli.Rule{ok(soh965NoProv), ok("\r\n\n  \n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 2 models and none of provider 'ai-01', and the second try failed: 'opencode models' printed no models; exit code 0" + soh965WarnTail},
		{name: "CRLF listing is read", answers: []fakecli.Rule{ok("x/y\r\n"), ok("x/y\r\nai-01/mistral-5-nano\r\n")}, reads: 2},
		{name: "another letter case is another provider", answers: []fakecli.Rule{ok("AI-01/mistral-5-nano\n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 1 model and none of provider 'ai-01', twice; exit code 0" + soh965WarnTail},
		{name: "a prefix of the provider is another provider", answers: []fakecli.Rule{ok("ai/mistral-5-nano\nai-011/mistral-5-nano\n")}, reads: 2,
			want: soh965ReadHead + "'opencode models' listed 2 models and none of provider 'ai-01', twice; exit code 0" + soh965WarnTail},
		{name: "model id with its own slash is listed", requested: "openrouter/meta/llama", answers: []fakecli.Rule{ok("a/b\n"), ok("openrouter/meta/llama\n")}, reads: 2},
		{name: "model id with its own slash and provider listed", requested: "openrouter/meta/llama", answers: []fakecli.Rule{ok("openrouter/meta/other\n")}, reads: 1, code: 7,
			want: "spawn: opencode does not list the model 'openrouter/meta/llama' asked for worker 'writer'; models listed for provider 'openrouter': openrouter/meta/other; opencode opens another model silently for a name it does not know, so nothing was opened ('opencode models' exit code 0)"},
		{name: "no provider in the request reads once", requested: "solo", answers: []fakecli.Rule{ok("a/b\n")}, reads: 1, code: 7,
			want: "spawn: opencode does not list the model 'solo' asked for worker 'writer'; models listed by opencode: a/b; opencode opens another model silently for a name it does not know, so nothing was opened ('opencode models' exit code 0)"},
		{name: "empty listing reads once", answers: []fakecli.Rule{ok("")}, reads: 1,
			want: soh965WarnHead + "'opencode models' printed no models; exit code 0" + soh965WarnTail},
		{name: "blank listing reads once", answers: []fakecli.Rule{ok("\n \r\n")}, reads: 1,
			want: soh965WarnHead + "'opencode models' printed no models; exit code 0" + soh965WarnTail},
		{name: "failing read is not retried", answers: []fakecli.Rule{{Code: 3}, ok(soh965Listed)}, reads: 1,
			want: soh965WarnHead + "'opencode models' exited with status 3" + soh965WarnTail},
	}
	for _, transport := range []string{"hc", "legacy"} {
		for _, tc := range cases {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				requested := tc.requested
				if requested == "" {
					requested = soh965Model
				}
				answers := append([]fakecli.Rule(nil), tc.answers...)
				code, output, calls := soh965Guard(t, transport, requested, soh965Reads(transport, answers...))
				soh965AssertReads(t, calls, transport, tc.reads)
				if code != tc.code {
					t.Fatalf("code=%d output=%q, want %d", code, output, tc.code)
				}
				if tc.want == "" {
					if output != "" {
						t.Fatalf("output=%q, want silence", output)
					}
					return
				}
				// Die carries an empty message on hc and the line itself on
				// legacy, so either way the line shows once.
				if got := strings.Count(output, tc.want); got != 1 {
					t.Fatalf("output=%q, want once %q", output, tc.want)
				}
				if tc.code == 0 && strings.Contains(output, "does not list") {
					t.Fatalf("a warning case also refused: %q", output)
				}
			})
		}
	}
}

// TestSoh965OpencodeNotFoundIsNotRetried keeps the historical warning.
func TestSoh965OpencodeNotFoundIsNotRetried(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	for _, transport := range []string{"hc", "legacy"} {
		code, output, _ := soh965Guard(t, transport, soh965Model, nil)
		if want := soh965WarnHead + "'opencode' is not on the PATH" + soh965WarnTail; code != 0 || strings.Count(output, want) != 1 {
			t.Fatalf("%s: code=%d output=%q, want %q", transport, code, output, want)
		}
	}
}

// TestSoh965RetryWaitsThePause proves the second read starts after the pause,
// and that the shipped pause is one second.
func TestSoh965RetryWaitsThePause(t *testing.T) {
	if openCodeCatalogRetryPause != time.Second {
		t.Fatalf("shipped pause=%v, want 1s", openCodeCatalogRetryPause)
	}
	const pause = 1500 * time.Millisecond
	soh965Pause(t, pause)
	cwd, bin, env := listedModelFixture(t, false, fakecli.Rule{})
	rules := soh965Reads("legacy", fakecli.Rule{Stdout: soh965NoProv}, fakecli.Rule{Stdout: soh965Listed})
	if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	check := checkOpenCodeListedModel(cwd, soh965Model, openCodeCatalog{env: env, timeoutMS: 20000})
	if check.state != openCodeModelListed {
		t.Fatalf("state=%d reason=%q, want listed", check.state, check.reason)
	}
	if elapsed := time.Since(started); elapsed < pause {
		t.Fatalf("two reads took %v, want at least the pause %v", elapsed, pause)
	}
}

// TestSoh965OneBudgetForBothReads is E6: the second read gets only what the
// first read and the pause left of the budget, never a budget of its own.
func TestSoh965OneBudgetForBothReads(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	const budgetMS = 6000
	cwd, bin, env := listedModelFixture(t, false, fakecli.Rule{})
	rules := soh965Reads("legacy",
		fakecli.Rule{Stdout: soh965NoProv, Delay: 3000},
		// Longer than what is left and shorter than a full budget.
		fakecli.Rule{Stdout: soh965Listed, Delay: 4500},
	)
	if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	check := checkOpenCodeListedModel(cwd, soh965Model, openCodeCatalog{env: env, timeoutMS: budgetMS})
	if check.state != openCodeModelListUnknown || !strings.Contains(check.reason, "and the second try failed: 'opencode models' did not answer within ") {
		t.Fatalf("state=%d reason=%q, want the second read cut by the shared budget", check.state, check.reason)
	}
}

// TestSoh965NoRetryWithoutTimeLeft: with less than the pause plus one second
// left there is no second read.
func TestSoh965NoRetryWithoutTimeLeft(t *testing.T) {
	soh965Pause(t, 3*time.Second)
	cwd, bin, env := listedModelFixture(t, false, fakecli.Rule{})
	// The second answer would list the model: a retry would change the state.
	rules := soh965Reads("legacy", fakecli.Rule{Stdout: soh965NoProv}, fakecli.Rule{Stdout: soh965Listed})
	if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
		t.Fatal(err)
	}
	// 3.9 s is more than the pause and less than the pause plus one second.
	check := checkOpenCodeListedModel(cwd, soh965Model, openCodeCatalog{env: env, timeoutMS: 3900})
	want := "'opencode models' listed 2 models and none of provider 'ai-01', with no time left to try again"
	if check.state != openCodeModelListUnknown || check.reason != want {
		t.Fatalf("state=%d reason=%q, want unknown %q", check.state, check.reason, want)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	soh965AssertReads(t, calls, "legacy", 1)
}

// TestSoh965ProbeStderr is E7 and the hostile marker: the warning quotes the
// last non-empty line, clean, redacted and bounded, and nothing when there is
// none.
func TestSoh965ProbeStderr(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	head := soh965WarnHead + "'opencode models' exited with status 3"
	cases := []struct {
		name   string
		stderr string
		want   string
		never  []string
	}{
		{name: "none", stderr: "", want: head + soh965WarnTail, never: []string{"stderr:"}},
		{name: "only blank and control lines", stderr: "\n \r\n\x1b[0m\n\x07\n", want: head + soh965WarnTail, never: []string{"stderr:"}},
		{name: "a lone carriage return breaks the line", stderr: "progress 1\rprogress 2\r", want: head + "; stderr: progress 2" + soh965WarnTail, never: []string{"progress 1"}},
		{name: "a carriage return with a line feed", stderr: "progress 1\r\nprogress 2\r\n", want: head + "; stderr: progress 2" + soh965WarnTail, never: []string{"progress 1"}},
		{name: "wider secret forms", stderr: `GET https://user:pass-7@host/v1?key=query-7 {"apiKey": "json-7"} API_KEY=upper-7` + "\n", want: head + `; stderr: GET https://[redacted]@host/v1?key=[redacted] {"apiKey": [redacted]} API_KEY=[redacted]` + soh965WarnTail, never: []string{"pass-7", "query-7", "json-7", "upper-7"}},
		{name: "last non-empty line", stderr: "first line\r\nprovider load failed\r\n\r\n", want: head + "; stderr: provider load failed" + soh965WarnTail, never: []string{"first line"}},
		{name: "escapes and controls removed", stderr: "\x1b[31mbad\x1b[0m\x00 \x1b]0;title\x07thing\u202e\u2028\there\x7f\n", want: head + "; stderr: bad thing here" + soh965WarnTail, never: []string{"title", "[31m"}},
		{name: "secrets redacted", stderr: "auth sk-abcdefgh12345678 Bearer abc.def-123 token=hunter2\n", want: head + "; stderr: auth [redacted] Bearer [redacted] token=[redacted]" + soh965WarnTail, never: []string{"abcdefgh", "abc.def", "hunter2"}},
		{name: "a control character inside a secret", stderr: "key sk-abcd\x00efgh12345678\n", want: head + "; stderr: key [redacted]" + soh965WarnTail, never: []string{"abcd", "efgh"}},
		{name: "bounded to 200 characters", stderr: strings.Repeat("é", 500) + "\n", want: head + "; stderr: " + strings.Repeat("é", 200) + soh965WarnTail},
		{name: "a secret across the cut", stderr: strings.Repeat("a", 190) + " sk-abcdefgh12345678\n", want: head + "; stderr: " + strings.Repeat("a", 190) + " [redacted" + soh965WarnTail, never: []string{"sk-"}},
	}
	for _, transport := range []string{"hc", "legacy"} {
		for _, tc := range cases {
			t.Run(transport+"/"+tc.name, func(t *testing.T) {
				_, output, _ := soh965Guard(t, transport, soh965Model, soh965Reads(transport, fakecli.Rule{Code: 3, Stderr: tc.stderr}))
				if !strings.Contains(output, tc.want) {
					t.Fatalf("output=%q, want %q", output, tc.want)
				}
				for _, never := range tc.never {
					if strings.Contains(output, never) {
						t.Fatalf("output=%q still has %q", output, never)
					}
				}
				for _, r := range strings.ReplaceAll(output, "\n", "") {
					if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
						t.Fatalf("output=%q has the control character %U", output, r)
					}
				}
			})
		}
	}
}

// TestSoh965RefusalCarriesStderr: the refusal quotes the probe too.
func TestSoh965RefusalCarriesStderr(t *testing.T) {
	for _, transport := range []string{"hc", "legacy"} {
		code, output, _ := soh965Guard(t, transport, soh965Model, soh965Reads(transport, fakecli.Rule{Stdout: soh965NoModel, Stderr: "slow provider token=hunter2\n"}))
		want := soh965Refusal + " ('opencode models' exit code 0; stderr: slow provider token=[redacted])"
		if code != 7 || !strings.Contains(output, want) || strings.Contains(output, "hunter2") {
			t.Fatalf("%s: code=%d output=%q, want %q", transport, code, output, want)
		}
	}
}

// TestSoh965StderrKeepsSpawnValuesOut: a value the spawn gave the worker's
// environment is replaced before the line is cut, on both transports.
func TestSoh965StderrKeepsSpawnValuesOut(t *testing.T) {
	for _, transport := range []string{"hc", "legacy"} {
		cwd, bin, env := listedModelFixture(t, false, fakecli.Rule{})
		const value = "plain-value-0123456789"
		rules := soh965Reads(transport, fakecli.Rule{Code: 3, Stderr: strings.Repeat("a", 190) + value + "\n"})
		if _, err := fakecli.Install(t, bin, "opencode", rules); err != nil {
			t.Fatal(err)
		}
		o := spawnOptions{model: soh965Model, name: "writer", cwd: cwd, envSnapshot: map[string]string{"MY_VALUE": value}}
		if transport == "hc" {
			env["SOHO_TRANSPORT"] = "hc"
			o.launchProfile = kinds.LaunchProfile{Name: kinds.OpenCodePrimaryProfile, ExtraArgs: []string{"--standalone"}}
		}
		env["SOHO_DIR"], env["HERDR_WORKSPACE_ID"] = filepath.Join(cwd, "state"), "ws"
		old := platform.Stderr
		var stderr bytes.Buffer
		platform.Stderr = &stderr
		guardOpenCodeListedModel(&o, &core.Config{Entries: map[string]core.ConfigEntry{}}, env, "opencode")
		platform.Stderr = old
		if got := stderr.String(); !strings.Contains(got, "stderr: "+strings.Repeat("a", 190)+"[redacted:") || strings.Contains(got, "plain-val") {
			t.Fatalf("%s: warning=%q, want the value replaced before the cut", transport, got)
		}
	}
}

// TestSoh965SpawnAfterTwoMisses is E2 and the boundary marker on the whole
// command: the worker opens and the effective-model check after the start
// still runs; E3 on the same command opens nothing.
func TestSoh965SpawnAfterTwoMisses(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	const model = "testprovider/test-model"
	for _, tc := range []struct {
		name    string
		catalog string
		reads   int
		opens   bool
		// opened is the model id the database names for the worker.
		opened string
	}{
		{name: "provider missing twice", catalog: "other/x\n", reads: 2, opens: true, opened: "test-model"},
		{name: "another model opened after two misses", catalog: "other/x\n", reads: 2, opens: true, opened: "other-model"},
		{name: "provider listed without the model", catalog: "testprovider/one\n", reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "writer", "")
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: opencodePrimaryRecord("t7")},
				opencodeInputReadyRead(),
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{{Argv: []string{"models", "--standalone"}, Stdout: tc.catalog}}); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: `{"id":"` + tc.opened + `","providerID":"testprovider"}` + "\n"}}); err != nil {
				t.Fatal(err)
			}
			conn := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, []string{"writer", "--kind", "opencode", "--model", model, "--approvals", "full"}, ctx, env, cwd, conn)
			reads, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			soh965AssertReads(t, reads, "hc", tc.reads)
			started := strings.Contains(string(conn.getWritten()), "terminal.run")
			if started != tc.opens {
				t.Fatalf("terminal.run=%v, want %v; stderr=%s", started, tc.opens, stderr)
			}
			if !tc.opens {
				if exit == nil || exit.Code != 7 {
					t.Fatalf("exit=%+v stderr=%s, want 7", exit, stderr)
				}
				return
			}
			if got := strings.Count(stderr.String(), "none of provider 'testprovider', twice"); got != 1 {
				t.Fatalf("warnings=%d, want one: %s", got, stderr)
			}
			closes := map[string]int{}
			for _, call := range calls {
				if len(call.Argv) > 0 {
					closes[call.Argv[0]]++
				}
			}
			if tc.opened != "test-model" {
				const refusal = "opened model 'testprovider/other-model' where 'testprovider/test-model' was asked"
				if exit == nil || exit.Code != 7 || !strings.Contains(stderr.String()+exit.Error(), refusal) {
					t.Fatalf("exit=%+v stderr=%s, want 7 for the other model", exit, stderr)
				}
				if closes["kill"] != 1 || closes["rm"] != 1 {
					t.Fatalf("kill=%d rm=%d, want the worker closed once", closes["kill"], closes["rm"])
				}
				return
			}
			if exit != nil {
				t.Fatalf("exit=%+v stderr=%s", exit, stderr)
			}
			if closes["kill"] != 0 || closes["rm"] != 0 {
				t.Fatalf("kill=%d rm=%d, want the worker kept", closes["kill"], closes["rm"])
			}
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), `"effective_model": "`+model+`"`) || !spawnJSONHasField(t, out.String(), `"model_verified": true`) {
				t.Fatalf("out=%s, want ready with the verified effective model", out)
			}
		})
	}
}

// TestSoh965LegacySpawnAfterTwoMisses is E2 and the boundary marker on the
// legacy command: after two misses the effective-model check keeps the right
// model and closes a worker that opened another one with exit 7.
func TestSoh965LegacySpawnAfterTwoMisses(t *testing.T) {
	soh965Pause(t, 10*time.Millisecond)
	const model = "testprovider/test-model"
	for _, tc := range []struct {
		name   string
		opened string
		code   int
	}{
		{name: "the asked model", opened: "test-model"},
		{name: "another model", opened: "other-model", code: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpawnFixture(t, freshSpawnRules())
			if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+model+"\napprovals: full\n---\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, f.bin, "opencode", []fakecli.Rule{{Argv: []string{"models"}, Stdout: "other/x\n"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: `{"id":"` + tc.opened + `","providerID":"testprovider"}` + "\n"}}); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
			if code != tc.code {
				t.Fatalf("code=%d stdout=%q stderr=%q, want %d", code, stdout, stderr, tc.code)
			}
			reads, err := fakecli.ReadCalls(filepath.Join(f.bin, "opencode.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			// The same fake also answers the spawn's version probe.
			var listings []fakecli.Call
			for _, read := range reads {
				if len(read.Argv) > 0 && read.Argv[0] == "models" {
					listings = append(listings, read)
				}
			}
			soh965AssertReads(t, listings, "legacy", 2)
			closes := 0
			for _, call := range calls {
				if len(call.Argv) > 1 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
					closes++
				}
			}
			if tc.code == 0 {
				if closes != 0 || !spawnJSONHasField(t, stdout, `"model_verified": true`) {
					t.Fatalf("closes=%d stdout=%s, want the verified worker kept", closes, stdout)
				}
				return
			}
			if closes != 1 {
				t.Fatalf("pane closes=%d (%v), want one", closes, calls)
			}
		})
	}
}

// soh965Secret is the start of every secret value of the forms below; no part
// of it may reach a summary.
const soh965Secret = "Zq9x"

// TestSoh965SummaryHidesSecrets is E1: each secret form, alone, after other
// text, and across the 200-character cut.
func TestSoh965SummaryHidesSecrets(t *testing.T) {
	forms := []struct{ name, line, want string }{
		{"upper-case key", `API_KEY=Zq9xvalue`, `API_KEY=[redacted]`},
		{"prefixed key", `AI_01_API_KEY=Zq9xvalue`, `AI_01_API_KEY=[redacted]`},
		{"environment key", `AI_01_KEY=Zq9xvalue`, `AI_01_KEY=[redacted]`},
		{"JSON", `{"apiKey": "Zq9xvalue"}`, `{"apiKey": [redacted]}`},
		{"escaped JSON", `{\"apiKey\":\"Zq9xvalue\"}`, `{\"apiKey\":[redacted]`},
		{"key and colon", `api_key: Zq9xvalue`, `api_key: [redacted]`},
		{"header key", `x-api-key: Zq9xvalue`, `x-api-key: [redacted]`},
		{"access key", `"accessKey": "Zq9xvalue"`, `"accessKey": [redacted]`},
		{"secret key", `secretKey: Zq9xvalue`, `secretKey: [redacted]`},
		{"private key", `private_key: Zq9xvalue`, `private_key: [redacted]`},
		{"token", `TOKEN=Zq9xvalue`, `TOKEN=[redacted]`},
		{"secret", `client_secret: Zq9xvalue`, `client_secret: [redacted]`},
		{"password", `PASSWORD = Zq9xvalue`, `PASSWORD = [redacted]`},
		{"passwd", `passwd: Zq9xvalue`, `passwd: [redacted]`},
		{"basic", `Authorization: Basic Zq9xdXNlcjpwYXNz`, `Authorization: Basic [redacted]`},
		{"digest", `Authorization: Digest Zq9xvalue`, `Authorization: Digest [redacted]`},
		{"token scheme", `authorization: token Zq9xvalue`, `authorization: token [redacted]`},
		{"apikey scheme", `"Authorization": "ApiKey Zq9xvalue"`, `"Authorization": "ApiKey [redacted]"`},
		{"upper-case bearer", `BEARER Zq9xvalue`, `BEARER [redacted]`},
		{"URL user info", `https://Zq9xuser:p@ss@host/v1`, `https://[redacted]@host/v1`},
		{"URL key", `https://host/v1?key=Zq9xvalue&x=1`, `https://host/v1?key=[redacted]&x=1`},
		{"URL later key", `https://host/v1?x=1&KEY=Zq9xvalue`, `https://host/v1?x=1&KEY=[redacted]`},
		{"double quotes with a space", `token="Zq9x b2c"`, `token=[redacted]`},
		{"single quotes with a space", `password='Zq9x b2c'`, `password=[redacted]`},
		{"quote that never closes", `secret: "Zq9x b2c`, `secret: [redacted]`},
	}
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			if got := openCodeStderrSummary(form.line+"\n", nil); got != form.want {
				t.Fatalf("alone: %q, want %q", got, form.want)
			}
			if got, want := openCodeStderrSummary("probe failed: "+form.line+"\n", nil), "probe failed: "+form.want; got != want {
				t.Fatalf("after text: %q, want %q", got, want)
			}
			// The first four characters of the secret sit before the cut.
			pad := strings.Repeat("a", 200-len(soh965Secret)-strings.Index(form.line, soh965Secret)-1) + " "
			got := openCodeStderrSummary(pad+form.line+"\n", nil)
			if strings.Contains(got, soh965Secret) || len([]rune(got)) > 200 {
				t.Fatalf("across the cut: %q (%d characters)", got, len([]rune(got)))
			}
		})
	}
}

// TestSoh965SummaryKeepsOrdinaryText is E2: a line with no secret is quoted as
// it is.
func TestSoh965SummaryKeepsOrdinaryText(t *testing.T) {
	for _, line := range []string{
		"open /home/u/.config/opencode/opencode.json: permission denied",
		"GET https://api.example.com/v1/models?limit=10: 503 Service Unavailable",
		"fetch https://registry.example.com/@scope/pkg failed",
		"model ai-01/mistral-5-nano not found (status 404)",
		"token limit exceeded",
		"key not found",
		"api key is missing",
		`unknown key "providers" in config`,
		"max_tokens: 4096 is above the limit",
		"primary key: id",
		"authorization: failed for this provider",
		"contact admin@example.com about the secret rotation",
	} {
		if got := openCodeStderrSummary(line+"\n", nil); got != line {
			t.Fatalf("got %q, want the line unchanged %q", got, line)
		}
	}
}

// TestSoh965SummaryBoundsALongLine is the hostile marker: the patterns read a
// bounded part of a huge line, and the bound never shows part of a secret.
func TestSoh965SummaryBoundsALongLine(t *testing.T) {
	const window = 64 * 1024
	// The quoted value runs past the bound: the text after it is not read.
	long := `token="` + strings.Repeat("y", window+100) + `" after-the-bound`
	if got := openCodeStderrSummary(long, nil); got != "token=[redacted]" {
		t.Fatalf("got %q, want only the bounded part", got)
	}
	// The bound falls inside the URL's user info, before the "@" its pattern
	// needs, and the long value before it shrinks to a few characters.
	head := `token="`
	url := "https://Zq9xuser:pass@host"
	fill := window - len(head) - len(`" `) - strings.Index(url, "@") + 2
	split := head + strings.Repeat("y", fill) + `" ` + url
	if got := openCodeStderrSummary(split, nil); got != "token=[redacted]" {
		t.Fatalf("got %q, want the split URL left out", got)
	}
	// No space to go back to, and the bound falls inside a rune.
	noSpace := "https://" + strings.Repeat("u", window-95) + "@host/" + strings.Repeat("é", 200)
	want := "https://[redacted]@host/" + strings.Repeat("é", 40)
	if got := openCodeStderrSummary(noSpace, nil); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
