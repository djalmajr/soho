package wait

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/spawn/codexhooks"
	"github.com/djalmajr/soho/internal/spawn/cursorapproval"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/worktask"
)

const enterRetryLimit = 3

var uintPattern = regexp.MustCompile(`^[0-9]+$`)
var frictionLogFile string

// auditSettledEvidence is the wait's call of the settled evidence audit, a
// seam for the regression like the other injectable reads: SOH-541 keeps it
// behind the one parse of the report text.
var auditSettledEvidence = gittree.AuditSettledEvidenceReferences

// diskWarned keeps the disk-error warning to one line per state dir and
// agent within one process.
var diskWarned sync.Map

func SetFrictionLogFile(file string) { frictionLogFile = file }

func readWaitFile(sd, agent, name string) (string, bool) {
	data, err := platform.ReadTextFile(filepath.Join(sd, "wait", agent+"."+name))
	if err != nil {
		return "", false
	}
	return strings.TrimRight(data, "\n"), true
}

// SettledWithoutReport reports whether wait's own records still show the
// agent settled without a report: the settled-at marker waitFor writes when
// it reports settled-no-report (the settlement time and the screen hash it
// was observed with) is on disk, and a fresh state read taken right here
// shows the worker idle, done, gone or in error (SOH-547 F1). A blocked
// worker is left to the duplicate path, whose --resend hint works for it
// (SOH-554). The stable-screen
// sidecars are not consulted: every working poll rewrites that pair, so its
// age alone never decides a settlement. A state read that shows the worker
// working, and one that proves nothing (unavailable, unknown), keep the
// duplicate re-dispatch on its ordinary wait_status=duplicate path.
func SettledWithoutReport(sd, agent string, env platform.Env) bool {
	raw, ok := readWaitFile(sd, agent, "settled-at")
	if !ok {
		return false
	}
	parts := strings.Fields(raw)
	if len(parts) != 2 || !uintPattern.MatchString(parts[0]) || parts[0] == "0" || !uintPattern.MatchString(parts[1]) {
		return false
	}
	switch readState(backend.New(env), agent).State {
	case "idle", "done", "gone", "error":
		return true
	default:
		return false
	}
}

// submitFailureState uses the confined metadata reader for both command and
// inspection paths. A malformed or unsafe marker cannot authorize completion.
func submitFailureState(sd, agent string, source *core.SessionSource) string {
	if source == nil {
		_, err := os.Lstat(filepath.Join(sd, "wait", agent+".submit-failed"))
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if err != nil {
			return "unknown"
		}
		var openErr error
		source, openErr = core.OpenSessionSource(filepath.Dir(sd), filepath.Base(sd), "")
		if openErr != nil {
			return "unknown"
		}
		defer source.Close()
	}
	raw, err := source.ReadMetadata("wait", agent+".submit-failed")
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return "unknown"
	}
	parts := strings.SplitN(strings.TrimSuffix(raw, "\n"), " ", 3)
	if len(parts) != 3 || parts[2] == "" || strings.ContainsAny(parts[2], "\r\n") {
		return "unknown"
	}
	if epoch, err := strconv.ParseInt(parts[0], 10, 64); err != nil || epoch <= 0 {
		return "unknown"
	}
	if hash, err := hex.DecodeString(parts[1]); err != nil || len(hash) != sha256.Size {
		return "unknown"
	}
	pointerRaw, err := source.ReadMetadata("task-report-" + agent + ".json")
	current := "-"
	if err == nil {
		pointer := taskreport.ParseTaskReportPointer([]byte(pointerRaw))
		if pointer == nil {
			return "unknown"
		}
		value, _ := pointer.Get("task_report")
		current, _ = value.(string)
		if current == "" {
			current = "-"
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "unknown"
	}
	if parts[2] == current {
		return "not-received"
	}
	return ""
}

func writeWaitFile(sd, agent, name, value string) {
	// One rename: wait and status read the file in a loop, and a plain write
	// would show them an empty or mixed value.
	if err := platform.AtomicWrite(filepath.Join(sd, "wait", agent+"."+name), value); err != nil {
		panic(err)
	}
}

func removeWaitFile(sd, agent, name string) { _ = os.Remove(filepath.Join(sd, "wait", agent+"."+name)) }

// reportNonEmpty is the settlement metadata decision: the anchored report
// stat, so a nested pointer whose final entry was replaced for a link (or
// that classification refuses) reads as the ordinary absence here and no
// marker-clearing or done transition runs on the linked target. Flat and
// scratch paths keep the ordinary stat through core.StatReport.
func reportNonEmpty(sd, agent, file string) bool {
	if file == "" {
		return false
	}
	info, err := core.StatReport(sd, agent, file)
	return err == nil && info.Size() > 0
}

