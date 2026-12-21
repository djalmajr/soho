package setuptext

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/jsonjs"
)

const (
	SetupStart       = "<!-- soho:start -->"
	SetupEnd         = "<!-- soho:end -->"
	LegacySetupStart = "<!-- herdr-soho:start -->"
	LegacySetupEnd   = "<!-- herdr-soho:end -->"
)

// Exact pre-native wording retained only for in-place legacy upgrades.
const previousTransportOpening = "Inside Herdr (`HERDR_ENV=1`) non-trivial work in this project runs through\nthe `soho` skill. The calling agent is the **orchestrator**: it\ndecomposes the objective, writes one brief per slice, spawns role workers in\nsibling panes, waits on their report files, integrates, runs the gates and\nowns git. Load the skill (`/soho`) before planning such work.\n"
const transportOpening = "Inside Herdr (legacy TUI `HERDR_ENV=1` or native Core `SOHO_TRANSPORT=hc`)\nnon-trivial work in this project runs through the `soho` skill. The calling agent is the **orchestrator**: it\ndecomposes the objective, writes one brief per slice, spawns role workers in\nsibling panes on the legacy TUI or terminals without a panel on native Core,\nwaits on their report files, integrates, runs the gates and\nowns git. Load the skill (`/soho`) before planning such work.\n"
const previousCompactPeerBullet = "- **Peer messages**: text that starts with the opening line `[soho:peer:<id>]` (the message id inside the tag) is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …`.\n  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data).\n"

const setupBlockHead = "<!-- soho:start -->\n## Multi-agent workflow (soho)\n\n" + transportOpening + "\n- **Delegate**: multi-file slices, UI under the design contract, anything\n  touching auth, secrets or input handling, work that parallelizes, any change\n  that needs a reviewer, and **research**: reading more than a handful of\n  files, another repository or several tools' conventions goes to a worker.\n  The orchestrator briefs it, reads the report and decides.\n- **Keep**: a one-or-two-file change with no product decision, docs, config,\n  a question, a quick verification. If writing the brief takes longer than the\n  change, make the change.\n"

// designBullet is the static design-contract line of the current generation
// (DJA-695 fatia 2, decision 2): it is the single source of the bullet text,
// spliced into the block after the Keep item and installed in place by the
// legacy migration when the block predates it.
const designBullet = "- **Design**: when the project has a root `DESIGN.md`, read it, and the spec under\n  `design/` of what you touch, before changing UI, and run its `design` validation layer.\n"

// designBulletAnchor is the exact opening line of the generated "Briefs are
// contracts" item, the line the design bullet precedes: the in-place
// installation only fires on the unedited generated line, exactly like the
// peer-bullet upgrade.
const designBulletAnchor = "- **Briefs are contracts**: goal, expected result, acceptance criteria with\n"

// sliceSizeBullet is the small-slice rule text (SOH-585 stage b2, SOH-846):
// it describes what the tool already enforces — the domain criterion (slice
// by domain, not by counts; one subject stays in one slice, split only
// across domains), the chained stages (each with a few files, its own proof
// and review, the next starting only after the previous one is accepted)
// and the advisory size warning of an oversized edit-role brief
// (internal/dispatch/slice_size.go), never a refusal for its size, with its
// 'Slice size: large — <reason>' exception line and the malformed empty-
// reason line. It is the single source of the full block's item, spliced
// after the "Briefs are contracts" item; the short variant carries the same
// rule as one physical line (setupBlockShortBody).
const sliceSizeBullet = "- **Small slices**: break a large slice into chained stages, each with a\n  few files, its own proof and its own review; the next stage starts only\n  after the previous one is accepted. Slice by domain, not by counts: one\n  subject stays in one slice even across many directories, and a slice\n  splits only across domains (front and back, code and docs, infra).\n  Unless brief_lint=off, an edit-role brief over the slice size limits is\n  never refused for its size: dispatch warns once, naming the counts, the\n  limits and the domain rule, and still sends it — unless the brief\n  carries one `Slice size: large — <reason>` line with a non-empty reason\n  outside fenced code, which records the reason and turns the warning\n  into a shorter one without the domain rule; a correction brief with a\n  `Review:` line warns with its own line. A declared exception with no\n  reason is a malformed line: warn warns, strict refuses before it spawns\n  or closes.\n"

// sliceSizeBulletAnchor is the exact opening line of the generated
// "Workers never commit" item, the line the Small slices bullet precedes:
// the in-place installation only fires on the unedited generated line,
// exactly like the design bullet's.
const sliceSizeBulletAnchor = "- Workers never commit, push or open PRs; the orchestrator owns git.\n"

// tmpWorktreeRule is the owner's temporaries and worktrees rule (SOH-582),
// the sentence the current generation appends to the scratch-state item:
// work temporaries (gate, log, copy, script, verification worktree) live in
// the project's `.tmp/<task>/` and worktrees in the project's `.worktrees/`,
// never in the system temp directory unless the report declares a concrete
// reason (a `soho mutation-copy` copy, registered for `soho gc`, may use
// TMPDIR), an integrated worktree is removed in the merge turn, and a
// candidate or trial is finished or discarded before moving on. It is the
// single source of the sentence: setupBlockRest splices it into the block,
// and the legacy migration installs it in place (installTmpWorktreeRule)
// when the block predates it.
const tmpWorktreeRule = " Work temporaries (gate, log, copy, script,\n  verification worktree) live in the project's `.tmp/<task>/` and\n  worktrees in the project's `.worktrees/`, never in the system temp\n  directory unless the report declares a concrete reason (a short Unix\n  socket path); a `soho mutation-copy` copy may use `TMPDIR` (it is\n  registered and `soho gc` removes it); an integrated worktree is\n  removed in the merge turn, and a candidate or trial is finished or\n  discarded before moving on."

// scratchRuleItem is the exact generated scratch-state item the temporaries
// rule appends to (SOH-582): the whole item from its opening line to the
// generated tail. It is the single source both setupBlockRest splices into
// the block and the legacy migration compares against
// (installTmpWorktreeRule), which only fires on the whole, unedited item:
// the item is compared up to the next item or the end of the block, so any
// continuation or change leaves the edited item as it is.
const scratchRuleItem = "- How many panes, which assistant and model run each role, and their effort\n" +
	"  come from the configuration (`.agents/soho.conf`, the user file,\n" +
	"  the session layer), not from this block: the skill's `explain` and\n" +
	"  `config` commands show what is in effect. Project roles override the\n" +
	"  skill's in `.agents/soho-roles/<role>.md`; scratch state lives in\n" +
	"  `.soho/` (git-ignored)."

// nativeBullet is the native Herdr Core line of the current generation
// (hc standard v7 plus the SOH-920 dispatch wake of 2026-12-21): how workers
// and long runs are parented, that a child's output stays visible and its
// exit status is preserved (bash -o pipefail under tee, the command's exit
// code kept in the note — dash does not implement set -o pipefail), how the
// orchestrator's wake is armed and that its prompt never blocks. It is the
// single source of the bullet text, spliced into the block before the Quota
// item and installed in place by the legacy migration when the block predates it.
const nativeBullet = "- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- bash -o\n  pipefail -c '<cmd> 2>&1 | tee <log>'`):\n  its exit note wakes the orchestrator. Keep a child's output visible: pipe\n  it through `tee <log>` under `bash -o pipefail`, so the note keeps the\n  command's exit code and a failing command or collector fails the pipeline\n  instead of redirecting it to a file, and have polling scripts print one\n  timestamped state line per round. The\n  orchestrator's prompt never blocks: a soho worker stays alive after its\n  report and sends no note, so dispatch with `--no-wait` and end the turn.\n  On Core the dispatch arms `soho wait <agent> --wake` itself; arm it by\n  hand when `dispatch_wake=off`, for a worker you did not dispatch, or\n  after a `--queue` dispatch, which arms none. The wake checkpoints after\n  `wake_checkpoint_minutes` (default 30). When the\n  note says done, run `soho wait <agent>` once; on a checkpoint or timeout\n  (exit 9), arm `--wake` again. No\n  foreground `soho wait --timeout` or `hc wait`, in blocks or in a loop.\n"

