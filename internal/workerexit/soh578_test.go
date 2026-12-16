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

// TestSoh578PrepareRefusesNonWxPrefix pins E1: every refusal branch of
// prepareRootPrefix rejects a set override with an error naming the
// variable — an empty value, a value not starting with wx-, a value carrying
// a forward slash or a backslash, a value carrying a glob star, and a value
// long enough that the longest root Prepare could create would exceed
// MaxRootBytes.
func TestSoh578PrepareRefusesNonWxPrefix(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
	}{
		{"empty", ""},
		{"non_wx_prefix", "test-"},
		{"forward_slash", "wx-../escape"},
		{"backslash", `wx-..\escape`},
		{"glob_star", "wx-*"},
		{"prefix_too_long", "wx-" + strings.Repeat("a", 80)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(testRootPrefixEnv, tc.prefix)
			session, err := Prepare(t.TempDir(), "claude", "sX")
			if err == nil {
				_ = os.RemoveAll(session.Root)
				t.Fatalf("Prepare with prefix %q succeeded with root %s", tc.prefix, session.Root)
			}
			if session != nil {
				t.Fatalf("Prepare returned a session on refusal: %+v", session)
			}
			if !strings.Contains(err.Error(), testRootPrefixEnv) {
				t.Fatalf("error %q does not name %s", err, testRootPrefixEnv)
			}
		})
	}
}

// TestSoh578PrepareRefusesOverlongPrefix pins the MaxRootBytes bound: the
// longest prefix whose longest MkdirTemp root still fits is accepted and
// yields a ValidRoot root; one byte longer is refused naming the variable.
func TestSoh578PrepareRefusesOverlongPrefix(t *testing.T) {
	maxPrefixLen := MaxRootBytes - len(rootParent) - 1 - 10
	allowed := rootPrefix + strings.Repeat("a", maxPrefixLen-len(rootPrefix))
	t.Setenv(testRootPrefixEnv, allowed)
	session := soh578Prepare(t)
	if !ValidRoot(session.Root) {
		t.Fatalf("ValidRoot(%s) = false for the longest allowed prefix %q", session.Root, allowed)
	}
	overlong := allowed + "a"
	t.Setenv(testRootPrefixEnv, overlong)
	refused, err := Prepare(t.TempDir(), "claude", "sX")
	if err == nil {
		_ = os.RemoveAll(refused.Root)
		t.Fatalf("Prepare with overlong prefix (len %d) succeeded with root %s", len(overlong), refused.Root)
	}
	if refused != nil {
		t.Fatalf("Prepare returned a session on refusal: %+v", refused)
	}
	if !strings.Contains(err.Error(), testRootPrefixEnv) {
		t.Fatalf("error %q does not name %s", err, testRootPrefixEnv)
	}
}

// TestSoh578PrepareDefaultPrefixWhenUnset pins E1: unset, Prepare keeps the
// production /tmp/wx-* shape. t.Setenv registers restoration of the prior
// value, then the variable is unset for the test's duration, so the test
// passes even when the caller exported the override.
func TestSoh578PrepareDefaultPrefixWhenUnset(t *testing.T) {
	t.Setenv(testRootPrefixEnv, "wx-test-")
	if err := os.Unsetenv(testRootPrefixEnv); err != nil {
		t.Fatal(err)
	}
	session := soh578Prepare(t)
	base := filepath.Base(session.Root)
	if filepath.Dir(session.Root) != rootParent || !strings.HasPrefix(base, rootPrefix) || strings.HasPrefix(base, "wx-test-") {
		t.Fatalf("root = %s, want /tmp/wx-* (not wx-test-*)", session.Root)
	}
	if !ValidRoot(session.Root) {
		t.Fatalf("ValidRoot(%s) = false for a default root", session.Root)
	}
}
