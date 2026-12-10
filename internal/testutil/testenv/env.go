// Package testenv provides environment fixtures without platform dependencies.
package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sessionEnvPrefixes and sessionEnvNames name the families of variables an
// agent session, a soho orchestrator or a Herdr/Herdr Core client exports into
// its children. A test fixture never inherits them: only what a test sets
// explicitly reaches the code under test.
var (
	sessionEnvPrefixes = []string{
		"SOHO_", "HC_", "HERDR_", "CLAUDE_", "CODEX_", "PI_", "OPENCODE_", "GROK_", "GEMINI_", "CURSOR_",
	}
	sessionEnvNames = []string{"CLAUDECODE"}
)

// IsSessionVar reports whether key belongs to a session family that CleanEnv
// removes (compared case-insensitively, as Windows treats environment names).
func IsSessionVar(key string) bool {
	upper := strings.ToUpper(key)
	for _, name := range sessionEnvNames {
		if upper == name {
			return true
		}
	}
	for _, prefix := range sessionEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// SessionVars returns the names, in env's order, of the variables of the
// session families in env (KEY=value entries) that are not in explicit. It is
// the guard fixtures use to prove nothing but what a test sets reached them;
// it never returns values.
func SessionVars(env []string, explicit ...string) []string {
	allowed := make(map[string]bool, len(explicit))
	for _, key := range explicit {
		allowed[strings.ToUpper(key)] = true
	}
	var leaked []string
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if ok && IsSessionVar(key) && !allowed[strings.ToUpper(key)] {
			leaked = append(leaked, key)
		}
	}
	return leaked
}

// CleanEnv returns the current environment without any variable of the
// session families (SOHO_*, HC_*, HERDR_*, CLAUDE_*, CLAUDECODE, CODEX_*, PI_*,
// OPENCODE_*, GROK_*, GEMINI_*, CURSOR_*): Herdr session values, native caller
// context (HC_TERMINAL_ID, HC_SCOPE, SOHO_TRANSPORT), soho state roots and
// limits (SOHO_REGISTRY_DIR, SOHO_DIR, SOHO_STATE_DIR, SOHO_MAX_WORKERS,
// SOHO_LANES) and agent caller identity (CLAUDE_CODE_SESSION_ID), so a test
// runner invoked from a live soho session or agent never leaks them into a
// fixture and never writes into the session's real registry or state. It
// also drops TMPDIR, points Herdr at a socket path that cannot resolve a live
// session, sets the machine-state resource pressure limits to zero (so a test
// never warns because of the host it runs on) and gives the test its own
// TMPDIR: caches live there (the model lists), and a shared one let a test in
// one package read what another package wrote. The user-path roots
// XDG_DATA_HOME, XDG_STATE_HOME and XDG_CACHE_HOME are replaced the same way
// (matched case-insensitively, exactly one entry each) with private test
// directories, so a host that exports them never points a fixture at the
// developer's real profile. GOCACHE keeps the inherited value, or is pinned to
// the normal go-build cache (os.UserCacheDir, read before those roots are
// replaced) when the environment has none: Go derives its default build cache
// from the user cache directory, and a private XDG_CACHE_HOME alone would give
// child go commands a cold cache. Every other inherited key passes through
// unchanged unless the fixture sets it. A test that needs one of the families
// sets it explicitly after the call.
func CleanEnv(t testing.TB) []string {
	t.Helper()

	inherited := os.Environ()
	// Pin the build cache before XDG_CACHE_HOME is replaced below.
	gocache := ""
	if !hasEnvKey(inherited, "GOCACHE") {
		if cache, err := os.UserCacheDir(); err == nil {
			gocache = filepath.Join(cache, "go-build")
		}
	}
	env := make([]string, 0, len(inherited)+8)
	for _, item := range inherited {
		key, _, ok := strings.Cut(item, "=")
		if !ok || IsSessionVar(key) || strings.EqualFold(key, "TMPDIR") ||
			strings.EqualFold(key, "XDG_DATA_HOME") || strings.EqualFold(key, "XDG_STATE_HOME") || strings.EqualFold(key, "XDG_CACHE_HOME") {
			continue
		}
		env = append(env, item)
	}
	env = append(env, "HERDR_SOCKET_PATH="+filepath.Join(t.TempDir(), "herdr.sock"), "TMPDIR="+t.TempDir(),
		"XDG_DATA_HOME="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir(), "XDG_CACHE_HOME="+t.TempDir(),
		"SOHO_PRESSURE_DISK_FREE_PERCENT=0", "SOHO_PRESSURE_SWAP_PERCENT=0")
	if gocache != "" {
		env = append(env, "GOCACHE="+gocache)
	}
	return env
}

// hasEnvKey reports whether env (KEY=value entries) holds name, compared
// case-insensitively as Windows treats environment names. An empty value
// still counts as present.
func hasEnvKey(env []string, name string) bool {
	for _, item := range env {
		if key, _, ok := strings.Cut(item, "="); ok && strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// MergeEnv adds pairs to env one at a time, but only for a key the env does
// not already hold: a pair never overwrites a key the fixture set (HOME,
// XDG_CONFIG_HOME, SOHO_DIR, PATH, HERDR_WORKSPACE_ID, ...), so an inherited
// process value can never silently repoint the fixture at the developer's
// real machine. CleanEnv already replaced the user-path roots it owns
// (TMPDIR, XDG_DATA_HOME, XDG_STATE_HOME, XDG_CACHE_HOME) and pinned GOCACHE;
// every other inherited key passes through unless the fixture sets it. A key
// the fixture did not set is added exactly as written; a pair without an
// equals sign or with an empty key is skipped. A test that deliberately wants
// an inherited or fake-binary value over the fixture's sets the key itself
// after the call, with a comment saying why.
func MergeEnv(env map[string]string, pairs []string) {
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			continue
		}
		if _, already := env[key]; already {
			continue
		}
		env[key] = value
	}
}
