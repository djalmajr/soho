package cli

// DJA-604 2b-3a: dispatch through hc. The fake-hc technique is the one the
// spawn hc tests use (fakecli.Install on PATH plus SOHO_FAKECLI_CONFIG): the
// fake records every call in a JSONL log and answers with scripted JSON. A
// fake herdr is installed too and fails the test if it is ever called.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	hcDispatchCaller    = `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`
	hcDispatchSessionLS = `{"terminals":[{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"idle"}}]}`
)

// The guard probe fixtures are the read-only capability probes of one
// ordinary (non-queue) guarded send — `hc send --help` (the local parser) and
// `hc schema --json` (the serving core's OpenRPC document) — answered with
// the retained primary's (de97ea5, v0.1.20) OLD idle/working capability and
// the planned ready capability: the help's --if possible-values section and
// the terminal.send if param's IdleOrWorking enum, both regenerated from the
// primary's generated docs/commands.md and schema/hc.openrpc.json.
const (
	guardHelpOld         = "Paste text into a terminal and press Enter (waits for a person's unfinished draft)\n\nUsage: hc send [OPTIONS] <TERMINAL> <TEXT>\n\nArguments:\n  <TERMINAL>  The terminal: `t7`, a name, or `machine/t7`\n  <TEXT>      Pasted, then submitted with Enter\n\nOptions:\n      --force              Type even if the program is blocked (it may answer its dialog)\n      --json               JSON output even in a terminal\n      --if <STATUS>        Only type if the status is exactly this [possible values: idle, working]\n      --wait               Then wait for the turn this send started\n      --timeout <TIMEOUT>  With wait: seconds before it checks in (default: config, else 180)\n  -h, --help               Print help\n"
	guardHelpReady       = "Paste text into a terminal and press Enter (waits for a person's unfinished draft)\n\nUsage: hc send [OPTIONS] <TERMINAL> <TEXT>\n\nArguments:\n  <TERMINAL>  The terminal: `t7`, a name, or `machine/t7`\n  <TEXT>      Pasted, then submitted with Enter\n\nOptions:\n      --force              Type even if the program is blocked (it may answer its dialog)\n      --json               JSON output even in a terminal\n      --if <STATUS>        Only type if the status is exactly this [possible values: idle, working, ready]\n      --wait               Then wait for the turn this send started\n      --timeout <TIMEOUT>  With wait: seconds before it checks in (default: config, else 180)\n  -h, --help               Print help\n"
	guardHelpWorkingOnly = "Paste text into a terminal and press Enter (waits for a person's unfinished draft)\n\nUsage: hc send [OPTIONS] <TERMINAL> <TEXT>\n\nArguments:\n  <TERMINAL>  The terminal: `t7`, a name, or `machine/t7`\n  <TEXT>      Pasted, then submitted with Enter\n\nOptions:\n      --force              Type even if the program is blocked (it may answer its dialog)\n      --json               JSON output even in a terminal\n      --if <STATUS>        Only type if the status is exactly this [possible values: working]\n      --wait               Then wait for the turn this send started\n      --timeout <TIMEOUT>  With wait: seconds before it checks in (default: config, else 180)\n  -h, --help               Print help\n"
	guardSchemaOld       = "{\"openrpc\":\"1.3.2\",\"info\":{\"title\":\"herdr-core\",\"version\":\"0.1.20\"},\"components\":{\"schemas\":{\"IdleOrWorking\":{\"enum\":[\"idle\",\"working\"],\"type\":\"string\"}}},\"methods\":[{\"description\":\"Paste text and press Enter after a person sends or clears their draft (at most 60 s since their last key), otherwise after ~3 s of quiet. Keys pressed during delivery are held, then delivered. Refuses a blocked program unless `force`.\",\"errors\":[{\"code\":-32000,\"data\":{\"kind\":\"not_found\"},\"message\":\"not_found\"},{\"code\":-32000,\"data\":{\"kind\":\"machine_unknown\"},\"message\":\"machine_unknown\"},{\"code\":-32000,\"data\":{\"kind\":\"finished\"},\"message\":\"finished\"},{\"code\":-32000,\"data\":{\"kind\":\"unavailable\"},\"message\":\"unavailable\"},{\"code\":-32000,\"data\":{\"kind\":\"blocked\"},\"message\":\"blocked\"},{\"code\":-32000,\"data\":{\"kind\":\"status_mismatch\"},\"message\":\"status_mismatch\"},{\"code\":-32602,\"data\":{\"kind\":\"invalid_params\"},\"message\":\"invalid_params\"},{\"code\":-32000,\"data\":{\"kind\":\"config\"},\"message\":\"config\"},{\"code\":-32000,\"data\":{\"kind\":\"cancelled\"},\"message\":\"cancelled\"}],\"name\":\"terminal.send\",\"paramStructure\":\"by-name\",\"params\":[{\"description\":\"Who is sending (`HC_TERMINAL_ID`, else the calling process's parent), so a\\nbare wait from the same caller waits for this send's turn.\",\"name\":\"caller\",\"required\":false,\"schema\":{\"description\":\"Who is sending (`HC_TERMINAL_ID`, else the calling process's parent), so a\\nbare wait from the same caller waits for this send's turn.\",\"type\":[\"string\",\"null\"]}},{\"description\":\"Type even if the program is blocked (it may answer its dialog).\",\"name\":\"force\",\"required\":false,\"schema\":{\"default\":false,\"description\":\"Type even if the program is blocked (it may answer its dialog).\",\"type\":\"boolean\"}},{\"description\":\"Only type if the status is exactly this.\",\"name\":\"if\",\"required\":false,\"schema\":{\"anyOf\":[{\"$ref\":\"#/components/schemas/IdleOrWorking\"},{\"type\":\"null\"}],\"description\":\"Only type if the status is exactly this.\"}},{\"description\":\"The terminal: `t7`, a name, or `machine/t7`.\",\"name\":\"terminal\",\"required\":true,\"schema\":{\"description\":\"The terminal: `t7`, a name, or `machine/t7`.\",\"type\":\"string\"}},{\"description\":\"Pasted, then submitted with Enter.\",\"name\":\"text\",\"required\":true,\"schema\":{\"description\":\"Pasted, then submitted with Enter.\",\"type\":\"string\"}},{\"description\":\"With wait: seconds before it checks in (default: config, else 180).\",\"name\":\"timeout\",\"required\":false,\"schema\":{\"description\":\"With wait: seconds before it checks in (default: config, else 180).\",\"format\":\"double\",\"type\":[\"number\",\"null\"]}},{\"description\":\"Then wait for the turn this send started.\",\"name\":\"wait\",\"required\":false,\"schema\":{\"default\":false,\"description\":\"Then wait for the turn this send started.\",\"type\":\"boolean\"}}],\"result\":{\"name\":\"result\",\"schema\":{\"$ref\":\"#/components/schemas/SendResult\"}}}]}"
	guardSchemaReady     = "{\"openrpc\":\"1.3.2\",\"info\":{\"title\":\"herdr-core\",\"version\":\"0.1.20\"},\"components\":{\"schemas\":{\"IdleOrWorking\":{\"enum\":[\"idle\",\"working\",\"ready\"],\"type\":\"string\"}}},\"methods\":[{\"description\":\"Paste text and press Enter after a person sends or clears their draft (at most 60 s since their last key), otherwise after ~3 s of quiet. Keys pressed during delivery are held, then delivered. Refuses a blocked program unless `force`.\",\"errors\":[{\"code\":-32000,\"data\":{\"kind\":\"not_found\"},\"message\":\"not_found\"},{\"code\":-32000,\"data\":{\"kind\":\"machine_unknown\"},\"message\":\"machine_unknown\"},{\"code\":-32000,\"data\":{\"kind\":\"finished\"},\"message\":\"finished\"},{\"code\":-32000,\"data\":{\"kind\":\"unavailable\"},\"message\":\"unavailable\"},{\"code\":-32000,\"data\":{\"kind\":\"blocked\"},\"message\":\"blocked\"},{\"code\":-32000,\"data\":{\"kind\":\"status_mismatch\"},\"message\":\"status_mismatch\"},{\"code\":-32602,\"data\":{\"kind\":\"invalid_params\"},\"message\":\"invalid_params\"},{\"code\":-32000,\"data\":{\"kind\":\"config\"},\"message\":\"config\"},{\"code\":-32000,\"data\":{\"kind\":\"cancelled\"},\"message\":\"cancelled\"}],\"name\":\"terminal.send\",\"paramStructure\":\"by-name\",\"params\":[{\"description\":\"Who is sending (`HC_TERMINAL_ID`, else the calling process's parent), so a\\nbare wait from the same caller waits for this send's turn.\",\"name\":\"caller\",\"required\":false,\"schema\":{\"description\":\"Who is sending (`HC_TERMINAL_ID`, else the calling process's parent), so a\\nbare wait from the same caller waits for this send's turn.\",\"type\":[\"string\",\"null\"]}},{\"description\":\"Type even if the program is blocked (it may answer its dialog).\",\"name\":\"force\",\"required\":false,\"schema\":{\"default\":false,\"description\":\"Type even if the program is blocked (it may answer its dialog).\",\"type\":\"boolean\"}},{\"description\":\"Only type if the status is exactly this.\",\"name\":\"if\",\"required\":false,\"schema\":{\"anyOf\":[{\"$ref\":\"#/components/schemas/IdleOrWorking\"},{\"type\":\"null\"}],\"description\":\"Only type if the status is exactly this.\"}},{\"description\":\"The terminal: `t7`, a name, or `machine/t7`.\",\"name\":\"terminal\",\"required\":true,\"schema\":{\"description\":\"The terminal: `t7`, a name, or `machine/t7`.\",\"type\":\"string\"}},{\"description\":\"Pasted, then submitted with Enter.\",\"name\":\"text\",\"required\":true,\"schema\":{\"description\":\"Pasted, then submitted with Enter.\",\"type\":\"string\"}},{\"description\":\"With wait: seconds before it checks in (default: config, else 180).\",\"name\":\"timeout\",\"required\":false,\"schema\":{\"description\":\"With wait: seconds before it checks in (default: config, else 180).\",\"format\":\"double\",\"type\":[\"number\",\"null\"]}},{\"description\":\"Then wait for the turn this send started.\",\"name\":\"wait\",\"required\":false,\"schema\":{\"default\":false,\"description\":\"Then wait for the turn this send started.\",\"type\":\"boolean\"}}],\"result\":{\"name\":\"result\",\"schema\":{\"$ref\":\"#/components/schemas/SendResult\"}}}]}"
)