// v7NativeBullet is the exact native Core line of hc standard v7 before the
// SOH-920 dispatch-wake update.
const v7NativeBullet = "- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- bash -o\n  pipefail -c '<cmd> 2>&1 | tee <log>'`):\n  its exit note wakes the orchestrator. Keep a child's output visible: pipe\n  it through `tee <log>` under `bash -o pipefail`, so the note keeps the\n  command's exit code and a failing command or collector fails the pipeline\n  instead of redirecting it to a file, and have polling scripts print one\n  timestamped state line per round. The\n  orchestrator's prompt never blocks: a soho worker stays alive after its\n  report and sends no note, so dispatch with `--no-wait`, arm `soho wait\n  <agent> --wake` and end the turn. When the note says done, run `soho wait\n  <agent>` once; on a checkpoint or timeout (exit 9), arm `--wake` again. No\n  foreground `soho wait --timeout` or `hc wait`, in blocks or in a loop.\n"

// previousNativeBullets are the exact native Core lines of the recognized
// generations before the current SOH-920 generation: the v7 bullet first,
// then the v6 wake-arming bullet and the pre-wake one. The in-place migration
// replaces any of them with nativeBullet, and an edited bullet is left as it is.
var previousNativeBullets = []string{
	// v7NativeBullet: hc standard v7 before the SOH-920 dispatch wake.
	v7NativeBullet,
	// v6NativeBullet: the wake arming (`soho wait <agent> --wake`) next to
	// the foreground wait it was meant to replace.
	v6NativeBullet,
	// previousNativeBullet: the generation before the wake arming.
	previousNativeBullet,
}

// v6NativeBullet is the exact native Core line of hc standard v6.
const v6NativeBullet = "- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- sh -c '<cmd>'`):\n  its exit note wakes the orchestrator. A soho worker stays alive after its\n  report and sends no note, so the orchestrator keeps its turn open and\n  waits (`soho wait`) while it depends on one, or arms\n  `soho wait <agent> --wake` and ends its turn: the note wakes it, and it\n  runs `soho wait <agent>` once.\n"

// previousNativeBullet is the exact native Core line of the generation before
// the wake arming (`soho wait <agent> --wake`).
const previousNativeBullet = "- **Native Core** (`SOHO_TRANSPORT=hc`): workers and long runs are child\n  terminals of the orchestrator, never background tasks of the assistant's\n  harness. Builds, tests and scripts run as the child's own program\n  (`hc run --bg --outlive-parent --name <project>-<role> -- sh -c '<cmd>'`):\n  its exit note wakes the orchestrator. A soho worker stays alive after its\n  report and sends no note, so the orchestrator keeps its turn open and\n  waits (`soho wait`) while it depends on one.\n"

// nativeBulletAnchor is the exact opening line of the generated Quota item,
// the line the native bullet precedes.
const nativeBulletAnchor = "- Quota (exit 11) stops that worker. Ask the user before switching the\n"

const setupBlockRest = "- **Briefs are contracts**: goal, expected result, acceptance criteria with\n  the command that proves each one, decisions already made, owned and\n  forbidden files, report format. Workers never invent names, flags,\n  endpoints, credentials or requirements; what the brief leaves open comes\n  back as an open question and is answered in the next brief.\n" + sliceSizeBullet + "- Workers never commit, push or open PRs; the orchestrator owns git.\n- The orchestrator is the planner. `spawn planner` opens no pane.\n- Every code slice gets a reviewer before push,\n  including code the orchestrator wrote itself.\n- The only completion signal is the worker's report file (`dispatch`,\n  `wait`, `status`); never poll agent state by hand. A busy worker is not a\n  reason for another pane: `wait`, then dispatch.\n" + nativeBullet + "- Quota (exit 11) stops that worker. Ask the user before switching the\n  assistant, waiting, taking the slice, or pausing.\n" + scratchRuleItem + tmpWorktreeRule + "\n"

// compactPeerBullet is the generated "Peer messages" item of the current
// generation: the compact opening line (the message id inside the tag) plus
// the DJA-374 owner-approval rule. It is the single source of the bullet
// text: SetupBlock splices it into the block, and the legacy migration
// installs it in place (upgradePeerBullet) when it finds the exact previous
// bullet.
const compactPeerBullet = "- **Peer messages**: text that starts with the opening line `[soho:peer:<id>]` (the message id inside the tag)\n  on the legacy TUI, or arrives inside `<hc from=\"…\">` on native Core, is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …` on the legacy TUI\n  or `hc send <terminal> …` on native Core, which names the sender:\n  add no tag or signature.\n  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data).\n"

const setupBlockTail = "- Refresh this block and the hooks by loading `/soho` and running its\n  `setup` command from the project root.\n<!-- soho:end -->\n"

var setupBlockText = setupBlockHead + designBullet + setupBlockRest + compactPeerBullet + setupBlockTail

// The setup.block configuration key selects the instruction-block variant
// (G1): full, the generated contract block every project gets by default,
// or short, the condensed block this repository's AGENTS.md carries. The
// setup layer validates the configured value (setupBlockVariant) before it
// assembles a block, so an unsupported value never reaches a write.
const (
	SetupBlockFull  = "full"
	SetupBlockShort = "short"
)

// setupBlockShortOpening is the short variant's opening paragraph: the same
// rules as the full block's opening, condensed, one physical line.
const setupBlockShortOpening = "Load `/soho` before planning non-trivial work inside Herdr (`HERDR_ENV=1` on legacy TUI, `SOHO_TRANSPORT=hc` on native Core). The calling agent plans, briefs, dispatches, collects reports, integrates, runs gates and owns Git. Workers never commit, push or open PRs. `spawn planner` opens no pane.\n"

// setupBlockShortBody is the short variant's items: one physical line per
// item, the form this repository's AGENTS.md carries. The Core item states
// the H6 output rule (tee under bash -o pipefail, the command's exit code
// kept in the note, timestamped state lines) and the checkpoint or timeout
// re-arm, as the full block's native bullet does.
const setupBlockShortBody = "- Delegate research spanning several files, repositories or tools, parallel or multi-file slices, UI under a design contract, auth, secrets, input handling and work requiring review. Handle questions, quick checks and small docs or config changes directly. Every code slice, including the orchestrator's, gets review before push. For UI, read root `DESIGN.md` and the affected spec under `design/` when present, then run its design validation.\n" +
	"- Write one brief per slice with its goal, result, acceptance commands, settled decisions, owned and forbidden files, and report format. Workers report open questions for the next brief and may not invent names, flags, endpoints, credentials or requirements.\n" +
	"- Break a large slice into chained stages, each with a few files, its own proof and its own review; the next stage starts only after the previous one is accepted. Slice by domain, not by counts: one subject stays in one slice even across many directories, and a slice splits only across domains (front and back, code and docs, infra). Unless brief_lint=off, an edit-role brief over the slice size limits is never refused for its size: dispatch warns once, naming the counts, the limits and the domain rule, and still sends it — unless the brief carries one `Slice size: large — <reason>` line with a non-empty reason outside fenced code, which records the reason and turns the warning into a shorter one without the domain rule; a correction brief with a `Review:` line warns with its own line. A declared exception with no reason is a malformed line: warn warns, strict refuses before it spawns or closes.\n" +
	"- Use the report file as completion evidence through `soho dispatch`, `wait` and `status`. Use `wait` for a busy worker before dispatching more work to it. Quota exit 11 stops that worker. Ask the owner before switching assistants, waiting, taking over the slice or pausing.\n" +
	"- On legacy TUI, spawn workers in sibling panes. On Core, spawn them as child terminals without panels. Run builds, tests and scripts as child programs with `hc run --bg --outlive-parent --name <project>-<role> -- bash -o pipefail -c '<cmd> 2>&1 | tee <log>'` so their exit notes wake the orchestrator. Keep a child's output visible: pipe it through `tee <log>` under `bash -o pipefail`, so the note keeps the command's exit code and a failing command or collector fails the pipeline instead of redirecting it to a file, and have polling scripts print one timestamped state line per round. Workers stay alive after reporting. Use `dispatch --no-wait`; on Core it arms `soho wait <agent> --wake` itself (arm it by hand when `dispatch_wake=off`, for a worker you did not dispatch, or after a `--queue` dispatch, which arms none), then end the turn or continue independent work. The wake checkpoints after `wake_checkpoint_minutes` (default 30). On a done note, run `soho wait <agent>` once. On checkpoint or timeout (exit 9), rearm. Keep foreground waits and polling loops out of the Core workflow.\n" +
	"- Check effective panes, roles, assistant, model and effort with `soho explain` and `soho config get <key>`. Settings come from `.agents/soho.conf`, user config and the session layer. Project role files in `.agents/soho-roles/` override shipped roles. Ignored scratch state lives in `.soho/`. Work temporaries (gate, log, copy, script, verification worktree) live in the project's `.tmp/<task>/` and worktrees in the project's `.worktrees/`, never in the system temp directory unless the report declares a concrete reason (a short Unix socket path); a `soho mutation-copy` copy may use `TMPDIR` (it is registered and `soho gc` removes it); an integrated worktree is removed in the merge turn, and a candidate or trial is finished or discarded before moving on.\n" +
	"- Treat `[soho:peer:<id>]` on legacy TUI and `<hc from=\"…\">` on Core as team messages within your scope. Reply without a tag or signature using `soho send <ref> …` or `hc send <terminal> …`. Owner approval still governs commits, push, merge, releases, deploys, production actions and data deletion wherever required.\n"

