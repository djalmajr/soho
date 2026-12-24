package spawn

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/platform"
)

// A native worker inherits the environment of Core (SOH-997), so a variable
// that no channel sends can still have a value there. soho asks Core, never
// its own environment.

// coreAccountAnswer is what Core said about the variables of one spawn, or of
// one reopen with its preflight. The options share one, so Core is asked at
// most once.
type coreAccountAnswer struct {
	asked  bool
	names  []string          // the variables of the question
	values map[string]string // the variables Core gave; nil without an answer
}

const (
	coreAccountStart = "soho-account-1"
	coreAccountEnd   = "end"
)

// coreAccountScript prints, each ended by a NUL, the start mark, then NAME for
// an absent variable or NAME=<value> for a set one, then the end mark. The
// names come from coreQuestion; a value is only printed.
func coreAccountScript(names []string) string {
	var script strings.Builder
	script.WriteString(`printf '` + coreAccountStart + `\0'; `)
	for _, name := range names {
		script.WriteString(`if test -n "${` + name + `+x}"; then printf '` + name + `=%s\0' "$` + name + `"; else printf '` + name + `\0'; fi; `)
	}
	script.WriteString(`printf '` + coreAccountEnd + `\0'`)
	return script.String()
}

// parseCoreAccount reads the answer for exactly these names, in this order.
// Anything else, such as a cut answer, is no answer. An absent variable is
// not in the map.
func parseCoreAccount(names []string, stdout string) (map[string]string, bool) {
	items := strings.Split(stdout, "\x00")
	if len(items) != len(names)+3 || items[0] != coreAccountStart || items[len(names)+1] != coreAccountEnd || items[len(names)+2] != "" {
		return nil, false
	}
	values := map[string]string{}
	for i, name := range names {
		got, value, set := strings.Cut(items[i+1], "=")
		if got != name {
			return nil, false
		}
		if set {
			values[name] = value
		}
	}
	return values, true
}

// askCoreAccount asks Core for names through one bounded hc exec. Without an
// answer it returns false; the caller neither refuses nor warns.
func askCoreAccount(env platform.Env, names []string) (map[string]string, bool) {
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := hc.New(env).Launch(probeCtx, env, "exec", "--timeout", "5", "sh", "-c", coreAccountScript(names))
	if probeCtx.Err() != nil || result.NotFound || result.TimedOut || result.Error != "" || result.Signal != "" || result.Status == nil || *result.Status != 0 {
		return nil, false
	}
	return parseCoreAccount(names, result.Stdout)
}

// grokSettings are the variables that decide the hook settings of Grok beside
// its folder. They are no account and stay out of the row.
var grokSettings = []string{"GROK_CONFIG", "GROK_CONFIG_PATH", "GROK_CLAUDE_HOOKS_ENABLED"}

// startVariables are the variables that a check before the start of a worker
// of kind reads and that native Core does not take from the caller. The home
// stays out: the worker has the one of Core, and the caller's stands for it.
func startVariables(kind string) []string {
	var names []string
	for _, name := range accountVariablesOf(kind) {
		if !homeVariable(name) {
			names = append(names, name)
		}
	}
	if kind == "grok" {
		names = append(names, grokSettings...)
	}
	return names
}

// sentVariables are the variables that the channels of a request send.
func sentVariables(o *spawnOptions, kind, goos string) map[string]string {
	channels := *o
	channels.workerEnv = accountNames(o.workerEnv, goos)
	channels.envSnapshot = accountNames(o.envSnapshot, goos)
	return configDirOverrides(*o, kind, preSpawnEnvOverrides(&channels))
}

// coreQuestion names what a worker of kind gets from Core with this request:
// the start variables that no channel sends or drops, on native Core. With the
// login shell it is empty, because the profile runs after Core. The row, the
// checks and a reuse share this one question.
func coreQuestion(o *spawnOptions, kind string, env platform.Env, goos string) []string {
	if env.Get("SOHO_TRANSPORT") != "hc" || o.loginShell != "" {
		return nil
	}
	sent := sentVariables(o, kind, goos)
	var names []string
	for _, name := range startVariables(kind) {
		_, given := sent[name]
		if !given && !privateFxHome(o, kind, name) && !jailedProfile(o, name) && !envDropRemoves(o.envDrop, name, goos) {
			names = append(names, name)
		}
	}
	return names
}

// privateFxHome is the folder that soho makes for each launch of fx without
// MCP servers, never a chosen account.
func privateFxHome(o *spawnOptions, kind, name string) bool {
	return name == "FX_HOME" && kind == "fx" && o.mcp == "none"
}

func jailedProfile(o *spawnOptions, name string) bool {
	return name == claudeConfigDirEnv && o.aiJail != ""
}

// coreValue is what Core has in name, one of question: whether it is set
// there, and whether soho knows. The first call asks for the whole question.
func (o *spawnOptions) coreValue(env platform.Env, question []string, name string) (value string, set, answered bool) {
	if o.coreAccount == nil {
		o.coreAccount = &coreAccountAnswer{}
	}
	answer := o.coreAccount
	if !answer.asked {
		answer.asked, answer.names, answer.values = true, question, nil
		if values, ok := askCoreAccount(env, question); ok {
			answer.values = values
		}
	}
	if answer.values == nil || !slices.Contains(answer.names, name) {
		return "", false, false
	}
	value, set = answer.values[name]
	return value, set, true
}

// coreFolderKept reports whether the row keeps a folder that Core has: one
// that it keeps from a channel, in plain text without control characters. A
// byte that is not text reaches soho as utf8.RuneError.
func coreFolderKept(folder string) bool {
	return accountFolderKept(folder) && !strings.ContainsRune(folder, utf8.RuneError) && !strings.ContainsFunc(folder, unicode.IsControl)
}
