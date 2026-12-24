package spawn

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func openCodeVariantTestBounds(t *testing.T, wait, interval, retryWindow time.Duration) {
	t.Helper()
	savedWait, savedInterval, savedWindow := openCodeVariantWait, openCodeModelRetryInterval, openCodeModelRetryWindow
	openCodeVariantWait, openCodeModelRetryInterval, openCodeModelRetryWindow = wait, interval, retryWindow
	t.Cleanup(func() {
		openCodeVariantWait, openCodeModelRetryInterval, openCodeModelRetryWindow = savedWait, savedInterval, savedWindow
	})
}

func openCodeVariantTestCWD(t *testing.T) (string, platform.Env) {
	t.Helper()
	root, env, _ := modelEnvFixture(t, false, "", 0)
	cwd := filepath.Join(root, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	return cwd, env
}

func TestOpenCodeVariantFooterReads(t *testing.T) {
	openCodeVariantTestBounds(t, 40*time.Millisecond, 5*time.Millisecond, 200*time.Millisecond)
	cases := []struct {
		name        string
		screens     []string
		wantVariant string
		wantReads   int
	}{
		{name: "requested variant is immediate", screens: []string{"Build auto · Test Model Testprovider · max\n"}, wantVariant: "max", wantReads: 1},
		{name: "variant appears on a later footer", screens: []string{"Build auto · Test Model Testprovider\n", "Build auto · Test Model Testprovider · max\n"}, wantVariant: "max", wantReads: 2},
		{name: "another variant is returned at the bound", screens: []string{"Build auto · Test Model Testprovider · xhigh\n"}, wantVariant: "xhigh"},
		{name: "no variant is returned at the bound", screens: []string{"Build auto · Test Model Testprovider\n"}, wantVariant: ""},
		{name: "a frame between two matches does not restart the wait", screens: []string{"Build auto · Test Model Testprovider · xhigh\n", "not a model footer\n", "Build auto · Test Model Testprovider · xhigh\n", "Build auto · Other Model OtherProvider · max\n", "Build auto · Test Model Testprovider · xhigh\n"}, wantVariant: "xhigh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, env := openCodeVariantTestCWD(t)
			rt := &screenStubTransport{screens: tc.screens}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model#max", time.Now().Add(-time.Second), time.Now().Add(time.Second))
			if check.state != openCodeModelVerified || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v, want verified variant %q", check, tc.wantVariant)
			}
			if tc.wantReads > 0 && rt.reads != tc.wantReads {
				t.Fatalf("reads=%d, want %d", rt.reads, tc.wantReads)
			}
			// 40 ms at one read each 5 ms: a wait that restarts runs to the 1 s
			// startup deadline and reads about 200 times.
			if tc.wantReads == 0 && (rt.reads < 2 || rt.reads > 12) {
				t.Fatalf("reads=%d, want the bounded retry", rt.reads)
			}
		})
	}
}

func TestOpenCodeVariantDatabaseFooterReads(t *testing.T) {
	openCodeVariantTestBounds(t, 40*time.Millisecond, 5*time.Millisecond, 200*time.Millisecond)
	cases := []struct {
		name        string
		screens     []string
		wantVariant string
		wantReads   int
	}{
		{name: "database path reads once when variant is immediate", screens: []string{"Build auto · Test Model Testprovider · max\n"}, wantVariant: "max", wantReads: 1},
		{name: "database path waits for a later variant", screens: []string{"Build auto · Test Model Testprovider\n", "Build auto · Test Model Testprovider · max\n"}, wantVariant: "max", wantReads: 2},
		{name: "another model never supplies the variant", screens: []string{"Build auto · Other Model OtherProvider · max\n"}, wantVariant: ""},
		{name: "another model drops an earlier variant", screens: []string{"Build auto · Test Model Testprovider · xhigh\n", "Build auto · Other Model OtherProvider · max\n"}, wantVariant: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, env, _ := modelEnvFixture(t, true, `{"id":"test-model","providerID":"testprovider"}`, 0)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &screenStubTransport{screens: tc.screens}
			// The fake sqlite3 is this test binary: under the race detector it can
			// need more than one second to start. The variant wait stays short.
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model#max", time.Now().Add(-time.Second), time.Now().Add(30*time.Second))
			if check.state != openCodeModelVerified || check.effective != "testprovider/test-model" || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v, want database model with variant %q", check, tc.wantVariant)
			}
			if tc.wantReads > 0 && rt.reads != tc.wantReads {
				t.Fatalf("reads=%d, want %d", rt.reads, tc.wantReads)
			}
		})
	}
}

