// Command fakehc is the fake `hc` (herdr-core CLI) the tear host puts
// first on PATH so `soho` runs with SOHO_TRANSPORT=hc without a real core.
//
// It answers only the argv the roster and wake model tests actually send,
// and fails loudly on anything else: a non-zero exit whose stderr names the
// exact argv, so an unplanned call — including an unknown flag on a planned
// command — shows up as a failure instead of a silent stand-in. Every launch
// is logged as one JSON line in $FAKEHC_LOG (the host points it under the
// trial directory).
//
// The planned argvs, each exactly as the soho client emits it (every launch
// goes through internal/hc's placeJSON, so the client's --json sits in the
// options region of each):
//
//   - connect --json: the JSON-RPC duplex channel. `hello` answers generation
//     1; `terminal.run` answers with the requested terminal name as the
//     address. A worker spawn (outlive_parent true — the zero value of the
//     spawn request) keeps the stage-1 fiction — no terminal is started — and
//     with FAKEHC_REGISTER_SPAWNS set (the system trial's knob) its name is
//     registered in the core as a fictional live record (the one no program,
//     supervisor or lock stands behind): the core allocates terminal names
//     machine-wide, so a second caller spawning the taken name meets the same
//     name_taken error a live wake child does, and soho's spawn moves to the
//     next free suffix (the cross-session rename the product's name
//     allocation performs). A fictional record answers get with the
//     fictional worker shape (its status state derived as below), kill with
//     the finished record and its note at once, and rm by removal — the
//     supervisor wait never applies (no identity holds the name). Without the
//     knob the spawn keeps the stateless stage-1 answer the roster, wake and
//     settle models were built against. The reopen trial sets the same knob
//     plus FAKEHC_FAIL_REOPEN_SPAWN on its reopen invocations alone: the fake
//     core then refuses the worker spawn (an RPC error before any record
//     changes — the SOH-857 boundary's failure injection) and counts every
//     registration per name under spawns/<name> (the replacement's identity:
//     name and a new terminal). A run that ends with the caller and
//     notifies it (the wake child's wire shape: outlive_parent false,
//     no_notify false, SOHO_STATE_DIR in the env) really starts: the fake
//     records the terminal and a detached supervisor of its own starts the
//     requested program, captures its output and, when it ends, writes the
//     exit note and marks the record finished — the stand-in for the real
//     core's child tracking and exit note (the fake cannot type into a
//     terminal, so the note is a file under the core directory). A name the
//     fake core still reports live answers hc's name_taken error (data.kind
//     "name_taken"), which the client maps to its conflict failure. With
//     FAKEHC_RUN_CHILDREN set (the verify model's knob) a run that ends with
//     the caller and notifies nobody, the shape of one Hard verify: line,
//     starts in the same way; without it that run gets an address only.
//   - get <addr> --json: the recorded terminal when the fake core holds one —
//     a started wake child (live or finished), or a fictional worker while it
//     lives (the fictional record shape below); a killed fictional worker
//     reads as its finished record, never as live, the way the real hc answers
//     an ended terminal, and a name the core registered and removed answers
//     the real hc's not-found (the client maps it to gone). With no record at
//     all, the stage-1 fictional record: one live, reported terminal with the
//     soho.session label and a legacy `pi` argv (the record that resolves
//     soho's session, decides startup readiness and passes release's
//     Pi-launch verification).
//     Its status state follows the dispatched task: "working" while the state
//     dir's task-report pointer names a current report that is not on disk
//     yet, "idle" otherwise.
//   - read <addr> --lines N --json: one read record with the fake worker's
//     screen (the pi ready footer); N is a canonical decimal.
//   - ls --label soho.session=<id> --json: the recorded terminals carrying
//     that label; ls --json (the machine-wide listing) answers every
//     recorded terminal. With no FAKECORE_DIR both answer the empty list,
//     as the stage-1 roster fake did.
//   - kill <addr> --json: the finished record, exit 0; a live recorded
//     terminal's program is signalled — only while the kernel still reads at
//     its pid the process start identity the supervisor recorded beside it
//     (SOH-874: a reused pid reads another identity and is never signalled) —
//     and the answer waits for its supervisor to finish: the record marked
//     finished, the exit note written and the supervisor's process itself
//     gone — so the call never returns while the program may still run, as
//     the real hc does. rm <addr> --json: the
//     record removed, exit 0, and only once its supervisor finished and its
//     process exited (the record marked finished, the note down, the
//     supervisor's hold on its identity released); a fictional (registered)
//     record leaves its tombstone, so a later get answers the real hc's
//     not-found for the removed name; a target with no record answers exit 3
//     (no record left), which is how Close reports a removed terminal.
//   - supervise <coreDir> <name>: internal — started by the fake itself
//     (never by soho) to run one wake-shaped terminal.run program to its
//     end and keep its record, output and exit note. It holds the terminal's
//     lock file for its whole life, so kill and rm answer only once it is
//     truly gone.
//   - send --help: the local parser probe the guarded send runs first
//     (internal/hc send_condition.go): the help whose --if line names the
//     possible values idle and ready.
//   - schema --json: the serving enum probe — the OpenRPC document whose
//     terminal.send if param resolves to the same enum (the client proves a
//     guard only when both sides carry it).
//   - send --if <guard> --json -- <addr> <text> (and the unguarded
//     `send --json -- <addr> <text>` the done fallback uses): the prompt
//     delivery — the answer is the SendResult record {"turn":N,"started":true}
//     with N the address's persisted turn, counted up per send under the
//     core directory, so dispatch's arrival proof sees the turn rise.
//
// Anything else exits 65 with {"error":{"kind":"fakehc-unexpected",...}} on
// stderr, the shape the soho client decodes (internal/hc Error).
//
// The persistent core state lives in $FAKECORE_DIR (the host points it under
// the trial directory): terminals/<name>.json records — replaced atomically,
// the supervisor rewriting them while readers run — terminals/<name>.out
// captured child output, terminals/<name>.exit the supervisor's exit code,
// notes/<name>.note the exit-note stand-in, launches/<name>.json the
// supervisor's launch request and, under the registration knob,
// spawns/<name> the per-name terminal registration count. With no
// FAKECORE_DIR the fake is exactly the stage-1 stateless one.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const sessionLabel = "soho.session"

