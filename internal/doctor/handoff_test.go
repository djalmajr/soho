package doctor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// handoffSession is the session the hc caller t2c resolves: the address
// fallback hc-<address>, the fake records carrying no soho.session label.
const handoffSession = "hc-t2c"

// handoffWarningA is the case-(a) warning the brief fixes: the record names
// another terminal while this terminal is a live non-worker of the session.
func handoffWarningA(session, recorded, caller string) string {
	return fmt.Sprintf("warn   orchestrator record of session %s names %s; this terminal is %s: an incomplete handoff or a second terminal in the session; run 'soho handoff %s' from %s, or close %s\n",
		session, recorded, caller, caller, recorded, caller)
}

// handoffWarningB is the case-(b) warning the brief fixes: the record names
// the caller and another live non-worker terminal resolves the session.
func handoffWarningB(session, caller, other string) string {
	return fmt.Sprintf("warn   session %s has two live non-worker terminals (%s, %s); only one orchestrates: close %s, or run 'soho handoff %s' to move the session there\n",
		session, caller, other, other, other)
}

// handoffFakeRuntime is the minimal transport.Runtime of the check: Caller
// and List answer the fixture, and every other method fails the test, so a
// check that reads anything else cannot pass quietly.
type handoffFakeRuntime struct {
	caller       transport.Caller
	callerCalled bool
	list         transport.Reply[[]transport.Terminal]
	lists        int
}

func (f *handoffFakeRuntime) Caller() transport.Caller {
	f.callerCalled = true
	return f.caller
}

func (f *handoffFakeRuntime) List(context.Context, transport.Scope, transport.Call) transport.Reply[[]transport.Terminal] {
	f.lists++
	return f.list
}

func (f *handoffFakeRuntime) Current(context.Context, transport.Call) transport.Reply[transport.Caller] {
	panic("the two-orchestrator check reached Current")
}

func (f *handoffFakeRuntime) CheckCaller(context.Context, transport.Call) transport.Reply[transport.CallerCheck] {
	panic("the two-orchestrator check reached CheckCaller")
}

func (f *handoffFakeRuntime) Get(context.Context, transport.Target, transport.Call) transport.Reply[transport.Terminal] {
	panic("the two-orchestrator check reached Get")
}

func (f *handoffFakeRuntime) Send(context.Context, transport.Target, transport.Send, transport.Call) transport.Reply[string] {
	panic("the two-orchestrator check reached Send")
}

func (f *handoffFakeRuntime) Keys(context.Context, transport.Target, string, bool, transport.Call) transport.Reply[bool] {
	panic("the two-orchestrator check reached Keys")
}

func (f *handoffFakeRuntime) Read(context.Context, transport.Target, transport.Read, transport.Call) transport.Reply[string] {
	panic("the two-orchestrator check reached Read")
}

func (f *handoffFakeRuntime) Close(context.Context, transport.Target, transport.Call) transport.Reply[bool] {
	panic("the two-orchestrator check reached Close")
}

// handoffFixture builds the check's world on the filesystem: a Git project
// root, the state base with the session's orchestrator record naming
// recordTerminal ("" registers no record), and the hc env of caller t2c,
// which resolves the session hc-t2c by the address fallback.
func handoffFixture(t *testing.T, recordTerminal string) (platform.Env, string, *core.Config, string) {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("host has no git: %v", err)
	}
	if out, err := exec.Command(gitPath, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	for _, dir := range []string{home, state} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"PATH":            filepath.Dir(gitPath),
		"XDG_CONFIG_HOME": filepath.Join(home, "config"),
		"TMPDIR":          root,
		"SOHO_DIR":        state,
		"SOHO_TRANSPORT":  "hc",
		"HC_TERMINAL_ID":  "t2c",
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{"transport": {Value: "hc"}}}
	stateBase := core.StateRootPathForProject(ctx, env, root)
	if recordTerminal != "" {
		if err := core.EnsureSessionStateDirectory(stateBase, handoffSession); err != nil {
			t.Fatal(err)
		}
		if _, err := (sessionmeta.Store{StateBase: stateBase, SessionID: handoffSession}).Register(sessionmeta.Record{
			Schema:      sessionmeta.Schema,
			ProjectRoot: root,
			SessionID:   handoffSession,
			Terminal:    recordTerminal,
			Name:        "orch",
			Kind:        "claude",
			StartedMS:   42,
			Task:        "the task",
		}); err != nil {
			t.Fatal(err)
		}
	}
	return env, root, ctx, stateBase
}

