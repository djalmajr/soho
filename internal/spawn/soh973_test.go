package spawn

// SOH-973: nobody watches a worker's terminal, so a worker that opens an
// interactive question waits until a person looks. The launch denies the
// question tool where the assistant has a verified way to do it. Every test
// reads the argv that leaves spawn and compares it with a literal.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh973LegacyFixture(t *testing.T, kind string) spawnFixture {
	t.Helper()
	f := newSpawnFixture(t, freshSpawnRules())
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: "+kind+"\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, kind, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// soh973LegacyStartArgs is what the last `agent start` handed the assistant.
func soh973LegacyStartArgs(t *testing.T, calls []fakecli.Call) []string {
	t.Helper()
	var start []string
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			start = call.Argv
		}
	}
	at := slices.Index(start, "--")
	if at < 0 {
		t.Fatalf("no agent start with arguments: %#v", calls)
	}
	return start[at+1:]
}

// The legacy transport: a fresh spawn and the reopen of the same worker,
// which hands the recorded native args back after "--".
func TestSoh973ClaudeLegacySpawnAndReopen(t *testing.T) {
	f := soh973LegacyFixture(t, "claude")
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--pane", "w0test:p0a", "--fresh", "--", "--add-dir", "/extra"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	want := []string{"--permission-mode", "auto", "--disallowedTools=AskUserQuestion", "--add-dir", "/extra"}
	if got := soh973LegacyStartArgs(t, calls); !slices.Equal(got, want) {
		t.Fatalf("spawn argv=%q, want %q", got, want)
	}
	if strings.Contains(stderr, "question tool") {
		t.Fatalf("a launch that denies the tool must not warn: %q", stderr)
	}

	CmdSpawnReopen([]string{"worker", "--fresh", "--kind", "claude", "--name", "worker", "--cwd", f.cwd, "--pane", "w0test:p0a", "--force", "--", "--add-dir", "/extra"}, f.ctx, f.env, f.cwd)
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			starts++
		}
	}
	if starts != 2 {
		t.Fatalf("agent start calls=%d, want the spawn and the reopen: %#v", starts, calls)
	}
	if got := soh973LegacyStartArgs(t, calls); !slices.Equal(got, want) {
		t.Fatalf("reopen argv=%q, want %q", got, want)
	}
}

// soh973CoreArgs is the assistant's argv of the one terminal.run on conn,
// from the first argument soho generates: what precedes it is the program.
func soh973CoreArgs(t *testing.T, conn *fakeSpawnRPCConn) []string {
	t.Helper()
	argv := hcRunArgv(t, conn)
	at := slices.Index(argv, "--permission-mode")
	if at < 0 {
		t.Fatalf("no claude arguments: %q", argv)
	}
	return argv[at:]
}

// Native Core: a fresh spawn, then the reopen's own entry into the spawn.
// The generated argument is not part of the recorded native args, so a reopen
// does not carry it twice.
func TestSoh973ClaudeCoreSpawnAndReopen(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "implementer", "claude")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "implementer", "--json"}, Stdout: `{"address":"t7","name":"implementer","state":"finished","exit_code":0,"reason":"exited"}`},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t8", "--json"}, Stdout: managedCoreRecord("t8", "implementer", "claude", "idle")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	ctx.Entries["args_claude"] = core.ConfigEntry{Value: "--add-dir /extra", Source: "project"}
	ctx.Order = []string{"args_claude"}
	first := seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n")
	spawnHcWithConn(t, bin, []string{"implementer"}, ctx, env, cwd, first)
	want := []string{"--permission-mode", "auto", "--disallowedTools=AskUserQuestion", "--add-dir", "/extra"}
	if got := soh973CoreArgs(t, first); !slices.Equal(got, want) {
		t.Fatalf("spawn argv=%q, want %q", got, want)
	}
	recorded := rosterRow(t, state, "sX")[13]
	if recorded != "--add-dir /extra" {
		t.Fatalf("recorded native args=%q", recorded)
	}

	// The call CmdSpawnReopen makes, on a fake Core connection. It hands the
	// recorded native args back after "--". The first worker has ended.
	second := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + `{"jsonrpc":"2.0","id":2,"result":{"address":"t8"}}` + "\n")
	seedWorkerExitReceiptAt(t, second, "t8")
	client := hc.New(env)
	client.Connect = second.Connect
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	cmdSpawnPrepared([]string{"implementer", "--fresh", "--kind", "claude", "--name", "implementer", "--cwd", cwd, "--force", "--", "--add-dir", "/extra"}, ctx, env, cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
		startHcAgentUsingServices(c, o, k, e, a, backend.NewWithClient(e, client))
	}, false, true)
	// The recorded args and the configured ones both ride, as before; the deny
	// rides once.
	want = []string{"--permission-mode", "auto", "--disallowedTools=AskUserQuestion", "--add-dir", "/extra", "--add-dir", "/extra"}
	if got := soh973CoreArgs(t, second); !slices.Equal(got, want) {
		t.Fatalf("reopen argv=%q, want %q (stderr %q)", got, want, errOut.String())
	}
}

