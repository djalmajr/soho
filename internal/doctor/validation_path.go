package doctor

// SOH-781 stage b: the VALIDATION.md worker PATH check. Every command layer
// of the project's VALIDATION.md names a program a worker must run, and a
// native Core worker inherits the Core environment — with login_shell off by
// default nothing prepends the user's tool directories, so a tool outside
// that environment never reaches it (the card's ~/.bun/bin case). This check
// warns once per missing program and points at worker.path_prepend (stage
// a), the key that prepends directories to the worker PATH at exec. It is
// warn-only: it reads the file through the shared reader (validation.Parse,
// parse behavior unchanged), never runs a command from VALIDATION.md, never
// writes, and prints nothing when there is no VALIDATION.md, no command
// layer or no program to check.

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/platform"
	setupcmd "github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/validation"
)

const (
	// validationPathUnavailable is the single line printed when the worker
	// PATH cannot be obtained: no program is checked, and no other line of
	// this check prints.
	validationPathUnavailable = "doctor: worker PATH unavailable; VALIDATION.md programs not checked"

	// validationPathReadLimit is the 1 MiB read bound of this check — the
	// bound validation.Check applies to the same file.
	validationPathReadLimit = 1 << 20

	// validationPathPrependKey is the loader's normalized spelling of
	// worker.path_prepend, the key stage a resolves at spawn.
	validationPathPrependKey = "worker_path_prepend"
)

// validationPathWrappers are the command tokens that wrap the real program:
// the token after them is the program the command runs (SOH-781 stage b,
// decision 1).
var validationPathWrappers = map[string]bool{"env": true, "exec": true, "sudo": true}

// validationPathBuiltins are the shell builtins a command may lead with: a
// token of this set names no program on the PATH (decision 1) and ends the
// scan — the command is not checked and draws no warning (correction round
// decision 5).
var validationPathBuiltins = map[string]bool{"cd": true, "test": true, "[": true, "echo": true, "true": true, "set": true}

// workerCorePathProbe reads the Core environment PATH through one bounded
// `hc exec` probe, the way piKeyProbeCore probes a variable's presence in
// the Core environment (SOH-781 stage a): the Core environment is never read
// directly, only probed. It returns the PATH and true only when the probe
// exits 0; every other outcome — hc missing, timeout, transport error, a
// signal, a non-zero exit — is ("", false): the worker PATH cannot be
// computed. A test replaces it to count and script the probe.
var workerCorePathProbe = func(env platform.Env) (string, bool) {
	probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := hc.New(env).Launch(probeCtx, env, "exec", "--timeout", "5", "sh", "-c", `printf '%s' "$PATH"`)
	if probeCtx.Err() != nil || result.NotFound || result.TimedOut || result.Error != "" || result.Signal != "" || result.Status == nil || *result.Status != 0 {
		return "", false
	}
	return strings.TrimSpace(result.Stdout), true
}

// doctorValidationPath is the SOH-781 stage b check: for every command-kind
// layer of the project's VALIDATION.md it takes the first program token of
// the command and warns once per missing program that it is not on the
// worker PATH — the PATH soho can compute (decision 2): under
// transport=hc the Core environment PATH from the probe with the
// worker.path_prepend directories in front, the prepend stage a applies at
// exec; on the legacy transport the caller's PATH, where stage a does not
// apply the key. When that PATH cannot be obtained it prints one line and
// checks nothing. No VALIDATION.md, no command layer and a template
// placeholder print nothing; a file this check cannot read prints nothing —
// the VALIDATION.md check above carries the file's own warning. Under a
// local setup the check is silent too, following the other VALIDATION.md
// checks (correction round decision 6). A relative path token resolves
// against the project root, never against the process cwd (review F1).
func doctorValidationPath(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if validationPathLocalSetup(ctx, env, cwd) {
		return
	}
	root := platform.ProjectRoot(env, cwd)
	file, err := platform.OpenRegularFile(filepath.Join(root, "VALIDATION.md"))
	if err != nil {
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, validationPathReadLimit+1))
	if err != nil || len(raw) > validationPathReadLimit {
		return
	}
	doc := validation.Parse(platform.DecodeText(raw))
	if !hasValidationPathCommand(doc) {
		return
	}
	workerEnv, ok := workerValidationEnv(ctx, env)
	if !ok {
		s.Warning(validationPathUnavailable)
		return
	}
	warned := make(map[string]bool)
	for _, layer := range doc.Layers {
		if layer.Kind != "command" || validation.IsPlaceholder(layer.Value) {
			continue
		}
		program := validationPathFirstProgram(layer.Value)
		if program == "" || warned[program] {
			continue
		}
		if validationPathProgramFound(program, workerEnv, root) {
			continue
		}
		warned[program] = true
		s.Warning(fmt.Sprintf("doctor: VALIDATION.md layer '%s' runs '%s', which is not on the worker PATH; add its directory to worker.path_prepend", layer.Name, program))
	}
}

// hasValidationPathCommand reports whether the document carries at least one
// command-kind layer that is not a template placeholder: the only layers
// whose program this check can look up.
func hasValidationPathCommand(doc validation.Document) bool {
	for _, layer := range doc.Layers {
		if layer.Kind == "command" && !validation.IsPlaceholder(layer.Value) {
			return true
		}
	}
	return false
}

