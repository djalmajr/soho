package dispatch

import "testing"

// SOH-745 [E1]: each new trigger variant warns once on a validator
// brief without a Credentials: channel line.
func TestSoh745SignUpWarnsWithoutCredentials(t *testing.T) {
	body := "## Goal\nExercise the sign up flow.\n"
	if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
		t.Fatalf("sign up warnings = %q, want one warning", got)
	}
}

func TestSoh745LogInHyphenWarnsWithoutCredentials(t *testing.T) {
	body := "## Goal\nExercise the log-in flow.\n"
	if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
		t.Fatalf("log-in warnings = %q, want one warning", got)
	}
}

func TestSoh745LoginsWarnsWithoutCredentials(t *testing.T) {
	body := "## Goal\nExercise the logins flow.\n"
	if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
		t.Fatalf("logins warnings = %q, want one warning", got)
	}
}

func TestSoh745SignupsWarnsWithoutCredentials(t *testing.T) {
	body := "## Goal\nExercise the signups flow.\n"
	if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
		t.Fatalf("signups warnings = %q, want one warning", got)
	}
}

func TestSoh745SignUpsHyphenWarnsWithoutCredentials(t *testing.T) {
	body := "## Goal\nExercise the sign-ups flow.\n"
	if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
		t.Fatalf("sign-ups warnings = %q, want one warning", got)
	}
}

// SOH-745 [E1] case-insensitivity and [E2] whole-word boundary: the
// new variants warn in any case; look-alike words embedded in or
// extending another word stay silent.
func TestSoh745LookAlikeWordsStaySilent(t *testing.T) {
	for _, word := range []string{"Sign Up", "LOG-IN", "Logins", "SIGNUPS", "Sign-Ups"} {
		body := "## Goal\nExercise the " + word + " flow.\n"
		if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 1 {
			t.Fatalf("word %q warnings = %q, want one warning", word, got)
		}
	}
	quiet := map[string]string{
		"blog in":       "## Goal\nWrite a blog in markdown.\n",
		"designup":      "## Goal\nCheck the designup heading.\n",
		"blog-in":       "## Goal\nCheck the blog-in heading.\n",
		"designups":     "## Goal\nCheck the designups heading.\n",
		"sign uppage":   "## Goal\nCheck the sign uppage heading.\n",
		"xlogins":       "## Goal\nCheck the xlogins heading.\n",
		"loginsx":       "## Goal\nCheck the loginsx heading.\n",
		"xsignups":      "## Goal\nCheck the xsignups heading.\n",
		"signupsx":      "## Goal\nCheck the signupsx heading.\n",
		"sign-uppage":   "## Goal\nCheck the sign-uppage heading.\n",
		"designup sign": "## Goal\nCheck the designup sign-off.\n",
	}
	for name, body := range quiet {
		if got := CredentialsWarnings("brief.md", body, "validator"); len(got) != 0 {
			t.Fatalf("%s warnings = %q, want none", name, got)
		}
	}
}
