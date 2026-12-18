package spawn

import (
	"fmt"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-769: spawnWriter is the single owner of a spawn's stdout JSON. It is
// built once when the flags are parsed, with the --format choice (the
// process output state), and handed only to the emit seams; no business
// path receives a format value. The detailed format (the zero value and the
// default) returns the object unchanged, so today's line stays byte for
// byte; concise keeps only the fields the next action uses.
type spawnWriter struct {
	format string
}

// object applies the format filter to an object that already carries the
// seam's redaction (spawnOptions.outputObject): the writer never re-redacts
// and a non-concise format returns the argument unchanged.
func (w spawnWriter) object(out *jsonjs.Object) *jsonjs.Object {
	if w.format != "concise" {
		return out
	}
	return conciseSpawnObject(out)
}

// line writes the one spawn JSON line to platform.Stdout through the format
// filter. Every spawn stdout JSON line goes through it.
func (w spawnWriter) line(out *jsonjs.Object) {
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(w.object(out)))
}

// conciseSpawnObject keeps only the fields the next action uses: name,
// role, kind, model, effort, status, and warnings when present and
// non-empty. The keys are emitted in that fixed order.
func conciseSpawnObject(out *jsonjs.Object) *jsonjs.Object {
	concise := jsonjs.O()
	for _, key := range []string{"name", "role", "kind", "model", "effort", "status", "warnings"} {
		v, ok := out.Get(key)
		if !ok || (key == "warnings" && jsonValueEmpty(v)) {
			continue
		}
		concise.Set(key, v)
	}
	return concise
}

// jsonValueEmpty reports whether a warnings value carries nothing to print:
// absent, null, an empty string or an empty list.
func jsonValueEmpty(v any) bool {
	switch value := v.(type) {
	case nil:
		return true
	case string:
		return value == ""
	case []any:
		return len(value) == 0
	case []string:
		return len(value) == 0
	}
	return false
}
