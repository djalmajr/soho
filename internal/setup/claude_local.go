package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

const claudeLocalHookRel = ".claude/settings.local.json"

func claudeSettingsPath(root string, local bool) string {
	if local {
		return filepath.Join(root, filepath.FromSlash(claudeLocalHookRel))
	}
	return filepath.Join(root, ".claude", "settings.json")
}

const claudeLocalHooksNote = "Stop stays in .claude/settings.local.json; setup --local manages Stop and the other local hooks"
const claudeDuplicateHooksWarning = "warning: soho hooks run twice; remove the duplicate hooks from .claude/settings.json or .claude/settings.local.json manually"

// Reminder, doctor and Stop are managed project events. Feedback is removed
// as a legacy project entry, but is not part of the canonical/local split.
var claudeHookEvents = []string{"UserPromptSubmit", "SessionStart", "Stop"}

// claudeMigrationHookEvents also includes PostToolUse so local setup removes
// the old feedback entry from the shared project file during migration.
var claudeMigrationHookEvents = []string{"UserPromptSubmit", "SessionStart", "Stop", "PostToolUse"}

// claudeHookMaskFull is the mask with every managed event's bit set.
func claudeHookMaskFull() uint8 {
	var mask uint8
	for i := range claudeHookEvents {
		mask |= 1 << i
	}
	return mask
}

// claudeHookMask uses the same exact command recognition as the hook merge.
func claudeHookMask(content *string) uint8 {
	if content == nil {
		return 0
	}
	parsed, err := jsonjs.Parse([]byte(*content))
	if err != nil {
		return 0
	}
	doc, ok := parsed.(*jsonjs.Object)
	if !ok {
		return 0
	}
	value, _ := doc.Get("hooks")
	hooks, ok := value.(*jsonjs.Object)
	if !ok {
		return 0
	}
	var mask uint8
	for i, event := range claudeHookEvents {
		value, _ := hooks.Get(event)
		rows, _ := value.([]any)
		if rowsContainSoho(rows, recognizedSohoCommands(event)) {
			mask |= 1 << i
		}
	}
	return mask
}

// canonicalClaudeHooks computes the same merge for plan, preflight and write.
// A duplicate Stop is stripped from the shared file; other duplicate events
// require manual repair.
func canonicalClaudeHooks(root string, before *string, plan bool, guards ...bool) (after *string, note string) {
	merged := setuptext.SettingsHooksResult(before)
	if len(guards) > 0 && guards[0] {
		merged = setuptext.SettingsHooksGuardedResult(before)
	}
	if merged == nil {
		return nil, ""
	}
	local := readOrRefuse(claudeSettingsPath(root, true), plan)
	localMask := claudeHookMask(local)
	if localMask == 0 {
		return merged, ""
	}
	overlap := localMask & claudeHookMask(before)
	if overlap != 0 {
		// A duplicate Stop is stripped from the shared file and the normal
		// merge continues. Other duplicate events keep the manual-repair
		// warning instead of being silently rewritten.
		cleaned := removeSohoHookText(before, "Stop", recognizedSohoCommands("Stop"))
		if cleaned == nil && before != nil {
			return nil, ""
		}
		var stopBit uint8
		for i, event := range claudeHookEvents {
			if event == "Stop" {
				stopBit = 1 << i
				break
			}
		}
		if overlap&^stopBit != 0 {
			return cleaned, claudeDuplicateHooksWarning
		}
		before = cleaned
	}
	// If every managed event is local, the shared file keeps only unrelated
	// settings; any shared soho Stop is removed.
	if localMask == claudeHookMaskFull() {
		// The split stays local, but a shared file from the old three-hook
		// generation must still lose its feedback entry.
		cleaned := setuptext.RemoveFeedbackHook(before)
		if cleaned == nil && before != nil {
			return nil, ""
		}
		cleaned = removeSohoHookText(cleaned, "Stop", recognizedSohoCommands("Stop"))
		if cleaned == nil && before != nil {
			return nil, ""
		}
		return cleaned, claudeLocalHooksNote
	}
	// Preserve the shared value of each locally managed event; merge the
	// missing events as usual so a partial local installation remains useful.
	parsed, _ := jsonjs.Parse([]byte(*merged))
	doc := parsed.(*jsonjs.Object)
	hooksValue, _ := doc.Get("hooks")
	hooks := hooksValue.(*jsonjs.Object)
	var oldHooks *jsonjs.Object
	if before != nil {
		original, _ := jsonjs.Parse([]byte(*before))
		if oldDoc, ok := original.(*jsonjs.Object); ok {
			value, _ := oldDoc.Get("hooks")
			oldHooks, _ = value.(*jsonjs.Object)
		}
	}
	for i, event := range claudeHookEvents {
		if localMask&(1<<i) == 0 {
			continue
		}
		if oldHooks != nil {
			if value, exists := oldHooks.Get(event); exists {
				hooks.Set(event, value)
				continue
			}
		}
		hooks.Delete(event)
	}
	text := jsonjs.StringifyIndent(doc, 2) + "\n"
	if localMask != 0 {
		updated := removeSohoHookText(&text, "Stop", recognizedSohoCommands("Stop"))
		if updated == nil {
			return nil, ""
		}
		text = *updated
	}
	return &text, claudeLocalHooksNote
}