// workerValidationEnv returns the environment whose PATH is the worker PATH
// the check resolves programs against (decision 2), or false when that PATH
// cannot be obtained: under transport=hc the Core environment PATH from the
// probe with the worker.path_prepend directories in front; on the legacy
// transport the caller's PATH, read the way platform.FindExecutable reads it.
// An empty PATH counts as unobtainable: it carries no directory to search.
func workerValidationEnv(ctx *core.Config, env platform.Env) (platform.Env, bool) {
	if core.TransportMode(ctx, env) == "hc" {
		corePath, ok := workerCorePathProbe(env)
		if !ok || corePath == "" {
			return nil, false
		}
		return envWithPath(env, validationPathPrependDirs(ctx, env), corePath), true
	}
	callerPath := envPathValue(env)
	if callerPath == "" {
		return nil, false
	}
	return envWithPath(env, nil, callerPath), true
}

// validationPathLocalSetup is the local-setup decision the doctor's setup
// checks take (doctorSetupMemo.local, validation.go): an explicit
// setup_target=local, or a local setup written because the repository
// tracks no soho file. Under it this check is silent too — no program
// warning and no unavailable line (correction round decision 6). The run's
// memo cannot be shared with the three setup checks because the call site
// lives outside this file, so the decision is recomputed here.
func validationPathLocalSetup(ctx *core.Config, env platform.Env, cwd string) bool {
	root := core.ProjectConfigRoot(env, cwd)
	return core.Cfg(ctx, "setup_target", "canonical", env) == "local" || setupcmd.ImplicitLocalSetupInEffect(root, ctx, env)
}

// envWithPath returns a copy of env whose PATH is the prepend directories
// followed by the base PATH, joined with the platform separator.
func envWithPath(env platform.Env, prepend []string, basePath string) platform.Env {
	workerEnv := env.Clone()
	parts := append(append([]string{}, prepend...), filepath.SplitList(basePath)...)
	workerEnv["PATH"] = strings.Join(parts, string(filepath.ListSeparator))
	return workerEnv
}

// envPathValue reads the caller's PATH the way platform.FindExecutable reads
// it: the PATH variable, or the Path variable on a platform without PATH.
func envPathValue(env platform.Env) string {
	if value, ok := env.Lookup("PATH"); ok {
		return value
	}
	return env.Get("Path")
}

// validationPathPrependDirs resolves worker.path_prepend for this check:
// the directories splitPathPrepend splits on the platform list separator
// (SOH-805: a fixed-separator split breaks the other platform's value — a
// ":"-only split leaves a Windows ";"-separated "C:\bin"-style entry
// non-absolute and silently skipped), keeping the entries stage a accepts
// at spawn.
func validationPathPrependDirs(ctx *core.Config, env platform.Env) []string {
	raw := core.Cfg(ctx, validationPathPrependKey, "", env)
	if raw == "" {
		return nil
	}
	return splitPathPrepend(raw, rune(filepath.ListSeparator), env.Get("HOME"))
}

// splitPathPrepend splits a worker.path_prepend value on sep — the platform
// list separator at the production call site — with a leading ~/ expanded
// against home, keeping the absolute ones. An empty or relative entry
// carries nothing to search and is skipped; the spawn refuses an invalid
// entry with its own exit-2 line, so this check never repeats that refusal.
// The separator is a parameter, never read inside, so a test can pin both
// ';' and ':' on every host.
func splitPathPrepend(value string, sep rune, home string) []string {
	dirs := make([]string, 0, len(strings.Split(value, string(sep))))
	for _, entry := range strings.Split(value, string(sep)) {
		if entry == "" {
			continue
		}
		dir := entry
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			dir = filepath.Join(home, rest)
		}
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// validationPathFirstProgram returns the first program token of a command
// (decision 1): leading VAR=value assignments, the env/exec/sudo wrappers
// and option tokens are skipped; the first token that is none of those is
// the program — a token with a "/" is the path the caller wrote, everything
// else is looked up on the worker PATH. A builtin token ends the scan: the
// command is not checked and draws no warning (correction round decision 5,
// so `echo ok` is silent and its operand is never looked up). A command
// that carries no program token — empty, or only assignments, wrappers,
// options and a builtin — has no program to check and returns "".
func validationPathFirstProgram(command string) string {
	for _, token := range strings.Fields(command) {
		if validationPathBuiltins[token] {
			return ""
		}
		if isValidationPathAssignment(token) || validationPathWrappers[token] || strings.HasPrefix(token, "-") {
			continue
		}
		return token
	}
	return ""
}

// isValidationPathAssignment reports whether token is a VAR=value
// assignment: a non-empty shell name — letters, digits and underscore, not
// starting with a digit — before the first "=".
func isValidationPathAssignment(token string) bool {
	name, _, found := strings.Cut(token, "=")
	if !found || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		digit := c >= '0' && c <= '9'
		if !digit && !(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && c != '_' {
			return false
		}
		if digit && i == 0 {
			return false
		}
	}
	return true
}

// validationPathProgramFound reports whether the program token resolves on
// the worker PATH: a token starting with "$" or "~" is one the shell would
// expand and is never looked up, with or without a "/" (SOH-798), because
// the literal token proves nothing about the expansion (review F1); a token
// with a "/" is the path the caller wrote — an absolute one stands when a
// file does at it, and a relative one stands when a file does at it under
// the project root the VALIDATION.md was read from, never under the process
// cwd (review F1); every other token goes through the same lookup the
// doctor's kind check uses (platform.FindExecutable), on the worker
// environment.
func validationPathProgramFound(token string, workerEnv platform.Env, root string) bool {
	if strings.HasPrefix(token, "$") || strings.HasPrefix(token, "~") {
		return true
	}
	if strings.Contains(token, "/") {
		if !filepath.IsAbs(token) {
			token = filepath.Join(root, token)
		}
		_, err := os.Stat(token)
		return err == nil
	}
	_, ok := platform.FindExecutable(token, workerEnv, platform.Current())
	return ok
}
