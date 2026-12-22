package spawn

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-548: opencode can ignore --model and open the model its recents hold
// (~/.local/state/opencode/model.json), answering with another model than the
// spawn asked for. Before the spawn says ready it reads the worker's
// effective model read-only: first the worker session row of opencode's own
// database (session_v2.model, matched by the worker's cwd and launch time),
// else the worker's own footer line "Build auto · <model> · <variant>"
// (optionally behind the TUI's left gutter), whose variant is reported apart
// from the requested effort (SOH-644). A
// confirmed difference refuses the start (the caller closes the worker and
// exits 7, the same family as the pi key startup check); a source that
// cannot be read only warns and marks the model unverified. The database is
// read through the sqlite3 CLI with -readonly; without that CLI the database
// source is unreadable and the footer decides.
//
// SOH-644: the whole observation is bounded by the caller's startup deadline.
// The database is read once; a verified match is authoritative for the model
// and allows one short footer read for the observed variant, while unreadable
// database evidence falls back to the footer, read immediately and retried
// while the worker has not drawn a usable footer yet. SOH-574 and SOH-938: a
// footer of another model decides only when the same other model has been
// seen on every read for at least openCodeModelMismatchStable. OpenCode 2.6.6
// can show a placeholder or last-used model for about 2 s until the configured
// model loads, so the stability bound is 5 s and the retry window is 12 s.

const (
	openCodeModelQueryTimeoutMS = 5000
	// openCodeStandaloneCatalogTimeoutMS is the separate bounded allowance of
	// the private standalone catalog bootstrap of the validated OpenCode
	// primary profile: a cold private server listed it in 6.65 s and 7.60 s on
	// macOS (SOH-649), past the shared listing budget. Every shared or legacy
	// listing, and the SQLite effective-model query, keep
	// openCodeModelQueryTimeoutMS.
	openCodeStandaloneCatalogTimeoutMS = 15000
	openCodeModelFooterPrefix          = "Build auto · "
	openCodeModelFooterSep             = " · "
	openCodeModelPlaceholder           = "No provider selected"
	// openCodeModelFooterGutter is the left gutter the OpenCode TUI draws
	// before its footer text (the Core-rendered form).
	openCodeModelFooterGutter = "┃"
	// openCodeStartupFallbackMS is the startup budget when the caller's
	// timeout does not parse or is not positive, the same fallback the hc
	// start already applies.
	openCodeStartupFallbackMS int64 = 60_000
	// openCodeModelFooterReadCap bounds the one optional footer read after a
	// verified database match: it may only supply the observed variant, never
	// override the canonical database model.
	openCodeModelFooterReadCap = 150 * time.Millisecond
	// openCodeModelMismatchStable is how long the same other-model footer
	// must be seen on every read before it counts as a mismatch (SOH-574 and
	// SOH-938): OpenCode 2.6.6 can show a placeholder or last-used model for
	// about 2 s, so the bound is 5 s; two reads 150 ms apart cannot tell a
	// stale footer from a stable wrong model.
	openCodeModelMismatchStable = 5 * time.Second
)

var (
	// openCodeModelRetryInterval is the pause between footer reads while the
	// just-opened worker is still drawing its footer.
	openCodeModelRetryInterval = 150 * time.Millisecond
	// openCodeModelRetryWindow bounds those retries; the startup budget can
	// shorten it further. SOH-938 uses 12 s for the OpenCode 2.6.6 startup
	// placeholder. Variables so tests can shrink them.
	openCodeModelRetryWindow = 12 * time.Second
	// openCodeVariantWait bounds the wait for a requested variant after a
	// matching model footer. It is a variable so tests can shorten the bound.
	openCodeVariantWait = 3 * time.Second
	// openCodeCatalogRetryPause is the pause before the one retry of a
	// listing that lacks the requested provider (SOH-965). It is a variable so
	// tests can change it.
	openCodeCatalogRetryPause = time.Second
)

// openCodeCatalogRetryMinRead is the least listing time worth a second read:
// with less than the pause plus this left in the budget, no retry starts.
const openCodeCatalogRetryMinRead = time.Second

// openCodeStderrSummaryCap bounds the probe stderr a message quotes, in
// characters.
const openCodeStderrSummaryCap = 200

// openCodeStderrSummaryWindow bounds, in bytes, the part of one stderr line
// the secret patterns read, so a huge line cannot make the spawn slow.
const openCodeStderrSummaryWindow = 64 * 1024

// openCodeSummarySecretREs are the secret forms hidden in a quoted stderr line
// on top of text.RedactSecrets, whose own patterns stay as the JS version has
// them. The first group is kept, then "[redacted]", then the second group.
var openCodeSummarySecretREs = []*regexp.Regexp{
	// The user info of a URL.
	regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s?#"']+(@)`),
	// An authorization header with its scheme.
	regexp.MustCompile(`(?i)(authorization(?:\\?["'])?[ \t]*[:=][ \t]*(?:\\?["'])?(?:basic|digest|token|apikey)[ \t]+)[^\s"']+`),
	regexp.MustCompile(`(?i)(bearer[ \t]+)[a-z0-9._~+/=-]+`),
	// The key parameter of a URL; the other names are in the next pattern.
	regexp.MustCompile(`(?i)([?&]key=)[^&\s#"']+`),
	// name=value, name: value and the JSON form, with any prefix on the name.
	// _KEY alone counts only in upper case, as environment names are written.
	regexp.MustCompile(`(?i)((?:api[_-]?key|(?:access|secret|private)[_-]?key|(?-i:_KEY)|token|secret|password|passwd)(?:\\?["'])?[ \t]*[:=][ \t]*)(?:"(?:[^"\\]|\\.)*"?|'[^']*'?|[^\s"']\S*)`),
}