// localStopHookResult computes the Stop-only merge for an existing local
// split. A local file with no recognized soho event is not a split and is
// left alone; plain setup then writes the normal shared hooks instead.
func localStopHookResult(root string, plan, guard bool) (before, after *string, split bool) {
	file := claudeSettingsPath(root, true)
	before = readOrRefuse(file, plan)
	if before == nil || claudeHookMask(before) == 0 {
		return nil, nil, false
	}
	if guard {
		after = setuptext.SettingsHookStopGuardedResult(before)
	} else {
		after = setuptext.SettingsHookStopResult(before)
	}
	if after == nil {
		if plan {
			platform.DieFriction("setup --plan: could not merge hooks into "+file+" (setup would refuse it and leave the file untouched)", 4)
		} else {
			platform.DieFriction("could not merge Stop hook into "+file, 4)
		}
		return nil, nil, false
	}
	return before, after, true
}

// HookFileAction is what a hooks refresh does to one managed file, per the
// hooks writer's own decision.
type HookFileAction uint8

const (
	// HookFileWrites: the refresh creates the file or rewrites it.
	HookFileWrites HookFileAction = iota
	// HookFileUnchanged: the file already carries the current text (or the
	// writer's own warning leaves an unmarked pi extension untouched).
	HookFileUnchanged
	// HookFileSkipped: --local leaves the tracked (or unresolvably tracked)
	// file exactly as it is and prints its note.
	HookFileSkipped
	// HookFileRefused: the file cannot be read or merged, and the refresh
	// refuses it (or warns) and leaves it untouched; Reason names why.
	HookFileRefused
)

// HookFileDecision is the hooks writer's per-file decision for one managed
// file, answered without writing, refusing or printing anything.
type HookFileDecision struct {
	// Rel is the project-relative slash path the writer manages.
	Rel string
	// File is the absolute path of the managed file.
	File string
	// Action is the writer's decision for the file.
	Action HookFileAction
	// Reason is the writer's own refusal reason for a Refused decision, or
	// the skip note without its trailing newline for a Skipped decision;
	// empty for the other actions.
	Reason string
}

