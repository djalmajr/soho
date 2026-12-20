package cli

import (
	"fmt"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

const envVersionTimeoutMs = 10000

func envRun(exe string, args []string, env platform.Env) platform.RunResult {
	return platform.RunCli(exe, args, platform.RunOptions{Env: env, TimeoutMs: envVersionTimeoutMs})
}
func versionOr(result platform.RunResult, fallback string) string {
	if result.NotFound || result.TimedOut || result.Error != "" || result.Status == nil || *result.Status != 0 {
		return fallback
	}
	return strings.TrimRight(result.Stdout, "\n")
}
func kindVersion(result platform.RunResult) string {
	if result.NotFound || result.TimedOut || result.Error != "" || result.Status == nil || *result.Status != 0 {
		return "?"
	}
	return strings.Split(result.Stdout, "\n")[0]
}
func uname(args ...string) string {
	for _, command := range []string{"/usr/bin/uname", "/bin/uname"} {
		out, err := exec.Command(command, args...).Output()
		if err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	return "unknown"
}
func cmdEnv(ctx *core.Config, env platform.Env, cwd string) {
	lines := []string{}
	lines = append(lines, "soho: "+sohoEnvVersion(env))
	lines = append(lines, "herdr: "+versionOr(envRun("herdr", []string{"--version"}, env), "unknown"))
	osType := uname("-s")
	if osType == "unknown" {
		osType = map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows_NT"}[runtime.GOOS]
	}
	osRelease := uname("-r")
	osMachine := uname("-m")
	if osMachine == "unknown" {
		osMachine = runtime.GOARCH
	}
	lines = append(lines, fmt.Sprintf("os: %s %s (%s)", osType, osRelease, osMachine))
	lines = append(lines, "runtime: go "+runtime.Version())
	skillDir, skillOrigin := platform.SkillDirSource(env)
	lines = append(lines, "skill dir: "+skillDir+" ("+skillOrigin+")")
	for _, kind := range kinds.KnownKinds {
		exe := kinds.KindExe(kind)
		if _, ok := platform.FindExecutable(exe, env, platform.Current()); !ok {
			continue
		}
		lines = append(lines, "kind "+kind+": "+kindVersion(envRun(exe, []string{"--version"}, env)))
	}
	lines = append(lines, fmt.Sprintf("config: layout=%s reuse_workers=%s approvals=%s auto_approve=%s brief_lint=%s", core.Cfg(ctx, "layout", "split", env), core.Cfg(ctx, "reuse_workers", "on", env), core.Cfg(ctx, "approvals", "auto", env), core.Cfg(ctx, "auto_approve", "off", env), core.Cfg(ctx, "brief_lint", "warn", env)))
	_, _ = fmt.Fprintln(platform.Stdout, strings.Join(lines, "\n"))
	_ = cwd
}

// envBuildInfo is the subset of the binary's Go build info that
// sohoEnvVersion prints: the VCS revision, time and modified flag the
// toolchain stamps into a build made from a checkout.
type envBuildInfo struct {
	revision string
	time     string
	modified bool
}

// readEnvBuildInfo reads this binary's build info. Tests replace it to
// inject a revision, time and modified flag without building a binary.
var readEnvBuildInfo = func() envBuildInfo {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return envBuildInfo{}
	}
	var out envBuildInfo
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			out.revision = setting.Value
		case "vcs.time":
			out.time = setting.Value
		case "vcs.modified":
			out.modified = setting.Value == "true"
		}
	}
	return out
}

// sohoEnvVersion is the version text after "soho: " in the env output.
// When the build info carries a VCS revision, it prints the binary's own
// revision (first 8 characters) and build date, plus " (modified)" for a
// dirty tree, preceded by the ldflags version on a release build. Only
// without a build-info revision does it fall back to the skill dir's
// git log, and then to versionText, as env printed before.
func sohoEnvVersion(env platform.Env) string {
	if info := readEnvBuildInfo(); info.revision != "" {
		revision := info.revision
		if len(revision) > 8 {
			revision = revision[:8]
		}
		parts := []string{}
		if version != "" && version != "dev" {
			parts = append(parts, version)
		}
		parts = append(parts, revision)
		if date := envBuildInfoDate(info.time); date != "" {
			parts = append(parts, date)
		}
		text := strings.Join(parts, " ")
		if info.modified {
			text += " (modified)"
		}
		return text
	}
	// The skill dir's own log, never an inherited repository's (SOH-879).
	return versionOr(envRun("git", []string{"-C", platform.SkillDir(env), "log", "-1", "--format=%h %cs"}, platform.Env(gitenv.Scrub(env))), strings.TrimPrefix(strings.TrimSpace(versionText(version, vcsRevision())), "soho "))
}

// envBuildInfoDate formats a vcs.time build setting as YYYY-MM-DD. The
// toolchain stamps RFC 3339; anything else keeps its first 10 characters
// when it has them, so a stamped date never grows a time suffix.
func envBuildInfoDate(stamped string) string {
	if parsed, err := time.Parse(time.RFC3339, stamped); err == nil {
		return parsed.Format("2006-01-02")
	}
	if len(stamped) >= 10 {
		return stamped[:10]
	}
	return stamped
}
