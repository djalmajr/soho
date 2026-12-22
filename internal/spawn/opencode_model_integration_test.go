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

// screenStubTransport answers only the visible reads the effective-model
// check makes, so the source decision (database, footer, unreadable) is
// exercised without a terminal. screens are returned in order (the last one
// repeats), reads counts the visible reads so a test can prove an
// authoritative source adds none, and timeouts/ats/deadlines record each
// call's bound, start and context deadline. block makes a read wait for its
// call context to end before answering with the next screen anyway, like a
// backend that ignores cancellation and hands back a stale screen; delay
// makes it answer after sleeping, to land a read just short of a boundary.
type screenStubTransport struct {
	transport.Transport
	screens   []string
	fail      bool
	block     bool
	delay     time.Duration
	reads     int
	timeouts  []time.Duration
	ats       []time.Time
	deadlines []time.Time
}

func (s *screenStubTransport) Read(ctx context.Context, _ transport.Target, _ transport.Read, call transport.Call) transport.Reply[string] {
	i := s.reads
	s.reads++
	s.timeouts = append(s.timeouts, call.Timeout)
	s.ats = append(s.ats, time.Now())
	ctxDeadline, _ := ctx.Deadline()
	s.deadlines = append(s.deadlines, ctxDeadline)
	if s.block {
		<-ctx.Done()
	}
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	if s.fail {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "read failed"}}
	}
	screen := ""
	if len(s.screens) > 0 {
		if i >= len(s.screens) {
			i = len(s.screens) - 1
		}
		screen = s.screens[i]
	}
	return transport.Reply[string]{Value: screen, Valid: true}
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
		requested     string
		sqlite        bool
		dbOut         string
		dbCode        int
		screen        string
		screenFail    bool
		wantState     openCodeModelState
		wantEffective string
		wantVariant   string
	}{
		{name: "db match", sqlite: true, dbOut: `{"id":"test-model","providerID":"testprovider"}`, wantState: openCodeModelVerified, wantEffective: "testprovider/test-model"},
		{name: "db mismatch decides over a matching footer", sqlite: true, dbOut: `{"id":"other-model","providerID":"opencode-go"}`, screen: modelFooterMatch, wantState: openCodeModelMismatch, wantEffective: "opencode-go/other-model"},
		{name: "same id with another provider is a mismatch", sqlite: true, dbOut: `{"id":"test-model","providerID":"otherprov"}`, wantState: openCodeModelMismatch, wantEffective: "otherprov/test-model"},
		{name: "same provider with another id is a mismatch", sqlite: true, dbOut: `{"id":"other-model","providerID":"testprovider"}`, wantState: openCodeModelMismatch, wantEffective: "testprovider/other-model"},
		{name: "db row without provider is not readable", sqlite: true, dbOut: `{"id":"test-model"}`, screen: modelFooterMatch, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high"},
		{name: "db malformed row falls to the footer", sqlite: true, dbOut: "{oops", screen: modelFooterMatch, wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high"},
		{name: "db without rows falls to the footer", sqlite: true, dbOut: "", screen: modelFooterMismatch, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "sqlite failure falls to the footer", sqlite: true, dbCode: 1, screen: modelFooterMismatch, wantState: openCodeModelMismatch, wantEffective: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "sqlite absent and no footer", screen: "hello\n", wantState: openCodeModelUnreadable},
		{name: "sqlite fails and the read fails", sqlite: true, dbCode: 1, screenFail: true, wantState: openCodeModelUnreadable},
		{name: "provider display tail is unreadable", requested: "opencode/hy4-flash-free", sqlite: true, dbCode: 1, screen: "Build auto · Hy4 Flash Free OpenCode Go · high\n", wantState: openCodeModelUnreadable},
		{name: "provider-less display tail is unreadable", requested: "hy4-flash-free", sqlite: true, dbCode: 1, screen: "Build auto · Hy4 Flash Free OpenCode Go · high\n", wantState: openCodeModelUnreadable},
		{name: "ministral catalog display is unreadable", requested: "mistral/ministral-8b-latest", sqlite: true, dbCode: 1, screen: "Build auto · Ministral 3 8B (latest) · high\n", wantState: openCodeModelUnreadable},
		{name: "footer cut with no model segment", sqlite: true, dbCode: 1, screen: "Build auto · \n", wantState: openCodeModelUnreadable},
		{name: "footer match with a variant", sqlite: true, dbCode: 1, screen: "Build auto · Test Model Testprovider · xhigh\n", wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "xhigh"},
		{name: "footer match without a variant", sqlite: true, dbCode: 1, screen: "Build auto · Test Model Testprovider\n", wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider"},
		{name: "guttered footer reports its variant", sqlite: true, dbCode: 1, screen: "┃  Build auto · Test Model Testprovider · high\n", wantState: openCodeModelVerified, wantEffective: "Test Model Testprovider", wantVariant: "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, env, bin := modelEnvFixture(t, tc.sqlite, tc.dbOut, tc.dbCode)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &screenStubTransport{screens: []string{tc.screen}, fail: tc.screenFail}
			requested := tc.requested
			if requested == "" {
				requested = "testprovider/test-model"
			}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, requested, time.Now().Add(-time.Second), time.Now().Add(time.Minute))
			if check.state != tc.wantState || check.effective != tc.wantEffective || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v want state=%d effective=%q variant=%q", check, tc.wantState, tc.wantEffective, tc.wantVariant)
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

// TestOpenCodeEffectiveModelSourcesDBMatchFooter: a verified database match
// is authoritative for the model, and its one short footer read may only add
// the observed variant of a footer that agrees with it. A matching footer
// without a variant, or a footer of another model, adds nothing and never
// overrides the database.
func TestOpenCodeEffectiveModelSourcesDBMatchFooter(t *testing.T) {
	cases := []struct{ name, screen, wantVariant string }{
		{name: "agreeing footer reports its variant", screen: "┃  Build auto · Test Model Testprovider · high\n", wantVariant: "high"},
		{name: "agreeing footer without a variant", screen: "Build auto · Test Model Testprovider\n"},
		{name: "disagreeing footer never overrides the database", screen: modelFooterMismatch},
		{name: "unknown footer adds no variant", screen: "Build auto · Test Model Display Suffix · high\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, env, _ := modelEnvFixture(t, true, `{"id":"test-model","providerID":"testprovider"}`, 0)
			cwd := filepath.Join(root, "repo")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			rt := &screenStubTransport{screens: []string{tc.screen}}
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Minute))
			if check.state != openCodeModelVerified || check.effective != "testprovider/test-model" || check.variant != tc.wantVariant {
				t.Fatalf("check=%+v want the database model and variant %q", check, tc.wantVariant)
			}
			if rt.reads != 1 {
				t.Fatalf("the database match made %d footer reads, want the one optional read", rt.reads)
			}
			if got := rt.timeouts[0]; got <= 0 || got > openCodeModelFooterReadCap {
				t.Fatalf("optional footer read bound=%s, want it inside the %s cap", got, openCodeModelFooterReadCap)
			}
		})
	}

	// A footer received after the variant read's cap adds no variant: the
	// database model stays authoritative and the late reply is not evidence.
	t.Run("late footer adds no variant", func(t *testing.T) {
		root, env, _ := modelEnvFixture(t, true, `{"id":"test-model","providerID":"testprovider"}`, 0)
		cwd := filepath.Join(root, "repo")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		rt := &screenStubTransport{block: true, screens: []string{"Build auto · Test Model Testprovider · high\n"}}
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Minute))
		if check.state != openCodeModelVerified || check.effective != "testprovider/test-model" || check.variant != "" {
			t.Fatalf("check=%+v, want the database model with no variant from a late footer", check)
		}
		if rt.reads != 1 {
			t.Fatalf("the database match made %d footer reads, want the one optional read", rt.reads)
		}
	})
}

