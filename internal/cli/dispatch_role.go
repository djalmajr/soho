package cli

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	textpkg "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

func dispatchSidecarRole(path string) string {
	raw, err := core.ReadScratchReport(path)
	if err != nil {
		return ""
	}
	v, err := jsonjs.Parse(raw)
	if err != nil {
		return ""
	}
	if obj, ok := v.(*jsonjs.Object); ok {
		if role, _ := obj.Get("role"); role != nil {
			if s, ok := role.(string); ok {
				return s
			}
		}
	}
	return ""
}

func openDispatchRole(sd, agent string) string {
	return waitpkg.RecordedTaskRole(sd, agent)
}

// readOnlyEditSignals returns the signals that make a brief an edit request
// (the Type line and the literal Owned files items) and the remedy text.
// The dispatch refusal and `lint --role` share it.
// SOH-559: a review-classified role (core.IsReviewRole) admits `Type: ui` —
// a UI review reads the interface without owning files. Every other read-only
// role keeps the Type-line refusal, and for any role a literal Owned files
// item still refuses; the accepted UI path runs all later guards as usual.
func readOnlyEditSignals(body, role string) (signals []string, suggested, remedy string) {
	typeValue := dispatch.BriefType(body)
	switch typeValue {
	case "mechanical", "backend", "docs", "test": // SOH-443: a test slice edits files
		signals = append(signals, "Type: "+typeValue)
	case "ui":
		if !core.IsReviewRole(role) {
			signals = append(signals, "Type: ui")
		}
	}
	// DJA-694: the read-only refusal counts only the literal "Owned files"
	// title - a scope list under a synonym like "Arquivos" is not an edit
	// request. Edit roles keep counting the synonyms (ownedPaths, section
	// lint), which is why this signal uses the literal matcher instead of
	// BriefHasOwnedItems.
	if line, text := dispatch.BriefFirstLiteralOwnedItem(body); line > 0 {
		signal := "Owned files: line " + strconv.Itoa(line) + ": " + quoteRefusalLine(text)
		if ownedClosingPhrase(text) {
			signal += "; that line belongs in Forbidden or Report, not in the file list"
		}
		signals = append(signals, signal)
	}
	if len(signals) == 0 {
		return nil, "", ""
	}
	// Renaming a title cannot lift a refusal the Type line caused.
	remedy = "or rename the 'Owned files' title, or drop the edit sections from the brief"
	if !strings.HasPrefix(signals[0], "Owned files") {
		remedy = "or drop the '" + signals[0] + "' line and the edit sections from the brief"
	}
	return signals, "implementer", remedy
}

// quoteRefusalLine makes one printable line for the refusal: control
// characters are escaped (text.QuoteControls) and the line is cut at 80
// characters, never inside a character, so a long Owned line stays short.
func quoteRefusalLine(text string) string {
	quoted := []rune(textpkg.QuoteControls(text))
	if len(quoted) > 80 {
		return "'" + string(quoted[:80]) + "…'"
	}
	return "'" + string(quoted) + "'"
}

