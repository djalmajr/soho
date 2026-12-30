package cli

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-769: dispatchWriter is the single owner of a dispatch's stdout JSON.
// It is built once when the flags are parsed, with the --format choice (the
// process output state), and handed only to the emit seams; no business
// path receives a format value. The detailed format (the zero value and the
// default) returns the object unchanged, so today's line stays byte for
// byte; concise keeps only the fields the next action uses.
type dispatchWriter struct {
	format string
}

// newDispatchWriter parses the --format value at flag-parse time and
// returns the process output state. A value other than the two accepted
// ones exits 2 there, before any effect: no task file and no send.
func newDispatchWriter(value string) dispatchWriter {
	if value != "concise" && value != "detailed" {
		core.DieFriction("dispatch: --format must be concise or detailed", 2, frictionLogPath, "dispatch")
	}
	return dispatchWriter{format: value}
}

// object applies the format filter to the object the emit seam hands it:
// a non-concise format returns the argument unchanged.
func (w dispatchWriter) object(out *jsonjs.Object) *jsonjs.Object {
	if w.format != "concise" {
		return out
	}
	return conciseDispatchObject(out)
}

// line writes the one dispatch JSON line to platform.Stdout through the
// format filter. Every dispatch stdout JSON line goes through it.
func (w dispatchWriter) line(out *jsonjs.Object) {
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(w.object(out)))
}

// conciseDispatchObject keeps only the fields the next action uses: agent,
// wait_status, report, plus verdict, verdict_effective, partial, findings
// and warnings when present and non-empty. The keys are emitted in that
// fixed order. verdict_effective and partial stay right after verdict
// (SOH-769 correction, decision 5): a concise reader must never see a pass
// where the detailed line's effective verdict is fail.
func conciseDispatchObject(out *jsonjs.Object) *jsonjs.Object {
	concise := jsonjs.O()
	for _, key := range []string{"agent", "wait_status", "report"} {
		if v, ok := out.Get(key); ok {
			concise.Set(key, v)
		}
	}
	for _, key := range []string{"hard_failed", "verdict", "verdict_effective", "partial", "findings", "severity_facts", "warnings"} {
		v, ok := out.Get(key)
		if !ok || dispatchJSONEmpty(v) {
			continue
		}
		concise.Set(key, v)
	}
	return concise
}

// dispatchJSONEmpty reports whether a value carries nothing to print:
// absent, null, an empty string or an empty list.
func dispatchJSONEmpty(v any) bool {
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

// emitCompactPiFailure prints the held compact-stage Pi failure receipt.
// Its detailed line is the compact resultJSON, printed byte for byte as
// today. Under concise the receipt carries its own explicit mapping
// {agent, wait_status} — the compact status carried as wait_status —
// through the writer (SOH-769: the archived SOH-591 field set, reused).
// A line that does not parse as an object stays byte-identical under
// every format: the filter cannot drop fields it cannot read.
func emitCompactPiFailure(line string, w dispatchWriter) {
	if w.format != "concise" {
		fmt.Fprintln(platform.Stdout, line)
		return
	}
	value, err := jsonjs.Parse([]byte(line))
	if err != nil {
		fmt.Fprintln(platform.Stdout, line)
		return
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		fmt.Fprintln(platform.Stdout, line)
		return
	}
	mapped := jsonjs.O()
	if v, present := obj.Get("agent"); present {
		mapped.Set("agent", v)
	}
	if v, present := obj.Get("status"); present {
		mapped.Set("wait_status", v)
	}
	w.line(mapped)
}
