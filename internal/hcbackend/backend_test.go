package hcbackend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

func TestMain(m *testing.M) { fakecli.RunTests(m) }

// StatusOfRecord exposes stateOf without changing it: the exported word
// must equal the rule every backend caller already uses, including the
// finished, string-status and missing-status cases.
func TestStatusOfRecordSharesStateOfRule(t *testing.T) {
	for _, tc := range []struct{ name, record, want string }{
		{"finished without status", `{"state":"finished","exit_code":0}`, "gone"},
		{"finished with done status", `{"state":"finished","status":{"state":"done"}}`, "gone"},
		{"live working", `{"state":"live","status":{"state":"working"}}`, "working"},
		{"live string status", `{"state":"live","status":"blocked"}`, "blocked"},
		{"live without status", `{"state":"live"}`, "unknown"},
		{"live with null status", `{"state":"live","status":null}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, err := jsonjs.Parse([]byte(tc.record))
			if err != nil {
				t.Fatal(err)
			}
			obj, ok := value.(*jsonjs.Object)
			if !ok {
				t.Fatalf("record = %T, want object", value)
			}
			if got := StatusOfRecord(obj); got != tc.want || got != stateOf(obj) {
				t.Fatalf("StatusOfRecord = %q, stateOf = %q, want %q", got, stateOf(obj), tc.want)
			}
		})
	}
}

func TestCurrentCwdProjectionPreservesCwd(t *testing.T) {
	for _, tc := range []struct {
		name, body, cwd, current string
	}{
		{"both", `"cwd":"/start","foreground":{"cwd":"/current"}`, "/start", "/current"},
		{"foreground-only", `"foreground":{"cwd":"/current"}`, "/current", "/current"},
		{"absent", `"cwd":"/start"`, "/start", ""},
		{"empty", `"cwd":"/start","foreground":{"cwd":""}`, "/start", ""},
		{"null", `"cwd":"/start","foreground":{"cwd":null}`, "/start", ""},
		{"number", `"cwd":"/start","foreground":{"cwd":42}`, "/start", ""},
		{"object", `"cwd":"/start","foreground":{"cwd":{}}`, "/start", ""},
		{"foreground-null", `"cwd":"/start","foreground":null`, "/start", ""},
		{"foreground-number", `"cwd":"/start","foreground":42`, "/start", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := `{"address":"t7","state":"live",` + tc.body + `}`
			env, calls := fakeHc(t, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, Stdout: record},
				{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + record + `]}`},
			})
			b := &backend{env: env, client: hc.New(env)}
			get := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
			list := b.List(context.Background(), transport.Scope{All: true}, transport.Call{})
			if get.Err != nil || !get.Valid || list.Err != nil || !list.Valid || len(list.Value) != 1 {
				t.Fatalf("get=%+v list=%+v", get, list)
			}
			for _, terminal := range []transport.Terminal{get.Value, list.Value[0]} {
				if terminal.Cwd != tc.cwd || terminal.CurrentCwd != tc.current {
					t.Errorf("Cwd=%q CurrentCwd=%q want %q, %q", terminal.Cwd, terminal.CurrentCwd, tc.cwd, tc.current)
				}
			}
			wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}, {"ls", "--json"}})
		})
	}
}

// fakeHc installs a fake hc binary with the given rules and returns the
// environment (HC_TERMINAL_ID set to t1) and the recorded-calls reader.
func fakeHc(t *testing.T, rules []fakecli.Rule) (platform.Env, func() []fakecli.Call) {
	t.Helper()
	dir := t.TempDir()
	if _, err := fakecli.Install(t, dir, "hc", rules); err != nil {
		t.Fatal(err)
	}
	list := fakecli.Env(testutil.CleanEnv(t), dir)
	env := platform.Env{}
	for _, item := range list {
		if k, v, ok := strings.Cut(item, "="); ok {
			env[k] = v
		}
	}
	env["HC_TERMINAL_ID"] = "t1"
	return env, func() []fakecli.Call {
		calls, err := fakecli.ReadCallsForConfig(filepath.Join(env["SOHO_FAKECLI_CONFIG"], "hc.json"))
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			t.Fatal(err)
		}
		return calls
	}
}

// wantArgv asserts the recorded call argvs, in order.
func wantArgv(t *testing.T, calls []fakecli.Call, want [][]string) {
	t.Helper()
	if len(calls) != len(want) {
		t.Fatalf("calls=%d want %d: %#v", len(calls), len(want), calls)
	}
	for i := range want {
		if !reflect.DeepEqual(calls[i].Argv, want[i]) {
			t.Fatalf("call %d argv %#v want %#v", i, calls[i].Argv, want[i])
		}
	}
}

// TestBackendGet: the state read issues one hc get, maps the record's
// status, and maps the failures (exit 3 is gone, another error is
// unavailable with the cause).
func TestBackendGet(t *testing.T) {
	const liveWorking = `{"address":"t7","name":"w7","state":"live","status":{"state":"working"},"turn":5}`

	t.Run("live working: one get, mapped state and turn", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: liveWorking}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if !rep.Valid {
			t.Fatal("not valid")
		}
		if rep.Value.State != "working" {
			t.Fatalf("state %q want working", rep.Value.State)
		}
		if string(rep.Value.Sequence) != "5" {
			t.Fatalf("sequence %q want 5", rep.Value.Sequence)
		}
		if rep.Value.PaneID != "t7" || rep.Value.Name != "w7" {
			t.Fatalf("pane/name %q/%q want t7/w7", rep.Value.PaneID, rep.Value.Name)
		}
		wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
	})

	t.Run("exit 3 is gone with no error", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if !rep.Valid {
			t.Fatal("not valid")
		}
		if rep.Value.State != "gone" {
			t.Fatalf("state %q want gone", rep.Value.State)
		}
		wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
	})

	t.Run("a finished terminal is gone", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished","status":null,"turn":9}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if rep.Value.State != "gone" {
			t.Fatalf("state %q want gone", rep.Value.State)
		}
		if string(rep.Value.Sequence) != "9" {
			t.Fatalf("sequence %q want 9", rep.Value.Sequence)
		}
	})

	t.Run("a live terminal with a null status is unknown", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","status":null}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if rep.Value.State != "unknown" {
			t.Fatalf("state %q want unknown", rep.Value.State)
		}
		if rep.Value.Sequence != nil {
			t.Fatalf("sequence %v want none", rep.Value.Sequence)
		}
	})

	t.Run("each 7501 word maps to itself", func(t *testing.T) {
		for _, word := range []string{"idle", "blocked", "done", "error"} {
			word := word
			t.Run(word, func(t *testing.T) {
				env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"` + word + `"},"turn":1}`}})
				b := &backend{env: env, client: hc.New(env)}
				rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
				if rep.Err != nil {
					t.Fatalf("err: %v", rep.Err)
				}
				if rep.Value.State != word {
					t.Fatalf("state %q want %s", rep.Value.State, word)
				}
			})
		}
	})

	t.Run("detailed native shape projects identity hints and cwd", func(t *testing.T) {
		const nativeDetailed = `{
  "address": "t2c",
  "name": null,
  "state": "live",
  "pid": 54449,
  "labels": {"soho.session": "sDetailed"},
  "status": {"app": "codex", "state": "working"},
  "foreground": {"name": "codex", "pid": 54449, "cwd": "/repo/path"}
}`
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t2c", "--json"}, Stdout: nativeDetailed}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t2c"}, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
		}
		if rep.Value.PaneID != "t2c" || rep.Value.Target.ID != "t2c" {
			t.Fatalf("pane/target %q/%q want t2c", rep.Value.PaneID, rep.Value.Target.ID)
		}
		if rep.Value.WorkspaceID != "sDetailed" {
			t.Fatalf("workspace %q want sDetailed", rep.Value.WorkspaceID)
		}
		if rep.Value.Cwd != "/repo/path" {
			t.Fatalf("cwd %q want /repo/path", rep.Value.Cwd)
		}
		if rep.Value.State != "working" {
			t.Fatalf("state %q want working", rep.Value.State)
		}
		if rep.Value.NativeState != "live" {
			t.Fatalf("native state %q want live", rep.Value.NativeState)
		}
		if !reflect.DeepEqual(rep.Value.ProgramHints, []string{"codex"}) {
			t.Fatalf("hints %#v want [codex]", rep.Value.ProgramHints)
		}
		if rep.Value.LaunchProfile != "" {
			t.Fatalf("launch profile %q want empty (the fixture carries no launch profile label)", rep.Value.LaunchProfile)
		}
		if rep.Value.Reported {
			t.Fatal("reported true without a top-level reported flag in the fixture")
		}
		if rep.Value.ReporterApp != "codex" {
			t.Fatalf("reporter app %q want codex (the fixture's status.app)", rep.Value.ReporterApp)
		}
	})

	t.Run("string status maps to state word directly", func(t *testing.T) {
		const stringStatus = `{"address":"t2c","state":"live","status":"working"}`
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t2c", "--json"}, Stdout: stringStatus}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t2c"}, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
		}
		if rep.Value.State != "working" {
			t.Fatalf("state %q want working", rep.Value.State)
		}
	})

	t.Run("NativeState lifecycle decoding", func(t *testing.T) {
		cases := []struct {
			name       string
			json       string
			wantNative string
			wantState  string
		}{
			{
				name:       "live lifecycle with working status",
				json:       `{"address":"t2c","state":"live","status":{"state":"working"}}`,
				wantNative: "live",
				wantState:  "working",
			},
			{
				name:       "missing native state",
				json:       `{"address":"t2c","status":{"state":"working"}}`,
				wantNative: "",
				wantState:  "working",
			},
			{
				name:       "numeric native state",
				json:       `{"address":"t2c","state":123,"status":{"state":"working"}}`,
				wantNative: "",
				wantState:  "working",
			},
			{
				name:       "null native state",
				json:       `{"address":"t2c","state":null,"status":{"state":"working"}}`,
				wantNative: "",
				wantState:  "working",
			},
			{
				name:       "finished native state",
				json:       `{"address":"t2c","state":"finished","status":{"state":"working"}}`,
				wantNative: "finished",
				wantState:  "gone",
			},
			{
				name:       "raw live with unknown/missing activity",
				json:       `{"address":"t2c","state":"live"}`,
				wantNative: "live",
				wantState:  "unknown",
			},
			{
				name:       "literal address-only detail",
				json:       `{"address":"t2c"}`,
				wantNative: "",
				wantState:  "unknown",
			},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t2c", "--json"}, Stdout: tc.json}})
				b := &backend{env: env, client: hc.New(env)}
				rep := b.Get(context.Background(), transport.Target{ID: "t2c"}, transport.Call{})
				if rep.Err != nil || !rep.Valid {
					t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
				}
				if rep.Value.NativeState != tc.wantNative {
					t.Fatalf("NativeState=%q want %q", rep.Value.NativeState, tc.wantNative)
				}
				if rep.Value.State != tc.wantState {
					t.Fatalf("State=%q want %q", rep.Value.State, tc.wantState)
				}
			})
		}
	})

	t.Run("another failure is unavailable with the cause", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"core exploded"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil {
			t.Fatal("no err")
		}
		if rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("kind %q want unavailable", rep.Err.Kind)
		}
		if !strings.Contains(rep.Err.Message, "core exploded") {
			t.Fatalf("message %q lacks the cause", rep.Err.Message)
		}
		if rep.Value.State != "unavailable" {
			t.Fatalf("state %q want unavailable", rep.Value.State)
		}
	})

	t.Run("a machine target is the machine-prefixed address", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "m1/t7", "--json"}, Stdout: liveWorking}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{Machine: "m1", ID: "t7"}, transport.Call{})
		if rep.Err != nil || rep.Value.State != "working" {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "m1/t7", "--json"}})
	})

	t.Run("a missing binary is unavailable", func(t *testing.T) {
		b := &backend{env: platform.Env{"HC_TERMINAL_ID": "t1"}, client: hc.New(platform.Env{})}
		b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			return platform.RunResult{NotFound: true}
		}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil {
			t.Fatal("no err")
		}
		if rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("kind %q want unavailable", rep.Err.Kind)
		}
		if !strings.Contains(rep.Err.Message, "hc CLI not found in PATH") {
			t.Fatalf("message %q", rep.Err.Message)
		}
		if rep.Value.State != "unavailable" {
			t.Fatalf("state %q want unavailable", rep.Value.State)
		}
	})

	t.Run("a non-object body is a protocol failure", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `[1,2]`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol {
			t.Fatalf("err: %+v", rep.Err)
		}
		if rep.Valid {
			t.Fatal("valid on a protocol failure")
		}
	})
}