func TestOpenCodeVariantUnreadableFooterDoesNotWarnAsVerified(t *testing.T) {
	openCodeVariantTestBounds(t, 40*time.Millisecond, 5*time.Millisecond, 30*time.Millisecond)
	cwd, env := openCodeVariantTestCWD(t)
	rt := &screenStubTransport{screens: []string{"not a model footer\n"}}
	check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model#max", time.Now().Add(-time.Second), time.Now().Add(time.Second))
	if check.state != openCodeModelUnreadable || check.variant != "" {
		t.Fatalf("check=%+v, want unreadable without a variant", check)
	}
}

func TestOpenCodeVariantSpawnContract(t *testing.T) {
	openCodeVariantTestBounds(t, 500*time.Millisecond, 20*time.Millisecond, 3*time.Second)
	cases := []struct {
		name, model, effort string
		footers             []string
		wantLaunch          string
		wantModel           string
		wantVariant         string
		wantEffortEffective string
		wantWarning         string
		wantUnverified      bool
		noEffortWarning     bool
	}{
		{name: "immediate max", model: "testprovider/test-model", effort: "max", footers: []string{"Build auto · Test Model Testprovider · max\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantVariant: "max", wantEffortEffective: "max"},
		{name: "late max", model: "testprovider/test-model", effort: "max", footers: []string{"Build auto · Test Model Testprovider\n", "Build auto · Test Model Testprovider · max\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantVariant: "max", wantEffortEffective: "max"},
		{name: "different variant warns", model: "testprovider/test-model", effort: "max", footers: []string{"Build auto · Test Model Testprovider · xhigh\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantVariant: "xhigh", wantEffortEffective: "xhigh", wantWarning: "/variants"},
		{name: "missing variant warns", model: "testprovider/test-model", effort: "max", footers: []string{"Build auto · Test Model Testprovider\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantWarning: "may not offer variant"},
		{name: "unreadable footer has no effort warning", model: "testprovider/test-model", effort: "max", footers: []string{"not a model footer\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantUnverified: true, noEffortWarning: true},
		{name: "a variant off the ladder is shown short and not stored as an effort", model: "testprovider/test-model", effort: "max", footers: []string{"Build auto · Test Model Testprovider · turbo" + strings.Repeat("x", 45) + "\n"}, wantLaunch: "testprovider/test-model#max", wantModel: "testprovider/test-model", wantVariant: "turbo" + strings.Repeat("x", 45), wantWarning: "opened variant 'turbo" + strings.Repeat("x", 35) + "'"},
		{name: "configured low wins", model: "testprovider/test-model#low", effort: "max", footers: []string{"Build auto · Test Model Testprovider · low\n"}, wantLaunch: "testprovider/test-model#low", wantModel: "testprovider/test-model#low", wantVariant: "low", wantEffortEffective: "low"},
		{name: "no effort keeps reference", model: "testprovider/test-model", footers: []string{"Build auto · Test Model Testprovider · high\n"}, wantLaunch: "testprovider/test-model", wantModel: "testprovider/test-model", wantVariant: "high", wantEffortEffective: "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "writer", "opencode")
			payload := func(text string) string {
				b, err := json.Marshal(map[string]any{"text": text, "complete": true})
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: opencodePrimaryRecord("t7")},
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 1, Stdout: payload("/repo  3.2K (1%)  ctrl+p commands\n")},
			)
			if len(tc.footers) > 1 {
				rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 2, Stdout: payload(tc.footers[0])})
			}
			last := tc.footers[len(tc.footers)-1]
			rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: payload(last)})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file"}}); err != nil {
				t.Fatal(err)
			}
			argv := []string{"writer", "--model", tc.model, "--approvals", "full"}
			if tc.effort != "" {
				argv = append(argv, "--effort", tc.effort)
			}
			conn := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
			exit, out, stderr, _ := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, conn)
			if exit != nil {
				t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr.String())
			}
			_, params := parseTerminalRunReq(t, conn.getWritten())
			envMap, _ := params["env"].(map[string]any)
			var cfg map[string]any
			if err := json.Unmarshal([]byte(envMap["OPENCODE_CONFIG_CONTENT"].(string)), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg["model"] != tc.wantLaunch {
				t.Fatalf("root launch model=%v, want %q", cfg["model"], tc.wantLaunch)
			}
			build := cfg["agents"].(map[string]any)["build"].(map[string]any)
			if build["model"] != tc.wantLaunch {
				t.Fatalf("build launch model=%v, want %q", build["model"], tc.wantLaunch)
			}
			if !spawnJSONHasField(t, out.String(), `"model": "`+tc.wantModel+`"`) {
				t.Fatalf("stored model missing from output: %s", out.String())
			}
			wantEffort := tc.effort
			if wantEffort != "" && !spawnJSONHasField(t, out.String(), `"effort": "`+wantEffort+`"`) {
				t.Fatalf("requested/carried effort=%q missing from output: %s", wantEffort, out.String())
			}
			if tc.wantVariant != "" && !spawnJSONHasField(t, out.String(), `"effective_variant": "`+tc.wantVariant+`"`) {
				t.Fatalf("effective variant missing: %s", out.String())
			}
			if tc.wantEffortEffective != "" && !spawnJSONHasField(t, out.String(), `"effort_effective": "`+tc.wantEffortEffective+`"`) {
				t.Fatalf("effective effort missing: %s", out.String())
			}
			if tc.wantVariant == "" && spawnJSONHasField(t, out.String(), `"effective_variant"`) {
				t.Fatalf("unexpected effective variant: %s", out.String())
			}
			if tc.wantEffortEffective == "" && spawnJSONHasField(t, out.String(), `"effort_effective"`) {
				t.Fatalf("unexpected effective effort: %s", out.String())
			}
			if tc.wantUnverified && !spawnJSONHasField(t, out.String(), `"model_verified": false`) {
				t.Fatalf("unreadable model was not marked unverified: %s", out.String())
			}
			if tc.noEffortWarning && (strings.Contains(stderr.String(), "opened variant") || strings.Contains(stderr.String(), "may not offer variant")) {
				t.Fatalf("unverified model produced an effort warning: %s", stderr.String())
			}
			if tc.wantWarning != "" && !strings.Contains(stderr.String(), tc.wantWarning) {
				t.Fatalf("warning %q missing: %s", tc.wantWarning, stderr.String())
			}
			if strings.Contains(stderr.String(), "opencode TUI takes no effort flag") {
				t.Fatalf("native path retained the old effort warning: %s", stderr.String())
			}
			row := strings.Split(strings.TrimSpace(strings.Split(string(mustReadFile(t, filepath.Join(state, "sX", "agents.tsv"))), "\n")[1]), "\t")
			if row[8] != tc.wantModel {
				t.Fatalf("roster model=%q, want %q", row[8], tc.wantModel)
			}
			if row[14] != wantEffort {
				t.Fatalf("roster effort=%q, want %q", row[14], wantEffort)
			}
			if got := core.RosterEffortEffective(row); got != tc.wantEffortEffective {
				t.Fatalf("roster effective effort=%q, want %q", got, tc.wantEffortEffective)
			}
		})
	}
}

// TestOpenCodeWarningVariantIsOneShortPrintableLine covers footer text that a
// worker controls: it reaches the warning as one short printable line.
func TestOpenCodeWarningVariantIsOneShortPrintableLine(t *testing.T) {
	got := openCodeWarningVariant("\x1b[31mhigh\nsoho: warning: fake\t" + strings.Repeat("x", 80))
	if len([]rune(got)) > 40 || !strings.Contains(got, "high") {
		t.Fatalf("variant=%q, want at most 40 characters with the name", got)
	}
	for _, r := range got {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("variant=%q keeps the control character %q", got, r)
		}
	}
}

