package spawn

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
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
	// openCodeModelFooterGutter is the left gutter the OpenCode TUI draws
	// before its footer text (the Core-rendered form).
	openCodeModelFooterGutter = "┃"
)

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
}

// verifyOpenCodeStartModel reads the effective model of the just-opened
// opencode worker and compares it with the requested provider/model. It
// reads only: one sqlite3 query and one visible screen read, and it writes
// nothing, waits nothing and touches no other terminal.
func verifyOpenCodeStartModel(rt transport.Transport, env platform.Env, target, cwd, requested string, launchedAt time.Time) openCodeModelCheck {
	providerWanted, idWanted := splitOpenCodeModelID(requested)
	if dbModel, ok := opencodeSessionModel(env, cwd, launchedAt); ok {
		if openCodeDBModelMatches(providerWanted, idWanted, dbModel) {
			return openCodeModelCheck{state: openCodeModelVerified, effective: dbModel}
		}
		return openCodeModelCheck{state: openCodeModelMismatch, effective: dbModel}
	}
	reply := rt.Read(context.Background(), transport.Target{ID: target}, transport.Read{Source: "visible"}, transport.Call{})
	footer, variant := "", ""
	if reply.Err == nil && reply.Valid {
		footer, variant = opencodeFooter(reply.Value)
	}
	if footer == "" {
		return openCodeModelCheck{state: openCodeModelUnreadable}
	}
	if openCodeFooterModelMatches(providerWanted, idWanted, footer) {
		return openCodeModelCheck{state: openCodeModelVerified, effective: footer, variant: variant}
	}
	// A footer of another model is a proven mismatch: its variant says
	// nothing about the requested model, so none is reported.
	return openCodeModelCheck{state: openCodeModelMismatch, effective: footer}
}

// splitOpenCodeModelID splits a provider/model request. A request without a
// provider keeps the whole value as the model id, so only the id is compared.
func splitOpenCodeModelID(model string) (provider, id string) {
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
// spawn opened. The database is opened read-only through the sqlite3 CLI;
// any miss (no CLI, no file, no row, unparsable value, timeout) is not
// readable, and the footer decides instead.
func opencodeSessionModel(env platform.Env, cwd string, launchedAt time.Time) (string, bool) {
	db := filepath.Join(opencodeDataDir(env), "opencode", "opencode.db")
	if _, ok := platform.FindExecutable("sqlite3", env, platform.Current()); !ok {
		return "", false
	}
	result := platform.RunCli("sqlite3", []string{"-readonly", db, opencodeSessionModelSQL(cwd, launchedAt)}, platform.RunOptions{Env: env, TimeoutMs: openCodeModelQueryTimeoutMS})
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
// not a footer.
func opencodeFooter(screen string) (model, variant string) {
	lines := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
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

// openCodeFooterModelMatches decides on tokens: opencode names models on the
// footer with their display text, so the footer matches when its tokens hold
// every token of the requested model id (and of the provider, when one was
// named). A footer that drops a requested token names another model.
func openCodeFooterModelMatches(providerWanted, idWanted, footer string) bool {
	have := modelTokens(footer)
	wanted := modelTokens(idWanted)
	if len(wanted) == 0 {
		return false
	}
	for token := range wanted {
		if !have[token] {
			return false
		}
	}
	if providerWanted != "" {
		for token := range modelTokens(providerWanted) {
			if !have[token] {
				return false
			}
		}
	}
	return true
}

func modelTokens(value string) map[string]bool {
	out := map[string]bool{}
	for _, token := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		out[token] = true
	}
	return out
}

func openCodeModelMismatchMessage(name, requested, effective string, env platform.Env) string {
	return fmt.Sprintf("spawn: opencode worker '%s' opened model '%s' where '%s' was asked; opencode can open its recents model instead of --model (%s): clear that file or the entry and respawn; the worker was closed", name, effective, requested, OpenCodeRecentsPath(env))
}

func openCodeModelUnreadableMessage(name string, env platform.Env) string {
	return fmt.Sprintf("spawn: could not read the effective model of opencode worker '%s' (no session row in %s and no \"Build auto · <model>\" footer on its screen); the requested model is unverified", name, filepath.Join(opencodeDataDir(env), "opencode", "opencode.db"))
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
// reason names why the list could not be read, filled only when unknown.
type openCodeListedCheck struct {
	state        openCodeListedState
	listedModels []string
	reason       string
}

// guardOpenCodeListedModel runs the pre-spawn listing check for a fresh
// opencode worker that asked for a model, before any pane or terminal is
// opened: a model the worker's own opencode catalog does not list refuses
// with exit 7 (the same family as the post-spawn mismatch); an unobtainable
// list warns once and the spawn continues. Another kind or an unrequested
// model runs nothing.
func guardOpenCodeListedModel(o *spawnOptions, ctx *core.Config, env platform.Env, kind string) {
	if kind != "opencode" || o.model == "" {
		return
	}
	listed := checkOpenCodeListedModel(o.cwd, o.model, openCodeCatalogFor(env, o.launchProfile))
	hc := env.Get("SOHO_TRANSPORT") == "hc"
	switch listed.state {
	case openCodeModelNotListed:
		message := openCodeModelNotListedMessage(o.name, o.model, listed.listedModels)
		if hc {
			warnHcStartup(o, env, message)
			platform.Die("", 7)
		}
		core.DieFriction(o.outputText(message), 7, "", "spawn")
	case openCodeModelListUnknown:
		message := openCodeModelListUnknownMessage(o.name, o.model, listed.reason)
		if hc {
			warnHcStartup(o, env, message)
		} else {
			Warn(message, ctx, env, "spawn")
		}
	}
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
// spawn environment.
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

// checkOpenCodeListedModel runs the worker's `opencode models` catalog in cwd
// and looks for the requested provider/model among the printed lines. The run
// is argv-only (no shell), uses the catalog's environment and the worker cwd,
// and is bounded by the catalog's budget.
func checkOpenCodeListedModel(cwd, requested string, catalog openCodeCatalog) openCodeListedCheck {
	args := append([]string{"models"}, catalog.args...)
	timeoutMS := openCodeCatalogBudget(catalog)
	result := platform.RunCli("opencode", args, platform.RunOptions{Env: catalog.env, Cwd: cwd, TimeoutMs: timeoutMS})
	switch {
	case result.NotFound:
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: "'opencode' is not on the PATH"}
	case result.TimedOut:
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: fmt.Sprintf("'opencode models' did not answer within %dms", timeoutMS)}
	case result.Error != "":
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: "'opencode models' failed to start: " + result.Error}
	case result.Signal != "":
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: "'opencode models' was killed by signal " + result.Signal}
	case result.Status == nil || *result.Status != 0:
		status := -1
		if result.Status != nil {
			status = *result.Status
		}
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: fmt.Sprintf("'opencode models' exited with status %d", status)}
	}
	models := parseOpenCodeModelsList(result.Stdout)
	if len(models) == 0 {
		return openCodeListedCheck{state: openCodeModelListUnknown, reason: "'opencode models' printed no models"}
	}
	provider, id := splitOpenCodeModelID(requested)
	for _, model := range models {
		lineProvider, lineID, _ := strings.Cut(model, "/")
		if lineID == id && (provider == "" || lineProvider == provider) {
			return openCodeListedCheck{state: openCodeModelListed}
		}
	}
	var listedModels []string
	for _, model := range models {
		lineProvider, _, _ := strings.Cut(model, "/")
		if provider == "" || lineProvider == provider {
			listedModels = append(listedModels, model)
		}
	}
	return openCodeListedCheck{state: openCodeModelNotListed, listedModels: listedModels}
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