func CksumField(value string) uint32 {
	data := []byte(value)
	n := uint64(len(data))
	for {
		data = append(data, byte(n))
		n >>= 8
		if n == 0 {
			break
		}
	}
	crc := uint32(0)
	for _, b := range data {
		crc ^= uint32(b) << 24
		for i := 0; i < 8; i++ {
			if crc&0x80000000 != 0 {
				crc = (crc << 1) ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return ^crc
}

func NormalizeScreen(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	digitRuns := regexp.MustCompile(`[0-9]+`).ReplaceAllString(value, "#")
	progress := regexp.MustCompile(`[\x{2800}-\x{28ff}\x{25d0}-\x{25d3}\x{2588}\x{258c}\x{2590}\x{2591}]`)
	return progress.ReplaceAllString(digitRuns, "*")
}

// ActivityAgeSeconds reports the age, in seconds, of the last observed
// visible-screen change and whether the visible screen changed since the
// last probe's recorded hash (stuck-hash). The age is nil when nothing
// proves it: no recorded hash, a failed (empty) screen read, a recorded
// empty-screen hash, or a missing or invalid activity-at. A different
// screen only proves movement since the last probe, never an age: it
// returns a nil age with changed true.
func ActivityAgeSeconds(sd, agent, screen string, now int64) (*int64, bool) {
	hashRaw, ok := readWaitFile(sd, agent, "stuck-hash")
	at, valid := positiveWaitInt(sd, agent, "activity-at")
	return activityAgeFrom(hashRaw, ok, screen, at, valid, now)
}

// activityAgeFrom is the shared activity computation the ordinary wait
// file reads and the inspection's confined source reads both feed: the
// recorded stuck-hash versus the current screen hash and the recorded
// activity age, exactly as ActivityAgeSeconds has always decided it.
func activityAgeFrom(hashRaw string, hashOK bool, screen string, at int64, atOK bool, now int64) (*int64, bool) {
	if !hashOK || strings.TrimSpace(hashRaw) == "" || strings.TrimSpace(screen) == "" || strings.TrimSpace(hashRaw) == strconv.FormatUint(uint64(CksumField(NormalizeScreen(""))), 10) {
		return nil, false
	}
	if strconv.FormatUint(uint64(CksumField(NormalizeScreen(screen))), 10) != strings.TrimSpace(hashRaw) {
		return nil, true
	}
	if !atOK {
		return nil, false
	}
	age := now - at
	return &age, false
}

// activityChangeCeiling is how long ago, at most, a screen that changed since
// the last probe changed: the time since that probe (probe-at, else
// stuck-since). It decides a checkpoint; it is never published as an age.
func activityChangeCeiling(sd, agent string, now int64) *int64 {
	since, valid := positiveWaitInt(sd, agent, "probe-at")
	if !valid {
		since, valid = positiveWaitInt(sd, agent, "stuck-since")
	}
	if !valid {
		return nil
	}
	ceiling := now - since
	return &ceiling
}

func positiveWaitInt(sd, agent, name string) (int64, bool) {
	raw, ok := readWaitFile(sd, agent, name)
	if !ok {
		return 0, false
	}
	return parseWaitInt(raw)
}

func NormalizeApproveScreen(value string) string { return NormalizeScreen(value) }

func WaitRank(code int) int {
	switch code {
	case 10:
		return 9
	case 2:
		// A refused dispatch (SOH-703): just below the actionable
		// collaboration code 10, above every other settled code, so a
		// multi-agent wait exits 2 when one agent is refused and none
		// is actionable.
		return 8
	case 4:
		return 7
	case 11:
		return 6
	case 14:
		return 5
	case 15:
		return 4
	case HardVerifyExit:
		// A done report whose Hard verify: check did not pass (SOH-944):
		// just above a blocked worker.
		return 3
	case 7:
		return 2
	case 6:
		return 1
	default:
		return 0
	}
}

// refusedRecord mirrors the on-disk shape internal/dispatch/refused.go
// writes (`<sd>/refused/<agent>.json`). This package cannot import
// dispatch (dispatch imports wait), so wait reads the same file itself;
// the two readers must stay in sync with that one format. The record is
// live only while the task report pointer's `current` still equals
// prior_current; a malformed, missing or superseded record is absent.
type refusedRecord struct {
	Version      int    `json:"version"`
	At           string `json:"at"`
	Brief        string `json:"brief"`
	Message      string `json:"message"`
	PriorCurrent string `json:"prior_current"`
}

func liveRefusal(sd, agent string) *refusedRecord {
	if !ValidAgentName(agent) {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(sd, "refused", agent+".json"))
	if err != nil {
		return nil
	}
	var record refusedRecord
	if err := json.Unmarshal(data, &record); err != nil || record.Version != 1 {
		return nil
	}
	current := ""
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		if value, ok := pointer.Get("current"); ok {
			if text, ok := value.(string); ok {
				current = text
			}
		}
	}
	if current != record.PriorCurrent {
		return nil
	}
	return &record
}

// refusedLine is the one JSON line a refused dispatch prints from wait
// and wait --wake (SOH-703 decision 5/6).
func refusedLine(agent string, record *refusedRecord) *jsonjs.Object {
	return jsonjs.O("agent", agent, "status", "refused", "brief", record.Brief, "cause", record.Message, "next", "nothing was sent; resolve the cause and run soho dispatch again")
}

func PollIntervalMs(env platform.Env) int {
	raw := env.Get("SOHO_WAIT_POLL_MS")
	if !uintPattern.MatchString(raw) {
		return 3000
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 3000 {
		return 3000
	}
	return n
}

func markerEpoch(marker string, fallback int64) int64 {
	parts := strings.Fields(marker)
	if len(parts) == 0 || !uintPattern.MatchString(parts[0]) {
		return fallback
	}
	n, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return fallback
	}
	return n
}

func promptWindow(ctx *core.Config, env platform.Env) int64 {
	raw := core.Cfg(ctx, "prompt_check_seconds", "15", env)
	if !uintPattern.MatchString(raw) {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func sendWarning(message string) { core.Warn(message, frictionLogFile, "wait") }

// stateProbe is the wait-side projection of a terminal state read: the
// reported state, the unavailable cause, the reported status message and
// the rendered state_change_seq ("" when the read carries none).
type stateProbe struct {
	State                    string
	Cause                    string
	Msg                      string
	Seq                      string
	legacyWorkingClaudeReply string
}

// readScreen runs the agent's screen read through the transport with the
// exact agent read call (source and optional lines, the adapter's fixed
// timeout, its not-idle fallback) and reports whether it succeeded; a
// failed read returns "" like before.
func readScreen(svc transport.Services, agent, source string, lines *int) (string, bool) {
	rep := svc.Runtime.Read(context.Background(), transport.Target{ID: agent}, transport.Read{Source: source, Lines: lines}, transport.Call{})
	return rep.Value, rep.Err == nil
}

// readState runs the agent's state read through the transport with the same
// call herdr.AgentState made (agent get under the adapter's default retry
// pauses) and projects the reported state, the unavailable cause and the
// rendered state_change_seq.
func readState(svc transport.Services, agent string) stateProbe {
	rep := svc.Runtime.Get(context.Background(), transport.Target{ID: agent}, transport.Call{Timeout: herdr.Timeout})
	cause := ""
	if rep.Err != nil {
		cause = rep.Err.Message
	}
	return stateProbe{State: rep.Value.State, Cause: cause, Msg: rep.Value.Msg, Seq: seqText(rep.Value.Sequence), legacyWorkingClaudeReply: rep.Value.LegacyWorkingClaudeReply}
}

// seqText renders the transported state_change_seq as jsString rendered the
// value herdr.AgentState returned: an int64 in decimal, and a larger
// integral value in plain decimal notation, never the exponent form JSON
// gives it (1e21 is 1000000000000000000000), so a persisted marker keeps
// matching an unchanged sequence.
func seqText(raw json.RawMessage) string {
	s := string(raw)
	if s == "" {
		return ""
	}
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return s
	}
	if _, err := strconv.ParseUint(s, 10, 64); err == nil {
		// An unsigned sequence above int64 (an hc turn) keeps its exact
		// digits, as dispatch's seqRender writes it.
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return jsString(f)
}

// sendAgentKey sends one raw key to the agent through the transport's
// agent channel with the adapter's exact send-keys call and fixed timeout.
func sendAgentKey(svc transport.Services, agent, key string) bool {
	return svc.Runtime.Keys(context.Background(), transport.Target{ID: agent}, key, false, transport.Call{}).Value
}

// Retired worker kinds take no approval, trust or retry input any more:
// the guard blocks every wait consumer that would type a key, whatever the
// screen shows. Observation (reads, captures, the blocked verdict) stays
// allowed; the operator migrates the row with reopen --kind <active kind>.
func retiredWorkerBlocked(sd, agent string) bool {
	retired := agentexec.RetiredKind(rosterKind(sd, agent))
	if retired == "" {
		return false
	}
	sendWarning(fmt.Sprintf("agent '%s' runs the retired worker kind '%s'; no input is sent — release it with --close or reopen it with an active kind (see: soho kinds)", agent, retired))
	return true
}

func TryAutoApprove(sd, agent string, ctx *core.Config, env platform.Env) bool {
	return tryAutoApprove(sd, agent, ctx, env, sendWarning)
}

func tryAutoApprove(sd, agent string, ctx *core.Config, env platform.Env, warnLimit func(string)) bool {
	svc := backend.New(env)
	if core.CfgDefault(ctx, "auto_approve", env) != "on" {
		return false
	}
	maxRaw := core.Cfg(ctx, "max_auto_approvals", "20", env)
	max, err := strconv.Atoi(maxRaw)
	if err != nil {
		max = 0
	}
	n := 0
	if raw, ok := readWaitFile(sd, agent, "approvals"); ok {
		trimmed := strings.TrimSpace(raw)
		if !uintPattern.MatchString(trimmed) {
			n = math.MaxInt32
		} else if parsed, e := strconv.Atoi(trimmed); e == nil {
			n = parsed
		} else {
			n = math.MaxInt32
		}
	}
	if n >= max {
		warnLimit(fmt.Sprintf("auto_approve: %s reached max_auto_approvals=%s; leaving it blocked", agent, maxRaw))
		return false
	}
	line := strings.Split(core.RosterLine(sd, agent), "\t")
	kind := ""
	if len(line) > 2 {
		kind = line[2]
	}
	if retiredWorkerBlocked(sd, agent) {
		return false
	}
	key := "enter"
	if kind == "codex" {
		key = "y"
	}
	if !sendAgentKey(svc, agent, key) {
		return false
	}
	next := n + 1
	writeWaitFile(sd, agent, "approvals", fmt.Sprintf("%d\n", next))
	log, err := os.OpenFile(filepath.Join(sd, "wait", agent+".approvals.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err == nil {
		_, _ = fmt.Fprintf(log, "%s auto-approved dialog #%d\n", core.NowStamp(platform.Now()), next)
		_ = log.Close()
	}
	sendWarning(fmt.Sprintf("auto_approve: answered dialog #%d for '%s' with its default option", next, agent))
	removeWaitFile(sd, agent, "blocked")
	return true
}

func retryNotReceived(sd, agent, marker string, ctx *core.Config, env platform.Env, svc transport.Services) string {
	window := promptWindow(ctx, env)
	lastEpoch := markerEpoch(marker, 0)
	attempts := 0
	if retryRaw, ok := readWaitFile(sd, agent, "enter-retry"); ok {
		parts := strings.Fields(strings.TrimSpace(retryRaw))
		if len(parts) != 2 || !uintPattern.MatchString(parts[0]) || !uintPattern.MatchString(parts[1]) {
			return "not-received"
		}
		attempts, _ = strconv.Atoi(parts[0])
		lastEpoch, _ = strconv.ParseInt(parts[1], 10, 64)
	}
	now := platform.Now().Unix()
	screen, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
	if retiredWorkerBlocked(sd, agent) {
		return "blocked"
	}
	// The retry Enter needs the same composer proof as the dispatch: a
	// recognized composer (the roster kind) holding the stored composed
	// path, and no known trust/approval/question UI. A missing
	// identity/path or an unrecognized screen keeps the delivery uncertain
	// without keys — the marker stays, and only positive evidence settles
	// it.
	inInput := inputRegionHolds(rosterKind(sd, agent), screen, QueuedPromptPath(marker, sd, agent))
	if !inInput {
		return "not-received"
	}
	if now-lastEpoch < window {
		return "working"
	}
	if attempts < enterRetryLimit && provider.DialogUI(rosterKind(sd, agent), screen) == "" {
		next := attempts + 1
		writeWaitFile(sd, agent, "enter-retry", fmt.Sprintf("%d %d\n", next, now))
		if sendAgentKey(svc, agent, "enter") {
			sendWarning(fmt.Sprintf("prompt to '%s' was still in its input box; sent Enter again (%d of %d)", agent, next, enterRetryLimit))
			return "working"
		}
		// A failed transport call still consumes the bounded attempt and
		// starts its retry interval; it does not prove that a key landed.
		sendWarning(fmt.Sprintf("prompt to '%s' was still in its input box; Enter retry %d of %d did not send", agent, next, enterRetryLimit))
		return "working"
	}
	return "not-received"
}

func intPtr(value int) *int { return &value }

// inputRegionHolds reports whether the screen authorizes a retry Enter for
// the stored composed path: a recognized composer (the roster kind) holding
// the exact path, and no known trust/approval/question UI. A missing
// identity/path, an unknown kind, or an unrecognized screen is not positive
// proof — the delivery keeps uncertain without keys.
func inputRegionHolds(kind, screen, composed string) bool {
	if composed == "" || provider.DialogUI(kind, screen) != "" {
		return false
	}
	region, recognized := provider.ComposerRegion(kind, screen)
	return recognized && provider.ComposerHoldsPathFor(kind, region, composed)
}

// rosterKind reports the agent's provider kind from the roster (field 2),
// or "" when the roster does not say.
func rosterKind(sd, agent string) string {
	return field(strings.Split(core.RosterLine(sd, agent), "\t"), 2)
}

func reportIdentity(report string, info os.FileInfo) string {
	return fmt.Sprintf("%d\t%d\t%s", info.Size(), info.ModTime().UnixNano(), strconv.Quote(report))
}

func reportStableAt(sd, agent, identity string) (int64, bool) {
	raw, ok := readWaitFile(sd, agent, "report-stable-at")
	parts := strings.SplitN(raw, "\t", 2)
	if !ok || len(parts) != 2 || parts[1] != identity || !uintPattern.MatchString(parts[0]) {
		return 0, false
	}
	at, err := strconv.ParseInt(parts[0], 10, 64)
	return at, err == nil && at > 0
}

// reportAgentState checks report completion for wait and blocking dispatch.
// Failed or missing panes preserve the report's authority. atomicFinal is
// the caller's pre-computed GH-565 fast-path verdict (atomicAssignedReport):
// a pane still reporting working then settles at once, on the same done
// side effects as every other final report.
func reportAgentState(sd, agent, report string, ctx *core.Config, svc transport.Services, env platform.Env, stable bool, identity string, atomicFinal bool) string {
	max := reportWorkingMax(ctx, env)
	done := func() string {
		if !core.Nowrite(env) {
			removeWaitFile(sd, agent, "report-stable-at")
			removeWaitFile(sd, agent, "report-files-held")
			writeWaitFile(sd, agent, "report-settled", identity+"\n")
		}
		return "done"
	}
	at, hasTimer := reportStableAt(sd, agent, identity)
	settled, _ := readWaitFile(sd, agent, "report-settled")
	if settled != identity && !core.Nowrite(env) {
		removeWaitFile(sd, agent, "report-settled")
	}
	final, _ := readWaitFile(sd, agent, "report-working-final")
	if final != identity {
		if !core.Nowrite(env) {
			removeWaitFile(sd, agent, "report-working-final")
		}
	} else {
		return done()
	}
	if !hasTimer && !core.Nowrite(env) {
		removeWaitFile(sd, agent, "report-stable-at")
		removeWaitFile(sd, agent, "report-files-held")
	}
	if max == 0 {
		return done()
	}
	st := readState(svc, agent)
	state := st.State
	if env.Get("SOHO_TRANSPORT") == "hc" && state == "error" {
		// An hc error ends the turn as done does: with the report written,
		// the report decides.
		state = "done"
	}
	switch state {
	case "gone", "unavailable":
		return done()
	case "idle", "done":
		if settled == identity {
			return done()
		}
		newer := reportFilesAfter(sd, agent, report, env)
		if len(newer) == 0 {
			return done()
		}
		now := platform.Now().Unix()
		if hasTimer && now-at > max {
			if !core.Nowrite(env) {
				writeWaitFile(sd, agent, "report-working-final", identity+"\n")
			}
			fmt.Fprintf(platform.Stderr, "soho: wait: '%s' kept changing files after its report for %ds; treating the report as final\n", agent, now-at)
			return done()
		}
		if !core.Nowrite(env) {
			if !hasTimer {
				writeWaitFile(sd, agent, "report-stable-at", strconv.FormatInt(now, 10)+"\t"+identity+"\n")
			}
			held, _ := readWaitFile(sd, agent, "report-files-held")
			if held != identity {
				fmt.Fprintf(platform.Stderr, "soho: wait: '%s' changed files after writing its report (%s, %d in total); waiting for it to finish\n", agent, newer[0], len(newer))
				writeWaitFile(sd, agent, "report-files-held", identity+"\n")
			}
		}
	case "working":
		if atomicFinal {
			// Keep status consistent with wait while the pane works.
			if !core.Nowrite(env) {
				writeWaitFile(sd, agent, "report-working-final", identity+"\n")
			}
			return done()
		}
		if !stable && !hasTimer {
			return "pending"
		}
		now := platform.Now().Unix()
		if !hasTimer {
			if !core.Nowrite(env) {
				writeWaitFile(sd, agent, "report-stable-at", strconv.FormatInt(now, 10)+"\t"+identity+"\n")
			}
		} else if limit, complete := reportWorkingFinalLimit(sd, agent, report, ctx, env, max, now-at); now-at > limit {
			if !core.Nowrite(env) {
				writeWaitFile(sd, agent, "report-working-final", identity+"\n")
			}
			fmt.Fprintf(platform.Stderr, reportWorkingFinalLine(complete), agent, now-at)
			return done()
		}
	}
	return "pending"
}

func ProbeAgent(sd, agent, report string, ctx *core.Config, env platform.Env) string {
	state, _ := ProbeAgentApproval(sd, agent, report, ctx, env)
	return state
}

// ProbeAgentApproval is the per-observation entry point: it returns the state
// and, only for an exact positive approval fact, the addititve allowlisted
// category. Legacy ProbeAgent callers keep the previous state-only contract.
func ProbeAgentApproval(sd, agent, report string, ctx *core.Config, env platform.Env) (string, string) {
	sample := &probeScreen{}
	state := probeAgent(sd, agent, report, ctx, backend.New(env), env, sample)
	return state, sample.approval
}

// claudeStreamWorker identifies a working observation from raw Herdr metadata.
type claudeStreamWorker struct {
	pane, session, sequence string
}

func claudeStreamIdentity(raw, agent, pane, sequence string) claudeStreamWorker {
	if raw == "" || pane == "" || !uintPattern.MatchString(sequence) {
		return claudeStreamWorker{}
	}
	var record struct {
		Error  json.RawMessage
		Result struct {
			Agent struct {
				Name     string          `json:"name"`
				Pane     string          `json:"pane_id"`
				Kind     string          `json:"agent"`
				State    string          `json:"agent_status"`
				Sequence json.RawMessage `json:"state_change_seq"`
				Session  struct {
					Kind  string `json:"kind"`
					Value string `json:"value"`
				} `json:"agent_session"`
			}
		}
	}
	if json.Unmarshal([]byte(raw), &record) != nil || len(record.Error) != 0 {
		return claudeStreamWorker{}
	}
	worker := record.Result.Agent
	if worker.Name != agent || worker.Pane != pane || worker.Kind != "claude" || worker.State != "working" ||
		string(worker.Sequence) != sequence || worker.Session.Kind != "id" || strings.TrimSpace(worker.Session.Value) == "" {
		return claudeStreamWorker{}
	}
	return claudeStreamWorker{pane: pane, session: worker.Session.Value, sequence: sequence}
}

func confirmClaudeStreamWorker(svc transport.Services, agent string, worker claudeStreamWorker) bool {
	reply := svc.Legacy.AgentGetRaw(context.Background(), transport.Target{ID: agent}, transport.Call{Timeout: herdr.Timeout})
	return reply.Valid && reply.Err == nil && claudeStreamIdentity(reply.Value, agent, worker.pane, worker.sequence) == worker
}

// claudeStreamProbe is kept only for consecutive polls of one wait invocation.
// An error already on screen could be old. A clean frame must first be seen,
// then extended with the error, and the resulting full frame must repeat.
type claudeStreamProbe struct {
	worker    claudeStreamWorker
	rosterRow string
	report    string
	size      int
	frame     [sha256.Size]byte
	candidate bool
}

func (previous claudeStreamProbe) observe(worker claudeStreamWorker, row, report, frame string) (claudeStreamProbe, string) {
	frame = strings.TrimRight(strings.ReplaceAll(frame, "\r\n", "\n"), "\n \t")
	if frame == "" {
		return claudeStreamProbe{}, ""
	}
	next := claudeStreamProbe{worker: worker, rosterRow: row, report: report, size: len(frame), frame: sha256.Sum256([]byte(frame))}
	history, cause := provider.ClaudeStreamStop(frame)
	if cause == "" {
		if strings.Contains(text.ASCIILower(frame), "the response stopped arriving") {
			return claudeStreamProbe{}, ""
		}
		return next, ""
	}
	if previous.worker != worker || previous.rosterRow != row || previous.report != report {
		return claudeStreamProbe{}, ""
	}
	if previous.candidate && previous.frame == next.frame {
		return claudeStreamProbe{}, cause
	}
	if !previous.candidate && previous.size == len(history) && sha256.Sum256([]byte(history)) == previous.frame {
		next.candidate = true
		return next, ""
	}
	return claudeStreamProbe{}, ""
}

type probeScreen struct {
	frames        []string
	read          bool
	nativeWorking bool
	claudeStream  claudeStreamProbe
	approval      string
	// The wait loop holds the warnings of a block until it announces it.
	holdBlocked     bool
	blockedWarnings []string
}

// waitStartupStop uses the quota viewport as a cheap first check. On
// legacy Herdr, confirm a possible stop on the complete visible capture.
func waitStartupStop(sd, agent, kind, state string, frame transport.Reply[string], svc transport.Services, native bool) *provider.Detection {
	screen, ok := provider.StartupStopScreen(frame, native)
	if !ok {
		return nil
	}
	d := provider.StartupProviderStop(kind, state, screen)
	if d != nil && !native {
		screen, ok = readScreen(svc, agent, "visible", nil)
		if !ok {
			return nil
		}
		d = provider.StartupProviderStop(kind, state, screen)
	}
	if d != nil {
		// A frame shown on a working poll is already observed. Keep the
		// existing screen hash as the comparison without storing its text.
		previous, _ := readWaitFile(sd, agent, "stuck-hash")
		current := strconv.FormatUint(uint64(CksumField(NormalizeScreen(screen))), 10)
		if strings.TrimSpace(previous) == current {
			return nil
		}
	}
	return d
}

func probeAgent(sd, agent, report string, ctx *core.Config, svc transport.Services, env platform.Env, sample *probeScreen) string {
	var previousClaudeStream claudeStreamProbe
	if sample != nil {
		previousClaudeStream = sample.claudeStream
		sample.claudeStream = claudeStreamProbe{}
	}
	capture := func(text string, ok bool) string {
		if sample != nil {
			sample.read = true
			if ok {
				sample.frames = append(sample.frames, text)
			}
		}
		return text
	}
	grace, _ := strconv.ParseFloat(core.Cfg(ctx, "settled_grace", "45", env), 64)
	if reportNonEmpty(sd, agent, report) {
		// SOH-560: the settlement metadata is the anchored stat, not a plain
		// pathname reopen: an entry replaced for a link after the
		// classification above keeps the pass pending instead of settling the
		// settled branch on the linked target's size and identity.
		info, statErr := core.StatReport(sd, agent, report)
		if statErr != nil || info == nil || info.Size() == 0 {
			return "pending"
		}
		removeWaitFile(sd, agent, "queued")
		removeWaitFile(sd, agent, "not-received")
		removeWaitFile(sd, agent, "enter-retry")
		size := strconv.FormatInt(info.Size(), 10)
		prev, ok := readWaitFile(sd, agent, "size")
		writeWaitFile(sd, agent, "size", wcSize(info.Size())+"\n")
		identity := reportIdentity(report, info)
		_, hasTimer := reportStableAt(sd, agent, identity)
		final, _ := readWaitFile(sd, agent, "report-working-final")
		settled, _ := readWaitFile(sd, agent, "report-settled")
		// GH-565: the atomic fast path decides on the first poll that finds
		// the exact assigned report complete, without the size-stability
		// pair the grace path needs.
		atomicFinal := atomicAssignedReport(sd, agent, report, env)
		if atomicFinal || (ok && strings.TrimSpace(prev) == size) || hasTimer || final == identity || settled == identity {
			clearBlockedState(sd, agent)
			return reportAgentState(sd, agent, report, ctx, svc, env, true, identity, atomicFinal)
		}
		removeWaitFile(sd, agent, "report-stable-at")
		removeWaitFile(sd, agent, "report-working-final")
		removeWaitFile(sd, agent, "report-files-held")
		removeWaitFile(sd, agent, "report-settled")
		return "pending"
	}
	removeWaitFile(sd, agent, "report-stable-at")
	removeWaitFile(sd, agent, "report-working-final")
	removeWaitFile(sd, agent, "report-files-held")
	removeWaitFile(sd, agent, "report-settled")
	st := readState(svc, agent)
	nrFile := filepath.Join(sd, "wait", agent+".not-received")
	queuedFile := filepath.Join(sd, "wait", agent+".queued")
	retryFile := filepath.Join(sd, "wait", agent+".enter-retry")
	if st.State == "gone" {
		clearBlockedState(sd, agent)
		_ = os.Remove(queuedFile)
		_ = os.Remove(retryFile)
		return "gone"
	}
	if st.State == "unavailable" {
		clearBlockedState(sd, agent)
		return "unavailable\t" + st.Cause
	}
	// DJA-605 amendment: under hc an `error` state word is the assistant's
	// own error report, and wait maps it to the existing provider-error
	// path — the cause is the hc status message when the terminal record
	// carries one — so the orchestrator sees it instead of a quiet
	// no-report-yet. The finished-report early return above decides first,
	// so a report still wins; the herdr path never reports an `error`
	// word, and the guard keeps it that way.
	if env.Get("SOHO_TRANSPORT") == "hc" && st.State == "error" {
		// The message is the assistant's own text: redacted and made one
		// printable line, as every other provider cause is, before it
		// reaches the marker, the JSON, the warning and the friction log.
		cause := text.SanitizeCause(text.RedactSecrets(st.Msg))
		if cause == "" {
			cause = "the assistant reported an error"
		}
		cause = appendMissingKeyHint(cause, text.RedactSecrets(st.Msg), loginShellAdvice(core.RosterLine(sd, agent), ctx, env))
		writeWaitFile(sd, agent, "provider-cause", cause+"\n")
		clearBlockedState(sd, agent)
		return "provider-error"
	}
	// The cursor/Windows startup guard (issue #59): the verified workspace
	// trust dialog takes no approval key — not the auto-approve default and
	// not the not-received Enter retry — whatever herdr classifies the
	// state (native idle or blocked). It sits after the authoritative
	// finished-report early return and the gone/unavailable handling, and
	// before the not-received Enter retry and the blocked-branch auto
	// approve; it returns the existing blocked result (the wait prints the
	// dialog and exits 7). A launch-only or blank screen does not block the
	// wait: the guard acts only on the active dialog, so no TUI banner is
	// demanded and ordinary in-progress output is never inferred away.
	probeRow := core.RosterLine(sd, agent)
	probeFields := strings.Split(probeRow, "\t")
	probeKind := field(probeFields, 2)
	if startup.Enabled(probeKind) {
		cursorScreen, cursorScreenOK := readScreen(svc, agent, "visible", nil)
		capture(cursorScreen, cursorScreenOK)
		if ev := cursorapproval.Evaluate(probeKind, st.State, cursorScreen, cursorScreenOK); ev.Verdict == startup.VerdictBlocked || ev.Reason == startup.ReasonScreenIncomplete {
			if ev.Reason == "mcp-approval" {
				warnBlocked(sample, fmt.Sprintf("agent '%s' requires approval of MCP servers; no input is sent — the operator must answer in the pane", agent))
				return "blocked"
			}
			// An incomplete screen that is not the clipped trust dialog is
			// a clipped or wrapped dialog the check cannot name.
			if ev.Reason == startup.ReasonScreenIncomplete && !startup.PartialTrustDialog(cursorScreen) {
				warnBlocked(sample, fmt.Sprintf("agent '%s' screen does not allow confirming there is no dialog; no input was sent — read the pane and answer it yourself", agent))
				return "blocked"
			}
			if hint := ev.TrustHint(agent); hint != "" {
				warnBlocked(sample, fmt.Sprintf("agent '%s' is on the cursor workspace trust dialog; no approval key is sent — read the pane; %s", agent, hint))
			} else {
				warnBlocked(sample, fmt.Sprintf("agent '%s' is on the cursor workspace trust dialog; no approval key is sent — read the pane and answer it yourself (herdr agent send-keys %s <keys>)", agent, agent))
			}
			return "blocked"
		}
	}
	queuedText, queuedExists := readWaitFile(sd, agent, "queued")
	queuedPending, queuedTerminal := false, false
	if queuedExists {
		// SOH-847: the pending decision is wait's shared QueuedMarkerPending.
		switch {
		case st.State == "blocked":
			queuedTerminal = true
		case !QueuedMarkerPending(queuedText, st.State, st.Seq):
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			queuedExists = false
		case st.State != "working":
			queuedPending = true
		}
	}
	if !queuedPending {
		if mark, ok := readWaitFile(sd, agent, "not-received"); ok {
			if st.State == "working" || st.State == "blocked" || MarkerSeqChanged(mark, st.Seq) {
				_ = os.Remove(nrFile)
				_ = os.Remove(retryFile)
			} else {
				return retryNotReceived(sd, agent, mark, ctx, env, svc)
			}
		}
	}
	if st.State == "blocked" {
		if tool := managedApprovalTool(context.Background(), sd, agent, st, svc, env, sample); tool != "" {
			if sample != nil {
				sample.approval = tool
			}
			if autoBlockDeferReading(sd, agent, probeKind, svc) {
				return "working"
			}
			warnBlocked(sample, fmt.Sprintf("agent '%s' is waiting for approval of tool %s; no input is sent — answer it in the terminal", agent, tool))
			return "blocked"
		}
		blockedRecent, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
		p := provider.ProviderDetectTextsWithStreamGate(st.State, blockedRecent, "", "", provider.NoStreamProvenance)
		if p != nil && (p.Status == "provider-refusal" || p.Cause == provider.LostConnectionCause) {
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
			removeWaitFile(sd, agent, "auto-block-until")
			return p.Status
		}
		_ = os.Remove(retryFile)
		clearQueued := func() {
			if queuedTerminal {
				_ = os.Remove(queuedFile)
				_ = os.Remove(retryFile)
			}
		}
		if _, ok := readWaitFile(sd, agent, "blocked"); ok {
			line := strings.Split(core.RosterLine(sd, agent), "\t")
			kind := ""
			if len(line) > 2 {
				kind = line[2]
			}
			visibleText, visibleOK := readScreen(svc, agent, "visible", intPtr(40))
			visible := capture(visibleText, visibleOK)
			if provider.DialogKind(kind, visible) == "question" {
				writeWaitFile(sd, agent, "question", provider.QuestionText(visible)+"\n")
				clearQueued()
				// A countdown after the question is of another request.
				removeWaitFile(sd, agent, "auto-block-until")
				return "question"
			}
			h := strconv.FormatUint(uint64(CksumField(NormalizeApproveScreen(visible))), 10)
			count := 1
			if raw, ok := readWaitFile(sd, agent, "approve-screen"); ok {
				parts := strings.Split(raw, "\t")
				if len(parts) > 1 && parts[1] == h {
					if n, e := strconv.Atoi(parts[0]); e == nil && n > 0 {
						count = n + 1
					}
				}
			}
			if count >= 3 {
				if autoBlockDeferForScreen(sd, agent, probeKind, visible) {
					return "working"
				}
				warnBlocked(sample, fmt.Sprintf("auto_approve: the same dialog came back 3 times for '%s'; leaving it blocked", agent))
				clearQueued()
				return "blocked"
			}
			if !tryAutoApprove(sd, agent, ctx, env, func(message string) { warnBlocked(sample, message) }) {
				if autoBlockDeferForScreen(sd, agent, probeKind, visible) {
					return "working"
				}
				clearQueued()
				return "blocked"
			}
			writeWaitFile(sd, agent, "approve-screen", fmt.Sprintf("%d\t%s\n", count, h))
			clearBlockedState(sd, agent)
			clearQueued()
			return "working"
		}
		writeWaitFile(sd, agent, "blocked", "")
		return "working"
	}
	removeWaitFile(sd, agent, "blocked")
	clearBlockedState(sd, agent)
	pfile := filepath.Join(sd, "wait", agent+".provider")
	// The cause belongs to a terminal provider outcome only: a capacity
	// stop that recovers and a worker back at work must leave no claim on
	// disk that the task ended in a provider error. Detection below writes
	// the cause again when the same run still sees a terminal stop.
	clearProvider := func() {
		_ = os.Remove(pfile)
		removeWaitFile(sd, agent, "capacity-at")
		removeWaitFile(sd, agent, "provider-cause")
	}
	if st.State == "working" {
		clearProvider()
	}
	var screen string
	screenRead, screenOK := false, false
	visible := func() string {
		if !screenRead {
			visibleText, visibleOK := readScreen(svc, agent, "visible", nil)
			screen = capture(visibleText, visibleOK)
			screenRead, screenOK = true, visibleOK
		}
		return screen
	}
	// pi 1.4.0 signals an active compaction only through its input box border
	// label ("Auto-compacting..." / "Compacting context..."); Herdr's state
	// stays "idle" the whole time. Keep pi working until the border returns
	// to normal, or an idle-with-no-report wait would settle on the first
	// poll while pi is rewriting its context.
	if rosterKind(sd, agent) == "pi" {
		if provider.PiCompactingBorder(visible()) {
			if _, ok := readWaitFile(sd, agent, "compacting"); !ok {
				writeWaitFile(sd, agent, "compacting", "")
				sendWarning(fmt.Sprintf("'%s' is compacting its context", agent))
			}
			return "working"
		}
		removeWaitFile(sd, agent, "compacting")
	}
	if st.State == "working" {
		text := visible()
		if p := provider.LostConnection(text); p != nil {
			writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
			return "provider-error"
		}
		if sample != nil && env.Get("SOHO_TRANSPORT") != "hc" && probeKind == "claude" && screenOK {
			worker := claudeStreamIdentity(st.legacyWorkingClaudeReply, agent, field(probeFields, 1), st.Seq)
			if worker != (claudeStreamWorker{}) {
				next, cause := previousClaudeStream.observe(worker, probeRow, report, text)
				// The ordinary state read binds the clean anchor. The next
				// poll must match it. A possible stop also needs a fresh
				// identity check after each error frame before it can count.
				if (next.size != 0 || cause != "") &&
					(!(next.candidate || cause != "") || confirmClaudeStreamWorker(svc, agent, worker)) &&
					core.RosterLine(sd, agent) == probeRow && !reportNonEmpty(sd, agent, report) {
					sample.claudeStream = next
					if cause != "" {
						writeWaitFile(sd, agent, "provider-cause", cause+"\n")
						return "provider-error"
					}
				}
			}
		}
		hash := strconv.FormatUint(uint64(CksumField(NormalizeScreen(text))), 10)
		now := platform.Now().Unix()
		prev, hasPrev := readWaitFile(sd, agent, "stuck-hash")
		if !hasPrev || prev != hash {
			prevProbe, ok := positiveWaitInt(sd, agent, "probe-at")
			if !ok {
				prevProbe, ok = positiveWaitInt(sd, agent, "stuck-since")
			}
			if hasPrev && prev != "" && prev != strconv.FormatUint(uint64(CksumField(NormalizeScreen(""))), 10) && strings.TrimSpace(text) != "" && ok {
				writeWaitFile(sd, agent, "activity-at", fmt.Sprintf("%d\n", prevProbe))
			}
			writeWaitFile(sd, agent, "stuck-hash", hash+"\n")
			writeWaitFile(sd, agent, "stuck-since", fmt.Sprintf("%d\n", now))
			removeWaitFile(sd, agent, "stuck-warned")
		} else if limit, e := strconv.ParseFloat(core.Cfg(ctx, "stuck_warn_minutes", "20", env), 64); e == nil && limit > 0 {
			if _, warned := readWaitFile(sd, agent, "stuck-warned"); !warned {
				raw, ok := readWaitFile(sd, agent, "stuck-since")
				since, e := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				if !ok || e != nil || since <= 0 {
					writeWaitFile(sd, agent, "stuck-since", fmt.Sprintf("%d\n", now))
				} else if float64(now-since) >= limit*60 {
					mins := (now - since) / 60
					inspect := fmt.Sprintf("herdr agent read %s --source recent-unwrapped --lines 60", agent)
					if env.Get("SOHO_TRANSPORT") == "hc" {
						inspect = "hc read " + agent
					}
					sendWarning(fmt.Sprintf("agent '%s' has shown the same screen (apart from counters) for %d min while working; it may be stuck in one tool call. Inspect: %s", agent, mins, inspect) + foregroundProcessHint(text) + visibleCommandHint(text))
					writeWaitFile(sd, agent, "stuck-warned", "")
				}
			}
		}
		if strings.TrimSpace(text) != "" {
			writeWaitFile(sd, agent, "probe-at", fmt.Sprintf("%d\n", now))
		}
	}
	if st.State != "working" {
		visible := svc.Runtime.Read(context.Background(), transport.Target{ID: agent}, transport.Read{Source: "visible", Lines: intPtr(20)}, transport.Call{})
		quotaVisible := visible.Value
		if quota := provider.QuotaDetect(st.State, quotaVisible); quota != nil {
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			content := quota[0] + "\n"
			if quota[1] != "" {
				content += quota[1] + "\n"
			}
			writeWaitFile(sd, agent, "quota", content)
			clearProvider()
			return "quota"
		}
		if disk := provider.DiskFullDetect(st.State, quotaVisible); disk != "" {
			// A full disk or disk quota is not the assistant's usage quota
			// (SOH-302): one warning per agent and wait run, status unchanged.
			if _, seen := diskWarned.LoadOrStore(sd+"\x00"+agent, true); !seen {
				_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: worker '%s' hit a disk error: %s; free space (soho gc removes registered copies) and dispatch again\n", agent, disk)
			}
		}
		ptext, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
		p := core.ProviderDetectTextsWithStreamGate(st.State, ptext, core.Cfg(ctx, "provider_capacity_texts", "", env), core.Cfg(ctx, "provider_error_texts", "", env), claudeStreamSettledGate(sd, agent, probeRow, report, probeKind, env, visible))
		immediate := p != nil && ((p.Status == "provider-error" && p.Auth) || p.Status == "provider-refusal" || p.Cause == provider.LostConnectionCause)
		if p == nil && provider.StartupStopKind(probeKind) {
			p = waitStartupStop(sd, agent, probeKind, st.State, visible, svc, env.Get("SOHO_TRANSPORT") == "hc")
			immediate = p != nil
		}
		if immediate {
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			clearProvider()
			writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
			return p.Status
		}
		if p != nil {
			target := fmt.Sprintf("%d\n%s", CksumField(ptext), p.Status)
			prev, _ := readWaitFile(sd, agent, "provider")
			if prev != target {
				_ = os.Remove(pfile)
				writeWaitFile(sd, agent, "provider", target+"\n")
				return "working"
			}
			if p.Status == "provider-error" {
				_ = os.Remove(queuedFile)
				_ = os.Remove(retryFile)
				writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
				return "provider-error"
			}
			used := 0
			if raw, ok := readWaitFile(sd, agent, "capacity-retries"); ok {
				if !uintPattern.MatchString(strings.TrimSpace(raw)) {
					_ = os.Remove(queuedFile)
					_ = os.Remove(retryFile)
					writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
					return "capacity"
				}
				used, _ = strconv.Atoi(strings.TrimSpace(raw))
			}
			limit, e := strconv.Atoi(core.Cfg(ctx, "provider_retries", "3", env))
			if e != nil || used >= limit {
				_ = os.Remove(queuedFile)
				_ = os.Remove(retryFile)
				writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
				return "capacity"
			}
			at, ok := readWaitFile(sd, agent, "capacity-at")
			if !ok {
				writeWaitFile(sd, agent, "capacity-at", fmt.Sprintf("%d\n", platform.Now().Unix()))
				return "working"
			}
			delay, e := strconv.ParseInt(core.Cfg(ctx, "provider_retry_delay", "60", env), 10, 64)
			last, e2 := strconv.ParseInt(strings.TrimSpace(at), 10, 64)
			now := platform.Now().Unix()
			if e != nil || e2 != nil || now-last < delay {
				return "working"
			}
			report := core.LastReport(sd, agent)
			prompt := fmt.Sprintf("The model provider was at capacity and your last request failed. Continue the task from where you stopped; do not redo finished steps. When finished, write your report to %s and reply with only that path.", report)
			if retiredWorkerBlocked(sd, agent) {
				return "blocked"
			}
			sent := rosterAddressSend(svc, sd, agent, prompt)
			if sent.Err != nil {
				switch sent.Err.Kind {
				case transport.FailureBlocked:
					// The worker sits on a prompt only a person can answer:
					// the continue cannot go in, the attempt is not counted
					// as exhausted, and the retry state stays for the next
					// poll (the herdr send has no such outcome, so this case
					// never fires under transport=herdr).
					sendWarning(fmt.Sprintf("provider capacity: '%s' is blocked; a person must answer its prompt before the continue", agent))
					return "blocked"
				case transport.FailureBusy:
					// The idle guard found the worker still working: keep
					// the retry file for the next poll and re-probe.
					return "working"
				}
				sendWarning("provider capacity: failed to send the continue to '" + agent + "': " + sent.Err.Message + "; acting as exhausted")
				_ = os.Remove(queuedFile)
				_ = os.Remove(retryFile)
				writeWaitFile(sd, agent, "provider-cause", p.Cause+"\n")
				return "capacity"
			}
			writeWaitFile(sd, agent, "capacity-retries", fmt.Sprintf("%d\n", used+1))
			removeWaitFile(sd, agent, "capacity-at")
			_ = os.Remove(pfile)
			sendWarning(fmt.Sprintf("provider capacity: sent continue #%d of %d to '%s': %s", used+1, limit, agent, p.Cause))
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			return "working"
		}
		clearProvider()
	}
	if queuedPending {
		recent, _ := readScreen(svc, agent, "recent-unwrapped", intPtr(40))
		if retiredWorkerBlocked(sd, agent) {
			return "blocked"
		}
		promptPath := QueuedPromptPath(queuedText, sd, agent)
		// The queued retry Enter needs the same composer proof as the
		// dispatch: a recognized composer holding the stored path, and no
		// known dialog UI. Unrecognized screens keep the delivery uncertain
		// without keys.
		inInput := inputRegionHolds(rosterKind(sd, agent), recent, promptPath)
		if promptPath == "" {
			promptPath = "-"
		}
		seq := st.Seq
		if seq == "" {
			seq = "-"
		}
		if !inInput {
			writeWaitFile(sd, agent, "not-received", fmt.Sprintf("%d %s %s\n", platform.Now().Unix(), seq, promptPath))
			_ = os.Remove(queuedFile)
			_ = os.Remove(retryFile)
			return "not-received"
		}
		epoch := markerEpoch(queuedText, platform.Now().Unix())
		writeWaitFile(sd, agent, "not-received", fmt.Sprintf("%d %s %s\n", epoch, seq, promptPath))
		_ = os.Remove(queuedFile)
		now := platform.Now().Unix()
		attempts := 0
		last := epoch
		if raw, ok := readWaitFile(sd, agent, "enter-retry"); ok {
			parts := strings.Fields(strings.TrimSpace(raw))
			if len(parts) != 2 || !uintPattern.MatchString(parts[0]) || !uintPattern.MatchString(parts[1]) {
				return "not-received"
			}
			attempts, _ = strconv.Atoi(parts[0])
			last, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		if now-last < promptWindow(ctx, env) {
			return "working"
		}
		if attempts < enterRetryLimit && provider.DialogUI(rosterKind(sd, agent), recent) == "" {
			next := attempts + 1
			writeWaitFile(sd, agent, "enter-retry", fmt.Sprintf("%d %d\n", next, now))
			if sendAgentKey(svc, agent, "enter") {
				sendWarning(fmt.Sprintf("prompt to '%s' was still in its input box; sent Enter again (%d of %d)", agent, next, enterRetryLimit))
				return "working"
			}
			// Failed calls consume the attempt and its interval too, without
			// claiming that the key reached the agent.
			sendWarning(fmt.Sprintf("prompt to '%s' was still in its input box; Enter retry %d of %d did not send", agent, next, enterRetryLimit))
			return "working"
		}
		return "not-received"
	}
	hash := strconv.FormatUint(uint64(CksumField(visible())), 10)
	last, ok := readWaitFile(sd, agent, "screen")
	now := platform.Now().Unix()
	if st.State == "working" || !ok || hash != last {
		if sample != nil {
			// Synthetic working tags from startup, blocked and approval paths
			// must not authorize an additional idle-monitor screen read.
			sample.nativeWorking = st.State == "working"
		}
		writeWaitFile(sd, agent, "screen", hash+"\n")
		writeWaitFile(sd, agent, "since", fmt.Sprintf("%d\n", now))
		return "working"
	}
	sinceRaw, ok := readWaitFile(sd, agent, "since")
	since, e := strconv.ParseFloat(strings.TrimSpace(sinceRaw), 64)
	if !ok || e != nil {
		since = float64(now)
	}
	if float64(now)-since >= grace {
		// A still screen that counts a live background task is an agent that
		// resumes on its own when it ends (claude) or may stay idle after it
		// (opencode): keep waiting for the report instead of settling.
		if snippet := backgroundTaskMatch(rosterKind(sd, agent), visible(), ctx, env); snippet != "" {
			if _, noted := readWaitFile(sd, agent, "background-noted"); !noted {
				writeWaitFile(sd, agent, "background-noted", "")
				sendWarning(fmt.Sprintf("'%s' is idle with a background task still running (\"%s\"); waiting for its report", agent, snippet))
			}
			return "working"
		}
		return "settled"
	}
	return "working"
}

// backgroundTaskLines is how many of the last non-empty lines of the visible
// screen background_patterns.<kind> is matched against.
const backgroundTaskLines = 15

// backgroundTaskSnippetMax caps the matched text quoted in the notice.
const backgroundTaskSnippetMax = 80

// backgroundTaskMatch reports the text of the kind's background_patterns
// match in the last lines of the screen, or "" when the kind has no pattern,
// the pattern does not compile, or nothing matches. Each line is tried, then
// that line and the next one joined by a space (the first match from the top
// wins), except the shipped opencode default: footerBackgroundTaskMatch below.
func backgroundTaskMatch(kind, screen string, ctx *core.Config, env platform.Env) string {
	if kind == "" {
		return ""
	}
	key := core.BackgroundPatternKey(kind)
	pattern := core.Cfg(ctx, key, "", env)
	if pattern == "" {
		return ""
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return ""
	}
	if kind == "opencode" && core.CfgSource(ctx, key, env) == "defaults" {
		return footerBackgroundTaskMatch(re, screen)
	}
	lines := LastNonEmptyLines(screen, backgroundTaskLines)
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	for i, line := range lines {
		candidates := []string{line}
		if i+1 < len(lines) {
			candidates = append(candidates, line+" "+lines[i+1])
		}
		for _, text := range candidates {
			if loc := re.FindStringIndex(text); loc != nil {
				return backgroundTaskSnippet(text, loc)
			}
		}
	}
	return ""
}

func wcSize(size int64) string {
	s := strconv.FormatInt(size, 10)
	w := 8
	if len(s) == 9 {
		w = 10
	} else if len(s) > 9 {
		w = len(s)
	}
	return strings.Repeat(" ", max(0, w-len(s))) + s
}

func jsonLine(value *jsonjs.Object) {
	_, _ = platform.Stdout.Write([]byte(jsonjs.Stringify(value) + "\n"))
}

func emitUnwatched(w waitWriter, agents []string, settled map[string]bool, timeoutMs float64) {
	var unwatched []string
	for _, agent := range agents {
		if !settled[agent] {
			unwatched = append(unwatched, agent)
		}
	}
	if len(unwatched) > 0 {
		args := append([]string{"soho", "wait"}, unwatched...)
		args = append(args, "--wake", "--any", "--timeout", strconv.FormatInt(int64(timeoutMs), 10))
		w.event(jsonjs.O("unwatched", stringsAny(unwatched), "rearm", strings.Join(args, " ")))
	}
}

func WaitFor(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone bool, cwd string) int {
	return waitFor(agents, sd, ctx, env, timeoutMs, anyDone, false, cwd)
}

// evidenceIdentity is the accepted dispatch identity of the settled report:
// only a current task pointer that names this exact report supplies the
// stable task report and the recorded role the sidecar must agree with. The
// role comes from the pointer, never from the sidecar being checked, so a
// rewritten sidecar cannot validate itself. A missing or disagreeing pointer
// is the zero identity, and the audit then abstains.
func evidenceIdentity(report string, pointer *jsonjs.Object) gittree.EvidenceIdentity {
	if pointer == nil {
		return gittree.EvidenceIdentity{}
	}
	current, ok := sidecarString(pointer, "current")
	if !ok || current != report {
		return gittree.EvidenceIdentity{}
	}
	stable, ok := sidecarString(pointer, "task_report")
	if !ok {
		return gittree.EvidenceIdentity{}
	}
	role, ok := sidecarString(pointer, "role")
	if !ok {
		return gittree.EvidenceIdentity{}
	}
	return gittree.EvidenceIdentity{Current: report, TaskReport: stable, Role: role}
}

// evidenceReferencesField projects one audit into the additive wait field:
// every parsed reference in report order, the malformed entry lines and the
// truncation flag, with empty arrays when there is nothing of one kind.
func evidenceReferencesField(audit gittree.EvidenceAudit) *jsonjs.Object {
	checks := make([]any, 0, len(audit.Checks))
	for _, check := range audit.Checks {
		checks = append(checks, jsonjs.O("report_line", check.ReportLine, "kind", check.Kind, "path", check.Path, "line", check.Line, "result", check.Result))
	}
	malformed := make([]any, 0, len(audit.MalformedLines))
	for _, n := range audit.MalformedLines {
		malformed = append(malformed, n)
	}
	return jsonjs.O("checks", checks, "malformed_lines", malformed, "truncated", audit.Truncated)
}

// WaitForWithGuardOrigin is WaitFor with the caller's worktree origin matcher
// for the read-only behavior guard advisory of a done settlement. The matcher
// is passed as a value, so this package never imports cli; a nil matcher keeps
// WaitFor's behavior exactly.
func WaitForWithGuardOrigin(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone bool, cwd string, matches gittree.GuardOriginMatcher) int {
	return waitForWithGuardOrigin(agents, sd, ctx, env, timeoutMs, anyDone, false, cwd, matches, waitWriter{})
}

// waitFor is the wait loop with a nil origin matcher: the behavior guard
// advisory stays silent.
func waitFor(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone, observe bool, cwd string) int {
	return waitForWithGuardOrigin(agents, sd, ctx, env, timeoutMs, anyDone, observe, cwd, nil, waitWriter{})
}

// waitForWithGuardOrigin is the wait loop. With observe (the child that
// `wait --wake` runs) the probe loop, the exit codes and every per-agent
// status are those of a foreground wait, except that a done report is left
// unsettled: only the observe line is printed, and no settling side effect
// runs, so the orchestrator's own wait after the wake settles it with every
// field. matches is used only by the writable, non-observe done settlement;
// nil disables its advisory. w is the output writer the caller built at flag
// parsing (SOH-769): every stdout JSON line this loop prints goes through
// it; the zero writer keeps today's detailed output byte for byte.
func waitForWithGuardOrigin(agents []string, sd string, ctx *core.Config, env platform.Env, timeoutMs float64, anyDone, observe bool, cwd string, matches gittree.GuardOriginMatcher, w waitWriter) int {
	if observe {
		stopSignals := armWakeSignals(agents, int64(timeoutMs), anyDone, w)
		defer stopSignals()
	}
	svc := backend.New(env)
	for _, agent := range agents {
		removeWaitFile(sd, agent, "size")
		removeWaitFile(sd, agent, "background-noted")
	}
	// The nudge keys are read once up front, so an invalid value warns in
	// every wait run, also one whose workers never settle (SOH-588).
	nudgeMax(ctx, env)
	nudgeIdleSeconds(ctx, env)
	// loop_detect_minutes resolves once up front too, so an invalid value
	// warns in every wait run (SOH-683), like the nudge keys.
	loopMinutes := loopDetectMinutes(ctx, env)
	started := platform.Now()
	deadline := started.Add(time.Duration(timeoutMs * float64(time.Millisecond)))
	remaining := append([]string(nil), agents...)
	last := map[string]string{}
	// Agents that reached any final state in this pass. With --any the
	// wait ends once one does; every other still-pending agent goes in the
	// unwatched line, and rc ranks the statuses of the settled ones.
	settledInPass := map[string]bool{}
	// An actionable collaboration under --any records its exit 10 here and
	// lets the pass finish: later agents are still sampled, printed and
	// settled before the summary and the common pass-end return.
	actionableCollaboration := false
	rc := 0
	workspaceEnv := derivedWorkspaceEnv(ctx, env, cwd)
	// The phase last announced per agent, so a phase change is reported once
	// and a stable phase is not repeated on every poll.
	seenCollab := map[string]string{}
	idleAlerts := map[string]*idleAlert{}
	// The last worker-task heartbeat check per agent: at most one
	// check for each agent in five minutes.
	workerTaskHeartbeatAt := map[string]time.Time{}
	// The last @orchestrator heartbeat check for this state folder:
	// at most one check in five minutes for the whole run, on the
	// readings the loop already took.
	orchestratorHeartbeatAt := started
	workerTaskFriction := worktask.NewFriction(worktask.FrictionPath(sd), "wait")
	// Renew @orchestrator once at the start, on the reading this run
	// already took, before any early return in the loop; the loop's
	// own check renews again only after five minutes.
	if sd != "" {
		worktask.Heartbeat(env, tasks.Holder{State: sd, Agent: tasks.Orchestrator}, workerTaskFriction)
	}
	loopSamplers := map[string]*loopSampler{}
	queuedAlerts := map[queuedAlertIdentity]bool{}
	claudeStreams := map[string]claudeStreamProbe{}
	idleMinutes := idleAlertMinutes(ctx, env)
	settle := func(agent string) {
		if anyDone {
			settledInPass[agent] = true
		}
	}
	jsonLine := func(line *jsonjs.Object) {
		agent, _ := line.Get("agent")
		count := 0
		if alert := idleAlerts[fmt.Sprint(agent)]; alert != nil {
			count = alert.count
		}
		// Additive and only when an alert fired: a quiet run keeps the
		// settled JSON byte-identical to what consumers already parse.
		if count > 0 {
			line.Set("idle_alerts", count)
		}
		w.line(line)
	}
	for {
		pending := []string{}
		nextClaudeStreams := map[string]claudeStreamProbe{}
		for _, agent := range remaining {
			// SOH-703: a pre-send dispatch refusal is settled before any
			// polling, so wait never reports the worker's previous report
			// (or settled-no-report) for a brief that was never delivered.
			if record := liveRefusal(sd, agent); record != nil {
				jsonLine(refusedLine(agent, record))
				settle(agent)
				if WaitRank(2) > WaitRank(rc) {
					rc = 2
				}
				continue
			}
			// SOH-560: a pointer naming a nested state shape that is not the
			// worker's own (a peer's directory, a planted link, a deeper
			// path) is the ordinary absence before anything may observe,
			// rename-resolve or complete on it; every historical form passes
			// through unchanged.
			report := core.FollowReportPointer(sd, agent, core.LastReport(sd, agent))
			if row := waitRosterLine(sd, agent); row == "" {
				if complete, ok := completeTaskReportForMissingRoster(sd, agent); ok {
					report = complete
				}
			}
			report = observeReport(sd, agent, report, ctx, env, cwd)
			renamedReport, renameWarn := resolveRenamedReport(sd, agent, report, env)
			if renameWarn != "" {
				sendWarning(renameWarn)
			}
			report = renamedReport
			// An active collaboration owns the pane: the stale report is an
			// artifact only, and the probe is skipped — no retry, no provider
			// resume, no keys or prompts sent while the pane is idle.
			if cs, ok := readCollaboration(sd, field(strings.Split(core.RosterLine(sd, agent), "\t"), 1), ctx, workspaceEnv, "", nil); ok {
				if alert := idleAlerts[agent]; alert != nil {
					alert.sampleDue(idleTask(sd, agent, report), "collaborating", platform.Now(), idleMinutes)
				}
				switch {
				case cs.state == "collaboration-unavailable" || cs.state == "collaboration-disabled":
					// The active assignment cannot be verified, or the policy is
					// off or unreadable: terminal, like unavailable — a stale
					// report never becomes done.
					printCollaborationStatus(w, agent, cs, report)
					settle(agent)
					if WaitRank(cs.code) > WaitRank(rc) {
						rc = cs.code
					}
					continue
				case cs.assign.Phase == collaboration.AwaitingOrchestrator || cs.assign.Phase == collaboration.Escalated:
					// Actionable: the orchestrator has to decide; the wait ends
					// with 10, not with the timeout. An ordinary wait keeps the
					// historical immediate return; --any finishes the pass first.
					printCollaborationStatus(w, agent, cs, report)
					settle(agent)
					if !anyDone {
						return 10
					}
					actionableCollaboration = true
					continue
				default:
					// preparing, reviewing and fixing stay pending under the
					// existing timeout; each phase change is reported once.
					if seenCollab[agent] != cs.assign.Phase {
						printCollaborationStatus(w, agent, cs, report)
						seenCollab[agent] = cs.assign.Phase
					}
					last[agent] = "collaborating"
					pending = append(pending, agent)
				}
				continue
			}
			if failure := submitFailureState(sd, agent, nil); failure != "" {
				if failure == "unknown" {
					jsonLine(jsonjs.O("agent", agent, "status", "unknown", "report", report))
					if WaitRank(4) > WaitRank(rc) {
						rc = 4
					}
				} else {
					jsonLine(jsonjs.O("agent", agent, "status", "not-received", "report", report, "cause", "submission-failed"))
					hint := fmt.Sprintf("read the pane (herdr agent read %s --source visible)", agent)
					if env.Get("SOHO_TRANSPORT") == "hc" {
						hint = fmt.Sprintf("read the terminal (hc read %s)", agent)
					}
					sendWarning(fmt.Sprintf("the last dispatch to '%s' failed and was not received; the report on disk belongs to the previous task — %s, then dispatch again", agent, hint))
					if WaitRank(15) > WaitRank(rc) {
						rc = 15
					}
				}
				settle(agent)
				continue
			}
			sample := probeScreen{claudeStream: claudeStreams[agent], holdBlocked: true}
			state := probeAgent(sd, agent, report, ctx, svc, env, &sample)
			if sample.claudeStream.size != 0 {
				nextClaudeStreams[agent] = sample.claudeStream
			}
			tag := strings.SplitN(state, "\t", 2)[0]
			alert := idleAlerts[agent]
			if alert == nil {
				alert = &idleAlert{hc: env.Get("SOHO_TRANSPORT") == "hc"}
				idleAlerts[agent] = alert
			}
			// Observe every successful probe frame in capture order. Only paths
			// without a visible read may use the once-per-minute fallback only
			// when the probe confirmed the native working state for this poll.
			now := platform.Now()
			// The orchestrator is alive while it waits: renew the tasks
			// of this state folder's @orchestrator, at most once in
			// five minutes for the run, on this same reading.
			if sd != "" && now.Sub(orchestratorHeartbeatAt) >= 5*time.Minute {
				orchestratorHeartbeatAt = now
				worktask.Heartbeat(env, tasks.Holder{State: sd, Agent: tasks.Orchestrator}, workerTaskFriction)
			}
			// A probe that found the agent alive renews its worker
			// task, at most one check for each agent in five
			// minutes; gone and unavailable probes renew nothing. As in
			// status, a finished report keeps the task until accept.
			if tag != "gone" && tag != "unavailable" && now.Sub(workerTaskHeartbeatAt[agent]) >= 5*time.Minute {
				workerTaskHeartbeatAt[agent] = now
				worktask.Heartbeat(env, tasks.Holder{State: sd, Agent: agent}, workerTaskFriction)
			}
			if tag == "working" && sample.nativeWorking {
				observeQueuedPrompt(queuedAlerts, sd, agent, now, idleMinutes)
			}
			task := idleTask(sd, agent, report)
			due := alert.sampleDue(task, tag, now, idleMinutes)
			// DJA-565: a marker for another task is stale at this sample: the
			// worker's task moved (a new dispatch), so drop it now.
			if stale, ok := readWaitFile(sd, agent, "idle-alert"); ok && stale != "" {
				if markerTask, _, hasTab := strings.Cut(stale, "\t"); hasTab && markerTask != task {
					removeWaitFile(sd, agent, "idle-alert")
				}
			}
			if idleMinutes > 0 && tag == "working" && (sample.read || sample.nativeWorking && due) {
				if !sample.read {
					if text, ok := readScreen(svc, agent, "visible", nil); ok {
						sample.frames = append(sample.frames, text)
					}
				}
				kind := rosterKind(sd, agent)
				for _, frame := range sample.frames {
					alert.observe(frame, agent, now, idleMinutes, kind)
				}
			}
			// DJA-565: the moment observe warned, write the idle-alert marker
			// next to the other wait files: <task>, the minutes it warned,
			// and the unix seconds when it warned. Consumed on every poll so
			// a warn never resurfaces on a later one.
			if m := alert.takeWarnedMinutes(); m > 0 {
				writeWaitFile(sd, agent, "idle-alert", fmt.Sprintf("%s\t%d\t%d\n", task, m, now.Unix()))
			}
			// SOH-683: sample the frame the probe already read for loop
			// detection — no screen read beyond the probe/idle sample, and
			// only while working. The persisted record under the loop lock
			// bounds sampling to one per minute across processes.
			loopRes := loopResult{}
			loopScreen := ""
			if tag == "working" {
				ls := loopSamplers[agent]
				if ls == nil {
					ls = &loopSampler{}
					loopSamplers[agent] = ls
				}
				if loopMinutes > 0 && len(sample.frames) > 0 {
					loopScreen = sample.frames[len(sample.frames)-1]
					loopRes = ls.sample(sd, agent, task, loopScreen, rosterKind(sd, agent), now, loopMinutes)
				}
			} else if ls := loopSamplers[agent]; ls != nil {
				ls.resetRun(sd, agent, task)
			}
			if loopRes.looping {
				tag = "looping"
			}
			switch tag {
			case "done":
				// SOH-547 F1: a later report that reaches done retires any
				// settled-at marker still on disk, so the duplicate guard
				// never refuses a re-dispatch on a settlement the worker
				// later answered with a report.
				removeWaitFile(sd, agent, "settled-at")
				if observe {
					// The report stays unsettled: no MarkTaskDone, metrics line,
					// warning marker, mirror, git-tree audit, task-report sync,
					// review check or desktop notification.
					jsonLine(jsonjs.O("agent", agent, "status", "done", "report", report, "observe", true))
					settle(agent)
					break
				}
				text, readErr := core.ReadReportText(sd, agent, report)
				checkReportSize(sd, agent, report)
				partial := reportscan.PartialCount(text)
				envCount := reportscan.EnvCount(text)
				decisionCount := reportscan.DecisionCount(text)
				header := reportscan.ReviewHeader(text)
				line := jsonjs.O("agent", agent, "status", "done", "report", report)
				if blocked := reportscan.BlockedByScope(text); len(blocked) > 0 {
					line.Set("blocked_by_scope", stringsAny(blocked))
				}
				if moved := gittree.Check(gittree.Sidecar(sd, report), agent, env, frictionLogFile, "wait"); moved != nil {
					line.Set("head_moved", moved)
				}
				if diff := gittree.DiffReport(gittree.Sidecar(sd, report), agent, report, env, frictionLogFile, "wait"); diff != nil {
					for _, key := range diff.Keys() {
						value, _ := diff.Get(key)
						line.Set(key, value)
					}
				}
				checkReferenceParity(sd, agent, report, text, line)
				role := TaskRole(sd, agent)
				checkTestLayers(sd, agent, report, text, line, role)
				checkFindingMarks(sd, agent, report, text, header, line, cwd, env)
				// SOH-835 stage 2: the test-strength sections of the settled
				// report of the three roles, warnings only, once per report.
				checkTestStrength(sd, agent, report, text, role, ctx, env)
				checkReviewResponses(sd, agent, report, text, line, role, env, cwd)
				pointer := taskreport.ReadTaskReportPointer(sd, agent)
				if pointer != nil {
					current, _ := pointer.Get("current")
					stable, _ := pointer.Get("task_report")
					if current == report {
						synced, e := taskreport.SyncTaskReport(sd, agent)
						if e == nil && synced != "" {
							line.Set("task_report", stable)
						}
					}
				}
				// SOH-541: the explicit test and mutation references of the
				// report, checked against the accepted dispatch's worktree.
				// The report text is parsed once here; a legacy report without
				// entries keeps the field out and reads no sidecar.
				var evidenceAudit *gittree.EvidenceAudit
				if refs := reportscan.EvidenceReferences(text); len(refs.References) > 0 || len(refs.MalformedLines) > 0 || refs.Truncated {
					audit := auditSettledEvidence(sd, refs, evidenceIdentity(report, pointer), env)
					evidenceAudit = &audit
					line.Set("evidence_references", evidenceReferencesField(audit))
				}
				if header != nil {
					line.Set("verdict", header.Verdict)
					line.Set("findings", header.Findings)
					line.Set("severity", jsonjs.O("P0", header.Severity["P0"], "P1", header.Severity["P1"], "P2", header.Severity["P2"], "P3", header.Severity["P3"]))
				}
				if ruledOut := reportscan.RuledOutCount(text); header != nil && ruledOut > 0 {
					line.Set("ruled_out", ruledOut)
				}
				if partial > 0 {
					line.Set("partial", partial)
				}
				if envCount > 0 {
					line.Set("env", envCount)
				}
				// SOH-439: [decision] items count apart; they never count as
				// partial and never change verdict_effective below.
				if decisionCount > 0 {
					line.Set("decisions", decisionCount)
				}
				// SOH-588 decision 7: the accepted push count of the task,
				// additive and only when the task was nudged.
				if nudges := nudgeCount(sd, agent, report); nudges > 0 {
					line.Set("nudges", nudges)
				}
				if header != nil || partial > 0 {
					effective := "pass"
					if partial > 0 || header.Verdict == "fail" || header.Severity["P0"]+header.Severity["P1"]+header.Severity["P2"] > 0 {
						effective = "fail"
					}
					line.Set("verdict_effective", effective)
				}
				checkSliceTime(sd, agent, report, line, ctx, env)
				// SOH-587 stage b3: the verify result feeds the warnings and the metrics below.
				verifyRes := checkVerify(sd, agent, report, role, line, ctx, env)
				// SOH-944: the Hard verify: lines run right after them, whatever
				// the verify key says; anything but verified ends the wait with 16.
				hard := hardVerifyOutcome{Gone: verifyRes.Gone}
				if !hard.Gone {
					hard = checkHardVerify(sd, agent, report, role, line, ctx, env, cwd)
				}
				if hard.Gone {
					// The worker left the roster with this report as its
					// present task while a check was pending (an
					// accept beside this wait closed it): answer gone
					// like a worker that is gone, with no hard_failed.
					jsonLine(jsonjs.O("agent", agent, "status", "gone", "report", report))
					settle(agent)
					if WaitRank(6) > WaitRank(rc) {
						rc = 6
					}
					break
				}
				verifyRes.HardFailed = len(hard.Failed)
				if len(hard.Failed) > 0 && WaitRank(HardVerifyExit) > WaitRank(rc) {
					rc = HardVerifyExit
				}
				// SOH-838: the cited files of the worker's own mutation copies
				// are kept beside the report before release removes the copy.
				evidenceKept, evidenceWarnings := 0, []ReportWarning{}
				if readErr == nil {
					evidenceKept, evidenceWarnings = settleCopyEvidence(sd, agent, report, text, ctx, env, cwd)
				}
				if evidenceKept > 0 {
					line.Set("evidence_kept", evidenceKept)
				}
				// SOH-537: a read-only advisory over this settlement's accepted
				// dispatch evidence. It adds one field and one warning only when
				// removed guards, or disabled or removed tests (SOH-945), are
				// undisclosed; status, exit code, verdict and the other audits are
				// unchanged, and it writes no marker.
				omitted, checked := waitBehaviorOmissions(sd, report, text, readErr == nil, deadline, env, cwd, matches)
				admitted := false
				if len(omitted) > 0 {
					entries := make([]any, len(omitted))
					for i, omission := range omitted {
						// A disabled test exists only after the change, so its
						// entry carries the new line instead of the old one.
						if omission.NewLine > 0 {
							entries[i] = jsonjs.O("path", omission.Path, "new_line", omission.NewLine, "category", omission.Category)
							continue
						}
						entries[i] = jsonjs.O("path", omission.Path, "old_line", omission.OldLine, "category", omission.Category)
					}
					// The same wait deadline still bounds the advisory after its
					// work: evidence that became late during the lookup, the
					// audit or this serialization stays silent.
					if deadline.Sub(platform.Now()) > 0 {
						line.Set("behavior_changes_omitted", entries)
						admitted = true
					}
				}
				stale := emitWithStaleValues(jsonLine, sd, agent, report, text, readErr == nil, deadline, env, cwd, matches, line)
				if admitted {
					// The list is silent about a part of the audit that was not
					// read whole, so the warning names that part. Without an
					// entry there is no warning: a missing one was never proof
					// that nothing was omitted.
					sendWarning(fmt.Sprintf("report of '%s' omits %s from ## Behavior changes%s", agent, behaviorOmissionCounts(omitted), checked.Unchecked()))
				}
				for _, warning := range PartialWarnings(agent, partial, envCount) {
					marker := warning.Kind + "-warned"
					prev, _ := readWaitFile(sd, agent, marker)
					if prev != report {
						sendWarning(warning.Message)
						writeWaitFile(sd, agent, marker, report+"\n")
					}
				}
				// SOH-587 stage b3: the failed and divergence warnings, once per report.
				for _, warning := range verifySettleWarnings(agent, verifyRes, text, partial, envCount) {
					marker := warning.Kind + "-warned"
					prev, _ := readWaitFile(sd, agent, marker)
					if prev != report {
						sendWarning(warning.Message)
						writeWaitFile(sd, agent, marker, report+"\n")
					}
				}
				warnHardVerify(sd, agent, hard)
				// SOH-541: the evidence-reference warnings, nonfatal like the
				// other report warnings: they never change the status, the exit
				// code or the verdict.
				if evidenceAudit != nil {
					for _, warning := range EvidenceReferenceWarnings(agent, *evidenceAudit) {
						sendWarning(warning.Message)
					}
				}
				// SOH-44: every backticked file:line claim of an implementer
				// or critical-implementer report, checked against the
				// worktree. SOH-539: a blocked-by-scope marker naming a
				// file the brief owned. SOH-544: the worker's registered
				// processes still running at settlement. Warnings only:
				// no status, exit code or verdict changes, and nothing is
				// signalled.
				if role == "implementer" || role == "critical-implementer" {
					for _, warning := range CitationWarnings(agent, text, settledCitationRoot(sd, agent, report, pointer, env), OwnedFilesFromBrief(composedBriefBody(sd, report))...) {
						sendWarning(warning.Message)
					}
				}
				for _, warning := range BlockedOwnedWarnings(agent, text, OwnedFilesFromBrief(composedBriefBody(sd, report))) {
					sendWarning(warning.Message)
				}
				// SOH-826: an edit-role report whose declared worktree
				// stayed clean while the main checkout changed an owned
				// file during the task: the edits may have landed outside
				// the worktree. Warnings only, once per settle.
				for _, warning := range SettledWorktreeEscapeWarnings(agent, role, sd, report, env) {
					sendWarning(warning.Message)
				}
				// SOH-1021: a data file in `## Files changed` without an
				// origin in `## Generated data`. Warnings only, once per report.
				for _, warning := range generatedDataWarningsOnce(sd, agent, report, SettledGeneratedDataWarnings(agent, role, sd, report, text, ctx, env, cwd)) {
					sendWarning(warning.Message)
				}
				// SOH-430: evidence cited inside the worker's own registered
				// mutation copy does not survive release; what was not kept
				// above is named, once per report.
				for _, warning := range evidenceWarnings {
					marker := warning.Kind + "-warned"
					prev, _ := readWaitFile(sd, agent, marker)
					if prev != report {
						sendWarning(warning.Message)
						writeWaitFile(sd, agent, marker, report+"\n")
					}
				}
				// SOH-994: the worker's registered copies over copy_warn_mb.
				warnLargeCopies(sd, agent, report, ctx, env)
				if core.RoleIsEditReadOnly(role, env, cwd) {
					// Still-queued registrations are read with the same identity check;
					// the workspace id is the recorded state dir's last element, never a transport call.
					for _, warning := range SettledLiveProcWarnings(agent, rosterAddress(sd, agent), sd, settledWorkspaceID(sd), env) {
						sendWarning(warning.Message)
					}
				}
				// SOH-587 stage b3 (decision 4): with verify=on the failed lines
				// join the partial count the metrics record; the report's own
				// partial warning above counts only what the report marked.
				metricsPartial := partial
				if verifyRes.Ran && verifyMode(ctx, env) == "on" {
					metricsPartial += verifyRes.Failed
				}
				recordMetrics(sd, agent, report, text, header, metricsPartial, stale.Total, verifyRes, ctx, env)
				// SOH-1017: a settled report of a role with a final form
				// that lacks it warns once per report (marker holds the
				// path already warned, like the other settle warnings);
				// the settle still reads it, so the read mark below is
				// written whatever the shape holds, including a Hard
				// verify failure (exit 16) — the orchestrator saw it.
				if readErr == nil {
					if msg, lacks := finalFormWarning(agent, role, text); lacks {
						if prev, _ := readWaitFile(sd, agent, "final-form-warned"); prev != report {
							sendWarning(msg)
							writeWaitFile(sd, agent, "final-form-warned", report+"\n")
						}
					}
				}
				markReportRead(sd, agent, report, text)
				for _, warning := range HeaderWarnings(agent, header, core.IsReviewRole(role)) {
					sendWarning(warning.Message)
				}
				if core.Cfg(ctx, "notify", "off", env) == "on" {
					svc.Window.Notify(context.Background(), "soho: "+agent+" finished", report, transport.Call{})
				}
				_ = core.MarkTaskDone(sd, agent, env)
				mirrorReport(sd, agent, report, ctx, env, cwd)
				settle(agent)
			case "blocked":
				blockedVisible, blockedOK := readScreen(svc, agent, "visible", nil)
				if observe && blockedOK && blockedAnnouncedMatch(sd, agent, "blocked", blockedVisible) {
					last[agent] = "blocked"
					pending = append(pending, agent)
					break
				}
				sample.flushBlocked()
				if blockedOK {
					writeBlockedAnnounced(sd, agent, "blocked", blockedVisible)
				}
				dialog := lastNonEmpty(blockedVisible, 20)
				blockedLine := jsonjs.O("agent", agent, "status", "blocked", "report", report, "dialog", dialog)
				if sample.approval != "" {
					blockedLine.Set("approval", sample.approval)
				}
				jsonLine(blockedLine)
				settle(agent)
				if WaitRank(7) > WaitRank(rc) {
					rc = 7
				}
			case "question":
				questionVisible, questionOK := readScreen(svc, agent, "visible", nil)
				if observe && questionOK && blockedAnnouncedMatch(sd, agent, "question", questionVisible) {
					last[agent] = "question"
					pending = append(pending, agent)
					break
				}
				if questionOK {
					writeBlockedAnnounced(sd, agent, "question", questionVisible)
				}
				q, _ := readWaitFile(sd, agent, "question")
				jsonLine(jsonjs.O("agent", agent, "status", "question", "report", report, "question", q))
				settle(agent)
				sendWarning("agent '" + agent + "' asked a question; nobody answers it automatically. Ask the user, then answer with herdr agent send-keys/prompt, or release the worker.")
				if WaitRank(7) > WaitRank(rc) {
					rc = 7
				}
			case "looping":
				// SOH-683 decision 3: settle the looping worker with the
				// ended-without-a-report exit (6) and the lane-fallback
				// advice. wait never runs reopen itself and never sends
				// keys; the warning is suppressed when a sharing wait
				// already recorded this task's detection.
				next := fallbackForRole(sd, agent, ctx, env, cwd, TaskRole(sd, agent))
				cause := fmt.Sprintf("repeating the same text without tool calls for %d minutes", loopRes.minutes)
				jsonLine(jsonjs.O("agent", agent, "status", "looping", "report", report, "screen", lastNonEmpty(loopScreen, 20), "cause", cause, "next", next))
				settle(agent)
				if !loopRes.alreadyDetected {
					sendWarning(fmt.Sprintf("agent '%s' is repeating the same text without tool calls for %d minutes; run: %s", agent, loopRes.minutes, next))
				}
				if WaitRank(6) > WaitRank(rc) {
					rc = 6
				}
			case "gone":
				jsonLine(jsonjs.O("agent", agent, "status", "gone", "report", report))
				settle(agent)
				if WaitRank(6) > WaitRank(rc) {
					rc = 6
				}
			case "settled":
				// SOH-547: the stable-screen grace lives in sidecars that
				// outlive the process that observed them, so this settlement
				// may predate a continuation that resumed the worker. Report
				// it only while it still stands at report time, re-reading the
				// two facts the probe settled on: the status must still show
				// the worker not working, and the visible screen must still
				// hash to the marker it settled with. The read is used the same
				// way the probe uses it, so a settlement is never reported on a
				// screen the probe could not have settled on either. Otherwise
				// the persisted grace is discarded — it restarts on the current
				// screen — and the wait keeps waiting exactly as it does on a
				// working poll. The same waitFor runs for `wait --wake`.
				st := readState(svc, agent)
				visible, _ := readScreen(svc, agent, "visible", nil)
				marker, markerOK := readWaitFile(sd, agent, "screen")
				hash := strconv.FormatUint(uint64(CksumField(visible)), 10)
				if st.State == "working" || !markerOK || marker != hash {
					writeWaitFile(sd, agent, "screen", hash+"\n")
					writeWaitFile(sd, agent, "since", strconv.FormatInt(platform.Now().Unix(), 10)+"\n")
					// SOH-547 F1: the settlement a previous wait recorded no
					// longer stands, so its settled-at marker goes with the
					// discarded grace: a duplicate re-dispatch while the
					// worker is back must never be refused as settled.
					removeWaitFile(sd, agent, "settled-at")
					last[agent] = "working"
					pending = append(pending, agent)
					break
				}
				// SOH-588: before the settled-no-report line goes out, the
				// stopped worker with an open task gets its bounded push;
				// when one goes — or an accepted push is inside its
				// stillness window (amendment 1) — the agent is watched
				// again and nothing is emitted this round, like the
				// capacity retry. The counter is the persisted wait-file,
				// so the --wake observer shares the budget.
				push, stalled, hold, dead := nudgeAtSettlement(sd, agent, report, task, ctx, env, svc, deadline)
				if dead != nil {
					// SOH-976: the session answered the nudge with the same
					// error. Nothing more is sent; reopen is the operator's
					// command and wait never runs it.
					fields := strings.Split(core.RosterLine(sd, agent), "\t")
					kind, model, lane, role := field(fields, 2), field(fields, 8), field(fields, 11), TaskRole(sd, agent)
					if lane == "" {
						lane = core.LaneOfRole(ctx, role, env)
					}
					jsonLine(jsonjs.O("agent", agent, "status", "provider-error", "report", report, "lane", lane, "kind", kind, "model", model, "cause", dead.cause, "session_unusable", true, "nudges", dead.nudges, "next", dead.next))
					sendWarning(fmt.Sprintf("provider error: agent '%s' lane=%s kind=%s model=%s : %s; run: %s", agent, showOr(lane, "?"), kind, showOr(model, "?"), dead.cause, dead.next))
					settle(agent)
					if WaitRank(14) > WaitRank(rc) {
						rc = 14
					}
					break
				}
				if push || hold {
					last[agent] = "working"
					pending = append(pending, agent)
					break
				}
				// SOH-547 F1: record the settlement this wait reports — the
				// time and the screen hash it was observed with — so the
				// dispatch duplicate guard can require a recorded settlement
				// instead of reading one into existence from the age of the
				// screen/since pair a working poll leaves behind.
				writeWaitFile(sd, agent, "settled-at", fmt.Sprintf("%d %s\n", platform.Now().Unix(), hash))
				// The last lines of the visible screen go in the JSON, as in
				// the blocked case: an agent that settled without its report
				// shows why (DJA-434: codex's hooks review screen took the
				// brief's Enter).
				line := jsonjs.O("agent", agent, "status", "settled-no-report", "report", report, "screen", lastNonEmpty(visible, 20))
				workerCwd := field(strings.Split(core.RosterLine(sd, agent), "\t"), 6)
				if WorkerCwdGone(workerCwd) {
					line.Set("cause", "; its working directory "+workerCwd+" no longer exists")
				}
				settledNext := false
				if marker, cause, next := refusalAtSettlement(sd, agent, ctx, env, cwd, TaskRole(sd, agent), svc); marker != "" {
					line.Set("cause", cause)
					line.Set("refused", true)
					line.Set("next", next)
					settledNext = true
					sendWarning(fmt.Sprintf("the provider refused the task of '%s' (%s); run: %s", agent, marker, next))
				}
				if !settledNext && !codexhooks.IsReview(visible) {
					// SOH-683 review F3: a codex worker parked on the hooks
					// review screen never took the brief, and the warning
					// below already names the right action (dispatch again);
					// a lane-fallback next would contradict it.
					// SOH-683 decision 4: an early stop without a refusal
					// marker still routes to the lane fallback. The
					// existing cause (cwd gone, or the nudge stalled cause
					// below) and exit 6 are unchanged.
					next := fallbackForRole(sd, agent, ctx, env, cwd, TaskRole(sd, agent))
					line.Set("next", next)
					sendWarning(fmt.Sprintf("agent '%s' stopped without a report; to retry on the lane fallback, run: %s", agent, next))
				}
				if stalled > 0 {
					// SOH-588 decision 6: the push budget is spent and the
					// worker stalled again — the same settled-no-report
					// settlement and exit, named by the cause and the count.
					line.Set("cause", fmt.Sprintf("stalled after %d nudges", stalled))
					line.Set("nudges", stalled)
					sendWarning(fmt.Sprintf("'%s' stalled after %d nudges: no report at %s", agent, stalled, report) + stalledErrorNote(sd, agent, svc))
				}
				jsonLine(line)
				settle(agent)
				if field(strings.Split(core.RosterLine(sd, agent), "\t"), 2) == "codex" && codexhooks.IsReview(visible) {
					sendWarning(fmt.Sprintf("agent '%s' is on codex's hooks review screen; it never took the brief. With hooks_review=trust (now %s) the next dispatch approves the hooks first: dispatch the brief again (soho dispatch %s <brief> --resend). With hooks_review=block nothing is typed into it: answer it in the pane yourself (2. Trust all and continue), then dispatch again.", agent, core.HooksReviewMode(ctx, env), agent))
				}
				if WaitRank(6) > WaitRank(rc) {
					rc = 6
				}
			case "unavailable":
				cause := strings.TrimPrefix(state, "unavailable\t")
				jsonLine(jsonjs.O("agent", agent, "status", "unavailable", "report", report, "error", cause))
				settle(agent)
				sendWarning(fmt.Sprintf("agent '%s': herdr agent get failed: %s", agent, cause))
				if WaitRank(4) > WaitRank(rc) {
					rc = 4
				}
			case "quota":
				match, renewal := readQuotaFile(sd, agent)
				fields := strings.Split(core.RosterLine(sd, agent), "\t")
				kind, model, lane, role := field(fields, 2), field(fields, 8), field(fields, 11), TaskRole(sd, agent)
				if lane == "" {
					lane = core.LaneOfRole(ctx, role, env)
				}
				fallback := quotaFallback(sd, agent, ctx, env, cwd, role)
				line := jsonjs.O("agent", agent, "status", "quota", "report", report, "lane", lane, "kind", kind, "model", model, "match", match, "renewal", renewal)
				if fallback != "" {
					line.Set("fallback", fallback)
				}
				jsonLine(line)
				settle(agent)
				fallbackSuffix := ""
				if fallback != "" {
					fallbackSuffix = "; fallback: " + fallback
				}
				sendWarning(fmt.Sprintf("quota: agent '%s' lane=%s kind=%s model=%s : %s%s%s", agent, showOr(lane, "?"), kind, showOr(model, "?"), match, renewalSuffix(renewal), fallbackSuffix))
				if WaitRank(11) > WaitRank(rc) {
					rc = 11
				}
			case "not-received":
				jsonLine(jsonjs.O("agent", agent, "status", "not-received", "report", report))
				settle(agent)
				readHint := fmt.Sprintf("read the pane (herdr agent read %s --source visible)", agent)
				if env.Get("SOHO_TRANSPORT") == "hc" {
					readHint = fmt.Sprintf("read the terminal (hc read %s)", agent)
				}
				sendWarning(fmt.Sprintf("prompt to '%s' never reached it: %s, then dispatch again", agent, readHint))
				if WaitRank(15) > WaitRank(rc) {
					rc = 15
				}
			case "provider-error", "provider-refusal", "capacity":
				cause, _ := readWaitFile(sd, agent, "provider-cause")
				fields := strings.Split(core.RosterLine(sd, agent), "\t")
				kind, model, lane, role := field(fields, 2), field(fields, 8), field(fields, 11), TaskRole(sd, agent)
				if lane == "" {
					lane = core.LaneOfRole(ctx, role, env)
				}
				if tag != "capacity" {
					line := jsonjs.O("agent", agent, "status", tag, "report", report, "lane", lane, "kind", kind, "model", model, "cause", cause)
					if tag == "provider-error" {
						if marker, refusalCause, next := refusalAtSettlement(sd, agent, ctx, env, cwd, role, svc); marker != "" {
							line.Set("cause", refusalCause)
							line.Set("refused", true)
							line.Set("next", next)
							cause = refusalCause
							sendWarning(fmt.Sprintf("the provider refused the task of '%s' (%s); run: %s", agent, marker, next))
						}
					}
					jsonLine(line)
					sendWarning(fmt.Sprintf("provider error: agent '%s' lane=%s kind=%s model=%s : %s", agent, showOr(lane, "?"), kind, showOr(model, "?"), cause))
				} else {
					retriesRaw, _ := readWaitFile(sd, agent, "capacity-retries")
					retries, _ := strconv.Atoi(strings.TrimSpace(retriesRaw))
					jsonLine(jsonjs.O("agent", agent, "status", tag, "report", report, "lane", lane, "kind", kind, "model", model, "cause", cause, "retries", retries))
					sendWarning(fmt.Sprintf("provider capacity: agent '%s' lane=%s kind=%s model=%s : %s", agent, showOr(lane, "?"), kind, showOr(model, "?"), cause))
				}
				settle(agent)
				if WaitRank(14) > WaitRank(rc) {
					rc = 14
				}
			default:
				last[agent] = tag
				pending = append(pending, agent)
			}
		}
		if anyDone && len(settledInPass) > 0 {
			emitUnwatched(w, agents, settledInPass, timeoutMs)
			if actionableCollaboration {
				return 10
			}
			return rc
		}
		remaining = pending
		claudeStreams = nextClaudeStreams
		if len(remaining) == 0 {
			return rc
		}
		if !platform.Now().Before(deadline) {
			now := platform.Now().Unix()
			win, _ := strconv.ParseFloat(core.Cfg(ctx, "stuck_warn_minutes", "20", env), 64)
			if win <= 0 {
				win = 20
			}
			for _, agent := range remaining {
				tag := last[agent]
				if tag == "" {
					tag = "working"
				}
				screen, _ := readScreen(svc, agent, "visible", nil)
				age, changed := ActivityAgeSeconds(sd, agent, screen, now)
				active := tag == "working" && age != nil && float64(*age) < win*60
				// A screen that changed since the last probe proves movement within
				// that interval: it is a checkpoint when the interval is inside the
				// stuck window, with no age published.
				var ceiling *int64
				if changed {
					ceiling = activityChangeCeiling(sd, agent, now)
					active = tag == "working" && ceiling != nil && float64(*ceiling) < win*60
				}
				var ageValue any
				if age != nil {
					ageValue = *age
				}
				line := jsonjs.O("agent", agent, "status", "timeout", "elapsed_ms", platform.Now().Sub(started).Milliseconds(), "state", tag, "checkpoint", active, "activity_age_s", ageValue)
				if changed {
					line.Set("activity_changed", true)
				}
				if tag == "working" {
					// A retry is not a stop: the state stays working and the
					// exit code 9 is unchanged; only the line names the retry.
					if retryLine := provider.RetryLine(tag, screen); retryLine != "" {
						line.Set("retrying", retryLine)
					}
				}
				jsonLine(line)
				if active {
					suffix := ""
					if !math.IsNaN(timeoutMs) && !math.IsInf(timeoutMs, 0) {
						suffix = fmt.Sprintf(" --timeout %s", core.FormatTimeoutMS(int64(timeoutMs)))
					}
					if ceiling != nil {
						_, _ = fmt.Fprintf(platform.Stderr, "soho: checkpoint: '%s' is still working (screen changed within the last %ds); wait again: soho wait %s%s\n", agent, *ceiling, agent, suffix)
					} else {
						_, _ = fmt.Fprintf(platform.Stderr, "soho: checkpoint: '%s' is still working (screen changed %ds ago); wait again: soho wait %s%s\n", agent, *age, agent, suffix)
					}
				} else if !math.IsNaN(timeoutMs) && !math.IsInf(timeoutMs, 0) {
					sendWarning(fmt.Sprintf("timeout waiting for '%s'; it may still be working (state: %s). Run: soho wait %s --timeout %s", agent, tag, agent, core.FormatTimeoutMS(int64(timeoutMs*2))))
				} else {
					sendWarning(fmt.Sprintf("timeout waiting for '%s'; it may still be working (state: %s)", agent, tag))
				}
				if hint := foregroundProcessHint(screen); hint != "" {
					_, _ = fmt.Fprintf(platform.Stderr, "soho: %s: %s\n", agent, strings.TrimPrefix(hint, ". "))
				}
			}
			return 9
		}
		pauseForWake(svc, env, deadline, timeoutMs, remaining)
	}
}

// waitBehaviorOmissions is the read-only behavior guard advisory of one done
// settlement: it audits the removed guards of the report's own accepted
// dispatch sidecar against the report's ## Behavior changes disclosures. It
// reuses the existing audit, capped sidecar inspection and origin matcher; the
// remaining wait budget, relative to platform.Now, is the advisory's whole
// bound, and the audit enforces its own shorter maximum inside it.
//
// The advisory belongs to a writable settlement only: with core.Nowrite set it
// is bypassed. The role is not filtered here: the exact accepted sidecar's
// read-only role lookup against its recorded worktree is authoritative inside
// AuditRemovedBehavior, so a caller's cwd or a differently resolved
// pointer/roster role cannot veto a proven edit.
//
// It returns nothing when the matcher is absent, the confined report read
// failed, the command is read-only, the wait budget is spent, no complete
// sidecar resolves, or the audit is unavailable (truncated citations, a legacy
// or unverifiable/moved origin, a canceled context, a failed live check). Zero
// omissions is an empty result. It writes no marker and changes no state.
func waitBehaviorOmissions(sd, report, text string, readOK bool, deadline time.Time, env platform.Env, cwd string, matches gittree.GuardOriginMatcher) (omitted []gittree.RemovedBehaviorOmission, checked gittree.AuditChecks) {
	if matches == nil || !readOK || core.Nowrite(env) {
		return nil, gittree.AuditChecks{}
	}
	// Start the advisory context before looking up the sidecar so the lookup
	// spends the remaining wait budget as well.
	remaining := deadline.Sub(platform.Now())
	if remaining <= 0 {
		return nil, gittree.AuditChecks{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	defer cancel()
	sidecar := gittree.SidecarInspect(sd, report)
	if sidecar == "" || ctx.Err() != nil {
		return nil, gittree.AuditChecks{}
	}
	omissions, checked, ok := gittree.AuditRemovedBehavior(ctx, env, sidecar, cwd, text, matches)
	if !ok {
		return nil, gittree.AuditChecks{}
	}
	return omissions, checked
}

// behaviorOmissionCounts names what a report omitted: the removed guards, the
// disabled or removed tests, or both with their own counts.
func behaviorOmissionCounts(omitted []gittree.RemovedBehaviorOmission) string {
	tests := 0
	for _, omission := range omitted {
		if omission.IsTest() {
			tests++
		}
	}
	count := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %s", n, many)
	}
	guards := len(omitted) - tests
	var parts []string
	if guards > 0 {
		parts = append(parts, count(guards, "removed behavior guard", "removed behavior guards"))
	}
	if tests > 0 {
		parts = append(parts, count(tests, "disabled or removed test", "disabled or removed tests"))
	}
	return strings.Join(parts, " and ")
}

// pauseForWake is the pause between polls (DJA-605 stage 2c): the fixed
// PollIntervalMs sleep, except under transport=hc when the runtime can wake
// — then it is one hc wait on the first still-pending worker, bounded to 10
// s and to the wait's remaining timeout, and a wake that comes back before
// the poll interval sleeps the rest of it, so a terminal that is already
// blocked, finished or errored and makes every hc wait return at once cannot
// spin the loop. Every other outcome — a runtime without the waker, a wake
// error, a missing remaining-timeout bound — is the sleep, exactly as
// before, and nothing here changes how the loop decides: the report file
// stays the only completion signal.
func pauseForWake(svc transport.Services, env platform.Env, deadline time.Time, timeoutMs float64, remaining []string) {
	poll := time.Duration(PollIntervalMs(env)) * time.Millisecond
	if waker, ok := svc.Runtime.(transport.Waker); ok && env.Get("SOHO_TRANSPORT") == "hc" && len(remaining) > 0 && !math.IsNaN(timeoutMs) && !math.IsInf(timeoutMs, 0) {
		// An expired budget never becomes a new wake: the bound is the
		// remaining time, capped at 10s, and a nonpositive one skips the wake.
		bound := deadline.Sub(platform.Now())
		if bound > 10*time.Second {
			bound = 10 * time.Second
		}
		if bound > 0 {
			started := time.Now()
			// The wake reason is the backend's to report; the wait decides
			// from its next poll, so only the error matters here.
			rep := waker.Wake(context.Background(), transport.Target{ID: remaining[0]}, bound, transport.Call{})
			if rep.Err == nil {
				if rest := poll - time.Since(started); rest > 0 {
					time.Sleep(rest)
				}
				return
			}
		}
	}
	time.Sleep(poll)
}

func field(fields []string, i int) string {
	if i < len(fields) {
		return fields[i]
	}
	return ""
}
func showOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// quotaFallback returns the lane fallback command for a quota stop, or ""
// when the role's configured fallback (fallback_edit for edit roles,
// fallback_review for read-only roles) is unset. fallbackForRole alone
// synthesizes a default-kind command for an unset value, so the quota
// lines gate on the configured value first: no configured fallback, no
// fallback field. It reads config only and adds no writes.
func quotaFallback(sd, agent string, ctx *core.Config, env platform.Env, cwd, role string) string {
	key := "fallback_edit"
	if !core.RoleIsEditReadOnly(role, env, cwd) {
		key = "fallback_review"
	}
	if core.Cfg(ctx, key, "", env) == "" {
		return ""
	}
	return fallbackForRole(sd, agent, ctx, env, cwd, role)
}

func renewalSuffix(value string) string {
	if value != "" {
		return "; renewal: " + value
	}
	return ""
}

func numberString(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }
func lastNonEmpty(screen string, n int) string {
	lines := LastNonEmptyLines(screen, n)
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	return strings.Join(lines, "\n")
}
func readQuotaFile(sd, agent string) (string, string) {
	raw, ok := readWaitFile(sd, agent, "quota")
	if !ok {
		return "", ""
	}
	parts := strings.Split(raw, "\n")
	return field(parts, 0), field(parts, 1)
}

// observeReportSession recovers the protected state mirror only when
// scratch is gone, using the caller's known session instead of deriving
// the workspace: the session is consulted only when the report is a
// missing scratch report, like the deriving wrapper. Observing an
// unfinished report never publishes a mirror.
func observeReportSession(sd, agent, report string, session func() string) string {
	dir := filepath.Dir(report)
	if filepath.Base(dir) != "reports" || filepath.Base(filepath.Dir(filepath.Dir(dir))) != "soho" || dir == filepath.Join(sd, "reports") {
		return report
	}
	if _, err := core.StatScratchReport(report); !errors.Is(err, os.ErrNotExist) {
		return report
	}
	if filepath.Base(filepath.Dir(dir)) != session() {
		return report
	}
	return protectedMirror(sd, report)
}

// observeReport is the session-deriving wrapper for the command entry
// points: the known workspace id is resolved with core.WorkspaceID only
// when the report is a missing scratch report, exactly as before.
func observeReport(sd, agent, report string, ctx *core.Config, env platform.Env, cwd string) string {
	return observeReportSession(sd, agent, report, func() string { return core.WorkspaceID(ctx, env, cwd) })
}

// protectedMirror is the read-only core of the scratch-mirror recovery:
// the protected copy under the state dir, when it exists and is a regular
// nonempty file owned by this user (or of unknown owner), is the report's
// stand-in; no mirror is published here.
func protectedMirror(sd, report string) string {
	state, err := os.OpenRoot(sd)
	if err != nil {
		return report
	}
	defer state.Close()
	reports, err := mirrorDirectory(state, "reports", false)
	if err != nil {
		return report
	}
	defer reports.Close()
	name := filepath.Base(report)
	if info, err := reports.Lstat(name); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		uid := os.Getuid()
		owner, known := core.ScratchOwnerOf(info)
		if uid < 0 || (known && owner == uid) {
			return filepath.Join(sd, "reports", name)
		}
	}
	return report
}

// mirrorDirectory refuses final directory links before opening a confined root.
func mirrorDirectory(state *os.Root, name string, create bool) (*os.Root, error) {
	info, err := state.Lstat(name)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = state.Mkdir(name, 0777); err != nil && !os.IsExist(err) {
			return nil, err
		}
		info, err = state.Lstat(name)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a real directory; links are not followed", name)
	}
	if mirrorBeforeOpenDir != nil {
		mirrorBeforeOpenDir(state, name)
	}
	dir, err := state.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	// The name may have been swapped for a link between the Lstat and the
	// open: only the very directory that was checked is used.
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = dir.Close()
		return nil, fmt.Errorf("%s changed while it was being opened; links are not followed", name)
	}
	return dir, nil
}

// mirrorBeforeOpenDir lets a test act between the directory check and the
// open; nil in production.
var mirrorBeforeOpenDir func(state *os.Root, name string)

// linkMirrorFile is the native no-replace publication operation. Tests can
// interleave an operator writer at this boundary without replacing its result.
var linkMirrorFile = (*os.Root).Link

func publishMirror(dir *os.Root, name string, data []byte) error {
	tmp := ".soho-mirror-" + rand.Text() + ".tmp"
	file, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return linkMirrorFile(dir, tmp, name)
}

// mirrorReport publishes complete artifacts once, only after the caller settles.
func mirrorReport(sd, agent, report string, ctx *core.Config, env platform.Env, cwd string) {
	if core.Nowrite(env) {
		return
	}
	dir := filepath.Dir(report)
	if filepath.Base(dir) != "reports" || filepath.Base(filepath.Dir(filepath.Dir(dir))) != "soho" || dir == filepath.Join(sd, "reports") {
		return
	}
	ws := core.WorkspaceID(ctx, env, cwd)
	scratch := core.ScratchReportsDir(env, ws)
	if !strings.HasPrefix(report, scratch+string(os.PathSeparator)) {
		return
	}
	if _, err := core.PrivateScratchReports(env, ws, core.ScratchFix); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			sendWarning("wait: the report of '" + agent + "' was refused and not copied to the state dir (" + err.Error() + ")")
		}
		return
	}
	data, err := core.ReadScratchReport(report)
	if err != nil {
		var refused *core.ScratchRefusedError
		if errors.As(err, &refused) {
			sendWarning("wait: the report of '" + agent + "' was refused and not copied to the state dir (" + err.Error() + ")")
		} else {
			sendWarning("mirror: could not copy " + filepath.Base(report) + " of '" + agent + "' to the state dir: " + err.Error())
		}
		return
	}
	if len(data) == 0 {
		return
	}
	if err := os.MkdirAll(sd, 0777); err != nil {
		return
	}
	state, err := os.OpenRoot(sd)
	if err != nil {
		return
	}
	defer state.Close()
	reports, err := mirrorDirectory(state, "reports", true)
	if err != nil {
		sendWarning("mirror: could not use the state reports dir: " + err.Error())
		return
	}
	// SOH-838: the evidence folder goes with its report.
	if scratchReports, err := os.OpenRoot(dir); err == nil {
		if err := mirrorEvidence(scratchReports, reports, report); err != nil {
			sendWarning("mirror: could not copy " + core.ReportEvidenceName(filepath.Base(report)) + " of '" + agent + "' to the state dir: " + err.Error())
		}
		_ = scratchReports.Close()
	}
	dirs := map[string]*os.Root{"reports": reports}
	defer func() {
		for _, root := range dirs {
			_ = root.Close()
		}
	}()
	base := filepath.Base(report)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	jobs := [][4]string{{report, "reports", base, ""}, {filepath.Join(dir, stem+".brief.md"), "briefs", stem + ".md", ""}, {filepath.Join(dir, stem+".dispatch.json.snapshot"), "briefs", stem + ".dispatch.json.snapshot", "optional"}, {filepath.Join(dir, stem+".dispatch.json"), "briefs", stem + ".dispatch.json", "optional"}}
	for _, job := range jobs {
		src, folder, name := job[0], job[1], job[2]
		dst := filepath.Join(sd, folder, name)
		body := data
		if src != report {
			body, err = core.ReadScratchReport(src)
			if job[3] != "" && errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				var refused *core.ScratchRefusedError
				if errors.As(err, &refused) {
					sendWarning("mirror: refused " + filepath.Base(src) + " of '" + agent + "', not copied to the state dir (" + err.Error() + ")")
				} else {
					sendWarning("mirror: could not copy " + filepath.Base(src) + " of '" + agent + "' to the state dir: " + err.Error())
				}
				continue
			}
		}
		target := dirs[folder]
		if target == nil {
			target, err = mirrorDirectory(state, folder, true)
			if err != nil {
				sendWarning("mirror: could not use state " + folder + ": " + err.Error())
				continue
			}
			dirs[folder] = target
		}
		keep := func() {
			if info, e := target.Lstat(name); e == nil && info.Mode().IsRegular() {
				if existing, e := target.ReadFile(name); e == nil && string(existing) == string(body) {
					return
				}
			}
			pair := fmt.Sprintf("%s\t%x", dst, sha256.Sum256(body))
			kept, _ := readWaitFile(sd, agent, "mirror-kept")
			for _, line := range strings.Split(kept, "\n") {
				if line == pair {
					return
				}
			}
			sendWarning("kept " + dst + ": it differs from " + src + ", which was not copied over it; the state dir keeps its first copy. To take the new one, compare the two and delete " + dst + ": the next wait or status copies it again")
			if kept != "" {
				kept += "\n"
			}
			// The marker only spares a repeated warning: a failed write leaves
			// the mirror best-effort, so the warning may repeat.
			if os.MkdirAll(filepath.Join(sd, "wait"), 0o777) == nil {
				_ = os.WriteFile(filepath.Join(sd, "wait", agent+".mirror-kept"), []byte(kept+pair+"\n"), 0o666)
			}
		}
		if _, err := target.Lstat(name); err == nil {
			keep()
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			sendWarning("mirror: could not inspect " + dst + ": " + err.Error())
			continue
		}
		if err := publishMirror(target, name, body); err != nil {
			if errors.Is(err, os.ErrExist) {
				keep()
			} else {
				sendWarning("mirror: could not copy " + filepath.Base(src) + " of '" + agent + "' to the state dir: " + err.Error())
			}
		}
	}
}

const wakeCheckpointDefaultMinutes = 30

// wakeCheckpointTimeout resolves the timeout used by a --wake child. The
// global key supplies the default; a role override supplies that role's
// checkpoint, and the largest value wins when several agents are watched.
// Invalid values fall back to 30 minutes with one warning for this command.
func wakeCheckpointTimeout(agents []string, sd string, ctx *core.Config, env platform.Env) float64 {
	var timeout = math.NaN()
	warned := false
	maxMinutes := uint64(^uint64(0)>>1) / 60000
	for _, agent := range agents {
		role := TaskRole(sd, agent)
		key := "wake_checkpoint_minutes"
		raw := ""
		if role != "" {
			roleKey := "role_" + strings.ReplaceAll(role, "-", "_") + "_wake_checkpoint_minutes"
			raw = core.Cfg(ctx, roleKey, "", env)
			if raw != "" {
				key = "role." + role + ".wake_checkpoint_minutes"
			}
		}
		if raw == "" {
			raw = core.Cfg(ctx, "wake_checkpoint_minutes", "30", env)
		}
		minutes, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || !uintPattern.MatchString(raw) || minutes == 0 || minutes > maxMinutes {
			if !warned {
				fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for %s; using the default 30\n", raw, key)
				warned = true
			}
			minutes = wakeCheckpointDefaultMinutes
		}
		milliseconds := minutes * 60000
		if math.IsNaN(timeout) || float64(milliseconds) > timeout {
			timeout = float64(milliseconds)
		}
	}
	return timeout
}

func CmdWait(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	return cmdWait(argv, ctx, env, cwd, nil)
}

// CmdWaitWithGuardOrigin is CmdWait with the caller's worktree origin matcher
// for the read-only behavior guard advisory of a done settlement. The matcher
// is passed as a value; a nil matcher keeps CmdWait's behavior exactly.
func CmdWaitWithGuardOrigin(argv []string, ctx *core.Config, env platform.Env, cwd string, matches gittree.GuardOriginMatcher) int {
	return cmdWait(argv, ctx, env, cwd, matches)
}

// completeTaskReportForMissingRoster returns the task pointer's current
// report when its bytes already carry the completion contract. A roster row
// is not needed for this evidence check: RecordedTaskRole and the report
// readers use the pointer and its approved report roots.
func completeTaskReportForMissingRoster(sd, agent string) (string, bool) {
	pointer := taskreport.ReadTaskReportPointer(sd, agent)
	if pointer == nil {
		return "", false
	}
	current, ok := pointer.Get("current")
	path, ok := current.(string)
	if !ok || path == "" || path != core.LastReport(sd, agent) {
		return "", false
	}
	report := core.FollowReportPointer(sd, agent, path)
	if report == "" || strings.HasSuffix(report, ".part") {
		return "", false
	}
	if reportCompleteForTask(sd, agent, report) || atomicReportFinished(sd, agent, report) {
		return report, true
	}
	return "", false
}

func cmdWait(argv []string, ctx *core.Config, env platform.Env, cwd string, matches gittree.GuardOriginMatcher) int {
	agents := []string{}
	timeout := float64(math.NaN())
	any := false
	wake := false
	add := false
	observe := false
	// SOH-769: the output format is parsed once, with the other wait flags,
	// and becomes the process output state (waitWriter) the emit seams hold;
	// an invalid value exits 2 here, before any wait runs.
	format := ""
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch arg {
		case "--timeout":
			if i+1 >= len(argv) {
				core.DieFriction("wait: --timeout expects a value", 2, "", "wait")
			}
			raw := argv[i+1]
			ms, ok := core.ParseTimeoutMS(raw)
			if !ok {
				core.DieFriction("wait: --timeout expects milliseconds or a duration such as 90s, 30m or 2h, got '"+raw+"'", 2, "", "wait")
			}
			timeout = float64(ms)
			// A unit names the intent: only a unitless integer warns.
			if core.IsPlainTimeoutMS(raw) {
				core.WarnShortTimeout("wait", frictionLogFile, ms)
			}
			i++
		case "--any":
			any = true
		case "--wake":
			wake = true
		case "--add":
			add = true
		case "--observe":
			observe = true
		case "--format":
			if i+1 >= len(argv) {
				core.DieFriction("wait: --format expects a value", 2, "", "wait")
			}
			format = argv[i+1]
			if format != "concise" && format != "detailed" {
				core.DieFriction("wait: --format must be concise or detailed", 2, "", "wait")
			}
			i++
		default:
			if strings.HasPrefix(arg, "--") {
				core.DieFriction("wait: unknown option "+arg, 2, "", "wait")
			}
			agents = append(agents, arg)
		}
	}
	if len(agents) == 0 {
		core.DieFriction("wait: give at least one agent name", 2, "", "wait")
	}
	if wake && observe {
		core.DieFriction("wait: --wake and --observe do not combine: --observe is the probe the --wake child runs", 2, "", "wait")
	}
	if add && !wake {
		core.DieFriction("wait: --add needs --wake", 2, "", "wait")
	}
	var sd string
	if observe {
		var exists bool
		sd, exists = core.StateDirExisting(ctx, env, cwd)
		if exists {
			sd = core.StateDirInitExisting(ctx, env, cwd, sd)
		}
	} else {
		sd = core.StateDir(ctx, env, cwd)
	}
	for _, agent := range agents {
		if row := waitRosterLine(sd, agent); row == "" {
			if _, complete := completeTaskReportForMissingRoster(sd, agent); complete {
				continue
			}
			message := "agent '" + agent + "' is not in the roster (state dir: " + sd + ")"
			advice := ParentRosterHint("wait", agent, env)
			cause := RosterRefusalHint(agent, ctx, env, cwd)
			if advice != "" {
				fmt.Fprintf(platform.Stderr, "soho: %s%s%s\n", message, advice, cause)
				core.RecordFrictionError(message+cause, 3, frictionLogFile, "wait")
				return 3
			}
			core.DieFriction(message+cause, 3, "", "wait")
		}
	}
	if math.IsNaN(timeout) && !wake {
		for _, agent := range agents {
			role := TaskRole(sd, agent)
			if ms := core.RoleTimeoutMs(role, ctx, env, cwd); float64(ms) > timeout || math.IsNaN(timeout) {
				timeout = float64(ms)
			}
		}
	}
	// cmdWait turns every DieError out of waitFor into dieFriction, the
	// empty one included: die prints "soho: " and the log gets an
	// error(exit N) line with no text.
	defer func() {
		value := recover()
		if value == nil {
			return
		}
		if exitErr, ok := value.(*platform.ExitError); ok && !exitErr.Friction {
			if exitErr.Msg == "" {
				core.RecordFrictionError("", exitErr.Code, frictionLogFile, "wait")
				_, _ = fmt.Fprint(platform.Stderr, "soho: \n")
			} else {
				exitErr.Friction = true
			}
		}
		panic(value)
	}()
	if wake {
		return cmdWake(agents, timeout, any, add, ctx, env, cwd, sd, waitWriter{format: format})
	}
	return waitForWithGuardOrigin(agents, sd, ctx, env, timeout, any, observe, cwd, matches, waitWriter{format: format})
}

