package spawn

// Subprocess layer of SOH-644 at the SQLite boundary: the normal fresh legacy
// OpenCode spawn runs over the existing Herdr fixture, and a fixture-owned
// sqlite3 child (re-executed fakecli) records its own start and holds a
// matching-looking row past the startup deadline. The reviewed predecessor
// stages are the Core receipt join (spawn_opencode_receipt_test.go) and the
// footer/terminal-read subprocess proof (opencode_footer_subprocess_test.go);
// the in-process source tests live in opencode_model_integration_test.go.

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	// sqliteSubprocessModel is the model the fixture role asks for; the
	// database child answers with its exact identity.
	sqliteSubprocessModel = "testprovider/test-model"
	// sqliteSubprocessRow is the database answer the fixture child prints.
	sqliteSubprocessRow = `{"id":"test-model","providerID":"testprovider"}`
	// sqliteSubprocessBudget is the caller startup budget of the fixture
	// spawn (--timeout 2400ms).
	sqliteSubprocessBudget = 2400 * time.Millisecond
	// sqliteReadinessDelayMS is the finite delay of the named start event
	// (`herdr agent start`): the known readiness portion of the caller
	// startup budget spent before the SQLite query begins.
	sqliteReadinessDelayMS = 1100
	// sqliteChildHoldMS is the finite fail-safe hold of the sqlite3 child:
	// it would answer with a matching-looking row only long after the
	// startup deadline.
	sqliteChildHoldMS = 4000
	// sqliteReturnSlack is the accepted slack after the original absolute
	// deadline, on both sides of the model check: the check's own return
	// (expiry-return-at-deadline, in process) and the caller's work until
	// its next action after the check (expiry, on the first post-check
	// call's OS creation instant). It stays below the runner's one-second
	// WaitDelay escalation grace, so neither a child that ignored the
	// cancellation nor a verification deadline restarted after readiness can
	// pass.
	sqliteReturnSlack = 500 * time.Millisecond
	// sqliteLaunchSkew bounds the recorded launch (the OS creation instant
	// of the agent start child) from the SQL time floor (the launch instant
	// truncated to a millisecond): the parent's own work between taking the
	// launch instant and forking the start child, no exec or runtime init
	// of the child (SOH-881).
	sqliteLaunchSkew = 250 * time.Millisecond
)

// sqliteFloorPattern reads the launch-time floor of the session query.
var sqliteFloorPattern = regexp.MustCompile(`time_created >= ([0-9]+)`)

// sqliteLaunchSkewExceeded applies the launch reading's margin to the skew
// bound. Keeping the comparison here also makes the uncertainty direction
// explicit: a larger reading margin widens the accepted interval.
func sqliteLaunchSkewExceeded(launch, floor time.Time, margin time.Duration) bool {
	return launch.Sub(floor) >= sqliteLaunchSkew+margin
}

// newSQLiteSubprocessFixture is the existing legacy Herdr fresh-spawn fixture
// with the fixture role, an isolated bin and data root, a fake sqlite3 child
// and the finite delay of the start event. The child accepts only -readonly
// on the private database path, holds its answer for holdMS and prints row.
func newSQLiteSubprocessFixture(t *testing.T, holdMS int, row string, herdrRules []fakecli.Rule) (f spawnFixture, dbPath string) {
	t.Helper()
	rules := append([]fakecli.Rule{{
		Argv:       []string{"agent", "start"},
		ArgvPrefix: true,
		Delay:      sqliteReadinessDelayMS,
		Stdout:     `{"result":{"started":true}}`,
	}}, herdrRules...)
	f = newSpawnFixture(t, freshSpawnRules(rules...))
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: opencode\nmodel: "+sqliteSubprocessModel+"\napprovals: full\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The pre-spawn catalog read is not this slice's subject: list the model
	// so it neither refuses nor warns.
	if _, err := fakecli.Install(t, f.bin, "opencode", []fakecli.Rule{{Argv: []string{"models"}, Stdout: sqliteSubprocessModel + "\n"}}); err != nil {
		t.Fatal(err)
	}
	// A host's XDG data directory takes precedence over the fixture's HOME.
	dataHome := filepath.Join(f.root, ".local", "share")
	f.env["XDG_DATA_HOME"] = dataHome
	dbPath = filepath.Join(dataHome, "opencode", "opencode.db")
	if _, err := fakecli.Install(t, f.bin, "sqlite3", []fakecli.Rule{{
		Argv: []string{"-readonly", dbPath}, ArgvPrefix: true,
		Delay: holdMS, Stdout: row + "\n",
	}}); err != nil {
		t.Fatal(err)
	}
	return f, dbPath
}