// TestOpenCodeLegacyVariantReadsTheFooterOnce keeps the legacy transport on
// its single read, with a variant in the configured model or without one.
func TestOpenCodeLegacyVariantReadsTheFooterOnce(t *testing.T) {
	openCodeVariantTestBounds(t, 40*time.Millisecond, 5*time.Millisecond, 200*time.Millisecond)
	for _, model := range []string{"testprovider/test-model", "testprovider/test-model#max"} {
		cwd, env := openCodeVariantTestCWD(t)
		rt := &screenStubTransport{screens: []string{"Build auto · Test Model Testprovider · xhigh\n"}}
		check := verifyOpenCodeStartModelLegacy(rt, env, "t7", cwd, model, time.Now().Add(-time.Second), time.Now().Add(time.Second))
		if check.state != openCodeModelVerified || check.variant != "xhigh" || rt.reads != 1 {
			t.Fatalf("%s: check=%+v reads=%d, want one read of a verified model", model, check, rt.reads)
		}
	}
}

func TestOpenCodeVariantStaleAndUnreadableFramesStayBounded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second string
	}{
		{name: "another model cannot supply an earlier variant", second: "Build auto · Other Model OtherProvider · max\n"},
		{name: "unreadable frame cannot extend the variant wait", second: "not a model footer\n"},
		{name: "an unknown model text drops the match", second: "Build auto · Test Model Preview\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openCodeVariantTestBounds(t, 40*time.Millisecond, 5*time.Millisecond, 500*time.Millisecond)
			cwd, env := openCodeVariantTestCWD(t)
			rt := &screenStubTransport{screens: []string{
				"Build auto · Test Model Testprovider · xhigh\n",
				tc.second,
			}}
			started := time.Now()
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model#max", started.Add(-time.Second), started.Add(time.Second))
			if check.state != openCodeModelUnreadable {
				t.Fatalf("check=%+v, want unreadable after the nonmatching frame", check)
			}
			if elapsed := time.Since(started); elapsed > 150*time.Millisecond {
				t.Fatalf("wait took %s, want the shortened variant bound", elapsed)
			}
		})
	}
}

