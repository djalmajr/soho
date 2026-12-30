package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/briefscope"
	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/wait"
)

const standingRules = "- Only you write this report, once all of the brief is done, including any part you handed to subagents or background tasks; a subagent never writes it. Before you write it, wait until every subagent and background task you started has finished, and change no file after it. Report every item as it stands in the files, not as a subagent summarized it.\n" +
	"- Report only the current brief and its explicit amendments; do not import unrelated work from earlier briefs retained in a reused session. Mention prior work only when it directly affects this brief, stating the relationship.\n" +
	"- Command output you put in the report is pasted from the run, never retyped or reconstructed.\n" +
	"- Nobody watches this terminal: do not ask interactive questions or wait for a confirmation. When the brief does not decide something, follow its \"When the brief does not decide\" section, or mark the item partial and list the gap and the options under open questions.\n" +
	"- Never invent names, endpoints, flags, credentials, URLs or requirements. Never invent data, measurements, records or results: a missing input is `BLOCKED` with the name of what is missing, and the output file is not created; synthetic data only in a test fixture, or when the brief asks for it; outside a fixture the file and the report say that it is synthetic.\n" +
	"- Never print, log or write the environment as a whole (`env`, `printenv`, `set`, `export -p`, `declare -x`, `Get-ChildItem Env:`, a dump of `os.environ` or `process.env`): it holds credentials. To diagnose, name only the variables you need and leave out any secret value.\n" +
	"- Never search (grep, rg, find, ls -R, fd) outside the worktree, the directories the brief names and your own throwaway copy: not the home directory, not `/`, not all of `$TMPDIR`, not another repository. If something you need is not there, say so in the report instead of looking for it.\n" +
	"- Write files only inside the worktree, the report directory, the temporaries the brief names and the copy and cache locations this prompt allows (your mutation copy, the toolchain's default build cache); resolve a symlink's destination before writing through it and treat a destination outside those areas as outside; never create a wrapper, shim or link for an interpreter or binary to get past a gate; a gate blocked by the environment is reported as `[env]` with the command and its output.\n" +
	"- A path built from a shell variable and passed to `rm`, `rsync`, `cp`, `mv`, `tar`, `chmod -R`, `chown -R` or `find … -delete` is written `${VAR:?}`, and the variable is set on its own line before the command that uses it: an empty variable then stops the command instead of acting on `/` or the current directory. In PowerShell, stop first with `if (-not $VAR) { throw }`.\n" +
	"- Stop only processes you started, one recorded PID at a time (`soho procs stop <pid>` for the ones you registered with `soho procs add`). Never build a PID list from `ps`, `pgrep`, `lsof` or `awk` output, and never run `kill $(…)`, `xargs kill`, `pkill`, `killall`, `kill -1`, `kill 0` or `kill -- -1`.\n" +
	"- Do not commit, push, tag, or open pull requests.\n" +
	"- When finished, reply in the terminal with exactly the report path and nothing else.\n"

// jobOrchestratorRole is the canonical role string the CLI dispatcher
// resolved for the job orchestrator. It is the only selector of the job-local
// Git rule: never the agent name, a role file's display name, or text of the
// brief.
const jobOrchestratorRole = "job-orchestrator"

const workerGitRule = "- Do not commit, push, tag, or open pull requests.\n"

const jobOrchestratorGitRule = "- As job-orchestrator, commit integrated changes only inside this job's own worktree when the job brief requires them. Do not push, tag, merge, or open pull requests; the job supervisor owns publication.\n"

// standingRulesFor returns the standing rules for the resolved role. Only the
// canonical job-orchestrator role, outside an active collaboration (cooperative
// is that collaboration's prompt, empty when none), replaces the blanket Git
// line; empty, unknown and every other role keep it unchanged.
func standingRulesFor(role, cooperative string) string {
	if role != jobOrchestratorRole || cooperative != "" {
		return standingRules
	}
	return strings.Replace(standingRules, workerGitRule, jobOrchestratorGitRule, 1)
}

const sharedTreeNote = "- Another worker edits this same tree now: run the global checks the brief asks for, but report failures in files you do not own as outside your slice (name the files), not as [partial] items of yours.\n"

// SOH-835 stage 1: the test-strength rules of the composed prompt. The owner
// enforces test strength through the CLI itself, not through whoever writes
// the brief, so the four lines ride every brief of the roles that write or run
// the slice's tests, and the `test_strength` config key (read like
// worker_context) removes them: the default `on` keeps them and any other
// value counts as `on`.
const (
	testStrengthProduction = "- Every new test goes through the production path; it does not copy a guard, constant or formula from the code under test, and its oracle never derives from that code.\n"
	testStrengthObligation = "- The oracle asserts the obligation in both directions: what must happen and what must not. For each new or changed behavior, a suppression mutation (\"it never happens\") is killed by a named test; the report lists each one under `## Obligation mutants` as `- <behavior>: <mutation> → killed by `<test>` (<log>)`.\n"
	testStrengthSweep      = "- Only when the brief has a `Review:` line outside fenced code: sweep the class of each finding `F<n>` in the neighboring code and list what was covered under `## Sweep`.\n"
	testStrengthE2E        = "- Only when the brief declares an `e2e` test layer (`Test layers:`) or `Type: ui`: scoped locators; wait for a visible state, never a fixed sleep; a deadline longer than the debounce.\n"
)

