package core

import "github.com/djalmajr/soho/internal/platform"

// consumerConfigDefaults is the table of scalar config keys whose consumers
// have one fixed fallback when no layer sets the key (environment, user file,
// project file and session file all silent), `soho config get` prints that
// fallback. Keys with kind-, role-, layer- or transport-dependent defaults
// stay out. The keys stay out of ConfigScalarKeys, so `soho config` keeps the
// frozen listing order and its defaults-layer values, and a key missing here
// keeps printing the listing's VALUE column.
//
// Consumers use CfgDefault for a plain fallback. The guard in
// config_defaults_test.go rejects direct Cfg/core.Cfg calls that put a
// literal back; the wrapper pin in that test still checks forwarding reads.
var consumerConfigDefaults = map[string]string{
	"update_check":  "on",
	"reuse_workers": "on",
	"multi_role":    "on",
	"review_reach":  "on",
	"auto_approve":  "off",
	"test_strength": "on",
	"regrid":        "on",
	"trust_cwd":     "on",
	"lanes":         "on",
	"layout":        "split",
	"brief_lint":    "warn",
	"panes":         "4",
	"hooks_review":  "trust",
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

// CfgDefault reads a key with the fallback held by consumerConfigDefaults.
// A key missing from the table is a programming error and panics with its name.
func CfgDefault(ctx *Config, key string, env platform.Env) string {
	def, ok := consumerConfigDefaults[key]
	if !ok {
		panic("core.CfgDefault: unknown config key " + key)
	}
	return Cfg(ctx, key, def, env)
}
