package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transcript"
	"github.com/djalmajr/soho/internal/transport"
)

// compactPollInterval is the pause between the compact's screen reads.
const compactPollInterval = 2 * time.Second

// compactBudget is shared by every call and pause, including retries and
// restoration. Its real clock is independent of the proof polling clock.
type compactBudget struct {
	ctx              context.Context
	svc              transport.Services
	account          transport.Services // svc with the account of the worker
	screen           string
	thinkingChanged  bool
	thinkingRestored bool
	transcriptState  string
	transcriptPath   string
}

type compactDeadlineExceeded struct{}

var compactContext = context.WithTimeout
var compactSleep = func(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

func (b *compactBudget) check() {
	if b.ctx.Err() != nil {
		panic(compactDeadlineExceeded{})
	}
}

func (b *compactBudget) sleep(d time.Duration) {
	b.check()
	compactSleep(b.ctx, d)
	b.check()
}

func (b *compactBudget) state(agent string) stateProbe {
	b.check()
	rep := b.svc.Runtime.Get(b.ctx, transport.Target{ID: agent}, transport.Call{Timeout: herdr.Timeout})
	b.check()
	return stateFromReply(rep)
}

func (b *compactBudget) readOK(agent, source string, lines *int) (string, bool) {
	b.check()
	rep := b.svc.Runtime.Read(b.ctx, transport.Target{ID: agent}, transport.Read{Source: source, Lines: lines}, transport.Call{Timeout: herdr.Timeout})
	b.check()
	if rep.Err != nil {
		return "", false
	}
	b.screen = rep.Value
	return rep.Value, true
}

func (b *compactBudget) read(agent, source string, lines *int) string {
	s, _ := b.readOK(agent, source, lines)
	return s
}

func (b *compactBudget) sendText(pane, text string) bool {
	b.check()
	ok := b.svc.Terminal.SendText(b.ctx, transport.Target{ID: pane}, text, transport.Call{Timeout: herdr.Timeout}).Value
	b.check()
	return ok
}

func (b *compactBudget) sendKeys(pane, keys string) bool {
	b.check()
	ok := b.svc.Runtime.Keys(b.ctx, transport.Target{ID: pane}, keys, true, transport.Call{Timeout: herdr.Timeout}).Value
	b.check()
	return ok
}

// accountServices is svc for reads that depend on the worker's account: when
// the roster row records a config_dir, a backend that resolves the assistant's
// files in that directory; otherwise svc itself.
func accountServices(svc transport.Services, env platform.Env, kind string, fields []string) transport.Services {
	if dir, err := spawn.RosterConfigDir(fields); err != nil || dir == "" {
		return svc
	}
	return backend.New(spawn.LiveWorkerEnv(env, kind, fields))
}

func (b *compactBudget) transcript(agent string) string {
	b.check()
	path := b.account.Legacy.ClaudeTranscriptPath(b.ctx, transport.Target{ID: agent}).Value
	b.check()
	b.transcriptPath = path
	b.transcriptState = "missing"
	if path != "" {
		b.transcriptState = "unreadable"
	}
	return path
}

func (b *compactBudget) boundaries(path string) (int, bool) {
	b.check()
	n, ok := transcript.CountClaudeCompactBoundaries(path, b.ctx)
	b.check()
	if ok {
		b.transcriptState = "counted"
	} else {
		b.transcriptState = "unreadable"
	}
	return n, ok
}

// compactComposerWindow is how long the composer confirm waits, after each
// Enter, for the /compact line to leave the codex composer, one poll per
// second, before a second Enter is tried.
const compactComposerWindow = 5 * time.Second

// compactComposerPoll is the pause between the composer re-reads while
// waiting for the /compact line to leave the codex composer.
const compactComposerPoll = time.Second

const compactScreenLines = 40

// compactThinkingTaps caps the shift+tab presses in one direction while the
// compact turns pi's thinking off before the /compact or restores it after.
const compactThinkingTaps = 8

// compactProofByKind holds the compaction proof each supported kind prints
// after `/compact`; a kind without an entry has no verified compact command.
// The proof only counts below the line where `/compact` was sent: an earlier
// compaction on the screen is not proof of this one.
// compactOpenCodeMenuWindow is how long the compact waits for opencode's
// command menu to show up in the visible screen after the /compact text is
// sent, before treating the menu as absent.
const compactOpenCodeMenuWindow = 2 * time.Second

// compactOpenCodeMenuPoll is the pause between visible-screen reads while
// waiting for opencode's command menu.
const compactOpenCodeMenuPoll = 200 * time.Millisecond

// compactPiRunning is what pi shows while its compaction is still running.
const compactPiRunning = "Compacting context"

// compactOpenCodeProofMarker is a non-empty proof marker for opencode: its
// compaction proof is the line regex compactOpenCodeDoneRE, not a substring,
// so compactRun routes opencode to the regex. Keeping the marker non-empty
// lets the "verified compact command" check pass for opencode (cmdCompact and
// dispatch) while a kind without an entry still gets the no-verified message.
const compactOpenCodeProofMarker = "opencode: compactOpenCodeDoneRE"

// compactOpenCodeDoneRE matches the opencode line that closes a compaction,
// with the leading spaces trimmed away:
// `▣ Compaction · <model> · <duration>`. A line without the duration (the
// compaction still running) is not proof.
var compactOpenCodeDoneRE = regexp.MustCompile(`^\x{25A3}\s+Compaction\s+\x{B7}\s+.+\s+\x{B7}\s+\d\S*(\s+\d\S*)*\s*$`)

// OMP prints the same collapsed divider on macOS and Linux with different
// shortcut labels. Match the whole divider, varying only the border widths.
var compactOMPDoneRE = regexp.MustCompile(`^─+ 📷 soft-compacted · (?:⌃O|Ctrl\+O) ─+[ \t]*$`)

// compactOpenCodeMenuLineRE matches a line of opencode's command menu, the
// popup above the input box after / is typed: a box border, one space, and
// the command name. The input box itself pads with two spaces, so the text
// typed there does not match.
var compactOpenCodeMenuLineRE = regexp.MustCompile(`^[│┃] /(\S+)`)

// compactProofByKind holds the compaction proof each supported kind prints
// after `/compact`; a kind without an entry has no verified compact command.
// For the kinds that echo the command (claude, codex) the proof only counts
// when it is new since the pre-send read (a new line, a grown count, or below
// a grown echo count): an earlier compaction on the screen is not proof of
// this one. pi and opencode do not echo it, so their proof counts a line that
// was not on screen before the send, and opencode also when its count of
// proof lines grows.
var compactProofByKind = map[string]string{
	"claude":   "Compacted",
	"codex":    "Context compacted",
	"pi":       "Compacted from",
	"opencode": compactOpenCodeProofMarker,
	"omp":      "omp: compactOMPDoneRE",
}

var compactPiFooterRE = regexp.MustCompile(`(?:^|\s)(\d{1,3}(?:\.\d+)?%|\?)/\d+(?:\.\d+)?[kKmM](?:\s|$)`)

// compactPiContext reads only below the last input-box border, within the
// two-line pi footer. A gauge in the scrolled history is not a reading.
func compactPiContext(screen string) (percent float64, unknown, ok bool) {
	lines := compactLines(screen)
	tail := make([]string, 0, 3)
	for i := len(lines) - 1; i >= 0 && len(tail) < 3; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			tail = append(tail, line)
		}
	}
	for i, line := range tail {
		if len([]rune(line)) >= 3 && strings.Trim(line, "─━") == "" {
			for _, footer := range tail[:i] {
				if m := compactPiFooterRE.FindStringSubmatch(footer); m != nil {
					if m[1] == "?" {
						return 0, true, true
					}
					value, err := strconv.ParseFloat(strings.TrimSuffix(m[1], "%"), 64)
					return value, false, err == nil && value <= 100
				}
			}
			return 0, false, false
		}
	}
	return 0, false, false
}

// compactPiRestoreReserve leaves the larger of 15 seconds or 10% of the
// total deadline for restoration, but never more than half of what remains
// after the Enter, so a short budget still polls for the proof.
func compactPiRestoreReserve(timeout, remaining time.Duration) time.Duration {
	return max(0, min(max(15*time.Second, timeout/10), remaining/2))
}

func compactProof(kind string) string {
	return compactProofByKind[kind]
}

// compactCodexGaugeRE finds the context gauge in a line, with any N; the
// footer regexp below is what makes it valid.
var compactCodexGaugeRE = regexp.MustCompile(`Context (\d+)% used`)

// compactCodexFooterRE matches the context gauge of the codex footer:
// `Context 49% used · 475K window`, including a zero gauge with a window.
var compactCodexFooterRE = regexp.MustCompile(`Context (\d{1,3})% used\s*\x{B7}\s*\d+(?:\.\d+)?[KM] window`)

// compactCodexTruncatedFooterRE accepts a footer clipped after `used` or
// after the separator and a Unicode ellipsis. A clipped zero is not a reading:
// the footer also loses its window while a compaction is still running.
var compactCodexTruncatedFooterRE = regexp.MustCompile(`Context (\d{1,3})% used(?:\s*\x{B7}\s*\x{2026})?\s*$`)