// The user's option stays as it is in every spelling. soho warns unless the
// last occurrence already names the tool.
func TestSoh973ClaudeUserOptionIsKept(t *testing.T) {
	const deny = "--disallowedTools=AskUserQuestion"
	const warning = "the question tool is not denied for 'w'"
	cases := []struct {
		name   string
		config string
		native []string
		want   []string
		warns  bool
	}{
		{name: "no option", native: []string{"--add-dir", "/x"}, want: []string{deny, "--add-dir", "/x"}},
		{name: "camel separate", native: []string{"--disallowedTools", "Bash"}, want: []string{"--disallowedTools", "Bash"}, warns: true},
		{name: "kebab separate", native: []string{"--disallowed-tools", "Bash"}, want: []string{"--disallowed-tools", "Bash"}, warns: true},
		{name: "camel joined", native: []string{"--disallowedTools=Bash"}, want: []string{"--disallowedTools=Bash"}, warns: true},
		{name: "kebab joined list", native: []string{"--disallowed-tools=Edit,Bash"}, want: []string{"--disallowed-tools=Edit,Bash"}, warns: true},
		{name: "from the configuration", config: "--disallowedTools Bash", want: []string{"--disallowedTools", "Bash"}, warns: true},
		{name: "joined names the tool", native: []string{"--disallowedTools=Bash,AskUserQuestion"}, want: []string{"--disallowedTools=Bash,AskUserQuestion"}},
		{name: "second value names the tool", native: []string{"--disallowed-tools", "Edit", "AskUserQuestion"}, want: []string{"--disallowed-tools", "Edit", "AskUserQuestion"}},
		{name: "twice, the last names the tool", native: []string{"--disallowedTools=Bash", "--disallowedTools", "AskUserQuestion"}, want: []string{"--disallowedTools=Bash", "--disallowedTools", "AskUserQuestion"}},
		{name: "twice, only the first names the tool", native: []string{"--disallowedTools", "AskUserQuestion", "--disallowed-tools=Bash"}, want: []string{"--disallowedTools", "AskUserQuestion", "--disallowed-tools=Bash"}, warns: true},
		{name: "a longer name", native: []string{"--disallowedTools=AskUserQuestionX"}, want: []string{"--disallowedTools=AskUserQuestionX"}, warns: true},
		{name: "inside a rule's parentheses", native: []string{"--disallowedTools", "Bash(grep AskUserQuestion x)"}, want: []string{"--disallowedTools", "Bash(grep AskUserQuestion x)"}, warns: true},
		{name: "a value of the next option", native: []string{"--disallowedTools", "Bash", "--add-dir", "AskUserQuestion"}, want: []string{"--disallowedTools", "Bash", "--add-dir", "AskUserQuestion"}, warns: true},
		{name: "after the end of options", native: []string{"--", "--disallowedTools"}, want: []string{deny, "--", "--disallowedTools"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpawnFixture(t, nil)
			if tc.config != "" {
				f.ctx.Entries["args_claude"] = core.ConfigEntry{Value: tc.config, Source: "project"}
				f.ctx.Order = []string{"args_claude"}
			}
			oldErr := platform.Stderr
			var errOut strings.Builder
			platform.Stderr = &errOut
			t.Cleanup(func() { platform.Stderr = oldErr })
			o := spawnOptions{name: "w", role: "worker", cwd: f.cwd, approvals: "auto", mcp: "inherit", native: tc.native}
			var args []string
			for range 2 {
				_, args = freshSpawnArgs(o, "", "claude", f.ctx, f.env, f.cwd, core.RoleSettings{}, false)
			}
			want := append([]string{"--permission-mode", "auto"}, tc.want...)
			if !slices.Equal(args, want) {
				t.Fatalf("argv=%q, want %q", args, want)
			}
			times := 0
			if tc.warns {
				times = 1
			}
			if got := strings.Count(errOut.String(), warning); got != times {
				t.Fatalf("warnings=%d, want %d once per session: %q", got, times, errOut.String())
			}
		})
	}
}