// handoffRun runs the check against the fake and returns the doctor output
// and the warning count.
func handoffRun(ctx *core.Config, env platform.Env, cwd string, rt *handoffFakeRuntime) (string, int) {
	var out strings.Builder
	s := &Say{Out: &out}
	doctorHandoffOrchestrators(ctx, transport.Services{Runtime: rt}, env, cwd, s)
	return out.String(), s.Warn
}

// handoffCaller is the caller the fake reports: t2c inside an hc terminal.
func handoffCaller() transport.Caller {
	return transport.Caller{Inside: true, PaneID: "t2c", WorkspaceID: handoffSession}
}

// handoffTerminal builds one listed terminal record.
func handoffTerminal(address, name, session, nativeState, cwd string) transport.Terminal {
	return transport.Terminal{
		Target:      transport.Target{ID: address},
		PaneID:      address,
		Name:        name,
		State:       nativeState,
		NativeState: nativeState,
		WorkspaceID: session,
		Cwd:         cwd,
	}
}

// handoffListing is one successful listing.
func handoffListing(terms ...transport.Terminal) transport.Reply[[]transport.Terminal] {
	return transport.Reply[[]transport.Terminal]{Value: terms, Valid: true}
}

// writeHandoffRoster writes the session roster the worker cases read.
func writeHandoffRoster(t *testing.T, stateBase, session, content string) {
	t.Helper()
	dir := filepath.Join(stateBase, session)
	if err := os.WriteFile(filepath.Join(dir, "agents.tsv"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// handoffInitRepo creates one Git project directory and returns its
// canonical path.
func handoffInitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("host has no git: %v", err)
	}
	if out, err := exec.Command(gitPath, "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	return dir
}

// TestDoctorHandoffRecordNamesAnotherTerminal: case (a) — the record names
// t2old and the caller t2c is a live non-worker of the session: the warning
// names both terminals and the two remedies. The controls keep the
// comparison the case turns on: a record naming the caller prints no (a),
// and a caller in the worker roster prints none.
func TestDoctorHandoffRecordNamesAnotherTerminal(t *testing.T) {
	t.Run("record names another terminal: warn (a)", func(t *testing.T) {
		env, root, ctx, _ := handoffFixture(t, "t2old")
		rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2c", "t2c", handoffSession, "live", root))}
		out, warns := handoffRun(ctx, env, root, rt)
		if !strings.Contains(out, handoffWarningA(handoffSession, "t2old", "t2c")) {
			t.Fatalf("output lacks the (a) warning:\n%s", out)
		}
		if warns != 1 || rt.lists != 1 {
			t.Fatalf("warns = %d (want 1), listings = %d (want 1):\n%s", warns, rt.lists, out)
		}
		if strings.Contains(out, "unverified") {
			t.Fatalf("a successful listing printed the unverified note:\n%s", out)
		}
	})
	t.Run("record names the caller: no (a)", func(t *testing.T) {
		env, root, ctx, _ := handoffFixture(t, "t2c")
		rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2c", "t2c", handoffSession, "live", root))}
		out, warns := handoffRun(ctx, env, root, rt)
		if out != "" || warns != 0 {
			t.Fatalf("a record naming the caller printed:\n%s", out)
		}
	})
	t.Run("caller is a roster worker: no (a)", func(t *testing.T) {
		env, root, ctx, stateBase := handoffFixture(t, "t2old")
		writeHandoffRoster(t, stateBase, handoffSession, "build1\tt2c\tclaude\tbuild\n")
		rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2c", "t2c", handoffSession, "live", root))}
		out, warns := handoffRun(ctx, env, root, rt)
		if out != "" || warns != 0 {
			t.Fatalf("a roster-worker caller printed:\n%s", out)
		}
	})
}

// TestDoctorHandoffTwoLiveNonWorkerTerminals: case (b) — the record names
// the caller and another live non-worker terminal resolves the same session:
// the warning names the pair and the two remedies.
func TestDoctorHandoffTwoLiveNonWorkerTerminals(t *testing.T) {
	env, root, ctx, _ := handoffFixture(t, "t2c")
	rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(
		handoffTerminal("t2c", "t2c", handoffSession, "live", root),
		handoffTerminal("t2oth", "t2oth", handoffSession, "live", root),
	)}
	out, warns := handoffRun(ctx, env, root, rt)
	if !strings.Contains(out, handoffWarningB(handoffSession, "t2c", "t2oth")) {
		t.Fatalf("output lacks the (b) warning:\n%s", out)
	}
	if warns != 1 {
		t.Fatalf("warns = %d, want 1:\n%s", warns, out)
	}
	if strings.Contains(out, "unverified") {
		t.Fatalf("a successful listing printed the unverified note:\n%s", out)
	}
}

// TestDoctorHandoffSecondTerminalExclusions: none of these counts as the
// second orchestrator — a roster worker, a finished terminal, a wake child,
// an orchestrator child that is not an assistant, a terminal resolving
// another session, a terminal of another project (a forged session label
// included) and a terminal that reports no cwd. The control is the plain
// live non-worker terminal, which warns (b).
func TestDoctorHandoffSecondTerminalExclusions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		other  func(t *testing.T, root, stateBase string) transport.Terminal
		roster string
	}{
		{
			name: "roster worker",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", handoffSession, "live", root)
			},
			roster: "build1\tt2oth\tclaude\tbuild\n",
		},
		{
			name: "finished",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", handoffSession, "finished", root)
			},
		},
		{
			name: "wake child",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				term := handoffTerminal("t2oth", "wake-build1", handoffSession, "live", root)
				term.Parent, term.ParentKnown = "t2c", true
				term.ProgramHints = []string{"soho"}
				return term
			},
		},
		{
			name: "orchestrator child that is not an assistant",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				term := handoffTerminal("t2oth", "ci-watch", handoffSession, "live", root)
				term.Parent, term.ParentKnown = "t2c", true
				term.ProgramHints = []string{"soho"}
				return term
			},
		},
		{
			name: "another session",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", "hc-t9", "live", root)
			},
		},
		{
			name: "another project root",
			other: func(t *testing.T, _, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", handoffSession, "live", handoffInitRepo(t))
			},
		},
		{
			name: "no cwd",
			other: func(t *testing.T, _, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", handoffSession, "live", "")
			},
		},
		{
			name: "control: a plain live non-worker terminal warns",
			other: func(t *testing.T, root, _ string) transport.Terminal {
				return handoffTerminal("t2oth", "t2oth", handoffSession, "live", root)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, ctx, stateBase := handoffFixture(t, "t2c")
			if tc.roster != "" {
				writeHandoffRoster(t, stateBase, handoffSession, tc.roster)
			}
			rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(
				handoffTerminal("t2c", "t2c", handoffSession, "live", root),
				tc.other(t, root, stateBase),
			)}
			out, warns := handoffRun(ctx, env, root, rt)
			if strings.HasPrefix(tc.name, "control") {
				if !strings.Contains(out, handoffWarningB(handoffSession, "t2c", "t2oth")) || warns != 1 {
					t.Fatalf("the control lost the (b) warning:\n%s", out)
				}
				if strings.Contains(out, "unverified") {
					t.Fatalf("a successful listing printed the unverified note:\n%s", out)
				}
				return
			}
			if out != "" || warns != 0 {
				t.Fatalf("%s printed:\n%s", tc.name, out)
			}
		})
	}
}