// WorkerCwdStat is the filesystem boundary for cwd checks, injectable in tests.
var WorkerCwdStat = os.Stat

// WorkerCwdGone confirms absence or a non-directory; unreadable is not gone.
func WorkerCwdGone(cwd string) bool {
	if cwd == "" {
		return false
	}
	info, err := WorkerCwdStat(cwd)
	return os.IsNotExist(err) || (err == nil && !info.IsDir())
}

var (
	printenvRE     = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])printenv +(\S+)`)
	envVarNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	missingKeyTail = ".,;:)]}'\"`"
)

// appendMissingKeyHint adds one sentence to a provider cause when the
// assistant's message names the variable its key lookup printed
// (`… from shell command: printenv NAME`, as pi reports a missing key). The
// name is read from the redacted message before the cause is truncated, so a
// cut-off name never reaches the hint; a token that is not a plain variable
// name adds nothing. Only the name is read: the variable's value never is.
// advice ends the sentence (loginShellAdvice).
func appendMissingKeyHint(cause, message, advice string) string {
	m := printenvRE.FindStringSubmatch(strings.Join(strings.Fields(message), " "))
	if m == nil {
		return cause
	}
	name := strings.TrimRight(m[1], missingKeyTail)
	if !envVarNameRE.MatchString(name) {
		return cause
	}
	// The hint keeps the cause within its 200-unit limit: the provider's text
	// is shortened to make room, and a hint that cannot fit is left out. It
	// never suggests --env-from: that hand-off is for non-secret metadata,
	// because Core retains the values.
	hint := "no " + name + " in the worker: native workers skip your shell profile" + advice
	if len(hint) > maxCauseUnits-len(". ") {
		return cause
	}
	room := maxCauseUnits - len(hint) - len(". ")
	if len(cause) > room {
		cause = strings.TrimRight(cause[:room], " ")
	}
	sep := " "
	if !strings.HasSuffix(cause, ".") && !strings.HasSuffix(cause, "!") && !strings.HasSuffix(cause, "?") {
		sep = ". "
	}
	return cause + sep + hint
}

