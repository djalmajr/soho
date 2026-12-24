package spawn

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-955: agy asks to trust each folder that it has not seen, and shows
// "Signing in..." for a few seconds. One loop, settleAgyStart, takes a start
// from the transport's first answer to ready or blocked, for a fresh start on
// both transports and for a reuse.

// agyReadCap bounds one transport call of the loop.
const agyReadCap = 5 * time.Second

// agyTerminal addresses the one terminal of this start. On native Core id is
// the address that the start answered (or the roster recorded from it). On the
// legacy transport a fresh start uses the pane that spawn gave to agent start,
// and a reuse the registered agent name, as every other reuse call does.
type agyTerminal struct {
	rt     transport.Transport
	id     string
	pane   bool
	native bool
}

func (t agyTerminal) read(limit time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	reply := t.rt.Read(ctx, transport.Target{ID: t.id}, transport.Read{Source: "visible", Pane: t.pane}, transport.Call{Timeout: limit})
	return reply.Value, reply.Err == nil && reply.Valid
}

func (t agyTerminal) pressEnter(limit time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	// The answer does not matter: a failed call can still have delivered the
	// key, so it is never sent again and the screen says what happened.
	_ = t.rt.Keys(ctx, transport.Target{ID: t.id}, "Enter", t.pane, transport.Call{Timeout: limit})
}