// TestDoctorHandoffListingFailureIsUnverified: a failed or invalid listing
// prints one unverified note and no warning — never the empty-list silence
// a failed read must not become, in either case.
func TestDoctorHandoffListingFailureIsUnverified(t *testing.T) {
	for _, tc := range []struct {
		name     string
		record   string
		list     transport.Reply[[]transport.Terminal]
		contains []string
	}{
		{
			name:   "failed listing with a record naming another terminal",
			record: "t2old",
			list:   transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "hc core unavailable"}},
			contains: []string{
				"unverified",
				"hc core unavailable",
				"the two-orchestrator check ran nothing",
			},
		},
		{
			name:   "invalid listing with a record naming the caller",
			record: "t2c",
			list:   transport.Reply[[]transport.Terminal]{Valid: false},
			contains: []string{
				"unverified",
				"the listing is invalid",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root, ctx, _ := handoffFixture(t, tc.record)
			rt := &handoffFakeRuntime{caller: handoffCaller(), list: tc.list}
			out, warns := handoffRun(ctx, env, root, rt)
			for _, fragment := range tc.contains {
				if !strings.Contains(out, fragment) {
					t.Fatalf("output lacks %q:\n%s", fragment, out)
				}
			}
			if warns != 0 {
				t.Fatalf("a failed listing warned:\n%s", out)
			}
		})
	}
}