// closingListMarkerRE is the Owned list-marker grammar of
// internal/gittree/diffreport.go's diffOwnedLabelMarkerRE: -, * or +, or a
// number followed by . or ), then spaces or tabs.
var closingListMarkerRE = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])[ \t]+`)

// closingPairs are the decorations the phrase rule removes only when they
// enclose the whole remaining line: markdown emphasis, parentheses and
// ASCII or Unicode quotes. An unpaired mark stays, so it cannot make a line
// that is not a closing phrase look like one.
var closingPairs = [][2]string{{"**", "**"}, {"__", "__"}, {"*", "*"}, {"_", "_"}, {"(", ")"}, {"“", "”"}, {"‘", "’"}, {"«", "»"}, {"\"", "\""}, {"'", "'"}}

// ownedClosingPhrase recognizes the lines people leave in Owned files when
// they meant to forbid a commit or report it. A backtick span marks a path
// item, so it is never a closing phrase; otherwise the item is reduced by the
// Owned list-marker grammar, enclosing decoration pairs, trailing punctuation
// and case before the whole line is compared with the phrase list.
func ownedClosingPhrase(text string) bool {
	line := strings.TrimSpace(text)
	if strings.Contains(line, "`") {
		return false
	}
	line = closingListMarkerRE.ReplaceAllString(line, "")
	for {
		before := line
		line = strings.TrimRight(line, ".!;:")
		for _, pair := range closingPairs {
			if len(line) > len(pair[0])+len(pair[1]) && strings.HasPrefix(line, pair[0]) && strings.HasSuffix(line, pair[1]) {
				line = strings.TrimSpace(line[len(pair[0]) : len(line)-len(pair[1])])
				break
			}
		}
		if line == before {
			break
		}
	}
	line = strings.ToLower(line)
	switch line {
	case "sem commit", "não commite", "nao commite", "no commit",
		"do not commit", "don't commit", "never commit":
		return true
	}
	return false
}

// readOnlyEditRefusalCause is the machine-readable reason a --no-wait
// consumer reads when the dispatch refuses a read-only/edit conflict before
// any send (SOH-559); the human remedy stays on stderr with exit 2.
const readOnlyEditRefusalCause = "read-only-edit-conflict"

func refuseReadOnlyEditBrief(body, brief, agent, kind, role string, explicit, noWait bool, ctx *core.Config, env platform.Env, cwd string) {
	if !core.RoleDeclaredReadOnly(role, env, cwd) {
		return
	}
	signals, suggested, remedy := readOnlyEditSignals(body, role)
	if len(signals) == 0 {
		return
	}
	wording := "runs"
	if explicit {
		wording = "was given"
	}
	// An OMP worker's editing tools are denied for its process lifetime by the
	// opening policy. --role cannot grant them, so the remedy must open a new
	// edit-role worker instead of telling the caller to override the role.
	editRole := fmt.Sprintf("Pass --role %s to give it an edit role", suggested)
	if kind == "omp" {
		editRole = fmt.Sprintf("spawn an edit-role OMP worker with %s (soho spawn %s --kind omp) and dispatch there", suggested, suggested)
	}
	message := fmt.Sprintf("dispatch: brief %s asks for edits (%s) but '%s' %s the read-only role '%s'; nothing was sent. %s, %s", brief, strings.Join(signals, ", "), agent, wording, role, editRole, remedy)
	if noWait {
		// A --no-wait client gets one JSON object on stdout in the existing
		// error vocabulary: the refusal happens before the report pointer,
		// the composed prompt and the task pointer exist, so those fields
		// are empty and report_exists is false. The stderr remedy and exit 2
		// stay exactly as the foreground command prints them.
		fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O("wait_status", "error", "agent", agent, "role", role, "kind", kind, "cause", readOnlyEditRefusalCause, "composed_prompt", "", "report", "", "task_report", "", "report_exists", false, "raw", message)))
	}
	core.DieFriction(message, 2, frictionLogPath, "dispatch")
}

// lanelessRefusalCause is the machine-readable reason a --no-wait consumer
// reads when dispatch refuses a role that belongs to no effective lane
// before any send or task write (SOH-559); the human remedy stays on stderr
// with exit 3.
const lanelessRefusalCause = "role-without-lane"

// retiredKindRefusalCause is the machine-readable reason a --no-wait
// consumer reads when dispatch refuses a worker whose kind was retired
// (0.5.0): the pane, the roster row and the open task keep their state and
// nothing was sent; the human remedy stays on stderr with exit 2.
const retiredKindRefusalCause = "retired-kind"

