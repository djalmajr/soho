package spawn

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-662: pi 1.8 resolves its provider key only at the first request, so a
// clean startup screen no longer proves the key is loadable (the SOH-548
// screen scan in spawn.go still catches the older shape). Before a fresh pi
// spawn reports ready, the provider of the resolved model is read from pi's
// models.json and, when that file declares the environment variable the
// provider's key comes from, the variable must be present and non-empty in
// the worker's effective environment. models.json is read-only here and its
// contents are never printed; only the provider and variable names (never a
// value) reach the refusal. An unreadable or malformed file, an unknown
// provider, or a provider whose key is not declared as an environment
// reference keeps today's behavior: no check, no refusal.

const piKeyModelsJSONMax = 8 << 20

// piKeyCoreAbsent is the probe's exit for "the variable is not set" in the
// Core environment. It mirrors the doctor probe in internal/kinds, so an hc
// failure is never read as an absent variable.
const piKeyCoreAbsent = 97

var piKeyEnvNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var piKeyPrintenvRE = regexp.MustCompile(`^![ \t]*printenv[ \t]+([A-Za-z_][A-Za-z0-9_]*)[ \t]*$`)

// piKeyDeclaration names the provider of a resolved pi model and the
// environment variable its key comes from, as declared in models.json.
type piKeyDeclaration struct {
	provider string
	variable string
}

type piKeyProviderFile struct {
	Providers map[string]struct {
		APIKey string `json:"apiKey"`
	} `json:"providers"`
}

// piProviderKeyVariable reads the declared key variable for the provider of
// model (the part before the first "/") from pi's models.json. The second
// result is false when the model names no provider, the file is unreadable
// or malformed, the provider is not declared there, or its apiKey is no
// plain environment reference ("$VAR" or a bare "!printenv VAR"): a key
// command that loads a profile itself needs no variable in the environment.
func piProviderKeyVariable(env platform.Env, model string) (piKeyDeclaration, bool) {
	provider, _, found := strings.Cut(model, "/")
	if !found || provider == "" {
		return piKeyDeclaration{}, false
	}
	file, err := os.Open(filepath.Join(kinds.PiAgentDir(env), "models.json"))
	if err != nil {
		return piKeyDeclaration{}, false
	}
	defer file.Close()
	var parsed piKeyProviderFile
	if err := json.NewDecoder(io.LimitReader(file, piKeyModelsJSONMax)).Decode(&parsed); err != nil {
		return piKeyDeclaration{}, false
	}
	entry, ok := parsed.Providers[provider]
	if !ok {
		return piKeyDeclaration{}, false
	}
	variable := ""
	switch {
	case strings.HasPrefix(entry.APIKey, "$") && piKeyEnvNameRE.MatchString(entry.APIKey[1:]):
		variable = entry.APIKey[1:]
	default:
		if match := piKeyPrintenvRE.FindStringSubmatch(entry.APIKey); match != nil {
			variable = match[1]
		}
	}
	if variable == "" {
		return piKeyDeclaration{}, false
	}
	return piKeyDeclaration{provider: provider, variable: variable}, true
}

// piKeyProbeCore reports whether variable is set (even empty) in the Core
// environment, through one bounded `hc exec` probe that prints nothing: it
// exits 0 when the variable is present, piKeyCoreAbsent when it is not, and
// anything else (hc missing, timeout, ...) is inconclusive. The boolean is
// false exactly for the absent exit; callers treat inconclusive as present,
// keeping today's behavior instead of refusing on a failed probe.
var piKeyProbeCore = func(env platform.Env, variable string) bool {
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := hc.New(env).Launch(probeCtx, env, "exec", "--timeout", "5", "sh", "-c", fmt.Sprintf(`test -n "${%s:-}" && exit 0 || exit %d`, variable, piKeyCoreAbsent))
	if probeCtx.Err() != nil || result.NotFound || result.TimedOut || result.Error != "" || result.Signal == "" && result.Status == nil {
		return true
	}
	if result.Status != nil && *result.Status == piKeyCoreAbsent {
		return false
	}
	return true
}