// PreviewHooks answers, with no write, no refusal and no printed line, the
// question the plan, the apply table and doctor ask: what would a hooks
// refresh do to each managed file. The decisions cover the selected Claude
// settings file, .codex/hooks.json and .pi/extensions/soho-inbound.ts, plus
// the canonical local Stop decision, in that order, and they are the writer's
// own decisions, not a re-derivation:
// the same merges a no-migration refresh performs (never guarded), the same
// tracking skip --local performs (wouldSkipLocalChange, over the same cache
// the invocation carries), the same unmarked-pi leave-alone, and the same
// unreadable/unpaired refusals the row has always named. A merge-unreadable
// file keeps the row's refusal even where a tracked local file would first
// hit the writer's skip note: the refusal claims no write, exactly as the
// rows did before this function existed.
func PreviewHooks(env platform.Env, root string, local bool, cache *SetupTracking) []HookFileDecision {
	decisions := []HookFileDecision{
		previewHooksSettings(root, local, env, cache),
		previewHooksCodex(root, local, env, cache),
		previewHooksPi(root, local, env, cache),
	}
	if !local {
		decisions = append(decisions, previewLocalStopHookDecision(root))
	}
	return decisions
}

// previewLocalStopHookDecision reports the canonical local Stop-only write
// separately from the selected shared settings file.
func previewLocalStopHookDecision(root string) HookFileDecision {
	file := claudeSettingsPath(root, true)
	refused := func(reason string) HookFileDecision {
		return HookFileDecision{Rel: claudeLocalHookRel, File: file, Action: HookFileRefused, Reason: reason}
	}
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return HookFileDecision{Rel: claudeLocalHookRel, File: file, Action: HookFileUnchanged}
		}
		return refused("could not read " + file + ": " + err.Error())
	}
	before := &raw
	if claudeHookMask(before) == 0 {
		return HookFileDecision{Rel: claudeLocalHookRel, File: file, Action: HookFileUnchanged}
	}
	after := setuptext.SettingsHookStopResult(before)
	if after == nil {
		return refused("the hooks file is unreadable or unpaired: " + file)
	}
	if *before != *after {
		return HookFileDecision{Rel: claudeLocalHookRel, File: file, Action: HookFileWrites}
	}
	return HookFileDecision{Rel: claudeLocalHookRel, File: file, Action: HookFileUnchanged}
}

// previewHooksSettings is the writer's decision for the selected Claude
// settings file. Local mode uses the same setuptext merge the local writer
// performs; canonical mode uses canonicalClaudeHooks, including the split
// that keeps locally managed events out of the shared file. A missing file
// is one the refresh creates, so it counts as a write. A file that cannot
// be read or merged is refused with the writer's own reason.
func previewHooksSettings(root string, local bool, env platform.Env, cache *SetupTracking) HookFileDecision {
	rel := ".claude/settings.json"
	if local {
		rel = claudeLocalHookRel
	}
	file := filepath.Join(root, filepath.FromSlash(rel))
	refused := func(reason string) HookFileDecision {
		return HookFileDecision{Rel: rel, File: file, Action: HookFileRefused, Reason: reason}
	}
	var before *string
	raw, err := platform.ReadTextFile(file)
	if err == nil {
		before = &raw
	} else if !os.IsNotExist(err) {
		return refused("could not read " + file + ": " + err.Error())
	}
	if local {
		merged := setuptext.SettingsHooksResult(before)
		if merged == nil {
			return refused("the hooks file is unreadable or unpaired: " + file)
		}
		if skip, note := wouldSkipLocalChange(root, rel, env, before, merged, cache); skip {
			return HookFileDecision{Rel: rel, File: file, Action: HookFileSkipped, Reason: strings.TrimSuffix(note, "\n")}
		}
		if before == nil || *merged != *before {
			return HookFileDecision{Rel: rel, File: file, Action: HookFileWrites}
		}
		return HookFileDecision{Rel: rel, File: file, Action: HookFileUnchanged}
	}
	// Canonical mode reads the local settings file too; a file that cannot
	// be read is one the writer's readOrRefuse refuses, so the preview
	// refuses it without running canonicalClaudeHooks into that refusal.
	localFile := claudeSettingsPath(root, true)
	if _, err := platform.ReadTextFile(localFile); err != nil && !os.IsNotExist(err) {
		return refused("could not read " + localFile + ": " + err.Error())
	}
	after, note := canonicalClaudeHooks(root, before, true)
	if after == nil {
		if before == nil && note != "" {
			return HookFileDecision{Rel: rel, File: file, Action: HookFileUnchanged}
		}
		return refused("the hooks file is unreadable or unpaired: " + file)
	}
	// The writer writes exactly when the canonical result is text that
	// differs from the file as it stands; a note with no change (the local
	// hooks stay where they are, or a duplicate needs manual repair) is a
	// refresh that changes nothing.
	if before == nil || *after != *before {
		return HookFileDecision{Rel: rel, File: file, Action: HookFileWrites}
	}
	return HookFileDecision{Rel: rel, File: file, Action: HookFileUnchanged}
}

