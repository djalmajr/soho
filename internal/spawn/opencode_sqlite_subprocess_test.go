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
	"strconv"
	"strings"
	"testing"
	"time"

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
	// sqliteReturnSlack is the accepted slack of the model check after the
	// original absolute deadline. It stays below the runner's one-second WaitDelay escalation
	// grace, so neither a child that ignored the cancellation nor a
	// verification deadline restarted after readiness can pass.
	sqliteReturnSlack = 500 * time.Millisecond
	// sqliteLaunchSkew bounds the recorded launch (the agent start child's
	// own start) from the SQL time floor (the launch instant truncated to a
	// millisecond): process exec time only.
	sqliteLaunchSkew = 250 * time.Millisecond
)

// sqliteFloorPattern reads the launch-time floor of the session query.
var sqliteFloorPattern = regexp.MustCompile(`time_created >= ([0-9]+)`)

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
// fake CLI call with the instant the child itself began running.
type sqliteSubprocessRecords struct {
	calls        []fakecli.Call
	starts       []time.Time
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
	r.calls, r.starts = read("herdr")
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
	launch   time.Time // the agent start child's own start, the launch record
	floor    time.Time // the launch-time floor embedded in the SQL query
	deadline time.Time // floor + the caller startup budget
	sqliteAt time.Time // the sqlite3 child's own start
	// checkEnded is the start of the first Herdr call after the SQLite child
	// that is not a screen read: the spawn's layout work, which runs only
	// once the model check has returned.
	checkEnded time.Time
	returned   time.Time     // when the spawn returned
	overrun    time.Duration // checkEnded past the deadline
	held       time.Duration
	sqliteArgv []string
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
// deadline binds the model check, so the overrun ends at the first call after
// it: the layout calls that follow are one process each, and their cost on a
// slow host says nothing about the SQLite child (SOH-678).
func runSQLiteSubprocess(t *testing.T, f spawnFixture, dbPath string) (code int, stdout, stderr string, m sqliteSubprocessMeasurement) {
	t.Helper()
	code, stdout, stderr, _ = runCmdSpawn(t, f, []string{"worker", "--timeout", "2400ms"})
	m.returned = time.Now()
	records := readSQLiteSubprocessRecords(t, f.bin)
	startIdx := records.indexOf("agent", "start")
	if startIdx < 0 {
		t.Fatalf("no recorded agent start: %v", records.calls)
	}
	m.launch = records.starts[startIdx]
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
	// The floor is the launch instant truncated to a millisecond: it cannot
	// be after the recorded launch, and only process exec time separates it.
	if m.floor.After(m.launch) {
		t.Fatalf("the SQL time floor %s is after the recorded launch %s", m.floor, m.launch)
	}
	if gap := m.launch.Sub(m.floor); gap >= sqliteLaunchSkew {
		t.Fatalf("the SQL time floor %s is %s before the recorded launch %s, want under %s", m.floor, gap, m.launch, sqliteLaunchSkew)
	}
	// Classify every screen read by what ran it: the readiness read (with
	// --lines) precedes the database query, the verification footer read
	// (without --lines) follows it.
	for i, c := range records.calls {
		if len(c.Argv) < 2 || c.Argv[0] != "agent" || c.Argv[1] != "read" {
			if m.checkEnded.IsZero() && records.starts[i].After(m.sqliteAt) {
				m.checkEnded = records.starts[i]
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
	for _, at := range m.verificationReads {
		if !at.Before(m.checkEnded) {
			t.Fatalf("a verification footer read started at %s, after the model check ended at %s", at, m.checkEnded)
		}
		if !at.Before(m.deadline) {
			t.Fatalf("a verification footer read started at %s, after the startup deadline %s", at, m.deadline)
		}
	}
	readiness := m.sqliteAt.Sub(m.launch)
	m.held = m.returned.Sub(m.sqliteAt)
	m.overrun = m.checkEnded.Sub(m.deadline)
	t.Logf("agent_start=%s %q sqlite_start=%s (+%s) sql_floor=%s deadline=%s check_ended=%s overrun=%s returned=%s held=%s sqlite_argv=%q",
		m.launch.Format(time.RFC3339Nano), records.calls[startIdx].Argv, m.sqliteAt.Format(time.RFC3339Nano), readiness,
		m.floor.Format(time.RFC3339Nano), m.deadline.Format(time.RFC3339Nano),
		m.checkEnded.Format(time.RFC3339Nano), m.overrun, m.returned.Format(time.RFC3339Nano), m.held, m.sqliteArgv)
	if readiness < time.Second {
		t.Fatalf("the SQLite query began %s after the agent start, want the %dms readiness portion spent first", readiness, sqliteReadinessDelayMS)
	}
	if !m.sqliteAt.Before(m.deadline) {
		t.Fatalf("the SQLite child started at %s, after the startup deadline %s", m.sqliteAt, m.deadline)
	}
	if m.overrun >= sqliteReturnSlack {
		t.Fatalf("the model check ended %s after the startup deadline, want under %s: the %dms fixture hold or a verification deadline restarted after readiness was consumed", m.overrun, sqliteReturnSlack, sqliteChildHoldMS)
	}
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

// TestOpenCodeSQLiteSubprocess is the SQLite-boundary proof of SOH-644 over
// the normal fresh legacy spawn: the caller's startup budget runs from the
// launch instant, the named start event spends a known readiness portion of
// it, and the database child gets only what is left.
//
// expiry (F2.1): the child would answer a matching row after a 4 s hold; it is
// stopped at the original absolute deadline, the spawn returns with exit zero,
// the unverified warning, model_verified false and no effective model or
// variant, and no footer read starts after expiry. The worker stays
// registered and is not closed.
//
// prompt (F2.2): the same child answers the matching row promptly; the spawn
// accepts the canonical database identity and makes at most the one allowed
// agreeing-footer observation.
func TestOpenCodeSQLiteSubprocess(t *testing.T) {
	t.Run("expiry", func(t *testing.T) {
		f, dbPath := newSQLiteSubprocessFixture(t, sqliteChildHoldMS, sqliteSubprocessRow, nil)
		code, stdout, stderr, m := runSQLiteSubprocess(t, f, dbPath)
		if m.overrun < 0 {
			t.Fatalf("the model check ended at %s, %s before the startup deadline %s: the SQLite query did not hold for its remaining allowance", m.checkEnded, -m.overrun, m.deadline)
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
}