// state reads the worker's state; atRest is the state in which the transport
// says that a start is ready.
func (t agyTerminal) state(name string, limit time.Duration) (state string, atRest bool) {
	id := name
	if t.native {
		id = t.id
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	reply := t.rt.Get(ctx, transport.Target{ID: id}, transport.Call{Timeout: limit})
	state = reply.Value.State
	atRest = state == "idle" || state == "done"
	if t.native {
		atRest = atRest && reply.Err == nil && reply.Value.Reported
	} else if state == "unknown" {
		// The legacy TUI only knows agy by its screen, and often answers this.
		atRest = true
	}
	return state, atRest
}

// agyTrustGate decides whether spawn may answer the folder question.
type agyTrustGate struct {
	on bool
	// cwd is the worker's folder.
	cwd string
	// env is the environment of the worker, for the safe-root rule.
	env platform.Env
	// shellLine admits the launch line of the shell over the block: a pane
	// that this spawn opened on the legacy transport.
	shellLine bool

	resolved     bool
	root, unsafe string
}

const (
	agyTrustOff      = "trust_cwd is off"
	agyTrustOption   = "the option that trusts the folder is not the selected one"
	agyTrustFolder   = "the folder on the screen is not the worker's folder"
	agyTrustQuoted   = "there is other text over the question"
	agyTrustIncomple = "the question on the screen is not complete"
	agyTrustMoving   = "the start time ended before two equal readings of the question"
)

// refusal returns why the question must not be answered, or "".
func (g *agyTrustGate) refusal(screen string) string {
	block, ok := startup.ReadAgyTrust(screen)
	switch {
	case !ok:
		return agyTrustIncomple
	case !g.on:
		return agyTrustOff
	case !block.YesSelected:
		return agyTrustOption
	case !block.OwnsFrame(g.shellLine):
		return agyTrustQuoted
	}
	if !g.resolved {
		g.resolved = true
		g.root, g.unsafe = trustRootEnv(g.cwd, g.env, trustOwned)
	}
	if g.unsafe != "" {
		return g.unsafe
	}
	folders := []string{g.cwd, g.root}
	if real, err := filepath.EvalSymlinks(g.cwd); err == nil {
		folders = append(folders, real)
	}
	for _, folder := range folders {
		if block.Names(folder) {
			return ""
		}
	}
	return agyTrustFolder
}

type agyVerdict int

const (
	// agyReady: the worker can take a task.
	agyReady agyVerdict = iota
	// agyBlocked: ev names a screen that spawn knows.
	agyBlocked
	// agyUnready: the transport or the screen does not show a ready worker,
	// and the screen is not one that spawn knows.
	agyUnready
	// agyGone: the worker exited.
	agyGone
)

type agyOutcome struct {
	verdict agyVerdict
	ev      startup.Evaluation
	screen  string
	state   string
	// entered is true when the one Enter was sent.
	entered bool
	// signingIn is true when the start ended on "Signing in...".
	signingIn bool
	// why says why the question was not answered.
	why string
}

type agyScreen int

const (
	agyScreenOther agyScreen = iota
	agyScreenUnread
	agyScreenLogin
	agyScreenTrust
	agyScreenPartial
	agyScreenSigningIn
)

func classifyAgyScreen(screen string, ok bool) agyScreen {
	switch {
	case !ok:
		return agyScreenUnread
	case startup.EvaluateAgyLogin(screen, true).Refuses():
		return agyScreenLogin
	case startup.EvaluateAgyTrust(screen, true).Refuses():
		return agyScreenTrust
	case startup.AgyTrustPartial(screen):
		return agyScreenPartial
	case startup.AgySigningIn(screen, true):
		return agyScreenSigningIn
	}
	return agyScreenOther
}

// agySettle is one run of settleAgyStart.
type agySettle struct {
	name     string
	terminal agyTerminal
	gate     *agyTrustGate
	// started says that the transport already reported the worker ready.
	started bool
	// window is how long a screen must stay before it decides (F5 of
	// SOH-811b); zero for a reuse, whose worker is not drawing a start.
	window   time.Duration
	poll     time.Duration
	deadline time.Time
}

func (s agySettle) limit() time.Duration {
	// A start that used its whole budget still gets one short reading.
	return min(max(time.Until(s.deadline), time.Second), agyReadCap)
}

func (s agySettle) sleep(d time.Duration) {
	if d = min(d, time.Until(s.deadline)); d > 0 {
		time.Sleep(d)
	}
}

// settleAgyStart reads the screen until it decides, never past the deadline:
//   - the login selector blocks at once;
//   - the folder question gets one Enter when the gate allows it and a second
//     reading, right before the key, is equal to the first; a refused or
//     partial question that stays for the window blocks;
//   - "Signing in..." and the question after the Enter are progress until the
//     deadline, and a block there;
//   - any other screen that stays for the window is ready when the transport
//     says so. After progress it must also have text on it.
func settleAgyStart(s agySettle) agyOutcome {
	out := agyOutcome{}
	trust := startup.Evaluation{Verdict: startup.VerdictBlocked, Reason: startup.ReasonWorkspaceTrust, Source: startup.SourceVisible}
	signIn := startup.Evaluation{Verdict: startup.VerdictBlocked, Reason: startup.ReasonSignInRequired, Source: startup.SourceVisible}
	block := func(ev startup.Evaluation) agyOutcome {
		out.verdict, out.ev = agyBlocked, ev
		return out
	}
	progress := false
	held, heldScreen := agyScreenUnread, ""
	var heldSince time.Time
	for {
		screen, ok := s.terminal.read(s.limit())
		kind := classifyAgyScreen(screen, ok)
		stale := kind == agyScreenUnread && !progress && !heldSince.IsZero()
		if stale {
			// A failed reading shows nothing new: the last one stands, and
			// never allows the key.
			kind, screen = held, heldScreen
		}
		window := s.window
		if progress {
			window = firstRunReadWindow
		}
		out.screen = screen
		if progress || !s.started {
			state, atRest := s.terminal.state(s.name, s.limit())
			out.state = state
			if state == "gone" {
				out.verdict = agyGone
				return out
			}
			if kind == agyScreenOther && !atRest || kind == agyScreenUnread {
				// Not ready, and no block that the screen names.
				if !progress && !heldSince.IsZero() && time.Since(heldSince) >= window || time.Until(s.deadline) <= 0 {
					out.verdict = agyUnready
					return out
				}
			}
			if kind == agyScreenOther && (!atRest || strings.TrimSpace(screen) == "") {
				kind = agyScreenUnread
			}
		}
		expired := time.Until(s.deadline) <= 0
		switch kind {
		case agyScreenLogin:
			return block(signIn)
		case agyScreenSigningIn:
			progress = true
			if expired {
				out.signingIn = true
				return block(signIn)
			}
			heldSince = time.Time{}
			s.sleep(s.poll)
			continue
		case agyScreenTrust, agyScreenPartial:
			if out.entered {
				if expired {
					return block(trust)
				}
				heldSince = time.Time{}
				s.sleep(s.poll)
				continue
			}
			if out.why = s.gate.refusal(screen); out.why == "" {
				again, readAgain := "", false
				if !stale {
					again, readAgain = s.terminal.read(s.limit())
				}
				if time.Until(s.deadline) <= 0 {
					out.why = agyTrustMoving
					return block(trust)
				}
				if readAgain && again == screen {
					out.entered, progress = true, true
					s.terminal.pressEnter(s.limit())
				}
				held, heldScreen, heldSince = kind, screen, time.Now()
				s.sleep(s.poll)
				continue
			}
		}
		if kind != held || heldSince.IsZero() || (kind == agyScreenTrust || kind == agyScreenPartial) && screen != heldScreen {
			held, heldScreen, heldSince = kind, screen, time.Now()
		}
		if left := window - time.Since(heldSince); left > 0 && !expired {
			s.sleep(left)
			continue
		}
		switch kind {
		case agyScreenTrust, agyScreenPartial:
			return block(trust)
		case agyScreenOther:
			out.verdict = agyReady
			return out
		}
		if s.started && !progress {
			// No reading worked: the transport's own answer decides.
			out.verdict = agyReady
			return out
		}
		if expired {
			out.verdict = agyUnready
			return out
		}
		s.sleep(s.poll)
	}
}

// agyStartDeadline is the end of the start budget: --timeout or
// spawn_timeout, counted from the start.
func agyStartDeadline(startAt time.Time, timeout string) time.Time {
	ms, ok := core.ParseTimeoutMS(timeout)
	if !ok || ms <= 0 {
		ms = 60_000
	}
	return startAt.Add(time.Duration(ms) * time.Millisecond)
}

// settleFreshAgy settles a fresh start on the terminal that it opened.
func settleFreshAgy(o *spawnOptions, terminal agyTerminal, started bool, startAt time.Time, shellLine bool, ctx *core.Config, env platform.Env) *agyOutcome {
	gate := &agyTrustGate{on: core.TrustCwdMode(ctx, env) == "on", cwd: o.cwd, env: workerLaunchEnv(o, "agy", env), shellLine: shellLine}
	out := settleAgyStart(agySettle{
		name: o.name, terminal: terminal, gate: gate, started: started,
		window: firstRunReadWindow, poll: pollMillis(env), deadline: agyStartDeadline(startAt, o.timeout),
	})
	noteAgyTrusted(o.name, o.cwd, out)
	return &out
}

// agyStartupDialog hands a start that is not ready yet to settleAgyStart when
// one of agy's own screens is up: the loop spends what is left of the budget.
func agyStartupDialog(_ context.Context, _, screen string) transport.StartupDialogAction {
	switch classifyAgyScreen(screen, true) {
	case agyScreenOther:
		return transport.StartupDialogContinue
	}
	return transport.StartupDialogBlocked
}

func noteAgyTrusted(name, cwd string, out agyOutcome) {
	if out.entered && out.verdict == agyReady {
		_, _ = fmt.Fprintf(platform.Stderr, "spawn: trust_cwd: trusted %s for '%s' (one Enter on agy's folder question)\n", text.QuoteControls(cwd), text.QuoteControls(name))
	}
}

// agyKeysCommand is the command with which the operator accepts the question.
func agyKeysCommand(name, terminal string, env platform.Env) string {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return "hc keys " + terminal + " enter"
	}
	return "herdr agent send-keys " + name + " enter"
}