// loginShellAdvice names the login_shell key that decides for the worker's
// assistant, read from its roster row; a row without a kind gets the general
// key. An assistant that cannot use the login shell gets no advice: turning a
// key on would warn again or refuse its next spawn.
func loginShellAdvice(row string, ctx *core.Config, env platform.Env) string {
	kind := ""
	if fields := strings.Split(row, "\t"); len(fields) > 2 {
		kind = fields[2]
	}
	if core.LoginShellUnsupported(kind) {
		return ""
	}
	return core.LoginShellFor(ctx, kind, env).NameKey("; set login_shell=on")
}

// maxCauseUnits is the provider cause's limit, the same 200 units
// text.SanitizeCause enforces; the cause and the hint are printable ASCII
// here, so bytes and UTF-16 units agree.
const maxCauseUnits = 200

// AgentNameRE is the single definition of the worker-name rule spawn
// enforces (1-32 characters: a lowercase letter, then a-z, 0-9, _ or -).
// It is declared here, not in spawn, because spawn already depends on wait
// through dispatch: wait cannot import spawn without an import cycle.
// spawn re-exports it for its own callers and for the CLI.
var AgentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidAgentName reports whether name satisfies the spawn-name rule.
func ValidAgentName(name string) bool { return AgentNameRE.MatchString(name) }