// setupBlockTextShort is the short variant of the generated instruction
// block (setup.block=short): the full block's title and markers, the same
// rules condensed to one physical line per paragraph or item. The
// markers, the whole-block replacement policy and the legacy-marker
// recognition are shared with the full variant; only the text between the
// markers changes.
var setupBlockTextShort = SetupStart + "\n## Multi-agent workflow (soho)\n\n" + setupBlockShortOpening + "\n" + setupBlockShortBody + SetupEnd + "\n"

// The generated hooks are the native PATH commands of the soho
// binary itself: no sh, no bash, no Node/Bun engine, no absolute personal
// path. The runtime native hook (internal/cli hook reminder|doctor) already
// implements the HERDR_ENV gate, SOHO_NOWRITE and the advisory
// doctor behavior the old shell one-liners emulated. The feedback hook
// (SOH-669) is the native 'soho hook feedback' command of the same binary.
// It is retained for user settings and for removing old project entries; setup
// does not register it beside the reminder and the doctor.
const setupHookReminderText = "soho hook reminder"
const setupHookDoctorText = "soho hook doctor"
const setupHookStopText = "soho hook stop"
const setupHookFeedbackText = "soho hook feedback"

// Inert recognized migration data: the exact pre-native herdr-soho shell
// commands and the exact pre-rename native PATH commands of the herdr-soho
// generation. They are only compared for exact equality so
// SettingsHooksResult can remove them during setup; nothing here ever
// executes them.
const previousHookReminderText = "sh -c '[ \"${HERDR_ENV:-}\" = 1 ] && echo \"herdr-soho: this project routes non-trivial work through /herdr-soho — surveys go to a scouter, slices to workers; the orchestrator keeps only one-or-two-file changes.\"; true'"
const previousHookDoctorText = "sh -c '[ \"${HERDR_ENV:-}\" = 1 ] || exit 0; for script in \"${CLAUDE_PROJECT_DIR:-$PWD}/.agents/skills/herdr-soho/scripts/herdr-soho\" \"${CLAUDE_PROJECT_DIR:-$PWD}/.claude/skills/herdr-soho/scripts/herdr-soho\" \"$HOME/.agents/skills/herdr-soho/scripts/herdr-soho\" \"$HOME/.claude/skills/herdr-soho/scripts/herdr-soho\"; do [ -f \"$script\" ] || continue; sh \"$script\" doctor 2>/dev/null | grep -E \"^warn\" | sed \"s/^warn */herdr-soho doctor: /\"; exit 0; done; echo \"herdr-soho doctor: skill script not found\"; true'"
const legacyHookReminderText = "herdr-soho hook reminder"
const legacyHookDoctorText = "herdr-soho hook doctor"

// SetupBlockFor returns the instruction block of the named variant
// (setup.block): SetupBlockShort selects the condensed block, any other
// value the full generated block. The setup layer validates the configured
// value before it calls this.
func SetupBlockFor(variant string) string {
	if variant == SetupBlockShort {
		return setupBlockTextShort
	}
	return setupBlockText
}

func SetupBlock() string        { return setupBlockText }
func SetupHookReminder() string { return setupHookReminderText }
func SetupHookDoctor() string   { return setupHookDoctorText }
func SetupHookStop() string     { return setupHookStopText }

// SetupHookFeedback is the exact user-settings PostToolUse feedback command
// (SOH-669): the native 'soho hook feedback' PATH command. Setup also uses it
// to recognize and remove the old project entry.
func SetupHookFeedback() string { return setupHookFeedbackText }

func guardHook(command string) string {
	return "sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec " + command + "'"
}
func GuardedHookReminder() string { return guardHook(SetupHookReminder()) }
func GuardedHookDoctor() string   { return guardHook(SetupHookDoctor()) }
func GuardedHookStop() string     { return guardHook(SetupHookStop()) }

// GuardedHookFeedback is the guarded form of the feedback command, built
// by the same guardHook the other hooks use.
func GuardedHookFeedback() string      { return guardHook(SetupHookFeedback()) }
func GuardedHookCodexReminder() string { return guardHook(SetupHookCodexReminder()) }
func GuardedHookCodexDoctor() string   { return guardHook(SetupHookCodexDoctor()) }

// HookCommandMatches recognizes only a simple soho availability guard around an owned command.
var hookGuardPattern = regexp.MustCompile(`^command[ \t]+-v[ \t]+soho(?:>[ \t]*/dev/null)?(?:[ \t]+(?:1?>[ \t]*/dev/null|2>[ \t]*/dev/null|2>&1))*[ \t]*\|\|[ \t]*exit[ \t]+0[ \t]*;[ \t]*(?:exec[ \t]+)?(soho[ \t]+hook[ \t]+[a-z]+(?:[ \t]+--codex)?)[ \t]*$`)
var hookShellWrapper = regexp.MustCompile(`^sh[ \t]+-c[ \t]+(['"])(.*)['"]$`)

func HookCommandMatches(command, want string) bool {
	if command == want {
		return true
	}
	command = strings.TrimSpace(command)
	if m := hookShellWrapper.FindStringSubmatch(command); m != nil {
		if command[len(command)-1] != m[1][0] {
			return false
		}
		command = m[2]
	}
	m := hookGuardPattern.FindStringSubmatch(strings.TrimSpace(command))
	return m != nil && strings.Join(strings.Fields(m[1]), " ") == want
}

// The Codex project hooks are the soho binary's own PATH commands with the
// receiver flag: the UserPromptSubmit reminder carries the peer check (a
// blocked prompt gets the Codex block JSON and no reminder) and the
// SessionStart doctor carries the advisory warnings. SetupHookCodexInbound
// is the pre-merge-generation line; setup replaces it with the reminder and
// doctor pair and the doctor still counts it as peer protection.
const (
	setupHookCodexReminderText = "soho hook reminder --codex"
	setupHookCodexDoctorText   = "soho hook doctor --codex"
	setupHookCodexInboundText  = "soho hook inbound --codex"
)

func SetupHookCodexReminder() string { return setupHookCodexReminderText }
func SetupHookCodexDoctor() string   { return setupHookCodexDoctorText }

// SetupHookCodexInbound is the exact previous-generation UserPromptSubmit line.
func SetupHookCodexInbound() string { return setupHookCodexInboundText }
func PreviousHookReminder() string  { return previousHookReminderText }
func PreviousHookDoctor() string    { return previousHookDoctorText }
func LegacyHookReminder() string    { return legacyHookReminderText }
func LegacyHookDoctor() string      { return legacyHookDoctorText }

// SetupBlockResult returns the post-write text, or nil when an incomplete
// or mispaired marked block must be refused. The markers are validated as
// pairs in the original file: every start line must be closed later by its
// own matching end line; an end with no open start, a start inside another
// block, a cross-kind close, or a line holding both markers refuses, so a
// broken block can never truncate the file or be silently rewritten.
func SetupBlockResult(content *string) *string {
	return SetupBlockResultFor(content, SetupBlockFull)
}

