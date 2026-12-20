package spawn

// SOH-883: the caller's post-check bound on the native hc spawn path at the
// SQLite boundary. SOH-869 (PR #916) bounded the legacy path in
// opencode_sqlite_subprocess_test.go: the caller's first action after the
// effective-model check must be created under sqliteReturnSlack after the
// startup deadline, measured on that action's OS creation instant (the fork
// stamp, free of the re-executed fake child's exec noise). The hc path runs
// the same check — the verifyOpenCodeStartModel call of internal/spawn/
// spawn.go under openCodeStartDeadline — but had no such test, so a delay
// after the check there would pass. This is that missing test: a fixture
// sqlite3 child holds a matching-looking row past the deadline, the check
// ends unreadable at the deadline, and the worker-exit join's fresh Core
// read — the first transport call after the check — is created within the
// same bound.
//
// The fixture mirrors newOpenCodeJoinFixture (spawn_opencode_receipt_test.go)
// with one change: the database child exists and holds, so the database is
// unreadable exactly as in the legacy expiry fixture, and the join is given
// a matching receipt at its first read so the spawn completes. The anchor is
// the legacy one: the fakecli side's OS creation instant (ReadCallProcStarts).
// On Linux the creation instant comes from btime in whole seconds; the test
// keeps the legacy handling and does not tighten it. There is no lower bound
// here: the SOH-869 card saw the legacy overrun<0 assertion fail once in two
// runs under ambient load, so the observed overruns are logged, not asserted.
//
// The early half of the deadline proof is not on this recorded measurement
// either (review F1 of PR #927): an upper bound alone also accepts a check
// that returns unreadable before the deadline ever arrives. That half is
// proved in process by the expiry-return-at-deadline subtest below, on the
// legacy anchor — the check's own return instant clocked by the test, at
// full resolution, free of any fake child's exec time.

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// sqliteHcJoinBudgetFloor shrinks the worker-exit join's receipt floor below
// the production 45 s for the test only: the model check spends the whole
// startup allowance, so the join's remaining budget is floored, and at the
// production floor a fixture refusal would take 45 s to surface.
const sqliteHcJoinBudgetFloor = 250 * time.Millisecond

// sqliteHcSubprocessFixture is one managed hc OpenCode spawn whose database
// child holds a matching-looking row past the startup deadline. It is the
// newOpenCodeJoinFixture shape with the fixture role's model requested on the
// command line, the isolated XDG data root and the holding sqlite3 child the
// legacy SQLite fixture installs.
type sqliteHcSubprocessFixture struct {
	cwd     string
	bin     string
	state   string
	session string
	env     platform.Env
	ctx     *core.Config
	conn    *fakeSpawnRPCConn
	dbPath  string
	// runAt is when terminal.run reached the RPC connection: the launch
	// instant the SQL time floor is truncated from, one step downstream of
	// the spawn's own startAt.
	runAt time.Time
	// root is the private receipt root the wrapper argv carries.
	root string
}

// newSQLiteHcSubprocessFixture builds the fixture: the hc spawn environment,
// the session's roster and worker record rules, the holding sqlite3 child and
// the RPC connection that stamps runAt and carries the receipt root.
func newSQLiteHcSubprocessFixture(t *testing.T, holdMS int, row string) *sqliteHcSubprocessFixture {
	t.Helper()
	f := &sqliteHcSubprocessFixture{}
	f.cwd, f.bin, f.state, f.env, f.ctx = hcSpawnFixture(t, "worker", "opencode")
	f.session = filepath.Join(f.state, "sX")
	// The host's XDG data directory must not take precedence over the
	// fixture's root (the legacy SQLite fixture's rule): the database the
	// check opens is the fixture's.
	dataHome := filepath.Join(f.env["HOME"], ".local", "share")
	f.env["XDG_DATA_HOME"] = dataHome
	f.dbPath = filepath.Join(dataHome, "opencode", "opencode.db")
	payload := func(text string) string {
		b, err := json.Marshal(map[string]any{"text": text, "complete": true})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeWorkerRecord("idle")},
		// The readiness read answers the interactive bar; every later read is
		// the model check's footer, which never becomes usable.
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0"}, ArgvPrefix: true, Call: 1, Stdout: payload("/repo  3.2K (1%)  ctrl+p commands\n")},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0"}, ArgvPrefix: true, Stdout: payload("hello\n")},
	)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	// The holding database child: it accepts only -readonly on the private
	// database path and would answer with its row only long after the
	// startup deadline.
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly", f.dbPath}, ArgvPrefix: true,
		Delay: holdMS, Stdout: row + "\n",
	}}); err != nil {
		t.Fatal(err)
	}
	f.conn = newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	f.conn.beforeRead = func(frame []byte) {
		if !strings.Contains(string(frame), "terminal.run") {
			return
		}
		if f.runAt.IsZero() {
			f.runAt = time.Now()
		}
		if root := receiptRootOf(frame); root != "" {
			f.root = root
			cleanupWorkerExitRoot(t, root)
		}
	}
	return f
}