// rosterNameLookupTimeout bounds the one terminal list a roster refusal
// spends on the hc hint: an unreachable Core must not delay the exit.
const rosterNameLookupTimeout = 1500 * time.Millisecond

// RosterRefusalHint appends at most one cause to a missing-roster refusal:
// the invalid name that spawn could never have opened, or, under hc, a live
// terminal of the caller's own name that release left outside the roster.
// It is advisory: an unreadable terminal list leaves the refusal unchanged.
func RosterRefusalHint(name string, ctx *core.Config, env platform.Env, cwd string) string {
	if reason := invalidAgentNameReason(name); reason != "" {
		return reason
	}
	return releasedChildReason(name, ctx, env, cwd)
}

// invalidAgentNameReason names why spawn never opened an invalid name. The
// name is printed only after the check and is flattened, ASCII-only and
// bounded like the other message values, so a hostile argument cannot add a
// line or a control byte to the refusal.
func invalidAgentNameReason(name string) string {
	if ValidAgentName(name) {
		return ""
	}
	cause := "only a-z, 0-9, _ and - are allowed"
	if len([]rune(name)) > 32 {
		cause = "longer than 32 characters"
	} else if name == "" {
		cause = "must start with a lowercase letter"
	} else {
		for i, r := range name {
			if i == 0 {
				if r < 'a' || r > 'z' {
					cause = "must start with a lowercase letter"
					break
				}
				continue
			}
			if !isValidAgentNameTail(r) {
				break
			}
		}
	}
	return "; '" + text.SanitizeCause(name) + "' is not a valid agent name (" + cause + "), so spawn never opened it"
}