// previewHooksCodex is the writer's decision for .codex/hooks.json: the
// same CodexHooksResult merge, the same tracking skip in local mode, and
// the same missing-or-changed write.
func previewHooksCodex(root string, local bool, env platform.Env, cache *SetupTracking) HookFileDecision {
	file := filepath.Join(root, filepath.FromSlash(codexHookRel))
	decision := HookFileDecision{Rel: codexHookRel, File: file}
	var content *string
	raw, err := platform.ReadTextFile(file)
	if err == nil {
		content = &raw
	} else if !os.IsNotExist(err) {
		decision.Action = HookFileRefused
		decision.Reason = err.Error()
		return decision
	}
	merged := setuptext.CodexHooksResult(content)
	if merged == nil {
		decision.Action = HookFileRefused
		decision.Reason = "the hooks file is unreadable or unpaired: " + file
		return decision
	}
	if local {
		if skip, note := wouldSkipLocalChange(root, codexHookRel, env, content, merged, cache); skip {
			decision.Action = HookFileSkipped
			decision.Reason = strings.TrimSuffix(note, "\n")
			return decision
		}
	}
	if content == nil || *merged != *content {
		decision.Action = HookFileWrites
	} else {
		decision.Action = HookFileUnchanged
	}
	return decision
}

// previewHooksPi is the writer's decision for .pi/extensions/soho-inbound.ts:
// an unmarked extension is left untouched by the writer's own warning, and
// a marked one goes through the same tracking skip and the same
// missing-or-changed write.
func previewHooksPi(root string, local bool, env platform.Env, cache *SetupTracking) HookFileDecision {
	file := filepath.Join(root, filepath.FromSlash(piInboundRel))
	decision := HookFileDecision{Rel: piInboundRel, File: file}
	var content *string
	raw, err := platform.ReadTextFile(file)
	if err == nil {
		content = &raw
	} else if !os.IsNotExist(err) {
		decision.Action = HookFileRefused
		decision.Reason = err.Error()
		return decision
	}
	next := setuptext.PiInboundResult(content)
	if next == nil {
		// An unmarked extension carries no soho marker: the writer warns and
		// leaves it untouched, so the refresh changes nothing about it.
		decision.Action = HookFileUnchanged
		return decision
	}
	if local {
		if skip, note := wouldSkipLocalChange(root, piInboundRel, env, content, next, cache); skip {
			decision.Action = HookFileSkipped
			decision.Reason = strings.TrimSuffix(note, "\n")
			return decision
		}
	}
	if content == nil || *next != *content {
		decision.Action = HookFileWrites
	} else {
		decision.Action = HookFileUnchanged
	}
	return decision
}