// testStrengthRoles are the resolved role strings the prompt gives the
// test-strength rules: the three roles that write or run the slice's tests.
// Like jobOrchestratorRole the match is on the resolved role string only —
// never the agent name, a role file's display name or text of the brief — so
// no other role's prompt changes byte for byte.
var testStrengthRoles = []string{"implementer", "critical-implementer", "tester"}

// isTestStrengthRole reports whether the resolved role is one of the three.
func isTestStrengthRole(role string) bool {
	for _, want := range testStrengthRoles {
		if role == want {
			return true
		}
	}
	return false
}

// testStrengthRulesFor returns the SOH-835 stage 1 test-strength lines of one
// composed prompt: the production-path and obligation rules for the three
// roles, the sweep rule only when the brief carries a `Review:` line outside
// fenced code (declaredReviewValue's own reading, so an indented or fenced
// copy never counts) and the browser rule only when the brief declares an
// `e2e` test layer or `Type: ui`. Every other role, and `test_strength=off`,
// gets the empty string and keeps the prompt byte for byte as it was.
func testStrengthRulesFor(role, briefRaw string, ctx *core.Config, env platform.Env) string {
	if !isTestStrengthRole(role) || core.CfgDefault(ctx, "test_strength", env) == "off" {
		return ""
	}
	var out strings.Builder
	out.WriteString(testStrengthProduction)
	out.WriteString(testStrengthObligation)
	if _, found := declaredReviewValue(briefRaw); found {
		out.WriteString(testStrengthSweep)
	}
	if testStrengthNeedsBrowser(briefRaw) {
		out.WriteString(testStrengthE2E)
	}
	return out.String()
}

// testStrengthNeedsBrowser reports whether the brief asks for browser-level
// work: one of its declared test layers is e2e — the names are the brief's
// own, compared without case — or its first `Type:` line outside fenced code
// is ui. Both read through the parsers the rest of dispatch uses
// (wait.DeclaredTestLayers, BriefType), so a line inside a fenced example
// never counts.
func testStrengthNeedsBrowser(briefRaw string) bool {
	for _, layer := range wait.DeclaredTestLayers(briefRaw) {
		if strings.EqualFold(strings.TrimSpace(layer), "e2e") {
			return true
		}
	}
	return BriefType(briefRaw) == "ui"
}

const mcpNoneNote = "- The orchestrator asked for you to run without MCP servers (mcp: none): project instructions to query MCP services (memory, trackers) do not apply to this task, and an MCP tool you cannot reach is not a gap to report.\n"

const copySetupHint = "- This project declares copy.setup: create mutation copies with soho mutation-copy --print-path --prepare.\n"

const heavyQueuePromptLine = "- This brief has a heavy command: run it through `soho queue run --label <worker name> [--priority release|e2e] -- …` as one job for each turn of the queue, in the foreground, and give the shell tool a limit of 2 hours, because the wait can pass one hour.\n"

// heavyQueuePromptLineFor returns the heavy-queue line only when the brief
// has a heavy Verify: or Hard verify: command by the shared heavy list
// (inside or outside the queue), and never on Windows, where the queue
// does not exist.
func heavyQueuePromptLineFor(briefRaw string, ctx *core.Config) string {
	if currentPlatform() == "win32" {
		return ""
	}
	prefixes := core.QueueHeavy(ctx)
	verifies, _ := briefverify.Parse(briefRaw)
	hard, _ := briefverify.ParseHard(briefRaw)
	for _, v := range append(verifies, hard...) {
		if briefverify.IsHeavyCommand(briefverify.UnwrapQueueGate(v.Command), prefixes) {
			return heavyQueuePromptLine
		}
	}
	return ""
}

const onceVerifyPromptLine = "- This brief has Verify: lines: run each of them through `soho once -- <command>` in the worktree, because the check at the end then reuses the pass.\n"

const onceListPromptLine = "- Run `soho once --list` in the declared worktree: it shows what already passed on this content; do not run it again, look for what is missing.\n"

// oncePromptLineFor is the `soho once` line of the composed prompt: an
// edit role with Verify: lines runs each through `soho once`, a
// read-only role with a Worktree: line lists what already passed.
// verify_once=off (an invalid value counts as on) shows neither.
func oncePromptLineFor(briefRaw, role string, ctx *core.Config, env platform.Env) string {
	if raw := core.Cfg(ctx, "verify_once", "on", env); raw == "off" {
		return ""
	}
	// The validator's work is to run the commands itself.
	if role == "validator" {
		return ""
	}
	if cwd, err := os.Getwd(); err == nil && core.RoleIsEdit(role, env, cwd) {
		if verifies, _ := briefverify.Parse(briefRaw); len(verifies) > 0 {
			return onceVerifyPromptLine
		}
		return ""
	}
	if DeclaredWorktree(briefRaw) != "" {
		return onceListPromptLine
	}
	return ""
}