type dispatchHcFixture struct {
	root    string
	state   string
	sd      string
	bin     string
	brief   string
	env     platform.Env
	ctx     *core.Config
	hcRules []fakecli.Rule
}

// hcWorkerGet is one state read of the fixture's worker: live, the given
// turn, and the given 7501 state word.
func hcWorkerGet(turn int, state string) string {
	return `{"address":"t7","name":"worker","state":"live","turn":` + strconv.Itoa(turn) + `,"reported":true,"status":{"state":"` + state + `"}}`
}

// newDispatchHcFixture sets up a dispatch for transport=hc in root: the
// caller terminal t1 of session sX, the fixture state dir (sd is
// <state>/sX, the session standing in for the workspace under hc), the
// worker roster row (its pane field is the hc address t7), the brief, the
// fake herdr, and the fake hc rules the test names. The composed brief and
// its report take the pinned stamp's bare names (nothing exists under them
// before the run).
func newDispatchHcFixture(t *testing.T, rules []fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	root := t.TempDir()
	state, bin := filepath.Join(root, "state"), filepath.Join(root, "bin")
	roles, home, conf := filepath.Join(root, "roles"), filepath.Join(root, "home"), filepath.Join(root, "conf")
	sd := filepath.Join(state, "sX")
	for _, dir := range []string{state, filepath.Join(sd, "wait"), filepath.Join(sd, "briefs"), filepath.Join(sd, "reports"), roles, bin, home, conf} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\nname: Implementer\nmode: edit\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(root, "brief.md")
	if err := os.WriteFile(brief, []byte("# Goal\n\nDispatch a prompt.\n# Expected result\n\nObserved.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tt7\tcodex\timplementer\topenai\t0\t\tnow\tgpt-5\ttask\timplementer\t\t\t--no-daemon\thigh\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	pinComposedStamp(t)
	all := append([]fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}, rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_SKILL_DIR": testSkillDir(t), "SOHO_ROLES": roles,
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off", "SOHO_BRIEF_LINT": "off",
		"SOHO_PROMPT_CHECK_SECONDS": "1", "SOHO_WAIT_POLL_MS": "50",
		"GORACE": fakecli.RaceOptions(testutil.CleanEnv(t)),
	}
	return &dispatchHcFixture{root: root, state: state, sd: sd, bin: bin, brief: brief, env: env, ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}, hcRules: all}
}

// scriptDispatchHc keeps the client parser and backend in the delivery path
// while replacing their child launches. The shared ceiling advances with
// scripted calls, including advisory reads before it starts. Calls still go
// into the fixture log, in order with any real fake-exec calls from Run.
func (f *dispatchHcFixture) scriptDispatchHc(t *testing.T) *dispatchHcScriptClock {
	t.Helper()
	log, err := os.OpenFile(filepath.Join(f.bin, "hc.calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	oldServices, oldClock := newDispatchServices, dispatchCeilingNow
	t.Cleanup(func() {
		newDispatchServices, dispatchCeilingNow = oldServices, oldClock
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	clock := &dispatchHcScriptClock{t: t, now: time.Unix(0, 0)}
	dispatchCeilingNow = func() time.Time { return clock.now }
	calls := json.NewEncoder(log)
	numbers := make(map[string]int)
	for _, rule := range f.hcRules {
		if rule.AnyArgs || rule.WaitFile != "" || rule.Signal != "" {
			t.Fatalf("unsupported scripted dispatch hc rule: %+v", rule)
		}
	}
	newDispatchServices = func(env platform.Env) transport.Services {
		if env.Get("SOHO_TRANSPORT") != "hc" {
			t.Fatal("scripted dispatch launcher requires transport=hc")
		}
		client := hc.New(env)
		client.Launch = func(ctx context.Context, _ platform.Env, argv ...string) platform.RunResult {
			remaining := clock.remaining(ctx)
			budget, _ := ctx.Value(dispatchHcScriptBudgetKey{}).(*dispatchHcScriptBudget)
			clock.launches = append(clock.launches, dispatchHcScriptLaunch{
				Argv: append([]string{}, argv...), Guarded: budget.guarded,
				Timeout: budget.timeout, Remaining: remaining,
			})
			if remaining <= 0 {
				return platform.RunResult{TimedOut: true}
			}
			if err := calls.Encode(fakecli.Call{Argv: argv, Cwd: f.root}); err != nil {
				t.Fatal(err)
			}
			key := strings.Join(argv, "\x00")
			numbers[key]++
			for _, rule := range f.hcRules {
				matches := slices.Equal(argv, rule.Argv) ||
					(rule.ArgvPrefix && len(argv) >= len(rule.Argv) && slices.Equal(argv[:len(rule.Argv)], rule.Argv))
				if !matches || (rule.Call != 0 && rule.Call != numbers[key]) {
					continue
				}
				elapsed := time.Duration(max(1, rule.Delay)) * time.Millisecond
				clock.now = clock.now.Add(min(elapsed, remaining))
				if elapsed >= remaining {
					return platform.RunResult{TimedOut: true}
				}
				status := rule.Code
				return platform.RunResult{Status: &status, Stdout: rule.Stdout + string(rule.StdoutBytes), Stderr: rule.Stderr + string(rule.StderrBytes)}
			}
			t.Fatalf("no scripted dispatch hc rule for %q", argv)
			return platform.RunResult{}
		}
		svc := hcbackend.NewWithClient(env, client)
		scripted := dispatchHcScriptTransport{Transport: svc.Runtime, LegacyTransport: svc.Legacy, clock: clock}
		svc.Runtime, svc.Legacy = scripted, scripted
		return svc
	}
	return clock
}

type dispatchHcScriptClock struct {
	t        *testing.T
	now      time.Time
	launches []dispatchHcScriptLaunch
}

// dispatchHcScriptLaunch records what the production call asked the scripted
// launcher for: the bound (per-call timeout) and the allowance left at the
// attempt, so a test can assert the exact deadline a send was given instead
// of measuring host wall time.
type dispatchHcScriptLaunch struct {
	Argv      []string
	Guarded   bool
	Timeout   time.Duration
	Remaining time.Duration
}

// deliverySend returns the single guarded send that carries the prompt text
// (the delivery send; the send-guard probe argv is send --help), plus
// whether there was exactly one.
func (c *dispatchHcScriptClock) deliverySend() (dispatchHcScriptLaunch, bool) {
	var found *dispatchHcScriptLaunch
	for i, l := range c.launches {
		if l.Guarded && len(l.Argv) >= 2 && l.Argv[0] == "send" && l.Argv[1] == "--if" {
			if found != nil {
				return dispatchHcScriptLaunch{}, false
			}
			found = &c.launches[i]
		}
	}
	if found == nil {
		return dispatchHcScriptLaunch{}, false
	}
	return *found, true
}

type dispatchHcScriptBudgetKey struct{}

type dispatchHcScriptBudget struct {
	parent   context.Context
	launch   context.Context
	deadline time.Time
	timeout  time.Duration
	guarded  bool
}

func (c *dispatchHcScriptClock) bind(ctx context.Context, call transport.Call, guarded bool) context.Context {
	c.t.Helper()
	if ctx == nil {
		ctx = context.Background()
	}
	// The scripted dispatch paths use deadline-free parents. Explicit
	// cancellation is observable without consulting the adapter's real timer.
	if _, ok := ctx.Deadline(); ok {
		c.t.Fatal("scripted dispatch call has a parent deadline")
	}
	timeout := call.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second // Default for an unspecified hc call timeout.
	}
	budget := &dispatchHcScriptBudget{parent: ctx, deadline: c.now.Add(timeout), timeout: timeout, guarded: guarded}
	return context.WithValue(ctx, dispatchHcScriptBudgetKey{}, budget)
}

func (c *dispatchHcScriptClock) remaining(ctx context.Context) time.Duration {
	c.t.Helper()
	budget, ok := ctx.Value(dispatchHcScriptBudgetKey{}).(*dispatchHcScriptBudget)
	if !ok {
		c.t.Fatal("scripted dispatch launch has no bound timeout")
	}
	if budget.parent.Err() != nil {
		return 0
	}
	if budget.launch != nil && budget.launch != ctx {
		if budget.guarded {
			c.t.Fatal("guarded send changed context between launches")
		}
		// A raw roster read can resolve the session first, then list
		// with a new adapter context and its own per-launch timeout.
		budget.deadline = c.now.Add(budget.timeout)
	}
	budget.launch = ctx
	return max(0, budget.deadline.Sub(c.now))
}

// The decorator binds the requested timeout before the real backend creates
// a context or starts a launch. The advisory and delivery paths share only
// the synthetic clock, never the same allowance.
type dispatchHcScriptTransport struct {
	transport.Transport
	transport.LegacyTransport
	clock *dispatchHcScriptClock
}

func (s dispatchHcScriptTransport) Get(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[transport.Terminal] {
	return s.Transport.Get(s.clock.bind(ctx, call, false), target, call)
}

func (s dispatchHcScriptTransport) List(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.Terminal] {
	return s.Transport.List(s.clock.bind(ctx, call, false), scope, call)
}

func (s dispatchHcScriptTransport) Send(ctx context.Context, target transport.Target, send transport.Send, call transport.Call) transport.Reply[string] {
	return s.Transport.Send(s.clock.bind(ctx, call, !send.Queue), target, send, call)
}

func (s dispatchHcScriptTransport) AgentListRaw(ctx context.Context, call transport.Call) transport.Reply[[]json.RawMessage] {
	return s.LegacyTransport.AgentListRaw(s.clock.bind(ctx, call, false), call)
}

func TestDispatchHcScriptBudgetIgnoresHostDeadline(t *testing.T) {
	clock := &dispatchHcScriptClock{t: t, now: time.Unix(0, 0)}
	parent, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	call := transport.Call{Timeout: time.Second}
	bound := clock.bind(parent, call, true)
	expired, cancel := context.WithDeadline(bound, time.Unix(-1, 0))
	t.Cleanup(cancel)
	if expired.Err() != context.DeadlineExceeded {
		t.Fatal("the adapter deadline stand-in must already be expired")
	}
	if got := clock.remaining(expired); got != time.Second {
		t.Fatalf("allowance at first launch = %s, want 1s", got)
	}
	clock.now = clock.now.Add(600 * time.Millisecond)
	if got := clock.remaining(expired); got != 400*time.Millisecond {
		t.Fatalf("allowance in the same guarded context = %s, want 400ms", got)
	}
	clock.now = clock.now.Add(400 * time.Millisecond)
	if got := clock.remaining(expired); got != 0 {
		t.Fatalf("exhausted allowance = %s, want 0", got)
	}
	next := clock.bind(parent, call, true)
	stop()
	if got := clock.remaining(next); got != 0 {
		t.Fatalf("cancelled parent allowance = %s, want 0", got)
	}
}

// newDispatchHcOpencodeFixture is the hc dispatch fixture with the roster
// row's kind opencode (the SOH-201 native primary): the caller t1 of
// session sX, the sd, the roles, the brief, the fakes and the env are the
// codex fixture's; only the roster row differs.
func newDispatchHcOpencodeFixture(t *testing.T, rules []fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	root := t.TempDir()
	state, bin := filepath.Join(root, "state"), filepath.Join(root, "bin")
	roles, home, conf := filepath.Join(root, "roles"), filepath.Join(root, "home"), filepath.Join(root, "conf")
	sd := filepath.Join(state, "sX")
	for _, dir := range []string{state, filepath.Join(sd, "wait"), filepath.Join(sd, "briefs"), filepath.Join(sd, "reports"), roles, bin, home, conf} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(roles, "implementer.md"), []byte("---\nname: Implementer\nmode: edit\n---\nRole body.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(root, "brief.md")
	if err := os.WriteFile(brief, []byte("# Goal\n\nDispatch a prompt.\n# Expected result\n\nObserved.\n# Owned files\n\nnone\n# Forbidden\n\nNo commit or push.\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tt7\topencode\timplementer\t\t0\t\tnow\tanthropic/claude-sonnet-4\ttask\timplementer\t\t\t\t\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	pinComposedStamp(t)
	all := append([]fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}, rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_SKILL_DIR": testSkillDir(t), "SOHO_ROLES": roles,
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off", "SOHO_BRIEF_LINT": "off",
		"SOHO_PROMPT_CHECK_SECONDS": "1", "SOHO_WAIT_POLL_MS": "50",
		"GORACE": fakecli.RaceOptions(testutil.CleanEnv(t)),
	}
	return &dispatchHcFixture{root: root, state: state, sd: sd, bin: bin, brief: brief, env: env, ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}}
}

// hcOpencodeRecord is one native opencode terminal record the fixture
// scripts for the Get on the roster's own terminal id.
type hcOpencodeRecord struct {
	address     string
	nativeState string
	state       string
	reported    bool
	app         string
	profile     string
}

// hcOpencodeObserved is the exact observation the native primary terminal
// reports: live, the idle 7501 word, reported, app opencode, the primary
// profile under the label.
var hcOpencodeObserved = hcOpencodeRecord{
	address: "t7", nativeState: "live", state: "idle", reported: true,
	app: "opencode", profile: kinds.OpenCodePrimaryProfile,
}

// hcOpencodeGet renders the record as the hc core answers `get t7 --json`:
// the address, the native lifecycle state, the turn, the reported flag,
// the 7501 state word with the status app, and the launch profile label
// (an empty profile omits the label entirely).
func hcOpencodeGet(rec hcOpencodeRecord) string {
	out := `{"address":"` + rec.address + `","name":"worker","state":"` + rec.nativeState + `","turn":7,"reported":` + strconv.FormatBool(rec.reported) + `,"status":{"state":"` + rec.state + `","app":"` + rec.app + `"}`
	if rec.profile != "" {
		out += `,"labels":{"soho.launch_profile":"` + rec.profile + `"}`
	}
	return out + `}`
}

func (f *dispatchHcFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return Run(append([]string{"dispatch"}, args...), f.env)
	}()
	return code, out.String(), stderr.String()
}

func (f *dispatchHcFixture) hcCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

// assertHcNeverTouchedHerdr fails the test when the fake herdr recorded any
// call: under transport=hc the dispatch must reach the worker only through
// hc.
func (f *dispatchHcFixture) assertHcNeverTouchedHerdr(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		t.Fatalf("herdr was called: %#v", calls)
	}
}

// guardProbeRules are the read-only capability probes of one ordinary
// (non-queue) guarded send, answered with the primary's OLD idle/working
// capability: both sides prove idle, so the guard selects it.
func guardProbeRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"send", "--help"}, Stdout: guardHelpOld},
		{Argv: []string{"schema", "--json"}, Stdout: guardSchemaOld},
	}
}