// agyBlockedLine is the one line of a blocked agy start. It holds no text of
// the screen. clearLineSent is the legacy record of SOH-811b F4.
func agyBlockedLine(name, terminal, cwd string, out agyOutcome, clearLineSent bool, env platform.Env) string {
	read := "herdr agent read " + name + " --source visible"
	if env.Get("SOHO_TRANSPORT") == "hc" {
		read = "hc read " + terminal
	}
	input := "no input was sent"
	if clearLineSent {
		input = "a clear-line character (Ctrl-U) was sent before the assistant started and nothing was typed into the dialog"
	}
	head := fmt.Sprintf("agent '%s' (agy) startup is blocked: ", name)
	const open = "; the worker's terminal is left open for you"
	switch {
	case out.verdict == agyUnready:
		if out.entered {
			input = "one Enter was sent to trust the folder"
		}
		return head + "its screen does not show a ready agy; " + input + "; look at it with '" + read + "', then dispatch" + open
	case out.signingIn:
		if out.entered {
			input = "one Enter was sent to trust the folder"
		}
		return head + "agy is still showing \"Signing in...\"; " + input + "; wait for the sign-in to end ('" + read + "'), then dispatch" + open
	case out.ev.Reason == startup.ReasonSignInRequired:
		return head + "agy requires Google OAuth sign-in; " + input + "; complete the sign-in in that terminal, then dispatch" + open
	}
	step := "accept it with '" + agyKeysCommand(name, terminal, env) + "', then dispatch"
	why := out.why
	switch {
	case out.entered:
		input, why = "one Enter was sent", "the question is still on the screen"
	case why == agyTrustOption:
		step = "select \"Yes, I trust this folder\" in that terminal, " + step
	case why != agyTrustOff:
		step = "check it with '" + read + "', " + step
	}
	if why != "" {
		input = why + ", " + input
	}
	return head + "agy is asking to trust " + text.QuoteControls(cwd) + "; " + input + "; " + step + open
}