// sqliteSubprocessRecords is the recorded side of one fixture spawn: every
// fake CLI call with the instant the child itself began running, and for the
// Herdr fake the OS creation instant of each child process as well.
type sqliteSubprocessRecords struct {
	calls        []fakecli.Call
	starts       []time.Time
	creation     []fakecli.ProcStartRecord
	sqlite       []fakecli.Call
	sqliteStarts []time.Time
}

// readSQLiteSubprocessRecords reads both fake logs and their start files; the
// call log and the starts file are written under one lock, so their order is
// the same and a missing start is a fixture error, not a silent gap.
func readSQLiteSubprocessRecords(t *testing.T, bin string) sqliteSubprocessRecords {
	t.Helper()
	read := func(cli string) ([]fakecli.Call, []time.Time) {
		t.Helper()
		log := filepath.Join(bin, cli+".calls.jsonl")
		calls, err := fakecli.ReadCalls(log)
		if err != nil {
			t.Fatal(err)
		}
		starts, err := fakecli.ReadCallStarts(log)
		if err != nil {
			t.Fatal(err)
		}
		if len(starts) != len(calls) {
			t.Fatalf("%s recorded %d calls but %d starts", cli, len(calls), len(starts))
		}
		return calls, starts
	}
	var r sqliteSubprocessRecords
	herdrLog := filepath.Join(bin, "herdr.calls.jsonl")
	r.calls, r.starts = read("herdr")
	creation, err := fakecli.ReadCallProcStartsWithMargin(herdrLog)
	if err != nil {
		t.Fatal(err)
	}
	if len(creation) != len(r.calls) {
		t.Fatalf("herdr recorded %d calls but %d creation instants", len(r.calls), len(creation))
	}
	r.creation = creation
	r.sqlite, r.sqliteStarts = read("sqlite3")
	return r
}