// guardProbeRulesReady answer the same probes with the ready capability:
// both sides prove ready, so the guard selects it.
func guardProbeRulesReady() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"send", "--help"}, Stdout: guardHelpReady},
		{Argv: []string{"schema", "--json"}, Stdout: guardSchemaReady},
	}
}

// isRealSend is one terminal input send: a send that is not the read-only
// send --help capability probe.
func isRealSend(argv []string) bool {
	return len(argv) > 0 && argv[0] == "send" && !(len(argv) == 2 && argv[1] == "--help")
}

// hcSends returns the recorded real send calls (the read-only send --help
// capability probe is not terminal input and is excluded), in order.
func hcSends(calls []fakecli.Call) []fakecli.Call {
	var out []fakecli.Call
	for _, c := range calls {
		if isRealSend(c.Argv) {
			out = append(out, c)
		}
	}
	return out
}

// guardProbeCalls counts the read-only capability probes the guarded send
// issued: the send --help parse probe and the schema --json serving probe.
func guardProbeCalls(calls []fakecli.Call) (help, schema int) {
	for _, c := range calls {
		switch {
		case len(c.Argv) == 2 && c.Argv[0] == "send" && c.Argv[1] == "--help":
			help++
		case len(c.Argv) == 2 && c.Argv[0] == "schema" && c.Argv[1] == "--json":
			schema++
		}
	}
	return help, schema
}

func dispatchHcOutputStatus(t *testing.T, out string) string {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out, err)
	}
	status, _ := value["wait_status"].(string)
	return status
}

// TestDispatchHcIdleWorkerAccepted is acceptance (a): an idle worker, the
// exact send argv, started true, the accepted sidecar, no screen read and no
// key around the send, and no herdr call.
func TestDispatchHcIdleWorkerAccepted(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "submitted" {
		t.Fatalf("status=%q, want submitted (out=%s)", status, out)
	}
	sends := hcSends(f.hcCalls(t))
	if len(sends) != 1 {
		t.Fatalf("sends=%d, want exactly one: %#v", len(sends), sends)
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	argv := sends[0].Argv
	want := []string{"send", "--if", "idle", "--json", "--", "worker"}
	if len(argv) != len(want)+1 {
		t.Fatalf("argv=%#v, want %v plus the text", argv, want)
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d]=%q, want %q (argv=%#v)", i, argv[i], want[i], argv)
		}
	}
	// The send text is the pointer prompt: the composed brief's path and the
	// report's path, the same text the herdr path types into the terminal.
	stamp := composedStampOf(f, t)
	composedPath := filepath.Join(f.sd, "briefs", "worker-"+stamp+".md")
	reportPath := filepath.Join(f.sd, "reports", "worker-"+stamp+".md")
	wantText := fmt.Sprintf("Read the file %s in full and execute it. It contains your role, your brief, and your report contract. When finished, write your report to %s and reply with exactly that path and nothing else.", composedPath, reportPath)
	if argv[6] != wantText {
		t.Fatalf("send text = %q, want %q", argv[6], wantText)
	}
	assertNoReadsOrKeysAroundTheSend(t, f.hcCalls(t))
	f.assertHcNeverTouchedHerdr(t)
	sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+composedStampOf(f, t)+".dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
		t.Fatalf("sidecar = %s, want submission accepted", sidecar)
	}
}

// assertNoReadsOrKeysAroundTheSend pins the skipped step set: under hc the
// dispatch sends no key at all and reads no screen before the send (the
// settle, H0, prior-auth and composer reads the herdr path sends); the
// --no-wait observation phase may read the screen after the send, as the
// herdr path's no-wait phase does.
func assertNoReadsOrKeysAroundTheSend(t *testing.T, calls []fakecli.Call) {
	t.Helper()
	sendIndex := -1
	for i, c := range calls {
		if isRealSend(c.Argv) {
			sendIndex = i
			break
		}
	}
	if sendIndex < 0 {
		t.Fatal("no send recorded, want the send under test")
	}
	for i, c := range calls {
		if len(c.Argv) == 0 {
			continue
		}
		if c.Argv[0] == "keys" {
			t.Fatalf("a key was sent under hc: %#v", c)
		}
		if c.Argv[0] == "read" && i < sendIndex {
			t.Fatalf("a screen read before the send under hc: %#v", c)
		}
	}
}