// compactCodexWindowlessFooterRE is codex 0.164's zero footer after a
// compaction: the segment after the separator is metadata that starts with a
// letter (`weekly 95% left`), never a clipped window (`475K win…`) or an
// ellipsis, which start with a digit or a dot.
var compactCodexWindowlessFooterRE = regexp.MustCompile(`Context 0% used\s*\x{B7}\s*(\pL[^\x{B7}]*)`)

// compactCodexFooterLines is how many non-empty lines, counted from the
// bottom of the screen, are looked at: the composer line and the footer
// below it. A gauge-shaped text higher up (the history, a brief, a report) is
// not the footer.
const compactCodexFooterLines = 4

// compactCodexFooterMinBefore is the lowest gauge before the send that leaves
// room for a drop to mean a compaction.
const compactCodexFooterMinBefore = 10

// compactCodexContext reads the `Context N% used` gauge from the footer of a
// codex screen. The footer is the part below the composer line (the last line
// that starts with `›`) within the last compactCodexFooterLines non-empty
// lines; nothing above the composer is read, and without a composer there is
// no reading. The first line from the bottom with a gauge decides alone: with
// the window and N from 0 to 100 it gives N; a clipped footer gives N only
// from 1 to 100. Otherwise there is no reading and the search does not go on.
func compactCodexContext(screen string) (int, bool) {
	lines := compactLines(screen)
	var tail []string
	for i := len(lines) - 1; i >= 0 && len(tail) < compactCodexFooterLines; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			tail = append(tail, lines[i])
		}
	}
	// tail runs from the bottom up; the footer is what comes before the
	// composer in it.
	composer := -1
	for i, line := range tail {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "\u203a") {
			composer = i
			break
		}
	}
	for _, line := range tail[:max(composer, 0)] {
		if !compactCodexGaugeRE.MatchString(line) {
			continue
		}
		m := compactCodexFooterRE.FindStringSubmatch(line)
		truncated := m == nil
		if truncated {
			m = compactCodexTruncatedFooterRE.FindStringSubmatch(line)
		}
		if m == nil {
			return 0, false
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 100 || (truncated && n == 0) {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// compactCodexContextDropped reports the footer proof of a codex compaction:
// the gauge read before the send (base) was at least
// compactCodexFooterMinBefore and the gauge on this screen is at most half of
// it. A TUI scrolled up hides the `Context compacted` line, but the footer
// stays on the bottom of the screen.
func compactCodexContextDropped(base int, screen string) bool {
	if base < compactCodexFooterMinBefore {
		return false
	}
	now, ok := compactCodexContext(screen)
	return ok && now <= base/2
}

// compactCodexBelowThreshold is an idle-aware candidate when the summary
// floor prevents a near-threshold baseline from dropping by half. The caller
// must read idle or done in this observation before accepting the candidate.
func compactCodexBelowThreshold(base int, screen string) bool {
	now, ok := compactCodexContext(screen)
	if !ok || base < compactCodexFooterMinBefore || now >= compactCodexFooterMinBefore || now >= base {
		return false
	}
	lines := compactLines(screen)
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0 && nonEmpty < 15; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		nonEmpty++
		if strings.Contains(lines[i], "• Compacting context (") {
			return false
		}
	}
	return true
}

// compactCodexWindowlessZero is a candidate for idle-aware proof, never a
// parser reading. Codex 0.164 keeps this footer after a compaction; while
// working, or with a running marker in the last 15 non-empty lines, it is
// not proof. The caller must check the state from this observation.
func compactCodexWindowlessZero(screen string) bool {
	lines := compactLines(screen)
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0 && nonEmpty < 15; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		nonEmpty++
		if strings.Contains(lines[i], "• Compacting context (") {
			return false
		}
	}
	// Match the parser's footer region and first-gauge-from-bottom rule,
	// leaving compactCodexContext's windowless-zero contract unchanged.
	footer := ""
	nonEmpty = 0
	for i := len(lines) - 1; i >= 0 && nonEmpty < compactCodexFooterLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		nonEmpty++
		if strings.HasPrefix(line, "›") {
			m := compactCodexWindowlessFooterRE.FindStringSubmatch(footer)
			return m != nil && !compactCodexFooterRE.MatchString(footer)
		}
		if footer == "" && compactCodexGaugeRE.MatchString(line) {
			footer = line
		}
	}
	return false
}

// compactEnding is a screen line that ends the /compact wait without the
// kind's proof: a conversation with nothing to compact (a success without
// compaction) and a compaction that failed.
type compactEnding struct{ status, text string }

// compactEndingsByKind holds the ending texts next to the kind's proof, in
// the order they must be checked. pi lists the nothing-to-compact line first
// because that line also contains `Compaction failed:`; claude lists the
// failure first, so a failure on screen is the outcome reported.
var compactEndingsByKind = map[string][]compactEnding{
	"claude": {
		{status: "failed", text: "Error compacting conversation"},
		{status: "nothing-to-compact", text: "Not enough messages to compact."},
		{status: "nothing-to-compact", text: "No messages to compact"},
	},
	"pi": {
		{status: "nothing-to-compact", text: "Nothing to compact"},
		{status: "failed", text: "Compaction failed:"},
	},
}

func compactEndings(kind string) []compactEnding {
	return compactEndingsByKind[kind]
}

var compactOMPEmptyRE = regexp.MustCompile(`^ ?Warning: Nothing to compact \(no messages yet\)[ \t]*$`)
var compactOMPFailedRE = regexp.MustCompile(`^ ?Error: Compaction failed: \S.*$`)

// Quoted examples in visible fenced blocks are conversation content.
func compactOMPFrameLines(screen string) []string {
	lines := compactLines(screen)
	out := lines[:0]
	fence := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			rest := strings.TrimLeft(trimmed, trimmed[:1])
			fence = trimmed[:len(trimmed)-len(rest)]
			continue
		}
		out = append(out, line)
	}
	return out
}

func compactOMPProofCount(screen string) int {
	count := 0
	for _, line := range compactOMPFrameLines(screen) {
		if compactOMPDoneRE.MatchString(line) {
			count++
		}
	}
	return count
}

func compactOMPEndingNew(screen, before string) (status, line string) {
	old := map[string]int{}
	for _, candidate := range compactOMPFrameLines(before) {
		if compactOMPFailedRE.MatchString(candidate) || compactOMPEmptyRE.MatchString(candidate) {
			old[strings.TrimSpace(candidate)]++
		}
	}
	for _, candidate := range compactOMPFrameLines(screen) {
		failed := compactOMPFailedRE.MatchString(candidate)
		if !failed && !compactOMPEmptyRE.MatchString(candidate) {
			continue
		}
		ending := strings.TrimSpace(candidate)
		if old[ending] > 0 {
			old[ending]--
		} else if failed {
			return "failed", ending
		} else {
			status, line = "nothing-to-compact", ending
		}
	}
	return status, line
}

func compactPiTerminalFailure(screen, line string) bool {
	if !strings.HasPrefix(line, "Error: Compaction failed:") && !strings.HasPrefix(line, "Compaction failed:") {
		return false
	}
	start, end, recognized := provider.ComposerRegionBounds("pi", screen)
	for i, candidate := range compactLines(screen) {
		if strings.TrimSpace(candidate) == line && (!recognized || i < start || i >= end) {
			return true
		}
	}
	return false
}