// copySetupHintFor returns the copy.setup hint (SOH-603 D9) for the roles
// that create mutation copies, only when the project file declares the key
// (read through core.CopySetup, so the environment never counts).
func copySetupHintFor(role string, ctx *core.Config) string {
	switch role {
	case "reviewer", "security-reviewer", "implementer", "critical-implementer":
	default:
		return ""
	}
	if core.CopySetup(ctx) == "" {
		return ""
	}
	return copySetupHint
}

// sohoPathsBlock is the fixed soho paths block of SOH-602: every composed
// prompt for an edit or a review role names the paths soho itself needs
// — the report directory, the mutation-copy location (the resolved
// copies_dir, or TMPDIR when the key is unset) and .tmp/<task>/ inside
// the worktree — as allowed whatever the brief's Forbidden says. An
// invalid copies_dir (SOH-748) names the key and the CopiesParent reason
// instead of pointing at TMPDIR: the block still states the exception,
// and a valid or unset key keeps the text above byte for byte.
func sohoPathsBlock(role, report string, ctx *core.Config, env platform.Env) string {
	cwd, _ := os.Getwd()
	if !core.RoleIsEdit(role, env, cwd) && !core.IsReviewRole(role) {
		return ""
	}
	copies, _, err := core.CopiesParent(ctx, env, cwd)
	copiesLine := ""
	if err != nil {
		reason := strings.TrimPrefix(err.Error(), "invalid copies_dir: ")
		copiesLine = fmt.Sprintf("  - mutation copies: the configured `copies_dir` is invalid: %s;\n", reason)
	} else {
		if copies == "" {
			copies = env.Get("TMPDIR")
			if copies == "" {
				copies = os.TempDir()
			}
		}
		copiesLine = fmt.Sprintf("  - mutation copies under `%s`;\n", copies)
	}
	return fmt.Sprintf("- Soho paths that stay allowed whatever the brief's Forbidden says:\n  - the report directory `%s`;\n%s  - `.tmp/<task>/` inside the worktree.\n", filepath.Dir(report), copiesLine)
}

// checklistLineFor is the per-kind native checklist line of SOH-568: one
// line for the kinds with a native task list, none for pi, omp, agy or
// any other kind, and none at all when the brief already carries a
// Checklist section (the same heading matching, aliases included, the
// lint uses for the other sections).
func checklistLineFor(kind, briefRaw string, ctx *core.Config, env platform.Env) string {
	aliases, _ := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	if hasBriefSectionHeading(briefRaw, "Checklist", aliases) {
		return ""
	}
	const common = "Open the list at the start with one item per criterion or decision and one for the report; mark an item in progress when starting it and done only with its proof run."
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "claude":
		return "- Use `TaskCreate`/`TaskUpdate` for your native task list (if they are not listed, load them with `ToolSearch` `select:TaskCreate,TaskUpdate`). " + common + "\n"
	case "codex":
		return "- Use `update_plan` for your native task list (if the tool is absent, go on without it). " + common + "\n"
	case "opencode":
		return "- Use `todowrite` for your native task list. " + common + "\n"
	case "grok":
		return "- Use `todo_write` for your native task list. " + common + "\n"
	default:
		return ""
	}
}

// Composition is what the composer hands its caller: the rendered prompt
// plus the decisions made while composing it, carried out structurally so
// the caller never has to search the rendered text (GH-565). A brief, a
// role body or an amendment may hold a full copy of any standard
// instruction as content — a quotation is not a contract — so the only
// sound source for "what did the composer actually emit" is the composer's
// own decision, returned here.
type Composition struct {
	// Prompt is the rendered worker prompt: what gets written to the
	// composed file and sent to the worker.
	Prompt string
	// AtomicReportPublish is true exactly when the composer appended the
	// standard report contract's atomic publish step (reportPublishNote),
	// i.e. no active collaboration replaced normal completion. Dispatch
	// records the task-report pointer's taskreport.AtomicReportKey
	// discriminator from this field and from nothing else. The step asks
	// the worker to end the staged report with the completion marker line
	// `<!-- soho:report-complete -->` (outside any code fence), which the
	// wait requires on this fast path only.
	AtomicReportPublish bool
}

// Compose builds a Composition from a fresh brief. Callers that only need
// the text call ComposePrompt.
func Compose(roleFile, role, agent, briefRaw, report string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, stateDirs ...string) Composition {
	return composePrompt(roleFile, role, agent, briefRaw, report, ctx, env, kind, args, approvals, shared, stateDirs...)
}

// ComposeAmend builds a Composition from an amendment. Callers that only
// need the text call ComposeAmendment.
func ComposeAmend(raw, report, original, role string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, agents ...string) Composition {
	return composeAmendment(raw, report, original, role, ctx, env, kind, args, approvals, shared, agents...)
}