// TestDispatchHcTurnRiseArrives is acceptance (b): started false, then a get
// with a greater turn is arrival proof inside the check window.
func TestDispatchHcTurnRiseArrives(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(8, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...))
	// The window is generous so the acceptance does not depend on the fake
	// process's start time under host load; the test ends as soon as the
	// turn rise is observed.
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "30"
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "submitted" {
		t.Fatalf("status=%q, want submitted (out=%s)", status, out)
	}
	if len(hcSends(f.hcCalls(t))) != 1 {
		t.Fatalf("sends: %#v, want exactly one", hcSends(f.hcCalls(t)))
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	// The arrival probe is the second get (the first is the pre-send idle
	// check); it saw turn 8 > the send's turn 7.
	gets := 0
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) == 3 && c.Argv[0] == "get" && c.Argv[1] == "worker" {
			gets++
		}
	}
	if gets < 2 {
		t.Fatalf("worker gets=%d, want the pre-send check and the arrival probe", gets)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcNoTurnRiseIsNotReceived is acceptance (c): started false and
// the turn never moves, so the not-received path with the reason, and exactly
// one send (no resend under hc).
func TestDispatchHcNoTurnRiseIsNotReceived(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "not-received" {
		t.Fatalf("status=%q, want not-received (out=%s)", status, out)
	}
	// The hc not-received line is pinned exactly: under hc it names `hc
	// read`, never the herdr pane read (the herdr wording stays as the
	// herdr tests pin it).
	wantLine := "soho: warning: prompt to 'worker' was not received after no turn started under hc; read the terminal (hc read worker) before sending anything else"
	if !strings.Contains(errText, wantLine) {
		t.Fatalf("stderr=%q, want the exact hc not-received line %q", errText, wantLine)
	}
	if len(hcSends(f.hcCalls(t))) != 1 {
		t.Fatalf("sends: %#v, want exactly one (no resend under hc)", hcSends(f.hcCalls(t)))
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcBlockedRestoresThePointer is acceptance (d): a send that
// exits 9 takes the blocked result with cause hc-blocked, and the task
// pointer is restored like the codex-hooks-review block.
func TestDispatchHcBlockedRestoresThePointer(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 9, Stderr: `{"error":{"kind":"blocked","message":"worker is blocked"}}`},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 7 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out, err)
	}
	if value["wait_status"] != "blocked" {
		t.Fatalf("wait_status=%v, want blocked (out=%s)", value["wait_status"], out)
	}
	cause, _ := value["cause"].(string)
	if cause != "hc-blocked" {
		t.Fatalf("cause=%q, want hc-blocked (out=%s)", cause, out)
	}
	// The task pointer and the last-report pointer are restored: the
	// fixture had no prior dispatch, so both are gone.
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err == nil {
		t.Fatal("task pointer was not restored (still present)")
	}
	if _, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker")); err == nil {
		t.Fatal("last-report pointer was not restored (still present)")
	}
	marker, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.submit-failed"))
	if err != nil || !strings.HasSuffix(string(marker), " -\n") {
		t.Fatalf("failed submission marker=%q err=%v, want absent-pointer sentinel", marker, err)
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcBusyRetriesOnceWhenIdle is acceptance (e): a send that exits
// 10 (the worker went working), then a get that settles to idle, then a
// second send that succeeds: two sends, accepted.
func TestDispatchHcBusyRetriesOnceWhenIdle(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(8, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 1, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"the terminal is working"}}`},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 2, Stdout: `{"turn":8,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "submitted" {
		t.Fatalf("status=%q, want submitted (out=%s)", status, out)
	}
	sends := hcSends(f.hcCalls(t))
	if len(sends) != 2 {
		t.Fatalf("sends=%d, want exactly two (the busy retry): %#v", len(sends), sends)
	}
	// The retry re-runs the guarded send, so the read-only capability probes
	// run twice: once per guarded send attempt.
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 2 || schema != 2 {
		t.Fatalf("capability probes help=%d schema=%d, want the two read-only pairs", help, schema)
	}
	sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+composedStampOf(f, t)+".dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
		t.Fatalf("sidecar = %s, want submission accepted", sidecar)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcQueueRefusesBusyCodex preserves its task without typing.
func TestDispatchHcQueueRefusesBusyCodex(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--queue")
	if code != 4 || !strings.Contains(errText, "queued dispatch was not sent") || len(hcSends(f.hcCalls(t))) != 1 {
		t.Fatalf("code=%d out=%s stderr=%s sends=%#v", code, out, errText, hcSends(f.hcCalls(t)))
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcCompactRefusedBeforeSend is acceptance (g): --compact is
// refused with exit 2 and the exact line, before anything is sent.
func TestDispatchHcCompactRefusedBeforeSend(t *testing.T) {
	f := newDispatchHcFixture(t, nil)
	code, out, errText := f.run(t, "worker", f.brief, "--compact", "--no-wait")
	if code != 2 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if want := "soho: dispatch: --compact is not supported under transport=hc yet\n"; errText != want {
		t.Fatalf("stderr=%q, want exactly %q", errText, want)
	}
	if out != "" {
		t.Fatalf("stdout=%q, want nothing", out)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends before the refusal: %#v", sends)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcReadyWorkerAccepted is acceptance (h): the local parser and
// the serving enum both prove ready, so the guarded send goes out as
// --if ready — the ready word is proven per call, never assumed.
func TestDispatchHcReadyWorkerAccepted(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRulesReady(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "ready", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "submitted" {
		t.Fatalf("status=%q, want submitted (out=%s)", status, out)
	}
	sends := hcSends(f.hcCalls(t))
	if len(sends) != 1 {
		t.Fatalf("sends=%d, want exactly one: %#v", len(sends), sends)
	}
	argv := sends[0].Argv
	if len(argv) < 3 || argv[1] != "--if" || argv[2] != "ready" {
		t.Fatalf("argv=%#v, want the guarded send to carry --if ready", argv)
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	assertNoReadsOrKeysAroundTheSend(t, f.hcCalls(t))
	f.assertHcNeverTouchedHerdr(t)
	sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+composedStampOf(f, t)+".dispatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
		t.Fatalf("sidecar = %s, want submission accepted", sidecar)
	}
}

// TestDispatchHcUnknownCapabilityZeroSend is acceptance (i): the parser
// proves only working and the serving enum proves idle and working — no
// guard is proven on both sides — so the dispatch refuses with the
// submission failure, the capability refusal in the raw result, and exactly
// the two read-only probes: no send at all, never an idle fallback.
func TestDispatchHcUnknownCapabilityZeroSend(t *testing.T) {
	f := newDispatchHcFixture(t, []fakecli.Rule{
		{Argv: []string{"send", "--help"}, Stdout: guardHelpWorkingOnly},
		{Argv: []string{"schema", "--json"}, Stdout: guardSchemaOld},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
	})
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if status := dispatchHcOutputStatus(t, out); status != "error" {
		t.Fatalf("status=%q, want error (out=%s)", status, out)
	}
	wantRaw := "cannot prove the --if guard for worker worker: no --if guard is proven on both sides"
	if !strings.Contains(out, wantRaw) {
		t.Fatalf("out=%s, want the capability refusal %q", out, wantRaw)
	}
	wantWarn := "soho: warning: prompt submission failed (protocol: cannot prove the --if guard for worker worker: no --if guard is proven on both sides: the parser holds [working], the serving enum holds [idle working]; cause: no --if guard is proven on bot...); inspect with: hc get worker && hc read worker. Do not resend blindly."
	if !strings.Contains(errText, wantWarn) {
		t.Fatalf("stderr=%q, want the inspection warning %q", errText, wantWarn)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d, want exactly zero (no idle fallback): %#v", len(sends), sends)
	}
	if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
		t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestDispatchHcOMPRefusedBeforeSend(t *testing.T) {
	f := newDispatchHcFixture(t, nil)
	roster := filepath.Join(f.sd, "agents.tsv")
	body, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte("worker\tt7\tcodex\t"), []byte("worker\tt7\tomp\t"), 1)
	if err := os.WriteFile(roster, body, 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	const want = "soho: dispatch: managed OMP workers require the legacy Herdr transport. Use transport=herdr\n"
	if code != 2 || out != "" || stderr != want {
		t.Fatalf("code=%d stdout=%q stderr=%q, want exit 2, empty stdout and %q", code, out, stderr, want)
	}
	for _, call := range f.hcCalls(t) {
		if !slices.Equal(call.Argv, []string{"get", "t1", "--json"}) &&
			!slices.Equal(call.Argv, []string{"ls", "--label", "soho.session=sX", "--json"}) {
			t.Fatalf("unexpected hc call before refusal: %q", call.Argv)
		}
	}
	f.assertHcNeverTouchedHerdr(t)
	entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("composed briefs=%v err=%v, want none", entries, err)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task report pointer exists or cannot be checked: %v", err)
	}
}

// composedStampOf recovers the composed brief's stamp from the fixture's
// briefs dir (one dispatch, one composed brief).
func composedStampOf(f *dispatchHcFixture, t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	var files []string
	for _, entry := range entries {
		name := entry.Name()
		// Every matching entry counts, as Glob counted them; a lone match
		// that is a directory is refused below.
		if strings.HasPrefix(name, "worker-") && strings.HasSuffix(name, ".md") {
			files = append(files, name)
			if entry.IsDir() {
				t.Fatalf("composed brief %q is a directory", name)
			}
		}
	}
	if err != nil || len(files) != 1 {
		t.Fatalf("composed briefs = %#v (err %v), want exactly one", files, err)
	}
	name := filepath.Base(files[0])
	if !strings.HasPrefix(name, "worker-") || !strings.HasSuffix(name, ".md") {
		t.Fatalf("composed brief %q, want worker-<stamp>.md", name)
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "worker-"), ".md")
}

// TestDispatchHcOpenCodePrimary pins the SOH-201 hc+opencode gate: the
// dispatch reads the roster's own terminal id through Get and admits the
// send only while it reports the exact live primary profile; every other
// observation refuses with the fixed line and zero input, report-pointer,
// sidecar, screen or provider side effect. The admitted worker keeps the
// existing queue, when-idle, working and blocked semantics: Observed is
// not Ready, so no readiness check or guard downgrade is added.
func TestDispatchHcOpenCodePrimary(t *testing.T) {
	const refuseLine = "soho: dispatch: opencode requires a live reported primary launch profile under transport=hc\n"
	observations := []struct {
		name string
		rec  hcOpencodeRecord
	}{
		{"missing-profile", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "opencode"}},
		{"wrong-profile", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "opencode", profile: "some-other-profile"}},
		{"not-reported", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: false, app: "opencode", profile: kinds.OpenCodePrimaryProfile}},
		{"not-live", hcOpencodeRecord{address: "t7", nativeState: "finished", state: "idle", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}},
		{"wrong-app", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "codex", profile: kinds.OpenCodePrimaryProfile}},
		{"wrong-target", hcOpencodeRecord{address: "t9", nativeState: "live", state: "idle", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}},
	}
	for _, tc := range observations {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchHcOpencodeFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(tc.rec)},
			})
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != 2 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			if errText != refuseLine {
				t.Fatalf("stderr=%q, want exactly %q", errText, refuseLine)
			}
			if out != "" {
				t.Fatalf("stdout=%q, want nothing", out)
			}
			calls := f.hcCalls(t)
			if len(hcSends(calls)) != 0 {
				t.Fatalf("terminal input before the refusal: %#v", hcSends(calls))
			}
			gateGets := 0
			for _, c := range calls {
				switch {
				case len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "t7":
					gateGets++
				case len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "worker":
					t.Fatalf("a pre-send state get before the refusal: %#v", c)
				case len(c.Argv) > 0 && (c.Argv[0] == "read" || c.Argv[0] == "keys"):
					t.Fatalf("a screen read or key before the refusal: %#v", c)
				}
			}
			if gateGets != 1 {
				t.Fatalf("gate gets=%d, want the one Get on the roster's own terminal id: %#v", gateGets, calls)
			}
			if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err == nil {
				t.Fatal("the task report pointer was written before the refusal")
			}
			if _, err := os.Stat(filepath.Join(f.sd, "last-report-worker")); err == nil {
				t.Fatal("the report pointer was written before the refusal")
			}
			if files, _ := filepath.Glob(filepath.Join(f.sd, "briefs", "worker-*")); len(files) != 0 {
				t.Fatalf("a composed brief or sidecar before the refusal: %#v", files)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
	t.Run("idle-accepted", func(t *testing.T) {
		f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeObserved)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeObserved)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
			{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if status := dispatchHcOutputStatus(t, out); status != "submitted" {
			t.Fatalf("status=%q, want submitted (out=%s)", status, out)
		}
		sends := hcSends(f.hcCalls(t))
		if len(sends) != 1 {
			t.Fatalf("sends=%d, want exactly one: %#v", len(sends), sends)
		}
		argv := sends[0].Argv
		want := []string{"send", "--if", "idle", "--json", "--", "worker"}
		if len(argv) != len(want)+1 {
			t.Fatalf("argv=%#v, want %v plus the text", argv, want)
		}
		for i := range want {
			if argv[i] != want[i] {
				t.Fatalf("argv[%d]=%q, want %q (argv=%#v)", i, argv[i], want[i], argv)
			}
		}
		if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
			t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
		}
		gateGets := 0
		for _, c := range f.hcCalls(t) {
			if len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "t7" {
				gateGets++
			}
		}
		if gateGets != 1 {
			t.Fatalf("gate gets=%d, want the one Get on the roster's own terminal id", gateGets)
		}
		sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+composedStampOf(f, t)+".dispatch.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
			t.Fatalf("sidecar = %s, want submission accepted", sidecar)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("working-busy-retry", func(t *testing.T) {
		working := hcOpencodeRecord{address: "t7", nativeState: "live", state: "working", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}
		idle := hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}
		f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, Call: 2, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(idle)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 1, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"the terminal is working"}}`},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Call: 2, Stdout: `{"turn":8,"started":true}`},
			{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if status := dispatchHcOutputStatus(t, out); status != "submitted" {
			t.Fatalf("status=%q, want submitted (out=%s)", status, out)
		}
		if len(hcSends(f.hcCalls(t))) != 2 {
			t.Fatalf("sends: %#v, want exactly two (the busy retry)", hcSends(f.hcCalls(t)))
		}
		if help, schema := guardProbeCalls(f.hcCalls(t)); help != 2 || schema != 2 {
			t.Fatalf("capability probes help=%d schema=%d, want the two read-only pairs", help, schema)
		}
		sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+composedStampOf(f, t)+".dispatch.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
			t.Fatalf("sidecar = %s, want submission accepted", sidecar)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("queue-refuses-busy-opencode", func(t *testing.T) {
		working := hcOpencodeRecord{address: "t7", nativeState: "live", state: "working", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}
		f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--queue")
		if code != 4 || !strings.Contains(errText, "queued dispatch was not sent") || len(hcSends(f.hcCalls(t))) != 1 {
			t.Fatalf("code=%d out=%s stderr=%s sends=%#v", code, out, errText, hcSends(f.hcCalls(t)))
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("when-idle", func(t *testing.T) {
		working := hcOpencodeRecord{address: "t7", nativeState: "live", state: "working", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}
		idle := hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "opencode", profile: kinds.OpenCodePrimaryProfile}
		f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(idle)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
			{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		}...))
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "30"
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--when-idle")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if status := dispatchHcOutputStatus(t, out); status != "submitted" {
			t.Fatalf("status=%q, want submitted (out=%s)", status, out)
		}
		sends := hcSends(f.hcCalls(t))
		if len(sends) != 1 {
			t.Fatalf("sends=%d, want exactly one: %#v", len(sends), sends)
		}
		argv := sends[0].Argv
		if len(argv) < 3 || argv[1] != "--if" || argv[2] != "idle" {
			t.Fatalf("argv=%#v, want the guarded send to carry --if idle", argv)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("blocked", func(t *testing.T) {
		f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeObserved)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeObserved)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 9, Stderr: `{"error":{"kind":"blocked","message":"worker is blocked"}}`},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 7 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
			t.Fatalf("dispatch JSON %q: %v", out, err)
		}
		if value["wait_status"] != "blocked" {
			t.Fatalf("wait_status=%v, want blocked (out=%s)", value["wait_status"], out)
		}
		cause, _ := value["cause"].(string)
		if cause != "hc-blocked" {
			t.Fatalf("cause=%q, want hc-blocked (out=%s)", cause, out)
		}
		if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err == nil {
			t.Fatal("task pointer was not restored (still present)")
		}
		if _, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker")); err == nil {
			t.Fatal("last-report pointer was not restored (still present)")
		}
		if len(hcSends(f.hcCalls(t))) != 1 {
			t.Fatalf("sends: %#v, want exactly one", hcSends(f.hcCalls(t)))
		}
		if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
			t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
}

// TestHCNativeModelProfile pins the model-only command against the shared
// launch resolver: the native hc+opencode combination reports the public
// launch_profile and the standalone arg with no model flag and no
// environment value; every other combination keeps its exact legacy JSON;
// a malformed native reference takes the fixed value-free refusal: exit 2
// with the soho prefix, no raw value echo and no panic.
func TestHCNativeModelProfile(t *testing.T) {
	const ref = "anthropic/claude-sonnet-4"
	legacyFields := []string{"agent_args", "effort", "effort_ceiling", "family", "kind", "model", "spec"}
	modelRun := func(t *testing.T, env platform.Env, args ...string) (int, string, string) {
		t.Helper()
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &stderr
		code := func() int {
			defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
			return Run(append([]string{"model"}, args...), env)
		}()
		return code, out.String(), stderr.String()
	}
	parseModel := func(t *testing.T, out string) map[string]any {
		t.Helper()
		var value map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
			t.Fatalf("model JSON %q: %v", out, err)
		}
		return value
	}
	sortedKeys := func(value map[string]any) []string {
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		return keys
	}
	assertFields := func(t *testing.T, value map[string]any, want []string) {
		t.Helper()
		got := sortedKeys(value)
		if len(got) != len(want) {
			t.Fatalf("fields = %v, want exactly %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("fields = %v, want exactly %v", got, want)
			}
		}
	}
	nativeFields := append([]string{"launch_profile"}, legacyFields...)
	sort.Strings(nativeFields)
	t.Run("native-standalone", func(t *testing.T) {
		f := newDispatchHcFixture(t, nil)
		code, out, errText := modelRun(t, f.env, "opencode", ref)
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		value := parseModel(t, out)
		assertFields(t, value, nativeFields)
		if value["kind"] != "opencode" || value["spec"] != ref {
			t.Fatalf("echo = %v, want kind and spec echoed", value)
		}
		if value["launch_profile"] != kinds.OpenCodePrimaryProfile {
			t.Fatalf("launch_profile=%v, want %q", value["launch_profile"], kinds.OpenCodePrimaryProfile)
		}
		agentArgs, _ := value["agent_args"].(string)
		if agentArgs != "--standalone" {
			t.Fatalf("agent_args=%q, want the standalone arg alone (no model flag, no env value)", agentArgs)
		}
		if strings.Contains(out, "OPENCODE_") {
			t.Fatalf("stdout leaks an environment override: %s", out)
		}
	})
	t.Run("legacy-opencode-herdr", func(t *testing.T) {
		f := newDispatchHcFixture(t, nil)
		f.env["SOHO_TRANSPORT"] = "herdr"
		code, out, errText := modelRun(t, f.env, "opencode", ref)
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		value := parseModel(t, out)
		assertFields(t, value, legacyFields)
		agentArgs, _ := value["agent_args"].(string)
		if strings.Contains(agentArgs, "--standalone") {
			t.Fatalf("agent_args=%q, the herdr transport keeps no standalone arg", agentArgs)
		}
	})
	t.Run("other-kind-hc", func(t *testing.T) {
		f := newDispatchHcFixture(t, nil)
		code, out, errText := modelRun(t, f.env, "codex", "gpt-5")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		value := parseModel(t, out)
		assertFields(t, value, legacyFields)
		if value["kind"] != "codex" {
			t.Fatalf("kind=%v, want codex", value["kind"])
		}
		agentArgs, _ := value["agent_args"].(string)
		if strings.Contains(agentArgs, "--standalone") {
			t.Fatalf("agent_args=%q, another kind keeps no standalone arg", agentArgs)
		}
	})
	t.Run("malformed-native-reference", func(t *testing.T) {
		f := newDispatchHcFixture(t, nil)
		const spec = "not-a-reference"
		code, out, errText := modelRun(t, f.env, "opencode", spec)
		if code != 2 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if out != "" {
			t.Fatalf("stdout=%q, want nothing", out)
		}
		const want = "soho: launch profile: model reference is malformed\n"
		if errText != want {
			t.Fatalf("stderr=%q, want exactly %q", errText, want)
		}
		if strings.Contains(errText, spec) || strings.Contains(out, spec) {
			t.Fatalf("the raw reference was echoed: stderr=%q out=%q", errText, out)
		}
	})
	// The explicit session configuration reaches the same shared resolver:
	// the inline configuration and the configuration directory are consumed
	// from the command's platform.Env (never the process environment), each
	// malformed value is refused with the resolver's own fixed value-free
	// sentinel under the soho prefix (exit 2, no stdout, no raw value echo),
	// the valid pair keeps the exact public profile output, and the
	// non-native and legacy combinations ignore the inputs.
	t.Run("malformed-inline-config", func(t *testing.T) {
		// The root repro: the session's explicit inline configuration is a
		// JSON array, which the pinned shape refuses; before the fix the
		// value never reached the resolver, so the command returned 0 with
		// the primary metadata.
		f := newDispatchHcFixture(t, nil)
		f.env["OPENCODE_CONFIG_CONTENT"] = "[]"
		code, out, errText := modelRun(t, f.env, "opencode", ref)
		if code != 2 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if out != "" {
			t.Fatalf("stdout=%q, want nothing", out)
		}
		// The exact value-free line is a fixed public-contract literal,
		// not derived from the resolver.
		const want = "soho: launch profile: inline configuration is not a single non-null JSON object\n"
		if errText != want {
			t.Fatalf("stderr=%q, want exactly %q", errText, want)
		}
		if strings.Contains(errText, "[]") {
			t.Fatalf("the raw inline configuration was echoed: %q", errText)
		}
	})
	t.Run("malformed-agents-build", func(t *testing.T) {
		// A decodable configuration whose agents entry is not an object is
		// refused with a fixed public-contract literal, not derived from
		// the resolver.
		f := newDispatchHcFixture(t, nil)
		const inline = `{"agents":"zcanary"}`
		f.env["OPENCODE_CONFIG_CONTENT"] = inline
		code, out, errText := modelRun(t, f.env, "opencode", ref)
		if code != 2 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		if out != "" {
			t.Fatalf("stdout=%q, want nothing", out)
		}
		const want = "soho: launch profile: agents or agents.build is not a JSON object\n"
		if errText != want {
			t.Fatalf("stderr=%q, want exactly %q", errText, want)
		}
		if strings.Contains(errText, "zcanary") {
			t.Fatalf("the raw inline configuration was echoed: %q", errText)
		}
	})
	t.Run("malformed-config-dir", func(t *testing.T) {
		// A configuration directory that holds invalid UTF-8 or a NUL is
		// refused before a profile is returned, with a fixed public-contract
		// literal and no echo of the stored value.
		for _, tc := range []struct {
			name string
			dir  string
		}{
			{"invalid-utf8", "\xff\xfe"},
			{"nul", "cfg\x00dir"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newDispatchHcFixture(t, nil)
				f.env["OPENCODE_CONFIG_DIR"] = tc.dir
				code, out, errText := modelRun(t, f.env, "opencode", ref)
				if code != 2 {
					t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
				}
				if out != "" {
					t.Fatalf("stdout=%q, want nothing", out)
				}
				const want = "soho: launch profile: configuration directory is malformed\n"
				if errText != want {
					t.Fatalf("stderr=%q, want exactly %q", errText, want)
				}
				if strings.Contains(errText, tc.dir) {
					t.Fatalf("the raw configuration directory was echoed: %q", errText)
				}
			})
		}
	})
	t.Run("valid-explicit-config-and-dir", func(t *testing.T) {
		// A valid explicit pair changes nothing public: the known primary
		// profile, the standalone arg alone, no model flag and the public
		// fields only; the configuration bytes and the directory never join
		// the output.
		f := newDispatchHcFixture(t, nil)
		const dir = "cfg"
		f.env["OPENCODE_CONFIG_CONTENT"] = `{}`
		f.env["OPENCODE_CONFIG_DIR"] = dir
		code, out, errText := modelRun(t, f.env, "opencode", ref)
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		value := parseModel(t, out)
		assertFields(t, value, nativeFields)
		if value["kind"] != "opencode" || value["spec"] != ref {
			t.Fatalf("echo = %v, want kind and spec echoed", value)
		}
		if value["launch_profile"] != kinds.OpenCodePrimaryProfile {
			t.Fatalf("launch_profile=%v, want %q", value["launch_profile"], kinds.OpenCodePrimaryProfile)
		}
		agentArgs, _ := value["agent_args"].(string)
		if agentArgs != "--standalone" {
			t.Fatalf("agent_args=%q, want the standalone arg alone (no model flag, no env value)", agentArgs)
		}
		if strings.Contains(out, "OPENCODE_") || strings.Contains(out, dir) {
			t.Fatalf("stdout leaks the explicit configuration inputs: %s", out)
		}
	})
	for _, tc := range []struct {
		name, kind, spec, transport string
	}{
		{"other-kind-hc", "codex", "gpt-5", "hc"},
		{"legacy-opencode-herdr", "opencode", ref, "herdr"},
	} {
		t.Run("malformed-values-ignored-"+tc.name, func(t *testing.T) {
			// The non-native and legacy combinations ignore the explicit
			// configuration inputs through the existing resolver semantics:
			// the exact legacy JSON, no profile and no standalone arg, even
			// when both inputs are malformed.
			f := newDispatchHcFixture(t, nil)
			f.env["SOHO_TRANSPORT"] = tc.transport
			f.env["OPENCODE_CONFIG_CONTENT"] = "[]"
			f.env["OPENCODE_CONFIG_DIR"] = "\xff\xfe"
			code, out, errText := modelRun(t, f.env, tc.kind, tc.spec)
			if code != 0 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			value := parseModel(t, out)
			assertFields(t, value, legacyFields)
			if value["kind"] != tc.kind {
				t.Fatalf("kind=%v, want %q", value["kind"], tc.kind)
			}
			agentArgs, _ := value["agent_args"].(string)
			if strings.Contains(agentArgs, "--standalone") {
				t.Fatalf("agent_args=%q, the non-native combination keeps no standalone arg", agentArgs)
			}
		})
	}
}

// TestDispatchHcPiNotReceivedNamesScreenProviderError is SOH-532: a pi
// worker whose provider key error drew only after spawn keeps the dispatch
// at not-received, but the result now names the last provider error line of
// the screen: a `cause` field and one stderr line. The control keeps a
// pi not-received with a clean screen exactly as it was: no cause field, no
// extra line.
func TestDispatchHcPiNotReceivedNamesScreenProviderError(t *testing.T) {
	cases := []struct {
		name, kind, screen, wantCause string
		noRead                        bool // the kind must not earn a screen read at all
	}{
		{name: "key error on screen", screen: "starting pi\nError: No API key found for opencode-go.\n", wantCause: "Error: No API key found for opencode-go."},
		{name: "last matching line wins", screen: "Error: No API key found for old.\nx\nError: Failed to resolve API key for provider\n", wantCause: "Error: Failed to resolve API key for provider"},
		{name: "clean screen unchanged", screen: "pi idle\n"},
		{name: "read failure unchanged", screen: ""},
		{name: "secret on the line is redacted", screen: "Error: No API key found for opencode-go api_key=sk-abc123def\n", wantCause: "Error: No API key found for opencode-go api_key=[redacted]"},
		{name: "other kinds keep no read", kind: "grok", screen: "Error: No API key found for opencode-go.\n", noRead: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "pi"
			}
			payload, err := json.Marshal(map[string]any{"text": tc.screen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			read := fakecli.Rule{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)}
			if tc.screen == "" {
				read = fakecli.Rule{Argv: []string{"read", "worker"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"internal","message":"read failed"}}`}
			}
			f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
				{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
				read,
			}...))
			family := "opencode-go"
			if kind == "grok" {
				family = "xai"
			}
			roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\trules\tlane\tmode\targs\teffort\nworker\tt7\t" + kind + "\timplementer\t" + family + "\t0\t\tnow\tgpt-5\ttask\timplementer\t\t\t\thigh\n"
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != 15 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			var value map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &value); err != nil {
				t.Fatalf("dispatch JSON %q: %v", out, err)
			}
			if value["wait_status"] != "not-received" {
				t.Fatalf("wait_status=%v, want not-received (out=%s)", value["wait_status"], out)
			}
			cause, _ := value["cause"].(string)
			if cause != tc.wantCause {
				t.Fatalf("cause=%q want %q (out=%s)", cause, tc.wantCause, out)
			}
			warnLine := "prompt to 'worker' was not received: the terminal shows a provider error: " + tc.wantCause
			if tc.wantCause == "" {
				if strings.Contains(errText, warnLine) {
					t.Fatalf("clean screen added a warning: %s", errText)
				}
			} else if !strings.Contains(errText, warnLine) {
				t.Fatalf("stderr=%q, want %q", errText, warnLine)
			}
			if tc.noRead {
				for _, c := range f.hcCalls(t) {
					if len(c.Argv) > 0 && c.Argv[0] == "read" && len(c.Argv) > 1 && c.Argv[1] == "worker" {
						t.Fatalf("not-received read the %s worker's screen: %v", kind, c.Argv)
					}
				}
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// TestDispatchNotReceivedKnownSeqTakesNoFreshRead pins the lock rule inside
// the not-received result itself: a call site that already read the worker's
// sequence (it holds the worker lifecycle lock) passes it as knownSeq, and
// the result then takes NO fresh transport read — neither markNotReceived's
// state read nor SOH-532's provider-error screen read. Without a known seq
// the same result reads the screen once and names the line.
func TestDispatchNotReceivedKnownSeqTakesNoFreshRead(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: `{"text":"Error: No API key found for opencode-go.\n","complete":true}`},
	}...))
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\trules\tlane\tmode\targs\teffort\nworker\tt7\tpi\timplementer\topencode-go\t0\t\tnow\topencode-go/hungerg-free\ttask\timplementer\t\t\t\thigh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(f.sd, "briefs", "worker-x.dispatch.json")
	report := filepath.Join(f.sd, "reports", "worker-x.md")
	taskReport := filepath.Join(f.sd, "reports", "worker-x.current.md")
	call := func(knownSeq ...string) map[string]any {
		t.Helper()
		out := &bytes.Buffer{}
		oldOut := platform.Stdout
		platform.Stdout = out
		code := dispatchNotReceived("worker", "implementer", "pi", "composed.md", report, taskReport, f.sd, sidecar, "", "m", "high", "sX", "sha", f.env, false, false, "no turn started under hc", knownSeq...)
		platform.Stdout = oldOut
		if code != 15 {
			t.Fatalf("code=%d", code)
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &value); err != nil {
			t.Fatalf("JSON %q: %v", out, err)
		}
		return value
	}
	if value := call("pre-seq"); value["cause"] != nil {
		t.Fatalf("knownSeq result carries a cause: %v", value["cause"])
	}
	reads := func() int {
		n := 0
		for _, c := range f.hcCalls(t) {
			if len(c.Argv) > 1 && c.Argv[0] == "read" && c.Argv[1] == "worker" {
				n++
			}
		}
		return n
	}
	if got := reads(); got != 0 {
		t.Fatalf("knownSeq result read the screen %d times, want none", got)
	}
	value := call()
	if got, _ := value["cause"].(string); got != "Error: No API key found for opencode-go." {
		t.Fatalf("cause=%q without a known seq", got)
	}
	if got := reads(); got != 1 {
		t.Fatalf("unknown-seq result read the screen %d times, want exactly one", got)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// newDispatchHcFxFixture is the hc dispatch fixture with the roster row's
// kind fx: the caller t1 of session sX, the sd, the roles, the brief, the
// fakes and the env are the opencode fixture's; only the roster row's kind
// changes.
func newDispatchHcFxFixture(t *testing.T, rules []fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	f := newDispatchHcOpencodeFixture(t, rules)
	roster := filepath.Join(f.sd, "agents.tsv")
	body, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte("worker\tt7\topencode\t"), []byte("worker\tt7\tfx\t"), 1)
	if err := os.WriteFile(roster, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// hcFxFxObserved is the exact observation the native fx terminal reports:
// live, the idle 7501 word, reported, app fx, the fx native profile under
// the label. The record projection is the opencode fixture's.
var hcFxObserved = hcOpencodeRecord{
	address: "t7", nativeState: "live", state: "idle", reported: true,
	app: "fx", profile: kinds.FxNativeProfile,
}

// TestDispatchHcFxNative pins the GH-565 hc+fx admission gate: the dispatch
// reads the roster's own terminal id through Get and admits the send only
// while the record proves the exact live fx native launch (profile label,
// reported flag, reporter app fx, native lifecycle live, the roster's own
// address); every other observation refuses with the fixed line and zero
// prompt, task-pointer, sidecar or composed-brief side effect. The admitted
// worker keeps the existing queue and busy semantics and the normal receipt:
// the exact send text naming the composed brief and the report, and the
// task-report pointer carrying the atomic publication discriminator for a
// standard composition.
func TestDispatchHcFxNative(t *testing.T) {
	const refuseLine = "soho: dispatch: fx requires a live reported fx native launch profile under transport=hc\n"
	observations := []struct {
		name string
		rec  hcOpencodeRecord
	}{
		{"missing-profile", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "fx"}},
		{"wrong-profile", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "fx", profile: "some-other-profile"}},
		{"not-reported", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: false, app: "fx", profile: kinds.FxNativeProfile}},
		{"not-live", hcOpencodeRecord{address: "t7", nativeState: "finished", state: "idle", reported: true, app: "fx", profile: kinds.FxNativeProfile}},
		{"wrong-app", hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "codex", profile: kinds.FxNativeProfile}},
		{"wrong-target", hcOpencodeRecord{address: "t9", nativeState: "live", state: "idle", reported: true, app: "fx", profile: kinds.FxNativeProfile}},
	}
	for _, tc := range observations {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchHcFxFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(tc.rec)},
			})
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != 2 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			if errText != refuseLine {
				t.Fatalf("stderr=%q, want exactly %q", errText, refuseLine)
			}
			if out != "" {
				t.Fatalf("stdout=%q, want nothing", out)
			}
			calls := f.hcCalls(t)
			if len(hcSends(calls)) != 0 {
				t.Fatalf("terminal input before the refusal: %#v", hcSends(calls))
			}
			gateGets := 0
			for _, c := range calls {
				switch {
				case len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "t7":
					gateGets++
				case len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "worker":
					t.Fatalf("a pre-send state get before the refusal: %#v", c)
				case len(c.Argv) > 0 && (c.Argv[0] == "read" || c.Argv[0] == "keys"):
					t.Fatalf("a screen read or key before the refusal: %#v", c)
				}
			}
			if gateGets != 1 {
				t.Fatalf("gate gets=%d, want the one Get on the roster's own terminal id: %#v", gateGets, calls)
			}
			if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err == nil {
				t.Fatal("the task report pointer was written before the refusal")
			}
			if _, err := os.Stat(filepath.Join(f.sd, "last-report-worker")); err == nil {
				t.Fatal("the report pointer was written before the refusal")
			}
			if files, _ := filepath.Glob(filepath.Join(f.sd, "briefs", "worker-*")); len(files) != 0 {
				t.Fatalf("a composed brief or sidecar before the refusal: %#v", files)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
	t.Run("resend-takes-the-same-gate", func(t *testing.T) {
		f := newDispatchHcFxFixture(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "codex", profile: kinds.FxNativeProfile})},
		})
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--resend")
		if code != 2 || errText != refuseLine || out != "" {
			t.Fatalf("code=%d out=%q stderr=%q, want exit 2, empty stdout and %q", code, out, errText, refuseLine)
		}
		if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
			t.Fatalf("terminal input before the refusal: %#v", sends)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("amend-takes-the-same-gate", func(t *testing.T) {
		f := newDispatchHcFxFixture(t, []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcOpencodeRecord{address: "t7", nativeState: "live", state: "idle", reported: true, app: "codex", profile: kinds.FxNativeProfile})},
		})
		openReport := filepath.Join(f.sd, "reports", "worker-open.md")
		pointer := `{"version":1,"task_report":"` + openReport + `","current":"` + openReport + `","history":[],"role":"implementer","pane":"t7"}` + "\n"
		if err := os.WriteFile(taskreport.TaskReportPointerPath(f.sd, "worker"), []byte(pointer), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(openReport+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--amend")
		if code != 2 || errText != refuseLine || out != "" {
			t.Fatalf("code=%d out=%q stderr=%q, want exit 2, empty stdout and %q", code, out, errText, refuseLine)
		}
		if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
			t.Fatalf("terminal input before the refusal: %#v", sends)
		}
		if kept, err := os.ReadFile(taskreport.TaskReportPointerPath(f.sd, "worker")); err != nil || string(kept) != pointer {
			t.Fatalf("the open task pointer changed before the refusal: %q err=%v", kept, err)
		}
		if files, _ := filepath.Glob(filepath.Join(f.sd, "briefs", "worker-*")); len(files) != 0 {
			t.Fatalf("a composed brief or sidecar before the refusal: %#v", files)
		}
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("sign-in-menu-refuses-before-input", func(t *testing.T) {
		const screen = "{\"text\":\"Welcome to fx\\n\\n   Choose a sign-in option below, or add your own API key.\\n\\n   › Add an API key\\n   esc to set up later · explore all commands with /help\\n\\n────────────────────────\\nask · grok-4.7 · high\\n\",\"complete\":true}"
		f := newDispatchHcFxFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcFxObserved)},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcFxObserved)},
			{Argv: []string{"read", "t7"}, ArgvPrefix: true, Stdout: screen},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "t7"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
		}...))
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 2 || out != "" || !strings.Contains(stderr, "finish Fx provider setup before dispatch") {
			t.Fatalf("code=%d stdout=%q stderr=%q, want the sign-in refusal", code, out, stderr)
		}
		calls := f.hcCalls(t)
		if sends := hcSends(calls); len(sends) != 0 {
			t.Fatalf("refusal sent terminal input: %v", sends)
		}
		for _, call := range calls {
			if len(call.Argv) > 0 && call.Argv[0] == "keys" {
				t.Fatalf("refusal sent keys: %v", call.Argv)
			}
		}
		for _, path := range []string{taskreport.TaskReportPointerPath(f.sd, "worker"), filepath.Join(f.sd, "last-report-worker")} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("refusal wrote or could not inspect %s: %v", path, err)
			}
		}
		if entries, err := os.ReadDir(filepath.Join(f.sd, "briefs")); err != nil || len(entries) != 0 {
			t.Fatalf("refusal wrote a composed brief or sidecar: %v (%v)", entries, err)
		}
	})

	t.Run("idle-accepted", func(t *testing.T) {
		f := newDispatchHcFxFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcFxObserved)},
			{Argv: []string{"read", "t7"}, ArgvPrefix: true, Stdout: `{"text":"𝒇x v0.0.18 · Run /help for commands\n┃ Welcome to fx\n┃ Choose a sign-in option below, or add your own API key.\n┃ esc to set up later · explore all commands with /help\nask · grok-4.7 · high\n","complete":true}`},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(hcFxObserved)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "t7"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
			{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 {
			t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
		}
		stamp := composedStampOf(f, t)
		composedPath := filepath.Join(f.sd, "briefs", "worker-"+stamp+".md")
		reportPath := filepath.Join(f.sd, "reports", "worker-"+stamp+".md")
		var receipt map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &receipt); err != nil {
			t.Fatalf("dispatch JSON %q: %v", out, err)
		}
		for _, want := range []struct{ key, value string }{
			{"wait_status", "submitted"}, {"agent", "worker"}, {"role", "implementer"},
			{"kind", "fx"}, {"composed_prompt", composedPath}, {"report", reportPath},
		} {
			if receipt[want.key] != want.value {
				t.Fatalf("receipt[%q]=%v, want %q (out=%s)", want.key, receipt[want.key], want.value, out)
			}
		}
		if receipt["report_exists"] != false {
			t.Fatalf("receipt report_exists=%v, want false: the report arrives with the worker's publication (out=%s)", receipt["report_exists"], out)
		}
		if stable, _ := receipt["task_report"].(string); stable == "" {
			t.Fatalf("receipt has no task_report settlement path (out=%s)", out)
		}
		sends := hcSends(f.hcCalls(t))
		if len(sends) != 1 {
			t.Fatalf("sends=%d, want exactly one: %#v", len(sends), sends)
		}
		argv := sends[0].Argv
		want := []string{"send", "--if", "idle", "--json", "--", "t7"}
		if len(argv) != len(want)+1 {
			t.Fatalf("argv=%#v, want %v plus the text", argv, want)
		}
		for i := range want {
			if argv[i] != want[i] {
				t.Fatalf("argv[%d]=%q, want %q (argv=%#v)", i, argv[i], want[i], argv)
			}
		}
		wantText := fmt.Sprintf("Read the file %s in full and execute it. It contains your role, your brief, and your report contract. When finished, write your report to %s and reply with exactly that path and nothing else.", composedPath, reportPath)
		if argv[6] != wantText {
			t.Fatalf("send text = %q, want %q", argv[6], wantText)
		}
		if help, schema := guardProbeCalls(f.hcCalls(t)); help != 1 || schema != 1 {
			t.Fatalf("capability probes help=%d schema=%d, want the one read-only pair", help, schema)
		}
		gateGets := 0
		for _, c := range f.hcCalls(t) {
			if slices.Equal(c.Argv, []string{"read", "t7", "--lines", "0", "--json"}) {
				break
			}
			if len(c.Argv) > 0 && c.Argv[0] == "get" && c.Argv[1] == "t7" {
				gateGets++
			}
		}
		if gateGets != 1 {
			t.Fatalf("profile gets before inspecting the Fx screen=%d, want one on the roster terminal", gateGets)
		}
		sidecar, err := os.ReadFile(filepath.Join(f.sd, "briefs", "worker-"+stamp+".dispatch.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(sidecar), `"submission":"accepted"`) {
			t.Fatalf("sidecar = %s, want submission accepted", sidecar)
		}
		pointerRaw, err := os.ReadFile(taskreport.TaskReportPointerPath(f.sd, "worker"))
		if err != nil {
			t.Fatal(err)
		}
		var pointer map[string]any
		if err := json.Unmarshal(pointerRaw, &pointer); err != nil {
			t.Fatalf("task pointer %q: %v", pointerRaw, err)
		}
		if number, ok := pointer[taskreport.AtomicReportKey].(float64); !ok || number != 1 {
			t.Fatalf("task pointer %s, want the atomic publication discriminator 1", pointerRaw)
		}
		if pointer["current"] != reportPath {
			t.Fatalf("task pointer current=%v, want the dispatched report %s", pointer["current"], reportPath)
		}
		var remaining []fakecli.Call
		checks, sent := 0, false
		for _, call := range f.hcCalls(t) {
			sent = sent || isRealSend(call.Argv)
			if slices.Equal(call.Argv, []string{"read", "t7", "--lines", "0", "--json"}) {
				if sent {
					t.Fatalf("Fx input preflight followed the send: %v", call.Argv)
				}
				checks++
				continue
			}
			remaining = append(remaining, call)
		}
		if checks != 1 {
			t.Fatalf("Fx input preflight read count=%d, want 1", checks)
		}
		assertNoReadsOrKeysAroundTheSend(t, remaining)
		f.assertHcNeverTouchedHerdr(t)
	})
	t.Run("queue-refuses-busy-fx", func(t *testing.T) {
		working := hcOpencodeRecord{address: "t7", nativeState: "live", state: "working", reported: true, app: "fx", profile: kinds.FxNativeProfile}
		f := newDispatchHcFxFixture(t, append(guardProbeRules(), []fakecli.Rule{
			{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"read", "t7"}, ArgvPrefix: true, Stdout: `{"text":"𝒇x v0.0.18 · Run /help for commands\nWorking\n","complete":true}`},
			{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcOpencodeGet(working)},
			{Argv: []string{"send", "--if", "idle", "--json", "--", "t7"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
		}...))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--queue")
		if code != 4 || !strings.Contains(errText, "queued dispatch was not sent") || len(hcSends(f.hcCalls(t))) != 1 {
			t.Fatalf("code=%d out=%s stderr=%s sends=%#v", code, out, errText, hcSends(f.hcCalls(t)))
		}
		f.assertHcNeverTouchedHerdr(t)
	})
}

