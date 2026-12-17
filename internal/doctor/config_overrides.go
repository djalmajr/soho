package doctor

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

// doctorConfigOverrides warns when the project configuration hides a value
// the user configured (SOH-780). For every project-layer key of the settled
// families — lanes, lane.*, role.*.model, role.*.kind, role.*.effort,
// effort.* and panes — that the user layer also sets, one line names the
// key, the project file and the hidden user value. A defaults-layer value
// never counts as hidden and a key outside the families is never printed,
// so a value of another project key cannot reach the output. The user key
// config_override_warnings=off silences these lines only; set in the project
// layer it has no effect and the doctor says so once.
func doctorConfigOverrides(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	user := configLayerBySource(ctx, "user")
	project := configLayerBySource(ctx, "project")
	if project == nil || len(project.Entries) == 0 {
		return
	}
	quiet := false
	if entry, ok := user.Entries["config_override_warnings"]; ok && entry.Value == "off" {
		quiet = true
	}
	if !quiet {
		for _, key := range configOverrideKeyOrder(project) {
			entry := project.Entries[key]
			if entry.Value == "" || !configOverrideFamilyKey(key) {
				continue
			}
			hidden, ok := user.Entries[key]
			if !ok || hidden.Value == "" {
				continue
			}
			s.Warning(fmt.Sprintf("project config %s sets %s=%s, hiding the user value %s (%s)",
				project.File, configOverrideKeyName(entry, key), entry.Value, hidden.Value, displayUserConfigFile(user.File, env)))
		}
		// The lanes=off case over the user's lane definitions: the user layer
		// hides no single lanes value, but its lane.<name>.kind keys are the
		// lanes it configured. A user lanes key goes through the family loop
		// above instead, so the two lines never double up.
		if entry, ok := project.Entries["lanes"]; ok && entry.Value == "off" {
			if hidden, ok := user.Entries["lanes"]; !ok || hidden.Value == "" {
				if lanes := configOverrideUserLaneKinds(user); len(lanes) > 0 {
					s.Warning(fmt.Sprintf("project config %s sets lanes=off, hiding the user's lanes (%s in %s)",
						project.File, strings.Join(lanes, ", "), displayUserConfigFile(user.File, env)))
				}
			}
		}
	}
	if entry, ok := project.Entries["config_override_warnings"]; ok && entry.Value != "" {
		s.Warning(fmt.Sprintf("project config %s sets config_override_warnings=%s; the key is user-only and has no effect",
			project.File, entry.Value))
	}
}

// configLayerBySource returns the first layer of the named source, or nil
// when no layer carries it.
func configLayerBySource(ctx *core.Config, source string) *core.ConfigLayer {
	if ctx == nil {
		return nil
	}
	for i := range ctx.Layers {
		if ctx.Layers[i].Source == source {
			return &ctx.Layers[i]
		}
	}
	return nil
}

// configOverrideFamilyKey reports whether a normalized config key belongs to
// a family the doctor warns about: lanes, panes, lane.*, effort.*,
// role.*.model, role.*.kind and role.*.effort. The loader stores keys
// normalized ("." and "-" become "_"), so the shapes match the stored
// spellings.
func configOverrideFamilyKey(key string) bool {
	switch {
	case key == "lanes" || key == "panes":
		return true
	case strings.HasPrefix(key, "lane_"), strings.HasPrefix(key, "effort_"):
		return true
	case strings.HasPrefix(key, "role_") &&
		(strings.HasSuffix(key, "_model") || strings.HasSuffix(key, "_kind") || strings.HasSuffix(key, "_effort")):
		return true
	}
	return false
}

// configOverrideKeyOrder lists the layer's keys that carry an entry, in the
// file's first-occurrence order; a layer without recorded original keys
// falls back to sorted normalized keys, so the output stays deterministic.
func configOverrideKeyOrder(layer *core.ConfigLayer) []string {
	keys := make([]string, 0, len(layer.Entries))
	seen := map[string]bool{}
	for _, raw := range layer.OriginalKeys {
		key := core.NormalizeKey(raw)
		if key == "" || seen[key] {
			continue
		}
		if _, ok := layer.Entries[key]; !ok {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	if len(keys) == len(layer.Entries) {
		return keys
	}
	keys = keys[:0]
	for key := range layer.Entries {
		keys = append(keys, key)
	}
	textutil.SortUTF16(keys)
	return keys
}

// configOverrideKeyName is the key's display spelling: the file's own raw
// key when the layer recorded it, else the normalized key.
func configOverrideKeyName(entry core.ConfigEntry, key string) string {
	if entry.Original != "" {
		return entry.Original
	}
	return key
}

// configOverrideUserLaneKinds lists the user layer's lane.<name>.kind
// entries as display pairs, sorted by normalized key.
func configOverrideUserLaneKinds(user *core.ConfigLayer) []string {
	pairs := make([]string, 0, len(user.Entries))
	for key, entry := range user.Entries {
		if !strings.HasPrefix(key, "lane_") || !strings.HasSuffix(key, "_kind") || entry.Value == "" {
			continue
		}
		pairs = append(pairs, configOverrideKeyName(entry, key)+"="+entry.Value)
	}
	textutil.SortUTF16(pairs)
	return pairs
}

// displayUserConfigFile shows the user configuration file home-relative
// (~/.config/soho/config on the default path), so the warning names the
// file the hidden value comes from without a machine-specific home.
func displayUserConfigFile(file string, env platform.Env) string {
	if file == "" {
		return "~/.config/soho/config"
	}
	if home := platform.HomeDir(platform.Current(), env); home != "" {
		if rel, ok := strings.CutPrefix(file, home); ok {
			rel = strings.TrimPrefix(strings.TrimPrefix(rel, `/`), `\`)
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return file
}
