package startup

import (
	"strings"
	"testing"
)

// ompWizardScreen is the retained macOS OMP 19.1.1 first-use frame.
const ompWizardScreen = `
                      ████████████
                         ██  ██
                         ██  ██
                         ▒▒  ██
                             ██
                           omp
                    Setup step 1 of 6

    Sign in to your providers
    Pick a provider to sign in — you can connect more
    than one.

    ╭─ Select provider to login ────────────────────╮
    │ ❯ Anthropic (Claude Pro/Max)                │ │
    │   GitHub Copilot                            │ │
    ╰───────────────────────────────────────────────╯

     ↑/↓ select · ⏎ confirm · ⎋ skip · ⌃C exit setup
`

// ompEditorScreen is the settled managed editor: the live composer footer
// with a stale wizard transcript drawn above it.
const ompEditorScreen = `
omp
Setup step 1 of 6
Sign in to your providers

π > ◔ Fixture Model > 🗑 work > ⑂ main ▶── 22% ── 33K─
╰─ ⇧⇥ to change thinking effort
`

// quoteScreen prefixes every line with a prompt quote, as ordinary agent
// output quoting an old wizard frame renders it.
func quoteScreen(screen string) string {
	return "> " + strings.ReplaceAll(screen, "\n", "\n> ")
}

func TestEvaluateOMPManagedScreen(t *testing.T) {
	for _, tc := range []struct {
		name     string
		screen   string
		screenOK bool
		verdict  string
		reason   string
	}{
		{"waiting wizard blocks", ompWizardScreen, true, VerdictBlocked, ReasonFirstUseWizard},
		{"stale wizard above the live editor", ompEditorScreen, true, VerdictObserved, ReasonVisibleOutput},
		{"live editor alone", "π > x\n╰─ ⇧⇥ to change thinking effort", true, VerdictObserved, ReasonVisibleOutput},
		{"quoted wizard transcript does not block", quoteScreen(ompWizardScreen), true, VerdictObserved, ReasonVisibleOutput},
		{"quoted step line alone does not hold", "last run showed:\n> Setup step 1 of 6\nπ > x\n╰─ ⇧⇥ to change thinking effort", true, VerdictObserved, ReasonVisibleOutput},
		{"clipped wizard frame is unverified", "\nomp\nSetup step 1 of 6\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"clipped wizard question is unverified", "Sign in to your providers\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"clipped picker header is unverified", "╭─ Select provider to login ────\n", true, VerdictUnverified, ReasonScreenIncomplete},
		{"failed read is unverified", "", false, VerdictUnverified, ReasonScreenUnavailable},
		{"valid read with a blank frame is unverified", "   \n", true, VerdictUnverified, ReasonEmptyScreen},
		{"valid read with no text is unverified", "", true, VerdictUnverified, ReasonEmptyScreen},
		{"ordinary startup output", "loading session…\n", true, VerdictObserved, ReasonVisibleOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateOMPManagedScreen(tc.screen, tc.screenOK)
			if got.Verdict != tc.verdict || got.Reason != tc.reason {
				t.Fatalf("EvaluateOMPManagedScreen() = %+v, want verdict %s reason %s", got, tc.verdict, tc.reason)
			}
		})
	}
	// Control for the stale-frame case: the very same transcript is the
	// blocking wizard while the composer has not drawn.
	if !OMPSetupWizard(ompWizardScreen) {
		t.Fatal("the wizard frame stopped matching as a whole frame")
	}
}

func TestOMPSetupWizardGrammar(t *testing.T) {
	for _, tc := range []struct {
		name   string
		screen string
		want   bool
	}{
		{"frame", ompWizardScreen, true},
		{"without the brand line the frame is not a wizard", strings.Replace(ompWizardScreen, "omp\n", "", 1), false},
		{"without the step line the frame is not a wizard", strings.Replace(ompWizardScreen, "Setup step 1 of 6", "Setup ready", 1), false},
		{"without the picker the frame is not a wizard", strings.Replace(ompWizardScreen, "╭─ Select provider to login ────────────────────╮", "╭─ something else ──────────────────────╮", 1), false},
		{"a later footer supersedes the frame", ompWizardScreen + "\nπ > x\n╰─ ⇧⇥ to change thinking effort", false},
		{"composer check ignores the frame above it", ompEditorScreen, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OMPSetupWizard(tc.screen); got != tc.want {
				t.Fatalf("OMPSetupWizard = %v, want %v", got, tc.want)
			}
		})
	}
	if !OMPStartupComposer(ompEditorScreen) {
		t.Fatal("OMPStartupComposer must recognize the live footer with wizard history above it")
	}
	if OMPStartupComposer(ompWizardScreen) {
		t.Fatal("the wizard footer is not the composer")
	}
}