// sqliteHcSubprocessMeasurement is what one fixture spawn recorded about the
// SQLite child and the check's end, all read from the fake logs.
type sqliteHcSubprocessMeasurement struct {
	floor      time.Time // the launch-time floor embedded in the SQL query
	deadline   time.Time // floor + the caller startup budget
	sqliteAt   time.Time // the sqlite3 child's own start
	sqliteArgv []string
	// checkEnded is the start of the first non-screen-read hc call after the
	// SQLite child: the worker-exit join's fresh Core read, which runs only
	// once the model check has returned. checkEndedOS is the same call's OS
	// creation instant — the fork stamp the parent set — so it anchors the
	// caller's post-check bound without the fake child's exec time (SOH-869).
	checkEnded      time.Time
	checkEndedOS    time.Time
	overrun         time.Duration // checkEnded past the deadline
	overrunOS       time.Duration // checkEndedOS past the deadline
	returned        time.Time     // when the spawn returned
	held            time.Duration // returned - sqliteAt
	readsAfterQuery []time.Time   // the check's footer reads after the database query
}

// runSQLiteHcSubprocess runs one fixture spawn and records the measurement.
// The join's receipt is published at its first fresh Core read (the
// receipt fixture's in-anchor), so the spawn completes once the check has
// ended unreadable. The SQL floor is checked against the recorded query the
// same way the legacy runSQLiteSubprocess checks it: the deadline is derived
// from the query the check really sent, not from a wall-clock guess.
func runSQLiteHcSubprocess(t *testing.T, f *sqliteHcSubprocessFixture) (exit *platform.ExitError, calls []fakecli.Call, stdout, stderr string, m sqliteHcSubprocessMeasurement) {
	t.Helper()
	oldFloor := openCodeReceiptFloor
	openCodeReceiptFloor = sqliteHcJoinBudgetFloor
	t.Cleanup(func() { openCodeReceiptFloor = oldFloor })
	argv := []string{"worker", "--model", sqliteSubprocessModel, "--timeout", strconv.FormatInt(int64(sqliteSubprocessBudget/time.Millisecond), 10) + "ms"}
	sawRead, published := false, false
	onLaunch := func(call launchCall) {
		if len(call.argv) == 0 {
			return
		}
		if call.argv[0] == "read" {
			sawRead = true
			return
		}
		if published || !sawRead || call.argv[0] != "get" || len(call.argv) < 2 || call.argv[1] != "t7" {
			return
		}
		published = true
		publishOpenCodeReceipt(t, f.root)
	}
	exit, out, errOut, calls, _ := spawnHcObserving(t, f.bin, argv, f.ctx, f.env, f.cwd, f.conn, onLaunch)
	m.returned = time.Now()
	stdout, stderr = out.String(), errOut.String()

	// The recorded side of the spawn: every fake hc call with its own start
	// and its OS creation instant, and the database child's start. The call
	// log and the starts file are written under one lock, so a missing start
	// is a fixture error, not a silent gap (the legacy rule).
	hcLog := filepath.Join(f.bin, "hc.calls.jsonl")
	records, err := fakecli.ReadCalls(hcLog)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := fakecli.ReadCallStarts(hcLog)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != len(records) {
		t.Fatalf("hc recorded %d calls but %d starts", len(records), len(starts))
	}
	creation, err := fakecli.ReadCallProcStarts(hcLog)
	if err != nil {
		t.Fatal(err)
	}
	if len(creation) != len(records) {
		t.Fatalf("hc recorded %d calls but %d creation instants", len(records), len(creation))
	}
	sqliteCalls, err := fakecli.ReadCalls(filepath.Join(f.bin, "sqlite3.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sqliteStarts, err := fakecli.ReadCallStarts(filepath.Join(f.bin, "sqlite3.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sqliteCalls) != 1 || len(sqliteStarts) != 1 {
		t.Fatalf("sqlite3 calls=%v starts=%v, want the one database query", sqliteCalls, sqliteStarts)
	}
	m.sqliteArgv = sqliteCalls[0].Argv
	m.sqliteAt = sqliteStarts[0]
	if len(m.sqliteArgv) != 3 || m.sqliteArgv[0] != "-readonly" || m.sqliteArgv[1] != f.dbPath {
		t.Fatalf("sqlite3 argv=%q, want -readonly on the private database %s", m.sqliteArgv, f.dbPath)
	}
	match := sqliteFloorPattern.FindStringSubmatch(m.sqliteArgv[2])
	if match == nil {
		t.Fatalf("the session query carries no launch-time floor: %q", m.sqliteArgv[2])
	}
	floorMS, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	m.floor = time.UnixMilli(floorMS)
	m.deadline = m.floor.Add(sqliteSubprocessBudget)
	if want := opencodeSessionModelSQL(f.cwd, m.floor); m.sqliteArgv[2] != want {
		t.Fatalf("session query=%q want %q", m.sqliteArgv[2], want)
	}
	if f.runAt.IsZero() {
		t.Fatal("terminal.run never reached the RPC connection: the fixture has no launch anchor")
	}
	// The floor is the launch instant truncated to a millisecond, and the
	// query runs downstream of terminal.run: it cannot be after the RPC
	// launch (no upper skew bound is asserted: on a loaded host that gap is
	// scheduling, and the bound under test lives on the other side).
	if m.floor.After(f.runAt) {
		t.Fatalf("the SQL time floor %s is after terminal.run %s", m.floor.Format(time.RFC3339Nano), f.runAt.Format(time.RFC3339Nano))
	}
	if !m.sqliteAt.Before(m.deadline) {
		t.Fatalf("the SQLite child started at %s, after the startup deadline %s", m.sqliteAt.Format(time.RFC3339Nano), m.deadline.Format(time.RFC3339Nano))
	}
	// Classify the hc calls: the screen reads are the check's own footer
	// retries, the first non-read call after the database child is the
	// caller's next action.
	for i, c := range records {
		if len(c.Argv) >= 1 && c.Argv[0] == "read" {
			if starts[i].After(m.sqliteAt) {
				m.readsAfterQuery = append(m.readsAfterQuery, starts[i])
			}
			continue
		}
		if m.checkEnded.IsZero() && starts[i].After(m.sqliteAt) {
			m.checkEnded = starts[i]
			m.checkEndedOS = creation[i]
		}
	}
	if m.checkEnded.IsZero() {
		t.Fatalf("no hc call followed the model check, so its end is unknown: %v", records)
	}
	if m.checkEndedOS.IsZero() {
		t.Fatalf("the first hc call after the model check recorded no creation instant, so the post-check bound has no anchor: %v", records)
	}
	// A screen read after the check ended would be work the check no longer
	// owns: the footer retries belong to the check, which returned before
	// the join.
	for _, at := range m.readsAfterQuery {
		if at.After(m.checkEnded) {
			t.Fatalf("a screen read started at %s, after the model check ended at %s", at.Format(time.RFC3339Nano), m.checkEnded.Format(time.RFC3339Nano))
		}
	}
	m.held = m.returned.Sub(m.sqliteAt)
	m.overrun = m.checkEnded.Sub(m.deadline)
	m.overrunOS = m.checkEndedOS.Sub(m.deadline)
	t.Logf("run_at=%s sqlite_start=%s sql_floor=%s deadline=%s check_ended=%s check_ended_os=%s overrun=%s overrun_os=%s returned=%s held=%s reads_after_query=%d sqlite_argv=%q",
		f.runAt.Format(time.RFC3339Nano), m.sqliteAt.Format(time.RFC3339Nano), m.floor.Format(time.RFC3339Nano),
		m.deadline.Format(time.RFC3339Nano), m.checkEnded.Format(time.RFC3339Nano), m.checkEndedOS.Format(time.RFC3339Nano),
		m.overrun, m.overrunOS, m.returned.Format(time.RFC3339Nano), m.held, len(m.readsAfterQuery), m.sqliteArgv)
	if m.held >= time.Duration(sqliteChildHoldMS)*time.Millisecond {
		t.Fatalf("the SQLite child held the spawn %s, consuming the fixture's %dms fail-safe", m.held, sqliteChildHoldMS)
	}
	return exit, calls, stdout, stderr, m
}

// TestOpenCodeSQLiteHcSubprocess is the SOH-869 post-check bound on the
// native hc spawn path: the database child holds a matching row past the
// 2400 ms startup budget, the check ends unreadable at the original absolute
// deadline, the spawn completes (exit zero, the unverified warning,
// model_verified false, no effective model or variant, the worker registered
// and never closed), and the caller's first post-check transport call — the
// worker-exit join's fresh Core read — is created under sqliteReturnSlack
// after the deadline, measured on that call's OS creation instant.
//
// expiry-return-at-deadline (review F1 of PR #927): the SOH-869 in-process
// anchor on the hc fixture — the check's own return instant, clocked by the
// test, never precedes the startup deadline and never lands sqliteReturnSlack
// after it, so a check that returns unreadable early (a shortened query
// timeout, say) fails instead of passing the bound above.
func TestOpenCodeSQLiteHcSubprocess(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the post-check call is the worker-exit join, the managed supervisor path
	f := newSQLiteHcSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow)
	exit, calls, stdout, stderr, m := runSQLiteHcSubprocess(t, f)
	// SOH-883: the bound the hc path had no proof of. The anchor is the
	// first post-check action's OS creation instant — set at fork by the
	// parent — so a wait or retry between the check's return and the next
	// action crosses the bound, while the next fake child's exec time never
	// does (the legacy expiry subtest's rule). No lower bound is asserted:
	// the legacy overrun<0 assertion flaked once in two under ambient load
	// (SOH-869), and on Linux the creation instant has whole-second
	// resolution anyway; the observed overruns are logged above.
	if m.overrunOS >= sqliteReturnSlack {
		t.Fatalf("the spawn's first action after the model check started %s after the startup deadline %s, want under %s: the caller spent that long between the check's return and its next action", m.overrunOS, m.deadline.Format(time.RFC3339Nano), sqliteReturnSlack)
	}
	if exit != nil {
		t.Fatalf("exit=%+v stdout=%q stderr=%q", exit, stdout, stderr)
	}
	for _, field := range []string{`"status": "ready"`, `"model_verified": false`} {
		if !spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout lacks %s: %s", field, stdout)
		}
	}
	for _, field := range []string{`"effective_model"`, `"effective_variant"`} {
		if spawnJSONHasField(t, stdout, field) {
			t.Fatalf("stdout carries %s after an unverified check: %s", field, stdout)
		}
	}
	if !strings.Contains(stderr, "could not read the effective model") || !strings.Contains(stderr, f.dbPath) {
		t.Fatalf("stderr lacks the unverified warning naming %s: %s", f.dbPath, stderr)
	}
	// The check neither closed nor unregistered the just-opened worker, and
	// no hc call left the read boundary (the legacy worker-kept rule).
	if core.RosterLine(f.session, "worker") == "" {
		t.Fatalf("the worker is not registered: %s", f.session)
	}
	assertHcOnlyReads(t, f.bin, calls)
	for _, c := range calls {
		if len(c.Argv) > 0 && (c.Argv[0] == "kill" || c.Argv[0] == "rm") {
			t.Fatalf("the worker was closed: %v", c.Argv)
		}
	}

	// SOH-883 correction, review F1 of PR #927: the OS-creation bound above
	// only proves the caller's post-check work stays small; it never proves
	// the holding fixture reached the deadline, so a check returning
	// unreadable early was accepted (the reviewer shortened
	// openCodeModelQueryTimeoutMS 5000 → 100 and this test still passed,
	// 264.8 ms before the deadline). The legacy path proved that half in
	// process with its own expiry-return-at-deadline subtest: the check's
	// own return instant, clocked by the test, at full resolution — no OS
	// creation instant, no fake child's exec time. This is the same anchor on
	// the hc fixture: the database child holds past the deadline and is
	// killed by the query's own timeout (the RunCli bound of
	// opencodeSessionModel in opencode_model.go), the check ends unreadable,
	// and the return never precedes the deadline and never lands
	// sqliteReturnSlack after it.
	t.Run("expiry-return-at-deadline", func(t *testing.T) {
		f := newSQLiteHcSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow)
		// The check runs exactly as the hc spawn runs it (the call site of
		// spawn.go): the fixture environment's runtime, the requested model,
		// the fixture's worker terminal — the id the roster rules name; the
		// production call site passes the roster's terminal — and the launch
		// instant with the startup budget. The test clocks the call itself, so
		// the measured window holds the product's work only: the database
		// child's exec, the deadline kill and the return.
		launchedAt := time.Now()
		deadline := openCodeStartDeadline(launchedAt, strconv.FormatInt(int64(sqliteSubprocessBudget/time.Millisecond), 10)+"ms")
		check := verifyOpenCodeStartModel(backend.New(f.env).Runtime, f.env, "t7", f.cwd, sqliteSubprocessModel, launchedAt, deadline)
		returned := time.Now()
		t.Logf("launched=%s deadline=%s returned=%s overrun=%s state=%d effective=%q variant=%q",
			launchedAt.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano),
			returned.Format(time.RFC3339Nano), returned.Sub(deadline), check.state, check.effective, check.variant)
		if check.state != openCodeModelUnreadable || check.effective != "" || check.variant != "" {
			t.Fatalf("check=%+v after the deadline held the %dms child: want unreadable with no model", check, sqliteChildHoldMS)
		}
		if returned.Before(deadline) {
			t.Fatalf("the model check returned %s before the startup deadline %s: the database query did not hold for its remaining allowance", deadline.Sub(returned), deadline)
		}
		if returned.Sub(deadline) >= sqliteReturnSlack {
			t.Fatalf("the model check returned %s after the startup deadline, want under %s: the %dms fixture hold or a wait after the deadline was consumed", returned.Sub(deadline), sqliteReturnSlack, sqliteChildHoldMS)
		}
	})
}