// TestDoctorHandoffLegacyTransportRunsNothing: the transport=herdr doctor
// runs none of the check: no caller read, no listing and no line.
func TestDoctorHandoffLegacyTransportRunsNothing(t *testing.T) {
	env, root, _, _ := handoffFixture(t, "t2old")
	delete(env, "SOHO_TRANSPORT")
	ctx := &core.Config{}
	rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2oth", "t2oth", handoffSession, "live", root))}
	out, warns := handoffRun(ctx, env, root, rt)
	if out != "" || warns != 0 || rt.lists != 0 || rt.callerCalled {
		t.Fatalf("the legacy transport ran the check: listings=%d callerCalled=%t warns=%d:\n%s", rt.lists, rt.callerCalled, warns, out)
	}
}

// TestDoctorHandoffWithoutRecordIsSilent: a session without an orchestrator
// record prints nothing and runs no listing.
func TestDoctorHandoffWithoutRecordIsSilent(t *testing.T) {
	env, root, ctx, _ := handoffFixture(t, "")
	rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2c", "t2c", handoffSession, "live", root))}
	out, warns := handoffRun(ctx, env, root, rt)
	if out != "" || warns != 0 || rt.lists != 0 {
		t.Fatalf("the no-record session printed or listed: listings=%d:\n%s", rt.lists, out)
	}
}

