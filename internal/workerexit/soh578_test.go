//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func soh578Prepare(t *testing.T) *Session {
	t.Helper()
	session, err := Prepare(t.TempDir(), "claude", "sX")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(session.Root) })
	return session
}

// TestSoh578PrepareUsesTestPrefix pins E1: with SOHO_WORKEREXIT_TEST_PREFIX
// set to wx-test-, Prepare creates a /tmp/wx-test-* root that ValidRoot
// still accepts.
func TestSoh578PrepareUsesTestPrefix(t *testing.T) {
	t.Setenv(testRootPrefixEnv, "wx-test-")
	session := soh578Prepare(t)
	if filepath.Dir(session.Root) != rootParent || !strings.HasPrefix(filepath.Base(session.Root), "wx-test-") {
		t.Fatalf("root = %s, want /tmp/wx-test-*", session.Root)
	}
	if !ValidRoot(session.Root) {
		t.Fatalf("ValidRoot(%s) = false for a wx-test- root", session.Root)
	}
}

// TestSoh578PrepareRefusesNonWxPrefix pins E1: a set override that does not
// start with wx- is refused with an error naming the variable.
func TestSoh578PrepareRefusesNonWxPrefix(t *testing.T) {
	t.Setenv(testRootPrefixEnv, "test-")
	session, err := Prepare(t.TempDir(), "claude", "sX")
	if err == nil {
		t.Fatalf("Prepare with prefix %q succeeded with root %s", "test-", session.Root)
	}
	if session != nil {
		t.Fatalf("Prepare returned a session on refusal: %+v", session)
	}
	if !strings.Contains(err.Error(), testRootPrefixEnv) {
		t.Fatalf("error %q does not name %s", err, testRootPrefixEnv)
	}
}

// TestSoh578PrepareDefaultPrefixWhenUnset pins E1: unset, Prepare keeps the
// production /tmp/wx-* shape. The gate runs with a scrubbed environment, so
// the variable is absent here unless the caller exported it.
func TestSoh578PrepareDefaultPrefixWhenUnset(t *testing.T) {
	session := soh578Prepare(t)
	base := filepath.Base(session.Root)
	if filepath.Dir(session.Root) != rootParent || !strings.HasPrefix(base, rootPrefix) || strings.HasPrefix(base, "wx-test-") {
		t.Fatalf("root = %s, want /tmp/wx-* (not wx-test-*)", session.Root)
	}
	if !ValidRoot(session.Root) {
		t.Fatalf("ValidRoot(%s) = false for a default root", session.Root)
	}
}