func TestDispatchHcCrushInitializationDialog(t *testing.T) {
	const dialog = "  Would you like to initialize this project?\n\n    /fixture/repo\n\n  When I initialize your codebase I examine the project and\n  put the result into an AGENTS.md file which serves as\n  general context.\n\n  You can also initialize anytime via ctrl+p.\n\n  Would you like to initialize now?\n\n    Yep!     Nope\n    \n"
	const modalFooter = "  SYSADMIN MODE   ctrl+c quit • ctrl+g more\n"
	const editor = "  SYSADMIN MODE   tab change focus • / or ctrl+p commands • ctrl+m models • ctrl+c quit • ctrl+g more\n"
	record := hcOpencodeGet(hcOpencodeRecord{
		address: "t7", nativeState: "live", state: "idle", reported: true,
		app: "crush", profile: kinds.CrushNativeProfile,
	})
	for _, tc := range []struct {
		name, screen, refusal string
		readFails, wrongApp   bool
	}{
		{name: "project-initialization", screen: dialog, refusal: "finish or skip project initialization, then retry"},
		{name: "project-initialization-with-shortcut-footer", screen: dialog + modalFooter, refusal: "finish or skip project initialization, then retry"},
		{name: "unreadable", readFails: true, refusal: "cannot inspect the Crush input screen"},
		{name: "blank", refusal: "cannot inspect the Crush input screen"},
		{name: "wrong-app", wrongApp: true, refusal: "crush requires a live reported crush native launch profile"},
		{name: "editor", screen: editor},
		{name: "dialog-quoted-in-transcript-with-editor", screen: dialog + editor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"text": tc.screen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			read := fakecli.Rule{Argv: []string{"read", "t7"}, ArgvPrefix: true, Stdout: string(payload)}
			if tc.readFails {
				read.Stdout = ""
				read.Code = 1
				read.Stderr = `{"error":{"kind":"internal","message":"test read unavailable"}}`
			}
			observation := record
			if tc.wrongApp {
				observation = strings.Replace(record, `"app":"crush"`, `"app":"fx"`, 1)
			}
			f := newDispatchHcOpencodeFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: observation},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: record},
				{Argv: []string{"send", "--if", "idle", "--json", "--", "t7"}, ArgvPrefix: true, Stdout: `{"turn":8,"started":true}`},
				read,
				{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)},
			}...))
			roster := filepath.Join(f.sd, "agents.tsv")
			original, err := os.ReadFile(roster)
			if err != nil {
				t.Fatal(err)
			}
			initial := bytes.Replace(original, []byte("worker\tt7\topencode\t"), []byte("worker\tt7\tcrush\t"), 1)
			if err := os.WriteFile(roster, initial, 0o600); err != nil {
				t.Fatal(err)
			}

			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			calls := f.hcCalls(t)
			sends := hcSends(calls)
			if tc.refusal == "" {
				if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" || len(sends) != 1 {
					t.Fatalf("got exit=%d stdout=%q stderr=%q sends=%d, want one submission", code, out, stderr, len(sends))
				}
				want := []string{"send", "--if", "idle", "--json", "--", "t7"}
				if argv := sends[0].Argv; len(argv) != len(want)+1 || !slices.Equal(argv[:len(want)], want) {
					t.Fatalf("send argv=%v, want %v followed by the brief", argv, want)
				}
				return
			}
			if code != 2 || out != "" || !strings.Contains(stderr, tc.refusal) || len(sends) != 0 {
				t.Fatalf("got exit=%d stdout=%q stderr=%q sends=%d, want exit 2 without input", code, out, stderr, len(sends))
			}
			for _, call := range calls {
				if tc.wrongApp && len(call.Argv) > 0 && call.Argv[0] == "read" {
					t.Fatalf("read a foreign app screen: %v", call.Argv)
				}
				if len(call.Argv) > 0 && call.Argv[0] == "keys" {
					t.Fatalf("refusal sent keys: %v", call.Argv)
				}
			}
			for _, path := range []string{taskreport.TaskReportPointerPath(f.sd, "worker"), filepath.Join(f.sd, "last-report-worker")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("refusal created or could not inspect %s: %v", path, err)
				}
			}
			if briefs, err := os.ReadDir(filepath.Join(f.sd, "briefs")); err != nil || len(briefs) != 0 {
				t.Fatalf("refusal created a composed brief or sidecar: %v (%v)", briefs, err)
			}
			if rosterAfter, err := os.ReadFile(roster); err != nil || !bytes.Equal(initial, rosterAfter) {
				t.Fatalf("refusal changed the roster: %s (%v)", rosterAfter, err)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}