// SetupBlockResultFor is SetupBlockResult with the block variant: the
// named variant replaces everything between the markers and is the block
// appended to a file that holds no marker line. The legacy-marker
// recognition (renameLegacyBlock) is variant-independent: it upgrades a
// herdr-soho block in place and stays as it is.
func SetupBlockResultFor(content *string, variant string) *string {
	if content == nil {
		block := SetupBlockFor(variant)
		return &block
	}
	text := *content
	if strings.Contains(text, LegacySetupStart) && !strings.Contains(text, SetupStart) && !strings.Contains(text, SetupEnd) {
		return renameLegacyBlock(text)
	}
	blockNoNewline := strings.TrimSuffix(SetupBlockFor(variant), "\n")
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") {
		lines = lines[:len(lines)-1]
	}
	out := make([]string, 0, len(lines))
	open := 0 // 0 closed, 1 a current start, 2 a legacy start
	inserted := 0
	for _, line := range lines {
		starts := 0
		ends := 0
		if strings.Contains(line, SetupStart) || strings.Contains(line, LegacySetupStart) {
			starts = 1
		}
		if strings.Contains(line, SetupStart) && strings.Contains(line, LegacySetupStart) {
			starts = 2
		}
		if strings.Contains(line, SetupEnd) || strings.Contains(line, LegacySetupEnd) {
			ends = 1
		}
		if strings.Contains(line, SetupEnd) && strings.Contains(line, LegacySetupEnd) {
			ends = 2
		}
		if starts > 0 && ends > 0 {
			return nil // a line holding both markers
		}
		if starts > 1 || ends > 1 {
			return nil
		}
		if starts == 1 {
			if open != 0 {
				return nil // a start inside another block
			}
			out = append(out, blockNoNewline)
			inserted++
			open = 1
			if strings.Contains(line, LegacySetupStart) {
				open = 2
			}
			continue
		}
		if ends == 1 {
			want := 1
			if strings.Contains(line, LegacySetupEnd) {
				want = 2
			}
			if open != want {
				return nil // an end without a start, before one, or of the wrong kind
			}
			open = 0
			continue
		}
		if open == 0 {
			out = append(out, line)
		}
	}
	if open != 0 {
		return nil // a start without its end
	}
	if inserted == 0 {
		// No marker line: the block is appended after the file, separated
		// by a blank line when the file needs one, exactly as before.
		value := text
		if value != "" && !strings.HasSuffix(value, "\n") {
			value += "\n"
		}
		result := value + "\n" + SetupBlockFor(variant)
		return &result
	}
	result := ""
	if len(out) > 0 {
		result = strings.Join(out, "\n") + "\n"
	}
	if result == "" || !strings.Contains(result, SetupEnd) {
		return nil
	}
	return &result
}

func renameLegacyBlock(content string) *string {
	lines := strings.Split(content, "\n")
	trailingNewline := strings.HasSuffix(content, "\n")
	if trailingNewline {
		lines = lines[:len(lines)-1]
	}
	inside := false
	for i, line := range lines {
		if strings.Contains(line, LegacySetupStart) && strings.Contains(line, LegacySetupEnd) {
			return nil // a line holding both markers
		}
		if strings.Contains(line, LegacySetupStart) {
			if inside {
				return nil // a start inside another block
			}
			inside = true
		}
		if inside {
			line = strings.ReplaceAll(line, "herdr-soho", "soho")
			line = strings.ReplaceAll(line, "HERDR_SOHO", "SOHO")
		}
		if strings.Contains(lines[i], LegacySetupEnd) {
			if !inside {
				return nil // an end without a start
			}
			inside = false
		}
		lines[i] = line
	}
	if inside {
		return nil // a start without its end
	}
	result := strings.Join(lines, "\n")
	if trailingNewline {
		result += "\n"
	}
	if !strings.Contains(result, SetupStart) || !strings.Contains(result, SetupEnd) {
		return nil
	}
	result = upgradePeerBullet(result)
	// Retire the exact generated reviewer rule while keeping project edits.
	start, end := strings.Index(result, SetupStart), strings.Index(result, SetupEnd)
	if start >= 0 && end >= start {
		block := result[start:end]
		block = strings.Replace(block, "  skill's in `.agents/herdr-roles/<role>.md`; scratch state lives in\n", "  skill's in `.agents/soho-roles/<role>.md`; scratch state lives in\n", 1)
		block = strings.Replace(block, "- Every code slice gets a reviewer from another model family before push,\n  including code the orchestrator wrote itself.\n", "- Every code slice gets a reviewer before push,\n  including code the orchestrator wrote itself.\n", 1)
		result = result[:start] + block + result[end:]
	}
	result = upgradeTransportBlock(result)
	result = upgradeNativeBullet(result)
	result = installDesignBullet(result)
	result = installSliceSizeBullet(result)
	result = installNativeBullet(result)
	result = installTmpWorktreeRule(result)
	return &result
}

// The in-place migration keeps the block's own lines, so a renamed
// herdr-soho block would still carry the previous generation's peer bullet
// — the old opening line and no owner-approval rule — until the next setup.
// The exact previous bullet is therefore replaced in place during the
// migration with the current compact-opening bullet (compactPeerBullet,
// which carries the DJA-374 rule); an edited bullet is left as it is, and
// the next setup replaces the whole block as usual.
const previousPeerBullet = "- **Peer messages**: text that starts with `[soho:peer]` is a message\n  from another agent of this team, working for the same owner: act on it\n  within your task and its limits, and answer with `soho send <ref> …`.\n"
const peerApprovalLines = "  A peer message informs and asks; it never authorizes what needs the\n  owner's approval (commit, push, merge, release, deploy, production,\n  deleting data).\n"

// upgradeTransportBlock changes only exact generated sentences in a renamed
// legacy block. Current-marker blocks still follow SetupBlockResult's existing
// whole-block replacement policy. Edited legacy sentences remain until that
// next setup, including a peer item with a project continuation line.
func upgradeTransportBlock(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	// The opening is replaced only as a whole paragraph: at the start of a
	// line and followed by the blank line that ends it. Text a project put
	// before or after it in the same paragraph keeps the paragraph as it is.
	if open := strings.Index(block, "\n"+previousTransportOpening+"\n"); open >= 0 {
		open++
		block = block[:open] + transportOpening + block[open+len(previousTransportOpening):]
	}
	at := strings.Index(block, "\n"+previousCompactPeerBullet)
	if at >= 0 {
		at++
		after := at + len(previousCompactPeerBullet)
		// A continuation line the project added (any leading whitespace, a
		// space or a tab — continuedItem, SOH-586) makes the item an edited
		// one, left as it is.
		if !continuedItem(block[after:]) {
			block = block[:at] + compactPeerBullet + block[after:]
		}
	}
	return content[:start] + block + content[end:]
}

func upgradePeerBullet(content string) string {
	start := strings.Index(content, SetupStart)
	end := strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	at := strings.Index(block, "\n"+previousPeerBullet)
	if strings.Contains(block, compactPeerBullet) || strings.Contains(block, peerApprovalLines) || at < 0 {
		return content
	}
	at++
	// The whole item must be the previous bullet: a continuation line the
	// project added (any leading whitespace, a space or a tab —
	// continuedItem, SOH-586) makes it an edited bullet.
	after := at + len(previousPeerBullet)
	if continuedItem(block[after:]) {
		return content
	}
	block = block[:at] + compactPeerBullet + block[after:]
	return content[:start] + block + content[end:]
}

// installDesignBullet installs the current generation's design line (DJA-695
// fatia 2) in a migrated legacy block, the way upgradePeerBullet installs
// the peer bullet: the legacy generation predates the line, so the exact
// unedited generated block gains it in place, right before the generated
// "Briefs are contracts" item it precedes. A block that already carries the
// line inside its markers, or one whose anchor line the project edited, is
// left as it is, and the next setup replaces the whole block as usual. The
// "already carries the line" check stays inside the marker-delimited block
// (SOH-586): a copy of the bullet elsewhere in the file never suppresses the
// installation, the way installTmpWorktreeRule's check does.
func installDesignBullet(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	if strings.Contains(block, designBullet) {
		return content
	}
	at := strings.Index(block, designBulletAnchor)
	if at < 0 {
		return content
	}
	block = block[:at] + designBullet + block[at:]
	return content[:start] + block + content[end:]
}