// Reuse the merge's exact ownership recognition: its last row is the newly
// generated hook, and every preceding row is a preserved foreign entry.
func sharedHooksMigration(root string) (string, *string) {
	file := claudeSettingsPath(root, false)
	before, err := platform.ReadTextFile(file)
	if err != nil {
		return file, nil
	}
	merged := setuptext.SettingsHooksResult(&before)
	if merged == nil {
		return file, nil
	}
	original, _ := jsonjs.Parse([]byte(before))
	parsed, _ := jsonjs.Parse([]byte(*merged))
	document := parsed.(*jsonjs.Object)
	originalDoc, ok := original.(*jsonjs.Object)
	if !ok {
		return file, nil
	}
	originalHooks, _ := originalDoc.Get("hooks")
	oldHooks, ok := originalHooks.(*jsonjs.Object)
	if !ok {
		return file, nil
	}
	value, _ := document.Get("hooks")
	hooks := value.(*jsonjs.Object)
	changed := false
	for _, event := range claudeMigrationHookEvents {
		old, exists := oldHooks.Get(event)
		oldRows, _ := old.([]any)
		known := recognizedSohoCommands(event)
		if !exists || !rowsContainSoho(oldRows, known) {
			// The shared file carries no soho command for this event: the
			// merge's appended row must not land in it; keep the file's own
			// value (or the absence of it).
			if exists {
				hooks.Set(event, old)
			} else {
				hooks.Delete(event)
			}
			continue
		}
		// Compare by content, not by row count: a mixed row survives the
		// merge with only its foreign entries, so the count no longer tells
		// whether the shared file still carries soho commands.
		changed = true
		target := rowsWithoutSoho(oldRows, known)
		if len(target) > 0 {
			hooks.Set(event, target)
		} else {
			hooks.Delete(event)
		}
	}
	if !changed {
		return file, nil
	}
	if len(hooks.Keys()) == 0 {
		document.Delete("hooks")
	}
	after := jsonjs.StringifyIndent(document, 2) + "\n"
	return file, &after
}

func printSharedHooksDestinationSkipped(root string, env platform.Env, cache *setupTracking) {
	if _, after := sharedHooksMigration(root); after != nil {
		reason := "its tracking status could not be determined"
		if cache.status(root, claudeLocalHookRel, env) == trackingTracked {
			reason = "it is tracked"
		}
		fmt.Fprintf(platform.Stdout, "shared .claude/settings.json keeps its soho hooks because the local destination was left untouched: %s\n", reason)
	}
}

func migrateSharedHooks(root string, env platform.Env, cache *setupTracking) {
	file, after := sharedHooksMigration(root)
	if after == nil {
		return
	}
	if warning := sharedHooksTrackingWarning(cache.status(root, ".claude/settings.json", env)); warning != "" {
		core.Warn(warning, "", "setup")
		return
	}
	if sharedHooksMigrationEmpties(after) {
		// Only soho hooks were in the untracked shared file: remove it rather
		// than leave an empty {} behind (SOH-290).
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			platform.DieFriction("could not remove "+file, 4)
		}
		return
	}
	if err := platform.AtomicWrite(file, *after); err != nil {
		platform.DieFriction("could not migrate hooks from "+file, 4)
	}
}

// sharedHooksMigrationEmpties reports whether the migrated shared settings
// hold nothing at all once the soho hooks are gone.
func sharedHooksMigrationEmpties(after *string) bool {
	return after != nil && strings.TrimSpace(*after) == "{}"
}

func sharedHooksTrackingWarning(status fileTracking) string {
	if status == trackingUntracked {
		return ""
	}
	warning := "shared .claude/settings.json still holds soho hooks; once .claude/settings.local.json holds the soho hooks (setup --local writes them there), remove them from .claude/settings.json"
	if status == trackingUnknown {
		warning += "; tracking status could not be determined; file left untouched"
	}
	return warning
}

// recognizedSohoCommands is the exact-command recognition of the generated
// hook of an event plus the previous/legacy migration commands, the same
// set the merge recognizes when it removes soho entries.
func recognizedSohoCommands(event string) []string {
	switch event {
	case "UserPromptSubmit":
		return []string{setuptext.SetupHookReminder(), setuptext.GuardedHookReminder(), setuptext.PreviousHookReminder(), setuptext.LegacyHookReminder()}
	case "SessionStart":
		return []string{setuptext.SetupHookDoctor(), setuptext.GuardedHookDoctor(), setuptext.PreviousHookDoctor(), setuptext.LegacyHookDoctor()}
	case "Stop":
		return []string{setuptext.SetupHookStop(), setuptext.GuardedHookStop()}
	case "PostToolUse":
		return []string{setuptext.SetupHookFeedback(), setuptext.GuardedHookFeedback()}
	}
	return nil
}

