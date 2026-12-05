package doctor

// The retired sub-orchestrator role was the only reader of the
// model.<kind>.orchestrator position (core.PersistedOrchestratorModelKeys
// names the persisted keys and doctor warns about them). doctor --fix drops
// those keys here, the way the preset repair drops role.planner.*: a
// custom-group file leaves them in place, unchanged, like everything else.

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorDropRetiredModelKeys removes every model.<kind>.orchestrator line
// from dest — the dotted, dashed and underscored spellings alike, the same
// key shape PersistedOrchestratorModelKeys reports — and returns one notice
// per dropped key. The rest of the file stays byte for byte: comments, other
// keys and their values are kept as written, and the file keeps its own
// trailing newline. A file without the keys is not rewritten.
func doctorDropRetiredModelKeys(dest string) []string {
	raw, err := platform.ReadTextFile(dest)
	if err != nil {
		return nil
	}
	lines := strings.Split(raw, "\n")
	kept := make([]string, 0, len(lines))
	var notices []string
	for _, line := range lines {
		key, value, ok := configLineKeyValue(line)
		if !ok || !retiredOrchestratorModelKey(key) {
			kept = append(kept, line)
			continue
		}
		notices = append(notices, fmt.Sprintf("removed %s=%s (the orchestrator model position belonged to the retired role 'sub-orchestrator')", retiredOrchestratorModelKeyDisplay(key), value))
	}
	if len(notices) == 0 {
		return nil
	}
	if err := platform.AtomicWrite(dest, strings.Join(kept, "\n")); err != nil {
		platform.Die(fmt.Sprintf("doctor --fix: could not rewrite %s (file left untouched)", dest), 4)
	}
	return notices
}

// configLineKeyValue extracts the key and the value of one config line the
// way the config writer reads them: an empty or comment-only line carries no
// pair, and a trailing comment never belongs to the value.
func configLineKeyValue(line string) (key, value string, ok bool) {
	body, _, _ := strings.Cut(line, "#")
	stripped := strings.TrimSpace(body)
	if stripped == "" || strings.HasPrefix(stripped, "#") {
		return "", "", false
	}
	eq := strings.IndexByte(stripped, '=')
	if eq < 0 {
		return "", "", false
	}
	return strings.TrimSpace(stripped[:eq]), strings.TrimSpace(stripped[eq+1:]), true
}

// retiredOrchestratorModelKey reports whether a config key names the retired
// role's model position: model.<kind>.orchestrator under any spelling
// NormalizeKey folds (dots, dashes, underscores), with at least one token
// between model and orchestrator — the shape PersistedOrchestratorModelKeys
// matches on the loaded entries.
func retiredOrchestratorModelKey(key string) bool {
	parts := strings.Split(core.NormalizeKey(key), "_")
	return len(parts) >= 3 && parts[0] == "model" && parts[len(parts)-1] == "orchestrator"
}

// retiredOrchestratorModelKeyDisplay is the dotted spelling the doctor
// warnings use for the same key.
func retiredOrchestratorModelKeyDisplay(key string) string {
	parts := strings.Split(core.NormalizeKey(key), "_")
	return "model." + strings.Join(parts[1:len(parts)-1], ".") + ".orchestrator"
}
