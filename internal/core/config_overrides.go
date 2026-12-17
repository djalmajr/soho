package core

import (
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/jsonjs"
)

// ConfigOverride is one project-layer configuration key of the SOH-780
// override families that the user layer also sets: the project value hides
// the user value. The families are the ones the card's warning covers —
// lanes, lane.*, role.*.model|kind|effort, effort.* and panes — so a secret
// in a project key outside the families is never named.
type ConfigOverride struct {
	Key     string // normalized config key
	Project string // the project-layer value hiding the user value
	User    string // the user-layer value the project hides
	File    string // the project configuration file setting the key
}

// roleOverrideKeyRE matches the normalized role.<name>.model|kind|effort
// keys: NormalizeKey turns dots and dashes into underscores, so the family
// matches on the normalized spelling. The attribute list is the card's
// (model, kind, effort); lane attributes such as models or approvals and
// the other role attributes stay out.
var roleOverrideKeyRE = regexp.MustCompile(`^role_[a-zA-Z][a-zA-Z0-9_]*_(?:model|kind|effort)$`)

// configOverrideFamily reports whether a normalized config key belongs to
// one of the SOH-780 override families: lanes and panes exactly, lane.* and
// effort.* by prefix, and role.<name>.model|kind|effort by shape. The
// quiet-switch key config_override_warnings is not a family member: this
// stage reports the data, and the warn-versus-quiet switch is the doctor's.
func configOverrideFamily(key string) bool {
	switch key {
	case "lanes", "panes":
		return true
	}
	if strings.HasPrefix(key, "lane_") || strings.HasPrefix(key, "effort_") {
		return true
	}
	return roleOverrideKeyRE.MatchString(key)
}

// ProjectHidesUser returns one entry per project-layer key of the override
// families that the user layer also sets, so a consumer can name each key
// and the user value it hides. The result is empty when nothing is hidden.
// The project layers are read in layer order and a key's first project layer
// supplies it in file order (a later project layer that repeats the key
// updates the value in place, the effective one); the user value is the last
// user-layer setting of the key. The defaults, session and environment
// layers never hide a user value and are not compared. A config without
// layers (a hand-built context) hides nothing: there is no user layer to
// compare against.
func ProjectHidesUser(ctx *Config) []ConfigOverride {
	overrides := make([]ConfigOverride, 0)
	if ctx == nil {
		return overrides
	}
	userValues := make(map[string]string)
	for _, layer := range ctx.Layers {
		if layer.Source != "user" {
			continue
		}
		for key, entry := range layer.Entries {
			userValues[key] = entry.Value
		}
	}
	if len(userValues) == 0 {
		return overrides
	}
	at := make(map[string]int)
	for _, layer := range ctx.Layers {
		if layer.Source != "project" {
			continue
		}
		for _, raw := range layer.OriginalKeys {
			key := NormalizeKey(raw)
			if key == "" || !configOverrideFamily(key) {
				continue
			}
			userValue, hidden := userValues[key]
			if !hidden {
				continue
			}
			entry, ok := layer.Entries[key]
			if !ok {
				continue
			}
			override := ConfigOverride{Key: key, Project: entry.Value, User: userValue, File: layer.File}
			if pos, seen := at[key]; seen {
				overrides[pos] = override
				continue
			}
			at[key] = len(overrides)
			overrides = append(overrides, override)
		}
	}
	return overrides
}

// configOverridesJSON projects the hidden-user overrides as the additive
// roles JSON field: one object per override naming the key, the hiding
// project value, the hidden user value and the project file, in that key
// order. An empty list serializes as [].
func configOverridesJSON(ctx *Config) []any {
	hidden := ProjectHidesUser(ctx)
	entries := make([]any, 0, len(hidden))
	for _, override := range hidden {
		entries = append(entries, jsonjs.O(
			"key", override.Key,
			"project", override.Project,
			"user", override.User,
			"file", override.File,
		))
	}
	return entries
}
