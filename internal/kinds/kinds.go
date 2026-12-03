package kinds

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/platform"
)

var KnownKinds = []string{"claude", "codex", "grok", "agy", "gemini", "cursor", "pi", "opencode", "omp", "fx", "crush"}
var families = []string{"anthropic", "openai", "xai", "google", "alibaba"}

func KindFamily(kind string) string {
	switch kind {
	case "claude":
		return "anthropic"
	case "codex":
		return "openai"
	case "grok":
		return "xai"
	case "agy", "gemini":
		return "google"
	default:
		return "unknown"
	}
}

func KindFamilyDisplay(kind string) string {
	if kind == "agy" || kind == "cursor" || kind == "pi" || kind == "opencode" || kind == "omp" || kind == "fx" || kind == "crush" {
		return "by model"
	}
	return KindFamily(kind)
}

func AgentFamily(kind, model string) string {
	fam := KindFamily(kind)
	if model == "" || (kind != "agy" && fam != "unknown") {
		return fam
	}
	parts := strings.Split(model, "/")
	for _, part := range parts {
		for _, known := range families {
			if part == known {
				return part
			}
		}
	}
	last := parts[len(parts)-1]
	switch {
	case strings.HasPrefix(strings.ToLower(last), "qwen"):
		return "alibaba"
	case strings.HasPrefix(last, "claude-"):
		return "anthropic"
	case strings.HasPrefix(last, "gpt-") || strings.Contains(last, "codex"):
		return "openai"
	case strings.HasPrefix(last, "grok-"):
		return "xai"
	case strings.HasPrefix(last, "gemini-"):
		return "google"
	default:
		return fam
	}
}

func KindExe(kind string) string {
	return agentexec.Executable(kind)
}

func EffortRank(effort string) int {
	switch effort {
	case "low":
		return 1
	case "medium":
		return 2
	case "high":
		return 3
	case "xhigh":
		return 4
	case "max":
		return 5
	default:
		return 0
	}
}

func KindEffortCeiling(kind string) string {
	switch kind {
	case "claude", "pi", "codex", "omp":
		return "max"
	case "cursor", "grok":
		return "xhigh"
	case "agy":
		return "high"
	default:
		// gemini: the official Gemini CLI exposes no effort flag, so no
		// ceiling applies (GitHub #565); KindEffortArgs warns and ignores.
		return ""
	}
}

func ClampTo(effort, ceiling string) string {
	if ceiling != "" && EffortRank(effort) > EffortRank(ceiling) {
		return ceiling
	}
	return effort
}

type WarnFunc func(string)

func DefaultWarn(msg string) { _, _ = fmt.Fprintf(platform.Stderr, "soho: warning: %s\n", msg) }

func KindEffortArgs(kind, effort, model string, env platform.Env, warn WarnFunc) []string {
	if effort == "" {
		return nil
	}
	if warn == nil {
		warn = DefaultWarn
	}
	switch kind {
	case "claude":
		return []string{"--effort", effort}
	case "codex":
		return []string{"-c", `model_reasoning_effort="` + effort + `"`}
	case "grok":
		return []string{"--reasoning-effort", effort}
	case "agy":
		if effortSuffix(model) {
			return nil
		}
		if model == "" || strings.HasPrefix(model, "gemini") {
			return []string{"--effort", effort}
		}
		warn(fmt.Sprintf("agy model '%s' takes no --effort; effort '%s' ignored", model, effort))
		return nil
	case "gemini":
		// The official Gemini CLI (0.71.0 reference) has no effort flag at
		// all: the former `--effort` emission was an Agy assumption and the
		// CLI rejects it at parse time (GitHub #565).
		warn(fmt.Sprintf("gemini takes no effort flag (the official Gemini CLI has none); effort '%s' ignored", effort))
		return nil
	case "cursor":
		if model != "" {
			return []string{"--model", CursorModelWithEffort(model, effort, env, warn)}
		}
		warn("cursor ignores --effort without --model (pick an id from: cursor-agent --list-models)")
	case "pi", "omp":
		return []string{"--thinking", effort}
	case "fx":
		return []string{"--effort", effort}
	case "crush":
		// The crush TUI takes no effort flag (--reasoning-effort is
		// `crush run` syntax only). A supported effort rides the isolated
		// launch profile's config pin; the spawn's crush profile resolver
		// has already refused every effort the pin does not carry.
		return nil
	case "opencode":
		warn(fmt.Sprintf("opencode TUI takes no effort flag (--variant is only in 'opencode run'); effort '%s' ignored", effort))
	default:
		warn(fmt.Sprintf("no effort mapping for kind '%s'; effort ignored (pass the native flag after --)", kind))
	}
	return nil
}