func isValidAgentNameTail(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-'
}

// ReleasedPaneRegistered reports whether the released-panes registry has a
// row for exactly this name and terminal address. That is the same identity
// rule core.FindOrphan applies when soho release <name> --close looks up a
// terminal, so a hint or warning backed by this check never suggests a close
// command that would refuse. A missing or unreadable registry registers no
// pane.
func ReleasedPaneRegistered(name, pane string, ctx *core.Config, env platform.Env, cwd string) bool {
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if row.Name == name && row.Pane == pane {
			return true
		}
	}
	return false
}

// releasedChildReason names a live terminal with this name whose name and
// address are recorded in the released-panes registry and, under hc, whose Core
// parent is the caller terminal. A same-named terminal parented elsewhere, or
// one release never registered, adds nothing; this check never closes
// anything. It names the dispatch that takes the worker back only when the
// registry holds a whole roster row, and on legacy it speaks only then.
func releasedChildReason(name string, ctx *core.Config, env platform.Env, cwd string) string {
	hcMode := core.TransportMode(ctx, env) == "hc"
	caller := env.Get("HC_TERMINAL_ID")
	if hcMode && caller == "" {
		return ""
	}
	// Legacy lists only for a name the registry holds.
	reusable := map[string]bool{}
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if _, whole := row.StoredFields(); row.Name == name && (whole || hcMode) {
			reusable[row.Pane] = whole
		}
	}
	if !hcMode && len(reusable) == 0 {
		return ""
	}
	reply := backend.New(env).Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: rosterNameLookupTimeout})
	if reply.Err != nil || !reply.Valid {
		return ""
	}
	for _, terminal := range reply.Value {
		if terminal.Name != name || hcMode && (!terminal.ParentKnown || terminal.Parent != caller || terminal.NativeState != "live") {
			continue
		}
		whole, registered := reusable[terminal.PaneID]
		if !registered {
			continue
		}
		safe := text.SanitizeCause(name)
		again := ""
		if whole {
			again = ", or use it again with: soho dispatch " + safe + " <brief>"
		}
		return "; terminal " + text.SanitizeCause(terminal.PaneID) + " named '" + safe +
			"' is still open outside the roster (released without --close); close it with: soho release " + safe + " --close" + again
	}
	return ""
}