// session is the fixed soho session the fake core reports; soho only needs it
// to label terminals and to resolve its own session id.
const session = "tear-fake-session"

// supervisorFinishWait bounds how long kill and rm wait for a supervisor to
// finish — the record marked finished, the exit note written and the
// supervisor's process itself gone — before answering. It stays under the hc
// client's 30 s default call timeout (internal/hcbackend hcTimeoutDefault),
// so the fake's own bound always answers first, and it is far beyond any
// real supervisor end: a signalled child dies at once and the supervisor
// writes its markers and exits right after.
const supervisorFinishWait = 20 * time.Second

func main() {
	argv := os.Args[1:]
	logLaunch(argv)
	if len(argv) == 0 {
		unexpected(argv)
	}
	switch argv[0] {
	case "connect":
		os.Exit(connect(argv[1:]))
	case "get":
		os.Exit(get(argv[1:]))
	case "read":
		os.Exit(read(argv[1:]))
	case "ls":
		os.Exit(list(argv[1:]))
	case "kill":
		os.Exit(kill(argv[1:]))
	case "rm":
		// Exit 3 is "not found": Close reads it as the record already gone.
		// Only the planned single-target argv gets that answer; anything else
		// on rm is an unplanned call.
		if plannedTarget(argv[1:]) {
			os.Exit(remove(argv[1:]))
		}
		unexpected(argv)
	case "supervise":
		os.Exit(supervise(argv[1:]))
	case "send":
		os.Exit(send(argv[1:]))
	case "schema":
		os.Exit(schema(argv[1:]))
	default:
		unexpected(argv)
	}
}

// target reports whether a is a usable terminal address: non-empty and not a
// flag, so `get --json`, `get ""` and friends are never answered.
func target(a string) bool {
	return a != "" && !strings.HasPrefix(a, "-")
}

// decimal reports whether s is a canonical decimal number the way
// strconv.Itoa writes one (the --lines value soho sends): digits only, no
// sign, and no leading zero except "0" itself. "05" and "000" are not
// counts a supported caller emits, so they are unplanned argvs.
func decimal(s string) bool {
	if s == "" {
		return false
	}
	if s == "0" {
		return true
	}
	if s[0] == '0' {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	// soho's --lines is an int: a value past its range is not one
	// strconv.Itoa can write.
	_, err := strconv.Atoi(s)
	return err == nil
}

// sessionLabelValue reports whether v is a soho.session=<id> label value with
// a non-empty id.
func sessionLabelValue(v string) bool {
	prefix := sessionLabel + "="
	return strings.HasPrefix(v, prefix) && len(v) > len(prefix)
}

// logLaunch appends one JSON line per launch to $FAKEHC_LOG. A log that cannot
// be written is not fatal: the argv still reaches stderr on unexpected calls.
func logLaunch(argv []string) {
	path := os.Getenv("FAKEHC_LOG")
	if path == "" {
		return
	}
	line, err := json.Marshal(map[string]any{"argv": argv, "cwd": mustWd()})
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func mustWd() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// unexpected fails loudly: non-zero exit, stderr names the argv.
func unexpected(argv []string) {
	msg, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"kind":    "fakehc-unexpected",
			"message": "fakehc got an argv it does not answer: " + strings.Join(argv, " "),
			"hint":    "extend tear/host/fakehc only with an argv soho actually sends",
		},
	})
	fmt.Fprintln(os.Stderr, string(msg))
	os.Exit(65)
}

// notFound is hc's exit 3: the target names no terminal.
func notFound(argv []string) {
	msg, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"kind":    "not-found",
			"message": "fakehc: no terminal named by: " + strings.Join(argv, " "),
		},
	})
	fmt.Fprintln(os.Stderr, string(msg))
	os.Exit(3)
}

// ---------------------------------------------------------------------------------------------
// The persistent fake core ($FAKECORE_DIR).

// coreDir is the directory the fake core keeps its terminal records in, or ""
// when the run has none (the stage-1 stateless fake).
func coreDir() string { return os.Getenv("FAKECORE_DIR") }

// record is one terminal the fake core holds: a started wake child, or a
// worker spawn's fictional registration (Fictional — the name is allocated,
// but no program, supervisor or lock ever stands behind it).
type record struct {
	Address string            `json:"address"`
	Name    string            `json:"name"`
	State   string            `json:"state"`
	Status  map[string]string `json:"status"`
	Parent  string            `json:"parent"`
	Labels  map[string]string `json:"labels"`
	Argv    []string          `json:"argv"`
	Cwd     string            `json:"cwd"`
	Pid     int               `json:"pid"`
	// StartID is the process start identity of Pid, recorded by the
	// supervisor when it names the child: hc kill signals the child only
	// while the kernel still reads that very identity at that pid (SOH-874
	// review follow-up — a reused pid reads another identity and is never
	// signalled).
	StartID string `json:"startid,omitempty"`
	// CreatedMS is the terminal's creation time, set only on a record the
	// Tear host writes for its orchestrator's terminal: soho proves the caller
	// of a removal from it and from Pid.
	CreatedMS int64 `json:"created_ms,omitempty"`
	Turn      int   `json:"turn"`
	Fictional bool  `json:"fictional,omitempty"`
}

func recordPath(dir, name string) string  { return filepath.Join(dir, "terminals", name+".json") }
func outputPaths(dir, name string) string { return filepath.Join(dir, "terminals", name+".out") }
func exitPath(dir, name string) string    { return filepath.Join(dir, "terminals", name+".exit") }
func notePath(dir, name string) string    { return filepath.Join(dir, "notes", name+".note") }
func launchPath(dir, name string) string  { return filepath.Join(dir, "launches", name+".json") }