// KindMcpArgs translates the per-spawn MCP choice into the kind's static
// per-process flag (DJA-392): mcp=none turns the user's MCP servers off for
// this process, inherit (or anything else) changes nothing. The ok result
// reports whether the kind has a static flag at all: when it does not, the
// caller warns once and the agent keeps the user's MCP servers. Codex has
// no static flag — its off args are dynamic (one
// -c mcp_servers.<name>.enabled=false pair per enabled server, built by the
// spawn from `codex mcp list --json`) — so it reports not-ok for mcp=none
// and the spawn handles it.
func KindMcpArgs(kind, mcp string) (args []string, ok bool) {
	if mcp != "none" {
		return nil, true
	}
	switch kind {
	case "claude":
		return []string{"--strict-mcp-config"}, true
	case "pi":
		return []string{"--no-mcp"}, true
	case "crush":
		// crush has no MCP-off launch flag; the off switch is the env
		// profile (CRUSH_GLOBAL_CONFIG + CRUSH_GLOBAL_DATA + a private
		// --data-dir) the spawn's crush launch profile carries.
		return nil, true
	default:
		return nil, false
	}
}

// McpCapability is the authority of a capability observation. Inconclusive is
// deliberately distinct from Unsupported: only a successful help read without
// the option is an authoritative negative.
type McpCapability uint8

const (
	McpCapabilityInconclusive McpCapability = iota
	McpCapabilitySupported
	McpCapabilityUnsupported
)

const piMcpProbeTimeoutMs = 2000

// piHelpHeading recognizes the pi invocation line, not an arbitrary Usage
// banner from a wrapper. The option block alone is only a structure marker.
func piHelpHeading(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	if strings.HasPrefix(lower, "usage:") {
		rest := strings.TrimSpace(strings.TrimPrefix(lower, "usage:"))
		return rest == "pi" || strings.HasPrefix(rest, "pi ") || strings.HasPrefix(rest, "pi\t") || strings.HasPrefix(rest, "pi[")
	}
	return lower == "pi" || strings.HasPrefix(lower, "pi ") || strings.HasPrefix(lower, "pi\t")
}

// piOptionTokens reads indented option declarations, never prose or an
// indented diagnostic. A standalone short-alias declaration is still help.
func piOptionTokens(line string) []string {
	if line == "" || line == strings.TrimLeft(line, " \t") {
		return nil
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil
	}
	first := strings.Trim(fields[0], ",.;:()[]")
	// An indented example starts with the program name (or a word), not an
	// option, so neither it nor its later flags are declarations.
	if !strings.HasPrefix(first, "-") {
		return nil
	}
	second := strings.ToLower(strings.Trim(fields[1], ",.;:()[]"))
	for _, diagnostic := range []string{"is", "was", "does", "did", "not", "cannot"} {
		if second == diagnostic {
			return nil
		}
	}
	if !strings.HasPrefix(second, "-") {
		return []string{first}
	}
	// A short alias only precedes a long flag when the raw token carries
	// the separating comma: "-n, --no-mcp", never "-n --no-mcp".
	if !strings.HasPrefix(first, "--") && !strings.HasSuffix(strings.TrimSpace(fields[0]), ",") {
		return nil
	}
	return []string{first, second}
}

// PiNoMcpCapabilityProgram runs one bounded --help query against the exact
// resolved program and reads both output streams without trimming leading
// indentation. An authoritative absence needs a complete Pi usage token and
// at least one real option declaration; a supported option can stand alone.
// Wrappers, empty option blocks, diagnostics and generic banners stay
// inconclusive.
func PiNoMcpCapabilityProgram(env platform.Env, cwd, program string) McpCapability {
	res := platform.RunExecutable(program, []string{"--help"}, platform.RunOptions{Env: env, TimeoutMs: piMcpProbeTimeoutMs, Cwd: cwd})
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 {
		return McpCapabilityInconclusive
	}
	output := res.Stdout
	if res.Stderr != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += res.Stderr
	}
	if strings.TrimSpace(output) == "" {
		return McpCapabilityInconclusive
	}
	piHelp, optionFound, supported := false, false, false
	for _, line := range strings.Split(output, "\n") {
		if piHelpHeading(line) {
			piHelp = true
		}
		for _, token := range piOptionTokens(line) {
			optionFound = true
			if token == "--no-mcp" {
				supported = true
			}
		}
	}
	if supported {
		return McpCapabilitySupported
	}
	if piHelp && optionFound {
		return McpCapabilityUnsupported
	}
	return McpCapabilityInconclusive
}

// KindMcpOff reports whether the kind can turn the user's MCP servers off
// per process (the `soho kinds` table column): claude and pi through a
// static flag, codex through a per-server override built from its live
// listing, fx through a private FX_HOME environment override built by the
// native launch profile, and crush through a private config/data environment
// built by its isolated launch profile. All count.
func KindMcpOff(kind string) bool {
	switch kind {
	case "claude", "codex", "pi", "fx", "crush":
		return true
	default:
		return false
	}
}

