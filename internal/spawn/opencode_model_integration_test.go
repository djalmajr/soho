package spawn

// Integration layer for the opencode effective-model check: fake sqlite3,
// fake hc fixtures and the transport stub. Pure-function coverage lives in
// opencode_model_unit_test.go.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// screenStubTransport answers only the visible read the effective-model
// check makes, so the source decision (database, footer, unreadable) is
// exercised without a terminal.
type screenStubTransport struct {
	transport.Transport
	screen string
	fail   bool
}

func (s *screenStubTransport) Read(_ context.Context, _ transport.Target, _ transport.Read, _ transport.Call) transport.Reply[string] {
	if s.fail {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "read failed"}}
	}
	return transport.Reply[string]{Value: s.screen, Valid: true}
}

// modelEnvFixture is the hermetic environment of the source-level tests: one
// HOME, a PATH holding only the fixture's bin, and a fake sqlite3 when the
// case names one.
func modelEnvFixture(t *testing.T, sqlite bool, dbOut string, dbCode int) (root string, env platform.Env, bin string) {
	t.Helper()
	root = t.TempDir()
	bin = filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	env = platform.Env{"HOME": root, "USERPROFILE": root, "TMPDIR": root, "PATH": bin, "SOHO_FAKECLI_CONFIG": bin}
	if sqlite {
		rule := fakecli.Rule{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: dbOut + "\n"}
		if dbCode != 0 {
			rule.Code = dbCode
			rule.Stderr = "Error: unable to open database file"
		}
		if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{rule}); err != nil {
			t.Fatal(err)
		}
	}
	return root, env, bin
}

const (
	// Each footer ends with the interactive bar line, so the native readiness
	// gate (SOH-420) sees opencode ready on platforms that run the primary
	// profile through the managed worker-exit path (Linux).
	modelFooterMatch    = "Build auto · Test Model Testprovider · high\n/repo  3.2K (1%)  ctrl+p commands\n"
	modelFooterMismatch = "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n/repo  3.2K (1%)  ctrl+p commands\n"
)

