package setup

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/provider"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/text"
)

const ProbePrompt = "Reply with exactly ok"

// timeoutRetryHint is the fixed hint appended to a probe timeout cause: a
// timeout only bounds the probe, it does not prove the assistant is down
// (rc.11: codex timed out at 20 s on Windows, then answered at 60 s).
const timeoutRetryHint = " (a timeout does not prove the assistant is unavailable; retry with --timeout 90)"

// probeKindDefaultTimeout is the window a kind probes with when neither
// --timeout nor SOHO_PROBE_TIMEOUT is set: codex and agy get 60 s (codex's
// Windows cold start and a reported agy setup probe exhausted the 20 s
// window while the same model subsequently started), every other kind stays
// at 20 s. The agy duration is reported, not measured here.
func probeKindDefaultTimeout(kind string) int {
	if kind == "codex" || kind == "agy" {
		return 60
	}
	return 20
}

// probeRunCLI is the bounded command runner used by the probe. Tests replace
// it to record the effective timeout without waiting for a real CLI.
var probeRunCLI = platform.RunCli

var noAuthRE = regexp.MustCompile(`(?i)not logged in|not (yet )?authenticated|please (log|sign) ?in|log ?in (to|first)|unauthorized|unauthenticated|(missing|no|invalid) (api )?key|api key (is )?(missing|required)|authentication (failed|required|error)|access denied|no (valid )?credentials`)

type Probe struct {
	Kind   string `json:"kind"`
	Model  string `json:"model"`
	Status string `json:"status"`
	Cause  string `json:"cause"`
	Source string `json:"source"`
}

// probeAccountEnv is the environment a codex probe resolves its model and runs
// with: the account of the role that it probes. That is the first codex role
// that asks for the model spec, or the first codex role. Without one, it is the
// account that a codex worker opened by hand would get. accounts asks Core at
// most once for the whole probe. The other kinds keep the caller's environment.
func probeAccountEnv(ctx *core.Config, k, spec string, env platform.Env, cwd string, accounts *spawn.ConfiguredAccounts) platform.Env {
	if k != "codex" {
		return env
	}
	if ctx == nil {
		ctx = &core.Config{}
	}
	native := core.TransportMode(ctx, env) == "hc"
	configDir, found := "", false
	for _, role := range probeRoles(ctx, env, cwd) {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind != k {
			continue
		}
		asks := spec != "" && (res.ModelSpec == spec || slices.Contains(res.LaneModels, spec))
		if !found || asks {
			configDir, found = "", true
			if native {
				configDir = res.ConfigDir
			}
		}
		if asks {
			break
		}
	}
	return accounts.Of(k, configDir).Env
}

// probeRoles lists the roles a spawn can open: those of the lanes, or every
// role file with lanes=off.
func probeRoles(ctx *core.Config, env platform.Env, cwd string) []string {
	var roles []string
	add := func(role string) {
		if role = strings.TrimSpace(role); role != "" && role != "planner" && !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			for _, role := range strings.Split(core.LaneRolesCSV(ctx, lane, env), ",") {
				add(role)
			}
		}
		return roles
	}
	for _, dir := range core.RoleDirs(env, cwd) {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if role, ok := strings.CutSuffix(entry.Name(), ".md"); ok && !entry.IsDir() && !strings.HasSuffix(role, ".append") {
				add(role)
			}
		}
	}
	return roles
}

func probeDefaultModel(ctx *core.Config, k string, env platform.Env, cwd string, accounts *spawn.ConfiguredAccounts) string {
	m := probeModelSpec(ctx, k, env)
	if m != "" && (k == "codex" || k == "agy" || k == "grok") {
		resolved, e := kinds.ResolveModel(k, m, "", probeAccountEnv(ctx, k, m, env, cwd, accounts), nil)
		if e != nil {
			return ""
		}
		m = resolved
	}
	return m
}

// probeModelSpec is the configured default model of kind k, before resolution.
func probeModelSpec(ctx *core.Config, k string, env platform.Env) string {
	if m := core.Cfg(ctx, "model_"+k+"_worker", "", env); m != "" {
		return m
	}
	return core.Cfg(ctx, "model_"+k, "", env)
}

