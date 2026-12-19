package core

// SOH-837: review_reach is a known config key. `soho config set` and
// `soho config unset` gate every key through ConfigKeyOk (config.go's set
// and unset guards, the same gate cli/config_get.go reads), so the key the
// wait's review-reach advisory reads must pass it: without the arm the
// user's `soho config set review_reach off` fails as an unknown key and the
// opt-out the advisory promises cannot be written.

import "testing"

func TestSoh837ConfigKeyOkReviewReach(t *testing.T) { // mutation: dropping the review_reach arm of ConfigKeyOk fails this test
	t.Run("review_reach is accepted and an unknown neighbor is refused", func(t *testing.T) {
		if !ConfigKeyOk("review_reach") {
			t.Fatal("ConfigKeyOk refuses review_reach: config set would reject the key the advisory reads")
		}
		for _, key := range []string{"review_reachx", "review_reach_off", "review_reaches"} {
			if ConfigKeyOk(key) {
				t.Fatalf("ConfigKeyOk accepts the unknown neighbor key %q", key)
			}
		}
	})
}