// countSqliteCalls is the number of sqlite3 runs the fixture's bin recorded.
func countSqliteCalls(t *testing.T, bin string) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "sqlite3.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return len(calls)
}

// TestOpenCodeStartModelRetry is the SOH-644 observation contract: the
// database is read once; a verified mismatch refuses without any footer read;
// unreadable database evidence reads the footer immediately and retries only
// while it yields no usable model, inside the shorter of the retry window and
// the startup budget; and no observation starts after expiry.
func TestOpenCodeStartModelRetry(t *testing.T) {
	// The production bounds are part of the contract, pinned before the
	// retry tests shrink them.
	if openCodeModelRetryInterval != 150*time.Millisecond || openCodeModelRetryWindow != 12*time.Second || openCodeModelFooterReadCap != 150*time.Millisecond || openCodeModelMismatchStable != 5*time.Second {
		t.Fatalf("observation bounds = %s/%s/%s/%s, want the 150ms/12s/150ms/5s contract", openCodeModelRetryInterval, openCodeModelRetryWindow, openCodeModelFooterReadCap, openCodeModelMismatchStable)
	}
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	openCodeModelRetryInterval, openCodeModelRetryWindow = 5*time.Millisecond, 40*time.Millisecond
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()

	fixtureDir := func(t *testing.T, sqlite bool, dbOut string, dbCode int) (string, platform.Env, string) {
		t.Helper()
		root, env, bin := modelEnvFixture(t, sqlite, dbOut, dbCode)
		cwd := filepath.Join(root, "repo")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		return cwd, env, bin
	}

	t.Run("late footer is retried", func(t *testing.T) {
		cwd, env, bin := fixtureDir(t, true, "", 1)
		rt := &screenStubTransport{screens: []string{"Build auto · \n", "Build auto · Test Model Testprovider · high\n"}}
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Second))
		if check.state != openCodeModelVerified || check.effective != "Test Model Testprovider" || check.variant != "high" {
			t.Fatalf("check=%+v, want the late footer's model and variant", check)
		}
		if rt.reads != 2 {
			t.Fatalf("footer reads=%d, want the drawing read and the retried one", rt.reads)
		}
		if got := countSqliteCalls(t, bin); got != 1 {
			t.Fatalf("sqlite3 calls=%d, want the database read exactly once", got)
		}
	})

	t.Run("immediate match without a variant", func(t *testing.T) {
		cwd, env, bin := fixtureDir(t, true, "", 1)
		rt := &screenStubTransport{screens: []string{"Build auto · Test Model Testprovider\n"}}
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Second))
		if check.state != openCodeModelVerified || check.variant != "" {
			t.Fatalf("check=%+v, want a verified model and no variant", check)
		}
		if rt.reads != 1 {
			t.Fatalf("footer reads=%d, want exactly one (a match is conclusive)", rt.reads)
		}
		if got := countSqliteCalls(t, bin); got != 1 {
			t.Fatalf("sqlite3 calls=%d, want the database read exactly once", got)
		}
	})

	t.Run("verified mismatch refuses without a footer read", func(t *testing.T) {
		cwd, env, bin := fixtureDir(t, true, `{"id":"other-model","providerID":"opencode-go"}`, 0)
		rt := &screenStubTransport{screens: []string{modelFooterMatch}}
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(time.Minute))
		if check.state != openCodeModelMismatch || check.effective != "opencode-go/other-model" {
			t.Fatalf("check=%+v, want the database mismatch", check)
		}
		if rt.reads != 0 {
			t.Fatalf("footer reads=%d after a verified database mismatch, want 0", rt.reads)
		}
		if got := countSqliteCalls(t, bin); got != 1 {
			t.Fatalf("sqlite3 calls=%d, want the database read exactly once", got)
		}
	})

	t.Run("budget expiry bounds every read", func(t *testing.T) {
		// Measure the footer reads without charging a fixture subprocess
		// startup to the 30 ms budget. TestOpenCodeSQLiteSubprocess covers
		// a SQLite child that consumes the remaining startup time.
		cwd, env, _ := fixtureDir(t, false, "", 0)
		rt := &screenStubTransport{screens: []string{"hello\n"}}
		deadline := time.Now().Add(30 * time.Millisecond)
		started := time.Now()
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), deadline)
		elapsed := time.Since(started)
		if check.state != openCodeModelUnreadable {
			t.Fatalf("check=%+v, want unreadable on expiry", check)
		}
		if rt.reads == 0 {
			t.Fatal("the footer was never read")
		}
		if elapsed > time.Second {
			t.Fatalf("the observation outlived its deadline by %s", elapsed)
		}
		for i, at := range rt.ats {
			if !at.Before(deadline) {
				t.Fatalf("read %d started at %s, after the deadline %s", i, at, deadline)
			}
			if timeout := rt.timeouts[i]; timeout <= 0 || timeout > deadline.Sub(at)+time.Millisecond {
				t.Fatalf("read %d bound=%s, want it inside the budget left %s", i, timeout, deadline.Sub(at))
			}
		}
	})

	// F1.1: with a startup allowance longer than the retry window, a read
	// that cannot answer blocks only until the retry window ends, and its
	// stale answer is not evidence.
	t.Run("blocking read stops at the retry window", func(t *testing.T) {
		cwd, env, _ := fixtureDir(t, false, "", 0)
		rt := &screenStubTransport{block: true, screens: []string{modelFooterMatch}}
		started := time.Now()
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), started.Add(2*time.Second))
		elapsed := time.Since(started)
		if check.state != openCodeModelUnreadable {
			t.Fatalf("check=%+v, want unreadable: a reply received at/after the read deadline is not evidence", check)
		}
		if rt.reads != 1 {
			t.Fatalf("footer reads=%d, want exactly the one immediate read", rt.reads)
		}
		if bound := rt.deadlines[0].Sub(rt.ats[0]); bound <= 0 || bound > openCodeModelRetryWindow {
			t.Fatalf("read bound=%s, want it inside the %s retry window, not the startup deadline", bound, openCodeModelRetryWindow)
		}
		if timeout := rt.timeouts[0]; timeout <= 0 || timeout > openCodeModelRetryWindow {
			t.Fatalf("call timeout=%s, want it inside the %s retry window", timeout, openCodeModelRetryWindow)
		}
		if elapsed >= time.Second {
			t.Fatalf("the observation took %s, want it cancelled at the retry window", elapsed)
		}
	})

	// F1.2: when the startup deadline is earlier than the retry window, it
	// is the bound of the read (and of its context and call timeout).
	t.Run("startup deadline earlier than the retry window bounds the read", func(t *testing.T) {
		cwd, env, _ := fixtureDir(t, false, "", 0)
		rt := &screenStubTransport{block: true, screens: []string{"hello\n"}}
		started := time.Now()
		deadline := started.Add(15 * time.Millisecond)
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), deadline)
		if check.state != openCodeModelUnreadable {
			t.Fatalf("check=%+v, want unreadable", check)
		}
		if rt.reads != 1 {
			t.Fatalf("footer reads=%d, want exactly the one immediate read", rt.reads)
		}
		if bound := rt.deadlines[0].Sub(rt.ats[0]); bound <= 0 || bound > deadline.Sub(rt.ats[0])+time.Millisecond {
			t.Fatalf("read bound=%s, want it inside the earlier startup deadline %s", bound, deadline.Sub(rt.ats[0]))
		}
		if timeout := rt.timeouts[0]; timeout <= 0 || timeout > deadline.Sub(rt.ats[0])+time.Millisecond {
			t.Fatalf("call timeout=%s, want it inside the earlier startup deadline", timeout)
		}
	})

	// F1.3: an unreadable read that leaves no room for the next cadence
	// sample ends the observation instead of sleeping to the boundary and
	// starting one more read.
	t.Run("no read after the pause reaches the window boundary", func(t *testing.T) {
		cwd, env, _ := fixtureDir(t, false, "", 0)
		rt := &screenStubTransport{screens: []string{"hello\n"}, delay: openCodeModelRetryWindow - openCodeModelRetryInterval}
		started := time.Now()
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), started.Add(2*time.Second))
		if check.state != openCodeModelUnreadable {
			t.Fatalf("check=%+v, want unreadable", check)
		}
		if rt.reads != 1 {
			t.Fatalf("footer reads=%d at=%v, want 1: no valid observation can follow the final pause", rt.reads, rt.ats)
		}
	})

	// F1.4: a backend that answers after its read deadline with a parseable
	// screen still supplies neither a match nor a mismatch.
	for _, tc := range []struct{ name, screen string }{
		{name: "late matching reply after cancellation is not evidence", screen: modelFooterMatch},
		{name: "late mismatching reply after cancellation is not evidence", screen: modelFooterMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, env, _ := fixtureDir(t, false, "", 0)
			rt := &screenStubTransport{block: true, screens: []string{tc.screen}}
			started := time.Now()
			check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", started.Add(-time.Second), started.Add(2*time.Second))
			if check.state != openCodeModelUnreadable {
				t.Fatalf("check=%+v, want unreadable: a reply received at/after the read deadline is not evidence", check)
			}
			if rt.reads != 1 {
				t.Fatalf("footer reads=%d, want exactly the one immediate read", rt.reads)
			}
		})
	}

	t.Run("expired deadline starts no observation", func(t *testing.T) {
		cwd, env, bin := fixtureDir(t, true, `{"id":"test-model","providerID":"testprovider"}`, 0)
		rt := &screenStubTransport{screens: []string{modelFooterMatch}}
		check := verifyOpenCodeStartModel(rt, env, "t7", cwd, "testprovider/test-model", time.Now().Add(-time.Second), time.Now().Add(-time.Millisecond))
		if check.state != openCodeModelUnreadable {
			t.Fatalf("check=%+v, want unreadable when the budget is already spent", check)
		}
		if rt.reads != 0 {
			t.Fatalf("footer reads=%d after expiry, want 0", rt.reads)
		}
		if got := countSqliteCalls(t, bin); got != 0 {
			t.Fatalf("sqlite3 calls=%d after expiry, want 0", got)
		}
	})

	t.Run("observation timeout keeps the five-second cap and the budget", func(t *testing.T) {
		cases := []struct {
			name      string
			capMS     int
			remaining time.Duration
			want      int
		}{
			{name: "long budget keeps the cap", capMS: openCodeModelQueryTimeoutMS, remaining: 30 * time.Second, want: 5000},
			{name: "short budget shortens it", capMS: openCodeModelQueryTimeoutMS, remaining: 250 * time.Millisecond, want: 250},
			{name: "sub-millisecond budget still gets one", capMS: openCodeModelQueryTimeoutMS, remaining: 500 * time.Microsecond, want: 1},
			{name: "spent budget starts nothing", capMS: openCodeModelQueryTimeoutMS, remaining: 0, want: 0},
			{name: "negative budget starts nothing", capMS: openCodeModelQueryTimeoutMS, remaining: -time.Second, want: 0},
		}
		for _, tc := range cases {
			if got := openCodeObservationTimeoutMS(tc.capMS, tc.remaining); got != tc.want {
				t.Fatalf("%s: got %d want %d", tc.name, got, tc.want)
			}
		}
	})

	t.Run("startup deadline parses the caller timeout with the 60s fallback", func(t *testing.T) {
		launched := time.UnixMilli(1700000000123)
		cases := []struct {
			raw  string
			want time.Duration
		}{
			{raw: "30s", want: 30 * time.Second},
			{raw: "250ms", want: 250 * time.Millisecond},
			{raw: "", want: 60 * time.Second},
			{raw: "garbage", want: 60 * time.Second},
			{raw: "0", want: 60 * time.Second},
		}
		for _, tc := range cases {
			if got := openCodeStartDeadline(launched, tc.raw).Sub(launched); got != tc.want {
				t.Fatalf("timeout %q: got %s want %s", tc.raw, got, tc.want)
			}
		}
	})
}