func TestOpenCodeEffectiveModelSources(t *testing.T) {
	cases := []struct {
		name          string
		sqlite        bool
		dbOut         string
		dbCode        int
		screen        string
		screenFail    bool
		wantState     openCodeModelState
		wantEffective string
	}{
		{name: "db match", sqlite: true, dbOut: `{"id":"test-model","providerID":"testprovider"}`, wantState: openCodeModelVerified, wantEffective: "testprovider/test-model"},
		{name: "db mismatch decides over a matching footer", sqlite: true, dbOut: `{"id":"other-model","providerID":"opencode-go"}`, screen: modelFooterMatch, wantState: openCodeModelMismatch, wantEffective: "opencode-go/other-model"},
		{name: "same id with another provider is a mismatch", sqlite: true, dbOut: `{"id":"test-model","providerID":"otherprov"}`, wantState: openCodeModelMismatch, wantEffective: "otherprov/test-model"},
		{name: "same provider with another id is a mismatch", sqlite: true, dbOut: `{"id":"other-model","providerID":"testprovider"}`, wantState: openCodeModelMismatch, wantEffective: "testprovider/other-model"},
		{name: "db row without provider is not readable", sqlite: true, dbOut: `{"id":"test-model"}`, screen: modelFooterMatch, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider"},
		{name: "db malformed row falls to the footer", sqlite: true, dbOut: "{oops", screen: modelFooterMatch, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider"},
		{name: "db without rows falls to the footer", sqlite: true, dbOut: "", screen: modelFooterMismatch, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "sqlite failure falls to the footer", sqlite: true, dbCode: 1, screen: modelFooterMismatch, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "sqlite absent and no footer", screen: "hello\n", wantState: openCodeModelUnreadable},
		{name: "sqlite fails and the read fails", sqlite: true, dbCode: 1, screenFail: true, wantState: openCodeModelUnreadable},
		{name: "footer without the requested tokens", sqlite: true, dbCode: 1, screen: "Build auto · Hy4 Flash Free OpenCode Go · high\n", wantState: openCodeModelMismatch, wantEffective: "Hy4 Flash Free OpenCode Go"},
		{name: "footer cut with no model segment", sqlite: true, dbCode: 1, screen: "Build auto · \n", wantState: openCodeModelUnreadable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, env, bin := modelEnvFixture(t, tc.sqlite, tc.dbOut, tc.dbCode)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &screenStubTransport{screen: tc.screen, fail: tc.screenFail}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second))
			if check.state != tc.wantState || check.effective != tc.wantEffective {
				t.Fatalf("check=%+v want state=%d effective=%q", check, tc.wantState, tc.wantEffective)
			}
			if tc.sqlite {
				// The CLI-call shape the fake received: exactly one read-only
				// query against opencode's XDG data db (the query text itself
				// is pinned purely in opencode_model_unit_test.go).
				calls, err := fakecli.ReadCalls(filepath.Join(bin, "sqlite3.calls.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				wantDB := filepath.Join(root, ".local", "share", "opencode", "opencode.db")
				if len(calls) != 1 || len(calls[0].Argv) != 3 || calls[0].Argv[0] != "-readonly" || calls[0].Argv[1] != wantDB {
					t.Fatalf("sqlite3 calls=%v, want one -readonly query on %q", calls, wantDB)
				}
			}
		})
	}
}

func TestOpenCodeFooterModel(t *testing.T) {
	cases := []struct{ name, screen, want string }{
		{name: "card footer", screen: "status\nBuild auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n", want: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "no variant", screen: "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go\n", want: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "last line wins", screen: "Build auto · Old Model · low\nBuild auto · New Model · high\n", want: "New Model"},
		{name: "crlf", screen: "Build auto · New Model · high\r\n", want: "New Model"},
		{name: "no footer", screen: "hello\n", want: ""},
		{name: "empty model segment", screen: "Build auto ·  · high\n", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := opencodeFooterModel(tc.screen); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// TestOpenCodeRecentsPathLocation: XDG_STATE_HOME wins, else <home>/.local/state.
func TestOpenCodeRecentsPathLocation(t *testing.T) {
	env := platform.Env{"HOME": "/home/u", "USERPROFILE": "/home/u", "XDG_STATE_HOME": "/xdg/state"}
	if got := OpenCodeRecentsPath(env); got != filepath.Join("/xdg/state", "opencode", "model.json") {
		t.Fatalf("got %q", got)
	}
	delete(env, "XDG_STATE_HOME")
	if got := OpenCodeRecentsPath(env); got != filepath.Join("/home/u", ".local", "state", "opencode", "model.json") {
		t.Fatalf("got %q", got)
	}
}

func TestSplitOpenCodeModelID(t *testing.T) {
	if p, id := splitOpenCodeModelID("opencode-go/hy4-flash-free"); p != "opencode-go" || id != "hy4-flash-free" {
		t.Fatalf("got %q/%q", p, id)
	}
	if p, id := splitOpenCodeModelID("a/b/c"); p != "a" || id != "b/c" {
		t.Fatalf("got %q/%q", p, id)
	}
	if p, id := splitOpenCodeModelID("solo"); p != "" || id != "solo" {
		t.Fatalf("got %q/%q", p, id)
	}
}

// TestHcOpencodeEffectiveModel is the spawn-level proof of card case 2: the
// review lane asked opencode-go/hy4-flash-free (here the fixture model) and
// opencode opened its recents model instead. A confirmed difference refuses
// with exit 7, closes the just-opened worker and names requested vs
// effective plus the recents hint; the matching model answers ready with
// effective_model and model_verified:true; an unreadable source warns and
// sets model_verified:false.
func TestHcOpencodeEffectiveModel(t *testing.T) {
	const model = "testprovider/test-model"
	cases := []struct {
		name        string
		kind        string
		sqlite      bool
		dbOut       string
		dbCode      int
		footer      string
		gateControl bool // a kind that must never run the check
		wantFail    bool
		wantOut     string // ready-JSON substring
		wantErr     string // refusal/warning substring
	}{
		{name: "db match", sqlite: true, dbOut: `{"id":"test-model","providerID":"testprovider"}`, wantOut: `"effective_model": "testprovider/test-model"`},
		{name: "db mismatch refused", sqlite: true, dbOut: `{"id":"deepseek-v4.1-flash","providerID":"opencode-go"}`, wantFail: true, wantErr: "opened model 'opencode-go/deepseek-v4.1-flash' where 'testprovider/test-model' was asked"},
		{name: "footer match after unreadable db", sqlite: true, dbCode: 1, footer: modelFooterMatch, wantOut: `"effective_model": "Test Model Testprovider"`},
		{name: "footer mismatch refused", sqlite: false, footer: modelFooterMismatch, wantFail: true, wantErr: "opened model 'DeepSeek V4.1 Flash 1017 OpenCode Go' where 'testprovider/test-model' was asked"},
		{name: "both unreadable", sqlite: true, dbCode: 1, footer: "hello\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"model_verified": false`, wantErr: "could not read the effective model"},
		{name: "other kinds keep the keys away", kind: "pi", sqlite: true, dbCode: 1, footer: "pi model • high\n", gateControl: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "opencode"
			}
			role := "writer"
			argv := []string{"writer", "--model", model, "--approvals", "full"}
			if kind == "pi" {
				// The kind gate control: a pi spawn with a model never runs
				// the opencode check, whatever the model source can read.
				role = "worker"
				argv = []string{"worker", "--model", model}
			}
			cwd, bin, state, env, ctx := hcSpawnFixture(t, role, kind)
			// The fixture pins HOME; on win32 the home resolves through
			// USERPROFILE, so the recents hint must be pinned to the same
			// fixture root there (as modelEnvFixture does) or the refusal
			// would name the real user's home on Windows.
			env["USERPROFILE"] = env.Get("HOME")
			getRecord := opencodePrimaryRecord("t7")
			if kind == "pi" {
				getRecord = hcReadyWorker
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: getRecord},
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
			)
			if tc.footer != "" {
				payload, err := json.Marshal(map[string]any{"text": tc.footer, "complete": true})
				if err != nil {
					t.Fatal(err)
				}
				rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)})
			} else {
				rules = append(rules, opencodeInputReadyRead())
			}
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			if tc.sqlite {
				rule := fakecli.Rule{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: tc.dbOut + "\n"}
				if tc.dbCode != 0 {
					rule.Code = tc.dbCode
					rule.Stderr = "Error: unable to open database file"
				}
				if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{rule}); err != nil {
					t.Fatal(err)
				}
			}
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
			kills, rms := 0, 0
			for _, c := range calls {
				if len(c.Argv) > 0 {
					if c.Argv[0] == "kill" {
						kills++
					}
					if c.Argv[0] == "rm" {
						rms++
					}
				}
			}
			if tc.wantFail {
				if exit == nil || exit.Code != 7 {
					t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
				}
				if !strings.Contains(stderr.String(), tc.wantErr) {
					t.Errorf("stderr missing %q: %s", tc.wantErr, stderr)
				}
				recents := filepath.Join(filepath.Dir(state), ".local", "state", "opencode", "model.json")
				if !strings.Contains(stderr.String(), recents) {
					t.Errorf("stderr missing the recents hint %q: %s", recents, stderr)
				}
				if kills != 1 || rms != 1 {
					t.Fatalf("close calls=%v, want the just-opened worker closed", calls)
				}
				b, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				for _, line := range strings.Split(string(b), "\n") {
					if line != "" && !strings.HasPrefix(line, "#") {
						t.Fatalf("surviving roster row %q", line)
					}
				}
				return
			}
			if exit != nil {
				t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr)
			}
			if tc.gateControl {
				if spawnJSONHasField(t, out.String(), `"model_verified"`) || spawnJSONHasField(t, out.String(), `"effective_model"`) {
					t.Fatalf("non-opencode JSON carries the model keys: %s", out)
				}
				if _, err := os.Stat(filepath.Join(bin, "sqlite3.calls.jsonl")); err == nil {
					t.Fatal("sqlite3 was called for a non-opencode kind")
				}
				return
			}
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), tc.wantOut) {
				t.Fatalf("out=%s want ready with %s", out, tc.wantOut)
			}
			if tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr) {
				t.Errorf("stderr missing %q: %s", tc.wantErr, stderr)
			}
			if kills != 0 || rms != 0 {
				t.Fatalf("unexpected close: %v", calls)
			}
			if unverified := spawnJSONHasField(t, out.String(), `"model_verified": false`); unverified != (tc.wantOut == `"model_verified": false`) {
				t.Fatalf("model_verified flag contradicts the case: %s", out)
			}
			if tc.wantOut != `"model_verified": false` && !spawnJSONHasField(t, out.String(), `"model_verified": true`) {
				t.Fatalf("a decided check must mark model_verified true: %s", out)
			}
			if hasEffective := spawnJSONHasField(t, out.String(), `"effective_model"`); hasEffective == (tc.wantOut == `"model_verified": false`) {
				t.Fatalf("effective_model presence contradicts the case: %s", out)
			}
		})
	}
}

