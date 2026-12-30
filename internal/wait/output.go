package wait

import (
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-769: waitWriter is the single owner of a wait's stdout JSON. It is
// built once when the flags are parsed, with the --format choice (the
// process output state), and handed only to the emit seams; no business
// path receives a format value. The detailed format (the zero value and
// the default) returns the object unchanged, so today's line stays byte
// for byte; concise keeps only the fields the next action uses.
type waitWriter struct {
	format string
}

// object applies the format filter: the concise projection when the caller
// asked for concise, the object unchanged otherwise. A non-concise writer
// never rewrites a line, and the writer never re-redacts: the object
// arrives with the seam's fields already settled.
func (w waitWriter) object(out *jsonjs.Object) *jsonjs.Object {
	if w.format != "concise" {
		return out
	}
	return conciseWaitObject(out)
}

// line writes one per-agent wait JSON line to platform.Stdout through the
// format filter. Every per-agent wait stdout JSON line — the done line,
// the collaboration lines, the timeout checkpoint and the status lines of
// the loop — goes through it, in both formats.
func (w waitWriter) line(out *jsonjs.Object) {
	_, _ = platform.Stdout.Write([]byte(jsonjs.Stringify(w.object(out)) + "\n"))
}

// event writes one structural wait JSON line — the wake arming events and
// the unwatched summary — to platform.Stdout unchanged in both formats.
// These lines carry no agent/status fields for the concise projection to
// keep, and the caller still acts on their fields (which terminal was
// armed, which agents stay pending), so the projection does not touch
// them. The writer still owns their output: they never bypass it.
func (w waitWriter) event(out *jsonjs.Object) {
	_, _ = platform.Stdout.Write([]byte(jsonjs.Stringify(out) + "\n"))
}

// conciseWaitObject keeps only the fields the next action uses: agent,
// status, report, hard_failed (SOH-944: why a done report exits 16), verdict, verdict_effective, partial, findings and
// warnings when present and non-empty, in that order. verdict_effective and
// partial ride right after verdict (stage b review F2): the effective
// verdict turns fail on an open partial item or a P0-P2 finding even when
// the report header says pass, so a concise reader never sees pass where
// the detailed line says fail. A field that is absent or empty is dropped
// rather than printed as a zero: the findings count rides even at zero, and
// no detailed wait line carries a warnings field today (wait warnings go to
// stderr), so the projection invents neither.
func conciseWaitObject(line *jsonjs.Object) *jsonjs.Object {
	concise := jsonjs.O()
	for _, key := range []string{"agent", "status", "report", "hard_failed", "verdict", "verdict_effective", "partial", "findings", "severity_facts", "warnings"} {
		v, ok := line.Get(key)
		if !ok || waitJSONEmpty(v) {
			continue
		}
		concise.Set(key, v)
	}
	return concise
}

// waitJSONEmpty reports whether a value carries nothing to print: an
// absent Go value (nil), an empty string or an empty list. A count is
// never empty — zero findings is a fact the next action reads — so only
// these shapes count as empty.
func waitJSONEmpty(v any) bool {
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