func cmdCompact(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	agent := ""
	// Without --timeout the compact_timeout key sets the limit; the flag
	// below overrides it.
	timeoutMS := core.CompactTimeoutMS(ctx, env)
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "--timeout":
			if i+1 >= len(argv) {
				core.DieFriction("compact: --timeout expects a value", 2, frictionLogPath, "compact")
			}
			i++
			raw := argv[i]
			value, ok := core.ParseTimeoutMS(raw)
			if !ok || value <= 0 {
				core.DieFriction(fmt.Sprintf("compact: --timeout expects milliseconds or a duration such as 90s, 30m or 2h, got '%s'", raw), 2, frictionLogPath, "compact")
			}
			timeoutMS = value
			// A unit names the intent: only a unitless integer warns.
			if core.IsPlainTimeoutMS(raw) {
				core.WarnShortTimeout("compact", frictionLogPath, value)
			}
		default:
			if agent != "" {
				core.DieFriction(fmt.Sprintf("compact: unexpected argument '%s'", argv[i]), 2, frictionLogPath, "compact")
			}
			agent = argv[i]
		}
	}
	if agent == "" {
		core.DieFriction("compact: <agent> [--timeout MS]", 2, frictionLogPath, "compact")
	}
	// Run's read-only probe records an existing state directory in the
	// friction log path. Keep that result; only a missing directory needs the
	// read-only environment so this path cannot append to .gitignore.
	stateDirExists := frictionLogPath != ""
	stateEnv := env
	if !stateDirExists {
		stateEnv = env.Clone()
		stateEnv["SOHO_NOWRITE"] = "1"
	}
	sd := core.StateDirPath(ctx, stateEnv, cwd)
	if _, err := os.Stat(sd); os.IsNotExist(err) {
		message := fmt.Sprintf("agent '%s' is not in the roster (state dir: %s)", agent, sd)
		message += "; " + releaseCwdRule(cwd)
		core.DieFriction(message, 3, frictionLogPath, "compact")
	}
	line := core.RosterLine(sd, agent)
	if line == "" {
		message := fmt.Sprintf("agent '%s' is not in this skill's roster (spawn it first, or pass a name you spawned)", agent)
		message += "; " + releaseCwdRule(cwd)
		core.DieFriction(message, 3, frictionLogPath, "compact")
	}
	cols := strings.Split(line, "\t")
	at := func(i int) string {
		if i < len(cols) {
			return cols[i]
		}
		return ""
	}
	kind := at(2)
	if compactProof(kind) == "" {
		core.DieFriction(fmt.Sprintf("compact: kind '%s' has no verified compact command; release --close and spawn --fresh instead", kind), 2, frictionLogPath, "compact")
	}
	// Under native Core only the verified managed OMP branch is reachable.
	// Every other kind keeps the earlier refusal, and a roster row without a
	// known workspace or address cannot reach any input. The phase repeats
	// the full identity, argv, policy and observer join before the send.
	if env.Get("SOHO_TRANSPORT") == "hc" {
		if kind != "omp" {
			core.DieFriction("compact does not support transport=hc yet; set transport=herdr or see DJA-604", 2, frictionLogPath, "compact")
		}
		if at(1) == "" || core.WorkspaceID(ctx, env, cwd) == "" {
			core.DieFriction("compact: managed native OMP identity could not be proven from this workspace; nothing was sent", 2, frictionLogPath, "compact")
		}
		// Serialize a standalone compact with dispatch and reopen; dispatch
		// already holds the lock around its compact phase, so this applies
		// only to the standalone entry.
		unlock, err := workerLifecycleLock(sd, agent)
		if err != nil {
			core.DieFriction("compact: "+err.Error(), 4, frictionLogPath, "compact")
		}
		defer unlock()
	}
	return compactRun(agent, at(1), kind, at(3), at(11), at(8), timeoutMS, ctx, env, cwd, false)
}

// compactRun sends /compact once to a rostered worker through its pane and
// waits for a fresh proof of the compaction (claude, codex and pi: a proof
// line unseen since the pre-send read, a proof-line count that grew since
// the pre-send read, or a proof below the last /compact echo when the echo
// count grew since the pre-send read; a claude also counts when its session
// transcript gains a compact_boundary line, because the screen shows no
// confirmation; opencode counts its dated done line and OMP counts its
// collapsed dividers), then for the worker
// back at idle or done. It is the shared step behind the `compact`
// command and `dispatch --compact`. The caller must have checked the roster
// and the kind. A pi worker whose footer shows a thinking level gets it
// turned off with shift+tab before the send and the level back after the
// compaction (a timeout or a failure included); its result JSON then carries
// thinking_restored. A busy or unreachable worker dies (10, 4, 6); on
// success it
// prints the result JSON (a stderr line inside a dispatch) and returns 0,
// on timeout it prints the timeout JSON and returns 9; a claude or a pi with
// nothing to compact returns 0 with the nothing-to-compact result (a stderr
// line inside a dispatch), and a claude or a pi that reports a failed
// compaction returns 9 with the failed result and a warning that cites the
// failing screen line. An opencode worker gets its command menu checked
// before the Enter: only /compact on the first menu line runs it; a menu
// without /compact (an empty session) clears the box and reports
// nothing-to-compact (0), and /compact not on top or a missing menu clears
// the box and exits 4. A codex gets its composer checked right after the
// Enter, on the first proof poll (up to five seconds, one poll per second):
// a /compact that sits in the box, with no proof below the last /compact,
// means the Enter did not submit it (it can
// land before the TUI draws /compact and its command popup), so before any
// proof is trusted the line must leave the box; a second Enter gets the same
// check, and a line that stays in the box after both is cleared with ctrl+u
// and exits 4 (nothing was compacted). When the deadline runs out without proof or ending,
// one last read runs the same proofs (/compact is never sent again) and a
// claude timeout JSON carries a transcript field (counted, missing or
// unreadable) saying what the session transcript gave. It never uses `agent
// prompt` and never resends.
func compactRun(agent, pane, kind, role, lane, model string, timeoutMS int64, ctx *core.Config, env platform.Env, cwd string, inDispatch bool) int {
	return compactRunWithScreens(agent, pane, kind, role, lane, model, timeoutMS, ctx, env, cwd, inDispatch).Code
}

type compactStepResult struct {
	Code               int
	Screens            string
	PiFailure          *compactPiFailure
	PhaseMarkerRemoved bool
}

type compactPiFailure struct {
	Line     string
	JSON     string
	Worker   compactPiWorker
	Deadline time.Time
	// TerminalFailure carries the same native Pi terminal-error proof that
	// authorizes the same-worker fallback: true only when compactPiTerminalFailure
	// recognized the failure line outside the composer region. Loose text
	// matches on transcript prose never set it.
	TerminalFailure bool
}

// compactRecoveryRejoinHook is a test seam fired immediately before the
// in-dispatch compact send rejoins the proven first-use session. Production
// leaves it nil.
var compactRecoveryRejoinHook func()

