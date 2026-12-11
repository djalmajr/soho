package startup

import (
	"os"
	"strings"
	"testing"
)

// TestEvaluatePiLogin pins SOH-685 E1: pi's authentication selector (the
// "Select authentication method" title plus a "Sign in with" option, from
// pi 1.9.1's showLoginAuthTypeSelector) refuses with sign-in-required,
// while the title alone, a normal composer screen, a failed read and a
// previous login above a live composer do not.
func TestEvaluatePiLogin(t *testing.T) {
	fixture, err := os.ReadFile("testdata/pi-auth-selector.txt")
	if err != nil {
		t.Fatal(err)
	}
	statusFixture, err := os.ReadFile("testdata/pi-auth-selector-status.txt")
	if err != nil {
		t.Fatal(err)
	}
	const titleOnly = "Select authentication method for Radius:\n\n ↑↓ navigate  enter select  esc cancel\n"
	const composer = "model • high • ~/Developer/djalmajr/soho\n❯ \n"
	// A previous login in scrollback above a live composer: the selector
	// block is followed by more than the three footer/status lines the
	// tail bound allows, so the frame belongs to the composer.
	// F2: the last title decides. An older complete selector above a
	// bare newer title must not refuse on the older block's options;
	// the reverse (bare older title, live selector below) must refuse.
	const olderSelectorBareNewerTitle = "Select authentication method for Radius:\n" +
		"→ Sign in with an account\n" +
		"  Sign in with an API key\n" +
		"↑↓ navigate  enter select  esc cancel\n" +
		"Select authentication method:\n" +
		"model • high\n"
	const bareOlderTitleLiveSelector = "Select authentication method:\n" +
		"some composer text\n" +
		"Select authentication method for Radius:\n" +
		"→ Sign in with an account\n" +
		"↑↓ navigate  enter select  esc cancel\n" +
		"model • high\n"
	const scrollback = "Select authentication method for Radius:\n" +
		"→ Sign in with an account\n" +
		"  Sign in with an API key\n" +
		"↑↓ navigate  enter select  esc cancel\n" +
		"❯ continue the refactor\n" +
		"assistant: done\n" +
		"model • high • ~/Developer/djalmajr/soho\n" +
		"esc to interrupt\n"
	for _, tc := range []struct {
		name, screen  string
		read, blocked bool
	}{
		{"selector fixture", string(fixture), true, true},
		{"selector uppercase", strings.ToUpper(string(fixture)), true, true},
		{"selector generic title", "Select authentication method:\n→ Sign in with an account\n  Sign in with an API key\n", true, true},
		{"title only", titleOnly, true, false},
		{"composer", composer, true, false},
		{"scrollback above composer", scrollback, true, false},
		{"older selector above bare title", olderSelectorBareNewerTitle, true, false},
		{"bare title above live selector", bareOlderTitleLiveSelector, true, true},
		{"selector with extension status line", string(statusFixture), true, true},
		{"selector plus four trailing lines", string(statusFixture) + "one more line\n", true, false},
		{"quoted selector", "> Select authentication method for Radius:\n> → Sign in with an account\n", true, false},
		{"option without title", "→ Sign in with an account\n", true, false},
		{"read failure", string(fixture), false, false},
		{"empty", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluatePiLogin(tc.screen, tc.read)
			if got.Refuses() != tc.blocked || (tc.blocked && (got.Verdict != VerdictBlocked || got.Reason != ReasonSignInRequired || got.Source != SourceVisible)) {
				t.Fatalf("EvaluatePiLogin(%q, %t) = %+v, blocked=%t", tc.screen, tc.read, got, tc.blocked)
			}
		})
	}
}