// ReleasedWorkerLine is the stderr line of a read-only command that names a
// worker released without --close, or "" when the registry has no row for it.
func ReleasedWorkerLine(command, name string, ctx *core.Config, env platform.Env, cwd string) string {
	for _, row := range core.ReleasedPanes(ctx, env, cwd) {
		if row.Name != name {
			continue
		}
		if hint := releasedChildReason(name, ctx, env, cwd); hint != "" {
			return "soho: " + command + ": " + strings.TrimPrefix(hint, "; ")
		}
		break
	}
	return ""
}

var chromiumLogLine = regexp.MustCompile(`^\[\d+:\d+:\d{4}/[\d.]+:(ERROR|WARNING):`)

// commandProgramRE is the only shape of a program token the hint prints
// (SOH-819 stage 1, round 2): a whitelisted token of at most 128 characters.
// The class carries no "=" and no shell metacharacter, so an assignment such
// as NAME=value, a control rune and a quoted or escaped token all fail it.
// Screen text is untrusted: only the base name of a token that matches whole
// ever reaches the warning.
var commandProgramRE = regexp.MustCompile(`^[A-Za-z0-9._+/-]{1,128}$`)

// The recognised command-row markers (SOH-819 stage 1, round 2), matched
// literally as the trimmed line's prefix: commandPromptPrefix is the
// pi/codex/plain-shell prompt line, commandRanPrefix and commandRunningPrefix
// the codex rows, commandStarCallPrefix and commandCallPrefix the claude
// tool-call row with and without its bullet. There is no parsing behind a
// row: the program is the first whitespace-separated token of the row's
// command text, never an argument, an assignment value or a wrapper operand.
const (
	commandPromptPrefix   = "$ "
	commandRanPrefix      = "\u2022 Ran "
	commandRunningPrefix  = "\u2022 Running "
	commandStarCallPrefix = "\u23fa Bash("
	commandCallPrefix     = "Bash("
)

