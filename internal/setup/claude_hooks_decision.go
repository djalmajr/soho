package setup

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// ClaudeHooksDecision is the complete, side-effect-free decision for the two
// Claude settings files. Each file decision carries the text and the changes
// needed by the writer and by every preview; no caller has to repeat a merge.
type ClaudeHooksDecision struct {
	Shared HookFileDecision
	Local  HookFileDecision
}

// DecideClaudeHooks reads both Claude files and decides what a hooks refresh
// would do. It never writes, prints, or exits. The tracking cache is used only
// for the --local skip decision, just as it is for the other managed hook
// files.
func DecideClaudeHooks(root string, local, guard bool, env platform.Env, cache *SetupTracking, migrate ...bool) ClaudeHooksDecision {
	sharedFile := claudeSettingsPath(root, false)
	localFile := claudeSettingsPath(root, true)
	sharedBefore, sharedReadReason := readClaudeHookDecisionFile(sharedFile)
	localBefore, localReadReason := readClaudeHookDecisionFile(localFile)
	// One file under both names (a symlink from one to the other, or both to a
	// third file) has no split: the second write would undo the first. Only the
	// name that this mode manages counts, and the other one is left out.
	if sameClaudeHookFile(sharedFile, localFile) {
		if local {
			sharedBefore, sharedReadReason = nil, ""
		} else {
			localBefore, localReadReason = nil, ""
		}
	}
	decision := ClaudeHooksDecision{
		Shared: newClaudeHookFileDecision(".claude/settings.json", sharedFile, sharedBefore, sharedReadReason),
		Local:  newClaudeHookFileDecision(claudeLocalHookRel, localFile, localBefore, localReadReason),
	}
	if local {
		migrateShared := true
		if len(migrate) > 0 {
			migrateShared = migrate[0]
		}
		return decideLocalClaudeHooks(decision, root, guard, env, cache, migrateShared)
	}
	return decideCanonicalClaudeHooks(decision, sharedBefore, localBefore, guard)
}

func sameClaudeHookFile(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func readClaudeHookDecisionFile(file string) (*string, string) {
	raw, err := platform.ReadTextFile(file)
	if err == nil {
		return &raw, ""
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}
	reason := err.Error()
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		reason = pathErr.Err.Error()
	}
	return nil, "could not read " + file + ": " + reason
}

func newClaudeHookFileDecision(rel, file string, before *string, readReason string) HookFileDecision {
	decision := HookFileDecision{Rel: rel, File: file, Before: before, After: before, Action: HookFileUnchanged}
	if readReason != "" {
		decision.Action = HookFileRefused
		decision.Reason = readReason
		decision.ReadFailure = true
	}
	return decision
}

// decideCanonicalClaudeHooks applies the canonical shared merge and the
// separate local Stop merge. A local read/merge refusal prevents the shared
// write; the shared file's own refusal remains the shared refusal.
func decideCanonicalClaudeHooks(decision ClaudeHooksDecision, sharedBefore, localBefore *string, guard bool) ClaudeHooksDecision {
	shared := &decision.Shared
	local := &decision.Local
	if shared.Action == HookFileRefused {
		return decision
	}
	if local.Action == HookFileRefused {
		// The writer refuses before writing either file. The shared decision
		// still says "unchanged" here, so no preview claims a write.
		return decision
	}
	after, note := claudeCanonicalMerge(sharedBefore, localBefore, guard)
	if after == nil && sharedBefore == nil && note != "" {
		// A missing shared file with a complete local split has no shared
		// text to create; this is the writer's unchanged result, not a refusal.
		shared.Action = HookFileUnchanged
		shared.After = nil
		shared.Note = note
	} else if after == nil {
		shared.Action = HookFileRefused
		shared.Reason = "the hooks file is unreadable or unpaired: " + shared.File
		return decision
	} else {
		setClaudeHookChange(&decision.Shared, sharedBefore, after, note)
	}
	// A split can leave no soho event in the shared file. If neither side has
	// one, there is no removal to perform and no file to create or rewrite.
	if !decision.Shared.FeedbackRemoved && claudeHookMask(sharedBefore) == 0 && len(hookEventKeys(after)) == 0 {
		keepClaudeHookFile(shared)
	}
	// The local Stop merge is independent of the shared merge. The writer
	// checks its refusal before performing either write, so a refusal here
	// also keeps the shared file, as a local read refusal does above.
	stopAfter, split := claudeLocalStopMerge(localBefore, guard)
	if split && stopAfter == nil {
		local.Action = HookFileRefused
		local.Reason = "the hooks file is unreadable or unpaired: " + local.File
		local.After = local.Before
		keepClaudeHookFile(shared)
		return decision
	}
	if split {
		setClaudeHookChange(local, localBefore, stopAfter, "")
	} else {
		local.Action = HookFileUnchanged
		local.After = local.Before
	}
	return decision
}

