// SOH-585 (stage b1): the settle-time warning of a long implementer slice.
// When the wait's done case settles a published report whose task role is
// implementer and whose dispatch-to-report duration — the same clock the
// metrics duration_s field reads, reportDurationS — is over slice_max_minutes
// (decision 1: a positive integer key, default 120), it warns once per settle
// through sendWarning and adds slice_minutes to the wait line only then
// (decision 5); the exit code does not change. Reviewer, scouter and every
// other role never warn, and a report without a readable duration never
// warns. A slice_max_minutes value core.ConfigValueOk refuses — "0", "abc" —
// keeps the default with the once-per-wait-run configuration warning of the
// nudge readers.

package wait

import (
	"fmt"
	"math"
	"strconv"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// sliceMaxMinutesDefault is the slice_max_minutes default (SOH-585 decision
// 1): an implementer slice over it warns at settle.
const sliceMaxMinutesDefault = 120

// sliceConfigWarned records the invalid configuration values this process
// already warned about: every `soho wait` is one process, so one wait run
// warns once per key and value however many settled rounds it runs, and the
// next run warns again (the decision is "per wait run", not a state-dir
// marker).
var sliceConfigWarned = map[string]bool{}

// sliceMaxMinutes reads slice_max_minutes the way the nudge keys read theirs:
// core.Cfg over the environment layer (SOHO_SLICE_MAX_MINUTES) over the file
// layers, and a value core.ConfigValueOk refuses — anything outside a
// positive decimal integer — falls back to the default with one configuration
// warning per wait run.
func sliceMaxMinutes(ctx *core.Config, env platform.Env) int {
	raw := core.Cfg(ctx, "slice_max_minutes", strconv.Itoa(sliceMaxMinutesDefault), env)
	if core.ConfigValueOk("slice_max_minutes", raw, env, "") {
		if limit, err := strconv.Atoi(raw); err == nil {
			return limit
		}
	}
	warnSliceConfig("slice_max_minutes", raw, sliceMaxMinutesDefault)
	return sliceMaxMinutesDefault
}

// warnSliceConfig is the configuration warning of the SOH-585 reader: an
// invalid slice_max_minutes value — reached through the config file or
// through SOHO_SLICE_MAX_MINUTES, which core.Cfg reads first — goes to the
// friction log and stderr through core.Warn (sendWarning is the wait wrapper
// of it), once per wait run, and the default stands.
func warnSliceConfig(key, raw string, def int) {
	id := key + "\x00" + raw
	if sliceConfigWarned[id] {
		return
	}
	sliceConfigWarned[id] = true
	sendWarning(fmt.Sprintf("invalid value '%s' for %s; using the default %d", raw, key, def))
}

// checkSliceTime is the wait's done-case call (decision 3): for an
// implementer report whose duration is over slice_max_minutes it warns with
// the exact decision-4 text and sets slice_minutes on the wait line to the
// floored duration in minutes (decision 5); every other role, an unreadable
// duration and a duration at or under the limit leave the line and the
// warnings untouched.
func checkSliceTime(sd, agent, report string, line *jsonjs.Object, ctx *core.Config, env platform.Env) {
	if TaskRole(sd, agent) != "implementer" {
		return
	}
	duration, ok := reportDurationS(sd, agent, report)
	if !ok {
		return
	}
	limit := sliceMaxMinutes(ctx, env)
	if duration <= float64(limit)*60 {
		return
	}
	minutes := int(math.Floor(duration / 60))
	sendWarning(fmt.Sprintf("slice of '%s' took %d minutes, over slice_max_minutes %d; split the next slice into stages, each with a few files and its own proof and review", agent, minutes, limit))
	line.Set("slice_minutes", minutes)
}