// visibleCommandHint names the program of the newest command row in the
// frame the warnings already sampled (SOH-819): it scans the whole frame
// bottom-up, takes the newest row only and reads nothing new. Only the
// program is printed, never the arguments, so there is nothing to redact.
// Screen text is untrusted: the whitelisted token's base name is all that is
// returned. It returns "" when no row matches, and also when the newest row
// has no printable program token — an older row is never a fallback.
func visibleCommandHint(frame string) string {
	lines := strings.Split(strings.TrimSpace(idleANSI.ReplaceAllString(frame, "")), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		cmd, ok := commandRowText(strings.TrimSpace(lines[i]))
		if !ok {
			continue
		}
		if program := commandProgramName(cmd); program != "" {
			return "; last visible command: " + program + " (read the terminal for its arguments)"
		}
		return ""
	}
	return ""
}

// commandRowText returns the command text of one recognised command row and
// whether the trimmed line is such a row. The line must start with one of the
// markers, so output text that merely contains "Bash(" is not a row. A claude
// call keeps its text only when the line carries the closing parenthesis, so
// an incomplete newer call does not replace the last complete command; the
// parenthesis is stripped, never parsed.
func commandRowText(line string) (string, bool) {
	prefixes := [...]string{commandPromptPrefix, commandRanPrefix, commandRunningPrefix, commandStarCallPrefix, commandCallPrefix}
	for _, prefix := range prefixes {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		cmd := line[len(prefix):]
		if strings.HasSuffix(prefix, "(") {
			if !strings.HasSuffix(cmd, ")") {
				return "", false
			}
			cmd = cmd[:len(cmd)-1]
		}
		return cmd, true
	}
	return "", false
}

// commandProgramName returns the base name of the row's first token, or ""
// when the row has no token or the token is not a whitelisted program name.
// The whole token is validated before its base name is taken, so a control
// rune in a path directory is rejected too. Only ASCII whitespace separates
// tokens: a Unicode space rune (U+0085 and friends) inside a token makes the
// token unprintable, so the row gives no hint.
func commandProgramName(cmd string) string {
	cmd = strings.TrimLeft(cmd, " \t\n\r\v\f")
	token := cmd
	if i := strings.IndexAny(cmd, " \t\n\r\v\f"); i >= 0 {
		token = cmd[:i]
	}
	if !commandProgramRE.MatchString(token) {
		return ""
	}
	if i := strings.LastIndex(token, "/"); i >= 0 {
		token = token[i+1:]
	}
	if token == "" {
		return ""
	}
	return token
}

// foregroundProcessHint looks for recent process output on an already stuck
// screen. The text is advisory and the screen does not establish ownership.
func foregroundProcessHint(screen string) string {
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	for _, line := range lines[max(0, len(lines)-8):] {
		line = strings.TrimSpace(line)
		if chromiumLogLine.MatchString(line) ||
			strings.HasPrefix(line, "DevTools listening on ws://") ||
			strings.HasPrefix(line, "Server listening on http://") ||
			strings.HasPrefix(line, "Server listening on https://") {
			return ". Browser or server output is still visible. If a foreground process is blocking the turn, use soho procs stop <pid> for a verified process you started and registered"
		}
	}
	return ""
}

// claudeStreamSettledGate authorizes only the built-in stream branch of the
// existing scan: a Claude roster row with a readable visible frame carrying
// the exact signed stop, completed-turn footer and bare composer. Auth,
// configured, capacity and all other diagnoses are selected by the scan
// without consulting this gate. No extra read or write happens here.
func claudeStreamSettledGate(sd, agent, row, report, kind string, env platform.Env, frame transport.Reply[string]) func(string) string {
	return func(string) string {
		if kind != "claude" || env.Get("SOHO_TRANSPORT") == "hc" || !frame.Valid || frame.Err != nil ||
			core.RosterLine(sd, agent) != row || reportNonEmpty(sd, agent, report) {
			return ""
		}
		visible := strings.TrimRight(strings.ReplaceAll(frame.Value, "\r\n", "\n"), "\n \t")
		_, cause := provider.ClaudeStreamStop(visible)
		return cause
	}
}

// managedApprovalTool reads one positive approval fact from the exact Core
// observation that established a blocked managed native OMP worker. The roster
// pane, the private binding, the live launch record, the current session and
// the pending fact must all name the same launch. A recorded category is
// returned only for that exact observation; it is never an input or readiness
// decision.
func managedApprovalTool(ctx context.Context, sd, agent string, st stateProbe, svc transport.Services, env platform.Env, sample *probeScreen) string {
	if env.Get("SOHO_TRANSPORT") != "hc" || st.State != "blocked" || sample == nil {
		return ""
	}
	fields := strings.Split(core.RosterLine(sd, agent), "\t")
	if len(fields) < 3 || fields[1] == "" || fields[2] != "omp" {
		return ""
	}
	pane := fields[1]
	binding, ok := ompevents.ReadLaunchState(ctx, sd, agent)
	if !ok || binding.Terminal != pane {
		return ""
	}
	observed := svc.Runtime.Get(ctx, transport.Target{ID: pane}, transport.Call{Timeout: herdr.Timeout})
	if observed.Err != nil || !observed.Valid {
		return ""
	}
	record := observed.Value
	if record.Target.ID != pane || record.PaneID != pane || record.Name != agent ||
		record.State != "blocked" || record.NativePID <= 0 ||
		!launchprofile.OMPNativeManagedObserved(record.LaunchProfile, record.Reported, record.ReporterApp, record.NativeState, record.NativePID) {
		return ""
	}
	caller := svc.Runtime.Caller()
	if record.WorkspaceID == "" || (caller.WorkspaceID != "" && record.WorkspaceID != caller.WorkspaceID) ||
		(record.ParentKnown && record.Parent != "" && record.Parent != caller.PaneID) {
		return ""
	}
	records, ok := ompevents.ReadAll(ctx, binding.EventFile, filepath.Dir(binding.EventFile))
	if !ok {
		return ""
	}
	session, ok := ompevents.CurrentCoreSession(records, pane, record.NativePID, binding.Generation)
	if !ok || session == "" {
		return ""
	}
	tool, pending, known := ompevents.PendingApproval(ctx, sd, binding.Generation, ompevents.DecisionExpectation{
		Generation: binding.Generation, Terminal: pane, Session: session, PID: record.NativePID,
	})
	if !known || !pending {
		return ""
	}
	return tool
}

// footerBackgroundTaskMatch is the anchor of the shipped opencode default
// (GitHub #549 review, F1): the live child counters only mean a running task
// on the prompt footer row itself, the last non-empty line of the screen.
// The row above it is joined to the footer solely so a footer the pane wraps
// in two still matches, and only when the match itself spans that wrap
// boundary; a complete counter on a transcript row is quoted text, not a
// live footer, even immediately above the footer — the same rule the codex
// dialog check uses for its footer row.
func footerBackgroundTaskMatch(re *regexp.Regexp, screen string) string {
	lines := LastNonEmptyLines(screen, 2)
	if len(lines) == 0 {
		return ""
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if loc := re.FindStringIndex(last); loc != nil {
		return backgroundTaskSnippet(last, loc)
	}
	if len(lines) < 2 {
		return ""
	}
	prev := strings.TrimSpace(lines[len(lines)-2])
	joined := prev + " " + last
	for _, loc := range re.FindAllStringIndex(joined, -1) {
		if loc[0] < len(prev) && loc[1] > len(prev)+1 {
			return backgroundTaskSnippet(joined, loc)
		}
	}
	return ""
}

// backgroundTaskSnippet cuts one matched span to the notice's cap.
func backgroundTaskSnippet(text string, loc []int) string {
	snippet := []rune(text[loc[0]:loc[1]])
	if len(snippet) > backgroundTaskSnippetMax {
		snippet = snippet[:backgroundTaskSnippetMax]
	}
	return string(snippet)
}

// settledReportPointer reads the current task pointer of an agent, the
// identity source settledCitationRoot and the evidence audit share.
func settledReportPointer(sd, agent string) *jsonjs.Object {
	return taskreport.ReadTaskReportPointer(sd, agent)
}

// waitRosterLine distinguishes an absent row from an unreadable roster. The
// legacy reader returns an empty row for both; the strict read is needed only
// after that empty result so ordinary waits keep their existing fast path.
func waitRosterLine(sd, agent string) string {
	if row := core.RosterLine(sd, agent); row != "" {
		return row
	}
	lines, err := core.StrictRosterLines(sd)
	if err != nil {
		core.DieFriction(err.Error(), 4, "", "wait")
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "#") {
			continue
		}
		fields := strings.Split(lines[i], "\t")
		if len(fields) > 0 && fields[0] == agent {
			return lines[i]
		}
	}
	return ""
}