// TestGetNativePID proves that Get projects only the hc record's own
// top-level positive integer pid. A nested foreground pid, a string, a
// fraction, an exponent, null, a boolean, zero, a negative and an overflow
// all stay zero; no value is guessed from the caller and no second process
// query is issued. Live, finished and every prior metadata field are kept.
func TestGetNativePID(t *testing.T) {
	target := transport.Target{ID: "t7"}
	cases := []struct {
		name string
		json string
		want int64
	}{
		{"top-level pid", `{"address":"t7","state":"live","status":{"state":"working"},"pid":54449}`, 54449},
		{"top-level pid wins over nested foreground", `{"address":"t7","state":"live","status":{"state":"working"},"pid":54449,"foreground":{"name":"codex","pid":11111}}`, 54449},
		{"nested foreground pid alone is unknown", `{"address":"t7","state":"live","status":{"state":"working"},"foreground":{"name":"codex","pid":11111}}`, 0},
		{"missing pid", `{"address":"t7","state":"live","status":{"state":"idle"}}`, 0},
		{"zero pid", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":0}`, 0},
		{"negative pid", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":-7}`, 0},
		{"string pid is not coerced", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":"54449"}`, 0},
		{"fraction pid is not truncated", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":54449.5}`, 0},
		{"exponent pid is not expanded", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":1e3}`, 0},
		{"null pid", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":null}`, 0},
		{"boolean pid", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":true}`, 0},
		{"overflowing pid", `{"address":"t7","state":"live","status":{"state":"idle"},"pid":9223372036854775808}`, 0},
		{"finished terminal keeps its pid and gone state", `{"address":"t7","state":"finished","status":{"state":"done"},"pid":54449}`, 54449},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: tc.json}})
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Get(context.Background(), target, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
			}
			if rep.Value.NativePID != tc.want {
				t.Fatalf("NativePID=%d want %d", rep.Value.NativePID, tc.want)
			}
			wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
		})
	}

	t.Run("a typed pid leaves live status and all prior metadata intact", func(t *testing.T) {
		const record = `{"address":"t7","name":"w7","state":"live","turn":5,"reported":true,"labels":{"soho.session":"s7","soho.launch_profile":"opencode"},"status":{"state":"working","app":"opencode","msg":"in progress"},"cwd":"/proj","pid":54449,"foreground":{"name":"codex","pid":11111}}`
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: record}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), target, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
		}
		wantTerminalFields(t, rep.Value, transport.Terminal{
			Target:        target,
			Name:          "w7",
			PaneID:        "t7",
			State:         "working",
			NativeState:   "live",
			NativePID:     54449,
			Sequence:      json.RawMessage(`5`),
			Msg:           "in progress",
			Cwd:           "/proj",
			WorkspaceID:   "s7",
			ProgramHints:  []string{"opencode", "codex"},
			LaunchProfile: "opencode",
			Reported:      true,
			ReporterApp:   "opencode",
		})
	})
}

