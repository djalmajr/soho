package spawn

import (
	"strings"
	"sync"

	"github.com/djalmajr/soho/internal/platform"
)

var codexHelp = func(env platform.Env, cwd string) platform.RunResult {
	return platform.RunCli("codex", []string{"--help"}, platform.RunOptions{Env: env, Cwd: cwd, TimeoutMs: 10000})
}

// codexNoDaemonAnswers holds one answer per codex account: each account can
// carry its own configuration, so one account's answer never serves another
// (SOH-981).
var codexNoDaemonAnswers = struct {
	sync.Mutex
	fixed     *bool
	byAccount map[string]func() bool
}{byAccount: map[string]func() bool{}}

// SetCodexNoDaemonForTest fixes the answer for every account before tests run.
func SetCodexNoDaemonForTest(supported bool) {
	codexNoDaemonAnswers.Lock()
	defer codexNoDaemonAnswers.Unlock()
	codexNoDaemonAnswers.fixed = &supported
}

// CodexSupportsNoDaemon checks only CLI help, at most once per account and
// soho process. The account is the one env selects.
func CodexSupportsNoDaemon(env platform.Env, cwd string) bool {
	account := env.Get("CODEX_HOME")
	codexNoDaemonAnswers.Lock()
	if fixed := codexNoDaemonAnswers.fixed; fixed != nil {
		codexNoDaemonAnswers.Unlock()
		return *fixed
	}
	answer, ok := codexNoDaemonAnswers.byAccount[account]
	if !ok {
		answer = sync.OnceValue(func() bool {
			result := codexHelp(env, cwd)
			// A help that hit the deadline can still exit 0 (it handled the
			// signal): only an error-free, finished run counts.
			return result.Status != nil && *result.Status == 0 && result.Error == "" && !result.TimedOut && strings.Contains(result.Stdout, "--no-daemon")
		})
		codexNoDaemonAnswers.byAccount[account] = answer
	}
	codexNoDaemonAnswers.Unlock()
	return answer()
}