// listedModelFixture is the hermetic environment of the pre-spawn listing
// check: one HOME, a PATH holding only the fixture's bin, a worker cwd, and
// the fake opencode when install is set.
func listedModelFixture(t *testing.T, install bool, rule fakecli.Rule) (cwd, bin string, env platform.Env) {
	t.Helper()
	root := t.TempDir()
	bin = filepath.Join(root, "bin")
	cwd = filepath.Join(root, "repo")
	for _, dir := range []string{bin, cwd} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env = platform.Env{"HOME": root, "USERPROFILE": root, "TMPDIR": root, "PATH": bin, "SOHO_FAKECLI_CONFIG": bin}
	if install {
		if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{rule}); err != nil {
			t.Fatal(err)
		}
	}
	return cwd, bin, env
}

// TestOpenCodeListedModelPreSpawn is the source-level proof of the listing
// read: the requested provider/model listed by the fake `opencode models`
// passes; an absent one refuses with the provider's listed models (or none);
// a list that cannot be obtained (absent CLI, failure, empty output) is
// unknown. Every obtained case that lets the fake answer runs exactly one
// argv-only `models` call in the worker cwd; a case the deadline kills is
// proved by the production result instead (see deadlineKilled).
//
// The timeout cases pin both budgets: a shared list that outlives five
// seconds is still cut at 5000 ms, and a private standalone catalog whose
// allowance is shortened (the production 15 s value is pinned by
// TestOpenCodeCatalogFor) is cut at its own bound and stays on the unknown
// path instead of running unbounded. A successful private case proves the
// same standalone catalog's exact argv and cwd under its production budget.
func TestOpenCodeListedModelPreSpawn(t *testing.T) {
	cases := []struct {
		name       string
		install    bool
		rule       fakecli.Rule
		standalone bool
		timeoutMS  int
		requested  string
		wantState  openCodeListedState
		wantModels string
		wantReason string
		// A deadline can interrupt the fake before it writes its call log.
		// The successful private case independently proves argv and cwd.
		skipCallLog bool
	}{
		{name: "listed", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/glm-5.3\ntestprovider/test-model\n"}, requested: "testprovider/test-model", wantState: openCodeModelListed},
		{name: "absent lists the provider models in order", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/deepseek-v4.1-flash\ntestprovider/one\nopencode-go/glm-5.3\ntestprovider/two\n"}, requested: "opencode-go/hy4-flash-free", wantState: openCodeModelNotListed, wantModels: "opencode-go/deepseek-v4.1-flash|opencode-go/glm-5.3"},
		{name: "same id under another provider is absent", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "otherprovider/test-model\n"}, requested: "testprovider/test-model", wantState: openCodeModelNotListed, wantModels: ""},
		{name: "provider with no listed models", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "otherprovider/x\n"}, requested: "testprovider/m", wantState: openCodeModelNotListed, wantModels: ""},
		{name: "provider-less request matches any provider", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "prov/x\n"}, requested: "x", wantState: openCodeModelListed},
		{name: "provider-less absence lists every model", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "a/b\nc/d\n"}, requested: "z", wantState: openCodeModelNotListed, wantModels: "a/b|c/d"},
		{name: "failing list is unknown", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Code: 3, Stderr: "boom"}, requested: "p/m", wantState: openCodeModelListUnknown},
		{name: "empty list is unknown", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "\n"}, requested: "p/m", wantState: openCodeModelListUnknown},
		{name: "absent opencode is unknown", install: false, requested: "p/m", wantState: openCodeModelListUnknown},
		{name: "shared list still times out at five seconds", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Delay: 5200, Stdout: "p/m\n"}, requested: "p/m", wantState: openCodeModelListUnknown, wantReason: "did not answer within 5000ms"},
		// The rule matches a bare `models` too, so the case does not lean on
		// the fake's exact-match 127 to notice an argv change: the call log
		// assertion below is the one that requires `models --standalone`.
		{name: "private catalog lists in the worker cwd", install: true, rule: fakecli.Rule{Argv: []string{"models"}, ArgvPrefix: true, Stdout: "p/m\n"}, standalone: true, timeoutMS: openCodeStandaloneCatalogTimeoutMS, requested: "p/m", wantState: openCodeModelListed},
		{name: "private catalog timeout is bounded", install: true, rule: fakecli.Rule{Argv: []string{"models", "--standalone"}, Delay: 600, Stdout: "p/m\n"}, standalone: true, timeoutMS: 300, requested: "p/m", wantState: openCodeModelListUnknown, wantReason: "did not answer within 300ms", skipCallLog: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, env := listedModelFixture(t, tc.install, tc.rule)
			catalog := openCodeCatalog{env: env, timeoutMS: tc.timeoutMS}
			if tc.standalone {
				catalog.args = []string{"--standalone"}
			}
			check := checkOpenCodeListedModel(cwd, tc.requested, catalog)
			if check.state != tc.wantState {
				t.Fatalf("state=%d reason=%q want %d", check.state, check.reason, tc.wantState)
			}
			if tc.wantState != openCodeModelListUnknown && check.reason != "" {
				t.Fatalf("decided check carries a reason: %q", check.reason)
			}
			if tc.wantState == openCodeModelListUnknown && check.reason == "" {
				t.Fatal("unknown check without a reason")
			}
			if tc.wantReason != "" && !strings.Contains(check.reason, tc.wantReason) {
				t.Fatalf("reason=%q want it to contain %q", check.reason, tc.wantReason)
			}
			if got := strings.Join(check.listedModels, "|"); got != tc.wantModels {
				t.Fatalf("listedModels=%v want %q", check.listedModels, tc.wantModels)
			}
			if !tc.install || tc.skipCallLog {
				return
			}
			calls, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			wantArgv := "models"
			if tc.standalone {
				wantArgv = "models --standalone"
			}
			if len(calls) != 1 || strings.Join(calls[0].Argv, " ") != wantArgv {
				t.Fatalf("opencode calls=%v, want one argv-only %q call", calls, wantArgv)
			}
			if realPath(t, calls[0].Cwd) != realPath(t, cwd) {
				t.Fatalf("models ran in %q, want the worker cwd %q", calls[0].Cwd, cwd)
			}
		})
	}
}