// wantTerminalFields asserts the strict per-field projection of one Get
// reply, so a drift in any state, identity or metadata field fails with the
// field named.
func wantTerminalFields(t *testing.T, got, want transport.Terminal) {
	t.Helper()
	if got.Target != want.Target {
		t.Fatalf("target %+v want %+v", got.Target, want.Target)
	}
	if got.Name != want.Name {
		t.Fatalf("name %q want %q", got.Name, want.Name)
	}
	if got.PaneID != want.PaneID {
		t.Fatalf("pane %q want %q", got.PaneID, want.PaneID)
	}
	if got.State != want.State {
		t.Fatalf("state %q want %q", got.State, want.State)
	}
	if got.NativeState != want.NativeState {
		t.Fatalf("native state %q want %q", got.NativeState, want.NativeState)
	}
	if got.NativePID != want.NativePID {
		t.Fatalf("native pid %d want %d", got.NativePID, want.NativePID)
	}
	if string(got.Sequence) != string(want.Sequence) {
		t.Fatalf("sequence %q want %q", got.Sequence, want.Sequence)
	}
	if got.Msg != want.Msg {
		t.Fatalf("msg %q want %q", got.Msg, want.Msg)
	}
	if got.Cwd != want.Cwd {
		t.Fatalf("cwd %q want %q", got.Cwd, want.Cwd)
	}
	if got.WorkspaceID != want.WorkspaceID {
		t.Fatalf("workspace %q want %q", got.WorkspaceID, want.WorkspaceID)
	}
	if !reflect.DeepEqual(got.ProgramHints, want.ProgramHints) {
		t.Fatalf("hints %#v want %#v", got.ProgramHints, want.ProgramHints)
	}
	if got.LaunchProfile != want.LaunchProfile {
		t.Fatalf("launch profile %q want %q", got.LaunchProfile, want.LaunchProfile)
	}
	if got.Reported != want.Reported {
		t.Fatalf("reported %v want %v", got.Reported, want.Reported)
	}
	if got.ReporterApp != want.ReporterApp {
		t.Fatalf("reporter app %q want %q", got.ReporterApp, want.ReporterApp)
	}
}

