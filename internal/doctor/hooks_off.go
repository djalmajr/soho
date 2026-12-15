package doctor

import (
	"fmt"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// hooksOffWarnings is the SOH-633 doctor check. It warns when a
// worker.hooks_off (or role.<role>.hooks_off) value is not one of
// checklist, feedback or all — config set refuses those, but a hand-edited
// file can still carry one — and when the checklist hook is turned off for
// an edit role, whose spawns the checklist guard exists to protect. The
// caller wires each line through its Warning sink.
//
// Stored keys are normalized by the loader ("." and "-" become "_"), so
// every lookup and scan here uses the stored spelling
// (worker_hooks_off, role_<role>_hooks_off); warnings print the dotted
// spelling the user writes in the file.
func hooksOffWarnings(ctx *core.Config, env platform.Env) []string {
	var warnings []string
	if value := core.Cfg(ctx, "worker_hooks_off", "", env); value != "" && !core.HooksOffValueOk(value) {
		warnings = append(warnings, fmt.Sprintf("worker.hooks_off=%q is invalid; use checklist, feedback or all (the worker inherits hooks as configured otherwise)", value))
	}
	if ctx != nil {
		keySet := make(map[string]bool)
		for key := range ctx.Entries {
			if strings.HasPrefix(key, "role_") && strings.HasSuffix(key, "_hooks_off") {
				keySet[key] = true
			}
		}
		// A role override that exists only in the environment has no file
		// entry to scan; collect it the way core kindEntries does, so the
		// warning follows the effective value either way (F2).
		for name := range env {
			if strings.HasPrefix(name, "SOHO_ROLE_") && strings.HasSuffix(name, "_HOOKS_OFF") {
				keySet[strings.ToLower(core.NormalizeKey(strings.TrimPrefix(name, "SOHO_")))] = true
			}
		}
		var keys []string
		for key := range keySet {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if value := core.Cfg(ctx, key, "", env); value != "" && !core.HooksOffValueOk(value) {
				shown := "role." + strings.TrimSuffix(strings.TrimPrefix(key, "role_"), "_hooks_off") + ".hooks_off"
				warnings = append(warnings, fmt.Sprintf("%s=%q is invalid; use checklist, feedback or all (the worker inherits hooks as configured otherwise)", shown, value))
			}
		}
	}
	for _, role := range strings.Fields(core.EditRoles) {
		if value := core.WorkerHooksOff(ctx, role, env); value == "checklist" || value == "all" {
			warnings = append(warnings, fmt.Sprintf("worker.hooks_off=%s turns the checklist hook off for edit role '%s'; its spawns lose the checklist guard", value, role))
		}
	}
	return warnings
}