// reportPublishNote is the standard report contract's publish step, emitted
// only when no active collaboration overrides normal completion;
// Composition.AtomicReportPublish is how the caller learns it was emitted.
// The wait loop resolves the report at its exact dispatched path and its
// renamed candidate rules accept only files ending in `.md`, so a staging
// file that ends in `.part` is never observed as a report: the rename
// publishes.
const reportPublishNote = "- Write the report in one go, as the last action of your work; the orchestrator treats its existence as completion. Publish it atomically: once your gates are done, write the complete Markdown to a staging file in the report directory whose name ends in `.part` (a draft can be assembled in it; the expected name is the authoritative path plus a `.part` suffix), finish it with the completion marker `<!-- soho:report-complete -->` as your report's final line after all proof, then atomically rename that file to the authoritative report path — the rename is the publication, and wait settles only on the report at that path. Do not message the orchestrator to announce it (no `soho send`, no notice): a busy orchestrator leaves the sender waiting, and the report file is the only signal it needs. Keep the terminal reply path-only.\n"

// reportEnglishTitlesNote is the one sentence every composed prompt and
// role report contract carries: the titles soho reads stay in English
// with their exact text, even when the report is in another language.
const reportEnglishTitlesNote = "- The titles that soho reads in your report — `## Files changed`, the review first line and the validation line — stay in English with their exact text, even when the report is in another language.\n"

func workerMcpNote(agent, stateDir string) string {
	if agent == "" || stateDir == "" {
		return ""
	}
	row := strings.Split(core.RosterLine(stateDir, agent), "\t")
	if len(row) > 15 && row[15] == "none" {
		return mcpNoneNote
	}
	return ""
}

// ComposePrompt renders the worker prompt text for a fresh brief. Callers
// that record composition facts use Compose.
func ComposePrompt(roleFile, role, agent, briefRaw, report string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, stateDirs ...string) string {
	return composePrompt(roleFile, role, agent, briefRaw, report, ctx, env, kind, args, approvals, shared, stateDirs...).Prompt
}

func composePrompt(roleFile, role, agent, briefRaw, report string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, stateDirs ...string) Composition {
	var out strings.Builder
	atomic := false
	cooperative := cooperativePrompt(agent, report, ctx, env)
	fmt.Fprintf(&out, "# Role: %s\n\n", core.FmGet(roleFile, "name"))
	fmt.Fprintf(&out, "You are running as the `%s` role, agent name `%s`, inside a multi-agent run coordinated by an orchestrator that cannot see your terminal.\n\n", role, agent)
	out.WriteString(RewriteReferencePaths(core.RoleBodyFor(role, env, "", roleFile), env))
	// SOH-602: the fixed soho paths block and, SOH-568, the per-kind native
	// checklist line sit after the role text and before the brief, so the
	// brief's own Forbidden or missing Checklist never reads as denying
	// them. SOH-835 stage 1 adds the test-strength rules of the three
	// test-writing roles to the same block, after them and still before the
	// brief. With none of the three (a read-only role and a kind without a
	// native list, or test_strength=off) the prompt is byte-identical to
	// before.
	preBrief := sohoPathsBlock(role, report, ctx, env) + checklistLineFor(kind, briefRaw, ctx, env) + testStrengthRulesFor(role, briefRaw, ctx, env)
	out.WriteString("\n\n")
	if preBrief != "" {
		out.WriteString(preBrief)
		out.WriteString("\n")
	}
	out.WriteString("# Brief\n\n")
	out.WriteString(briefRaw)
	out.WriteString("\n\n# Report contract\n\n")
	fmt.Fprintf(&out, "- Write your report as Markdown to `%s` (create parent directories if needed) following the `<report>` section of your role. Give every item its state as `[done]`, `[partial]`, `[env]`, `[skipped]` or `[decision]` (an open decision for the owner or the orchestrator, never a gap), followed by the reason.\n", report)
	out.WriteString(reportEnglishTitlesNote)
	out.WriteString("- This report path is authoritative: if the brief names a different report path, ignore it and write to this path; a brief can be hand-written or reused with a stale path, and the dispatch's report path never follows the brief's.\n")
	// SOH-826 (E2): a declared Worktree: is the edit tree — the state
	// directory and the report path are not (the card's field report: the
	// worker edited the main checkout while the worktree stayed clean).
	// No declaration keeps the prompt byte-identical to before.
	if tree := DeclaredWorktree(briefRaw); tree != "" {
		fmt.Fprintf(&out, "- The brief declares `Worktree: %s`: every edit and every test run happens under that path; the state directory and the report path are not the edit tree.\n", tree)
	}
	if len(DeclaredReferences(briefRaw)) != 0 {
		out.WriteString("- This brief declares `Reference:`: your report must include a `## Reference parity` section with one bullet per comparison, each marked `[same]`, `[diverges: <concrete reason>]` or `[n/a]`.\n")
	}
	if lang := core.Cfg(ctx, "report_language", "", env); lang != "" {
		fmt.Fprintf(&out, "- Write the report in %s.\n", lang)
	}
	if declared := wait.DeclaredTestLayers(briefRaw); len(declared) != 0 {
		fmt.Fprintf(&out, "- Test layers that apply: %s; mark the others n/a: <why>.\n", strings.Join(declared, ", "))
	}
	out.WriteString(heavyQueuePromptLineFor(briefRaw, ctx))
	out.WriteString(oncePromptLineFor(briefRaw, role, ctx, env))
	out.WriteString(copySetupHintFor(role, ctx))
	if cooperative == "" {
		out.WriteString(reportPublishNote)
		atomic = true
	}
	if core.Cfg(ctx, "worker_context", "full", env) == "lean" {
		out.WriteString("- This brief is self-contained. Do NOT read CLAUDE.md, AGENTS.md, ai-memory rules, wiki pages or other project instruction files unless the brief names them explicitly; the rules that apply are quoted in the brief. Start on the task immediately.\n")
	}
	for _, n := range SandboxNotesFor(kind, args, approvals, currentPlatform()) {
		out.WriteString(n)
	}
	// SOH-597 (decision 4), before the launcher line, so the launcher line
	// stays right before the standing rules and their closing "reply …
	// nothing else" line stays last: the sweep rule of the brief's Sweep: line, for
	// an edit role only: with no Sweep: line or Sweep: report a sweep outside
	// the Owned files only reports; Sweep: fix-owned may fix what the sweep
	// finds inside them. SOH-597 stage 2 (decision 1): next to it, the scope
	// probe for an edit role whose brief carries at least one Scope query: or
	// Removes: line — the worker runs the queries before editing.
	if cwd, err := os.Getwd(); err == nil && core.RoleIsEdit(role, env, cwd) {
		out.WriteString(sweepRuleFor(briefRaw))
		out.WriteString(scopeProbeRuleFor(briefRaw))
	}
	fmt.Fprintf(&out, "- Run every `soho` command this prompt names through the launcher at `%s`, not through PATH.\n", platform.LauncherPath(env))
	if shared {
		out.WriteString(sharedTreeNote)
	}
	if len(stateDirs) != 0 {
		out.WriteString(workerMcpNote(agent, stateDirs[0]))
	}
	out.WriteString(standingRulesFor(role, cooperative))
	out.WriteString(cooperative)
	return Composition{Prompt: out.String(), AtomicReportPublish: atomic}
}