// agyPrintable keeps the lines of a screen and escapes every other control
// character.
func agyPrintable(screen string) string {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = text.QuoteControls(strings.ReplaceAll(line, "\t", " "))
	}
	return strings.Join(lines, "\n")
}

// agyShownScreen is the screen that a blocked start prints after its line:
// the login selector, as before SOH-955, and nothing for the other screens,
// whose line says all.
func agyShownScreen(out agyOutcome) string {
	if out.verdict == agyBlocked && !out.signingIn && out.ev.Reason == startup.ReasonSignInRequired {
		return agyPrintable(out.screen)
	}
	return ""
}

// gateAgyReuse settles a reused agy worker with the rules of a fresh start,
// and ends the spawn when it is not ready.
func gateAgyReuse(svc transport.Services, name, role, sd, line, timeout string, ctx *core.Config, env platform.Env, w spawnWriter) {
	f := strings.Split(line, "\t")
	native := env.Get("SOHO_TRANSPORT") == "hc"
	id := name
	if native {
		id = fieldAt(f, 1)
	}
	cwd := fieldAt(f, 6)
	out := settleAgyStart(agySettle{
		name: name, terminal: agyTerminal{rt: svc.Runtime, id: id, native: native},
		gate:    &agyTrustGate{on: core.TrustCwdMode(ctx, env) == "on", cwd: cwd, env: env},
		started: true, poll: pollMillis(env), deadline: agyStartDeadline(time.Now(), timeout),
	})
	noteAgyTrusted(name, cwd, out)
	switch out.verdict {
	case agyReady:
		return
	case agyGone:
		core.DieFriction(fmt.Sprintf("spawn: reusable agy worker '%s' exited after the folder question; retry spawn", name), 4, "", "spawn")
	}
	refuseBlockedAgy(svc, name, role, sd, line, out, ctx, env, w)
}

