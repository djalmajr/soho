package provider

import "testing"

// SOH-657/SOH-712 E1/E2: the free-tier and paid quota texts seen on real
// screens match, and the existing code-line / quoted-text guard keeps a
// worker's own transcript that merely quotes a phrase from counting.
func TestQuotaFreeTierPatterns(t *testing.T) {
	hits := []string{
		"Free usage limit reached. Upgrade to continue.",
		"You have used today's free messages",
		"You have used your free messages",
		"Usage limit reached, try again later",
		"Out of credits",
		"Credit balance is too low",
	}
	for _, screen := range hits {
		got := QuotaDetect("idle", screen)
		if len(got) != 2 || got[0] != screen {
			t.Errorf("QuotaDetect(%q) = %#v, want the line itself", screen, got)
		}
	}
	// The curly-apostrophe variant matches too (SanitizeCause folds the
	// curly quote to a plain apostrophe-less form in its output).
	if got := QuotaDetect("idle", "You have used today’s free messages"); len(got) != 2 || got[0] != "You have used todays free messages" {
		t.Errorf("QuotaDetect(curly apostrophe) = %#v, want the sanitized line", got)
	}
	// Renewal extraction keeps working on the new matches.
	got := QuotaDetect("idle", "Free usage limit reached\nResets at 5:00pm")
	if len(got) != 2 || got[1] != "Resets at 5:00pm" {
		t.Fatalf("QuotaDetect with renewal = %#v, want the renewal line kept", got)
	}
	// The broad `usage limit reached` pattern must not swallow a merely
	// rate-limit-themed line that no quota text carries.
	if got := QuotaDetect("idle", "implement a rate limit for the API client"); got != nil {
		t.Fatalf("QuotaDetect(rate-limit prose) = %#v, want nil", got)
	}
}

// E1 regression (F1): a quota or disk-full phrase that ends a
// double-quoted string after a prefix on a plain screen line is a real
// provider error, not a quoted literal. The shared quoted-text rule is
// restored to the baseline; these shapes must match again.
func TestQuotaQuotedScreenRegression(t *testing.T) {
	hits := []string{
		`Error: "Request failed: rate limit exceeded"`,
		`Error: "Request failed: quota exceeded"`,
		`opencode: "AI_APICallError: Free usage limit reached"`,
		`{"error":"Free usage limit reached"}`,
	}
	for _, screen := range hits {
		got := QuotaDetect("idle", screen)
		if len(got) != 2 || got[0] == "" {
			t.Errorf("QuotaDetect(%q) = %#v, want a match", screen, got)
		}
	}
	const diskLine = `error: "write /tmp/x: no space left on device"`
	if got := DiskFullDetect("idle", diskLine); got != diskLine {
		t.Errorf("DiskFullDetect(%q) = %q, want the line itself", diskLine, got)
	}
}

func TestQuotaFreeTierCodeAndQuotedControls(t *testing.T) {
	misses := []string{
		`msg = "Free usage limit reached"`,
		`return "used today's free messages"`,
		`// out of credits`,
		`note = "credit balance is too low"`,
	}
	for _, screen := range misses {
		if got := QuotaDetect("idle", screen); got != nil {
			t.Errorf("QuotaDetect(%q) = %#v, want nil (code/quoted control)", screen, got)
		}
	}
}