// TestGetLaunchProfileMetadata: Get projects the source metadata strictly
// from the hc get record — an actual string at the exact soho.launch_profile
// label key, the actual bool true at the top-level reported flag, an actual
// string at status.app — and leaves each at its zero value when the key is
// missing, null or of another type, never coercing; the state and identity
// projection is unchanged, live and finished alike. The expectations are
// hand-written from the fixtures, not built from the implementation.
func TestGetLaunchProfileMetadata(t *testing.T) {
	target := transport.Target{ID: "t7"}
	cases := []struct {
		name string
		json string
		want transport.Terminal
	}{
		{
			name: "known profile, reported true, app opencode, live working",
			json: `{"address":"t7","name":"w7","state":"live","turn":5,"reported":true,"labels":{"soho.session":"s7","soho.launch_profile":"opencode"},"status":{"state":"working","app":"opencode","msg":"in progress"},"cwd":"/proj"}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				Name:          "w7",
				PaneID:        "t7",
				State:         "working",
				NativeState:   "live",
				Sequence:      json.RawMessage(`5`),
				Msg:           "in progress",
				Cwd:           "/proj",
				WorkspaceID:   "s7",
				ProgramHints:  []string{"opencode"},
				LaunchProfile: "opencode",
				Reported:      true,
				ReporterApp:   "opencode",
			},
		},
		{
			name: "no labels, no reported flag, no status app: zero metadata, address session",
			json: `{"address":"t7","name":"w7","state":"live","status":{"state":"idle"},"turn":1}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				Name:        "w7",
				PaneID:      "t7",
				State:       "idle",
				NativeState: "live",
				Sequence:    json.RawMessage(`1`),
				WorkspaceID: "hc-t7",
			},
		},
		{
			name: "null labels: profile zero, session falls back to the address",
			json: `{"address":"t7","state":"live","labels":null,"status":{"state":"idle"}}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "idle",
				NativeState: "live",
				WorkspaceID: "hc-t7",
			},
		},
		{
			name: "non-map labels: profile zero, session falls back to the address",
			json: `{"address":"t7","state":"live","labels":"s7","status":{"state":"idle"}}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "idle",
				NativeState: "live",
				WorkspaceID: "hc-t7",
			},
		},
		{
			name: "label absent from the labels: profile zero, session kept",
			json: `{"address":"t7","state":"live","labels":{"soho.session":"s7"},"status":{"state":"idle"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "s7",
				LaunchProfile: "",
			},
		},
		{
			name: "null label: profile zero, session kept",
			json: `{"address":"t7","state":"live","labels":{"soho.session":"s7","soho.launch_profile":null},"status":{"state":"idle"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "s7",
				LaunchProfile: "",
			},
		},
		{
			name: "numeric label: profile zero, never coerced to a string",
			json: `{"address":"t7","state":"live","labels":{"soho.launch_profile":7},"status":{"state":"idle"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				LaunchProfile: "",
			},
		},
		{
			name: "reported false with profile and app present: reported stays false",
			json: `{"address":"t7","state":"live","reported":false,"labels":{"soho.launch_profile":"codex"},"status":{"state":"idle","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      false,
				ReporterApp:   "codex",
			},
		},
		{
			name: "reported absent with profile and app present: reported stays false",
			json: `{"address":"t7","state":"live","labels":{"soho.launch_profile":"codex"},"status":{"state":"idle","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      false,
				ReporterApp:   "codex",
			},
		},
		{
			name: "reported null: reported stays false",
			json: `{"address":"t7","state":"live","reported":null,"labels":{"soho.launch_profile":"codex"},"status":{"state":"idle","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      false,
				ReporterApp:   "codex",
			},
		},
		{
			name: "reported string true: never coerced to a bool",
			json: `{"address":"t7","state":"live","reported":"true","labels":{"soho.launch_profile":"codex"},"status":{"state":"idle","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      false,
				ReporterApp:   "codex",
			},
		},
		{
			name: "reported number one: never coerced to a bool",
			json: `{"address":"t7","state":"live","reported":1,"labels":{"soho.launch_profile":"codex"},"status":{"state":"idle","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "idle",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      false,
				ReporterApp:   "codex",
			},
		},
		{
			name: "status absent: app zero, live terminal is unknown",
			json: `{"address":"t7","state":"live","reported":true,"labels":{"soho.launch_profile":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				PaneID:        "t7",
				State:         "unknown",
				NativeState:   "live",
				WorkspaceID:   "hc-t7",
				LaunchProfile: "codex",
				Reported:      true,
				ReporterApp:   "",
			},
		},
		{
			name: "null status: app zero, live terminal is unknown",
			json: `{"address":"t7","state":"live","reported":true,"status":null}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "unknown",
				NativeState: "live",
				WorkspaceID: "hc-t7",
				Reported:    true,
				ReporterApp: "",
			},
		},
		{
			name: "string status: app zero, state maps to the word",
			json: `{"address":"t7","state":"live","reported":true,"status":"working"}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "working",
				NativeState: "live",
				WorkspaceID: "hc-t7",
				Reported:    true,
				ReporterApp: "",
			},
		},
		{
			name: "app absent from the status: app zero",
			json: `{"address":"t7","state":"live","status":{"state":"working"}}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "working",
				NativeState: "live",
				WorkspaceID: "hc-t7",
				ReporterApp: "",
			},
		},
		{
			name: "null app: app zero",
			json: `{"address":"t7","state":"live","status":{"state":"working","app":null}}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "working",
				NativeState: "live",
				WorkspaceID: "hc-t7",
				ReporterApp: "",
			},
		},
		{
			name: "numeric app: never coerced to a string",
			json: `{"address":"t7","state":"live","status":{"state":"working","app":3}}`,
			want: transport.Terminal{
				Target:      transport.Target{ID: "t7"},
				PaneID:      "t7",
				State:       "working",
				NativeState: "live",
				WorkspaceID: "hc-t7",
				ReporterApp: "",
			},
		},
		{
			name: "finished terminal: metadata independent of the gone state",
			json: `{"address":"t7","name":"w7","state":"finished","turn":9,"reported":true,"labels":{"soho.session":"s7","soho.launch_profile":"codex"},"status":{"state":"done","app":"codex"}}`,
			want: transport.Terminal{
				Target:        transport.Target{ID: "t7"},
				Name:          "w7",
				PaneID:        "t7",
				State:         "gone",
				NativeState:   "finished",
				Sequence:      json.RawMessage(`9`),
				WorkspaceID:   "s7",
				ProgramHints:  []string{"codex"},
				LaunchProfile: "codex",
				Reported:      true,
				ReporterApp:   "codex",
			},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: tc.json}})
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Get(context.Background(), target, transport.Call{})
			if rep.Err != nil || !rep.Valid {
				t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
			}
			wantTerminalFields(t, rep.Value, tc.want)
		})
	}

	t.Run("exit 3 is gone with zero metadata", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Get(context.Background(), target, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("get failed: err=%v valid=%v", rep.Err, rep.Valid)
		}
		wantTerminalFields(t, rep.Value, transport.Terminal{Target: target, State: "gone"})
	})
}

// TestBackendList: the roster read issues one hc ls filtered on the
// soho.session label (mandatory), after the one session read.
func TestBackendList(t *testing.T) {
	const twoTerminals = `{"terminals":[` +
		`{"address":"t7","name":"w7","state":"live","status":{"state":"working"},"turn":5},` +
		`{"address":"t8","name":"w8","state":"live","status":{"state":"idle"},"turn":1}` +
		`],"hidden_finished":0}`

	t.Run("label present: the label filters the ls", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"s9"}}`},
			{Argv: []string{"ls", "--label", "soho.session=s9", "--json"}, Stdout: twoTerminals},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.List(context.Background(), transport.Scope{}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if !rep.Valid || len(rep.Value) != 2 {
			t.Fatalf("rep: %+v", rep)
		}
		want := []struct{ id, name, state, seq string }{
			{"t7", "w7", "working", "5"},
			{"t8", "w8", "idle", "1"},
		}
		for i, w := range want {
			got := rep.Value[i]
			if got.Target.ID != w.id || got.PaneID != w.id || got.Name != w.name || got.State != w.state || string(got.Sequence) != w.seq {
				t.Fatalf("terminal %d: %+v want %v", i, got, w)
			}
		}
		wantArgv(t, calls(), [][]string{
			{"get", "t1", "--json"},
			{"ls", "--label", "soho.session=s9", "--json"},
		})
	})

	t.Run("label absent: the fallback id filters the ls", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live"}`},
			{Argv: []string{"ls", "--label", "soho.session=hc-t1", "--json"}, Stdout: `{"terminals":[]}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.List(context.Background(), transport.Scope{}, transport.Call{})
		if rep.Err != nil || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		if len(rep.Value) != 0 {
			t.Fatalf("len %d want 0", len(rep.Value))
		}
		wantArgv(t, calls(), [][]string{
			{"get", "t1", "--json"},
			{"ls", "--label", "soho.session=hc-t1", "--json"},
		})
	})

	t.Run("outside an hc terminal: no ls, unavailable", func(t *testing.T) {
		env, calls := fakeHc(t, nil)
		delete(env, "HC_TERMINAL_ID")
		b := &backend{env: env, client: hc.New(env)}
		rep := b.List(context.Background(), transport.Scope{}, transport.Call{})
		if rep.Err == nil {
			t.Fatal("no err")
		}
		if rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("kind %q want unavailable", rep.Err.Kind)
		}
		if got := calls(); len(got) != 0 {
			t.Fatalf("calls %v want none", got)
		}
	})

	t.Run("a failed ls is unavailable with the cause", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live"}`},
			{Argv: []string{"ls", "--label", "soho.session=hc-t1", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"core down"}}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.List(context.Background(), transport.Scope{}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("err: %+v", rep.Err)
		}
		if !strings.Contains(rep.Err.Message, "core down") {
			t.Fatalf("message %q", rep.Err.Message)
		}
	})

	t.Run("a non-object terminal in the list is a protocol failure", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live"}`},
			{Argv: []string{"ls", "--label", "soho.session=hc-t1", "--json"}, Stdout: `{"terminals":[7]}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.List(context.Background(), transport.Scope{}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol {
			t.Fatalf("err: %+v", rep.Err)
		}
	})
}

// TestBackendRead: the screen read maps the source to --lines, keeps the
// raw record on the Process, and refuses an unknown source without a launch.
func TestBackendRead(t *testing.T) {
	const readRec = `{"text":"screen line\n","complete":true,"how":"screen"}`

	t.Run("visible: --lines 0, text and raw record kept", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: readRec}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Read(context.Background(), transport.Target{ID: "t7"}, transport.Read{Source: "visible"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if rep.Value != "screen line\n" {
			t.Fatalf("value %q", rep.Value)
		}
		if rep.Process.Status == nil || *rep.Process.Status != 0 {
			t.Fatalf("process status %v", rep.Process.Status)
		}
		if !strings.Contains(rep.Process.Stdout, `"how":"screen"`) {
			t.Fatalf("raw record not kept: %q", rep.Process.Stdout)
		}
		wantArgv(t, calls(), [][]string{{"read", "t7", "--lines", "0", "--json"}})
	})

	t.Run("recent-unwrapped: the request's lines", func(t *testing.T) {
		lines := 40
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: readRec}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Read(context.Background(), transport.Target{ID: "t7"}, transport.Read{Source: "recent-unwrapped", Lines: &lines}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		wantArgv(t, calls(), [][]string{{"read", "t7", "--lines", "40", "--json"}})
	})

	t.Run("recent-unwrapped without lines: the documented default", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: readRec}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Read(context.Background(), transport.Target{ID: "t7"}, transport.Read{Source: "recent-unwrapped"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		wantArgv(t, calls(), [][]string{{"read", "t7", "--lines", "40", "--json"}})
	})

	t.Run("an unknown source is unsupported without a launch", func(t *testing.T) {
		env, calls := fakeHc(t, nil)
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Read(context.Background(), transport.Target{ID: "t7"}, transport.Read{Source: "bogus"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported {
			t.Fatalf("err: %+v", rep.Err)
		}
		if got := calls(); len(got) != 0 {
			t.Fatalf("calls %v want none", got)
		}
	})

	t.Run("exit 3 is not-found", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Read(context.Background(), transport.Target{ID: "t7"}, transport.Read{Source: "visible"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureNotFound {
			t.Fatalf("err: %+v", rep.Err)
		}
	})
}

// TestBackendKeys: the key send maps soho's names to hc's lowercase names,
// one launch, and refuses an unmapped key without a launch.
func TestBackendKeys(t *testing.T) {
	t.Run("Enter maps to enter", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", "enter", "--json"}, Stdout: `{"status":"working","turn":3}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, "Enter", false, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if !rep.Value || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"keys", "t7", "enter", "--json"}})
	})

	for _, pair := range []struct{ soho, hcName string }{
		{"enter", "enter"},
		{"ctrl+u", "ctrl+u"},
		{"shift+tab", "shift+tab"},
		{"esc", "esc"},
	} {
		pair := pair
		t.Run(pair.soho+" passes through as "+pair.hcName, func(t *testing.T) {
			env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", pair.hcName, "--json"}, Stdout: `{"turn":3}`}})
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, pair.soho, true, transport.Call{})
			if rep.Err != nil || !rep.Value {
				t.Fatalf("rep: %+v", rep)
			}
			wantArgv(t, calls(), [][]string{{"keys", "t7", pair.hcName, "--json"}})
		})
	}

	for _, key := range []string{"a", "/", "-", ".", ":", "0", "space"} {
		key := key
		t.Run("safe key "+strconv.Quote(key)+" passes through", func(t *testing.T) {
			env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", key, "--json"}, Stdout: `{"turn":3}`}})
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, key, true, transport.Call{})
			if rep.Err != nil || !rep.Value || !rep.Valid {
				t.Fatalf("rep: %+v", rep)
			}
			wantArgv(t, calls(), [][]string{{"keys", "t7", key, "--json"}})
		})
	}

	for _, key := range []string{"é", "ab", "ctrl+x", " "} {
		key := key
		t.Run("unsafe key "+strconv.Quote(key)+" is refused without a launch", func(t *testing.T) {
			env, calls := fakeHc(t, nil)
			b := &backend{env: env, client: hc.New(env)}
			rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, key, false, transport.Call{})
			if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported {
				t.Fatalf("err: %+v", rep.Err)
			}
			if !strings.Contains(rep.Err.Message, strconv.Quote(key)) {
				t.Fatalf("message %q", rep.Err.Message)
			}
			if got := calls(); len(got) != 0 {
				t.Fatalf("calls %v want none", got)
			}
		})
	}

	t.Run("a mapped single character keeps its map entry", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", "t", "--json"}, Stdout: `{"turn":3}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, "t", true, transport.Call{})
		if rep.Err != nil || !rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"keys", "t7", "t", "--json"}})
	})

	t.Run("an unmapped key is unsupported without a launch", func(t *testing.T) {
		env, calls := fakeHc(t, nil)
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, "bogus+x", false, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported {
			t.Fatalf("err: %+v", rep.Err)
		}
		if !strings.Contains(rep.Err.Message, "bogus+x") {
			t.Fatalf("message %q", rep.Err.Message)
		}
		if got := calls(); len(got) != 0 {
			t.Fatalf("calls %v want none", got)
		}
	})

	t.Run("exit 3 is not-found", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", "enter", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, "Enter", false, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureNotFound {
			t.Fatalf("err: %+v", rep.Err)
		}
	})

	t.Run("another failure is unavailable with the cause", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"keys", "t7", "enter", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"no keyboard"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Keys(context.Background(), transport.Target{ID: "t7"}, "Enter", false, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("err: %+v", rep.Err)
		}
		if !strings.Contains(rep.Err.Message, "no keyboard") {
			t.Fatalf("message %q", rep.Err.Message)
		}
	})
}