// openCodeTerminalEscapeRE matches the terminal escape sequences (CSI, OSC and
// two-byte forms) a probe can print to its stderr.
var openCodeTerminalEscapeRE = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|.)`)

type openCodeModelState int

const (
	openCodeModelVerified openCodeModelState = iota
	openCodeModelMismatch
	openCodeModelUnreadable
)

// openCodeModelCheck is the verdict of the effective-model read. effective is
// the provider/id the database named or the footer's model segment, empty
// when nothing could be read. variant is the trailing segment of a valid
// footer that matched the requested model (the observed model variant),
// empty when no footer was read or it showed none.
type openCodeModelCheck struct {
	state     openCodeModelState
	effective string
	variant   string
	// footer is the last Unknown footer, retained for the unreadable warning.
	footer string
}

// verifyOpenCodeStartModel reads the effective model of the just-opened
// opencode worker and compares it with the requested provider/model. It reads
// only (one sqlite3 query at most and bounded visible screen reads), writes
// nothing and touches no other terminal. Every observation is bounded by
// deadline, the caller's launch instant plus its startup budget: the database
// is read once, and the footer is read immediately, then retried while it
// yields no usable model or only an other-model footer not yet seen for
// openCodeModelMismatchStable (SOH-574 and SOH-938).
// A window or deadline shorter than that stability bound can never confirm
// a mismatch, so it ends unreadable instead.
// Each footer read uses the shorter of
// openCodeModelRetryWindow and the budget left, and a reply received after
// that bound is discarded.
func verifyOpenCodeStartModel(rt transport.Transport, env platform.Env, target, cwd, requested string, launchedAt time.Time, deadline time.Time) openCodeModelCheck {
	base, variant := splitOpenCodeModelRef(requested)
	return verifyOpenCodeStartModelInternal(rt, env, target, cwd, base, variant, launchedAt, deadline)
}

// verifyOpenCodeStartModelLegacy keeps the historical single variant read on
// the legacy transport. Native Core uses verifyOpenCodeStartModel with the
// launch reference, whose optional #variant requests the bounded wait.
func verifyOpenCodeStartModelLegacy(rt transport.Transport, env platform.Env, target, cwd, requested string, launchedAt time.Time, deadline time.Time) openCodeModelCheck {
	base, _ := splitOpenCodeModelRef(requested)
	return verifyOpenCodeStartModelInternal(rt, env, target, cwd, base, "", launchedAt, deadline)
}

func verifyOpenCodeStartModelInternal(rt transport.Transport, env platform.Env, target, cwd, requested, requestedVariant string, launchedAt time.Time, deadline time.Time) openCodeModelCheck {
	providerWanted, idWanted := splitOpenCodeModelID(requested)
	// The database answers at most once: a verified mismatch refuses
	// immediately, and a match is authoritative for the model.
	if dbModel, ok := opencodeSessionModel(env, cwd, launchedAt, time.Until(deadline)); ok {
		if !openCodeDBModelMatches(providerWanted, idWanted, dbModel) {
			return openCodeModelCheck{state: openCodeModelMismatch, effective: dbModel}
		}
		// The canonical database identity wins; a matching footer can only
		// report its variant. A requested variant gets the bounded retry
		// window; the legacy path keeps its single short read.
		variant := ""
		if requestedVariant != "" {
			variant = readOpenCodeVariantUntil(rt, target, providerWanted, idWanted, requestedVariant, deadline, openCodeModelFooterReadCap)
		} else if footer, observed := openCodeFooterRead(rt, target, deadline, openCodeModelFooterReadCap); openCodeFooterModelMatches(providerWanted, idWanted, footer) {
			variant = observed
		}
		return openCodeModelCheck{state: openCodeModelVerified, effective: dbModel, variant: variant}
	}
	// Unreadable database evidence: the footer decides. Retry while the
	// worker has not drawn a usable footer yet. A footer of another model
	// is only a candidate (SOH-574): opencode briefly shows its last-used
	// model until a slow provider catalog loads, so a mismatch needs the
	// same other model on every read for at least
	// openCodeModelMismatchStable (5 s, past the ~2 s placeholder),
	// measured from the first read that showed it; a changed footer or an
	// unreadable read restarts that clock. A matching footer verifies at
	// once, and a candidate the window ends on stays unreadable — so a
	// window or deadline leaving less than the stability time can never
	// confirm a mismatch. Every read, the immediate first one included, is bounded
	// by the observation window: the earlier of openCodeModelRetryWindow
	// from here and the startup deadline left.
	retryUntil := time.Now().Add(openCodeModelRetryWindow)
	if deadline.Before(retryUntil) {
		retryUntil = deadline
	}
	candidate := ""
	var candidateSince time.Time
	unknownFooter := ""
	// The first matching footer without the requested variant opens one last
	// wait of openCodeVariantWait, inside the startup deadline. It replaces the
	// window above and no later frame restarts it. The answer is the last frame
	// read: a frame of another model, or an unreadable one, drops the match, so
	// its variant never leaks and the model ends as unreadable, not as verified.
	variantWait := false
	matchFooter, matchVariant := "", ""
	for {
		footer, variant := openCodeFooterRead(rt, target, retryUntil, 0)
		if footer == "" {
			// A read cut by the bound says nothing about the last match.
			if matchFooter == "" || time.Now().Before(retryUntil) {
				matchFooter, matchVariant = "", ""
			}
			candidate = ""
			candidateSince = time.Time{}
		} else {
			switch classifyOpenCodeFooterModel(providerWanted, idWanted, footer) {
			case openCodeFooterVerified:
				if requestedVariant == "" || variant == requestedVariant {
					return openCodeModelCheck{state: openCodeModelVerified, effective: footer, variant: variant}
				}
				if !variantWait {
					variantWait = true
					retryUntil = time.Now().Add(openCodeVariantWait)
					if deadline.Before(retryUntil) {
						retryUntil = deadline
					}
				}
				matchFooter, matchVariant = footer, variant
				candidate = ""
				candidateSince = time.Time{}
			case openCodeFooterUnknown:
				// Unknown display text is unreadable, never a mismatch candidate.
				unknownFooter = footer
				matchFooter, matchVariant = "", ""
				candidate = ""
				candidateSince = time.Time{}
			case openCodeFooterOther:
				matchFooter, matchVariant = "", ""
				readAt := time.Now()
				if footer != candidate {
					// A new other model (candidate is empty here when the
					// empty footer took the branch above): its
					// stability clock starts at this read.
					candidate = footer
					candidateSince = readAt
				} else if readAt.Sub(candidateSince) >= openCodeModelMismatchStable {
					return openCodeModelCheck{state: openCodeModelMismatch, effective: footer}
				}
			}
		}
		// Keep the cadence only while the next sample can start before the
		// window ends: a pause truncated to the boundary would start no
		// valid observation, so returning now avoids the redundant sleep.
		if time.Until(retryUntil) <= openCodeModelRetryInterval {
			if matchFooter != "" {
				return openCodeModelCheck{state: openCodeModelVerified, effective: matchFooter, variant: matchVariant}
			}
			return openCodeModelCheck{state: openCodeModelUnreadable, footer: unknownFooter}
		}
		time.Sleep(openCodeModelRetryInterval)
	}
}

// openCodeFooterRead reads the worker's visible screen once and parses its
// footer. The read is bounded by deadline and, when cap is positive, by that
// shorter cap. Both the call timeout and the call context carry the bound, so
// the hc backend and the legacy adapter are each limited. A reply received at
// or after the bound is not evidence: a backend that returns a parseable but
// stale screen after its cancellation is discarded.
func openCodeFooterRead(rt transport.Transport, target string, deadline time.Time, cap time.Duration) (model, variant string) {
	readDeadline := deadline
	if cap > 0 {
		if capped := time.Now().Add(cap); capped.Before(readDeadline) {
			readDeadline = capped
		}
	}
	remaining := time.Until(readDeadline)
	if remaining <= 0 {
		return "", ""
	}
	ctx, cancel := context.WithDeadline(context.Background(), readDeadline)
	defer cancel()
	reply := rt.Read(ctx, transport.Target{ID: target}, transport.Read{Source: "visible"}, transport.Call{Timeout: remaining})
	if !time.Now().Before(readDeadline) {
		return "", ""
	}
	if reply.Err != nil || !reply.Valid {
		return "", ""
	}
	return opencodeFooter(reply.Value)
}

// readOpenCodeVariantUntil reads only footers that agree with the verified
// model. A requested variant returns on the first matching read; otherwise
// the last matching observation is returned at the 3 s (or startup) bound.
// Other-model and unreadable frames clear the observation, never supply a
// variant of their own.
func readOpenCodeVariantUntil(rt transport.Transport, target, providerWanted, idWanted, requestedVariant string, deadline time.Time, cap time.Duration) string {
	until := time.Now().Add(openCodeVariantWait)
	if deadline.Before(until) {
		until = deadline
	}
	observed := ""
	for {
		footer, variant := openCodeFooterRead(rt, target, until, cap)
		if footer != "" && openCodeFooterModelMatches(providerWanted, idWanted, footer) {
			observed = variant
			if variant == requestedVariant {
				return variant
			}
		} else {
			observed = ""
		}
		now := time.Now()
		if !now.Before(until) {
			return observed
		}
		pause := until.Sub(now)
		if pause > openCodeModelRetryInterval {
			pause = openCodeModelRetryInterval
		}
		time.Sleep(pause)
	}
}

// openCodeStartDeadline is the startup deadline of one launch: the actual
// launch instant plus the caller's parsed startup timeout, or the existing
// 60 s fallback when it does not parse or is not positive.
func openCodeStartDeadline(launchedAt time.Time, rawTimeout string) time.Time {
	ms, ok := core.ParseTimeoutMS(rawTimeout)
	if !ok || ms <= 0 {
		ms = openCodeStartupFallbackMS
	}
	return launchedAt.Add(time.Duration(ms) * time.Millisecond)
}

// splitOpenCodeModelRef separates the optional launch variant from the
// provider/model identity. The variant is never part of catalog, database or
// footer comparisons.
func splitOpenCodeModelRef(model string) (base, variant string) {
	base = model
	if before, after, ok := strings.Cut(model, "#"); ok {
		return before, after
	}
	return base, ""
}

// openCodeWarningVariant keeps worker-provided footer text to one printable,
// shortened line before it reaches a warning.
func openCodeWarningVariant(variant string) string {
	cleaned := text.SanitizeCause(variant)
	runes := []rune(cleaned)
	if len(runes) > 40 {
		runes = runes[:40]
	}
	return string(runes)
}

// splitOpenCodeModelID splits a provider/model request. A request without a
// provider keeps the whole value as the model id, so only the id is compared.
func splitOpenCodeModelID(model string) (provider, id string) {
	model, _ = splitOpenCodeModelRef(model)
	return splitOpenCodeModelIDRaw(model)
}

// splitOpenCodeModelIDRaw is the catalog's literal provider/model split. The
// catalog contains no variant suffix; callers must pass the base reference so
// a launch-only suffix cannot be mistaken for a listed model id.
func splitOpenCodeModelIDRaw(model string) (provider, id string) {
	if p, rest, ok := strings.Cut(model, "/"); ok && p != "" && rest != "" {
		return p, rest
	}
	return "", model
}

// opencodeDataDir is the directory opencode's XDG data state lives in:
// XDG_DATA_HOME when set, else <home>/.local/share.
func opencodeDataDir(env platform.Env) string {
	if xdg := env.Get("XDG_DATA_HOME"); xdg != "" {
		return xdg
	}
	return filepath.Join(platform.HomeDir(platform.Current(), env), ".local", "share")
}

// OpenCodeRecentsPath is the file opencode keeps its recently-used models in
// (XDG_STATE_HOME, else <home>/.local/state, plus opencode/model.json). The
// spawn refusal names it so the operator can clear the entry opencode opened.
func OpenCodeRecentsPath(env platform.Env) string {
	if xdg := env.Get("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode", "model.json")
	}
	return filepath.Join(platform.HomeDir(platform.Current(), env), ".local", "state", "opencode", "model.json")
}

// opencodeSessionModel reads session_v2.model of the worker's session: the
// oldest session row whose directory is the worker's cwd and whose
// time_created is not before the launch, so the row is the session this
// spawn opened. The database is opened read-only through the sqlite3 CLI,
// bounded by the five-second operation cap shortened to the startup budget
// left (remaining); a spent budget starts nothing. Any miss (no CLI, no file,
// no row, unparsable value, timeout) is not readable, and the footer decides
// instead.
func opencodeSessionModel(env platform.Env, cwd string, launchedAt time.Time, remaining time.Duration) (string, bool) {
	timeoutMS := openCodeObservationTimeoutMS(openCodeModelQueryTimeoutMS, remaining)
	if timeoutMS <= 0 {
		return "", false
	}
	db := filepath.Join(opencodeDataDir(env), "opencode", "opencode.db")
	if _, ok := platform.FindExecutable("sqlite3", env, platform.Current()); !ok {
		return "", false
	}
	result := platform.RunCli("sqlite3", []string{"-readonly", db, opencodeSessionModelSQL(cwd, launchedAt)}, platform.RunOptions{Env: env, TimeoutMs: timeoutMS})
	if result.NotFound || result.TimedOut || result.Error != "" || result.Signal != "" {
		return "", false
	}
	if result.Status == nil || *result.Status != 0 {
		return "", false
	}
	line := strings.TrimSpace(result.Stdout)
	if line == "" {
		return "", false
	}
	value, err := jsonjs.Parse([]byte(line))
	if err != nil {
		return "", false
	}
	row, ok := value.(*jsonjs.Object)
	if !ok {
		return "", false
	}
	id := jsonStringValue(row, "id")
	provider := jsonStringValue(row, "providerID")
	if id == "" || provider == "" {
		return "", false
	}
	return provider + "/" + id, true
}

// opencodeSessionModelSQL builds the session-row query: the worker cwd as a
// quoted IN list, the launch instant as the time floor (only sessions
// created at or after the spawn can be the worker's own), and the oldest
// matching row. It is pure so the query shape stays unit-testable without a
// sqlite3 binary.
func opencodeSessionModelSQL(cwd string, launchedAt time.Time) string {
	return "SELECT model FROM session_v2 WHERE directory IN (" + sqlQuoted(cwd) + ") AND time_created >= " + strconv.FormatInt(launchedAt.UnixMilli(), 10) + " ORDER BY time_created ASC LIMIT 1;"
}

func jsonStringValue(o *jsonjs.Object, key string) string {
	v, _ := o.Get(key)
	s, _ := v.(string)
	return s
}

// openCodeObservationTimeoutMS bounds one observation by its own cap and the
// startup budget left. It returns 0 when the budget is spent: nothing new may
// start then. The cap is kept in whole milliseconds (SQLite keeps its five
// seconds) and a sub-millisecond remainder still gets one.
func openCodeObservationTimeoutMS(capMS int, remaining time.Duration) int {
	if remaining <= 0 {
		return 0
	}
	ms := int64(remaining / time.Millisecond)
	if remaining%time.Millisecond != 0 {
		ms++
	}
	if ms > int64(capMS) {
		return capMS
	}
	if ms < 1 {
		return 1
	}
	return int(ms)
}

// sqlQuoted lists the directory candidates: the spawn cwd and its resolved
// path (opencode records the cwd the worker process really got, which can
// differ from the spawn's by symlink resolution). Every quote in a path is
// doubled, so no path can close its own literal.
func sqlQuoted(cwd string) string {
	candidates := []string{cwd}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != cwd {
		candidates = append(candidates, resolved)
	}
	quoted := make([]string, 0, len(candidates))
	for _, c := range candidates {
		quoted = append(quoted, "'"+strings.ReplaceAll(c, "'", "''")+"'")
	}
	return strings.Join(quoted, ", ")
}

// openCodeDBModelMatches compares the exact database identity with the
// request. A request that named no provider is satisfied by the id alone.
func openCodeDBModelMatches(providerWanted, idWanted, dbModel string) bool {
	provider, id, ok := strings.Cut(dbModel, "/")
	if !ok {
		return false
	}
	if id != idWanted {
		return false
	}
	return providerWanted == "" || provider == providerWanted
}

// opencodeFooter is the model and variant segments of the worker's footer, the
// last line that is the "Build auto · " footer (optionally behind the TUI's
// left gutter): the text up to the final " · " is the model and the text after
// it the variant, or the whole remainder is the model when the footer carries
// no variant separator. A line that merely contains "Build auto" mid-line is
// not a footer. A provider-selection placeholder is unreadable even when it
// lacks the Build auto prefix, so it cannot become an effective model.
func opencodeFooter(screen string) (model, variant string) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], openCodeModelPlaceholder) {
			return "", ""
		}
		value, ok := opencodeFooterText(lines[i])
		if !ok {
			continue
		}
		// A segment that opens with a separator dot is a footer still
		// being drawn (the model name is not on screen yet), not a name;
		// the line above is an older frame, so nothing is readable.
		if value == "" || strings.HasPrefix(value, "·") {
			return "", ""
		}
		if at := strings.LastIndex(value, openCodeModelFooterSep); at >= 0 {
			variant = strings.TrimSpace(value[at+len(openCodeModelFooterSep):])
			value = strings.TrimSpace(value[:at])
		}
		if value == "" || strings.HasPrefix(value, "·") {
			return "", ""
		}
		// The variant is drawn after the model; a variant segment that
		// opens with a separator dot is a redraw in progress, not a value.
		if strings.HasPrefix(variant, "·") {
			variant = ""
		}
		return value, variant
	}
	return "", ""
}

// opencodeFooterText is the text of one screen line after the footer prefix,
// when the line is a footer: the line, trimmed, optionally behind one left
// gutter, must start with the prefix.
func opencodeFooterText(line string) (string, bool) {
	line = strings.TrimSpace(line)
	line = strings.TrimSpace(strings.TrimPrefix(line, openCodeModelFooterGutter))
	if !strings.HasPrefix(line, openCodeModelFooterPrefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(line, openCodeModelFooterPrefix)), true
}

type openCodeFooterClass int

const (
	openCodeFooterOther openCodeFooterClass = iota
	openCodeFooterUnknown
	openCodeFooterVerified
)

// classifyOpenCodeFooterModel returns one of three footer classifications.
// Verified requires the exact id pieces followed by the provider id pieces.
// Unknown means the footer carries every letter piece of the id, in any
// position, unless the positional digit-swap check proves a different model;
// this includes a provider-less tail, a provider or brand written first, and
// display names with extra digits.
// Other is the only classification that can feed the mismatch candidate.
// The flat Verified comparison intentionally accepts the id/provider boundary
// shift (for example b-c/a with "A B C"): display text cannot preserve that
// boundary. Punctuation only separates pieces, so qwen3-8b still matches
// "Qwen 3.8B" without merging digit runs.
func classifyOpenCodeFooterModel(providerWanted, idWanted, footer string) openCodeFooterClass {
	idPieces := modelPieces(idWanted)
	if len(idPieces) == 0 {
		return openCodeFooterOther
	}
	providerPieces := modelPieces(providerWanted)
	if providerWanted != "" && len(providerPieces) == 0 {
		return openCodeFooterOther
	}
	wanted := make([]string, 0, len(idPieces)+len(providerPieces))
	wanted = append(wanted, idPieces...)
	wanted = append(wanted, providerPieces...)
	footerPieces := modelPieces(footer)
	if modelPiecesEqual(footerPieces, wanted) {
		return openCodeFooterVerified
	}
	idLetters := modelLetterPieces(idPieces)
	if len(idLetters) > 0 && modelDigitSwap(idPieces, footerPieces) {
		return openCodeFooterOther
	}
	if modelPiecesContainAll(modelLetterPieces(footerPieces), idLetters) {
		return openCodeFooterUnknown
	}
	return openCodeFooterOther
}

// modelDigitSwap reports whether the first idPieces worth of footerPieces
// keeps the same piece kinds and letters while at least one digit run changed.
// The caller requires an id letter piece so an all-digit id keeps the
// fail-safe Unknown fallback instead of becoming a mismatch by vacuity.
func modelDigitSwap(idPieces, footerPieces []string) bool {
	if len(footerPieces) < len(idPieces) {
		return false
	}
	digitChanged := false
	for i, idPiece := range idPieces {
		footerPiece := footerPieces[i]
		idKind := modelPieceKind([]rune(idPiece)[0])
		if modelPieceKind([]rune(footerPiece)[0]) != idKind {
			return false
		}
		if idKind == 1 {
			if footerPiece != idPiece {
				return false
			}
		} else if footerPiece != idPiece {
			digitChanged = true
		}
	}
	return digitChanged
}

// openCodeFooterModelMatches reports only the Verified classification.
func openCodeFooterModelMatches(providerWanted, idWanted, footer string) bool {
	return classifyOpenCodeFooterModel(providerWanted, idWanted, footer) == openCodeFooterVerified
}

func modelPiecesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

// modelPiecesContainAll reports whether value holds every wanted piece, each
// repeat included. Position is ignored on purpose: Other closes the worker,
// so a footer that still names the whole id is unverified, not another model.
func modelPiecesContainAll(value, wanted []string) bool {
	have := make(map[string]int, len(value))
	for _, piece := range value {
		have[piece]++
	}
	for _, piece := range wanted {
		if have[piece] == 0 {
			return false
		}
		have[piece]--
	}
	return true
}

// modelLetterPieces returns only the letter runs of a piece sequence. Digit
// runs are deliberately ignored for the letter-based Unknown fallback.
func modelLetterPieces(pieces []string) []string {
	letters := make([]string, 0, len(pieces))
	for _, piece := range pieces {
		if piece != "" && modelPieceKind([]rune(piece)[0]) == 1 {
			letters = append(letters, piece)
		}
	}
	return letters
}

// modelPieces splits value after lowercasing it. A piece is one run of
// letters or one run of digits; punctuation and every letter/digit transition
// start a new piece.
func modelPieces(value string) []string {
	runes := []rune(strings.ToLower(value))
	var pieces []string
	for start := 0; start < len(runes); {
		kind := modelPieceKind(runes[start])
		if kind == 0 {
			start++
			continue
		}
		end := start + 1
		for end < len(runes) && modelPieceKind(runes[end]) == kind {
			end++
		}
		pieces = append(pieces, string(runes[start:end]))
		start = end
	}
	return pieces
}

func modelPieceKind(r rune) int {
	switch {
	case unicode.IsLetter(r):
		return 1
	case unicode.IsDigit(r):
		return 2
	default:
		return 0
	}
}

func openCodeModelMismatchMessage(name, requested, effective string, env platform.Env) string {
	return fmt.Sprintf("spawn: opencode worker '%s' opened model '%s' where '%s' was asked; opencode can open its recents model instead of --model (%s): clear that file or the entry and respawn; the worker was closed", name, effective, requested, OpenCodeRecentsPath(env))
}

func openCodeModelUnreadableMessage(name string, env platform.Env, footer ...string) string {
	db := filepath.Join(opencodeDataDir(env), "opencode", "opencode.db")
	if len(footer) > 0 && footer[0] != "" {
		return fmt.Sprintf("spawn: could not read the effective model of opencode worker '%s' (no session row in %s; saw footer %q which could not be matched to the requested model); the requested model is unverified", name, db, footer[0])
	}
	return fmt.Sprintf("spawn: could not read the effective model of opencode worker '%s' (no session row in %s and no \"Build auto · <model>\" footer on its screen); the requested model is unverified", name, db)
}

// SOH-548 part 2: opencode does not refuse an unknown --model: it silently
// opens a model it does list. Before the worker is opened the spawn reads
// the worker's model catalog (`opencode models`, argv, no shell, in the
// worker cwd, bounded by the same timeout as the effective-model query) and
// refuses when the requested provider/model is not among the printed models.
// A list that cannot be obtained (no opencode on the PATH, a timeout, a
// nonzero exit, empty output) only warns: the spawn continues and the
// post-spawn effective-model check still runs.
//
// SOH-965: an obtained list can lack the whole requested provider for a
// moment. That case alone is read once more after a short pause, both reads
// and the pause inside the budget of one read. A provider still absent, or a
// second read that fails, only warns; the refusal needs a list that has the
// provider and not the model.
//
// SOH-649: the catalog read is the worker's own, not the shared background
// service's. It carries the server mode and the OpenCode configuration of the
// resolved launch: native Core's opencode-primary-v2 launches a private
// server with --standalone and pins its configuration through
// OPENCODE_CONFIG_CONTENT and the optional OPENCODE_CONFIG_DIR. A model only
// the standalone catalog lists must pass, and one only the shared catalog
// lists must still refuse.

type openCodeListedState int

const (
	openCodeModelListed openCodeListedState = iota
	openCodeModelNotListed
	openCodeModelListUnknown
)

// openCodeListedCheck is the verdict of the pre-spawn `opencode models`
// read. listedModels are the listed models of the requested provider (every
// listed model when the request named none), filled only on a refusal.
// reason names why the list could not be read or could not decide, filled only
// when unknown. exitCode and stderr are the diagnostics of the last read:
// exitCode is nil when the read had none or the reason already names it;
// stderr is the raw, untrusted text and reaches a message only through
// openCodeProbeDiagnostics. listRead marks an unknown verdict reached after a
// listing was read: it could not confirm the model (SOH-965).
type openCodeListedCheck struct {
	state        openCodeListedState
	listedModels []string
	reason       string
	listRead     bool
	exitCode     *int
	stderr       string
}

// guardOpenCodeListedModel runs the pre-spawn listing check for a fresh
// opencode worker that asked for a model, before any pane or terminal is
// opened: a model the worker's own opencode catalog does not list, under a
// provider it does list, refuses with exit 7 (the same family as the
// post-spawn mismatch); an unobtainable list, or one without the provider
// after the retry, warns once and the spawn continues. Another kind or an
// unrequested model runs nothing.
func guardOpenCodeListedModel(o *spawnOptions, ctx *core.Config, env platform.Env, kind string) {
	if kind != "opencode" || o.model == "" {
		return
	}
	base, _ := splitOpenCodeModelRef(o.model)
	listed := checkOpenCodeListedModel(o.cwd, base, openCodeCatalogFor(effectivePreSpawnEnv(env, o), o.launchProfile))
	hc := env.Get("SOHO_TRANSPORT") == "hc"
	diagnostics := openCodeProbeDiagnostics(listed, o.outputText)
	switch listed.state {
	case openCodeModelNotListed:
		message := openCodeModelNotListedMessage(o.name, base, listed.listedModels)
		if diagnostics != "" {
			message += " ('opencode models' " + diagnostics + ")"
		}
		if hc {
			warnHcStartup(o, env, message)
			platform.Die("", 7)
		}
		core.DieFriction(o.outputText(message), 7, "", "spawn")
	case openCodeModelListUnknown:
		reason := listed.reason
		if diagnostics != "" {
			reason += "; " + diagnostics
		}
		message := openCodeModelListUnknownMessage(o.name, base, reason)
		if listed.listRead {
			message = openCodeModelUnconfirmedMessage(o.name, base, reason)
		}
		if hc {
			warnHcStartup(o, env, message)
		} else {
			Warn(message, ctx, env, "spawn")
		}
	}
}

// openCodeProbeDiagnostics is the evidence of the last catalog read a message
// quotes: its exit code and a summary of its stderr, each only when there is
// one, so the text never has an empty part. redact replaces the values the
// spawn itself holds and runs before the summary is cut.
func openCodeProbeDiagnostics(check openCodeListedCheck, redact func(string) string) string {
	var parts []string
	if check.exitCode != nil {
		parts = append(parts, fmt.Sprintf("exit code %d", *check.exitCode))
	}
	if summary := openCodeStderrSummary(check.stderr, redact); summary != "" {
		parts = append(parts, "stderr: "+summary)
	}
	return strings.Join(parts, "; ")
}

// openCodeStderrSummary reduces the untrusted stderr of a probe to its last
// non-empty line: no escape sequences or control characters, secrets redacted,
// at most openCodeStderrSummaryCap characters. The line is cleaned and redact
// runs on all of it before anything is cut, so neither a control character
// inside a secret nor the cut can keep a part of it.
func openCodeStderrSummary(stderr string, redact func(string) string) string {
	lines := strings.FieldsFunc(stderr, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp):
				return -1
			default:
				return r
			}
		}, openCodeTerminalEscapeRE.ReplaceAllString(lines[i], ""))
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if redact != nil {
			line = redact(line)
		}
		runes := []rune(redactOpenCodeSummary(line))
		if len(runes) > openCodeStderrSummaryCap {
			runes = runes[:openCodeStderrSummaryCap]
		}
		return string(runes)
	}
	return ""
}

// redactOpenCodeSummary hides the secrets of one cleaned stderr line. A line
// longer than openCodeStderrSummaryWindow is cut first, back to its last
// space: a secret split by the cut would no longer match its pattern.
func redactOpenCodeSummary(line string) string {
	if len(line) > openCodeStderrSummaryWindow {
		// The byte cut can split a rune: drop what is left of it.
		line = strings.ToValidUTF8(line[:openCodeStderrSummaryWindow], "")
		if space := strings.LastIndexByte(line, ' '); space > 0 {
			line = line[:space]
		}
	}
	for _, re := range openCodeSummarySecretREs {
		line = re.ReplaceAllString(line, "${1}[redacted]${2}")
	}
	return text.RedactSecrets(line)
}

// openCodeCatalog is the launch-derived half of the pre-spawn listing read:
// the server mode args appended to `models`, the environment of the catalog
// process and the listing budget (zero is the shared default).
type openCodeCatalog struct {
	args      []string
	env       platform.Env
	timeoutMS int
}

// openCodeCatalogFor derives the catalog read from the resolved launch
// profile: the profile's server mode (only --standalone; --auto is an
// approval switch and is dropped), only the OpenCode usage the worker launch
// itself carries (OPENCODE_DISABLE_AUTOUPDATE, the configuration document and
// the optional configuration directory), and the listing budget. An empty
// profile is the legacy launch and keeps the historical bare `models` in the
// spawn environment. The caller hands over the environment with the
// worker.env family already applied (SOH-860 F5), the base layer under the
// profile's overrides, the same precedence the final start gives it: the
// catalog process sees the environment the worker itself will run in.
func openCodeCatalogFor(env platform.Env, profile kinds.LaunchProfile) openCodeCatalog {
	catalog := openCodeCatalog{env: env}
	if profile.Name == "" {
		return catalog
	}
	for _, arg := range profile.ExtraArgs {
		if arg == "--standalone" {
			catalog.args = append(catalog.args, arg)
		}
	}
	catalog.env = openCodeCatalogEnv(env, profile.EnvOverrides)
	catalog.timeoutMS = openCodeCatalogTimeoutMS(profile)
	return catalog
}

// openCodeCatalogTimeoutMS is the listing budget of one resolved profile: the
// validated OpenCode primary profile's private standalone catalog gets the
// separate cold-start allowance; every other listing keeps the historical
// five seconds.
func openCodeCatalogTimeoutMS(profile kinds.LaunchProfile) int {
	if profile.Name != kinds.OpenCodePrimaryProfile {
		return openCodeModelQueryTimeoutMS
	}
	for _, arg := range profile.ExtraArgs {
		if arg == "--standalone" {
			return openCodeStandaloneCatalogTimeoutMS
		}
	}
	return openCodeModelQueryTimeoutMS
}

// openCodeCatalogEnv adds only the resolved launch usage to the worker's
// environment: the autoupdate switch, the configuration document and the
// optional configuration directory. It clones, so the caller's environment is
// never mutated.
func openCodeCatalogEnv(env platform.Env, overrides map[string]string) platform.Env {
	out := env.Clone()
	for _, key := range []string{"OPENCODE_DISABLE_AUTOUPDATE", "OPENCODE_CONFIG_CONTENT", "OPENCODE_CONFIG_DIR"} {
		if value, ok := overrides[key]; ok && value != "" {
			out[key] = value
		}
	}
	return out
}

// openCodeCatalogBudget is the listing budget the catalog really gets: the
// derived one, or the shared default for a zero-value catalog.
func openCodeCatalogBudget(catalog openCodeCatalog) int {
	if catalog.timeoutMS > 0 {
		return catalog.timeoutMS
	}
	return openCodeModelQueryTimeoutMS
}

// checkOpenCodeListedModel looks for the requested provider/model among the
// lines of the worker's `opencode models` catalog. A listing that has models
// but none of the requested provider is read once more after
// openCodeCatalogRetryPause (SOH-965); both reads and the pause share the
// catalog's one budget.
func checkOpenCodeListedModel(cwd, requested string, catalog openCodeCatalog) openCodeListedCheck {
	budgetMS := openCodeCatalogBudget(catalog)
	deadline := time.Now().Add(time.Duration(budgetMS) * time.Millisecond)
	provider, id := splitOpenCodeModelIDRaw(requested)
	first := readOpenCodeModels(cwd, catalog, budgetMS)
	if first.reason != "" || !openCodeProviderAbsent(first.models, provider) {
		return judgeOpenCodeModels(first, provider, id)
	}
	absent := fmt.Sprintf("'opencode models' listed %s and none of provider '%s'", openCodeModelCount(len(first.models)), provider)
	unconfirmed := func(reason string, last openCodeModelsRead) openCodeListedCheck {
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: reason, listRead: true, exitCode: last.exitCode, stderr: last.stderr}
	}
	if time.Until(deadline) < openCodeCatalogRetryPause+openCodeCatalogRetryMinRead {
		return unconfirmed(absent+", with no time left to try again", first)
	}
	time.Sleep(openCodeCatalogRetryPause)
	// A zero timeout would leave the read unbounded: a budget the pause spent
	// still gets one millisecond.
	second := readOpenCodeModels(cwd, catalog, max(openCodeObservationTimeoutMS(budgetMS, time.Until(deadline)), 1))
	switch {
	case second.reason != "":
		return unconfirmed(absent+", and the second try failed: "+second.reason, second)
	case openCodeProviderAbsent(second.models, provider):
		if len(second.models) != len(first.models) {
			return unconfirmed(fmt.Sprintf("'opencode models' listed no model of provider '%s' in two reads (%s, then %d)", provider, openCodeModelCount(len(first.models)), len(second.models)), second)
		}
		return unconfirmed(absent+", twice", second)
	default:
		return judgeOpenCodeModels(second, provider, id)
	}
}

func openCodeModelCount(n int) string {
	if n == 1 {
		return "1 model"
	}
	return fmt.Sprintf("%d models", n)
}

// openCodeModelsRead is one `opencode models` run. reason names why it gave no
// models and is empty when it gave at least one. exitCode and stderr follow
// openCodeListedCheck.
type openCodeModelsRead struct {
	models   []string
	reason   string
	exitCode *int
	stderr   string
}

// readOpenCodeModels runs the worker's `opencode models` catalog once in cwd.
// The run is argv-only (no shell), uses the catalog's environment and the
// worker cwd, and is bounded by timeoutMS.
func readOpenCodeModels(cwd string, catalog openCodeCatalog, timeoutMS int) openCodeModelsRead {
	args := append([]string{"models"}, catalog.args...)
	result := platform.RunCli("opencode", args, platform.RunOptions{Env: catalog.env, Cwd: cwd, TimeoutMs: timeoutMS})
	read := openCodeModelsRead{stderr: result.Stderr}
	switch {
	case result.NotFound:
		read.reason = "'opencode' is not on the PATH"
	case result.TimedOut:
		read.reason = fmt.Sprintf("'opencode models' did not answer within %dms", timeoutMS)
	case result.Error != "":
		read.reason = "'opencode models' failed to start: " + result.Error
	case result.Signal != "":
		read.reason = "'opencode models' was killed by signal " + result.Signal
	case result.Status == nil || *result.Status != 0:
		status := -1
		if result.Status != nil {
			status = *result.Status
		}
		read.reason = fmt.Sprintf("'opencode models' exited with status %d", status)
	default:
		read.exitCode = result.Status
		read.models = parseOpenCodeModelsList(result.Stdout)
		if len(read.models) == 0 {
			read.reason = "'opencode models' printed no models"
		}
	}
	return read
}

// openCodeProviderAbsent reports that the request names a provider and no
// listed model is of it.
func openCodeProviderAbsent(models []string, provider string) bool {
	if provider == "" {
		return false
	}
	for _, model := range models {
		if lineProvider, _, _ := strings.Cut(model, "/"); lineProvider == provider {
			return false
		}
	}
	return true
}

// judgeOpenCodeModels decides one read: unknown when it gave no models, else
// listed or not listed.
func judgeOpenCodeModels(read openCodeModelsRead, provider, id string) openCodeListedCheck {
	if read.reason != "" {
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: read.reason, exitCode: read.exitCode, stderr: read.stderr}
	}
	for _, model := range read.models {
		lineProvider, lineID, _ := strings.Cut(model, "/")
		if lineID == id && (provider == "" || lineProvider == provider) {
			return openCodeListedCheck{state: openCodeModelListed}
		}
	}
	var listedModels []string
	for _, model := range read.models {
		lineProvider, _, _ := strings.Cut(model, "/")
		if provider == "" || lineProvider == provider {
			listedModels = append(listedModels, model)
		}
	}
	return openCodeListedCheck{state: openCodeModelNotListed, listedModels: listedModels, exitCode: read.exitCode, stderr: read.stderr}
}

// parseOpenCodeModelsList reads the `opencode models` output: one
// provider/model per line, kept in the printed order. Blank lines and lines
// without a provider are not models and are skipped.
func parseOpenCodeModelsList(out string) []string {
	var models []string
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "/") {
			continue
		}
		models = append(models, line)
	}
	return models
}

// openCodeModelNotListedMessage is the refusal line: it names the requested
// model, the worker the spawn was about to open, and the models listed for
// the requested provider (or "none" when it has none; a request without a
// provider names the whole listing).
func openCodeModelNotListedMessage(name, requested string, listedModels []string) string {
	provider, _ := splitOpenCodeModelID(requested)
	listed := "none"
	if len(listedModels) > 0 {
		listed = strings.Join(listedModels, ", ")
	}
	scope := "for provider '" + provider + "'"
	if provider == "" {
		scope = "by opencode"
	}
	return fmt.Sprintf("spawn: opencode does not list the model '%s' asked for worker '%s'; models listed %s: %s; opencode opens another model silently for a name it does not know, so nothing was opened", requested, name, scope, listed)
}

// openCodeModelListUnknownMessage is the one warning of an unobtainable
// list: it names what could not be read and says the effective model is
// still verified after the start.
func openCodeModelListUnknownMessage(name, requested, reason string) string {
	return fmt.Sprintf("spawn: could not list the models opencode accepts to check the model '%s' asked for worker '%s' (%s); the spawn continues and the effective model is still verified after the start", requested, name, reason)
}

// openCodeModelUnconfirmedMessage is the one warning of a list that was read
// and could not confirm the model (SOH-965).
func openCodeModelUnconfirmedMessage(name, requested, reason string) string {
	return fmt.Sprintf("spawn: could not confirm the model '%s' asked for worker '%s' in opencode's list (%s); the spawn continues and the effective model is still verified after the start", requested, name, reason)
}