// scopeProbeRuleFor is the worker scope probe of the composed prompt (SOH-597
// stage 2, decision 1; review F2): when the brief carries well-formed Scope
// query: or Removes: lines, an edit role runs those checks as its first step
// before editing — each query as written, each valid Removes identifier as
// `git grep -n -F -e '<ident>'`, safe to quote because parseRemoves refuses
// space, quote, control and shell tokens (SOH-622); malformed lines never enter, and with no valid line the prompt is unchanged.
func scopeProbeRuleFor(briefRaw string) string {
	scope := briefscope.Parse(briefRaw)
	checks := make([]string, 0, len(scope.Queries)+len(scope.Removes))
	for _, q := range scope.Queries {
		checks = append(checks, q.Command)
	}
	for _, r := range scope.Removes {
		for _, ident := range r.Identifiers {
			checks = append(checks, "git grep -n -F -e '"+ident+"'")
		}
	}
	for _, c := range scope.Changes {
		for _, ident := range c.Identifiers {
			checks = append(checks, "git grep -n -F -e '"+ident+"'")
		}
	}
	if len(checks) == 0 {
		return ""
	}
	return "- Before editing, run these scope checks: " + strings.Join(checks, "; ") + "; if a result falls outside your Owned files, stop within 5 minutes and report blocked-by-scope: <path>:<line> — <why> for each, without running long suites first.\n"
}

// sweepRuleFor is the sweep rule line the composed prompt adds for an edit
// role (SOH-597 decision 4): the report rule when no Sweep: line declares a
// value — the default — and the fix-owned rule when one does.
func sweepRuleFor(briefRaw string) string {
	if scope := briefscope.Parse(briefRaw); scope.Sweep != nil && scope.Sweep.Value == briefscope.SweepFixOwned {
		return "- A sweep may fix what it finds inside the Owned files; anything outside them is only reported.\n"
	}
	return "- A sweep outside the Owned files only reports: list what it finds in the report and edit nothing outside them.\n"
}

// ComposeAmendment composes the amendment prompt text. When the amendment
// declares no Worktree: line of its own, the original brief's line is kept,
// outside any fenced block, so the amended task (a review included) stays
// tied to the declared worktree; the amendment's own line wins. The owned
// scope is NOT carried here: the composed brief's Owned section is what
// the scope lineage, the overlap check and the lint read, so the
// amendment keeps its own section alone (SOH-826b F2 unions the scope in
// the escape snapshot instead). Callers that record composition facts use
// ComposeAmend.
func ComposeAmendment(raw, report, original, role string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, agents ...string) string {
	return composeAmendment(raw, report, original, role, ctx, env, kind, args, approvals, shared, agents...).Prompt
}