// supervisorPath is the sidecar holding the pid of the supervisor running
// one wake child: the record's pid can race with the supervisor's own pid
// update, and a closer that kills only the record can orphan the child, so
// the closer kills both, by the pids the fake wrote for them.
func supervisorPath(dir, name string) string { return filepath.Join(dir, "terminals", name+".sup") }

// supervisorIdentityPath is the file the supervisor of one terminal writes
// under its lock: its pid and its own process start identity (SOH-874).
// The Tear host's close checks it before it signals the supervisor's
// process group — the lock alone proves only that some supervisor stands
// behind the name, not that the sidecar names it.
func supervisorIdentityPath(dir, name string) string {
	return filepath.Join(dir, "terminals", name+".supid")
}

// supervisorIdentity is the proof a supervisor leaves under its lock.
type supervisorIdentity struct {
	Pid      int    `json:"pid"`
	Identity string `json:"identity"`
}

// writeSupervisorIdentity records the calling process's pid and its own
// process start identity, the caller holding the name's lock (SOH-874).
// The file is replaced atomically (temp file + rename), like the record:
// a reader finds either version whole.
func writeSupervisorIdentity(dir, name string) error {
	identity, _, live := platform.ProcStartIdentity(os.Getpid(), platform.EnvFromOS())
	if live != platform.ProcRunning || identity == "" {
		return fmt.Errorf("no process identity for pid %d", os.Getpid())
	}
	data, err := json.Marshal(supervisorIdentity{Pid: os.Getpid(), Identity: identity})
	if err != nil {
		return err
	}
	tmp := supervisorIdentityPath(dir, name) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := platform.RenameReplacing(tmp, supervisorIdentityPath(dir, name)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// supervisorLockPath is the lock file the supervisor of one terminal holds
// for its whole life (the Unix flock of proc_unix.go; the Windows half reads
// the sidecar pid instead): kill and rm answer only once it is free, so the
// record and the sidecar never leave out from under a live supervisor.
func supervisorLockPath(dir, name string) string {
	return filepath.Join(dir, "terminals", name+".sup.lock")
}

// tombstonePath is the marker a removed fictional record leaves: the name
// was registered in this core and is gone, so get answers the real hc's
// not-found for it instead of the stage-1 live fallback.
func tombstonePath(dir, name string) string {
	return filepath.Join(dir, "terminals", name+".tomb")
}

// tombstoneExists reports whether one name's tombstone stands.
func tombstoneExists(dir, name string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(tombstonePath(dir, name))
	return err == nil
}

// writeTombstone leaves the removed record's marker, and clearTombstone
// lifts it: a name re-registered (a spawn suffix frees, a wake re-arm) is a
// live terminal again, never a removed one.
func writeTombstone(dir, name string) {
	_ = os.MkdirAll(filepath.Join(dir, "terminals"), 0o700)
	data, _ := json.Marshal(map[string]any{"name": name, "removed": true})
	_ = os.WriteFile(tombstonePath(dir, name), data, 0o600)
}

func clearTombstone(dir, name string) {
	if dir == "" {
		return
	}
	_ = os.Remove(tombstonePath(dir, name))
}

// sidecarPid reads the supervisor pid the sidecar names, or 0 when there is
// none to read.
func sidecarPid(dir, name string) int {
	data, err := os.ReadFile(supervisorPath(dir, name))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return pid
}

// noteExists reports whether the exit note of one terminal is down.
func noteExists(dir, name string) bool {
	_, err := os.Stat(notePath(dir, name))
	return err == nil
}

// waitSupervisorFinished blocks until the record of name is no longer live
// and its exit note is down — the supervisor's own end markers, which it
// writes in that order — AND the supervisor's process itself is gone: the
// markers answer while the supervisor may still be finishing (preempted
// after the record write), so the answer waits for the identity the
// supervisor holds until exit to be released too (supervisorSettled, per
// platform). A record that vanished with no identity left counts as finished:
// nothing is left to wait for. kill and rm answer only then, as the real hc
// leaves the program ended and the record proven when its call returns.
func waitSupervisorFinished(dir, name string) bool {
	deadline := time.Now().Add(supervisorFinishWait)
	for {
		rec, ok := readRecord(dir, name)
		if !ok || (rec.State != "live" && noteExists(dir, name)) {
			if supervisorSettled(dir, name) {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// signalRecordedChild kills the child of one live record: the record's pid
// once the supervisor named it, waiting (bounded) for the name while the
// supervisor is still starting the program. The signal is bound to the
// child's identity (SOH-874 review follow-up): the supervisor records the
// child's process start identity beside its pid, and the kill signals only
// while the kernel still reads that very identity at that pid — a pid the
// kernel reused reads another identity and is never signalled. A record
// that vanishes or leaves live ends the wait without a signal, a pid of 0
// at the bound ends it too, and an unproven identity ends it as well — the
// supervisor's own bound then ends the record.
func signalRecordedChild(dir, name string, pid int) {
	deadline := time.Now().Add(supervisorFinishWait)
	for pid <= 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		rec, ok := readRecord(dir, name)
		if !ok || rec.State != "live" {
			return
		}
		pid = rec.Pid
	}
	if pid <= 0 {
		return
	}
	// The identity is re-read with the pid: the record names one process
	// generation, and the kill signals only that one.
	rec, ok := readRecord(dir, name)
	if !ok || rec.State != "live" || rec.Pid != pid || rec.StartID == "" {
		return
	}
	identity, _, live := platform.ProcStartIdentity(pid, platform.EnvFromOS())
	if live != platform.ProcRunning || !platform.SameStarted(identity, rec.StartID) {
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		_ = signalRecordedProcess(proc)
	}
}

func readRecord(dir, name string) (record, bool) {
	if dir == "" {
		return record{}, false
	}
	data, err := os.ReadFile(recordPath(dir, name))
	if err != nil {
		return record{}, false
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return record{}, false
	}
	return rec, true
}

func writeRecord(dir string, rec record) {
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Join(dir, "terminals"), 0o700)
	// The record is replaced atomically (temp file + rename): the supervisor
	// rewrites it twice — the child's pid once it has started, then the
	// finished mark — long after the run answered, while the host's check and
	// this fake's own kill/rm read it. A reader never sees a half-written
	// record: it finds either the previous version or the new one whole.
	tmp := recordPath(dir, rec.Name) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := platform.RenameReplacing(tmp, recordPath(dir, rec.Name)); err != nil {
		_ = os.Remove(tmp)
	}
}

// records lists every recorded terminal, sorted by name.
func records(dir string) []record {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, "terminals"))
	if err != nil {
		return nil
	}
	out := []record{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		rec, ok := readRecord(dir, strings.TrimSuffix(entry.Name(), ".json"))
		if !ok {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// liveRecord is the get record of a started worker: live, reported and idle,
// the shape readinessReply admits, labelled with the soho session, and
// carrying a genuine legacy pi argv (no managed -e asset): release --close
// verifies the Pi launch from this vector (internal/cli/release.go
// tryManagedPiClose): a legacy vector takes the ordinary close, a record
// without one is a permanent refusal.
func liveRecord(addr string) []byte {
	return getRecord(addr, fictionalState(addr))
}

// getRecord renders one fictional worker record with the given status state.
func getRecord(addr, state string) []byte {
	rec, err := json.Marshal(map[string]any{
		"address":  addr,
		"state":    "live",
		"reported": true,
		"status":   map[string]string{"state": state},
		"labels":   map[string]string{sessionLabel: session},
		"argv":     []string{"pi", "--thinking", "xhigh", "--no-mcp"},
	})
	if err != nil {
		panic(err)
	}
	return rec
}

// fictionalState is the status state one fictional (never really started)
// worker shows: "working" while its dispatched task is open — the state dir
// soho writes a task-report pointer whose current report is not on disk yet
// (SOHO_STATE_DIR, the session directory this fake labels terminals with) —
// and "idle" otherwise (no task, a delivered report, or no state to read).
// The derivation reads the real state soho writes and nothing else: a
// retired pointer (current "") or a missing pointer is idle, and a current
// report file that exists and is not empty is a delivered task.
func fictionalState(addr string) string {
	sd := os.Getenv("SOHO_STATE_DIR")
	if sd == "" {
		return "idle"
	}
	sess := filepath.Join(sd, session)
	pointer := filepath.Join(sess, "task-report-"+addr+".json")
	data, err := os.ReadFile(pointer)
	if err != nil {
		return "idle"
	}
	var rec struct {
		Current string `json:"current"`
	}
	if err := json.Unmarshal(data, &rec); err != nil || rec.Current == "" {
		return "idle"
	}
	if info, err := os.Stat(rec.Current); err == nil && !info.IsDir() && info.Size() > 0 {
		return "idle"
	}
	return "working"
}

// plannedTarget reports whether args is exactly one target address plus the
// client's --json: the argv placeJSON produces for a single-target call
// (get, kill, rm).
func plannedTarget(args []string) bool {
	return len(args) == 2 && target(args[0]) && args[1] == "--json"
}

// get answers `hc get <addr> --json`: the recorded terminal when the fake
// core holds one — a live fictional worker in the fictional shape with its
// derived status state, and every finished record (fictional or wake) as the
// record reads, the way the real hc answers an ended terminal (a killed
// worker reads finished, never live) — a removed registered name with the
// real hc's not-found (the client maps it to gone, internal/hcbackend
// backend.go Get), and otherwise the stage-1 fictional live worker record;
// every other get argv is unplanned.
func get(args []string) int {
	if !plannedTarget(args) {
		unexpected(append([]string{"get"}, args...))
	}
	if rec, ok := readRecord(coreDir(), args[0]); ok {
		if rec.Fictional && rec.State == "live" {
			// The fictional worker shape, with the status state derived from
			// the dispatched task exactly as the stateless fallback derives it.
			fmt.Println(string(getRecord(args[0], fictionalState(args[0]))))
			return 0
		}
		data, err := json.Marshal(rec)
		if err != nil {
			unexpected(append([]string{"get"}, args...))
		}
		fmt.Println(string(data))
		return 0
	}
	if tombstoneExists(coreDir(), args[0]) {
		// A name this core registered and then removed answers the real hc's
		// not-found for a removed terminal — the client observes gone, never
		// a worker still live.
		notFound(append([]string{"get"}, args...))
	}
	fmt.Println(string(liveRecord(args[0])))
	return 0
}

// read answers `hc read <addr> --lines N --json` with the fake worker's
// screen: the pi ready footer (a bullet line naming the model), the screen
// SOH-779's readiness proof (internal/spawn/pi_ready.go) waits for; every
// other read argv is unplanned.
func read(args []string) int {
	if len(args) != 4 || !target(args[0]) || args[1] != "--lines" || !decimal(args[2]) || args[3] != "--json" {
		unexpected(append([]string{"read"}, args...))
	}
	fmt.Printf("{\"text\":\"fake pi worker\\nfake-model-tear \u2022 high\"}\n")
	return 0
}

// list answers the roster query `hc ls --label soho.session=<id> --json`
// (the recorded terminals carrying that label) and the machine-wide
// `hc ls --json` (every recorded terminal); with no core directory both
// answer the empty list, as the stage-1 fake did. Every other ls argv is
// unplanned.
func list(args []string) int {
	label := ""
	switch {
	case len(args) == 3 && args[0] == "--label" && args[2] == "--json" && sessionLabelValue(args[1]):
		label = strings.TrimPrefix(args[1], sessionLabel+"=")
	case len(args) == 1 && args[0] == "--json":
	default:
		unexpected(append([]string{"ls"}, args...))
	}
	terms := []any{}
	for _, rec := range records(coreDir()) {
		if label != "" && rec.Labels[sessionLabel] != label {
			continue
		}
		terms = append(terms, rec)
	}
	out, err := json.Marshal(map[string]any{"terminals": terms})
	if err != nil {
		unexpected(append([]string{"ls"}, args...))
	}
	fmt.Println(string(out))
	return 0
}

// kill answers `hc kill <addr> --json` with the finished record, exit 0; a
// live recorded terminal's program is signalled and the answer waits for its
// supervisor to finish — the record marked finished, the exit note written
// and the supervisor's process itself gone — so the call never returns while
// the program may still run, as the real hc does. Every other kill argv is
// unplanned.
func kill(args []string) int {
	if !plannedTarget(args) {
		unexpected(append([]string{"kill"}, args...))
	}
	dir := coreDir()
	// A finished record is not a gone supervisor: it writes the record
	// before it exits, so kill waits for its exit whatever the state.
	if rec, ok := readRecord(dir, args[0]); ok {
		if rec.State == "live" {
			if rec.Fictional {
				// No program stands behind a fictional record: its end markers
				// go down at once, and the supervisor wait (nothing holds the
				// name's identity) answers immediately after.
				finishFictional(dir, rec)
			} else {
				signalRecordedChild(dir, args[0], rec.Pid)
			}
		}
		if !waitSupervisorFinished(dir, args[0]) {
			fmt.Fprintf(os.Stderr, "fakehc: kill %s: the supervisor did not finish the program within %s\n", args[0], supervisorFinishWait)
			return 1
		}
	}
	fmt.Println(fmt.Sprintf("{\"address\":%q,\"state\":\"finished\"}", args[0]))
	return 0
}

// remove answers `hc rm <addr> --json`: the record removed with exit 0, and
// exit 3 (not found) when the fake core holds no such terminal — the answer
// Close reads as "already gone", exactly as the stage-1 fake answered it. A
// live record leaves only once its supervisor finished AND its process
// exited — the program ended, the note down and the supervisor's hold on its
// identity released — so rm never removes the record out from under a live
// supervisor.
func remove(args []string) int {
	dir := coreDir()
	if dir == "" {
		notFound(append([]string{"rm"}, args...))
	}
	if _, err := os.Stat(recordPath(dir, args[0])); err != nil {
		notFound(append([]string{"rm"}, args...))
	}
	rec, hasRec := readRecord(dir, args[0])
	if hasRec {
		// A fictional record holds no supervisor identity: its removal never
		// waits (nothing can still run behind the name).
		if !rec.Fictional && !waitSupervisorFinished(dir, args[0]) {
			fmt.Fprintf(os.Stderr, "fakehc: rm %s: the supervisor did not finish the program within %s\n", args[0], supervisorFinishWait)
			return 1
		}
	}
	if err := os.Remove(recordPath(dir, args[0])); err != nil {
		unexpected(append([]string{"rm"}, args...))
	}
	if hasRec && rec.Fictional {
		// The registered name leaves its tombstone: a later get answers the
		// real hc's not-found for a removed terminal instead of the stage-1
		// live fallback (a name this core never registered keeps the fallback).
		writeTombstone(dir, args[0])
	}
	_ = os.Remove(launchPath(dir, args[0]))
	_ = os.Remove(supervisorPath(dir, args[0]))
	_ = os.Remove(supervisorIdentityPath(dir, args[0]))
	_ = os.Remove(supervisorLockPath(dir, args[0]))
	fmt.Println(fmt.Sprintf("{\"address\":%q,\"state\":\"finished\",\"removed\":true}", args[0]))
	return 0
}

// connect serves the JSON-RPC duplex channel `hc connect --json` opens: hello
// (generation 1) and terminal.run (the worker spawn registers its name
// fictionally; the wake child's run really starts under a supervisor); every
// other connect argv is unplanned.
func connect(args []string) int {
	if len(args) != 1 || args[0] != "--json" {
		unexpected(append([]string{"connect"}, args...))
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	out := bufio.NewWriter(os.Stdout)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.Number    `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fmt.Fprintln(out, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"fakehc: malformed request"}}`)
			out.Flush()
			continue
		}
		var reply string
		switch req.Method {
		case "hello":
			reply = `{"jsonrpc":"2.0","id":` + req.ID.String() + `,"result":{"generation":1}}`
		case "terminal.run":
			reply = terminalRun(req.ID, req.Params)
		default:
			fmt.Fprintf(os.Stderr, "fakehc: unexpected terminal.run-channel method %q\n", req.Method)
			reply = `{"jsonrpc":"2.0","id":` + req.ID.String() + `,"error":{"code":-32601,"message":"fakehc does not answer ` + req.Method + `"}}`
		}
		fmt.Fprintln(out, reply)
		out.Flush()
	}
	return 0
}

// runParams is the subset of the terminal.run params the fake reads; the
// client sends exactly these names (internal/hc runParams).
type runParams struct {
	Argv          []string          `json:"argv"`
	Caller        string            `json:"caller"`
	Cwd           string            `json:"cwd"`
	Env           map[string]string `json:"env"`
	Labels        map[string]string `json:"labels"`
	Name          string            `json:"name"`
	NoNotify      bool              `json:"no_notify"`
	OutliveParent bool              `json:"outlive_parent"`
}

// terminalRun answers one terminal.run request. The worker spawn (the
// outlive_parent-true zero value of the spawn request) keeps the stage-1
// fiction — no terminal is started — and registers the name as a fictional
// live record, so the core allocates names the way the real one does: a
// second run of a taken name answers hc's name_taken error. A run that ends
// with the caller and notifies it — the wake child's wire shape — really
// starts under a detached supervisor and records the terminal.
func terminalRun(id json.Number, params map[string]any) string {
	var p runParams
	if raw, err := json.Marshal(params); err == nil {
		_ = json.Unmarshal(raw, &p)
	}
	name := p.Name
	if name == "" {
		name = "fake-terminal"
	}
	address := func() string {
		res, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.Number(id.String()),
			"result":  map[string]any{"address": name},
		})
		return string(res)
	}
	rpcError := func(code int, message, kind string) string {
		res, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      json.Number(id.String()),
			"error": map[string]any{
				"code":    code,
				"message": message,
				"data":    map[string]any{"kind": kind},
			},
		})
		return string(res)
	}
	if p.OutliveParent {
		// The spawn shape: with FAKEHC_REGISTER_SPAWNS (the system trial's
		// knob — the stage where the core allocates worker names across two
		// callers) the name is registered: a taken live name answers
		// name_taken, the conflict soho's suffix rename reads, and no program,
		// supervisor or capture file ever stands behind the record. Without
		// the knob, or with no core directory, the spawn keeps the stage-1
		// stateless answer.
		// The reopen trial's failure injection (FAKEHC_FAIL_REOPEN_SPAWN,
		// set on the reopen invocation alone): the replacement's worker
		// spawn is refused before any record changes, so cmdReopen's
		// spawn half fails after its release half completed — the SOH-857
		// boundary the model holds. The knob never touches a wake-shaped
		// run.
		if os.Getenv("FAKEHC_FAIL_REOPEN_SPAWN") != "" {
			return rpcError(-32000, "fakehc refuses the worker spawn (FAKEHC_FAIL_REOPEN_SPAWN)", "fakehc-spawn-failed")
		}
		if coreDir() == "" || os.Getenv("FAKEHC_REGISTER_SPAWNS") == "" {
			return address()
		}
		dir := coreDir()
		if rec, ok := readRecord(dir, name); ok && rec.State == "live" {
			return rpcError(-32000, "terminal name '"+name+"' is taken by a live terminal", "name_taken")
		}
		if len(p.Argv) == 0 || p.Argv[0] == "" {
			return rpcError(-32602, "terminal.run carries no program", "fakehc-invalid-run")
		}
		if err := os.MkdirAll(filepath.Join(dir, "terminals"), 0o700); err != nil {
			return rpcError(-32603, "fakehc cannot create its core directory: "+err.Error(), "fakehc-launch")
		}
		// A re-registered name is a live terminal again, never a removed one.
		clearTombstone(dir, name)
		writeRecord(dir, record{
			Address: name, Name: name, State: "live",
			Status: map[string]string{"state": fictionalState(name)},
			Parent: p.Caller, Labels: p.Labels, Argv: p.Argv, Cwd: p.Cwd,
			Turn: 1, Fictional: true,
		})
		// The registration count per name (spawns/<name>): the terminal the
		// core allocated for the name, counted up per registration — the
		// reopen model reads it to match the replacement by name and a new
		// terminal (a re-registration is the replacement's own).
		bumpSpawnCount(dir, name)
		return address()
	}
	// A child that ends with its caller and notifies nobody is one line of a
	// brief's Hard verify: check. It really runs only for the verify model
	// (FAKEHC_RUN_CHILDREN); every other model keeps the stateless answer.
	if os.Getenv("FAKEHC_RUN_CHILDREN") == "" && (p.NoNotify || p.Env["SOHO_STATE_DIR"] == "") {
		return address()
	}
	dir := coreDir()
	if dir == "" {
		return rpcError(-32603, "fakehc has no FAKECORE_DIR; a wake-shaped terminal.run needs one", "fakehc-no-core-dir")
	}
	if os.Getenv("FAKEHC_RUN_CHILDREN") != "" {
		// Two waits may ask for one name at the same moment: the core gives it
		// to one of them, so the look and the record below are one step.
		release, err := core.LockPath(filepath.Join(dir, "allocate.lock"))
		if err != nil {
			return rpcError(-32603, "fakehc cannot allocate a name: "+err.Error(), "fakehc-launch")
		}
		defer release()
	}
	if rec, ok := readRecord(dir, name); ok && rec.State == "live" {
		return rpcError(-32000, "terminal name '"+name+"' is taken by a live terminal", "name_taken")
	}
	if len(p.Argv) == 0 || p.Argv[0] == "" {
		return rpcError(-32602, "terminal.run carries no program", "fakehc-invalid-run")
	}
	launch := map[string]any{
		"name": name, "argv": p.Argv, "cwd": p.Cwd, "env": p.Env,
		"caller": p.Caller, "labels": p.Labels,
	}
	data, err := json.Marshal(launch)
	if err != nil {
		return rpcError(-32603, "fakehc cannot encode the launch request: "+err.Error(), "fakehc-launch")
	}
	for _, d := range []string{"terminals", "notes", "launches"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return rpcError(-32603, "fakehc cannot create its core directory: "+err.Error(), "fakehc-launch")
		}
	}
	if err := os.WriteFile(launchPath(dir, name), data, 0o600); err != nil {
		return rpcError(-32603, "fakehc cannot write the launch request: "+err.Error(), "fakehc-launch")
	}
	self, err := os.Executable()
	if err != nil {
		return rpcError(-32603, "fakehc cannot resolve its own executable: "+err.Error(), "fakehc-launch")
	}
	cmd := exec.Command(self, "supervise", dir, name)
	// Detached into its own session where the platform has one: the connect
	// process is reaped about a second after the run answers, and the
	// supervisor must outlive it (Windows keeps the parent link; a child
	// there survives its parent's exit all the same).
	if attr := detachedAttr(); attr != nil {
		cmd.SysProcAttr = attr
	}
	if log := coreDir(); log != "" {
		f, err := os.OpenFile(filepath.Join(log, "supervise.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			cmd.Stdout = f
			cmd.Stderr = f
			defer f.Close()
		}
	}
	rec := record{
		Address: name, Name: name, State: "live",
		Status: map[string]string{"state": "working"},
		Parent: p.Caller, Labels: p.Labels, Argv: p.Argv, Cwd: p.Cwd,
		Turn: 1,
	}
	// The record goes down before the supervisor starts: the supervisor's
	// pid update always lands after it, never racing an overwrite, and the
	// record's pid stays 0 until the supervisor names the child it started.
	clearTombstone(dir, name)
	writeRecord(dir, rec)
	if err := cmd.Start(); err != nil {
		return rpcError(-32603, "fakehc cannot start its supervisor: "+err.Error(), "fakehc-launch")
	}
	// The supervisor's own pid rides in its sidecar: a closer kills the
	// child by the record and the supervisor by the sidecar, so neither
	// can outlive the trial through a stale pid.
	_ = os.WriteFile(supervisorPath(dir, name), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	return address()
}

// finishFictional ends one fictional record's markers at once: the finished
// record and its exit note (the kill answer's evidence), with no program,
// supervisor or lock behind them.
func finishFictional(dir string, rec record) {
	rec.State = "finished"
	rec.Status = map[string]string{"state": "finished"}
	writeRecord(dir, rec)
	noteData, _ := json.Marshal(map[string]any{"terminal": rec.Name, "caller": rec.Parent, "exit": 0})
	_ = os.MkdirAll(filepath.Join(dir, "notes"), 0o700)
	_ = os.WriteFile(notePath(dir, rec.Name), noteData, 0o600)
	exitData, _ := json.Marshal(map[string]any{"code": 0})
	_ = os.WriteFile(exitPath(dir, rec.Name), exitData, 0o600)
}

// sendGuardValues are the --if possible values the fake's help and schema
// both carry, so the client's chooseGuard proves "ready" (its first choice)
// and falls back to "idle".
var sendGuardValues = []string{"idle", "ready"}

// sendHelp is the `hc send --help` answer: the usage the real client prints,
// with the --if line carrying the fake's possible values (the parser probe
// reads exactly that line — internal/hc send_condition.go sendIfHelpValues).
const sendHelp = "Paste text into a terminal and press Enter (waits for a person's unfinished draft)\n" +
	"\n" +
	"Usage: hc send [OPTIONS] <TERMINAL> <TEXT>\n" +
	"\n" +
	"Arguments:\n" +
	"  <TERMINAL>  The terminal: `t7`, a name, or `machine/t7`\n" +
	"  <TEXT>      Pasted, then submitted with Enter\n" +
	"\n" +
	"Options:\n" +
	"      --force              Type even if the program is blocked (it may answer its dialog)\n" +
	"      --json               JSON output even in a terminal\n" +
	"      --if <STATUS>        Only type if the status is exactly this [possible values: idle, ready]\n" +
	"      --wait               Then wait for the turn this send started\n" +
	"      --timeout <TIMEOUT>  With wait: seconds before it checks in (default: config, else 180)\n" +
	"  -h, --help               Print help\n"

// schemaDoc is the `hc schema --json` answer: one complete OpenRPC document
// whose terminal.send if param resolves (through the components ref) to the
// fake's serving enum — the document the client's schemaIfEnum reads.
func schemaDoc() string {
	enum, _ := json.Marshal(sendGuardValues)
	return `{"openrpc":"1.3.2","info":{"title":"herdr-core","version":"0.1.20"},"components":{"schemas":{"SendResult":{"type":"object"},"IdleOrWorking":{"enum":` + string(enum) + `,"type":"string"}}},"methods":[{"name":"terminal.send","paramStructure":"by-name","params":[{"name":"caller","required":false,"schema":{"type":["string","null"]}},{"name":"force","required":false,"schema":{"default":false,"type":"boolean"}},{"name":"if","required":false,"schema":{"anyOf":[{"$ref":"#/components/schemas/IdleOrWorking"},{"type":"null"}]}},{"name":"terminal","required":true,"schema":{"type":"string"}},{"name":"text","required":true,"schema":{"type":"string"}},{"name":"timeout","required":false,"schema":{"format":"double","type":["number","null"]}},{"name":"wait","required":false,"schema":{"default":false,"type":"boolean"}}],"result":{"name":"result","schema":{"$ref":"#/components/schemas/SendResult"}}}]}`
}

// send answers the dispatch delivery argvs: `send --help` (the parser probe),
// the guarded `send --if <guard> --json -- <addr> <text>` and the unguarded
// `send --json -- <addr> <text>` (the done fallback and the queue shape).
// A delivery counts the address's turn up under the core directory and
// answers the SendResult record with started true, the immediate-arrival
// proof dispatch reads (internal/cli hcSendResult). Every other send argv —
// an unknown guard word, a missing --, a flag-shaped address — is unplanned.
func send(args []string) int {
	if len(args) == 1 && args[0] == "--help" {
		fmt.Print(sendHelp)
		return 0
	}
	switch {
	case len(args) == 6 && args[0] == "--if" && slices.Contains(sendGuardValues, args[1]) && args[2] == "--json" && args[3] == "--" && target(args[4]):
	case len(args) == 4 && args[0] == "--json" && args[1] == "--" && target(args[2]):
	default:
		unexpected(append([]string{"send"}, args...))
	}
	addr := args[len(args)-2]
	turn := nextTurn(addr)
	out, err := json.Marshal(map[string]any{"turn": turn, "started": true})
	if err != nil {
		unexpected(append([]string{"send"}, args...))
	}
	fmt.Println(string(out))
	return 0
}

// nextTurn reads, increments and persists one address's turn counter under
// the core directory (turns/<addr>); without a core directory the counter
// cannot persist, so every send answers turn 1.
func nextTurn(addr string) int {
	dir := coreDir()
	if dir == "" {
		return 1
	}
	path := filepath.Join(dir, "turns", addr)
	turn := 0
	if data, err := os.ReadFile(path); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && n > 0 {
			turn = n
		}
	}
	turn++
	if err := os.MkdirAll(filepath.Join(dir, "turns"), 0o700); err == nil {
		_ = os.WriteFile(path, []byte(strconv.Itoa(turn)+"\n"), 0o600)
	}
	return turn
}

