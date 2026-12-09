package testutil

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// IsSessionVar reports whether key belongs to a session family removed from fixtures.
func IsSessionVar(key string) bool { return testenv.IsSessionVar(key) }

// SessionVars returns unapproved session variable names, never their values.
func SessionVars(env []string, explicit ...string) []string {
	return testenv.SessionVars(env, explicit...)
}

// CleanEnv scrubs session families and supplies private temporary and socket paths.
// The implementation lives in a leaf package so platform's own tests can use it.
func CleanEnv(t testing.TB) []string { t.Helper(); return testenv.CleanEnv(t) }

// MergeEnv adds pairs to env one at a time, but only for a key the env does
// not already hold: a pair never overwrites a key the fixture set (HOME,
// XDG_CONFIG_HOME, SOHO_DIR, PATH, HERDR_WORKSPACE_ID, ...), so an inherited
// process value can never silently repoint the fixture at the developer's
// real machine. CleanEnv already replaced the user-path roots it owns
// (TMPDIR, XDG_DATA_HOME, XDG_STATE_HOME, XDG_CACHE_HOME) and pinned GOCACHE;
// every other inherited key passes through unless the fixture sets it. A key
// the fixture did not set is added exactly as written; a pair without an
// equals sign or with an empty key is skipped. The implementation lives in
// the leaf package testenv so platform's own tests can use it without an
// import cycle; the fixture's own keys always win. A test that deliberately
// wants an inherited or fake-binary value over the fixture's sets the key
// itself after the call, with a comment saying why.
func MergeEnv(env platform.Env, pairs []string) {
	testenv.MergeEnv(env, pairs)
}