// removeSohoHookText removes only the recognized soho command from one
// event, preserving every foreign row and all other settings.
func removeSohoHookText(content *string, event string, known []string) *string {
	if content == nil {
		return nil
	}
	parsed, err := jsonjs.Parse([]byte(*content))
	if err != nil {
		return nil
	}
	document, ok := parsed.(*jsonjs.Object)
	if !ok {
		return nil
	}
	value, _ := document.Get("hooks")
	if value == nil {
		return content
	}
	hooks, ok := value.(*jsonjs.Object)
	if !ok {
		return nil
	}
	rowsValue, exists := hooks.Get(event)
	if !exists {
		return content
	}
	rows, ok := rowsValue.([]any)
	if !ok {
		// A non-list event is a merge refusal. Callers turn the nil result
		// into the setup friction error instead of dereferencing it.
		return nil
	}
	if !rowsContainSoho(rows, known) {
		return content
	}
	kept := rowsWithoutSoho(rows, known)
	if len(kept) == 0 {
		hooks.Delete(event)
	} else {
		hooks.Set(event, kept)
	}
	text := jsonjs.StringifyIndent(document, 2) + "\n"
	return &text
}

// rowsContainSoho reports whether any row of the event still carries a
// soho-recognized command entry (exact command match only).
func rowsContainSoho(rows []any, known []string) bool {
	for _, row := range rows {
		object, ok := row.(*jsonjs.Object)
		if !ok {
			continue
		}
		hooksValue, hasHooks := object.Get("hooks")
		if !hasHooks || hooksValue == nil || isFalseValue(hooksValue) {
			continue
		}
		list, ok := hooksValue.([]any)
		if !ok {
			continue
		}
		for _, hook := range list {
			hookObject, ok := hook.(*jsonjs.Object)
			if !ok {
				continue
			}
			commandValue, _ := hookObject.Get("command")
			if commandValue == nil || isFalseValue(commandValue) || jsonjs.IsUndefined(commandValue) {
				continue
			}
			commandText, ok := commandValue.(string)
			if !ok {
				continue
			}
			for _, k := range known {
				if setuptext.HookCommandMatches(commandText, k) {
					return true
				}
			}
		}
	}
	return false
}

// rowsWithoutSoho returns the event's rows with the soho-recognized entries
// removed from each row: a row that had soho commands among others keeps its
// foreign entries, its other members and its place; a row that only had soho
// commands leaves. The original rows are not mutated.
func rowsWithoutSoho(rows []any, known []string) []any {
	if rows == nil {
		return nil
	}
	kept := make([]any, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			kept = append(kept, row)
			continue
		}
		object, ok := row.(*jsonjs.Object)
		if !ok {
			kept = append(kept, row)
			continue
		}
		hooksValue, hasHooks := object.Get("hooks")
		if !hasHooks || hooksValue == nil || isFalseValue(hooksValue) {
			kept = append(kept, row)
			continue
		}
		list, ok := hooksValue.([]any)
		if !ok {
			kept = append(kept, row)
			continue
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
			if commandValue == nil || isFalseValue(commandValue) || jsonjs.IsUndefined(commandValue) {
				filtered = append(filtered, hook)
				continue
			}
			commandText, ok := commandValue.(string)
			if !ok {
				// A non-text command: the merge already refused the file,
				// so this row is kept unstrippable.
				filtered = append(filtered, hook)
				continue
			}
			matched := false
			for _, k := range known {
				if setuptext.HookCommandMatches(commandText, k) {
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
		if !changed {
			kept = append(kept, row)
			continue
		}
		if len(filtered) == 0 {
			continue
		}
		// Rebuild the row with its key order; the original stays as it was.
		clone := jsonjs.O()
		for _, key := range object.Keys() {
			v, _ := object.Get(key)
			if key == "hooks" {
				v = filtered
			}
			clone.Set(key, v)
		}
		kept = append(kept, clone)
	}
	return kept
}

func isFalseValue(value any) bool {
	b, ok := value.(bool)
	return ok && !b
}