// compactRunWithScreens carries the local diagnostic path to dispatch without
// changing standalone compact's stderr or JSON contract. An in-dispatch call
// may pass the editor proof the dispatch itself just made over a pending
// first-use recovery (GitHub #62 review F2): the compact phase then runs on
// that proof when its own admission re-joins the very same core identity.
// Standalone compact never passes a proof and keeps refusing on the mark.
func compactRunWithScreens(agent, pane, kind, role, lane, model string, timeoutMS int64, ctx *core.Config, env platform.Env, cwd string, inDispatch bool, ompRecoveryProof ...*managedOMPCoreID) (result compactStepResult) {
	// phaseStart is taken before the deadline starts, so the elapsed_ms a
	// timeout reports is never below the limit (a coarse clock included).
	phaseStart := time.Now()
	budgetCtx, cancel := compactContext(context.Background(), time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	budget := &compactBudget{ctx: budgetCtx, svc: backend.New(env), transcriptState: "missing"}
	budget.account = accountServices(budget.svc, env, kind, strings.Split(core.RosterLine(core.StateDirPath(ctx, env, cwd), agent), "\t"))
	before := ""
	timedOut := false
	var timeoutElapsed int64
	// Run after the deadline recovery and thinking restoration. One save
	// call covers both timeout exits without changing their result JSON.
	defer func() {
		if result.Code == 9 && timedOut {
			result.Screens = compactSaveTimeoutScreens(core.StateDirPath(ctx, env, cwd), agent, kind, timeoutElapsed, before, budget.screen, env)
		}
	}()
	defer func() {
		if value := recover(); value != nil {
			if _, expired := value.(compactDeadlineExceeded); !expired {
				panic(value)
			}
			timedOut = true
			timeoutElapsed = time.Since(phaseStart).Milliseconds()
			pairs := []any{"agent", agent, "kind", kind, "status", "timeout", "elapsed_ms", timeoutElapsed}
			if budget.thinkingChanged {
				pairs = append(pairs, "thinking_restored", budget.thinkingRestored)
				if !budget.thinkingRestored {
					core.Warn(fmt.Sprintf("compact: deadline exhausted before '%s' thinking could be restored; set it by hand before the next brief", agent), frictionLogPath, "compact")
				}
			}
			if kind == "pi" && strings.Contains(budget.screen, compactPiRunning) {
				pairs = append(pairs, "still_compacting", true)
				core.Warn(fmt.Sprintf("compact: '%s' is still compacting (%q on the last screen); do not send /compact again: wait and read its screen before the next brief", agent, compactPiRunning), frictionLogPath, "compact")
			}
			if kind == "claude" {
				// Reconcile a transcript removed during the idle wait without
				// starting another Herdr process after the deadline.
				if budget.transcriptPath != "" {
					if _, err := os.Stat(budget.transcriptPath); os.IsNotExist(err) {
						budget.transcriptState = "missing"
					}
				}
				pairs = append(pairs, "transcript", budget.transcriptState)
			}
			fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O(pairs...)))
			result.Code = 9
		}
	}()
	state := budget.state(agent)
	if state.State == "working" || state.State == "blocked" {
		core.DieFriction(fmt.Sprintf("compact: agent '%s' is %s; compact only an idle worker", agent, state.State), 10, frictionLogPath, "compact")
	}
	compactDieOnDeadWorker(agent, state)
	proof := compactProof(kind)
	sd := core.StateDirPath(ctx, env, cwd)
	// A managed native Core OMP worker uses the same admission as ordinary
	// dispatch and the private observer, never a screen or a reported turn.
	// An unbound Core OMP record refuses here instead of falling through to
	// the legacy screen/keypress path.
	managedCoreCompact := false
	var coreArm *managedOMPCompactArm
	// ompCompactProof names the dispatch's editor proof once the pending-mark
	// bypass is taken; the managed send below then rejoins it (GitHub #62
	// review F2). It stays nil for standalone compact and for a worker whose
	// recovery already cleared the mark.
	var ompCompactProof *managedOMPCoreID
	if kind == "omp" && env.Get("SOHO_TRANSPORT") == "hc" {
		callTimeout := herdr.Timeout
		if deadline, ok := budgetCtx.Deadline(); ok {
			callTimeout = min(callTimeout, time.Until(deadline))
		}
		if callTimeout <= 0 {
			panic(compactDeadlineExceeded{})
		}
		row := core.RosterLine(sd, agent)
		fields := strings.Split(row, "\t")
		id, reason, admitted := admitManagedOMPCoreDispatchCall(budget.svc, sd, agent, pane, fields, role, env, cwd, transport.Call{Timeout: callTimeout}, false)
		if !admitted {
			if reason == "legacy" {
				core.DieFriction("compact: managed OMP workers require the legacy Herdr transport. Use transport=herdr", 2, frictionLogPath, "compact")
			}
			core.DieFriction("compact: managed native OMP launch identity or policy could not be proven; nothing was sent", 2, frictionLogPath, "compact")
		}
		// GitHub #62: a blocked managed start joins its binding so the
		// operator can recover by dispatching once the wizard is gone, but
		// the wizard still owns the input while the recovery mark stands.
		// Independent compact refuses here — before pinning the receipt,
		// before any send and before any task-state change — with zero
		// screen reads, keeping the established-worker read-free contract.
		// A compacting dispatch may pass its own editor proof (review F2):
		// the mark then stays a retryable baseline note, not a refusal, only
		// when this phase's admission re-joined the exact proven identity.
		var proof *managedOMPCoreID
		if len(ompRecoveryProof) > 0 {
			proof = ompRecoveryProof[0]
		}
		if bound, ok := ompevents.ReadLaunchState(context.Background(), sd, agent); ok && bound.RecoveryPending {
			if !(inDispatch && proof != nil && sameManagedCoreID(id, *proof)) {
				core.DieFriction("compact: OMP is still pending its first-use setup (the setup wizard may own its input); finish the wizard in the worker terminal or press Escape there to skip each remaining step, then dispatch to this worker once its editor is visible; /compact was not sent", 4, frictionLogPath, "compact")
			}
			ompCompactProof = proof
		}
		coreArm = armManagedOMPCompact(budget.svc, sd, agent, pane, id, row)
		if coreArm == nil {
			core.DieFriction("compact: the managed native OMP receipt could not be pinned before /compact; nothing was sent", 2, frictionLogPath, "compact")
		}
		defer coreArm.Close()
		managedCoreCompact = true
	}
	// Legacy OMP compact evidence is armed before the send from the launch's
	// private observer binding and the pinned journal offset. An absent or
	// incompatible observer keeps the screen/journal fallback unchanged.
	var nativeCompact *ompCompactArm
	if kind == "omp" && !managedCoreCompact {
		nativeCompact, _ = armOMPCompact(budget.svc, core.StateDirPath(ctx, env, cwd), agent, pane, budget.ctx, transport.Call{Timeout: herdr.Timeout})
		if nativeCompact != nil {
			defer nativeCompact.Close()
		}
	}
	nativeCompactProved := func() bool {
		if nativeCompact == nil {
			return false
		}
		proofCtx, proofCancel := context.WithTimeout(budget.ctx, herdr.Timeout)
		defer proofCancel()
		return nativeCompact.proved(proofCtx, transport.Call{Timeout: herdr.Timeout})
	}
	// The proof lines already on screen before the send: pi does not echo the
	// /compact it runs, so a proof counts when it sits below the echoed command
	// (claude, codex) or when it is a line that was not there before the send.
	var readOK bool
	before, readOK = "", true
	if !managedCoreCompact {
		before, readOK = budget.readOK(agent, "recent", intPtr(compactScreenLines))
	}
	if !readOK {
		// Without the screen before the send, an earlier compaction still on screen
		// would read as this one's proof: send nothing.
		core.DieFriction(fmt.Sprintf("compact: could not read the screen of '%s' before sending; nothing was sent", agent), 4, frictionLogPath, "compact")
	}
	// Capture the worker incarnation before issuing /compact. A failed
	// identity read only disables dispatch's recovery from a proved Pi error.
	var piWorker compactPiWorker
	if inDispatch && kind == "pi" {
		identityCtx, cancel := context.WithTimeout(budgetCtx, time.Second)
		piWorker = readCompactPiWorker(identityCtx, budget.svc, agent, pane)
		cancel()
	}
	// opencode proves the compaction with the done-line regex instead of a
	// substring, and counts a screen whose count of proof lines grew (it does
	// not echo the /compact it runs); claude, codex and pi compare each screen
	// against the pre-send baseline: a fresh proof line, a grown proof-line
	// count, or a grown echo count with the proof below the last echo. A stale
	// proof below a stale echo on an otherwise unchanged screen is not proof.
	var proofNew func(screen string) bool
	switch kind {
	case "opencode":
		seen := compactOpenCodeProofLines(before)
		proofNew = func(screen string) bool { return compactOpenCodeProofNew(screen, before, seen) }
	case "omp":
		// OMP does not echo the command. The count ignores width and the
		// platform's shortcut label, so a redraw of an old divider is stale.
		count := compactOMPProofCount(before)
		proofNew = func(screen string) bool { return compactOMPProofCount(screen) > count }
	default:
		base := compactProofBaseline{screen: before, proof: proof, seen: compactProofLines(before, proof)}
		proofNew = func(screen string) bool { return compactProofNew(screen, base) }
	}
	// codex: the footer gauge read before the send. A scrolled TUI hides the
	// `Context compacted` line, so a gauge that fell to half or less also
	// proves the compaction. Without a gauge before the send the footer proof
	// does not apply.
	footerBase, footerOK := 0, false
	piFooterBase, piFooterUnknown, piFooterOK := compactPiContext(before)
	if kind == "codex" {
		footerBase, footerOK = compactCodexContext(before)
	}
	// A low codex gauge cannot prove a useful footer drop: skip all input
	// and polling, then use the existing nothing-to-compact result below.
	lowContext := kind == "codex" && footerOK && footerBase < compactCodexFooterMinBefore
	endStatus := ""
	if lowContext {
		endStatus = "nothing-to-compact"
	}
	footerDropped := func(screen string) bool {
		if kind == "pi" {
			if !piFooterOK || piFooterUnknown || piFooterBase < 10 || strings.Contains(screen, compactPiRunning) {
				return false
			}
			value, unknown, ok := compactPiContext(screen)
			if !ok || (!unknown && value > piFooterBase/2) {
				return false
			}
			state := budget.state(agent)
			compactDieOnDeadWorker(agent, state)
			return state.State == "idle" || state.State == "done"
		}
		if footerOK && compactCodexContextDropped(footerBase, screen) {
			return true
		}
		if !footerOK || footerBase < compactCodexFooterMinBefore || (!compactCodexBelowThreshold(footerBase, screen) && !compactCodexWindowlessZero(screen)) {
			return false
		}
		state := budget.state(agent)
		compactDieOnDeadWorker(agent, state)
		return state.State == "idle" || state.State == "done"
	}
	endings := compactEndings(kind)
	endSeen := make([]map[string]bool, len(endings))
	for i := range endings {
		endSeen[i] = compactProofLines(before, endings[i].text)
	}
	// claude: the /compact confirmation never reaches the screen (the real
	// screen keeps showing the older conversation), but the session
	// transcript gains a compact_boundary line when the compaction finishes;
	// the count of those lines before the send is the baseline. A transcript
	// that is missing or unreadable leaves the screen proofs as the only
	// evidence, with no new warning.
	var transcriptPath string
	transcriptBefore := 0
	transcriptOK := false
	if kind == "claude" {
		transcriptPath = budget.transcript(agent)
		if transcriptPath != "" {
			transcriptBefore, transcriptOK = budget.boundaries(transcriptPath)
		}
	}
	// transcriptRisen reports the transcript proof: a compact_boundary line
	// past the baseline counts the compaction done even though the screen
	// shows nothing.
	transcriptRisen := func() bool {
		if !transcriptOK {
			return false
		}
		n, ok := budget.boundaries(transcriptPath)
		return ok && n > transcriptBefore
	}
	thinkingBefore := ""
	thinkingChanged := false
	thinkingOff := false
	restoreDone := false
	// A failure after the thinking went off (a send that fails, a worker that
	// becomes unavailable or dies) exits through DieFriction; the level still
	// goes back first, so the next brief does not run with thinking off.
	defer func() {
		original := recover()
		// The proof context expires before the overall deadline. Cleanup
		// must use the remaining overall budget even after a proof timeout.
		budget.ctx = budgetCtx
		func() {
			// Cleanup shares the budget, but its expiry must not replace an
			// operational exit. Any unexpected cleanup panic must escape before
			// the original error is rethrown below.
			defer func() {
				if value := recover(); value != nil {
					if _, expired := value.(compactDeadlineExceeded); !expired {
						panic(value)
					}
					if _, alreadyExpired := original.(compactDeadlineExceeded); !alreadyExpired {
						core.Warn(fmt.Sprintf("compact: deadline exhausted before '%s' thinking could be restored; set it by hand before the next brief", agent), frictionLogPath, "compact")
					}
				}
			}()
			if thinkingChanged && !restoreDone {
				restoreDone = true
				shown := compactThinkingLevel(agent, pane, env, thinkingBefore, budget)
				budget.thinkingRestored = shown == thinkingBefore
				if !budget.thinkingRestored {
					core.Warn(fmt.Sprintf("compact: could not restore '%s' thinking to '%s' (shows '%s'); set it by hand before the next brief", agent, thinkingBefore, shown), frictionLogPath, "compact")
				}
			}
		}()
		if original != nil {
			panic(original)
		}
	}()
	if kind == "pi" {
		// pi cuts its summary at a high thinking level: turn it off before the
		// /compact and give the level back after; a footer without a level or
		// one already off is left as is.
		thinkingBefore = compactThinkingFooter(before)
		if thinkingBefore != "" && thinkingBefore != "off" {
			thinkingChanged = true
			budget.thinkingChanged = true
			if level := compactThinkingLevel(agent, pane, env, "off", budget); level != "off" {
				core.Warn(fmt.Sprintf("compact: could not turn '%s' thinking off before compacting (still '%s'); compacting anyway", agent, level), frictionLogPath, "compact")
			} else {
				thinkingOff = true
			}
		}
	}
	if managedCoreCompact {
		if ompCompactProof != nil {
			// GitHub #62 review F2: the pending-mark bypass rests on the
			// dispatch's own editor proof, so rejoin the proven binding,
			// generation and session once more immediately before the Core
			// write — as close to the send as the existing transport
			// permits (the guarded send's precondition is terminal status,
			// not the session). A same-address, same-PID session change
			// (a manual /new or a binding replacement) refuses here with
			// zero input; the interval between this rejoin and the Send
			// below is the residual observation/write window, as the
			// transport has no atomic session precondition.
			if compactRecoveryRejoinHook != nil {
				compactRecoveryRejoinHook()
			}
			// GitHub #62 round-3 review F1: this rejoin is a compact-phase
			// wait, so the compact budget bounds the read and answers after
			// it. The call is clipped to what the deadline leaves (the same
			// clipping the admission applies), and once the read returns —
			// answered or not — an expired budget takes the existing
			// timeout result before the returned identity is interpreted,
			// so a slow Core can never turn into a session-change refusal
			// or a wait past the limit.
			budget.check()
			rejoinTimeout := herdr.Timeout
			if deadline, ok := budgetCtx.Deadline(); ok {
				rejoinTimeout = min(rejoinTimeout, time.Until(deadline))
			}
			current, currentOK := readManagedOMPCoreID(budget.svc, sd, agent, pane, transport.Call{Timeout: rejoinTimeout})
			budget.check()
			if !currentOK || !sameManagedCoreID(current, *ompCompactProof) {
				core.DieFriction(fmt.Sprintf("compact: the proven first-use session of '%s' changed before the /compact input; nothing was sent", agent), 4, frictionLogPath, "compact")
			}
		}
		// The same capability-negotiated, single guarded send as ordinary
		// managed dispatch, addressed by the roster's own address. A busy or
		// blocked guard keeps the existing observable compact failure; the
		// old done-only fallback is not used here.
		rep := budget.svc.Runtime.Send(budget.ctx, transport.Target{ID: pane}, transport.Send{Text: "/compact"}, transport.Call{Timeout: herdr.Timeout})
		if rep.Err != nil || !rep.Valid {
			core.DieFriction(fmt.Sprintf("compact: could not send /compact to pane '%s'; release --close and spawn --fresh instead", pane), 4, frictionLogPath, "compact")
		}
	} else if !lowContext && !budget.sendText(pane, "/compact") {
		core.DieFriction(fmt.Sprintf("compact: could not send /compact to pane '%s'; release --close and spawn --fresh instead", pane), 4, frictionLogPath, "compact")
	}
	// opencode pops up a command menu above the input box when the /compact
	// text is sent; Enter runs the top item, so only press it when /compact is
	// on top.
	endLine := ""
	observeEnding := func(screen string) {
		if kind == "omp" {
			endStatus, endLine = compactOMPEndingNew(screen, before)
			return
		}
		for i := range endings {
			if line, ok := compactEndingNew(screen, before, endings[i].text, endSeen[i]); ok {
				endStatus, endLine = endings[i].status, line
				return
			}
		}
	}
	compacted := false
	// proofObserved latches the first positive evidence of this attempt — a
	// screen proof or the claude transcript — for the rest of the run,
	// including the last read after the deadline: a screen that scrolls (or a
	// transient transcript error) while the idle wait is still running must
	// not lose evidence already seen. The latch never skips the return to idle.
	proofObserved := false
	proceedToWait := !lowContext
	if kind == "opencode" {
		switch compactOpenCodeMenuSelection(agent, env, budget) {
		case openCodeMenuNothing:
			// The menu has no /compact (an empty session): pressing Enter would
			// run the top item (e.g. /review); clear the box and report nothing
			// to compact, like claude and pi.
			budget.sendKeys(pane, "ctrl+u")
			endStatus = "nothing-to-compact"
			proceedToWait = false
		case openCodeMenuMissing:
			// /compact is not on top, or the menu never appeared: clear the box
			// and stop; nothing was compacted.
			budget.sendKeys(pane, "ctrl+u")
			core.DieFriction(fmt.Sprintf("compact: could not select /compact in the command menu of '%s'; nothing was compacted", agent), 4, frictionLogPath, "compact")
		}
	}
	start := platform.Now()
	if proceedToWait {
		if !managedCoreCompact && !budget.sendKeys(pane, "Enter") {
			core.DieFriction(fmt.Sprintf("compact: could not send Enter to pane '%s'; release --close and spawn --fresh instead", pane), 4, frictionLogPath, "compact")
		}
		if kind == "pi" && thinkingOff {
			end, _ := budgetCtx.Deadline()
			proofCtx, stopProof := context.WithDeadline(budgetCtx, end.Add(-compactPiRestoreReserve(time.Duration(timeoutMS)*time.Millisecond, time.Until(end))))
			defer stopProof()
			budget.ctx = proofCtx
		}
		deadline := start.Add(time.Duration(timeoutMS) * time.Millisecond)
		for {
			if !compacted && endStatus == "" {
				if managedCoreCompact {
					// No screen, turn counter or raw started flag is read: the
					// pinned native receipt plus a live identity recheck is the
					// only proof, bounded by the compact deadline.
					callTimeout := herdr.Timeout
					if left := time.Until(deadline); left < callTimeout {
						callTimeout = left
					}
					if callTimeout > 0 {
						proofCtx, cancel := context.WithTimeout(budgetCtx, callTimeout)
						if coreArm.proved(proofCtx, transport.Call{Timeout: callTimeout}) {
							compacted = true
						}
						cancel()
					}
				} else {
					screen := budget.read(agent, "recent", intPtr(compactScreenLines))
					if kind == "codex" && compactCodexComposerStuck(screen, proof) && !proofNew(screen) {
						// A /compact on the composer line, with no proof below the last
						// /compact, means the command never ran: an Enter that lands before
						// the TUI draws /compact and its command popup does not submit the
						// box, and no proof can then appear (codex has no endings), so
						// without this check the wait only ends at the full deadline. A
						// delivered /compact instead leaves its echo in the history above a
						// now-empty or busy composer, with the proof below the last echo:
						// the composer is not stuck then, fresh or stale proof alike, and
						// the screen goes to the proof check — a stale proof with no new
						// evidence ends at the deadline timeout, with no second Enter and no
						// clear. When the composer is really stuck: confirm the line left the
						// box (five seconds, one poll per second) before any proof is
						// trusted; one more Enter gets the same confirm, and a line that
						// stays in the box after both is cleared and reported (4, nothing
						// was compacted).
						screen = compactCodexComposerRetry(agent, pane, kind, proof, env, budget)
					}
					if kind == "omp" {
						observeEnding(screen)
						if endStatus != "" {
							break
						}
					}
					if proofNew(screen) || footerDropped(screen) || transcriptRisen() || nativeCompactProved() {
						proofObserved = true
					}
					if proofObserved {
						compacted = compactWaitIdle(agent, env, deadline, budget)
					} else {
						// An ending counts only when it belongs to this attempt: below a
						// /compact the screen gained since the pre-send read, on a line
						// not there before the send, or when its line count on screen
						// grew (a CLI that does not echo the command); it never waits
						// for the worker back at idle.
						if kind != "omp" {
							observeEnding(screen)
						}
						if endStatus == "" {
							// No proof yet: a worker that died meanwhile stops the wait now (6, 4)
							// instead of running out the deadline.
							compactDieOnDeadWorker(agent, budget.state(agent))
						}
					}
				}
			}
			if compacted || endStatus != "" || !platform.Now().Before(deadline) {
				break
			}
			budget.sleep(compactPollInterval)
		}
	}
	// The deadline ran out without proof or ending: the compaction can finish
	// right after it. One last read runs the same proofs (the screen, the
	// claude transcript, the opencode regex and the endings); /compact is
	// never sent again. A proof observed earlier (proofObserved) is not
	// re-evaluated on a screen that may have scrolled: it still gets the
	// capped idle wait that follows.
	if !compacted && endStatus == "" {
		if managedCoreCompact {
			// One final bounded proof read; /compact is never sent again.
			callTimeout := herdr.Timeout
			if deadline, ok := budgetCtx.Deadline(); ok && time.Until(deadline) < callTimeout {
				callTimeout = time.Until(deadline)
			}
			if callTimeout > 0 {
				proofCtx, cancel := context.WithTimeout(budgetCtx, callTimeout)
				compacted = coreArm.proved(proofCtx, transport.Call{Timeout: callTimeout})
				cancel()
			}
		}
		screen := ""
		if !managedCoreCompact {
			screen = budget.read(agent, "recent", intPtr(compactScreenLines))
		}
		if kind == "omp" && !managedCoreCompact {
			observeEnding(screen)
		}
		if endStatus == "" {
			if proofObserved || proofNew(screen) || footerDropped(screen) || transcriptRisen() || nativeCompactProved() {
				if managedCoreCompact {
					// The pinned proof already reconfirmed idle/done and the
					// original identity; no screen-based idle wait is needed.
					compacted = true
				} else {
					// The idle wait that follows gets a short cap of its own: ten poll
					// intervals from now.
					compacted = compactWaitIdle(agent, env, platform.Now().Add(compactPollInterval*10), budget)
				}
			} else if kind != "omp" {
				observeEnding(screen)
			}
		}
	}
	// The normal compact result keeps its existing matcher. Dispatch recovery
	// additionally requires an actual Pi error line outside the input box.
	// One evaluation of that proof is shared with the failure record below, so
	// the recovery hint can only fire where the same-worker fallback is
	// authorized; prose that merely matches the text matcher leaves it false.
	piTerminalFailure := false
	if inDispatch && kind == "pi" && endStatus == "failed" {
		piTerminalFailure = compactPiTerminalFailure(budget.screen, endLine)
		if !piTerminalFailure {
			piWorker = compactPiWorker{}
		}
	}
	elapsed := platform.Now().Sub(start).Milliseconds()
	budget.ctx = budgetCtx
	thinkingRestored := false
	if thinkingChanged {
		restoreDone = true
		// The /compact ran with the thinking off: give the level back before
		// any exit, a timeout or a failure included; the result reports
		// whether it came back.
		if shown := compactThinkingLevel(agent, pane, env, thinkingBefore, budget); shown == thinkingBefore {
			thinkingRestored = true
			budget.thinkingRestored = true
		} else {
			core.Warn(fmt.Sprintf("compact: could not restore '%s' thinking to '%s' (shows '%s'); set it by hand before the next brief", agent, thinkingBefore, shown), frictionLogPath, "compact")
		}
	}
	// The result JSON gains thinking_restored only when the level was changed;
	// extra pairs (the claude timeout's transcript field) come after
	// elapsed_ms.
	resultJSON := func(status string, extra ...any) string {
		pairs := []any{"agent", agent, "kind", kind, "status", status, "elapsed_ms", elapsed}
		pairs = append(pairs, extra...)
		if thinkingChanged {
			pairs = append(pairs, "thinking_restored", thinkingRestored)
		}
		return jsonjs.Stringify(jsonjs.O(pairs...))
	}
	if endStatus != "" {
		if inDispatch && kind == "pi" && endStatus == "failed" {
			deadline, _ := budgetCtx.Deadline()
			// Hold the compact output until dispatch decides whether it can
			// continue with its own single result or must return this failure.
			return compactStepResult{Code: 9, PiFailure: &compactPiFailure{
				Line: text.SanitizeCause(text.RedactSecrets(endLine)),
				JSON: resultJSON(endStatus), Worker: piWorker, Deadline: deadline,
				TerminalFailure: piTerminalFailure,
			}}
		}
		if endStatus == "failed" {
			// Cite the screen line that matched the failure (claude and pi),
			// sanitized and redacted, so the warning shows what the CLI reported.
			core.Warn(fmt.Sprintf("compact: '%s' reported %q; nothing was compacted", agent, text.SanitizeCause(text.RedactSecrets(endLine))), frictionLogPath, "compact")
		}
		if inDispatch && endStatus == "nothing-to-compact" {
			// The dispatch keeps one JSON line on stdout: its own result.
			if lowContext {
				fmt.Fprintf(platform.Stderr, "soho: dispatch: '%s' had nothing to compact (context %d%% is already low)\n", agent, footerBase)
			} else {
				fmt.Fprintf(platform.Stderr, "soho: dispatch: '%s' had nothing to compact\n", agent)
			}
			return compactStepResult{}
		}
		fmt.Fprintln(platform.Stdout, resultJSON(endStatus))
		if endStatus == "failed" {
			if inDispatch && kind == "omp" {
				// Use the dispatch phase's operational-exit cleanup. Its
				// ordinary exit-9 result is reported as a timeout.
				platform.Die("", 9)
			}
			return compactStepResult{Code: 9}
		}
		return compactStepResult{}
	}
	if !compacted {
		timedOut = true
		timeoutElapsed = elapsed
		// pi shows "Compacting context..." while its compaction runs: a timeout
		// then is the observer giving up, not the compaction failing.
		if kind == "pi" && strings.Contains(budget.read(agent, "recent", intPtr(compactScreenLines)), compactPiRunning) {
			core.Warn(fmt.Sprintf("compact: '%s' is still compacting (%q on screen); do not send /compact again: wait and read its screen before the next brief", agent, compactPiRunning), frictionLogPath, "compact")
			pairs := []any{"agent", agent, "kind", kind, "status", "timeout", "elapsed_ms", elapsed, "still_compacting", true}
			if thinkingChanged {
				pairs = append(pairs, "thinking_restored", thinkingRestored)
			}
			fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O(pairs...)))
			return compactStepResult{Code: 9}
		}
		if kind == "claude" {
			// The timeout says what the claude session transcript gave, without
			// a path, a session id or content: counted when the file was found
			// and counted without a new compact_boundary, missing when there is
			// no id session or the file does not exist, unreadable when the
			// file was found but could not be read.
			fmt.Fprintln(platform.Stdout, resultJSON("timeout", "transcript", compactClaudeTranscriptState(agent, env, budget)))
			return compactStepResult{Code: 9}
		}
		fmt.Fprintln(platform.Stdout, resultJSON("timeout"))
		return compactStepResult{Code: 9}
	}
	compactThinkingWarning(agent, kind, role, lane, model, ctx, env, cwd, budget)
	if inDispatch {
		// The dispatch keeps one JSON line on stdout: its own result.
		fmt.Fprintf(platform.Stderr, "soho: dispatch: compacted '%s' in %d ms\n", agent, elapsed)
		return compactStepResult{}
	}
	fmt.Fprintln(platform.Stdout, resultJSON("compacted"))
	return compactStepResult{}
}

