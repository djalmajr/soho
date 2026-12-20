package core

// consumerConfigDefaults is the SOH-844 table of scalar config keys whose
// consumers default to a value: when no layer sets the key (environment,
// user file, project file and session file all silent), `soho config get`
// prints the fallback each consumer reads, so the command and the consumer
// never disagree on an unset key. The table carries exactly the keys the
// card names: update_check (doctor), reuse_workers and multi_role (roster,
// spawn, env, doctor), auto_approve (roster, wait), test_strength (dispatch,
// wait) and review_reach (the wait's settled-report advisory). The keys stay
// out of ConfigScalarKeys, so `soho config` keeps the frozen listing order
// and its defaults-layer values, and a key missing here keeps printing the
// listing's VALUE column.
//
// The consumers keep their own literals: making them read this table would
// touch packages outside the card's Owned files, so
// TestConsumerDefaultsMatchTheConsumerReads in config_defaults_test.go pins
// each consumer's literal to its table entry through the production read.
var consumerConfigDefaults = map[string]string{
	"update_check":  "on",
	"reuse_workers": "on",
	"multi_role":    "on",
	"review_reach":  "on",
	"auto_approve":  "off",
	"test_strength": "on",
}

// ConfigDefaultFor reports the fallback the key's consumer reads when no
// layer sets the key, and whether the key is in the table at all. The second
// result is false for every other key: `config get` leaves those to the
// listing's resolution, and the table never shadows a layer that sets the
// key.
func ConfigDefaultFor(key string) (string, bool) {
	def, ok := consumerConfigDefaults[key]
	return def, ok
}