// refuseBlockedAgy prints the receipt and the line of an agy worker that is
// already open and blocked at its start, and ends the spawn with 7. It opens
// and closes nothing.
func refuseBlockedAgy(svc transport.Services, name, role, sd, line string, out agyOutcome, ctx *core.Config, env platform.Env, w spawnWriter) {
	f := strings.Split(line, "\t")
	if !commitReuseRole(sd, name, line, fieldAt(f, 3), nil) {
		refuseStaleReuse(name)
	}
	state := out.state
	if state == "" {
		state, _ = agentGetState(svc.Runtime, name)
	}
	ev := out.ev
	if out.verdict == agyUnready {
		ev = startup.Evaluation{Verdict: startup.VerdictUnverified, Reason: startup.ReasonComposerUnproven, Source: startup.SourceVisible}
	}
	obj := jsonjs.O("name", name, "pane_id", fieldAt(f, 1), "kind", "agy", "role", role, "family", fieldAt(f, 4), "reused", true, "previous_role", fieldAt(f, 3), "effort", fieldAt(f, 14), "model", fieldAt(f, 8), "agent_args", fieldAt(f, 13), "status", "blocked_at_startup")
	if port := core.RosterE2EPort(f); port != "" {
		obj.Set("e2e_port", port)
	}
	obj.Set("startup_evidence", jsonjs.O(startup.FieldState, state, startup.FieldReason, ev.Reason, startup.FieldSource, ev.Source))
	w.line(obj)
	Warn(agyBlockedLine(name, fieldAt(f, 1), fieldAt(f, 6), out, false, env), ctx, env, "spawn")
	_, _ = fmt.Fprint(platform.Stdout, agyShownScreen(out))
	platform.Die("", 7)
}

// refuseAgyDuplicate ends a spawn that would open a second agy worker beside
// one of the same role and folder that is blocked at its start: a live worker
// of this session with no task yet, on one of agy's start screens or reported
// blocked. It only reads.
func refuseAgyDuplicate(svc transport.Services, o spawnOptions, sd string, ctx *core.Config, env platform.Env) {
	if sd == "" {
		return
	}
	native := env.Get("SOHO_TRANSPORT") == "hc"
	for _, line := range lastRosterRows(core.RosterRows(sd)) {
		f := strings.Split(line, "\t")
		name := fieldAt(f, 0)
		if name == "" || fieldAt(f, 2) != "agy" || fieldAt(f, 3) != o.role || !dispatch.SamePath(fieldAt(f, 6), o.cwd, platform.Current()) || core.LastReport(sd, name) != "" {
			continue
		}
		terminal := agyTerminal{rt: svc.Runtime, id: name, native: native}
		if native {
			terminal.id = fieldAt(f, 1)
		}
		state, _ := terminal.state(name, agyReadCap)
		if state == "gone" || state == "unavailable" {
			continue
		}
		screen, ok := terminal.read(agyReadCap)
		out := agyOutcome{screen: screen, state: state}
		switch classifyAgyScreen(screen, ok) {
		case agyScreenTrust, agyScreenPartial:
			out.verdict, out.ev = agyBlocked, startup.Evaluation{Verdict: startup.VerdictBlocked, Reason: startup.ReasonWorkspaceTrust, Source: startup.SourceVisible}
		case agyScreenLogin, agyScreenSigningIn:
			out.verdict, out.ev = agyBlocked, startup.Evaluation{Verdict: startup.VerdictBlocked, Reason: startup.ReasonSignInRequired, Source: startup.SourceVisible}
			out.signingIn = startup.AgySigningIn(screen, ok)
		default:
			if state != "blocked" {
				continue
			}
			out.verdict = agyUnready
		}
		_, _ = fmt.Fprintf(platform.Stderr, "soho: spawn: worker '%s' of this session is blocked at its start; no other worker was opened (--fresh opens one)\n", name)
		refuseBlockedAgy(svc, name, o.role, sd, line, out, ctx, env, o.jsonWriter)
	}
}