// compactSaveTimeoutScreens keeps raw screens local. Like SaveStalledScreen,
// it writes a temp file in wait and renames it over the target atomically.
// OpenFile applies the process umask to 0666; failures and read-only mode
// return no path, so neither screen contents nor write errors get logged.
func compactSaveTimeoutScreens(stateDir, agent, kind string, elapsed int64, before, last string, env platform.Env) string {
	if core.Nowrite(env) || stateDir == "" || agent == "" || agent == "." || agent == ".." || strings.ContainsAny(agent, "/\\\r\n") {
		return ""
	}
	var body strings.Builder
	fmt.Fprintf(&body, "== kind ==\n%s\n== elapsed ms ==\n%d\n", kind, elapsed)
	if kind == "codex" {
		value, ok := compactCodexContext(before)
		fmt.Fprintf(&body, "== footer base ==\nvalue=%d\nok=%t\n", value, ok)
	}
	fmt.Fprintf(&body, "== before (pre-send) ==\n%s\n== last screen ==\n%s", before, last)
	waitDir := filepath.Join(stateDir, "wait")
	if err := os.MkdirAll(waitDir, 0o777); err != nil {
		return ""
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ""
	}
	tmpName := filepath.Join(waitDir, fmt.Sprintf(".compact-%x.screens", nonce))
	tmp, err := os.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return ""
	}
	_, err = tmp.WriteString(body.String())
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	dest := filepath.Join(waitDir, "compact-"+agent+"-"+time.Now().UTC().Format("20060102T150405Z")+".screens")
	if err == nil {
		err = os.Rename(tmpName, dest)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return ""
	}
	compactPruneTimeoutScreens(waitDir, agent)
	return dest
}

