package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// fxStatusTimeoutMs bounds the 'fx status --json' probe like the other
// doctor process probes: a few seconds, and a probe that does not answer
// in time counts as a failed run.
const fxStatusTimeoutMs = 5000

// fxAuthEnvVarRE matches an auth value that names an environment variable
// (for example AI_GATEWAY_API_KEY), as opposed to a stored credential
// source such as "vercel" or "missing".
var fxAuthEnvVarRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// doctorFxAuth warns when fx cannot authenticate for a worker. It runs
// 'fx status --json' once for each fx account in use, bounded, only when fx is a kind in use and its
// executable is on PATH, and makes no model call. It never prints a
// credential or any environment value: the only value it reports is the
// variable name fx itself reports in its auth field.
func doctorFxAuth(ctx *core.Config, env platform.Env, cwd string, used []string, s *Say) {
	if !slices.Contains(used, "fx") {
		return
	}
	if _, ok := platform.FindExecutable(kindExe("fx"), env, platform.Current()); !ok {
		return
	}
	for _, account := range s.accounts(ctx, env, cwd).ofWorkers("fx") {
		doctorFxAccountAuth(ctx, env, account, s)
	}
}

func doctorFxAccountAuth(ctx *core.Config, env platform.Env, account doctorAccount, s *Say) {
	about := ""
	if !account.only {
		about = " (" + account.name() + ")"
	}
	res := platform.RunCli(kindExe("fx"), []string{"status", "--json"}, platform.RunOptions{Context: context.Background(), Env: account.env, TimeoutMs: fxStatusTimeoutMs})
	if reason, failed := fxStatusFailure(res); failed {
		s.Warning("fx status failed" + about + ": " + reason)
		return
	}
	var status struct {
		Auth string `json:"auth"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &status); err != nil {
		s.Warning("fx status failed" + about + ": invalid JSON")
		return
	}
	switch {
	case status.Auth == "missing":
		s.Warning("fx has no gateway credential" + about + ": run fx login (fx login vercel --api-key for an API key) so fx workers can authenticate")
	case fxAuthEnvVarRE.MatchString(status.Auth) && core.TransportMode(ctx, env) == "hc":
		s.Warning(fmt.Sprintf("fx authenticates through %s from this shell%s; native Core workers start with the Herdr Core environment and may not see it: run fx login so the credential is stored for fx", status.Auth, about))
	}
}

// fxStatusFailure reports whether a 'fx status' run failed and the reason
// to name in the advisory line. The reason never carries output values:
// only the exit code, a timeout, or a generic not-run cause.
func fxStatusFailure(res platform.RunResult) (string, bool) {
	switch {
	case res.NotFound:
		return "fx not found", true
	case res.TimedOut:
		return "timed out", true
	case res.Status != nil && *res.Status != 0:
		return fmt.Sprintf("exit %d", *res.Status), true
	case res.Status == nil:
		return "could not run", true
	case res.Error != "":
		return "could not run", true
	default:
		return "", false
	}
}
