package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// RetiredRole reports whether name is a retired role. The match is the exact
// one role resolution already uses everywhere — no case folding, no
// whitespace trimming: an alternative spelling resolves like any other
// unknown name and draws the ordinary unknown-role refusal, so this check
// adds no new normalization.
func RetiredRole(name string) bool {
	switch name {
	case "sub-orchestrator":
		return true
	default:
		return false
	}
}

// RetiredRoleMessage is the stable retirement diagnostic shared by every
// entry point that refuses a retired role: spawn, run and reopen refuse the
// new opening, and collaborate stops accepting the roster row as the
// orchestrator qualification. Callers prefix it with their own command name.
// Existing roster rows stay readable: status, collect and release keep
// working on them, so the refusal closes new openings only.
func RetiredRoleMessage(name string) string {
	return fmt.Sprintf("role '%s' is retired: the orchestrator plans and runs the team itself; existing roster rows stay readable for status, collect and release", name)
}

// retiredRoleSettingAttrs are the role.<name>.<attr> settings the config
// grammar accepts for a role key, the same set dottedKeyRE validates.
var retiredRoleSettingAttrs = []string{"kind", "model", "effort", "approvals", "mcp", "args"}

// laneOriginalSpellingRE recovers the lane spelling a config file used
// (lane.<name>.<attr>) from a normalized key's entry, the same recovery
// DottedKeyName applies to lane keys.
var laneOriginalSpellingRE = regexp.MustCompile(`^lane\.([A-Za-z0-9_-]+)\.`)

// persistedFileSource reports whether a config source is one of the
// persisted file layers (user, project, session): defaults and builtin are
// shipped layers, and env is not a file at all, so none of them is a
// persisted selection the operator can drop from a config file.
func persistedFileSource(source string) bool {
	switch source {
	case "user", "project", "session":
		return true
	default:
		return false
	}
}

// configEntriesSorted lists the config keys in a stable order, so the
// diagnostics never depend on map iteration.
func configEntriesSorted(ctx *Config) []string {
	keys := make([]string, 0, len(ctx.Entries))
	for key := range ctx.Entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// PersistedRetiredRoleKeys reports the configuration keys persisted in a
// user, project or session file that still configure the retired role: the
// role.<name>.<attr> settings (both the dotted and the underscored spelling
// normalize to the same key) and every lane.<name>.roles list that names
// the role, as dotted keys the operator can drop. Doctor warns and rewrites
// nothing; the keys stay on disk.
func PersistedRetiredRoleKeys(ctx *Config, env platform.Env) []string {
	var out []string
	for _, attr := range retiredRoleSettingAttrs {
		key := "role_sub_orchestrator_" + attr
		if persistedFileSource(CfgSource(ctx, key, env)) {
			out = append(out, "role.sub-orchestrator."+attr)
		}
	}
	for _, key := range configEntriesSorted(ctx) {
		lane, ok := laneRolesName(key, "lane_", "_roles")
		if !ok || lane == "" || !persistedFileSource(CfgSource(ctx, key, env)) {
			continue
		}
		if !slices.Contains(SplitRoles(Cfg(ctx, key, "", env)), "sub-orchestrator") {
			continue
		}
		spelling := lane
		if match := laneOriginalSpellingRE.FindStringSubmatch(ctx.Entries[key].Original); match != nil {
			spelling = match[1]
		}
		out = append(out, "lane."+spelling+".roles")
	}
	return out
}

// PersistedOrchestratorModelKeys reports the model.<kind>.orchestrator keys
// persisted in a user, project or session file. The orchestrator model
// position was used only by the retired role, so after the retirement no
// role reads the position; doctor warns and rewrites nothing.
func PersistedOrchestratorModelKeys(ctx *Config, env platform.Env) []string {
	var out []string
	for _, key := range configEntriesSorted(ctx) {
		parts := strings.Split(key, "_")
		if len(parts) < 3 || parts[0] != "model" || parts[len(parts)-1] != "orchestrator" {
			continue
		}
		if !persistedFileSource(CfgSource(ctx, key, env)) {
			continue
		}
		out = append(out, "model."+strings.Join(parts[1:len(parts)-1], ".")+".orchestrator")
	}
	return out
}