// compactTimeoutScreensKeep is how many timeout captures of one agent stay
// in the wait dir; clean, release and gc do not age this pattern.
const compactTimeoutScreensKeep = 5

var compactTimeoutScreensStampRE = regexp.MustCompile(`^\d{8}T\d{6}Z\.screens$`)

// compactPruneTimeoutScreens removes the agent's oldest captures beyond
// compactTimeoutScreensKeep. Only names that are exactly
// compact-<agent>-<stamp>.screens count, so build never matches build-6;
// the UTC stamp sorts by time. Failures are silent, like the save.
func compactPruneTimeoutScreens(waitDir, agent string) {
	entries, err := os.ReadDir(waitDir)
	if err != nil {
		return
	}
	prefix := "compact-" + agent + "-"
	var mine []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && strings.HasPrefix(name, prefix) && compactTimeoutScreensStampRE.MatchString(name[len(prefix):]) {
			mine = append(mine, name)
		}
	}
	sort.Strings(mine)
	for len(mine) > compactTimeoutScreensKeep {
		_ = os.Remove(filepath.Join(waitDir, mine[0]))
		mine = mine[1:]
	}
}

// compactDieOnDeadWorker exits 4 (unavailable) or 6 (gone) with the same
// message before the send and during the idle wait; it returns when the
// worker is neither.
func compactDieOnDeadWorker(agent string, state stateProbe) {
	if state.State == "unavailable" {
		cause := state.Cause
		if cause == "" {
			cause = "herdr agent get failed"
		}
		core.DieFriction(fmt.Sprintf("compact: agent '%s' is unavailable: %s", agent, cause), 4, frictionLogPath, "compact")
	}
	if state.State == "gone" {
		core.DieFriction(fmt.Sprintf("compact: agent '%s' is no longer live", agent), 6, frictionLogPath, "compact")
	}
}

