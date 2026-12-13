package provider

import "testing"

// TestQuotaSubscriptionEnded is SOH-721 E1: an ended/expired subscription
// sentence is a quota stop, while ordinary prose naming a subscription is
// not.
func TestQuotaSubscriptionEnded(t *testing.T) {
	hits := []string{
		"AI.Error: The OpenCode Go subscription for this API key's workspace has ended.",
		"Your subscription has expired.",
		"THE SUBSCRIPTION FOR THIS WORKSPACE HAS ENDED",
	}
	for _, screen := range hits {
		got := QuotaDetect("idle", screen)
		if len(got) != 2 || got[0] == "" {
			t.Errorf("QuotaDetect(%q) = %#v, want a quota hit", screen, got)
			continue
		}
		if got[0] != screen {
			t.Errorf("QuotaDetect(%q)[0] = %q, want the line itself", screen, got[0])
		}
		if got[1] != "" {
			t.Errorf("QuotaDetect(%q)[1] = %q, want no renewal line", screen, got[1])
		}
	}
	misses := []string{
		"the subscription ended up in the cache",
		"subscriptions have ended pages",
		"the subscription ended",
	}
	for _, screen := range misses {
		if got := QuotaDetect("idle", screen); got != nil {
			t.Errorf("QuotaDetect(%q) = %#v, want nil", screen, got)
		}
	}
}