var probeAgySelectorRE = regexp.MustCompile(`^[A-Za-z0-9]+(?:[.-][A-Za-z0-9]+)*$`)

func probeAgyModel(model, source string, timeout int, env platform.Env, cwd string) Probe {
	const maxSeconds = int64((1<<63 - 1) / time.Second)
	budget := time.Duration(min(int64(timeout), maxSeconds)) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	model = kinds.ResolveAgyProbeModel(ctx, model, env, probeRunCLI)
	return probeOneWithContext(ctx, "agy", model, source, timeout, env, cwd)
}

func probeArgs(k, m string) []string {
	ma := kinds.KindModelArgs(k, m, "", nil)
	switch k {
	case "claude":
		return append([]string{"-p", ProbePrompt}, ma...)
	case "codex":
		return append(append([]string{"exec"}, ma...), ProbePrompt)
	case "grok", "agy":
		return append(append([]string{"-p", ProbePrompt}, ma...), nil...)
	case "pi":
		return append(append([]string{"-p", "--no-session", ProbePrompt}, ma...), nil...)
	case "opencode":
		return append(append([]string{"run", ProbePrompt}, ma...), nil...)
	case "omp":
		approval, _ := kinds.OMPApprovalArgs("ask")
		args := append([]string{"-p", "--no-session", "--no-tools"}, approval...)
		return append(append(args, ma...), "--", ProbePrompt)
	default:
		return []string{ProbePrompt}
	}
}

func probeOne(ctx *core.Config, k, m, source string, timeout int, env platform.Env, cwd string) Probe {
	return probeOneWithContext(nil, k, m, source, timeout, env, cwd)
}

func probeOneWithContext(ctx context.Context, k, m, source string, timeout int, env platform.Env, cwd string) Probe {
	timedOut := func() Probe {
		return Probe{k, m, "error", fmt.Sprintf("timeout after %ds%s", timeout, timeoutRetryHint), source}
	}
	opts := platform.RunOptions{Context: ctx, Env: env, Cwd: cwd, OutputFiles: true}
	if ctx == nil {
		opts.TimeoutMs = timeout * 1000
	} else {
		deadline, _ := ctx.Deadline()
		remaining := time.Until(deadline).Milliseconds()
		if ctx.Err() != nil || remaining <= 0 {
			return timedOut()
		}
		opts.TimeoutMs = int(min(remaining, int64(^uint(0)>>1)))
	}
	exe := kinds.KindExe(k)
	if _, ok := platform.FindExecutable(exe, env, platform.Current()); !ok {
		return Probe{k, m, "error", "not installed", source}
	}
	r := probeRunCLI(exe, probeArgs(k, m), opts)
	combined := r.Stdout + r.Stderr
	if r.TimedOut || (r.Status == nil && (r.Signal != "" || (ctx != nil && ctx.Err() != nil))) {
		return timedOut()
	}
	for _, line := range strings.Split(combined, "\n") {
		if noAuthRE.MatchString(line) {
			return Probe{k, m, "no-auth", "not authenticated", source}
		}
	}
	if q := provider.QuotaDetect("idle", combined); q != nil {
		cause := "quota exhausted"
		if len(q) > 1 {
			v := provider.RenewalValue(q[1])
			if v != "" {
				cause += "; renews " + text.RedactSecrets(v)
			}
		}
		return Probe{k, m, "quota", cause, source}
	}
	if r.Status != nil && *r.Status == 0 {
		return Probe{k, m, "ready", "", source}
	}
	code := 126
	if r.Status != nil {
		code = *r.Status
	} else if r.Error == "ENOENT" {
		code = 127
	}
	return Probe{k, m, "error", fmt.Sprintf("exit %d", code), source}
}