// compactClaudeTranscriptState reports, for the claude timeout JSON only, what
// the session transcript gave: "counted" when the file was found and counted
// (a timeout then has no new compact_boundary), "missing" when agent get has
// no id session or the file does not exist, and "unreadable" when the file
// was found but could not be read. No path, session id or content ever
// reaches the JSON.
func compactClaudeTranscriptState(agent string, env platform.Env, budget *compactBudget) string {
	path := budget.transcript(agent)
	if path == "" {
		return "missing"
	}
	if _, ok := budget.boundaries(path); !ok {
		return "unreadable"
	}
	return "counted"
}

// compactWaitIdle polls the agent state until it is idle or done or the
// deadline passes; a Codex worker stays working for a few seconds after the
// proof, so this keeps waiting instead of treating working as a failure. A
// worker that dies in the meantime (gone, unavailable) exits right away (6,
// 4) instead of waiting out the deadline as a timeout.
func compactWaitIdle(agent string, env platform.Env, deadline time.Time, budget *compactBudget) bool {
	for {
		state := budget.state(agent)
		if state.State == "idle" || state.State == "done" {
			return true
		}
		compactDieOnDeadWorker(agent, state)
		if !platform.Now().Before(deadline) {
			return false
		}
		budget.sleep(compactPollInterval)
	}
}

// compactCodexComposerLine returns the codex composer line and whether it
// was found, with the peer composer region rule: the last line (scanned from
// the end) whose left-trimmed text is or starts with '› ', within the last
// eight non-empty lines. A /compact the box still holds sits on that line;
// an executed command leaves the box (the echo goes to the history, above
// the now-empty composer).
func compactCodexComposerLine(screen string) (string, bool) {
	lines := compactLines(screen)
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		nonEmpty++
		head := strings.TrimLeft(lines[i], " \t")
		if head == "›" || strings.HasPrefix(head, "› ") {
			return lines[i], nonEmpty <= 8
		}
		if nonEmpty >= 8 {
			break
		}
	}
	return "", false
}

// compactCodexComposerStuck reports whether the /compact still sits in the
// codex composer: the composer line is the sent command itself, with no
// proof below the last /compact. A proof below the last /compact (fresh or
// stale) means the command was delivered and its echo sits in the history
// above an empty or busy composer: not stuck. A stale proof is never success
// by itself — the fresh-proof rule decides that; here it only keeps the
// retry protocol (a second Enter and a clear) from firing on a delivered
// command. A current codex running-compaction marker likewise prevents a
// retry, but is not proof of completion. This applies to every consumer of
// the check (the proof poll, the confirm and
// the re-read before the second Enter). A screen without a composer line (a
// read before the TUI drew the box, or a frozen worker) is not stuck: the
// proof wait and its liveness checks take over.
func compactCodexComposerStuck(screen, proof string) bool {
	if compactProofBelow(screen, proof) || compactCodexComposerRunning(screen) {
		return false
	}
	line, ok := compactCodexComposerLine(screen)
	if !ok {
		return false
	}
	return compactCommandLine(line)
}

// compactCodexComposerRunning accepts a running marker below the last
// /compact history echo, excluding the line selected as the composer.
// Without a history echo,
// only the last eight non-empty lines can show a current marker.
// This is acceptance, not completion; the existing proof budget still applies.
func compactCodexComposerRunning(screen string) bool {
	lines := compactLines(screen)
	composerIndex := -1
	if composer, ok := compactCodexComposerLine(screen); ok {
		for i := len(lines) - 1; i >= 0; i-- {
			if lines[i] == composer {
				composerIndex = i
				break
			}
		}
	}
	anchor := -1
	for i, line := range lines {
		if i != composerIndex && compactCommandLine(line) {
			anchor = i
		}
	}
	nonEmpty := 0
	for i := len(lines) - 1; i > anchor; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		nonEmpty++
		if anchor < 0 && nonEmpty > 8 {
			break
		}
		if strings.HasPrefix(line, "• Compacting context (") {
			return true
		}
	}
	return false
}

// compactComposerCleared waits, up to compactComposerWindow with one poll
// per second, for the /compact line to leave the codex composer after an
// Enter; a worker that dies in the meantime stops the wait at once (6, 4),
// like the proof wait. It returns the first screen whose composer no longer
// holds /compact, or "" when the line is still there at the end of the
// window.
func compactComposerCleared(agent, proof string, env platform.Env, budget *compactBudget) string {
	deadline := platform.Now().Add(compactComposerWindow)
	for {
		screen := budget.read(agent, "recent", intPtr(compactScreenLines))
		if !compactCodexComposerStuck(screen, proof) {
			return screen
		}
		compactDieOnDeadWorker(agent, budget.state(agent))
		if !platform.Now().Before(deadline) {
			return ""
		}
		budget.sleep(compactComposerPoll)
	}
}

// compactCodexComposerRetry is the stuck-composer protocol after the first
// Enter (already sent by the caller): it confirms the line left the box
// (five seconds, one poll per second), then — right before a second Enter —
// re-reads the state and the screen so the extra key is never sent to a
// worker that is blocked on a question (a dialog) or that is no longer
// idle/done (it would answer the question instead of running /compact). It
// sends one more Enter with the same confirm, and a line that stays in the
// box after both is cleared with ctrl+u and reported (4, nothing was
// compacted). It returns the first screen whose composer no longer holds
// /compact, so the proof check runs on a screen past the stuck state.
func compactCodexComposerRetry(agent, pane, kind, proof string, env platform.Env, budget *compactBudget) string {
	if screen := compactComposerCleared(agent, proof, env, budget); screen != "" {
		return screen
	}
	// Right before the second Enter: re-read the state and the screen. A
	// worker that is blocked on a question (a dialog the provider recognizes)
	// must not get an extra Enter — it would answer the question, not run
	// /compact. A worker that is neither idle nor done (dialog or not) is
	// also not pressed: in both branches no key is sent, not even the clear.
	state := budget.state(agent)
	compactDieOnDeadWorker(agent, state)
	screen := budget.read(agent, "recent", intPtr(compactScreenLines))
	// A late acceptance (including the running marker) goes back to the
	// proof wait even if the worker has just become busy. The state and
	// dialog guards below apply only while a retry key is still needed.
	if !compactCodexComposerStuck(screen, proof) {
		return screen
	}
	if provider.DialogKind(kind, screen) == "question" {
		core.DieFriction(fmt.Sprintf("compact: '/compact' stayed in the composer of '%s' after the first Enter; showing a dialog after /compact; pressed nothing, nothing was compacted", agent), 4, frictionLogPath, "compact")
	}
	if state.State != "idle" && state.State != "done" {
		core.DieFriction(fmt.Sprintf("compact: '/compact' stayed in the composer of '%s' after the first Enter and the worker is %s; pressed nothing, nothing was compacted", agent, state.State), 4, frictionLogPath, "compact")
	}
	budget.sendKeys(pane, "Enter")
	if screen := compactComposerCleared(agent, proof, env, budget); screen != "" {
		return screen
	}
	budget.sendKeys(pane, "ctrl+u")
	core.DieFriction(fmt.Sprintf("compact: '/compact' stayed in the composer of '%s' after two Enters; cleared it, nothing was compacted", agent), 4, frictionLogPath, "compact")
	return ""
}

// compactCommandLine reports whether the line is the sent /compact command
// itself: exactly /compact once surrounding whitespace and a leading prompt
// marker (>, ›, ❯, │ or $) are removed. A line that merely mentions /compact
// inside other text is not the anchor.
func compactCommandLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	for _, marker := range []string{">", "›", "❯", "│", "$"} {
		if strings.HasPrefix(trimmed, marker) {
			trimmed = strings.TrimSpace(trimmed[len(marker):])
			break
		}
	}
	return trimmed == "/compact"
}

// compactProofBelow reports whether the kind's proof appears below the last
// line of the screen that is the sent /compact command; proof above it (an
// earlier compaction) does not count, and a screen without the sent command
// has no proof.
// compactProofLines returns the trimmed screen lines that hold the proof.
func compactProofLines(screen, proof string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		if strings.Contains(line, proof) {
			out[strings.TrimSpace(line)] = true
		}
	}
	return out
}