// legacyPinRefusalCause is the machine-readable reason a --no-wait consumer
// reads when dispatch refuses a retired role name that belongs to no lane
// while role.<name>.* settings are configured (SOH-559): the legacy pin
// must never be silently ignored in favor of the canonical role's provider
// or model, so the send stops with the migration hint instead.
const legacyPinRefusalCause = "legacy-role-pin"

// refuseLanelessDispatchRole refuses, before any transport call or task
// state write, a dispatch whose worker role or effective requested role is a
// known role outside every effective lane (SOH-559). The worker's persisted
// role is checked first, so an override to a valid role never makes an
// unassigned roster worker eligible; the effective requested role (a --role
// override or an amend's recorded task role) is then checked against the
// same membership. Unknown roles skip this refusal and keep the existing
// unknown-role error, and lanes=off keeps the legacy behavior.
//
// SOH-559 alias route: membership is decided on the name the shared
// resolver returns, so a retired name whose canonical role the lane holds
// dispatches (the persisted name itself stays intact), while a retired name
// left in no lane but carrying role.<name>.* settings refuses with the
// migration hint before the send.
func refuseLanelessDispatchRole(agent, kind, role, rosterRole string, explicit, noWait bool, ctx *core.Config, env platform.Env, cwd string) {
	if !core.LanesEnabled(ctx, env) {
		return
	}
	message := ""
	failed := ""
	cause := lanelessRefusalCause
	resRoster := core.ResolveLegacyRoleName(ctx, env, cwd, rosterRole)
	resRequested := resRoster
	if role != rosterRole {
		resRequested = core.ResolveLegacyRoleName(ctx, env, cwd, role)
	}
	source := "recorded on the open task"
	if explicit {
		source = "given by --role"
	}
	switch {
	case len(resRoster.LegacyKeys) > 0:
		failed, cause = rosterRole, legacyPinRefusalCause
		message = fmt.Sprintf("dispatch: '%s' runs retired role '%s', which is in no lane, but %s are configured (kept on disk); nothing was sent. %s", agent, failed, strings.Join(resRoster.LegacyKeys, ", "), core.LegacyRoleMigrationHint(rosterRole, resRoster.LegacyKeys))
	case dispatchRoleWithoutLane(resRoster, ctx, env, cwd):
		failed = rosterRole
		message = fmt.Sprintf("dispatch: '%s' runs role '%s', which is not in any lane (panes=%s); nothing was sent. Add it with lane.<name>.roles, or set lanes=off", agent, failed, core.PanesValue(ctx, env))
	case role != rosterRole && len(resRequested.LegacyKeys) > 0:
		failed, cause = role, legacyPinRefusalCause
		message = fmt.Sprintf("dispatch: retired role '%s' %s is in no lane, but %s are configured (kept on disk); nothing was sent to '%s'. %s", failed, source, strings.Join(resRequested.LegacyKeys, ", "), agent, core.LegacyRoleMigrationHint(role, resRequested.LegacyKeys))
	case role != rosterRole && dispatchRoleWithoutLane(resRequested, ctx, env, cwd):
		failed = role
		message = fmt.Sprintf("dispatch: role '%s' %s is not in any lane (panes=%s); nothing was sent to '%s'. Add it with lane.<name>.roles, or set lanes=off", failed, source, core.PanesValue(ctx, env), agent)
	}
	if failed == "" {
		return
	}
	if noWait {
		// The refusal runs before the report pointer, the composed prompt
		// and the task pointer exist, so those fields are empty and
		// report_exists is false, as in the read-only/edit refusal.
		fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O("wait_status", "error", "agent", agent, "role", failed, "kind", kind, "cause", cause, "composed_prompt", "", "report", "", "task_report", "", "report_exists", false, "raw", message)))
	}
	core.DieFriction(message, 3, frictionLogPath, "dispatch")
}