func KindModelArgs(kind, model, effort string, warn WarnFunc) []string {
	if model == "" {
		return nil
	}
	if warn == nil {
		warn = DefaultWarn
	}
	switch kind {
	case "claude", "agy", "gemini", "grok", "cursor", "pi", "omp", "fx":
		if kind == "cursor" && effort != "" {
			return nil
		}
		return []string{"--model", model}
	case "codex", "opencode":
		return []string{"-m", model}
	case "crush":
		warn("crush TUI takes no model flag (-m/--model is 'crush run' syntax); a configured model pins through the worker's isolated crush config layer")
		return nil
	default:
		warn(fmt.Sprintf("no model mapping for kind '%s'; model ignored", kind))
		return nil
	}
}

// CodexApprovalOverrideFlag returns the first native sandbox or approval flag.
// Short options must be exact tokens; long options also accept =value.
func CodexApprovalOverrideFlag(args []string) string {
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		switch flag {
		case "-s", "-a":
			if arg == flag {
				return flag
			}
		case "--sandbox", "--ask-for-approval", "--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--approve-for-me":
			return flag
		}
	}
	return ""
}

// OMPApprovalArgs maps the OMP modes with an explicit SoHo equivalent.
func OMPApprovalArgs(mode string) ([]string, error) {
	switch mode {
	case "ask":
		return []string{"--approval-mode", "always-ask"}, nil
	case "edits":
		return []string{"--approval-mode", "write"}, nil
	case "full":
		return []string{"--approval-mode", "yolo"}, nil
	default:
		return nil, fmt.Errorf("omp requires approvals ask, edits, or full")
	}
}

// FxApprovalArgs maps the approval modes with an explicit fx equivalent. fx
// takes --permission-mode ask, auto or full-access; it has no edits tier, so
// one refuses rather than launching a process wider than reported. An unset
// mode passes no flag: fx keeps its own configured default.
func FxApprovalArgs(mode string) ([]string, error) {
	switch mode {
	case "":
		return nil, nil
	case "ask":
		return []string{"--permission-mode", "ask"}, nil
	case "auto":
		return []string{"--permission-mode", "auto"}, nil
	case "full", "unsandboxed":
		return []string{"--permission-mode", "full-access"}, nil
	case "edits":
		return nil, fmt.Errorf("fx has no edits approval mode (ask|auto|full)")
	default:
		return nil, fmt.Errorf("invalid approvals '%s' (ask|auto|full)", mode)
	}
}

// CrushApprovalArgs maps an approval mode onto crush 0.104.0's interactive
// tiers: ask starts with no flag (the verified default posture), auto maps
// to the single -y (skip prompts, block dangerous) and full or unsandboxed
// to -yy (allow them too). crush has no edits tier between ask and -y, so
// edits refuses rather than silently broadening it to -y; every narrower
// tier the executable cannot implement refuses the same way.
func CrushApprovalArgs(mode string, warn WarnFunc) ([]string, error) {
	if warn == nil {
		warn = DefaultWarn
	}
	if mode == "" || mode == "ask" {
		return nil, nil
	}
	if mode != "edits" && mode != "auto" && mode != "full" && mode != "unsandboxed" {
		return nil, fmt.Errorf("invalid approvals '%s' (ask|edits|full)", mode)
	}
	if mode == "edits" {
		return nil, fmt.Errorf("crush has no edits approval tier (its interactive tiers are ask, auto with -y and unrestricted with -yy); use ask, auto or full")
	}
	if mode == "unsandboxed" {
		warn("crush has no separate sandbox switch; approvals=unsandboxed runs as full")
	}
	if mode == "auto" {
		return []string{"-y"}, nil
	}
	return []string{"-yy"}, nil
}