// TestBackendClose: the close is kill then rm (get first to tell a finished
// terminal from a live one), and closed means the record is gone.
func TestBackendClose(t *testing.T) {
	const live = `{"address":"t7","state":"live","status":{"state":"idle"},"turn":1}`
	const finished = `{"address":"t7","state":"finished","status":null,"turn":4}`

	t.Run("kill, then rm", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Stdout: live},
			{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if !rep.Value || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{
			{"kill", "t7", "--json"},
			{"rm", "t7", "--json"},
		})
	})

	t.Run("a kill that reports the terminal finished still runs the rm", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Stdout: finished},
			{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil || !rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{
			{"kill", "t7", "--json"},
			{"rm", "t7", "--json"},
		})
	})

	t.Run("a kill that exits 3 still runs the rm", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
			{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil || !rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{
			{"kill", "t7", "--json"},
			{"rm", "t7", "--json"},
		})
	})

	t.Run("an rm that exits 3 counts as closed", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Stdout: live},
			{Argv: []string{"rm", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil || !rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{
			{"kill", "t7", "--json"},
			{"rm", "t7", "--json"},
		})
	})

	t.Run("a kill failure other than not-found stops before the rm", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"cannot signal"}}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("err: %+v", rep.Err)
		}
		if rep.Value {
			t.Fatal("closed on a kill failure")
		}
		wantArgv(t, calls(), [][]string{{"kill", "t7", "--json"}})
	})

	t.Run("an rm failure other than not-found is not closed", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, Stdout: live},
			{Argv: []string{"rm", "t7", "--json"}, Code: 1, Stderr: `{"error":{"kind":"live","message":"terminal is live"}}`},
		})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.Close(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil || !strings.Contains(rep.Err.Message, "terminal is live") {
			t.Fatalf("err: %+v", rep.Err)
		}
		if rep.Value {
			t.Fatal("closed on an rm failure")
		}
	})
}