// handoffSessionSnapshot renders the session directory as sorted
// name-and-digest lines, the read-only boundary's evidence.
func handoffSessionSnapshot(t *testing.T, stateBase string) string {
	t.Helper()
	dir := filepath.Join(stateBase, handoffSession)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{}
	for _, entry := range entries {
		if entry.IsDir() {
			lines = append(lines, entry.Name()+"/")
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf("%s %x", entry.Name(), sha256.Sum256(data)))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// TestDoctorHandoffCheckWritesNothing: the check only reads — for both
// warnings the session directory is byte-identical before and after.
func TestDoctorHandoffCheckWritesNothing(t *testing.T) {
	t.Run("case (a)", func(t *testing.T) {
		env, root, ctx, stateBase := handoffFixture(t, "t2old")
		before := handoffSessionSnapshot(t, stateBase)
		rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(handoffTerminal("t2c", "t2c", handoffSession, "live", root))}
		out, _ := handoffRun(ctx, env, root, rt)
		if !strings.Contains(out, handoffWarningA(handoffSession, "t2old", "t2c")) {
			t.Fatalf("the control warning is missing:\n%s", out)
		}
		if after := handoffSessionSnapshot(t, stateBase); after != before {
			t.Fatalf("the session directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
	t.Run("case (b)", func(t *testing.T) {
		env, root, ctx, stateBase := handoffFixture(t, "t2c")
		before := handoffSessionSnapshot(t, stateBase)
		rt := &handoffFakeRuntime{caller: handoffCaller(), list: handoffListing(
			handoffTerminal("t2c", "t2c", handoffSession, "live", root),
			handoffTerminal("t2oth", "t2oth", handoffSession, "live", root),
		)}
		out, _ := handoffRun(ctx, env, root, rt)
		if !strings.Contains(out, handoffWarningB(handoffSession, "t2c", "t2oth")) {
			t.Fatalf("the control warning is missing:\n%s", out)
		}
		if after := handoffSessionSnapshot(t, stateBase); after != before {
			t.Fatalf("the session directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}

// TestDoctorHandoffRealBackendWarnings: the two warnings through the real
// hcbackend over a fake hc: the caller session comes from hc get, the
// listing from hc ls, and the record from the state dir.
func TestDoctorHandoffRealBackendWarnings(t *testing.T) {
	quoted := func(s string) string {
		data, err := json.Marshal(s)
		if err != nil {
			panic(err)
		}
		return string(data)
	}
	t.Run("case (a) names the record's other terminal", func(t *testing.T) {
		env, root := initHcTestFixture(t, func(root string) []fakecli.Rule {
			return []fakecli.Rule{
				{Argv: []string{"get", "t2c", "--json"}, Stdout: fmt.Sprintf(`{"address":"t2c","state":"live","status":{"app":"claude","state":"working"},"cwd":%s}`+"\n", quoted(root))},
				{Argv: []string{"ls", "--json"}, Stdout: fmt.Sprintf(`{"terminals":[{"address":"t2c","name":"t2c","state":"live","status":{"app":"claude","state":"working"},"cwd":%s}]}`+"\n", quoted(root))},
			}
		})
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"transport": {Value: "hc"}}}
		stateBase := core.StateRootPathForProject(ctx, env, root)
		if err := core.EnsureSessionStateDirectory(stateBase, handoffSession); err != nil {
			t.Fatal(err)
		}
		if _, err := (sessionmeta.Store{StateBase: stateBase, SessionID: handoffSession}).Register(sessionmeta.Record{
			Schema: sessionmeta.Schema, ProjectRoot: root, SessionID: handoffSession,
			Terminal: "t2old", Name: "orch", Kind: "claude", StartedMS: 42, Task: "the task",
		}); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		s := &Say{Out: &out}
		doctorHandoffOrchestrators(ctx, backend.New(env), env, root, s)
		if !strings.Contains(out.String(), handoffWarningA(handoffSession, "t2old", "t2c")) {
			t.Fatalf("output lacks the (a) warning:\n%s", out.String())
		}
	})
	t.Run("case (b) names the pair", func(t *testing.T) {
		env, root := initHcTestFixture(t, func(root string) []fakecli.Rule {
			return []fakecli.Rule{
				{Argv: []string{"get", "t2c", "--json"}, Stdout: fmt.Sprintf(`{"address":"t2c","state":"live","status":{"app":"claude","state":"working"},"cwd":%s}`+"\n", quoted(root))},
				{Argv: []string{"ls", "--json"}, Stdout: fmt.Sprintf(`{"terminals":[`+
					`{"address":"t2c","name":"t2c","state":"live","status":{"app":"claude","state":"working"},"cwd":%s},`+
					`{"address":"t2oth","name":"t2oth","state":"live","status":{"app":"claude","state":"idle"},"cwd":%s,"labels":{"soho.session":%s}}`+
					`]}`+"\n", quoted(root), quoted(root), quoted(handoffSession))},
			}
		})
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"transport": {Value: "hc"}}}
		stateBase := core.StateRootPathForProject(ctx, env, root)
		if err := core.EnsureSessionStateDirectory(stateBase, handoffSession); err != nil {
			t.Fatal(err)
		}
		if _, err := (sessionmeta.Store{StateBase: stateBase, SessionID: handoffSession}).Register(sessionmeta.Record{
			Schema: sessionmeta.Schema, ProjectRoot: root, SessionID: handoffSession,
			Terminal: "t2c", Name: "orch", Kind: "claude", StartedMS: 42, Task: "the task",
		}); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		s := &Say{Out: &out}
		doctorHandoffOrchestrators(ctx, backend.New(env), env, root, s)
		if !strings.Contains(out.String(), handoffWarningB(handoffSession, "t2c", "t2oth")) {
			t.Fatalf("output lacks the (b) warning:\n%s", out.String())
		}
	})
}
