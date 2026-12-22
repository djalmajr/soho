package setup

import (
	"os"
	"path/filepath"
	"strings"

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
	// Before and After are the texts used by the pure hooks decision. After
	// is nil for a missing file or a file removed by a local migration.
	Before *string
	After  *string
	// Note is a warning or split note the writer prints for this decision.
	Note string
	// EventNames is the generated event inventory after the merge. EventsAdded
	// and EventsRemoved describe the recognized soho events that change.
	EventNames       []string
	EventKeys        []string
	EventsAdded      []string
	EventsRemoved    []string
	ReadFailure      bool
	ParseFailure     bool
	FeedbackRemoved  bool
	FeedbackOnly     bool
	SohoHooksRemoved bool
	// Remove is set when a local migration removes an otherwise empty file.
	Remove bool
	// DestinationSkipNote is the shared-file preservation note used when a
	// local destination is skipped but its shared migration would have run.
	DestinationSkipNote string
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
// unreadable/unpaired refusals the row has always named. A tracked local
// file follows the writer's skip note, including when its merge is malformed.
func PreviewHooks(env platform.Env, root string, local bool, cache *SetupTracking) []HookFileDecision {
	decision := DecideClaudeHooks(root, local, false, env, cache, false)
	if !local && decision.Local.Action == HookFileRefused && decision.Shared.Action != HookFileRefused {
		decision.Shared.Action = HookFileUnchanged
		decision.Shared.After = decision.Shared.Before
		decision.Shared.EventNames = nil
		decision.Shared.EventKeys = nil
		decision.Shared.EventsAdded = nil
		decision.Shared.EventsRemoved = nil
		decision.Shared.FeedbackRemoved = false
		decision.Shared.FeedbackOnly = false
		decision.Shared.SohoHooksRemoved = false
		decision.Shared.Remove = false
	}
	decisions := []HookFileDecision{
		previewHooksCodex(root, local, env, cache),
		previewHooksPi(root, local, env, cache),
	}
	if local {
		return append([]HookFileDecision{decision.Local}, decisions...)
	}
	return []HookFileDecision{decision.Shared, decisions[0], decisions[1], decision.Local}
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
	return file, sharedClaudeHooksMigrationResult(&before)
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
	if strings.TrimSpace(*content) == "" {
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