// TestBackendGetGone: gone only when hc get exits 3 (the record is
// removed); a finished record, a live terminal or another failure reports
// false.
func TestBackendGetGone(t *testing.T) {
	t.Run("exit 3 is gone", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.GetGone(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if !rep.Value || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
	})

	t.Run("a finished record is not gone", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.GetGone(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Value {
			t.Fatalf("rep: %+v, want a finished record still present", rep)
		}
	})

	t.Run("a live record is not gone", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"idle"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.GetGone(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
	})

	t.Run("another failure reports false", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"down"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.GetGone(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Value {
			t.Fatalf("rep: %+v", rep)
		}
	})
}

// TestBackendCallerAgentName: one hc get on the caller's address, the
// record's name; an unnamed or absent terminal fails with an empty value.
func TestBackendCallerAgentName(t *testing.T) {
	t.Run("the caller's name", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","name":"orch","state":"live"}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.CallerAgentName(context.Background(), transport.Call{})
		if rep.Err != nil {
			t.Fatalf("err: %v", rep.Err)
		}
		if rep.Value != "orch" || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t1", "--json"}})
	})

	t.Run("an unnamed terminal fails with an empty value", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","name":null,"state":"live"}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.CallerAgentName(context.Background(), transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureNotFound {
			t.Fatalf("err: %+v", rep.Err)
		}
		if rep.Value != "" {
			t.Fatalf("value %q want empty", rep.Value)
		}
	})

	t.Run("outside an hc terminal: no launch, unavailable", func(t *testing.T) {
		env, calls := fakeHc(t, nil)
		delete(env, "HC_TERMINAL_ID")
		b := &backend{env: env, client: hc.New(env)}
		rep := b.CallerAgentName(context.Background(), transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("err: %+v", rep.Err)
		}
		if got := calls(); len(got) != 0 {
			t.Fatalf("calls %v want none", got)
		}
	})
}

