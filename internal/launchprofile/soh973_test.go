package launchprofile

// SOH-973: the native opencode profile denies the question tool with the last
// rule of agents.build.permissions. opencode applies the last matching rule.
// Every expected document here is written by hand.

import (
	"errors"
	"strings"
	"testing"
)

const (
	soh973Model = "prov/model"
	soh973Deny  = `{"action":"question","effect":"deny","resource":"*"}`
)

// soh973Document is the rendered document whose agents.build.permissions is
// the given text.
func soh973Document(permissions string) string {
	return `{"agents":{"build":{"model":"prov/model","permissions":` + permissions + `}},"default_agent":"build","model":"prov/model"}`
}

// soh973Resolve resolves an inline configuration and proves the two things a
// start depends on: the start-time check accepts the result, and a second
// resolution of the rendered document gives the same bytes.
func soh973Resolve(t *testing.T, inline string) string {
	t.Helper()
	profile, err := ResolveOpenCode(soh973Model, inline, "")
	if err != nil {
		t.Fatalf("resolve %s: %v", inline, err)
	}
	config := profile.EnvOverrides["OPENCODE_CONFIG_CONTENT"]
	if err := ValidateNativeLaunchProfile("opencode", OpenCodePrimaryProfile, []string{"--standalone"}, profile.EnvOverrides); err != nil {
		t.Fatalf("the start check refuses the resolver's own result %s: %v", config, err)
	}
	again, err := ResolveOpenCode(soh973Model, config, "")
	if err != nil || again.EnvOverrides["OPENCODE_CONFIG_CONTENT"] != config {
		t.Fatalf("second resolution changed the bytes:\n got %s\nwant %s (%v)", again.EnvOverrides["OPENCODE_CONFIG_CONTENT"], config, err)
	}
	return config
}

func TestSoh973QuestionDenyIsTheLastRule(t *testing.T) {
	const (
		edit      = `{"action":"edit","effect":"ask","resource":"src/**"}`
		allow     = `{"action":"question","effect":"allow","resource":"*"}`
		allowAll  = `{"action":"*","effect":"allow","resource":"*"}`
		annotated = `{"action":"question","effect":"deny","note":900719925474099312345.50,"resource":"*"}`
		narrow    = `{"action":"question","effect":"deny","resource":"one"}`
	)
	cases := []struct{ name, inline, want string }{
		{"no inline configuration", "", soh973Document(`[` + soh973Deny + `]`)},
		{"no permissions", `{"agents":{"build":{}}}`, soh973Document(`[` + soh973Deny + `]`)},
		{"empty array", `{"agents":{"build":{"permissions":[]}}}`, soh973Document(`[` + soh973Deny + `]`)},
		{"user rules keep text and order", `{"agents":{"build":{"permissions":[` + edit + `,` + allowAll + `]}}}`, soh973Document(`[` + edit + `,` + allowAll + `,` + soh973Deny + `]`)},
		{"user allows question", `{"agents":{"build":{"permissions":[` + allow + `]}}}`, soh973Document(`[` + allow + `,` + soh973Deny + `]`)},
		{"deny is earlier and overridden", `{"agents":{"build":{"permissions":[` + soh973Deny + `,` + allow + `]}}}`, soh973Document(`[` + soh973Deny + `,` + allow + `,` + soh973Deny + `]`)},
		{"already last", `{"agents":{"build":{"permissions":[` + allow + `,` + soh973Deny + `]}}}`, soh973Document(`[` + allow + `,` + soh973Deny + `]`)},
		{"last rule has another member", `{"agents":{"build":{"permissions":[` + annotated + `]}}}`, soh973Document(`[` + annotated + `,` + soh973Deny + `]`)},
		{"last rule names another resource", `{"agents":{"build":{"permissions":[` + narrow + `]}}}`, soh973Document(`[` + narrow + `,` + soh973Deny + `]`)},
		// Root rules, other agents and unknown members are not touched:
		// opencode appends an agent's rules after the root ones.
		{"root and other agents stay", `{"permissions":[` + allow + `],"agents":{"plan":{"permissions":[` + allow + `]}},"n":1e400}`,
			`{"agents":{"build":{"model":"prov/model","permissions":[` + soh973Deny + `]},"plan":{"permissions":[` + allow + `]}},"default_agent":"build","model":"prov/model","n":1e400,"permissions":[` + allow + `]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := soh973Resolve(t, tc.inline); got != tc.want {
				t.Fatalf("document:\n got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A document that lacks the deny, or does not end in it, is not one the
// resolver generates, so the start check refuses it.
func TestSoh973StartCheckRefusesADocumentWithoutTheFinalDeny(t *testing.T) {
	const allow = `{"action":"question","effect":"allow","resource":"*"}`
	for name, config := range map[string]string{
		"no permissions": `{"agents":{"build":{"model":"prov/model"}},"default_agent":"build","model":"prov/model"}`,
		"deny not last":  soh973Document(`[` + soh973Deny + `,` + allow + `]`),
		"null":           soh973Document(`null`),
	} {
		env := map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1", "OPENCODE_CONFIG_CONTENT": config}
		if err := ValidateNativeLaunchProfile("opencode", OpenCodePrimaryProfile, []string{"--standalone"}, env); !errors.Is(err, ErrInvalidNativeProfile) {
			t.Fatalf("%s: err=%v, want the native profile refusal", name, err)
		}
	}
}

// A value that is not an array is refused, never replaced, and the error
// carries nothing of the user's configuration.
func TestSoh973NonArrayPermissionsAreRefused(t *testing.T) {
	for name, value := range map[string]string{
		"object": `{"SECRET-VALUE":"deny"}`,
		"string": `"SECRET-VALUE"`,
		"null":   `null`,
		"number": `424242`,
		"bool":   `false`,
	} {
		t.Run(name, func(t *testing.T) {
			profile, err := ResolveOpenCode(soh973Model, `{"agents":{"build":{"permissions":`+value+`}}}`, "")
			if !errors.Is(err, ErrInvalidBuildRules) {
				t.Fatalf("err=%v profile=%#v, want the permissions refusal", err, profile)
			}
			if profile.Name != "" || profile.EnvOverrides != nil {
				t.Fatalf("a refusal returned a profile: %#v", profile)
			}
			if text := err.Error(); text != "launch profile: agents.build.permissions is not a JSON array" || strings.Contains(text, "SECRET-VALUE") {
				t.Fatalf("error text=%q", text)
			}
		})
	}
}