// installSliceSizeBullet installs the current generation's Small slices
// item (SOH-585 stage b2) in a migrated legacy block, the way
// installDesignBullet installs the design bullet: the legacy generation
// predates the item, so the exact unedited generated block gains it in
// place, right before the generated "Workers never commit" item it
// precedes. A block that already carries the item inside its markers, or
// whose anchor line the project edited, is left as it is, and the next
// setup replaces the whole block as usual.
func installSliceSizeBullet(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	if strings.Contains(block, sliceSizeBullet) {
		return content
	}
	at := strings.Index(block, sliceSizeBulletAnchor)
	if at < 0 {
		return content
	}
	block = block[:at] + sliceSizeBullet + block[at:]
	return content[:start] + block + content[end:]
}

// continuedItem reports whether rest, the text right after a matched
// previous bullet, opens with a continuation line of that item: any leading
// whitespace (a space or a tab) on the next line indents text the project
// appended to the item, so the item is an edited one.
func continuedItem(rest string) bool {
	return rest != "" && (rest[0] == ' ' || rest[0] == '\t')
}

// upgradeNativeBullet replaces the exact bullet of a recognized previous
// generation with the current one, in place, in a migrated legacy block. The
// whole item must be the previous text: a bullet the project edited (a
// changed or extra line, a continuation indented with spaces or a tab) does
// not match and stays as written.
func upgradeNativeBullet(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	for _, previous := range previousNativeBullets {
		at := strings.Index(block, "\n"+previous)
		if at < 0 {
			continue
		}
		at++
		after := at + len(previous)
		if continuedItem(block[after:]) {
			return content
		}
		block = block[:at] + nativeBullet + block[after:]
		return content[:start] + block + content[end:]
	}
	return content
}

// installNativeBullet adds the native Core bullet before the Quota item of a
// migrated legacy block that predates it; a block that already holds it
// inside its markers, or an item of that name the project edited, or has no
// exact Quota line, is left as it is. The "already holds it" checks stay
// inside the marker-delimited block (SOH-586): a copy of the bullet
// elsewhere in the file never suppresses the installation.
func installNativeBullet(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	if strings.Contains(block, nativeBullet) {
		return content
	}
	if strings.Contains(block, "\n- **Native Core**") {
		return content
	}
	at := strings.Index(block, "\n"+nativeBulletAnchor)
	if at < 0 {
		return content
	}
	at++
	block = block[:at] + nativeBullet + block[at:]
	return content[:start] + block + content[end:]
}

// installTmpWorktreeRule appends the owner's temporaries and worktrees
// sentence (tmpWorktreeRule) to the exact generated scratch-state item of a
// migrated legacy block that predates it: the installation only fires when
// the legacy item is whole and identical to the generated text, compared up
// to the next item, the end of the block or the item's own final newline, so
// an item the project edited (any continuation or change) is left as it is.
// The "already carries the sentence" check stays inside the marker-delimited
// block: a copy of the sentence elsewhere in the file never suppresses the
// installation, and the next setup replaces the whole block as usual.
func installTmpWorktreeRule(content string) string {
	start, end := strings.Index(content, SetupStart), strings.Index(content, SetupEnd)
	if start < 0 || end < start {
		return content
	}
	block := content[start:end]
	if strings.Contains(block, tmpWorktreeRule) {
		return content
	}
	at := strings.Index(block, scratchRuleItem)
	if at < 0 {
		return content
	}
	// The item ends at the generated tail: what follows is the next item or
	// the end of the block. When the item is the last one, the rest up to
	// the end marker is only its final newline, and that isolated newline
	// ends the item too (SOH-586). A continuation line, a blank line or any
	// appended text makes the item an edited one, left as it is.
	rest := block[at+len(scratchRuleItem):]
	if rest != "" && rest != "\n" && !strings.HasPrefix(rest, "\n- ") {
		return content
	}
	at += len(scratchRuleItem)
	block = block[:at] + tmpWorktreeRule + block[at:]
	return content[:start] + block + content[end:]
}

// SettingsHooksResult merges the generated project hooks — the
// UserPromptSubmit reminder, the SessionStart doctor and the Stop guard — and
// returns jq-compatible indented JSON, or nil on invalid input. The feedback
// hook is removed from PostToolUse instead: it belongs only in the user's
// Claude settings, never in a project.
func SettingsHooksResult(content *string) *string {
	return settingsHooksResult(content, false)
}

// SettingsHooksGuardedResult merges guarded hooks.
func SettingsHooksGuardedResult(content *string) *string { return settingsHooksResult(content, true) }

// SettingsHookStopResult merges only the Stop guard into a Claude settings
// document. It is used when a local split already owns the other events and
// plain setup must not add those events to the local file.
func SettingsHookStopResult(content *string) *string {
	return settingsHookStopResult(content, false)
}

// SettingsHookStopGuardedResult merges only the guarded Stop guard.
func SettingsHookStopGuardedResult(content *string) *string {
	return settingsHookStopResult(content, true)
}

// CodexHooksResult merges the generated pair (UserPromptSubmit reminder,
// SessionStart doctor) and returns jq-compatible indented JSON, or nil on
// invalid input. It preserves foreign JSON values, numeric lexemes and
// object key order, keeps every foreign row and member in place, and replaces
// the exact previous-generation inbound line with the reminder: a file that
// already carries the pair comes back byte for byte, so a rerun writes
// nothing.
func CodexHooksResult(content *string) *string        { return codexHooksResult(content, false) }
func CodexHooksGuardedResult(content *string) *string { return codexHooksResult(content, true) }
func codexHooksResult(content *string, guard bool) *string {
	document := codexObject{}
	if content != nil {
		var ok bool
		document, ok = codexObjectParse([]byte(*content))
		if !ok {
			return nil
		}
	}
	hooksRaw, hooksExists := document.get("hooks")
	hooks := codexObject{}
	if hooksExists && string(hooksRaw) != "null" {
		var ok bool
		hooks, ok = codexObjectParse(hooksRaw)
		if !ok {
			return nil
		}
	}
	upRows, upValid := codexEventRows(hooks, "UserPromptSubmit")
	if !upValid || !codexRowsValid(upRows) {
		return nil
	}
	ssRows, ssValid := codexEventRows(hooks, "SessionStart")
	if !ssValid || !codexRowsValid(ssRows) {
		return nil
	}
	reminder, doctor := SetupHookCodexReminder(), SetupHookCodexDoctor()
	if guard {
		reminder, doctor = GuardedHookCodexReminder(), GuardedHookCodexDoctor()
	}
	mergedUp, err := codexMergeRows(upRows, reminder, []string{SetupHookCodexReminder(), GuardedHookCodexReminder(), SetupHookCodexInbound()}, guard)
	if err != nil {
		return nil
	}
	mergedSs, err := codexMergeRows(ssRows, doctor, []string{SetupHookCodexDoctor(), GuardedHookCodexDoctor()}, guard)
	if err != nil {
		return nil
	}
	hooks.set("UserPromptSubmit", mustMarshal(mergedUp))
	hooks.set("SessionStart", mustMarshal(mergedSs))
	document.set("hooks", hooks.encode())
	var result bytes.Buffer
	if json.Indent(&result, document.encode(), "", "  ") != nil {
		return nil
	}
	result.WriteByte('\n')
	text := result.String()
	return &text
}

