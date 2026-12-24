package spawn

import (
	"context"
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

// coreAccountAnswer is what Core said about the account variables of one
// spawn. The options of the spawn share one, so Core is asked at most once.
type coreAccountAnswer struct {
	asked  bool
	values map[string]string // the variables Core gave; nil without an answer
}

const (
	coreAccountStart = "soho-account-1"
	coreAccountEnd   = "end"
)

// coreAccountScript prints, each ended by a NUL, the start mark, then NAME for
// an absent variable or NAME=<value> for a set one, then the end mark. The
// names come from workerAccountVariables; a value is only printed.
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

// coreAccountValue is what Core has in one of names, and whether soho knows
// it. The first call asks for all the names.
func (o *spawnOptions) coreAccountValue(env platform.Env, names []string, name string) (string, bool) {
	if o.coreAccount == nil {
		o.coreAccount = &coreAccountAnswer{}
	}
	if !o.coreAccount.asked {
		o.coreAccount.asked = true
		o.coreAccount.values = nil
		if values, ok := askCoreAccount(env, names); ok {
			o.coreAccount.values = values
		}
	}
	return o.coreAccount.values[name], o.coreAccount.values != nil
}

// coreFolderKept reports whether the row keeps a folder that Core has: one
// that it keeps from a channel, in plain text without control characters. A
// byte that is not text reaches soho as utf8.RuneError.
func coreFolderKept(folder string) bool {
	return accountFolderKept(folder) && !strings.ContainsRune(folder, utf8.RuneError) && !strings.ContainsFunc(folder, unicode.IsControl)
}