// piKeyVariablePresent reports whether variable is present and non-empty in
// the worker's effective environment: an --env-from snapshot or launch
// profile override handed to this spawn, a login shell that loads the
// profile (hc only), the Core environment under transport=hc (probed, the
// way doctor checks it), or the caller's environment on the legacy
// transport, whose pane shell inherits it. A variable this spawn removes
// with --env-drop is absent whatever its source: the drop is applied at
// exec, after the snapshot, the profile and the login shell.
func piKeyVariablePresent(o *spawnOptions, env platform.Env, variable string) bool {
	for _, dropped := range o.envDrop {
		if dropped == variable {
			return false
		}
	}
	if value := preSpawnEnvOverrides(o)[variable]; value != "" {
		return true
	}
	// SOH-860 round 2 (F1): the explicit channels — the family, the
	// --env-from snapshot and the launch profile — merge into one value
	// exactly as the final start resolves it (family base, snapshot above,
	// profile on top), so a key any channel supplies non-empty is present
	// whatever the Core probe below says about the inherited environment.
	if o.loginShell != "" {
		return true
	}
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return piKeyProbeCore(env, variable)
	}
	return env.Get(variable) != ""
}

// piKeyMissingRefusal is the exit-7 refusal line when the declared key
// variable is absent from the worker's effective environment. It names the
// provider and the variable, never a value. The remedy never forwards the
// key with --env-from (the spawn help forbids forwarding API keys): on the
// native transport it tells the user to make the variable visible to the
// Herdr Core (and, when no login shell is in effect, to set login_shell=on
// when the key lives in the login shell's profile); on the legacy
// transport there is no Core, so it names the worker's own environment —
// the spawning shell's environment, which the pane inherits — then
// release and spawn fresh.
func piKeyMissingRefusal(o *spawnOptions, env platform.Env, decl piKeyDeclaration) string {
	visible := "visible to the worker's environment (export it in the environment that runs this spawn)"
	if env.Get("SOHO_TRANSPORT") == "hc" {
		visible = "visible to the Herdr Core (export it in the environment where the Core starts)"
	}
	message := fmt.Sprintf("spawn: pi provider '%s' reads its API key from %s, which is not set in the worker's environment; make %s %s, then release it first ('soho release --close') and spawn fresh", decl.provider, decl.variable, decl.variable, visible)
	if env.Get("SOHO_TRANSPORT") == "hc" && o.loginShell == "" {
		message += ", or set login_shell=on (soho config set login_shell on, or --user) when the key lives in the login shell's profile so the login shell loads it"
	}
	return message
}

// enforcePiKeyPresent refuses (exit 7) when models.json declares a key
// variable for the provider of o.model and that variable is absent from
// the worker's effective environment. Callers invoke it only where the
// outcome is decided fresh: the admission-only preflight (before reopen
// closes the old worker) and, for a real spawn, just before
// freshSpawnArgs — after every reuse, re-adopt, unavailable and pressure
// return. Peeking at a ReleasedPanes row is not enough: a stale row is
// dropped below and falls through to a fresh spawn.
func enforcePiKeyPresent(o *spawnOptions, env platform.Env) {
	// SOH-860 round 2 (F2): the provider declaration is read through the
	// worker's effective environment — the same channels and order the
	// presence check and the final start use — so PI_CODING_AGENT_DIR the
	// worker receives decides which models.json declares the key.
	if decl, declared := piProviderKeyVariable(effectivePreSpawnEnv(env, o), o.model); declared && !piKeyVariablePresent(o, env, decl.variable) {
		refusePiKeyMissing(o, env, decl)
	}
}

// refusePiKeyMissing refuses a fresh pi spawn whose declared key variable
// is absent, with the startup family's exit 7, before any terminal exists.
func refusePiKeyMissing(o *spawnOptions, env platform.Env, decl piKeyDeclaration) {
	warnHcStartup(o, env, o.loginShellSetting.NameKey(piKeyMissingRefusal(o, env, decl)))
	platform.Die("", 7)
}