func TestOpenCodeVariantStartupDeadlineBoundsWait(t *testing.T) {
	openCodeVariantTestBounds(t, 500*time.Millisecond, 5*time.Millisecond, 5*time.Second)
	cwd, env := openCodeVariantTestCWD(t)
	rt := &screenStubTransport{screens: []string{"Build auto · Test Model Testprovider · xhigh\n"}}
	started := time.Now()
	check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model#max", started.Add(-time.Second), started.Add(60*time.Millisecond))
	if check.state != openCodeModelVerified || check.variant != "xhigh" {
		t.Fatalf("check=%+v, want the last matching variant at the startup bound", check)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("wait took %s, want the 60ms startup bound rather than 500ms", elapsed)
	}
}

func TestOpenCodeLegacyEffortWarningHasNoVariantFlag(t *testing.T) {
	var warnings []string
	kinds.KindEffortArgs("opencode", "max", "provider/model", platform.Env{}, func(message string) {
		warnings = append(warnings, message)
	})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "opencode TUI takes no effort flag") {
		t.Fatalf("warnings=%v, want the legacy warning", warnings)
	}
	if strings.Contains(warnings[0], "--variant") {
		t.Fatalf("legacy warning names a nonexistent flag: %q", warnings[0])
	}
}

func TestOpenCodeVariantCatalogGuardUsesBaseModel(t *testing.T) {
	_, env, bin := modelEnvFixture(t, false, "", 0)
	if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/test-model\n"}}); err != nil {
		t.Fatal(err)
	}
	env["SOHO_TRANSPORT"] = "hc"
	o := spawnOptions{
		model:  "testprovider/test-model",
		effort: "max",
		launchProfile: kinds.LaunchProfile{
			Name:      kinds.OpenCodePrimaryProfile,
			ExtraArgs: []string{"--standalone"},
		},
	}
	code, message := configuredExit(func() {
		guardOpenCodeListedModel(&o, &core.Config{}, env, "opencode")
	})
	if code != 0 {
		t.Fatalf("base-model catalog guard refused with code=%d message=%q", code, message)
	}
}