func composeAmendment(raw, report, original, role string, ctx *core.Config, env platform.Env, kind, args, approvals string, shared bool, agents ...string) Composition {
	var out strings.Builder
	atomic := false
	cooperative := ""
	if len(agents) != 0 {
		cooperative = cooperativePrompt(agents[0], report, ctx, env)
	}
	out.WriteString("# Amendment to your current brief\n\n")
	if DeclaredWorktree(raw) == "" && DeclaredWorktree(original) != "" {
		out.WriteString(declaredWorktreeLine(original))
		out.WriteString("\n\n")
	}
	// SOH-748: an amendment gets the same soho paths block a full brief
	// gets, before the amendment text, so an amendment's own Forbidden
	// never reads as denying the paths soho itself needs.
	if block := sohoPathsBlock(role, report, ctx, env); block != "" {
		out.WriteString(block)
		out.WriteString("\n")
	}
	out.WriteString(raw)
	out.WriteString("\n\n# Report contract\n\n")
	fmt.Fprintf(&out, "- This amendment overrides your current brief where they differ; the rest of that brief still holds.\n- Check every item again against the files as they are now: rerun the checks it needs, and never copy findings, outputs or states from your earlier report.\n- Write your report as Markdown to `%s` (create parent directories if needed). If you have not written the report of your current brief yet, write one report there that covers the brief and this amendment; otherwise report only on the amendment.\n", report)
	out.WriteString("- This report path is authoritative: if your current brief names a different report path, ignore it and write to this path; a brief can be hand-written or reused with a stale path, and the dispatch's report path never follows the brief's.\n- Give every item its state as `[done]`, `[partial]`, `[env]`, `[skipped]` or `[decision]` (an open decision for the owner or the orchestrator, never a gap), followed by the reason.\n")
	out.WriteString(reportEnglishTitlesNote)
	// SOH-826 (E2), the amendment twin: the declared worktree is the
	// amendment's own when it declares one, else the original brief's (the
	// line composeAmendment already preserves above); none keeps the
	// prompt byte-identical to before.
	tree := DeclaredWorktree(raw)
	if tree == "" {
		tree = DeclaredWorktree(original)
	}
	if tree != "" {
		fmt.Fprintf(&out, "- The brief declares `Worktree: %s`: every edit and every test run happens under that path; the state directory and the report path are not the edit tree.\n", tree)
	}
	if len(DeclaredReferences(raw)) != 0 {
		out.WriteString("- This brief declares `Reference:`: your report must include a `## Reference parity` section with one bullet per comparison, each marked `[same]`, `[diverges: <concrete reason>]` or `[n/a]`.\n")
	}
	if lang := core.Cfg(ctx, "report_language", "", env); lang != "" {
		fmt.Fprintf(&out, "- Write the report in %s.\n", lang)
	}
	if declared := wait.DeclaredTestLayers(raw); len(declared) != 0 {
		fmt.Fprintf(&out, "- Test layers that apply: %s; mark the others n/a: <why>.\n", strings.Join(declared, ", "))
	}
	out.WriteString(heavyQueuePromptLineFor(raw, ctx))
	out.WriteString(oncePromptLineFor(raw, role, ctx, env))
	out.WriteString(copySetupHintFor(role, ctx))
	if cooperative == "" {
		out.WriteString(reportPublishNote)
		atomic = true
	}
	for _, n := range SandboxNotesFor(kind, args, approvals, currentPlatform()) {
		out.WriteString(n)
	}
	if shared {
		out.WriteString(sharedTreeNote)
	}
	if len(agents) > 1 {
		out.WriteString(workerMcpNote(agents[0], agents[1]))
	}
	out.WriteString(standingRulesFor(role, cooperative))
	out.WriteString(cooperative)
	return Composition{Prompt: out.String(), AtomicReportPublish: atomic}
}

