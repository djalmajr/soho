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
	modelFooterMatch    = "Build auto · Test Model Testprovider · high\n"
	modelFooterMismatch = "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n"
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
		{name: "both unreadable", sqlite: true, dbCode: 1, footer: "hello\n", wantOut: `"model_verified": false`, wantErr: "could not read the effective model"},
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