// bumpSpawnCount counts one name's terminal registrations up under the core
// directory (spawns/<name>): every registered worker spawn is the core
// allocating a terminal for the name, so a re-registration after the first
// (a reopen replacement) reads as a second allocation. The write is best
// effort: a counter that cannot persist is not a launch failure.
func bumpSpawnCount(dir, name string) {
	path := filepath.Join(dir, "spawns", name)
	count := 1
	if data, err := os.ReadFile(path); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && n > 0 {
			count = n + 1
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "spawns"), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(count)+"\n"), 0o600)
}

// schema answers `hc schema --json`, the serving-enum probe of the guarded
// send; every other schema argv is unplanned.
func schema(args []string) int {
	if len(args) != 1 || args[0] != "--json" {
		unexpected(append([]string{"schema"}, args...))
	}
	fmt.Println(schemaDoc())
	return 0
}

// supervise runs one wake-shaped terminal.run program to its end: it holds
// the terminal's lock for its whole life — kill and rm answer only once this
// process is gone, by any path — starts the launch request's program as its
// own child, captures the output, and when the program ends writes the exit
// code and the note first and only then marks the record finished, so a
// finished record always has its evidence. The record's pid becomes the
// child's own once it has started.
func supervise(args []string) int {
	if len(args) != 2 || !target(args[1]) {
		unexpected(append([]string{"supervise"}, args...))
	}
	dir, name := args[0], args[1]
	// The identity comes first: the lock is held from the first instruction
	// to the last, so every exit path — clean, error or signal — releases it
	// only with the process itself.
	release, err := holdSupervisorLock(dir, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: cannot hold its lock for %q: %v\n", name, err)
		return 1
	}
	defer release()
	// The supervisor's own start identity goes down under its lock, before
	// anything else (SOH-874 review follow-up): the Tear host's close reads
	// it to prove that the sidecar pid really is the lock holder before it
	// signals the supervisor's process group — a reused pid reads another
	// start identity, so a stale sidecar never proves a foreign group.
	if err := writeSupervisorIdentity(dir, name); err != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: cannot record its identity for %q: %v\n", name, err)
		return 1
	}
	data, err := os.ReadFile(launchPath(dir, name))
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: no launch request for %q: %v\n", name, err)
		return 1
	}
	var launch struct {
		Name   string            `json:"name"`
		Argv   []string          `json:"argv"`
		Cwd    string            `json:"cwd"`
		Env    map[string]string `json:"env"`
		Caller string            `json:"caller"`
	}
	if err := json.Unmarshal(data, &launch); err != nil || len(launch.Argv) == 0 {
		fmt.Fprintf(os.Stderr, "fakehc supervise: unusable launch request for %q\n", name)
		return 1
	}
	env := os.Environ()
	for key, value := range launch.Env {
		env = append(env, key+"="+value)
	}
	// The child runs in a terminal of its own: its identity is the terminal
	// name, never the caller's (the real core gives every terminal its own).
	env = append(env, "HC_TERMINAL_ID="+name)
	cmd := exec.Command(launch.Argv[0], launch.Argv[1:]...)
	cmd.Dir = launch.Cwd
	cmd.Env = env
	out, err := os.Create(outputPaths(dir, name))
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: cannot capture %q output: %v\n", name, err)
		return 1
	}
	cmd.Stdout = out
	cmd.Stderr = out
	code := -1
	if started := cmd.Start(); started != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: cannot start %q: %v\n", name, started)
		_ = out.Close()
		exitData, _ := json.Marshal(map[string]any{"code": code})
		_ = os.WriteFile(exitPath(dir, name), exitData, 0o600)
		noteData, _ := json.Marshal(map[string]any{"terminal": name, "caller": launch.Caller, "exit": code})
		_ = os.WriteFile(notePath(dir, name), noteData, 0o600)
		return 1
	}
	// The record's pid becomes the child's own as soon as it has started,
	// with the child's process start identity beside it: a closer that
	// reads the record kills that one process generation, never only this
	// supervisor, and never a pid the kernel reused since.
	if rec, ok := readRecord(dir, name); ok && cmd.Process != nil {
		rec.Pid = cmd.Process.Pid
		if identity, _, live := platform.ProcStartIdentity(cmd.Process.Pid, platform.EnvFromOS()); live == platform.ProcRunning {
			rec.StartID = identity
		}
		writeRecord(dir, rec)
	}
	waitErr := cmd.Wait()
	_ = out.Close()
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if waitErr != nil {
		fmt.Fprintf(os.Stderr, "fakehc supervise: %q did not run cleanly: %v\n", name, waitErr)
	}
	// The exit code and the note go down before the record turns finished, so
	// a consumer that sees the finished record always finds its evidence.
	exitData, _ := json.Marshal(map[string]any{"code": code})
	_ = os.WriteFile(exitPath(dir, name), exitData, 0o600)
	noteData, _ := json.Marshal(map[string]any{"terminal": name, "caller": launch.Caller, "exit": code})
	_ = os.WriteFile(notePath(dir, name), noteData, 0o600)
	if rec, ok := readRecord(dir, name); ok && rec.State == "live" {
		rec.State = "finished"
		rec.Status = map[string]string{"state": "finished"}
		writeRecord(dir, rec)
	}
	// FAKEHC_EXIT_DELAY_MS (tests only) holds the supervisor alive after its
	// finished record and note, the window kill, rm and close must wait out.
	if ms, err := strconv.Atoi(os.Getenv("FAKEHC_EXIT_DELAY_MS")); err == nil && ms > 0 && ms <= 10000 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	return 0
}