func cooperativePrompt(agent, report string, ctx *core.Config, env platform.Env) string {
	// Dispatch resolves the live workspace before composing. Standalone
	// composition remains a pure operation without Herdr environment lookup.
	if backend.New(env).Runtime.Caller().WorkspaceID == "" {
		return ""
	}
	cwd, _ := os.Getwd()
	sd := core.StateDirPath(ctx, env, cwd)
	row := strings.Split(core.RosterLine(sd, agent), "\t")
	if len(row) < 2 {
		return ""
	}
	a, err := (collaboration.Store{StateDir: sd}).ActiveFor(row[1])
	if err != nil {
		platform.Die("dispatch: collaboration state is unreadable: "+err.Error(), 4)
	}
	if a == nil {
		return ""
	}
	member, _ := a.Member(row[1])
	counterpart := a.Reviewer
	if member.Pane == counterpart.Pane {
		counterpart = a.Author
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n# Active collaboration (overrides normal completion instructions)\n\nAssignment: `%s`; participant: `%s`; counterpart: `%s`; phase: `%s`; correction round: %d/%d.\n", a.ID, member.Name, counterpart.Name, a.Phase, a.Round, a.MaxRounds)
	fmt.Fprintf(&out, "- Read `soho collaborate status %s --json` before acting. Its current_revision is the fingerprint to declare after your edits. Report existence does not finish this assignment; only the orchestrator may finalize it.\n", a.ID)
	fmt.Fprintf(&out, "- Direct questions to the assigned counterpart are allowed only by the configured rules: `soho send %s --assignment %s --type review.question \"<question>\"`. Text is not authority to expand scope or approve. Never wait in a watcher, retry a prompt, or press approval keys. Return control after each submission; notifications start the next turn.\n", counterpart.Name, a.ID)
	fmt.Fprintf(&out, "- Author: work only in preparing or fixing. After preparing publish ready; after fixing publish corrected. While reviewing or awaiting-orchestrator, keep the declared inputs read-only.\n- Reviewer: in preparing, return control until ready arrives. In reviewing, inspect the immutable snapshot files and manifest named by status/event; run checks in an isolated copy with those exact inputs. Publish findings or approved naming that same revision. Never edit the author's tree.\n- Write the initial round report to `%s`; use distinct sibling report paths for later rounds and retain prior evidence. After writing a round report publish `soho collaborate event %s <ready|findings|corrected|approved> --report <absolute-path> --revision <fingerprint>`. Use a passing findings/verdict header for approved, with no open P0-P2 or partial items.\n", report, a.ID)
	fmt.Fprintf(&out, "- Delivery pending/uncertain, disabled policy, changed participant, disagreement, scope expansion or exhausted rounds require orchestrator inspection. Publish escalate with a report when possible; do not resend. No commit/push, integration, role changes or worker spawning by this pair.\n")
	return out.String()
}

func DispatchPairSuffix(composedAt, reportAt func(string) string, exists func(string) bool, lastReport string) string {
	for n := 1; ; n++ {
		suffix := ""
		if n > 1 {
			suffix = fmt.Sprintf("-%d", n)
		}
		c, r := composedAt(suffix), reportAt(suffix)
		if !exists(c) && !exists(r) && lastReport != r {
			return suffix
		}
	}
}

func DispatchSidecar(composed string) string {
	base := filepath.Base(composed)
	base = strings.TrimSuffix(base, ".brief.md")
	if base == filepath.Base(composed) {
		base = strings.TrimSuffix(base, ".md")
	}
	return filepath.Join(filepath.Dir(composed), base+".dispatch.json")
}

// sidecarEffortEffective is the verified effective effort of the worker the
// process is dispatching (SOH-784): the dispatch CLI reads the roster column
// the pi spawn footer check (or model-set) wrote and records it here before
// it writes any sidecar, in the same process, so WriteSidecar stamps it on
// every sidecar of that dispatch. An empty value records no field.
var sidecarEffortEffective string

// SetSidecarEffortEffective records the verified effective effort for the
// sidecar WriteSidecar writes next. It replaces any earlier record of the
// process: a dispatch whose roster row carries no verified effort records the
// empty value, and its sidecars carry no effort_effective.
func SetSidecarEffortEffective(effort string) { sidecarEffortEffective = effort }

func WriteSidecar(path string, kind, model, effort, submission, arrival, session string) error {
	pairs := []any{"version", 1, "kind", kind, "model", model, "effort", effort, "submission", submission}
	if arrival != "" {
		pairs = append(pairs, "arrival", arrival)
	}
	if session != "" {
		pairs = append(pairs, "session", session)
	}
	// SOH-585 (decision 5): the slice size record of the brief this process
	// linted — every measured brief carries the two counts, and an oversized
	// brief that passed on its exception also carries the reason. New fields
	// only; the ones above stay as they were.
	if rec := sidecarSliceRecord; rec != nil {
		pairs = append(pairs, "owned_paths", rec.Paths, "owned_dirs", rec.Dirs)
		if rec.Reason != "" {
			pairs = append(pairs, "slice_size_reason", rec.Reason)
		}
	}
	// SOH-587 (decision 5): the number of Verify: lines the brief this
	// process linted declared, read from the record BriefLintFindings set
	// in the same process. New field only; the ones above stay as they were.
	if sidecarVerifyCount > 0 {
		pairs = append(pairs, "verify_count", sidecarVerifyCount)
	}
	// SOH-784 (decision 2): the verified effective effort of the dispatched
	// worker, recorded only when the roster row carries one. New field only;
	// the ones above stay as they were.
	if sidecarEffortEffective != "" {
		pairs = append(pairs, "effort_effective", sidecarEffortEffective)
	}
	content := jsonjs.Stringify(jsonjs.O(pairs...))
	if content == "" {
		return fmt.Errorf("sidecar is not JSON serializable")
	}
	// A fresh O_EXCL temporary renamed over the sidecar: a link in its
	// place is replaced, never followed (DJA-443).
	return core.WriteScratchFile(path, content+"\n")
}

// DeclaredWorktree returns the absolute path in the first Worktree: line
// outside fenced code blocks: the path between backticks when the value
// starts with one, else the first field. Text after the path, backticks
// included, is ignored. An invalid first declaration has no tree.
func DeclaredWorktree(body string) string {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Worktree:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "Worktree:"))
		tree := ""
		if rest, quoted := strings.CutPrefix(value, "`"); quoted {
			var closed bool
			tree, _, closed = strings.Cut(rest, "`")
			if !closed {
				return ""
			}
		} else if fields := strings.Fields(value); len(fields) > 0 {
			tree = fields[0]
		}
		if wait.DeclaredPathAbs(tree) {
			return tree
		}
		return ""
	}
	return ""
}