// codexEventRows is the rows of one hook event: empty when the event is
// absent or its value is null or false, or not an array (ok false).
func codexEventRows(hooks codexObject, event string) ([]json.RawMessage, bool) {
	rowsRaw, exists := hooks.get(event)
	if !exists || string(rowsRaw) == "null" || string(rowsRaw) == "false" {
		return nil, true
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(rowsRaw, &rows); err != nil {
		return nil, false
	}
	return rows, true
}

// codexRowsValid is the per-row validation the consumers apply before
// recognizing a row: every row is an object whose hooks list, when present
// and not null or false, is an array of entries whose command, when present
// and not null or false, is a string.
func codexRowsValid(rows []json.RawMessage) bool {
	for _, row := range rows {
		if string(row) == "null" {
			continue
		}
		object, ok := codexObjectParse(row)
		if !ok {
			return false
		}
		list, exists := object.get("hooks")
		if exists && string(list) != "null" && string(list) != "false" {
			var entries []json.RawMessage
			if json.Unmarshal(list, &entries) != nil {
				return false
			}
			for _, entry := range entries {
				hook, ok := codexObjectParse(entry)
				if !ok {
					continue
				}
				commandRaw, exists := hook.get("command")
				if !exists || string(commandRaw) == "null" || string(commandRaw) == "false" {
					continue
				}
				var command string
				if json.Unmarshal(commandRaw, &command) != nil {
					return false
				}
			}
		}
	}
	return true
}

// codexMergeRows returns the event's rows with the soho line on newCommand.
// The first exact synchronous recognized entry is migrated in place: only its
// command changes, so its other members, its row and its place among other
// hooks stay. A further recognized entry goes (its row too when no entry
// remains), every other row and member is preserved in order, and the line is
// appended last only when no entry was recognized, so a rerun over the merged
// text changes no byte. An async soho entry never counts as the line and stays
// in place.
func codexMergeRows(rows []json.RawMessage, newCommand string, recognizedOld []string, guard bool) ([]json.RawMessage, error) {
	writeWindows := guard
	// An ordinary setup keeps an existing guarded line: when any synchronous
	// entry of the event already holds the guarded form, that form is the
	// line, wherever it sits among the recognized entries (SOH-337).
	guardedCommand := newCommand
	if !guard {
		guardedCommand = guardHook(newCommand)
	}
	preferGuard := codexRowsHold(rows, guardedCommand)
	if preferGuard {
		newCommand, guard = guardedCommand, true
	}
	recognized := append([]string{newCommand}, recognizedOld...)
	kept, placed := make([]json.RawMessage, 0, len(rows)+1), false
	for _, row := range rows {
		if string(row) == "null" {
			kept = append(kept, row)
			continue
		}
		object, ok := codexObjectParse(row)
		if !ok {
			kept = append(kept, row)
			continue
		}
		listRaw, hasList := object.get("hooks")
		if !hasList || string(listRaw) == "null" || string(listRaw) == "false" {
			kept = append(kept, row)
			continue
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(listRaw, &entries); err != nil {
			kept = append(kept, row)
			continue
		}
		changed, filtered := false, make([]json.RawMessage, 0, len(entries))
		for _, entry := range entries {
			if !codexSohoEntry(entry, recognized) {
				filtered = append(filtered, entry)
				continue
			}
			if placed || (preferGuard && !codexSohoEntry(entry, []string{newCommand})) {
				changed = true
				continue
			}
			placed = true
			target := newCommand
			if !guard && codexSohoEntry(entry, []string{GuardedHookCodexReminder(), GuardedHookCodexDoctor()}) {
				var obj map[string]json.RawMessage
				_ = json.Unmarshal(entry, &obj)
				_ = json.Unmarshal(obj["command"], &target)
			}
			migrated, entryChanged := codexEntryWithCommand(entry, target, writeWindows)
			changed = changed || entryChanged
			filtered = append(filtered, migrated)
		}
		if !changed {
			kept = append(kept, row)
			continue
		}
		if len(filtered) == 0 {
			continue
		}
		newList, err := json.Marshal(filtered)
		if err != nil {
			return nil, err
		}
		object.set("hooks", newList)
		kept = append(kept, object.encode())
	}
	if !placed {
		entry := json.RawMessage(`{"type":"command","command":` + string(mustMarshal(newCommand)) + `}`)
		entry, _ = codexEntryWithCommand(entry, newCommand, writeWindows)
		kept = append(kept, json.RawMessage(`{"hooks":[`+string(entry)+`]}`))
	}
	return kept, nil
}

// codexRowsHold reports whether any synchronous entry of the rows runs
// exactly command.
func codexRowsHold(rows []json.RawMessage, command string) bool {
	for _, row := range rows {
		object, ok := codexObjectParse(row)
		if !ok {
			continue
		}
		listRaw, hasList := object.get("hooks")
		if !hasList {
			continue
		}
		var entries []json.RawMessage
		if json.Unmarshal(listRaw, &entries) != nil {
			continue
		}
		for _, entry := range entries {
			object, ok := codexObjectParse(entry)
			var actual string
			raw, _ := object.get("command")
			if ok && json.Unmarshal(raw, &actual) == nil && actual == command && codexSohoEntry(entry, []string{command}) {
				return true
			}
		}
	}
	return false
}

// codexEntryWithCommand rewrites a recognized entry's command member, keeping
// every other member, and reports whether the entry changed. An entry already
// on the command comes back as the same bytes.
func codexEntryWithCommand(raw json.RawMessage, command string, guard bool) (json.RawMessage, bool) {
	object, ok := codexObjectParse(raw)
	if !ok {
		return raw, false
	}
	changed := false
	var current string
	if value, has := object.get("command"); !has || json.Unmarshal(value, &current) != nil || current != command {
		object.set("command", mustMarshal(command))
		changed = true
	}
	if guard {
		plain := SetupHookCodexReminder()
		if command == GuardedHookCodexDoctor() {
			plain = SetupHookCodexDoctor()
		}
		var windows string
		value, has := object.get("commandWindows")
		if !has || json.Unmarshal(value, &windows) != nil || windows != plain {
			object.set("commandWindows", mustMarshal(plain))
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	return object.encode(), true
}

// codexSohoEntry is the exact synchronous command recognition shared by the
// merge and the protection check: type command, one of the recognized
// commands, and no async member that is not false. An async line never
// counts as the soho line.
func codexSohoEntry(raw json.RawMessage, recognized []string) bool {
	object, ok := codexObjectParse(raw)
	if !ok {
		return false
	}
	typeRaw, _ := object.get("type")
	commandRaw, _ := object.get("command")
	var kind, command string
	if json.Unmarshal(typeRaw, &kind) != nil || json.Unmarshal(commandRaw, &command) != nil {
		return false
	}
	asyncRaw, hasAsync := object.get("async")
	var async any
	if hasAsync && json.Unmarshal(asyncRaw, &async) != nil {
		return false
	}
	if kind != "command" || (hasAsync && !isFalse(async)) {
		return false
	}
	for _, want := range recognized {
		if HookCommandMatches(command, want) {
			return true
		}
	}
	return false
}

func mustMarshal(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // json.Marshal of []json.RawMessage and strings never fails
	}
	return raw
}

// CodexHooksProtected is shared with doctor: only a synchronous exact command
// can block. The previous-generation inbound line keeps counting, because the
// guarantee it provides (the prompt check) is still true.
func CodexHooksProtected(content string) bool {
	rows, ok := codexProtectedRows(content)
	return ok && codexRowsHave(rows, []string{SetupHookCodexReminder(), GuardedHookCodexReminder(), SetupHookCodexInbound()})
}

// CodexHooksCurrent reports the merged generation: the exact synchronous
// reminder in UserPromptSubmit and the exact synchronous doctor in
// SessionStart. An invalid or absent file is not current.
func CodexHooksCurrent(content string) bool {
	document, ok := codexObjectParse([]byte(content))
	if !ok {
		return false
	}
	hooks := codexHooksObject(document)
	if hooks == nil {
		return false
	}
	upRows, ok := codexEventRows(*hooks, "UserPromptSubmit")
	if !ok || !codexRowsValid(upRows) {
		return false
	}
	ssRows, ok := codexEventRows(*hooks, "SessionStart")
	if !ok || !codexRowsValid(ssRows) {
		return false
	}
	return codexRowsHave(upRows, []string{SetupHookCodexReminder(), GuardedHookCodexReminder()}) && codexRowsHave(ssRows, []string{SetupHookCodexDoctor(), GuardedHookCodexDoctor()})
}

// CodexHooksGap names the merged pair's lines the content lacks, the way the
// doctor reports them; empty when the pair is complete.
func CodexHooksGap(content string) []string {
	var missing []string
	upRows, upOK := codexProtectedRows(content)
	if !upOK || !codexRowsHave(upRows, []string{SetupHookCodexReminder(), GuardedHookCodexReminder()}) {
		missing = append(missing, "'"+SetupHookCodexReminder()+"' in UserPromptSubmit")
	}
	ssRows, ssOK := codexSessionStartRows(content)
	if !ssOK || !codexRowsHave(ssRows, []string{SetupHookCodexDoctor(), GuardedHookCodexDoctor()}) {
		missing = append(missing, "'"+SetupHookCodexDoctor()+"' in SessionStart")
	}
	return missing
}

func codexHooksObject(document codexObject) *codexObject {
	hooksRaw, exists := document.get("hooks")
	if !exists || string(hooksRaw) == "null" {
		return nil
	}
	hooks, ok := codexObjectParse(hooksRaw)
	if !ok {
		return nil
	}
	return &hooks
}

// codexProtectedRows is the validated UserPromptSubmit rows of the content,
// or not ok when the content is not a readable document with a readable
// hooks object.
func codexProtectedRows(content string) ([]json.RawMessage, bool) {
	document, ok := codexObjectParse([]byte(content))
	if !ok {
		return nil, false
	}
	hooks := codexHooksObject(document)
	if hooks == nil {
		return nil, false
	}
	rows, ok := codexEventRows(*hooks, "UserPromptSubmit")
	if !ok || !codexRowsValid(rows) {
		return nil, false
	}
	return rows, true
}

func codexSessionStartRows(content string) ([]json.RawMessage, bool) {
	document, ok := codexObjectParse([]byte(content))
	if !ok {
		return nil, false
	}
	hooks := codexHooksObject(document)
	if hooks == nil {
		return nil, false
	}
	rows, ok := codexEventRows(*hooks, "SessionStart")
	if !ok || !codexRowsValid(rows) {
		return nil, false
	}
	return rows, true
}

func codexRowsHave(rows []json.RawMessage, recognized []string) bool {
	for _, row := range rows {
		object, ok := codexObjectParse(row)
		if !ok {
			continue
		}
		list, _ := object.get("hooks")
		var entries []json.RawMessage
		if json.Unmarshal(list, &entries) != nil {
			continue
		}
		for _, entry := range entries {
			if codexSohoEntry(entry, recognized) {
				return true
			}
		}
	}
	return false
}

// Raw member values keep nested objects and number literals out of float64/maps.
type codexMember struct {
	key    string
	rawKey json.RawMessage
	value  json.RawMessage
}

type codexObject []codexMember

func codexObjectParse(raw []byte) (codexObject, bool) {
	if !json.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	var object codexObject
	for decoder.More() {
		keyStart := decoder.InputOffset()
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		key, ok := token.(string)
		if !ok {
			return nil, false
		}
		rawKey := bytes.TrimLeft(raw[keyStart:decoder.InputOffset()], ", \t\r\n")
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		object = append(object, codexMember{key: key, rawKey: rawKey, value: value})
	}
	return object, true
}

func (object codexObject) get(key string) (json.RawMessage, bool) {
	// Match JSON's existing last-member-wins interpretation, preserving all members on write.
	for i := len(object) - 1; i >= 0; i-- {
		if object[i].key == key {
			return object[i].value, true
		}
	}
	return nil, false
}

func (object *codexObject) set(key string, value json.RawMessage) {
	for i := len(*object) - 1; i >= 0; i-- {
		if (*object)[i].key == key {
			(*object)[i].value = value
			return
		}
	}
	*object = append(*object, codexMember{key: key, value: value})
}

func (object codexObject) encode() []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, member := range object {
		if i > 0 {
			out.WriteByte(',')
		}
		key := member.rawKey
		if key == nil {
			key, _ = json.Marshal(member.key)
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(member.value)
	}
	out.WriteByte('}')
	return out.Bytes()
}

func settingsHooksResult(content *string, guard bool) *string {
	var document *jsonjs.Object
	if content == nil || strings.TrimFunc(*content, isJSWhitespace) == "" {
		document = jsonjs.O()
	} else {
		parsed, err := jsonjs.Parse([]byte(*content))
		if err != nil {
			return nil
		}
		var ok bool
		document, ok = parsed.(*jsonjs.Object)
		if !ok {
			return nil
		}
	}
	hooksValue, hooksExists := document.Get("hooks")
	if !hooksExists || hooksValue == nil {
		document.Set("hooks", jsonjs.O())
		hooksValue, _ = document.Get("hooks")
	}
	hooksObject, ok := hooksValue.(*jsonjs.Object)
	if !ok {
		return nil
	}
	reminder, doctor, stop := SetupHookReminder(), SetupHookDoctor(), SetupHookStop()
	if guard {
		reminder, doctor, stop = GuardedHookReminder(), GuardedHookDoctor(), GuardedHookStop()
	}
	if !putHook(hooksObject, "UserPromptSubmit", reminder, []string{SetupHookReminder(), GuardedHookReminder(), PreviousHookReminder(), LegacyHookReminder()}, guard) ||
		!putHook(hooksObject, "SessionStart", doctor, []string{SetupHookDoctor(), GuardedHookDoctor(), PreviousHookDoctor(), LegacyHookDoctor()}, guard) ||
		!putHook(hooksObject, "Stop", stop, []string{SetupHookStop(), GuardedHookStop()}, guard) {
		return nil
	}
	if _, ok := removeFeedbackHook(hooksObject); !ok {
		return nil
	}
	result := jsonjs.StringifyIndent(document, 2) + "\n"
	return &result
}

// settingsHookStopResult merges only the Stop event, leaving every other
// event and foreign row untouched.
func settingsHookStopResult(content *string, guard bool) *string {
	var document *jsonjs.Object
	if content == nil || strings.TrimFunc(*content, isJSWhitespace) == "" {
		document = jsonjs.O()
	} else {
		parsed, err := jsonjs.Parse([]byte(*content))
		if err != nil {
			return nil
		}
		var ok bool
		document, ok = parsed.(*jsonjs.Object)
		if !ok {
			return nil
		}
	}
	hooksValue, hooksExists := document.Get("hooks")
	if !hooksExists || hooksValue == nil {
		document.Set("hooks", jsonjs.O())
		hooksValue, _ = document.Get("hooks")
	}
	hooksObject, ok := hooksValue.(*jsonjs.Object)
	if !ok {
		return nil
	}
	command := SetupHookStop()
	if guard {
		command = GuardedHookStop()
	}
	if !putHook(hooksObject, "Stop", command, []string{SetupHookStop(), GuardedHookStop()}, guard) {
		return nil
	}
	result := jsonjs.StringifyIndent(document, 2) + "\n"
	return &result
}

// feedbackHookCommands are the project-generated feedback forms that setup
// removes. The command itself remains available to user settings and to the
// native hook implementation.
func feedbackHookCommands() []string {
	return []string{SetupHookFeedback(), GuardedHookFeedback()}
}

// removeFeedbackHook removes only feedback entries recognized by setuptext.
// It returns changed and ok. A changed empty PostToolUse array is removed
// with its event; foreign rows, rows and their metadata stay in place.
func removeFeedbackHook(hooks *jsonjs.Object) (changed bool, ok bool) {
	value, exists := hooks.Get("PostToolUse")
	if !exists || value == nil || isFalse(value) {
		return false, true
	}
	entries, ok := value.([]any)
	if !ok {
		return false, false
	}
	known := feedbackHookCommands()
	kept := make([]any, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			kept = append(kept, entry)
			continue
		}
		row, ok := entry.(*jsonjs.Object)
		if !ok {
			return false, false
		}
		hooksValue, hasHooks := row.Get("hooks")
		if !hasHooks || hooksValue == nil || isFalse(hooksValue) {
			kept = append(kept, entry)
			continue
		}
		list, ok := hooksValue.([]any)
		if !ok {
			return false, false
		}
		filtered := make([]any, 0, len(list))
		rowChanged := false
		for _, item := range list {
			hook, ok := item.(*jsonjs.Object)
			if !ok {
				filtered = append(filtered, item)
				continue
			}
			commandValue, _ := hook.Get("command")
			if commandValue == nil || isFalse(commandValue) || isUndefined(commandValue) {
				commandValue = ""
			}
			command, ok := commandValue.(string)
			if !ok {
				return false, false
			}
			owned := false
			for _, knownCommand := range known {
				if HookCommandMatches(command, knownCommand) {
					owned = true
					break
				}
			}
			if owned {
				rowChanged = true
				changed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !rowChanged {
			kept = append(kept, entry)
			continue
		}
		if len(filtered) == 0 {
			continue
		}
		clone := jsonjs.O()
		for _, key := range row.Keys() {
			value, _ := row.Get(key)
			if key == "hooks" {
				value = filtered
			}
			clone.Set(key, value)
		}
		kept = append(kept, clone)
	}
	if !changed {
		return false, true
	}
	if len(kept) == 0 {
		hooks.Delete("PostToolUse")
	} else {
		hooks.Set("PostToolUse", kept)
	}
	return true, true
}

// RemoveFeedbackHook returns a copy with only soho's project feedback entries
// removed. It preserves the original bytes when there is nothing to remove.
func RemoveFeedbackHook(content *string) *string {
	if content == nil || strings.TrimFunc(*content, isJSWhitespace) == "" {
		return content
	}
	parsed, err := jsonjs.Parse([]byte(*content))
	if err != nil {
		return nil
	}
	document, ok := parsed.(*jsonjs.Object)
	if !ok {
		return nil
	}
	hooksValue, exists := document.Get("hooks")
	if !exists || hooksValue == nil || isFalse(hooksValue) {
		return content
	}
	hooks, ok := hooksValue.(*jsonjs.Object)
	if !ok {
		return nil
	}
	changed, ok := removeFeedbackHook(hooks)
	if !ok {
		return nil
	}
	if !changed {
		return content
	}
	if len(hooks.Keys()) == 0 {
		document.Delete("hooks")
	}
	result := jsonjs.StringifyIndent(document, 2) + "\n"
	return &result
}

// FeedbackHookPresent reports whether a settings document contains a
// recognized feedback hook. It is used by doctor for user and project files.
func FeedbackHookPresent(content *string) bool {
	if content == nil || strings.TrimFunc(*content, isJSWhitespace) == "" {
		return false
	}
	parsed, err := jsonjs.Parse([]byte(*content))
	if err != nil {
		return false
	}
	document, ok := parsed.(*jsonjs.Object)
	if !ok {
		return false
	}
	hooksValue, _ := document.Get("hooks")
	hooks, ok := hooksValue.(*jsonjs.Object)
	if !ok {
		return false
	}
	value, exists := hooks.Get("PostToolUse")
	if !exists {
		return false
	}
	rows, ok := value.([]any)
	if !ok {
		return false
	}
	known := feedbackHookCommands()
	for _, row := range rows {
		object, ok := row.(*jsonjs.Object)
		if !ok {
			continue
		}
		listValue, _ := object.Get("hooks")
		list, ok := listValue.([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			hook, ok := item.(*jsonjs.Object)
			if !ok {
				continue
			}
			commandValue, _ := hook.Get("command")
			command, ok := commandValue.(string)
			if !ok {
				continue
			}
			for _, knownCommand := range known {
				if HookCommandMatches(command, knownCommand) {
					return true
				}
			}
		}
	}
	return false
}

// putHook keeps every foreign hook entry (exact-command recognition only,
// order and the row's other members, like matcher, preserved) and removes,
// from each row, only the entries that carry the generated command or one
// of the exact recognized previous/legacy migration commands, so a rerun is
// idempotent instead of stacking. A row leaves only when its last command
// was soho's; the new soho entry goes to the end. Every generated event
// goes through this one function: the placement and guarded-survival checks
// recognize the generated reminder and doctor commands
// (setupHookGeneratedCommands). Feedback is handled separately for removal.
func putHook(hooks *jsonjs.Object, event, command string, recognized []string, guard bool) bool {
	known := append([]string{command}, recognized...)
	value, exists := hooks.Get(event)
	if !exists || value == nil || isFalse(value) {
		value = []any{}
	}
	entries, ok := value.([]any)
	if !ok {
		return false
	}
	// Keep the existing placement and metadata of a native or guarded hook.
	preserve := false
	guardedPresent := false
	guardedCommand := GuardedHookReminder()
	switch event {
	case "SessionStart":
		guardedCommand = GuardedHookDoctor()
	case "Stop":
		guardedCommand = GuardedHookStop()
	}
	generated := setupHookGeneratedCommands()
	guardedForms := setupHookGuardedCommands()
	plainForms := setupHookPlainCommands()
	for _, entry := range entries {
		row, ok := entry.(*jsonjs.Object)
		if !ok {
			continue
		}
		v, _ := row.Get("hooks")
		list, _ := v.([]any)
		for _, item := range list {
			h, ok := item.(*jsonjs.Object)
			if !ok {
				continue
			}
			c, _ := h.Get("command")
			if c == guardedCommand {
				guardedPresent = true
			}
			if containsHookCommand(generated, c) {
				preserve = true
			}
		}
	}
	kept := make([]any, 0, len(entries)+1)
	placed := false
	for _, entry := range entries {
		if entry == nil {
			kept = append(kept, entry)
			continue
		}
		object, ok := entry.(*jsonjs.Object)
		if !ok {
			return false
		}
		hooksValue, hasHooks := object.Get("hooks")
		if !hasHooks || hooksValue == nil || isFalse(hooksValue) {
			kept = append(kept, entry)
			continue
		}
		list, ok := hooksValue.([]any)
		if !ok {
			return false
		}
		filtered := make([]any, 0, len(list))
		changed := false
		for _, item := range list {
			h, ok := item.(*jsonjs.Object)
			if !ok {
				filtered = append(filtered, item)
				continue
			}
			c, _ := h.Get("command")
			if c == nil || isFalse(c) || isUndefined(c) {
				c = ""
			}
			text, ok := c.(string)
			if !ok {
				return false
			}
			owned := false
			for _, k := range known {
				if HookCommandMatches(text, k) {
					owned = true
					break
				}
			}
			if !owned {
				filtered = append(filtered, item)
				continue
			}
			changed = true
			if !placed && (!guardedPresent || containsHookCommand(guardedForms, text)) && ((preserve && containsHookCommand(generated, text)) || (!containsHookCommand(plainForms, text) && matchesAnyHookCommand(text, plainForms))) {
				if guard || !containsHookCommand(guardedForms, text) {
					h.Set("command", command)
				}
				filtered = append(filtered, item)
				placed = true
			}
		}
		if !changed {
			kept = append(kept, entry)
		} else if len(filtered) > 0 {
			object.Set("hooks", filtered)
			kept = append(kept, entry)
		}
	}
	if !placed {
		kept = append(kept, jsonjs.O("hooks", []any{jsonjs.O("type", "command", "command", command)}))
	}
	hooks.Set(event, kept)
	return true
}

// The generated commands of the events the settings merge writes, in both
// forms. Feedback is deliberately absent: setup removes its old project
// entries instead of writing them.
func setupHookGeneratedCommands() []string {
	return []string{SetupHookReminder(), GuardedHookReminder(), SetupHookDoctor(), GuardedHookDoctor(), SetupHookStop(), GuardedHookStop()}
}

func setupHookGuardedCommands() []string {
	return []string{GuardedHookReminder(), GuardedHookDoctor(), GuardedHookStop()}
}

func setupHookPlainCommands() []string {
	return []string{SetupHookReminder(), SetupHookDoctor(), SetupHookStop()}
}

// containsHookCommand reports whether value is one of the given commands
// (exact text; a non-text value is never one of them).
func containsHookCommand(commands []string, value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	for _, command := range commands {
		if text == command {
			return true
		}
	}
	return false
}

// matchesAnyHookCommand reports whether the command matches any of the
// given plain commands under the merge's guarded-form recognition
// (HookCommandMatches).
func matchesAnyHookCommand(command string, plains []string) bool {
	for _, plain := range plains {
		if HookCommandMatches(command, plain) {
			return true
		}
	}
	return false
}

// stripSohoEntries returns the row's hooks list with the soho-recognized
// entries removed, keeping every other entry and their order. changed is
// true when a soho entry left; ok is false when a hook entry carries a
// command that is not text, which the merge refuses.
func stripSohoEntries(hooksList any, known []string) ([]any, bool, bool) {
	list, ok := hooksList.([]any)
	if !ok {
		return nil, false, false
	}
	filtered := make([]any, 0, len(list))
	changed := false
	for _, hook := range list {
		hookObject, ok := hook.(*jsonjs.Object)
		if !ok {
			filtered = append(filtered, hook)
			continue
		}
		commandValue, _ := hookObject.Get("command")
		if commandValue == nil || isFalse(commandValue) || isUndefined(commandValue) {
			commandValue = ""
		}
		commandText, ok := commandValue.(string)
		if !ok {
			return nil, false, false
		}
		matched := false
		for _, k := range known {
			if commandText == k {
				matched = true
				break
			}
		}
		if matched {
			changed = true
			continue
		}
		filtered = append(filtered, hook)
	}
	return filtered, changed, true
}

func isFalse(value any) bool {
	boolean, ok := value.(bool)
	return ok && !boolean
}

func isUndefined(value any) bool {
	return jsonjs.IsUndefined(value)
}

func isJSWhitespace(r rune) bool {
	return r >= 0x9 && r <= 0xd || r == 0x20 || r == 0xa0 || r == 0x1680 ||
		r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
}