// keepClaudeHookFile turns a decision into "the file stays as it is": no write,
// no event inventory and no removal. Any note stays with the decision.
func keepClaudeHookFile(decision *HookFileDecision) {
	decision.Action = HookFileUnchanged
	decision.After = decision.Before
	decision.EventNames = nil
	decision.EventKeys = nil
	decision.EventsAdded = nil
	decision.EventsRemoved = nil
	decision.FeedbackRemoved = false
	decision.FeedbackOnly = false
	decision.SohoHooksRemoved = false
	decision.Remove = false
}

// claudeCanonicalMerge computes the canonical shared merge without reading a
// file or having any process or output side effect.
func claudeCanonicalMerge(before, local *string, guard bool) (after *string, note string) {
	merged := setuptext.SettingsHooksResult(before)
	if guard {
		merged = setuptext.SettingsHooksGuardedResult(before)
	}
	if merged == nil {
		return nil, ""
	}
	localMask := claudeHookMask(local)
	if localMask == 0 {
		return merged, ""
	}
	overlap := localMask & claudeHookMask(before)
	if overlap != 0 {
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
	if localMask == claudeHookMaskFull() {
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
	document, hooks, ok := rawSettingsHooks(*merged)
	if !ok {
		return nil, ""
	}
	var oldHooks setuptext.RawObject
	if before != nil {
		_, oldHooks, _ = rawSettingsHooks(*before)
	}
	for i, event := range claudeHookEvents {
		if localMask&(1<<i) == 0 {
			continue
		}
		if value, exists := oldHooks.Get(event); exists {
			hooks.Set(event, value)
			continue
		}
		hooks.Delete(event)
	}
	document.Set("hooks", hooks.Encode())
	text, ok := setuptext.RenderRawDocument(document)
	if !ok {
		return nil, ""
	}
	if localMask != 0 {
		updated := removeSohoHookText(&text, "Stop", recognizedSohoCommands("Stop"))
		if updated == nil {
			return nil, ""
		}
		text = *updated
	}
	return &text, claudeLocalHooksNote
}

func claudeLocalStopMerge(before *string, guard bool) (*string, bool) {
	if before == nil || claudeHookMask(before) == 0 {
		return nil, false
	}
	if guard {
		return setuptext.SettingsHookStopGuardedResult(before), true
	}
	return setuptext.SettingsHookStopResult(before), true
}

func decideLocalClaudeHooks(decision ClaudeHooksDecision, root string, guard bool, env platform.Env, cache *SetupTracking, migrate bool) ClaudeHooksDecision {
	shared := &decision.Shared
	local := &decision.Local
	if shared.Action == HookFileRefused {
		// Local setup's shared migration has always ignored an unreadable or
		// unmergeable shared file; it never overwrites that user file.
		shared.Action = HookFileUnchanged
		shared.Reason = ""
		shared.ReadFailure = false
		shared.After = shared.Before
	}
	if local.Action == HookFileRefused {
		shared.Action = HookFileUnchanged
		shared.After = shared.Before
		return decision
	}
	merged := setuptext.SettingsHooksResult(local.Before)
	if guard {
		merged = setuptext.SettingsHooksGuardedResult(local.Before)
	}
	if merged == nil {
		if skip, note := wouldSkipLocalChange(root, claudeLocalHookRel, env, local.Before, nil, cache); skip {
			local.Action = HookFileSkipped
			local.After = local.Before
			local.Reason = strings.TrimSuffix(note, "\n")
		} else {
			local.Action = HookFileRefused
			local.Reason = "the hooks file is unreadable or unpaired: " + local.File
			shared.Action = HookFileUnchanged
			shared.After = shared.Before
			return decision
		}
	} else if skip, note := wouldSkipLocalChange(root, claudeLocalHookRel, env, local.Before, merged, cache); skip {
		local.Action = HookFileSkipped
		local.After = local.Before
		local.Reason = strings.TrimSuffix(note, "\n")
	} else {
		setClaudeHookChange(local, local.Before, merged, "")
	}
	// Compute the shared migration even for a skipped local destination: its
	// preservation note depends on whether that migration would have run.
	var migrated *string
	if migrate && shared.Before != nil {
		migrated = sharedClaudeHooksMigrationResult(shared.Before)
	}
	if local.Action == HookFileSkipped {
		shared.Action = HookFileUnchanged
		shared.After = shared.Before
		if migrated != nil {
			reason := "its tracking status could not be determined"
			if cache.status(root, claudeLocalHookRel, env) == trackingTracked {
				reason = "it is tracked"
			}
			shared.DestinationSkipNote = "shared .claude/settings.json keeps its soho hooks because the local destination was left untouched: " + reason + "\n"
		}
		return decision
	}
	if !migrate || migrated == nil {
		shared.Action = HookFileUnchanged
		shared.After = shared.Before
		return decision
	}
	warning := sharedHooksTrackingWarning(cache.status(root, ".claude/settings.json", env))
	if warning != "" {
		shared.Action = HookFileUnchanged
		shared.After = shared.Before
		shared.Note = warning
		return decision
	}
	setClaudeHookChange(shared, shared.Before, migrated, "")
	if strings.TrimSpace(*migrated) == "{}" {
		shared.Action = HookFileWrites
		shared.Remove = true
		shared.After = nil
	}
	return decision
}

// setClaudeHookChange records the text and the change inventory for one file.
func setClaudeHookChange(decision *HookFileDecision, before, after *string, note string) {
	decision.Before = before
	decision.After = after
	decision.Note = note
	decision.EventNames = hookEventNames(after)
	decision.EventKeys = hookEventKeys(after)
	beforeMask, afterMask := claudeHookMask(before), claudeHookMask(after)
	decision.EventsAdded = claudeHookEventNames(afterMask &^ beforeMask)
	decision.EventsRemoved = claudeHookEventNames(beforeMask &^ afterMask)
	decision.FeedbackRemoved = setuptext.FeedbackHookPresent(before) && !setuptext.FeedbackHookPresent(after)
	decision.FeedbackOnly = feedbackRemovalOnly(before, after)
	decision.SohoHooksRemoved = len(decision.EventsRemoved) > 0 || decision.FeedbackRemoved
	if before == nil && after != nil || before != nil && after != nil && *before != *after {
		decision.Action = HookFileWrites
	} else {
		decision.Action = HookFileUnchanged
	}
}

func claudeHookEventNames(mask uint8) []string {
	var names []string
	for i, event := range claudeHookEvents {
		if mask&(1<<i) == 0 {
			continue
		}
		switch event {
		case "UserPromptSubmit":
			names = append(names, "UserPromptSubmit reminder")
		case "SessionStart":
			names = append(names, "SessionStart doctor")
		case "Stop":
			names = append(names, "Stop")
		}
	}
	return names
}

// sharedClaudeHooksMigrationResult is the pure form of the local-mode shared
// migration. A nil result means that there is no migration to perform.
func sharedClaudeHooksMigrationResult(before *string) *string {
	if before == nil {
		return nil
	}
	merged := setuptext.SettingsHooksResult(before)
	if merged == nil {
		return nil
	}
	document, hooks, ok := rawSettingsHooks(*merged)
	if !ok {
		return nil
	}
	_, oldHooks, ok := rawSettingsHooks(*before)
	if !ok {
		return nil
	}
	changed := false
	for _, event := range claudeMigrationHookEvents {
		old, exists := oldHooks.Get(event)
		oldValue, _ := setuptext.RawValue(old).([]any)
		known := recognizedSohoCommands(event)
		if !exists || !rowsContainSoho(oldValue, known) {
			if exists {
				hooks.Set(event, old)
			} else {
				hooks.Delete(event)
			}
			continue
		}
		changed = true
		oldRows, _ := setuptext.ParseRawArray(old)
		target := rawRowsWithoutSoho(oldRows, known)
		if len(target) > 0 {
			hooks.Set(event, setuptext.EncodeRawArray(target))
		} else {
			hooks.Delete(event)
		}
	}
	if !changed {
		return nil
	}
	if len(hooks) == 0 {
		document.Delete("hooks")
	} else {
		document.Set("hooks", hooks.Encode())
	}
	after, ok := setuptext.RenderRawDocument(document)
	if !ok {
		return nil
	}
	return &after
}

// rawSettingsHooks splits an already readable settings text into its raw
// members and those of its hooks object; it is not ok without that object.
func rawSettingsHooks(content string) (document, hooks setuptext.RawObject, ok bool) {
	if document, ok = setuptext.ParseRawObject([]byte(content)); !ok {
		return nil, nil, false
	}
	value, _ := document.Get("hooks")
	hooks, ok = setuptext.ParseRawObject(value)
	return document, hooks, ok
}