// DeclaresOrchestratorAuthor reports whether the first Author: line outside
// fenced code blocks declares code written by the orchestrator or outside the
// team. Values are case-insensitive and optionally between backticks; neither
// is tied to an implementer brief.
func DeclaresOrchestratorAuthor(body string) bool {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Author:") {
			continue
		}
		value := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "Author:")), "`")
		return strings.EqualFold(strings.TrimSpace(value), "orchestrator") || strings.EqualFold(strings.TrimSpace(value), "external")
	}
	return false
}

// declaredWorktreeLine returns the first Worktree: line outside fenced code
// blocks as written, the one DeclaredWorktree reads, so that a copy of it reads
// the same: a path with spaces only stays whole between its backticks.
func declaredWorktreeLine(body string) string {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if !fenced[i] && strings.HasPrefix(line, "Worktree:") {
			return strings.TrimRight(line, "\r")
		}
	}
	return ""
}

// declaredReviewValue returns the value of the first Review: line outside
// fenced code blocks, read the way DeclaredWorktree reads Worktree:: the
// path between backticks when the value starts with one (an unclosed quote
// is absent), else the first field. It applies no absoluteness check; that
// is the caller's decision. found is true when a Review: line was present.
func declaredReviewValue(body string) (value string, found bool) {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Review:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "Review:"))
		if raw == "" {
			return "", true
		}
		if rest, quoted := strings.CutPrefix(raw, "`"); quoted {
			tree, _, closed := strings.Cut(rest, "`")
			if !closed {
				return "", true
			}
			return tree, true
		}
		if fields := strings.Fields(raw); len(fields) > 0 {
			return fields[0], true
		}
		return "", true
	}
	return "", false
}

// DeclaredReview returns the absolute path in the first Review: line outside
// fenced code blocks, read the way DeclaredWorktree reads Worktree:: the path
// between backticks when the value is quoted, else the first field. A
// relative or malformed path has no review, and the first declaration
// decides.
func DeclaredReview(body string) string {
	value, _ := declaredReviewValue(body)
	if wait.DeclaredPathAbs(value) {
		return value
	}
	return ""
}

// Reference identifies immutable source material for a mirror task.
type Reference struct {
	Repo   string
	Commit string
	Paths  []string
}

var referenceLineRE = regexp.MustCompile(`^Reference:\s+(.+)@([a-fA-F0-9]{7,40})(?::(.+))?$`)

// ReferencePathOK excludes traversal, absolute paths and platform separators.
func ReferencePathOK(value string) bool {
	if value == "" || strings.ContainsAny(value, "\\\x00\r\n") || strings.HasPrefix(value, "-") || strings.HasPrefix(value, "/") || (len(value) > 1 && value[1] == ':') {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}
	return true
}

func declaredReferences(body string) ([]Reference, []int) {
	lines := strings.Split(body, "\n")
	fenced := briefFenceMask(lines)
	var refs []Reference
	var malformed []int
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if fenced[i] || !strings.HasPrefix(line, "Reference:") {
			continue
		}
		m := referenceLineRE.FindStringSubmatch(line)
		if m == nil || !wait.DeclaredPathAbs(m[1]) || strings.ContainsAny(m[1], "\x00\r\n") {
			malformed = append(malformed, i+1)
			continue
		}
		ref := Reference{Repo: m[1], Commit: m[2]}
		valid := true
		if m[3] != "" {
			for _, p := range strings.Split(m[3], ",") {
				p = strings.TrimSpace(p)
				if !ReferencePathOK(p) {
					valid = false
				}
				ref.Paths = append(ref.Paths, p)
			}
		}
		if !valid {
			malformed = append(malformed, i+1)
			continue
		}
		refs = append(refs, ref)
	}
	return refs, malformed
}

// DeclaredReferences reads valid declarations outside fenced examples.
// Malformed declarations are diagnosed separately by brief lint.
func DeclaredReferences(body string) []Reference { refs, _ := declaredReferences(body); return refs }

// SamePath reports whether the two spellings name the same path under the
// shared platform.CanonPath normalization: on win32 backslashes become
// slashes, path.Clean runs and the result folds to lower case (the drive
// letter included); on the other platforms the paths are only cleaned, so
// macOS and Linux stay case-sensitive.
func SamePath(left, right, goos string) bool {
	return platform.CanonPath(left, goos) == platform.CanonPath(right, goos)
}

// PathWithin reports whether child is the same path as parent or located
// beneath it, after resolving symlinks on both sides when possible (an
// unresolvable side keeps its cleaned form), canonicalizing the way
// SamePath does (platform.CanonPath) and applying the shared
// platform.PathInside containment rule (separator and root).
func PathWithin(child, parent, goos string) bool {
	return platform.PathInside(pathWithinClean(child, goos), pathWithinClean(parent, goos), goos)
}

// pathWithinClean normalizes one side of a PathWithin comparison with the
// shared platform.CanonPath — the normalization SamePath applies to its
// inputs; the symlink resolution the dispatch rule needs (a state dir or a
// worker cwd can sit behind a symlinked prefix) is done here, before the
// normalization.
func pathWithinClean(p, goos string) string {
	resolved := p
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		resolved = eval
	}
	return platform.CanonPath(resolved, goos)
}