// dispatchRoleWithoutLane reports whether the resolved name belongs to a
// known role that is in no effective lane. An unknown name returns false:
// the dispatch keeps its existing unknown-role refusal instead of a lane
// message for a role that does not exist. The name is the shared resolver's
// outcome, so an aliased retired name is measured as its canonical role
// (the canonical target outside the lane configuration still hits the
// normal out-of-lane refusal).
func dispatchRoleWithoutLane(res core.LegacyRoleName, ctx *core.Config, env platform.Env, cwd string) bool {
	return res.Role != "" && core.RoleFile(res.Role, env, cwd) != "" && core.LaneOfRole(ctx, res.Role, env) == ""
}

// guardOMPDispatchPolicy verifies the selected role against the opening
// tool policy before writing task state or sending input. An explicit
// cross-role or read-only selection requires proof. Legacy dispatch can
// lack a receipt, but a verified policy mismatch always needs a new launch.
func guardOMPDispatchPolicy(cols []string, role, rosterRole, agent string, explicit bool, svc transport.Services, env platform.Env, cwd string) {
	if len(cols) <= 2 || cols[2] != "omp" {
		return
	}
	sameRole := role == rosterRole
	requiresProof := explicit && (!sameRole || core.RoleDeclaredReadOnly(role, env, cwd))
	opening, verified := spawn.OMPOpeningPolicy(cols, svc.Legacy, env, cwd)
	if !verified && !requiresProof {
		return
	}
	requested, err := spawn.OMPManagedPolicy(env, cwd, role)
	if err != nil {
		core.DieFriction(fmt.Sprintf("dispatch: role '%s' needs a managed OMP policy that is unavailable (%s); nothing was sent to '%s'. Spawn a new '%s' OMP worker or release '%s' first", role, err, agent, role, agent), 2, frictionLogPath, "dispatch")
	}
	if verified && opening == requested {
		return
	}
	remedy := fmt.Sprintf("Spawn a new '%s' OMP worker (soho spawn %s --kind omp) or release '%s' first", role, role, agent)
	if sameRole {
		remedy += fmt.Sprintf(", or reopen '%s' to load its current role policy", agent)
	}
	if verified {
		core.DieFriction(fmt.Sprintf("dispatch: brief asks for role '%s', but '%s' opened with the managed OMP policy %s, not %s; --role cannot change a launch policy. Nothing was sent. %s", role, agent, filepath.Base(opening), filepath.Base(requested), remedy), 2, frictionLogPath, "dispatch")
	}
	core.DieFriction(fmt.Sprintf("dispatch: brief asks for role '%s', but '%s' has no verified managed OMP opening policy, so its %s policy cannot be proven; --role cannot change a launch policy. Nothing was sent. %s", role, agent, filepath.Base(requested), remedy), 2, frictionLogPath, "dispatch")
}

func amendmentRoleHeader(roleFile, role, agent string, env platform.Env) string {
	return fmt.Sprintf("The role instructions below replace the role instructions of your previous dispatch.\n\n# Role: %s\n\nYou are running as the `%s` role, agent name `%s`.\n\n%s\n\n", core.FmGet(roleFile, "name"), role, agent, dispatch.RewriteReferencePaths(core.RoleBody(roleFile), env))
}

// warnSecurityBrief advises on the launch effort for a declared security edit.
// Read-only reviews and existing critical or high-effort assignments are silent.
func warnSecurityBrief(body, brief, agent, role, effort, cwd string, ctx *core.Config, env platform.Env) {
	if dispatch.BriefType(body) != "security" || role == "critical-implementer" || effort == "xhigh" || effort == "max" || !core.RoleIsEdit(role, env, cwd) {
		return
	}
	if core.LanesEnabled(ctx, env) && (core.LaneOfRole(ctx, role, env) == "" || core.LaneOfRole(ctx, "implementer", env) == "") {
		return
	}
	core.Warn(fmt.Sprintf("brief %s declares Type: security and '%s' runs the %s edit role: use a higher-effort worker for critical implementation (soho spawn implementer --effort xhigh)", brief, agent, role), frictionLogPath, "dispatch")
}