func installVariantSpawnRules(t *testing.T, bin, recordName string, footers []string) {
	t.Helper()
	payload := func(text string) string {
		b, err := json.Marshal(map[string]any{"text": text, "complete": true})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	record := opencodePrimaryRecord("t7")
	if recordName != "writer" {
		record = strings.Replace(record, `"name":"writer"`, `"name":"`+recordName+`"`, 1)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: record},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 1, Stdout: payload("/repo  3.2K (1%)  ctrl+p commands\n")},
	)
	if len(footers) > 1 {
		rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 2, Stdout: payload(footers[0])})
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: payload(footers[len(footers)-1])})
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "opencode", []fakecli.Rule{{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/test-model\n"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file"}}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeVariantWarningDeduplicatesAcrossSpawns(t *testing.T) {
	openCodeVariantTestBounds(t, 500*time.Millisecond, 20*time.Millisecond, 3*time.Second)
	cwd, _, _, env, ctx := hcSpawnFixture(t, "writer", "opencode")
	root := filepath.Dir(cwd)
	bin1 := filepath.Join(root, "bin-variant-one")
	bin2 := filepath.Join(root, "bin-variant-two")
	for _, dir := range []string{bin1, bin2} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	installVariantSpawnRules(t, bin1, "writer", []string{"Build auto · Test Model Testprovider · xhigh\n"})
	installVariantSpawnRules(t, bin2, "second", []string{"Build auto · Test Model Testprovider · xhigh\n"})
	env1 := env.Clone()
	env1["PATH"], env1["SOHO_FAKECLI_CONFIG"] = bin1, bin1
	env2 := env.Clone()
	env2["PATH"], env2["SOHO_FAKECLI_CONFIG"] = bin2, bin2
	argv1 := []string{"writer", "--model", "testprovider/test-model", "--effort", "max", "--approvals", "full"}
	conn1 := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
	exit1, _, stderr1, _ := spawnHcExitWithConn(t, bin1, argv1, ctx, env1, cwd, conn1)
	if exit1 != nil {
		t.Fatalf("first spawn exit=%+v stderr=%s", exit1, stderr1.String())
	}
	argv2 := []string{"writer", "--fresh", "--name", "second", "--model", "testprovider/test-model", "--effort", "max", "--approvals", "full"}
	conn2 := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
	exit2, _, stderr2, _ := spawnHcExitWithConn(t, bin2, argv2, ctx, env2, cwd, conn2)
	if exit2 != nil {
		t.Fatalf("second spawn exit=%+v stderr=%s", exit2, stderr2.String())
	}
	if got := strings.Count(stderr1.String()+stderr2.String(), "opened variant"); got != 1 {
		t.Fatalf("mismatch warnings=%d, want one across both spawns; first=%s second=%s", got, stderr1.String(), stderr2.String())
	}
	if !strings.Contains(stderr1.String(), "/variants") {
		t.Fatalf("first warning lacks the worker variant remedy: %s", stderr1.String())
	}
}

func spawnReopenHcForVariant(t *testing.T, bin string, argv []string, ctx *core.Config, env platform.Env, cwd string, conn *fakeSpawnRPCConn) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	out, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	platform.Stdout, platform.Stderr = out, stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	client := hc.New(env)
	client.Connect = conn.Connect
	var exit *platform.ExitError
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					exit = e
					return
				}
				panic(value)
			}
		}()
		cmdSpawnPrepared(argv, ctx, env, cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
			svc := backend.NewWithClient(e, client)
			startHcAgentUsingServices(c, o, k, e, a, svc)
		}, false, true, false)
	}()
	if exit != nil {
		t.Fatalf("reopen spawn exit=%+v stderr=%s", exit, stderr.String())
	}
}

func TestOpenCodeVariantReopenReference(t *testing.T) {
	openCodeVariantTestBounds(t, 500*time.Millisecond, 20*time.Millisecond, 3*time.Second)
	cwd, _, state, env, ctx := hcSpawnFixture(t, "writer", "opencode")
	root := filepath.Dir(cwd)
	bin := filepath.Join(root, "bin-variant-reopen")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	installVariantSpawnRules(t, bin, "writer", []string{"Build auto · Test Model Testprovider · max\n"})
	env = env.Clone()
	env["PATH"], env["SOHO_FAKECLI_CONFIG"] = bin, bin
	sd := filepath.Join(state, "sX")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	row := []string{"writer", "t7", "opencode", "writer", "unknown", "1", cwd, "now", "testprovider/test-model", "full", "writer", "", "", "--auto", "max", "inherit"}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# header\n"+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(core.RosterLine(sd, "writer"), "\t")
	if len(fields) < 15 {
		t.Fatalf("roster row=%q, want model and effort", fields)
	}
	argv := []string{"writer", "--fresh", "--kind", "opencode", "--name", "writer", "--cwd", cwd, "--force", "--model", fields[8], "--effort", fields[14], "--approvals", "full"}
	conn := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
	spawnReopenHcForVariant(t, bin, argv, ctx, env, cwd, conn)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envMap, _ := params["env"].(map[string]any)
	var cfg map[string]any
	if err := json.Unmarshal([]byte(envMap["OPENCODE_CONFIG_CONTENT"].(string)), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["model"] != "testprovider/test-model#max" || strings.Count(cfg["model"].(string), "#") != 1 {
		t.Fatalf("reopen root model=%v, want one #max suffix", cfg["model"])
	}
	build := cfg["agents"].(map[string]any)["build"].(map[string]any)
	if build["model"] != "testprovider/test-model#max" {
		t.Fatalf("reopen build model=%v, want one #max suffix", build["model"])
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