// TestBackendAgentGetOK: one hc get, exit 0 only, no body parsing.
func TestBackendAgentGetOK(t *testing.T) {
	t.Run("exit 0 is true even without a status body", func(t *testing.T) {
		env, calls := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7"}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.AgentGetOK(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err != nil || !rep.Value || !rep.Valid {
			t.Fatalf("rep: %+v", rep)
		}
		wantArgv(t, calls(), [][]string{{"get", "t7", "--json"}})
	})

	t.Run("exit 3 fails as not-found", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.AgentGetOK(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureNotFound {
			t.Fatalf("err: %+v", rep.Err)
		}
		if rep.Value {
			t.Fatal("true on a lookup failure")
		}
	})

	t.Run("another failure is unavailable", func(t *testing.T) {
		env, _ := fakeHc(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"down"}}`}})
		b := &backend{env: env, client: hc.New(env)}
		rep := b.AgentGetOK(context.Background(), transport.Target{ID: "t7"}, transport.Call{})
		if rep.Err == nil || rep.Err.Kind != transport.FailureUnavailable {
			t.Fatalf("err: %+v", rep.Err)
		}
	})
}

// TestBackendCaller: the environment identity, with the session as the
// workspace id (the session read happens through the instance's runner).
func TestBackendCaller(t *testing.T) {
	t.Run("outside an hc terminal: no launch, not inside", func(t *testing.T) {
		var launched int
		b := &backend{env: platform.Env{}, client: hc.New(platform.Env{})}
		b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			launched++
			zero := 0
			return platform.RunResult{Status: &zero, Stdout: `{}`}
		}
		caller := b.Caller()
		if caller.Inside || caller.PaneID != "" || caller.WorkspaceID != "" || caller.TabID != "" {
			t.Fatalf("caller: %+v", caller)
		}
		if launched != 0 {
			t.Fatalf("launched %d want 0", launched)
		}
	})

	t.Run("inside: the address is the pane id, the session the workspace id", func(t *testing.T) {
		env := platform.Env{"HC_TERMINAL_ID": "t9"}
		b := &backend{env: env, client: hc.New(env)}
		b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			zero := 0
			return platform.RunResult{Status: &zero, Stdout: `{"address":"t9","state":"live"}`}
		}
		caller := b.Caller()
		if !caller.Inside || caller.PaneID != "t9" || caller.WorkspaceID != "hc-t9" || caller.TabID != "" {
			t.Fatalf("caller: %+v", caller)
		}
	})

	t.Run("inside with a label: the label is the workspace id", func(t *testing.T) {
		env := platform.Env{"HC_TERMINAL_ID": "t9"}
		b := &backend{env: env, client: hc.New(env)}
		b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
			zero := 0
			return platform.RunResult{Status: &zero, Stdout: `{"address":"t9","state":"live","labels":{"soho.session":"sX"}}`}
		}
		caller := b.Caller()
		if caller.WorkspaceID != "sX" {
			t.Fatalf("workspace %q want sX", caller.WorkspaceID)
		}
	})
}