// indexOf is the first recorded call whose argv begins with want, or -1.
func (r sqliteSubprocessRecords) indexOf(want ...string) int {
	for i, c := range r.calls {
		if len(c.Argv) < len(want) {
			continue
		}
		match := true
		for j := range want {
			if c.Argv[j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// sqliteSubprocessMeasurement is what one fixture spawn recorded about the
// SQLite child's allowance, all read from the fake logs and the spawn return.
type sqliteSubprocessMeasurement struct {
	launch       time.Time     // the agent start child's own start, the launch record
	launchMargin time.Duration // the margin of the launch reading
	floor        time.Time     // the launch-time floor embedded in the SQL query
	deadline     time.Time     // floor + the caller startup budget
	sqliteAt     time.Time     // the sqlite3 child's own start
	// checkEnded is the start of the first Herdr call after the SQLite child
	// that is not a screen read: the spawn's layout work, which runs only
	// once the model check has returned. checkEndedOS is the same call's OS
	// creation instant — the fork stamp the parent set — so it anchors the
	// caller's post-check bound without the fake child's exec time.
	checkEnded       time.Time
	checkEndedOS     time.Time
	checkEndedMargin time.Duration
	returned         time.Time     // when the spawn returned
	overrun          time.Duration // checkEnded past the deadline
	overrunOS        time.Duration // checkEndedOS past the deadline
	held             time.Duration
	sqliteArgv       []string
	// readinessReads are the screen reads before the database query (the
	// start window's, carrying --lines); verificationReads are the model
	// check's footer reads after it (carrying no --lines).
	readinessReads    []time.Time
	verificationReads []time.Time
}

// runSQLiteSubprocess runs one fixture spawn and checks the recorded launch,
// the SQLite child and the return against the same launch instant: the child
// is the one private read-only query, it starts after the known readiness
// portion, and it is stopped at the original absolute deadline instead of
// being given the original full allowance again or the fixture's hold. The
// first call after the SQLite child only anchors the check's end from below
// (it cannot precede the deadline) and feeds the log: its recorded Main start
// carries that child's exec time, which on a loaded host reaches seconds
// (SOH-869), so the bound on the caller's post-check work is measured on the
// same call's OS creation instant — set at fork by the parent, free of that
// noise — by TestOpenCodeSQLiteSubprocess/expiry. The bound on the check's
// own return is measured in process, around the check's return, by
// TestOpenCodeSQLiteSubprocess/expiry-return-at-deadline.
func runSQLiteSubprocess(t *testing.T, f spawnFixture, dbPath string) (code int, stdout, stderr string, m sqliteSubprocessMeasurement) {
	t.Helper()
	// The launch and post-check bounds are anchored at OS creation instants
	// (SOH-869, SOH-881); off the shipped platforms fakecli records none.
	if fakecli.ProcStartResolution == 0 {
		t.Skip("no OS process creation instant on " + runtime.GOOS)
	}
	code, stdout, stderr, _ = runCmdSpawn(t, f, []string{"worker", "--timeout", "2400ms"})
	m.returned = time.Now()
	records := readSQLiteSubprocessRecords(t, f.bin)
	startIdx := records.indexOf("agent", "start")
	if startIdx < 0 {
		t.Fatalf("no recorded agent start: %v", records.calls)
	}
	// SOH-881: the launch is the start child's OS creation instant, stamped
	// at fork by the parent, not its Main time, which adds the re-executed
	// test binary's exec and runtime init (347–462 ms under load).
	m.launch = records.creation[startIdx].At
	m.launchMargin = records.creation[startIdx].Margin
	if m.launch.IsZero() {
		t.Fatalf("the agent start call recorded no OS creation instant: %v", records.creation)
	}
	if m.launchMargin <= 0 {
		t.Fatalf("the agent start call recorded no OS creation margin: %v", records.creation[startIdx])
	}
	if len(records.sqlite) != 1 || len(records.sqliteStarts) != 1 {
		t.Fatalf("sqlite3 calls=%v starts=%v, want the one database query", records.sqlite, records.sqliteStarts)
	}
	m.sqliteArgv = records.sqlite[0].Argv
	m.sqliteAt = records.sqliteStarts[0]
	if len(m.sqliteArgv) != 3 || m.sqliteArgv[0] != "-readonly" || m.sqliteArgv[1] != dbPath {
		t.Fatalf("sqlite3 argv=%q, want -readonly on the private database %s", m.sqliteArgv, dbPath)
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
	// The floor is the launch instant truncated to a millisecond, taken
	// before the start child forks: it cannot be after the recorded launch
	// beyond the margin of that launch reading.
	if m.floor.After(m.launch.Add(m.launchMargin)) {
		t.Fatalf("the SQL time floor %s is after the recorded launch %s (margin %s)", m.floor, m.launch, m.launchMargin)
	}
	// Use the earliest launch allowed by the reading when checking the
	// launch-skew bound: the margin widens the accepted interval.
	if gap := m.launch.Sub(m.floor); sqliteLaunchSkewExceeded(m.launch, m.floor, m.launchMargin) {
		t.Fatalf("the SQL time floor %s is %s before the recorded launch %s, want under %s (margin %s)", m.floor, gap, m.launch, sqliteLaunchSkew, m.launchMargin)
	}
	// Classify every screen read by what ran it: the readiness read (with
	// --lines) precedes the database query, the verification footer read
	// (without --lines) follows it.
	for i, c := range records.calls {
		if len(c.Argv) < 2 || c.Argv[0] != "agent" || c.Argv[1] != "read" {
			if m.checkEnded.IsZero() && records.starts[i].After(m.sqliteAt) {
				m.checkEnded = records.starts[i]
				m.checkEndedOS = records.creation[i].At
				m.checkEndedMargin = records.creation[i].Margin
			}
			continue
		}
		hasLines := false
		for _, arg := range c.Argv {
			if arg == "--lines" {
				hasLines = true
				break
			}
		}
		beforeQuery := records.starts[i].Before(m.sqliteAt)
		if beforeQuery {
			m.readinessReads = append(m.readinessReads, records.starts[i])
		} else {
			m.verificationReads = append(m.verificationReads, records.starts[i])
		}
		if hasLines != beforeQuery {
			t.Fatalf("read %v started at %s (before the SQLite query: %t): the readiness read carries --lines and the verification read does not", c.Argv, records.starts[i], beforeQuery)
		}
	}
	if len(m.readinessReads) == 0 {
		t.Fatalf("no readiness read was recorded: %v", records.calls)
	}
	if m.checkEnded.IsZero() {
		t.Fatalf("no Herdr call followed the model check, so its end is unknown: %v", records.calls)
	}
	if m.checkEndedOS.IsZero() {
		t.Fatalf("the first Herdr call after the model check recorded no creation instant, so the post-check bound has no anchor: %v", records.calls)
	}
	if m.checkEndedMargin <= 0 {
		t.Fatalf("the first Herdr call after the model check recorded no creation margin: %v", records.creation)
	}
	for _, at := range m.verificationReads {
		if at.After(m.checkEnded) {
			t.Fatalf("a verification footer read started at %s, after the model check ended at %s", at, m.checkEnded)
		}
		if !at.Before(m.deadline) {
			t.Fatalf("a verification footer read started at %s, after the startup deadline %s", at, m.deadline)
		}
	}
	// The earliest launch allowed by the reading gives the conservative
	// readiness interval; its margin widens the accepted lower bound.
	readiness := m.sqliteAt.Sub(m.launch) + m.launchMargin
	m.held = m.returned.Sub(m.sqliteAt)
	m.overrun = m.checkEnded.Sub(m.deadline)
	m.overrunOS = m.checkEndedOS.Sub(m.deadline)
	t.Logf("agent_start=%s %q sqlite_start=%s (+%s) sql_floor=%s deadline=%s check_ended=%s check_ended_os=%s overrun=%s overrun_os=%s returned=%s held=%s sqlite_argv=%q",
		m.launch.Format(time.RFC3339Nano), records.calls[startIdx].Argv, m.sqliteAt.Format(time.RFC3339Nano), readiness,
		m.floor.Format(time.RFC3339Nano), m.deadline.Format(time.RFC3339Nano),
		m.checkEnded.Format(time.RFC3339Nano), m.checkEndedOS.Format(time.RFC3339Nano), m.overrun, m.overrunOS,
		m.returned.Format(time.RFC3339Nano), m.held, m.sqliteArgv)
	if readiness < time.Second {
		t.Fatalf("the SQLite query began %s after the agent start, want the %dms readiness portion spent first", readiness, sqliteReadinessDelayMS)
	}
	if !m.sqliteAt.Before(m.deadline) {
		t.Fatalf("the SQLite child started at %s, after the startup deadline %s", m.sqliteAt, m.deadline)
	}
	// The overrun's bound is not asserted here: the first call after the
	// SQLite child reaches Main only after that child's own exec time, which
	// a loaded host stretches past any product bound (SOH-869). The expiry
	// subtest asserts the lower end (the check did not end before the
	// deadline) and bounds the caller's post-check work on the same call's
	// creation instant; its recorded margin widens the accepted bound, and
	// expiry-return-at-deadline measures the return itself.
	if m.held >= time.Duration(sqliteChildHoldMS)*time.Millisecond {
		t.Fatalf("the SQLite child held the spawn %s, consuming the fixture's %dms fail-safe", m.held, sqliteChildHoldMS)
	}
	return code, stdout, stderr, m
}

// assertSQLiteWorkerKept proves the check neither closed nor unregistered the
// just-opened worker.
func assertSQLiteWorkerKept(t *testing.T, f spawnFixture) {
	t.Helper()
	roster, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roster), "worker") {
		t.Fatalf("the worker is not registered: %s", roster)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if len(c.Argv) >= 2 && c.Argv[0] == "pane" && c.Argv[1] == "close" {
			t.Fatalf("the worker was closed: %v", c.Argv)
		}
	}
}

// TestSQLiteLaunchSkewUsesRecordedMargin checks both sides of the margin-aware
// launch-skew comparison with a synthetic timestamp pair.
func TestSQLiteLaunchSkewUsesRecordedMargin(t *testing.T) {
	launch := time.Unix(1_800_000_000, 0)
	floor := launch.Add(-300 * time.Millisecond)
	if sqliteLaunchSkewExceeded(launch, floor, 100*time.Millisecond) {
		t.Fatal("the recorded margin did not widen the launch-skew bound")
	}
	if !sqliteLaunchSkewExceeded(launch, floor, 0) {
		t.Fatal("the zero-margin control did not retain the original bound")
	}
}

// TestOpenCodeSQLiteSubprocess is the SQLite-boundary proof of SOH-644 over
// the normal fresh legacy spawn: the caller's startup budget runs from the
// launch instant, the named start event spends a known readiness portion of
// it, and the database child gets only what is left.
//
// expiry (F2.1): the child would answer a matching row after a 4 s hold; it is
// stopped at the original absolute deadline, the spawn returns with exit zero,
// the unverified warning, model_verified false and no effective model or
// variant, and no footer read starts after expiry. The caller's work after
// the check stays bounded at 500 ms: the spawn's first post-check action must
// start under sqliteReturnSlack after the deadline, measured on that action's
// OS creation instant (the fork stamp, free of the fake child's exec noise).
// The worker stays registered and is not closed.
//
// prompt (F2.2): the same child answers the matching row promptly; the spawn
// accepts the canonical database identity and makes at most the one allowed
// agreeing-footer observation.
//
// expiry-return-at-deadline (SOH-869): the expiry bound on the check's own
// return, measured in process: the verdict is unreadable, the return never
// precedes the deadline and never lands sqliteReturnSlack after it, without
// the next fake child's exec time mixed in.
func TestOpenCodeSQLiteSubprocess(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		f, dbPath := newSQLiteSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow, nil)
		code, stdout, stderr, m := runSQLiteSubprocess(t, f, dbPath)
		if m.overrun < 0 {
			t.Fatalf("the model check ended at %s, %s before the startup deadline %s: the SQLite query did not hold for its remaining allowance", m.checkEnded, -m.overrun, m.deadline)
		}
		// SOH-869 F1: the whole-spawn bound on the caller's work after the
		// check. The anchor is the first post-check action's OS creation
		// instant — set at fork by the parent — so a wait or retry between
		// the check's return and the next action crosses the bound, while
		// the next fake child's exec time never does.
		if m.overrunOS >= sqliteReturnSlack+m.checkEndedMargin {
			t.Fatalf("the spawn's first action after the model check started %s after the startup deadline %s, want under %s (margin %s): the caller spent that long between the check's return and its next action", m.overrunOS, m.deadline.Format(time.RFC3339Nano), sqliteReturnSlack, m.checkEndedMargin)
		}
		if code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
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
		if !strings.Contains(stderr, "could not read the effective model") || !strings.Contains(stderr, dbPath) {
			t.Fatalf("stderr lacks the unverified warning naming %s: %s", dbPath, stderr)
		}
		if len(m.verificationReads) != 0 {
			t.Fatalf("%d verification footer reads started after expiry, want none: %v", len(m.verificationReads), m.verificationReads)
		}
		assertSQLiteWorkerKept(t, f)
	})

	t.Run("prompt", func(t *testing.T) {
		footer := "┃  Build auto · Test Model Testprovider · high\n"
		f, dbPath := newSQLiteSubprocessFixture(t, 0, sqliteSubprocessRow, []fakecli.Rule{
			{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Call: 1, Stdout: footer},
		})
		code, stdout, stderr, m := runSQLiteSubprocess(t, f, dbPath)
		if code != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		for _, field := range []string{
			`"status": "ready"`,
			`"effective_model": "testprovider/test-model"`,
			`"effective_variant": "high"`,
			`"model_verified": true`,
		} {
			if !spawnJSONHasField(t, stdout, field) {
				t.Fatalf("stdout lacks %s: %s", field, stdout)
			}
		}
		if len(m.verificationReads) != 1 {
			t.Fatalf("verification footer reads=%v, want the one allowed agreeing observation", m.verificationReads)
		}
		assertSQLiteWorkerKept(t, f)
	})

	t.Run("expiry-return-at-deadline", func(t *testing.T) {
		f, _ := newSQLiteSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow, nil)
		// The check runs exactly as the legacy spawn runs it (the call site
		// of spawn.go): the backend runtime of the fixture environment, the
		// requested model, the launch instant and its startup budget. The
		// test clocks the call itself, so the measured window holds the
		// product's work only: the database child's exec, the deadline kill
		// and the return — not another process's start.
		launchedAt := time.Now()
		deadline := openCodeStartDeadline(launchedAt, strconv.FormatInt(int64(sqliteSubprocessBudget/time.Millisecond), 10)+"ms")
		check := verifyOpenCodeStartModel(backend.New(f.env).Runtime, f.env, "worker", f.cwd, sqliteSubprocessModel, launchedAt, deadline)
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
