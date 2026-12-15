package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-400 [E3]: a validator brief naming login warns once without a
// Credentials: channel line, however many trigger words it carries.
func TestSoh400ValidatorLoginWithoutCredentialsWarnsOnce(t *testing.T) {
	body := "Type: review\n## Goal\nRun login and the sign-up flow for the account.\n"
	got := CredentialsWarnings("brief.md", body, "validator")
	if len(got) != 1 {
		t.Fatalf("warnings = %q, want exactly one", got)
	}
	if !strings.Contains(got[0], "Credentials: <channel>") {
		t.Fatalf("warning = %q, want it to name the Credentials: line form", got[0])
	}
}

// SOH-400 [E3]: with the channel line at column 0 the validator brief is
// clean; a fenced, indented or empty line does not satisfy the check.
func TestSoh400ValidatorWithCredentialsLineIsClean(t *testing.T) {
	clean := CredentialsWarnings("brief.md", "## Goal\nTest the login.\nCredentials: the synthetic accounts vault\n", "validator")
	if len(clean) != 0 {
		t.Fatalf("with Credentials: line warnings = %q, want none", clean)
	}
	for name, body := range map[string]string{
		"fenced":   "## Goal\nTest the login.\n```\nCredentials: the vault\n```\n",
		"indented": "## Goal\nTest the login.\n  Credentials: the vault\n",
		"empty":    "## Goal\nTest the login.\nCredentials:\n",
		"blank":    "## Goal\nTest the login.\nCredentials:   \n",
	} {
		if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
			t.Fatalf("%s Credentials: warnings = %q, want one warning", name, got)
		}
	}
}

// SOH-400 [E4]: the check keys on the dispatched role, not the brief
// title — a non-validator brief naming login does not warn, even when
// its title names the validator.
func TestSoh400NonValidatorLoginDoesNotWarn(t *testing.T) {
	body := "# Brief for the validator login check\n## Goal\nTest the login.\n"
	for _, role := range []string{"implementer", "reviewer", ""} {
		if got := CredentialsWarnings("brief.md", body, role); len(got) != 0 {
			t.Fatalf("role %q warnings = %q, want none", role, got)
		}
	}
}

// SOH-400 [boundary]: trigger words inside fenced code or as part of
// another word do not trigger; every listed word (English and
// Portuguese, any case) does.
func TestSoh400FencedOrEmbeddedWordsDoNotTrigger(t *testing.T) {
	quiet := map[string]string{
		"fenced login":    "```\nlogin account cadastro\n```\n## Goal\nNothing here.\n",
		"embedded words":  "## Goal\nThe catalogin and accounting notes.\n",
		"prefixed words":  "## Goal\nxlogin yconta zcadastro\n",
		"no trigger word": "## Goal\nCheck the signuppage heading.\n",
	}
	for name, body := range quiet {
		if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 0 {
			t.Fatalf("%s warnings = %q, want none", name, got)
		}
	}
	for _, word := range []string{"login", "Login", "log in", "Log In", "sign in", "sign-up", "signup", "account", "accounts", "conta", "contas", "CONTA", "cadastro"} {
		body := "## Goal\nExercise the " + word + " flow.\n"
		if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
			t.Fatalf("word %q warnings = %q, want one warning", word, got)
		}
	}
}

// SOH-400 [E5]: the shipped validator role carries the Credentials:
// line form and the BLOCKED rule.
func TestSoh400ValidatorRoleCarriesCredentialsLine(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "roles", "validator.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, phrase := range []string{"Credentials: <channel>", "BLOCKED", "missing credential channel"} {
		if !strings.Contains(body, phrase) {
			t.Fatalf("validator.md lacks %q", phrase)
		}
	}
}

// SOH-400 [E3] through the lint: under brief_lint=strict the warning
// still only warns — it never joins the refusal message or UnseenPaths.
func TestSoh400StrictStillOnlyWarns(t *testing.T) {
	body := "# Brief\n\nType: review\n\n# Goal\nValidate the login flow.\n\n# Expected result\nDone.\n\n# Forbidden\nNo commit.\n\n# Report\nWrite it.\n"
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	got := BriefLintFindings(file, ctx, platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{ReadOnly: true, Role: "validator"})
	count := 0
	for _, warning := range got.Warnings {
		if strings.Contains(warning, "Credentials: <channel>") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("strict warnings = %q, want the Credentials warning exactly once", got.Warnings)
	}
	if strings.Contains(got.MissingMessage, "Credentials") {
		t.Fatalf("strict refusal carries the credentials warning: %q", got.MissingMessage)
	}
	for _, unseen := range got.UnseenPaths {
		if strings.Contains(unseen, "Credentials") {
			t.Fatalf("strict UnseenPaths carries the credentials warning: %q", got.UnseenPaths)
		}
	}
	// The same brief dispatched to another role warns nothing on this channel.
	other := BriefLintFindings(file, ctx, platform.Env{"SOHO_BRIEF_LINT": "strict"}, BriefLintOptions{ReadOnly: true, Role: "implementer"})
	for _, warning := range other.Warnings {
		if strings.Contains(warning, "Credentials: <channel>") {
			t.Fatalf("non-validator lint warns on credentials: %q", other.Warnings)
		}
	}
}