// Assistants without a verified option start with the arguments they had
// before SOH-973.
func TestSoh973OtherKindsKeepTheirArguments(t *testing.T) {
	cases := []struct {
		kind string
		want []string
	}{
		{"codex", []string{"--approve-for-me", "-c", "check_for_update_on_startup=false", "--tail"}},
		{"grok", []string{"--permission-mode", "auto", "--tail"}},
		{"agy", []string{"--mode", "auto", "--tail"}},
		{"pi", []string{"--tail"}},
		{"opencode", []string{"--auto", "--tail"}},
		{"omp", []string{"--approval-mode", "yolo", "--tail"}},
		{"fx", []string{"--permission-mode", "auto", "--tail"}},
		{"crush", []string{"-y", "--tail"}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			f := newSpawnFixture(t, nil)
			f.ctx.Entries["trust_cwd"] = core.ConfigEntry{Value: "off", Source: "project"}
			f.ctx.Order = []string{"trust_cwd"}
			f.env["PATH"] = f.bin
			approvals := "auto"
			if tc.kind == "omp" {
				approvals = "full" // omp has no auto mode
			}
			o := spawnOptions{name: "w", role: "worker", cwd: f.cwd, approvals: approvals, mcp: "inherit", native: []string{"--tail"}}
			_, args := freshSpawnArgs(o, "", tc.kind, f.ctx, f.env, f.cwd, core.RoleSettings{}, false)
			if !slices.Equal(args, tc.want) {
				t.Fatalf("argv=%q, want %q", args, tc.want)
			}
		})
	}
}

func soh973DenyOptions(args []string) (count int) {
	for _, arg := range args {
		if arg == "--exclude-tools" || arg == "-xt" {
			count++
		}
	}
	return count
}

// Native Core already reads `pi --help` at spawn; the deny rides that answer.
func TestSoh973PiDenyFollowsTheHelpAlreadyRead(t *testing.T) {
	skipUnlessPiManagedChannelHost(t)
	const withOption = "Usage: pi\n  --exclude-tools, -xt <tools>   Comma-separated denylist\n"
	const warning = "the question tool is not denied for 'implementer'"
	cases := []struct {
		name   string
		help   string
		native []string
		// tail is the argv after the managed asset pair is removed.
		tail  []string
		warns bool
	}{
		{name: "declared", help: withOption, native: []string{"--tail"}, tail: []string{"--tail", "--exclude-tools", "ask_question"}},
		{name: "declared with the extension option", help: withOption + "  -e, --extension <file>\n", tail: []string{"--exclude-tools", "ask_question"}},
		{name: "declared and before the end of options", help: withOption, native: []string{"--", "say hi"}, tail: []string{"--exclude-tools", "ask_question", "--", "say hi"}},
		{name: "not declared", help: "Usage: pi\n  -e, --extension <file>\n", native: []string{"--tail"}, tail: []string{"--tail"}},
		{name: "prose only", help: "Usage: pi\nUse --exclude-tools ask_question to disable one tool.\n", native: []string{"--tail"}, tail: []string{"--tail"}},
		{name: "user list", help: withOption, native: []string{"--exclude-tools", "bash"}, tail: []string{"--exclude-tools", "bash"}, warns: true},
		{name: "user alias names the tool", help: withOption, native: []string{"-xt", "bash,ask_question"}, tail: []string{"-xt", "bash,ask_question"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "implementer", "pi")
			installPiHelp(t, bin, tc.help)
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: hcReadyWorker},
				fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			argv := []string{"implementer"}
			if tc.native != nil {
				argv = append(append(argv, "--"), tc.native...)
			}
			_, stderr, _ := spawnHcWithConn(t, bin, argv, ctx, env, cwd, conn)
			got := hcRunArgv(t, conn)
			if at := slices.Index(got, "-e"); at >= 0 {
				got = slices.Delete(got, at, at+2)
			}
			if len(got) < len(tc.tail) || !slices.Equal(got[len(got)-len(tc.tail):], tc.tail) {
				t.Fatalf("argv=%q, want it to end in %q", got, tc.tail)
			}
			if options, want := soh973DenyOptions(got), soh973DenyOptions(tc.tail); options != want {
				t.Fatalf("deny options=%d, want %d: %q", options, want, got)
			}
			if recorded := rosterRow(t, state, "sX")[13]; strings.Contains(recorded, "ask_question") && !slices.Contains(tc.native, "-xt") {
				t.Fatalf("the generated deny reached the recorded native args: %q", recorded)
			}
			if warned := strings.Contains(stderr.String(), warning); warned != tc.warns {
				t.Fatalf("warned=%v, want %v: %q", warned, tc.warns, stderr.String())
			}
		})
	}
}