func TestOpenCodeFooterModel(t *testing.T) {
	cases := []struct {
		name, screen string
		wantModel    string
		wantVariant  string
	}{
		{name: "card footer", screen: "status\nBuild auto · DeepSeek V4.1 Flash 1017 OpenCode Go · high\n", wantModel: "DeepSeek V4.1 Flash 1017 OpenCode Go", wantVariant: "high"},
		{name: "no variant", screen: "Build auto · DeepSeek V4.1 Flash 1017 OpenCode Go\n", wantModel: "DeepSeek V4.1 Flash 1017 OpenCode Go"},
		{name: "last line wins", screen: "Build auto · Old Model · low\nBuild auto · New Model · high\n", wantModel: "New Model", wantVariant: "high"},
		{name: "newest footer without variant wins", screen: "Build auto · Old Model · low\nBuild auto · New Model\n", wantModel: "New Model"},
		{name: "crlf", screen: "Build auto · New Model · high\r\n", wantModel: "New Model", wantVariant: "high"},
		{name: "core gutter", screen: "                                                                 ┃  Build auto · SubQ Savant 1.4 Free OpenCode Go\n", wantModel: "SubQ Savant 1.4 Free OpenCode Go"},
		{name: "core gutter with variant", screen: "┃  Build auto · GPT-6.1 Terra OpenAI · high\n", wantModel: "GPT-6.1 Terra OpenAI", wantVariant: "high"},
		{name: "core gutter crlf", screen: "┃  Build auto · GPT-6.1 Terra OpenAI · high\r\n", wantModel: "GPT-6.1 Terra OpenAI", wantVariant: "high"},
		{name: "no footer", screen: "hello\n"},
		{name: "mid-line build auto is not a footer", screen: "prefix Build auto · New Model · high\n"},
		{name: "mid-line after a gutter is not a footer", screen: "┃ prefix Build auto · New Model · high\n"},
		{name: "empty model segment", screen: "Build auto ·  · high\n"},
		{name: "partial redraw after a complete footer is unreadable", screen: "Build auto · Old Model · high\nBuild auto · · high\n"},
		{name: "partial redraw with a leading separator dot", screen: "Build auto · · high\n"},
		{name: "provider selection placeholder is unreadable", screen: "Build auto · No provider selected Connect a provider\n"},
		{name: "bare provider selection placeholder is unreadable", screen: "No provider selected Connect a provider\n"},
		{name: "placeholder after a valid footer is unreadable", screen: "Build auto · Test Model Testprovider · high\nNo provider selected Connect a provider\n"},
		{name: "trailing separator stays in the model segment", screen: "Build auto · New Model · \n", wantModel: "New Model ·"},
		{name: "variant redraw in progress is not a variant", screen: "Build auto · New Model · ·\n", wantModel: "New Model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model, variant := opencodeFooter(tc.screen)
			if model != tc.wantModel || variant != tc.wantVariant {
				t.Fatalf("got model=%q variant=%q want model=%q variant=%q", model, variant, tc.wantModel, tc.wantVariant)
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
// sets model_verified:false. SOH-644: a matching footer's variant is reported
// as effective_variant, apart from the requested effort, and is absent when
// the footer shows none or the database answered.
func TestHcOpencodeEffectiveModel(t *testing.T) {
	const model = "testprovider/test-model"
	cases := []struct {
		name        string
		kind        string
		sqlite      bool
		dbOut       string
		dbCode      int
		footer      string
		effort      string
		gateControl bool // a kind that must never run the check
		wantFail    bool
		wantOut     string // ready-JSON substring
		wantErr     string // refusal/warning substring
		wantVariant string // expected effective_variant, empty means absent
	}{
		{name: "db match", sqlite: true, dbOut: `{"id":"test-model","providerID":"testprovider"}`, wantOut: `"effective_model": "testprovider/test-model"`},
		{name: "db match reports the agreeing footer variant", sqlite: true, dbOut: `{"id":"test-model","providerID":"testprovider"}`, footer: "┃  Build auto · Test Model Testprovider · high\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"effective_model": "testprovider/test-model"`, wantVariant: "high"},
		{name: "db mismatch refused", sqlite: true, dbOut: `{"id":"deepseek-v4.1-flash","providerID":"opencode-go"}`, wantFail: true, wantErr: "opened model 'opencode-go/deepseek-v4.1-flash' where 'testprovider/test-model' was asked"},
		{name: "footer match after unreadable db", sqlite: true, dbCode: 1, footer: modelFooterMatch, wantOut: `"effective_model": "Test Model Testprovider"`, wantVariant: "high"},
		{name: "gutter footer reports its variant", sqlite: true, dbCode: 1, footer: "┃  Build auto · Test Model Testprovider · xhigh\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"effective_model": "Test Model Testprovider"`, wantVariant: "xhigh"},
		{name: "footer without a variant reports none", sqlite: true, dbCode: 1, footer: "Build auto · Test Model Testprovider\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"effective_model": "Test Model Testprovider"`},
		{name: "requested effort is not the observed variant", sqlite: true, dbCode: 1, footer: "Build auto · Test Model Testprovider · high\n/repo  3.2K (1%)  ctrl+p commands\n", effort: "low", wantOut: `"effective_model": "Test Model Testprovider"`, wantVariant: "high"},
		{name: "footer mismatch refused", sqlite: false, footer: modelFooterMismatch, wantFail: true, wantErr: "opened model 'DeepSeek V4.1 Flash 1017 OpenCode Go' where 'testprovider/test-model' was asked"},
		{name: "both unreadable", sqlite: true, dbCode: 1, footer: "hello\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"model_verified": false`, wantErr: `no "Build auto · <model>" footer on its screen`},
		{name: "unknown footer warning names the observed footer", sqlite: true, dbCode: 1, footer: "Build auto · Test Model Display Suffix\n/repo  3.2K (1%)  ctrl+p commands\n", wantOut: `"model_verified": false`, wantErr: "Test Model Display Suffix"},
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
			if tc.effort != "" {
				argv = append(argv, "--effort", tc.effort)
			}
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
				if spawnJSONHasField(t, out.String(), `"model_verified"`) || spawnJSONHasField(t, out.String(), `"effective_model"`) || spawnJSONHasField(t, out.String(), `"effective_variant"`) {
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
			if tc.wantVariant == "" {
				if spawnJSONHasField(t, out.String(), `"effective_variant"`) {
					t.Fatalf("unexpected effective_variant: %s", out)
				}
			} else if !spawnJSONHasField(t, out.String(), `"effective_variant": "`+tc.wantVariant+`"`) {
				t.Fatalf("out=%s want effective_variant %s", out, tc.wantVariant)
			}
			if tc.effort != "" && !spawnJSONHasField(t, out.String(), `"effort": "`+tc.effort+`"`) {
				t.Fatalf("out=%s want the requested effort %s kept", out, tc.effort)
			}
		})
	}
}

// TestHcOpencodeEffectiveModelDelayedFooter: on Core the model check runs
// inside the just-opened worker's startup budget and retries while the footer
// is still being drawn. The first footer read carries no usable model; the
// next one names the requested model and its variant, which is reported.
func TestHcOpencodeEffectiveModelDelayedFooter(t *testing.T) {
	const model = "testprovider/test-model"
	argv := []string{"writer", "--model", model, "--approvals", "full"}
	cwd, bin, _, env, ctx := hcSpawnFixture(t, "writer", "opencode")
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
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 2, Stdout: payload("Build auto · \n")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Call: 3, Stdout: payload("Build auto · Test Model Testprovider · high\n")},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "sqlite3", []fakecli.Rule{{Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file"}}); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithConn(t, bin, argv, ctx, env, cwd, seededPrimaryConn(t, rpcHelloSuccess+"\n"+rpcRunSuccess+"\n"))
	if exit != nil {
		t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr)
	}
	for _, field := range []string{`"status": "ready"`, `"effective_model": "Test Model Testprovider"`, `"effective_variant": "high"`, `"model_verified": true`} {
		if !spawnJSONHasField(t, out.String(), field) {
			t.Fatalf("out lacks %s: %s", field, out)
		}
	}
	reads := 0
	for _, c := range calls {
		if len(c.Argv) > 0 && c.Argv[0] == "read" {
			reads++
		}
	}
	if reads != 3 {
		t.Fatalf("read calls=%d, want the readiness read and the two footer reads", reads)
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
// proved by the production result instead (see skipCallLog).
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
		// reads is the number of catalog reads; zero means one.
		reads int
		// A deadline can interrupt the fake before it writes its call log.
		// The successful private case independently proves argv and cwd.
		skipCallLog bool
	}{
		{name: "listed", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/glm-5.3\ntestprovider/test-model\n"}, requested: "testprovider/test-model", wantState: openCodeModelListed},
		{name: "absent lists the provider models in order", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/deepseek-v4.1-flash\ntestprovider/one\nopencode-go/glm-5.3\ntestprovider/two\n"}, requested: "opencode-go/hy4-flash-free", wantState: openCodeModelNotListed, wantModels: "opencode-go/deepseek-v4.1-flash|opencode-go/glm-5.3"},
		{name: "same id under another provider is absent", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "otherprovider/test-model\n"}, requested: "testprovider/test-model", wantState: openCodeModelListUnknown, wantReason: "none of provider 'testprovider', twice", reads: 2},
		{name: "provider with no listed models", install: true, rule: fakecli.Rule{Argv: []string{"models"}, Stdout: "otherprovider/x\n"}, requested: "testprovider/m", wantState: openCodeModelListUnknown, wantReason: "none of provider 'testprovider', twice", reads: 2},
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
			if len(calls) != max(tc.reads, 1) || strings.Join(calls[0].Argv, " ") != wantArgv {
				t.Fatalf("opencode calls=%v, want %d argv-only %q calls", calls, max(tc.reads, 1), wantArgv)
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
		{name: "absent model refused before the start", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/one\ntestprovider/two\nopencode-go/deepseek-v4.1-flash\n"}, wantFail: true, wantErr: "spawn: opencode does not list the model 'testprovider/test-model' asked for worker 'writer'; models listed for provider 'testprovider': testprovider/one, testprovider/two; opencode opens another model silently for a name it does not know, so nothing was opened ('opencode models' exit code 0)"},
		{name: "listed model continues to the effective-model check", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "opencode-go/deepseek-v4.1-flash\n" + model + "\n"}},
		{name: "standalone-only model passes", shared: &fakecli.Rule{Argv: []string{"models"}, Stdout: "opencode-go/deepseek-v4.1-flash\n"}, standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "opencode-go/deepseek-v4.1-flash\n" + model + "\n"}},
		{name: "shared-only model still refuses", shared: &fakecli.Rule{Argv: []string{"models"}, Stdout: "testprovider/one\n" + model + "\n"}, standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: "testprovider/one\n"}, wantFail: true, wantErr: "spawn: opencode does not list the model 'testprovider/test-model' asked for worker 'writer'; models listed for provider 'testprovider': testprovider/one; opencode opens another model silently for a name it does not know, so nothing was opened"},
		{name: "failing list warns once and continues", wantWarn: warnPrefix + " ('opencode models' exited with status 127; stderr: fakecli: no rule for "},
		{name: "empty list warns once and continues", standalone: &fakecli.Rule{Argv: []string{"models", "--standalone"}, Stdout: ""}, wantWarn: warnPrefix + " ('opencode models' printed no models; exit code 0)"},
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
			readRule := opencodeInputReadyRead()
			if kind == "pi" {
				getRecord = hcReadyWorker
				// SOH-779: the fresh hc pi proves readiness through the pi
				// footer on its own screen; the pi control answers the start
				// read with it instead of the opencode input bar.
				readRule = fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")}
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: getRecord},
				fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
				fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"address":"t7"}`},
				readRule,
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
				if spawnJSONHasField(t, out.String(), `"model_verified"`) || spawnJSONHasField(t, out.String(), `"effective_model"`) || spawnJSONHasField(t, out.String(), `"effective_variant"`) {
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
	if !strings.Contains(out.String(), `"effective_variant":"high"`) {
		t.Fatalf("stdout lacks the footer's observed variant: %s", out)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "sqlite3.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("sqlite3 calls = %d, want 1 (the check ran more than once)", len(calls))
	}
}

// TestLegacyOpencodeEffectiveVariantRetries: the legacy (herdr TUI) model
// check retries its bounded footer reads while the worker is still drawing
// the footer. The first visible read carries no usable model; the second
// names the requested model and its variant.
func TestLegacyOpencodeEffectiveVariantRetries(t *testing.T) {
	const model = "testprovider/test-model"
	f := newSpawnFixture(t, freshSpawnRules(
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, Stdout: "Build auto · \n"},
		fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 2, Stdout: "┃  Build auto · Test Model Testprovider · high\n"},
	))
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+model+"\napprovals: full\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file",
	}}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker"})
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, field := range []string{
		`"status": "ready"`,
		`"effective_model": "Test Model Testprovider"`,
		`"effective_variant": "high"`,
		`"model_verified": true`,
	} {
		if !spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout lacks %s: %s", field, stdout)
		}
	}
}

// TestLegacyOpencodeEffectiveVariantUnreadable: unreadable evidence (no
// database row and no footer inside the bounded window) only warns. The
// worker stays ready and rostered, never refused or closed.
func TestLegacyOpencodeEffectiveVariantUnreadable(t *testing.T) {
	const model = "testprovider/test-model"
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	openCodeModelRetryInterval, openCodeModelRetryWindow = 5*time.Millisecond, 20*time.Millisecond
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()
	f := newSpawnFixture(t, freshSpawnRules())
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+model+"\napprovals: full\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file",
	}}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, field := range []string{`"status": "ready"`, `"model_verified": false`} {
		if !spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout lacks %s: %s", field, stdout)
		}
	}
	for _, want := range []string{"could not read the effective model", `no "Build auto · <model>" footer on its screen`} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks %q: %s", want, stderr)
		}
	}
	for _, c := range calls {
		if len(c.Argv) > 1 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			t.Fatalf("the unreadable check closed the worker: %v", c.Argv)
		}
	}
	roster, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roster), "worker") {
		t.Fatalf("the unreadable check left no roster row: %s", roster)
	}
}

// TestOpenCodeLegacyUnknownFooterWarning proves the legacy call site keeps
// the observed Unknown footer in its warning while leaving the worker ready.
func TestOpenCodeLegacyUnknownFooterWarning(t *testing.T) {
	const model = "testprovider/test-model"
	savedInterval, savedWindow := openCodeModelRetryInterval, openCodeModelRetryWindow
	// The window must outlast one fake-CLI screen read under a loaded host
	// (nice, -cpu=1): an Unknown footer keeps the loop until the window ends,
	// so the run costs the window, and 500ms lost the read under -count=20.
	openCodeModelRetryInterval, openCodeModelRetryWindow = 5*time.Millisecond, 3*time.Second
	defer func() { openCodeModelRetryInterval, openCodeModelRetryWindow = savedInterval, savedWindow }()
	f := newSpawnFixture(t, freshSpawnRules(
		fakecli.Rule{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: "Build auto · Test Model Display Suffix\n"},
	))
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+model+"\napprovals: full\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file",
	}}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, field := range []string{`"status": "ready"`, `"model_verified": false`} {
		if !spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout lacks %s: %s", field, stdout)
		}
	}
	for _, want := range []string{"Test Model Display Suffix", "could not be matched to the requested model"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks %q: %s", want, stderr)
		}
	}
	for _, c := range calls {
		if len(c.Argv) > 1 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			t.Fatalf("the unreadable check closed the worker: %v", c.Argv)
		}
	}
}

// TestLegacyOpencodeEffectiveVariant is the legacy (herdr TUI) consumer proof
// of SOH-644: the footer of the worker's own screen reports its variant in the
// ready JSON, next to the requested effort. The database is unreadable, so the
// footer decides; the requested effort is low while the footer shows high,
// which proves effective_variant is observed and never the requested value.
func TestLegacyOpencodeEffectiveVariant(t *testing.T) {
	const model = "testprovider/test-model"
	footer := "┃  Build auto · Test Model Testprovider · high\n"
	f := newSpawnFixture(t, freshSpawnRules(
		fakecli.Rule{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: footer},
	))
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+model+"\napprovals: full\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly"}, ArgvPrefix: true, Code: 1, Stderr: "Error: unable to open database file",
	}}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--effort", "low"})
	if code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, field := range []string{
		`"status": "ready"`,
		`"effort": "low"`,
		`"effective_model": "Test Model Testprovider"`,
		`"effective_variant": "high"`,
		`"model_verified": true`,
	} {
		if !spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout lacks %s: %s", field, stdout)
		}
	}
}