func CmdProbe(args []string, ctx *core.Config, env platform.Env, cwd string) {
	accounts := spawn.NewConfiguredAccounts(ctx, env, cwd, "codex")
	kind, model, spec, to := "", "", "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--kind" || a == "--model" || a == "--timeout" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				platform.DieFriction("setup --probe: "+a+" expects a value", 2)
			}
			i++
			switch a {
			case "--kind":
				kind = args[i]
			case "--model":
				model = args[i]
			case "--timeout":
				to = args[i]
			}
		} else {
			platform.DieFriction(fmt.Sprintf("setup --probe: unknown option '%s'", a), 2)
		}
	}
	if model != "" && kind == "" {
		platform.DieFriction("setup --probe: --model needs --kind (probe one kind/model: --kind K --model M)", 2)
	}
	// SOHO_PROBE_TIMEOUT and --timeout win over the kind defaults; an
	// invalid value dies 2 before any probe CLI runs (the variable is checked
	// first, as before).
	envTimeout := 0
	if v := env.Get("SOHO_PROBE_TIMEOUT"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || n < 1 || strconv.Itoa(n) != v {
			platform.DieFriction("setup --probe: timeout must be a whole number of seconds ≥ 1", 2)
		}
		envTimeout = n
	}
	flagTimeout := 0
	if to != "" {
		n, e := strconv.Atoi(to)
		if e != nil || n < 1 || strconv.Itoa(n) != to {
			platform.DieFriction("setup --probe: timeout must be a whole number of seconds ≥ 1", 2)
		}
		flagTimeout = n
	}
	explicitAgySelector := kind == "agy" && probeAgySelectorRE.MatchString(model)
	if kind != "" {
		if retired := agentexec.RetiredKind(kind); retired != "" {
			platform.DieFriction("setup --probe: "+agentexec.RetiredMessage(retired), 2)
		}
		found := false
		for _, k := range kinds.KnownKinds {
			if kind == k {
				found = true
			}
		}
		if !found {
			platform.DieFriction(fmt.Sprintf("setup --probe: unknown kind '%s' (see: kinds)", kind), 2)
		}
		if kind == "fx" || kind == "crush" {
			platform.DieFriction(fmt.Sprintf("setup --probe: kind '%s' does not support provider probing", kind), 2)
		}
		if spec = model; model == "" {
			spec = probeModelSpec(ctx, kind, env)
			model = probeDefaultModel(ctx, kind, env, cwd, accounts)
		}
	}
	type pair struct{ k, m, s, spec string }
	pairs := []pair{}
	skipped := []any{}
	if kind != "" {
		pairs = append(pairs, pair{kind, model, "configured", spec})
	} else {
		for _, k := range kinds.KnownKinds {
			// OMP requires explicit selection; Fx and Crush have no provider probe.
			if k == "omp" || k == "fx" || k == "crush" {
				continue
			}
			pairs = append(pairs, pair{k, probeDefaultModel(ctx, k, env, cwd, accounts), "configured", probeModelSpec(ctx, k, env)})
		}
		for _, k := range []string{"pi", "opencode"} {
			if _, ok := platform.FindExecutable(k, env, platform.Current()); !ok {
				continue
			}
			own := kinds.PiOwnModels(env)
			if k == "opencode" {
				own = kinds.OpencodeOwnModels(env, cwd)
			}
			n := 0
			for _, m := range own {
				if m.ID == "" {
					continue
				}
				n++
				if n <= 5 {
					pairs = append(pairs, pair{k, m.ID, "custom", m.ID})
				} else {
					skipped = append(skipped, jsonjs.O("kind", k, "id", m.ID))
				}
			}
		}
	}
	probes := make([]any, 0, len(pairs))
	for _, p := range pairs {
		timeout := probeKindDefaultTimeout(p.k)
		if envTimeout > 0 {
			timeout = envTimeout
		}
		if flagTimeout > 0 {
			timeout = flagTimeout
		}
		var result Probe
		if explicitAgySelector {
			result = probeAgyModel(p.m, p.s, timeout, env, cwd)
		} else {
			result = probeOne(ctx, p.k, p.m, p.s, timeout, probeAccountEnv(ctx, p.k, p.spec, env, cwd, accounts), cwd)
		}
		probes = append(probes, jsonjs.O("kind", result.Kind, "model", result.Model, "status", result.Status, "cause", result.Cause, "source", result.Source))
	}
	if skipped == nil {
		skipped = []any{}
	}
	_, _ = io.WriteString(platform.Stdout, jsonjs.StringifyIndent(jsonjs.O("probes", probes, "skipped_custom", skipped), 2)+"\n")
}