// compactProofBaseline is the pre-send screen state the fresh-proof rule
// compares a later screen against: the baseline screen, the kind's proof
// text, and the trimmed proof lines already on screen before the send.
type compactProofBaseline struct {
	screen string
	proof  string
	seen   map[string]bool
}

// compactProofNew reports a proof of this /compact for the kinds that echo
// the command or print a fresh line (claude, codex, pi): a proof line unseen
// since the baseline, OR a proof-line count that grew since the baseline, OR
// a proof below the last /compact echo when the echo count grew since the
// baseline. A screen that only redrew (clock, context, a working/idle line,
// state_change_seq) leaves the proof text and the counts unchanged, so a
// stale proof below a stale echo is not proof, even after a scroll that
// shifts the lines; a new echo without a proof is not proof either. The
// opencode regex rule and the claude transcript rule are separate and
// unchanged.
func compactProofNew(screen string, base compactProofBaseline) bool {
	for line := range compactProofLines(screen, base.proof) {
		if !base.seen[line] {
			return true
		}
	}
	if compactLineCount(screen, base.proof) > compactLineCount(base.screen, base.proof) {
		return true
	}
	if compactCommandCount(screen) > compactCommandCount(base.screen) && compactProofBelow(screen, base.proof) {
		return true
	}
	return false
}

func compactProofBelow(screen, proof string) bool {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	marker := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if compactCommandLine(lines[i]) {
			marker = i
			break
		}
	}
	if marker < 0 {
		return false
	}
	for i := marker + 1; i < len(lines); i++ {
		if strings.Contains(lines[i], proof) {
			return true
		}
	}
	return false
}

// compactCommandCount returns how many lines of the screen are the sent
// /compact command itself.
func compactCommandCount(screen string) int {
	n := 0
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		if compactCommandLine(line) {
			n++
		}
	}
	return n
}

// compactLines returns the screen's lines with \r\n normalized to \n.
func compactLines(screen string) []string {
	return strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
}

// compactLineCount returns how many lines of the screen contain text.
func compactLineCount(screen, text string) int {
	n := 0
	for _, line := range compactLines(screen) {
		if strings.Contains(line, text) {
			n++
		}
	}
	return n
}

// compactFirstLineBelow returns the first screen line below the last sent
// /compact that contains text, trimmed, or "" when there is no sent /compact
// or no such line below it.
func compactFirstLineBelow(screen, text string) string {
	lines := compactLines(screen)
	marker := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if compactCommandLine(lines[i]) {
			marker = i
			break
		}
	}
	if marker < 0 {
		return ""
	}
	for i := marker + 1; i < len(lines); i++ {
		if strings.Contains(lines[i], text) {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}

// compactLastLineWith returns the last screen line that contains text,
// trimmed, or "" when none does.
func compactLastLineWith(screen, text string) string {
	last := ""
	for _, line := range compactLines(screen) {
		if strings.Contains(line, text) {
			last = strings.TrimSpace(line)
		}
	}
	return last
}

// compactOpenCodeProofLines returns the trimmed screen lines that are the
// opencode compaction-done line (the proof, with a duration).
func compactOpenCodeProofLines(screen string) map[string]bool {
	out := map[string]bool{}
	for _, line := range compactLines(screen) {
		trimmed := strings.TrimSpace(line)
		if compactOpenCodeDoneRE.MatchString(trimmed) {
			out[trimmed] = true
		}
	}
	return out
}

// compactOpenCodeProofLineCount returns how many lines of the screen are the
// opencode compaction-done line.
func compactOpenCodeProofLineCount(screen string) int {
	n := 0
	for _, line := range compactLines(screen) {
		if compactOpenCodeDoneRE.MatchString(strings.TrimSpace(line)) {
			n++
		}
	}
	return n
}

// compactOpenCodeProofNew reports an opencode proof that belongs to this
// /compact: a proof line not on screen before the send, or a screen whose
// count of proof lines grew past the pre-send read (opencode does not echo
// the /compact it runs, so an identical later line still counts). The line
// without the duration is not proof.
func compactOpenCodeProofNew(screen, before string, seen map[string]bool) bool {
	if compactOpenCodeProofLineCount(screen) > compactOpenCodeProofLineCount(before) {
		return true
	}
	for line := range compactOpenCodeProofLines(screen) {
		if !seen[line] {
			return true
		}
	}
	return false
}

// compactEndingNew reports an ending that belongs to this /compact attempt,
// returning the screen line that matched (for the failure warning): one below
// a /compact the screen gained since the pre-send read (its answer may repeat
// a line already on screen), one whose line count on screen grew past the
// pre-send read (a CLI that does not echo the command, so a second attempt
// prints an identical line), or one on a line that was not on screen before
// the send. An ending that sat below an older /compact on the unchanged
// screen does not count.
func compactEndingNew(screen, before, text string, seen map[string]bool) (string, bool) {
	if compactCommandCount(screen) > compactCommandCount(before) {
		if line := compactFirstLineBelow(screen, text); line != "" {
			return line, true
		}
	}
	if compactLineCount(screen, text) > compactLineCount(before, text) {
		if line := compactLastLineWith(screen, text); line != "" {
			return line, true
		}
	}
	for _, line := range compactLines(screen) {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(line, text) && !seen[trimmed] {
			return trimmed, true
		}
	}
	return "", false
}

// compactThinkingWarning warns, for pi only, when the last footer line of the
// screen containing a bullet ends with a thinking different from the
// worker's effective effort after compaction; it never changes the exit code.
func compactThinkingWarning(agent, kind, role, lane, model string, ctx *core.Config, env platform.Env, cwd string, budget *compactBudget) {
	if kind != "pi" {
		return
	}
	screen := budget.read(agent, "recent", intPtr(compactScreenLines))
	thinking := compactThinkingFooter(screen)
	if thinking == "" {
		return
	}
	effort := spawn.ResolveSpawnEffort(role, lane, kind, core.SpawnKindLayer(ctx, role, lane, false, env), ctx, env, cwd, model)
	if effort == "" || thinking == effort {
		return
	}
	core.Warn(fmt.Sprintf("compact: '%s' shows thinking '%s' after compaction; its effort is '%s'", agent, thinking, effort), frictionLogPath, "compact")
}

// compactThinkingLevel presses shift+tab on the pane toward the wanted footer
// level: one press, the poll pause, and a footer re-read after each press, up
// to compactThinkingTaps presses; it reports the level the footer still shows,
// the wanted one when it was reached. A failed key press stops the presses;
// a failed read shows no level.
func compactThinkingLevel(agent, pane string, env platform.Env, wanted string, budget *compactBudget) string {
	shown := ""
	for i := 0; i < compactThinkingTaps; i++ {
		if !budget.sendKeys(pane, "shift+tab") {
			break
		}
		budget.sleep(compactPollInterval)
		shown = compactThinkingFooter(budget.read(agent, "recent", intPtr(compactScreenLines)))
		if shown == wanted {
			return shown
		}
	}
	return shown
}

// compactThinkingFooter returns the thinking value the last footer line of
// the screen (the last line containing a bullet) ends with, or "" when that
// line does not end with a level.
func compactThinkingFooter(screen string) string {
	return text.ThinkingFooterLevel(screen)
}

// openCodeMenuResult reports what the opencode command-menu selection found.
type openCodeMenuResult int

const (
	// openCodeMenuCompact is /compact on the first menu line: Enter runs it.
	openCodeMenuCompact openCodeMenuResult = iota
	// openCodeMenuNothing is a menu without /compact (an empty session):
	// clear the box and report nothing to compact.
	openCodeMenuNothing
	// openCodeMenuMissing is /compact not on the first line, or a menu that
	// never appeared: clear the box and stop.
	openCodeMenuMissing
)

// compactOpenCodeMenu returns the command names of the screen's command-menu
// lines, in order (the menu pops up above the input box when / is typed; the
// input box itself pads with two spaces and does not match).
func compactOpenCodeMenu(screen string) []string {
	var out []string
	for _, line := range compactLines(screen) {
		if m := compactOpenCodeMenuLineRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// compactOpenCodeMenuSelection reads the visible screen for up to
// compactOpenCodeMenuWindow after the /compact text was sent and reports which
// top menu item an Enter would run: /compact on top runs it, a menu without
// /compact is an empty session (nothing to compact), and /compact not on top
// (or a menu that never appears) cannot be selected. A recent read of a
// working opencode fails with agent_not_idle and herdr.AgentRead already
// falls back to the visible screen.
func compactOpenCodeMenuSelection(agent string, env platform.Env, budget *compactBudget) openCodeMenuResult {
	deadline := platform.Now().Add(compactOpenCodeMenuWindow)
	for {
		menu := compactOpenCodeMenu(budget.read(agent, "visible", nil))
		if len(menu) > 0 {
			if menu[0] == "compact" {
				return openCodeMenuCompact
			}
			for _, cmd := range menu {
				if cmd == "compact" {
					return openCodeMenuMissing
				}
			}
			return openCodeMenuNothing
		}
		if !platform.Now().Before(deadline) {
			return openCodeMenuMissing
		}
		budget.sleep(compactOpenCodeMenuPoll)
	}
}