// TestHcOpencodeListedModelPreSpawn is the spawn-level proof of the
// pre-spawn listing check: a model the worker's standalone catalog does not
// list refuses with exit 7 before any terminal.run, sqlite read, worker close
// or roster row; a listed model lets the spawn reach the post-spawn
// effective-model check; a failing or empty list warns exactly once and the
// spawn continues; a standalone catalog that takes past five seconds still
// lists the model within its own allowance (SOH-649); a request without a
// model and another kind never call opencode or sqlite3. The fake answers the
// shared service catalog (`models`) and the standalone worker catalog
// (`models --standalone`) differently: a model only the standalone catalog
// lists passes, and one only the shared catalog lists still refuses.
func TestHcOpencodeListedModelPreSpawn(t *testing.T) {
	const model = "testprovider/test-model"
	warnPrefix := "spawn: could not list the models opencode accepts to check the model '" + model + "' asked for worker 'writer'"
	cases := []struct {
		name        string
		kind        string
		noModelFlag bool
		// shared is the shared background service catalog (`models`); nil
		// installs no rule, so that argv exits 127.
		shared *fakecli.Rule
		// standalone is the worker's private server catalog
		// (`models --standalone`); nil installs no rule.
		standalone  *fakecli.Rule
		wantFail    bool
		wantErr     string
		wantWarn    string
		gateControl bool
	}{
		{name: "absent model refused before the start", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/one\ntestprovider/two\nopencode-go/deepseek-v4.1-flash\n"}, wantFail: true, wantErr: "spawn: opencode does not list the model 'testprovider/test-model' asked for worker 'writer'; models listed for provider 'testprovider': testprovider/one, testprovider/two; opencode opens another model silently for a name it does not know, so nothing was opened"},
		{name: "listed model continues to the effective-model check", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "opencode-go/deepseek-v4.1-flash\n" + model + "\n"}},
		{name: "standalone-only model passes", shared: &fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/deepseek-v4.1-flash\n"}, standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "opencode-go/deepseek-v4.1-flash\n" + model + "\n"}},
		{name: "shared-only model still refuses", shared: &fakecli.Rule{Argv: []string{"models"}, Stdout: "testprovider/one\n" + model + "\n"}, standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/one\n"}, wantFail: true, wantErr: "spawn: opencode does not list the model 'testprovider/test-model' asked for worker 'writer'; models listed for provider 'testprovider': testprovider/one; opencode opens another model silently for a name it does not know, so nothing was opened"},
		{name: "failing list warns once and continues", wantWarn: warnPrefix + " ('opencode models' exited with status 127)"},
		{name: "empty list warns once and continues", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: ""}, wantWarn: warnPrefix + " ('opencode models' printed no models)"},
		{name: "slow standalone list past five seconds still passes", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Delay: 5200, Stdout: "opencode-go/x\n" + model + "\n"}},
		{name: "no requested model runs nothing", noModelFlag: true},
		{name: "other kinds run nothing", kind: "pi", gateControl: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "opencode"
			}
			role := "writer"
			argv := []string{"writer", "--model", model, "--approvals", "full"}
			if tc.noModelFlag {
				argv = []string{"writer", "--approvals", "full"}
			}
			if kind == "pi" {
				role = "worker"
				argv = []string{"worker", "--model", model}
			}
			cwd, bin, state, env, ctx := hcSpawnFixture(t, role, "")
			if kind == "opencode" {
				env["OPENCODE_CONFIG_DIR"] = "/cfg-dir-explicit"
			}
			argv = append([]string{argv[0], "--kind", kind}, argv[1:]...)
			getRecord := opencodePrimaryRecord("t7")
			if kind == "pi" {
				getRecord = hcReadyWorker
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: getRecord},
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
				opencodeInputReadyRead(),
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			if kind == "pi" {
				if _, err := fakecli.Install(t, bin, "pi", nil); err != nil {
					t.Fatal(err)
				}
			} else {
				var agentRules []fakecli.Rule
				if tc.shared != nil {
					agentRules = append(agentRules, *tc.shared)
				}
				if tc.standalone != nil {
					agentRules = append(agentRules, *tc.standalone)
				}
				if _, err := fakecli.InstallWithOptions(t, bin, "opencode", agentRules, fakecli.InstallOptions{CaptureEnv: []string{"OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_DIR", "OPENCODE_DISABLE_AUTOUPDATE"}}); err != nil {
					t.Fatal(err)
				}
			}
			sqliteRule := fakecli.Rule{Argv: []string{"-readonly"}, ArgvPrefix: true, Stdout: `{"id":"test-model","providerID":"testprovider"}` + "\n"}
			if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{sqliteRule}); err != nil {
				t.Fatal(err)
			}
			conn := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
			exit, out, stderr, calls := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, conn)
			kills, rms := 0, 0
			for _, c := range calls {
				if len(c.Argv) > 0 {
					if c.Argv[0] == "kill" {
						kills++
					}
					if c.Argv[0] == "rm" {
						rms++
					}
				}
			}
			sqliteCalls := func() int {
				logged, err := fakecli.ReadCalls(filepath.Join(bin, "sqlite3.calls.jsonl"))
				if err != nil {
					if os.IsNotExist(err) {
						return 0
					}
					t.Fatal(err)
				}
				return len(logged)
			}
			opencodeCalls := func() []fakecli.Call {
				logged, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
				if err != nil {
					if os.IsNotExist(err) {
						return nil
					}
					t.Fatal(err)
				}
				return logged
			}
			assertNoModelCalls := func() {
				if got := sqliteCalls(); got != 0 {
					t.Fatalf("sqlite3 calls=%d, want no effective-model read", got)
				}
				if got := opencodeCalls(); len(got) != 0 {
					t.Fatalf("opencode calls=%v, want none", got)
				}
			}
			// assertWorkerCatalog proves the one catalog read ran as the
			// worker's own: the standalone server mode, in the profile's
			// configuration and with its autoupdate switch.
			assertWorkerCatalog := func(logged []fakecli.Call) {
				t.Helper()
				if len(logged) != 1 || strings.Join(logged[0].Argv, " ") != "models --standalone" {
					t.Fatalf("opencode calls=%v, want one argv-only standalone models call", logged)
				}
				call := logged[0]
				var cfg map[string]any
				if err := json.Unmarshal([]byte(call.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
					t.Fatalf("the catalog did not get the resolved configuration: env=%v", call.Env)
				}
				if cfg["model"] != model {
					t.Fatalf("catalog configuration model=%v, want the requested %s", cfg["model"], model)
				}
				if call.Env["OPENCODE_CONFIG_DIR"] != "/cfg-dir-explicit" {
					t.Fatalf("catalog configuration dir=%q, want the resolved explicit dir", call.Env["OPENCODE_CONFIG_DIR"])
				}
				if call.Env["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
					t.Fatalf("catalog env=%v, want the worker's autoupdate switch", call.Env)
				}
			}
			if tc.wantFail {
				if exit == nil || exit.Code != 7 {
					t.Fatalf("exit=%+v out=%q stderr=%q", exit, out, stderr)
				}
				if !strings.Contains(stderr.String(), tc.wantErr) {
					t.Errorf("stderr missing %q: %s", tc.wantErr, stderr)
				}
				if run := string(conn.getWritten()); strings.Contains(run, "terminal.run") {
					t.Fatalf("a refusal must open nothing, the conn saw a start: %s", run)
				}
				if kills != 0 || rms != 0 {
					t.Fatalf("close calls=%v, want nothing opened and nothing closed", calls)
				}
				assertHcOnlyReads(t, bin, calls)
				if got := sqliteCalls(); got != 0 {
					t.Fatalf("sqlite3 calls=%d, want the pre-spawn refusal to stop before the effective-model read", got)
				}
				assertWorkerCatalog(opencodeCalls())
				b, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				for _, line := range strings.Split(string(b), "\n") {
					if line != "" && !strings.HasPrefix(line, "#") {
						t.Fatalf("surviving roster row %q", line)
					}
				}
				return
			}
			if tc.noModelFlag {
				// The pre-existing native-profile refusal (spawn requires an
				// explicit model for hc opencode) stays as it was; this case
				// proves the listing check adds nothing when no model was
				// requested.
				if exit == nil || exit.Code != 2 || !strings.Contains(exit.Error()+stderr.String(), "model reference is malformed") {
					t.Fatalf("exit=%+v stderr=%q, want the existing malformed-model refusal", exit, stderr)
				}
				if strings.Contains(stderr.String(), "could not list the models opencode accepts") {
					t.Fatalf("a model-less spawn warned about the listing: %s", stderr)
				}
				assertNoModelCalls()
				return
			}
			if exit != nil {
				t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr)
			}
			if tc.wantWarn != "" {
				if got := strings.Count(stderr.String(), tc.wantWarn); got != 1 {
					t.Fatalf("warning %q seen %d times, want exactly one: %s", tc.wantWarn, got, stderr)
				}
			} else if strings.Contains(stderr.String(), "could not list the models opencode accepts") {
				t.Fatalf("the catalog was not read within its allowance: %s", stderr)
			}
			if tc.gateControl {
				if spawnJSONHasField(t, out.String(), `"model_verified"`) || spawnJSONHasField(t, out.String(), `"effective_model"`) {
					t.Fatalf("non-opencode JSON carries the model keys: %s", out)
				}
				if strings.Contains(stderr.String(), "could not list the models opencode accepts") {
					t.Fatalf("a gated spawn warned about the listing: %s", stderr)
				}
				assertNoModelCalls()
				return
			}
			if !spawnJSONHasField(t, out.String(), `"status": "ready"`) || !spawnJSONHasField(t, out.String(), `"effective_model": "`+model+`"`) {
				t.Fatalf("out=%s want ready with effective_model %s", out, model)
			}
			assertWorkerCatalog(opencodeCalls())
			if tc.wantWarn != "" && sqliteCalls() == 0 {
				t.Fatalf("the post-spawn effective-model check did not run after the warning: %s", stderr)
			}
			if kills != 0 || rms != 0 {
				t.Fatalf("unexpected close: %v", calls)
			}
		})
	}
}

// TestHcOpencodeEffectiveModelChecksOnce: on transport=hc the effective-model
// check runs once, inside the hc start, at the terminal address. A footer
// verified there yields model_verified true with no "unverified" warning and a
// single database query (review finding F1 of SOH-548: a second, legacy-path
// check read the agent name as a target and warned falsely).
func TestHcOpencodeEffectiveModelChecksOnce(t *testing.T) {
	const model = "testprovider/test-model"
	argv := []string{"writer", "--model", model, "--approvals", "full"}
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "writer", "opencode")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: opencodePrimaryRecord("t7")},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
	)
	payload, _ := json.Marshal(map[string]any{"text": modelFooterMatch, "complete": true})
	rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(payload)})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file"}}); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit != nil {
		t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr)
	}
	if n := strings.Count(stderr.String(), "could not read the effective model"); n != 0 {
		t.Fatalf("unverified warnings = %d, want 0; stderr=%s", n, stderr)
	}
	if !strings.Contains(out.String(), `"model_verified":true`) {
		t.Fatalf("stdout lacks model_verified true: %s", out)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "sqlite3.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("sqlite3 calls = %d, want 1 (the check ran more than once)", len(calls))
	}
}