func KindApprovalArgs(kind, mode string, warn WarnFunc) ([]string, error) {
	if kind == "omp" {
		return OMPApprovalArgs(mode)
	}
	if kind == "fx" {
		return FxApprovalArgs(mode)
	}
	if kind == "crush" {
		return CrushApprovalArgs(mode, warn)
	}
	if mode == "" || mode == "ask" {
		return nil, nil
	}
	if mode != "edits" && mode != "auto" && mode != "full" && mode != "unsandboxed" {
		return nil, fmt.Errorf("invalid approvals '%s' (ask|edits|full)", mode)
	}
	if warn == nil {
		warn = DefaultWarn
	}
	if mode == "auto" && kind == "gemini" {
		warn("gemini has no verified auto mode; approvals=auto runs as edits")
		mode = "edits"
	}
	if mode == "unsandboxed" {
		switch kind {
		case "codex":
			return []string{"-s", "danger-full-access", "-a", "never"}, nil
		case "cursor":
			return []string{"--trust", "--force", "--approve-mcps", "--sandbox", "disabled"}, nil
		case "claude":
		default:
			warn(fmt.Sprintf("%s has no separate sandbox switch; approvals=unsandboxed runs as full", kind))
		}
		mode = "full"
	}
	values := map[string][]string{
		"claude:auto": {"--permission-mode", "auto"}, "grok:auto": {"--permission-mode", "auto"},
		"codex:auto": {"--approve-for-me"}, "cursor:auto": {"--trust", "--auto-review"},
		"agy:auto": {"--mode", "auto"}, "opencode:auto": {"--auto"},
		"claude:edits": {"--permission-mode", "acceptEdits"}, "claude:full": {"--permission-mode", "bypassPermissions", "--settings", `{"enableAllProjectMcpServers":true}`},
		"codex:edits": {"-s", "workspace-write", "-a", "on-request"}, "codex:full": {"-s", "workspace-write", "-a", "never"},
		"grok:edits": {"--permission-mode", "acceptEdits"}, "grok:full": {"--permission-mode", "bypassPermissions", "--always-approve"},
		"agy:edits": {"--mode", "accept-edits"}, "gemini:edits": {"--approval-mode", "auto_edit"},
		"agy:full": {"--dangerously-skip-permissions"}, "gemini:full": {"--approval-mode", "yolo"},
		"cursor:edits": {"--trust", "--auto-review"}, "cursor:full": {"--trust", "--force", "--approve-mcps"},
		"opencode:full": {"--auto"},
	}
	key := kind + ":" + mode
	if args, ok := values[key]; ok {
		return append([]string(nil), args...), nil
	}
	switch key {
	case "pi:full", "pi:auto":
		return nil, nil
	case "pi:edits":
		warn("pi has no approval prompts (its tools run as-is); approvals=edits is a no-op (restrict tools with --tools/--exclude-tools after --)")
	case "opencode:edits":
		warn("opencode has no edits approvals flag; use approvals=full (--auto) or per-tool permissions in opencode.json")
	default:
		warn(fmt.Sprintf("no approvals mapping for kind '%s'; pass the native flag after --", kind))
	}
	return nil, nil
}

func KindContextArgs(kind, mode string) []string {
	if mode != "lean" {
		return nil
	}
	switch kind {
	case "codex":
		return []string{"-c", "project_doc_max_bytes=0"}
	case "claude":
		return []string{"--disable-slash-commands"}
	default:
		return nil
	}
}

func KindSummary(kind string) string {
	switch kind {
	case "grok":
		return "Best at writing code, bulk edits, and research. Recommended for implementation and research."
	case "cursor":
		return "Also runs Grok models. Second choice for implementation and research."
	case "codex":
		return "Strong at review and judgement. Recommended for review when implementation uses Grok or Cursor."
	case "claude":
		return "Strong at security review and at leading the team. Recommended for security review, and for review when Codex is not installed."
	case "agy":
		return "Reads screens well. Recommended for design and visual checks."
	case "gemini":
		return "Same screen-reading family as agy. Use for design and visual checks when agy is not installed."
	case "pi":
		return "Generic multi-model harness (pi). Set a provider/model id in the config; effort via --thinking; it has no approval prompts."
	case "omp":
		return "Generic multi-model harness (omp) with explicit approval modes. Available for an explicit setup probe."
	case "opencode":
		return "Generic multi-model harness (opencode). Set a provider/model id in the config; its TUI maps no effort flag; unattended runs use --auto."
	default:
		return "Installed assistant. Use it when a recommended one is not installed."
	}
}

func CmdKinds(env platform.Env, platformName string) {
	row := func(a, b, c, d, e, f string) string {
		return fmt.Sprintf("%-8s %-13s %-10s %-8s %-9s %s", a, b, c, d, e, f)
	}
	lines := []string{row("KIND", "EXECUTABLE", "FAMILY", "EFFORT", "INSTALLED", "MCP")}
	for _, k := range KnownKinds {
		installed := "no"
		if _, ok := platform.FindExecutable(KindExe(k), env, platformName); ok {
			installed = "yes"
		}
		mcp := "no"
		if KindMcpOff(k) {
			mcp = "yes"
		}
		lines = append(lines, row(k, KindExe(k), KindFamilyDisplay(k), KindEffortCeiling(k), installed, mcp))
	}
	_, _ = fmt.Fprintln(platform.Stdout, strings.Join(lines, "\n"))
}

func effortSuffix(model string) bool {
	for _, suffix := range []string{"-minimal", "-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(model, suffix) {
			return true
		}
	}
	return false
}
