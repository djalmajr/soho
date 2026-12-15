package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh567LayeredConfig builds a Config the way the real loader leaves it:
// merged Entries plus one ConfigLayer per map, in order. The first layer
// is source "project", the second "session". A present-but-empty entry
// therefore carries layer presence (SOH-567), not just a merged value.
func soh567LayeredConfig(layers ...map[string]string) *core.Config {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	for i, layer := range layers {
		source := "project"
		if i > 0 {
			source = "session"
		}
		entries := make(map[string]core.ConfigEntry, len(layer))
		for key, value := range layer {
			entries[key] = core.ConfigEntry{Value: value, Source: source}
			if _, seen := ctx.Entries[key]; !seen {
				ctx.Order = append(ctx.Order, key)
			}
			ctx.Entries[key] = core.ConfigEntry{Value: value, Source: source}
		}
		ctx.Layers = append(ctx.Layers, core.ConfigLayer{Source: source, Entries: entries})
	}
	return ctx
}

func soh567CodexNetworkEnv(t *testing.T) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	roles := filepath.Join(root, "roles")
	if err := os.MkdirAll(roles, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"designer", "inspector"} {
		if err := os.WriteFile(filepath.Join(roles, role+".md"), []byte("---\nkind: codex\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return platform.Env{"SOHO_ROLES": roles, "SOHO_SKILL_DIR": root, "PATH": ""}, root
}

func soh567NetworkLine(role, key string) string {
	return "warn   config: " + role + " runs on codex without network: it cannot open a local port, so the UI and e2e tests do not run (listen EPERM); set " + key + "=-c sandbox_workspace_write.network_access=true, or run the e2e yourself\n"
}

// F1 (review soh567-rev-20261215T130909): doctorCodexNetwork must choose
// its remedy key by layer presence, the way spawn resolves args since
// SOH-567. A present-but-empty role.<role>.args suppresses the lane key,
// so the remedy names the role key; the old empty-means-absent read named
// lane.<lane>.args, which cannot take effect behind that empty entry.
func TestSoh567DoctorCodexNetworkRemedyKey(t *testing.T) {
	env, root := soh567CodexNetworkEnv(t)
	base := map[string]string{"panes": "4", "lane_build_kind": "codex", "lane_review_kind": "codex"}
	with := func(extra map[string]string) map[string]string {
		out := make(map[string]string, len(base)+len(extra))
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	designer := soh567NetworkLine("designer", "role.designer.args")

	t.Run("empty_role_args_with_lane_value_names_role_key", func(t *testing.T) {
		ctx := soh567LayeredConfig(with(map[string]string{
			"lane_review_args": "--lane-token", "role_inspector_args": "",
		}))
		var out strings.Builder
		doctorCodexNetwork(ctx, env, root, &Say{Out: &out})
		want := designer + soh567NetworkLine("inspector", "role.inspector.args")
		if out.String() != want {
			t.Fatalf("network warning output=%q, want %q", out.String(), want)
		}
	})

	t.Run("empty_role_args_suppresses_lane_network_token", func(t *testing.T) {
		ctx := soh567LayeredConfig(with(map[string]string{
			"lane_review_args": "-c sandbox_workspace_write.network_access=true", "role_inspector_args": "",
		}))
		var out strings.Builder
		doctorCodexNetwork(ctx, env, root, &Say{Out: &out})
		want := designer + soh567NetworkLine("inspector", "role.inspector.args")
		if out.String() != want {
			t.Fatalf("network warning output=%q, want %q", out.String(), want)
		}
	})

	t.Run("empty_role_args_in_session_layer_names_role_key", func(t *testing.T) {
		ctx := soh567LayeredConfig(
			with(map[string]string{"lane_review_args": "--lane-token"}),
			map[string]string{"role_inspector_args": ""},
		)
		var out strings.Builder
		doctorCodexNetwork(ctx, env, root, &Say{Out: &out})
		want := designer + soh567NetworkLine("inspector", "role.inspector.args")
		if out.String() != want {
			t.Fatalf("network warning output=%q, want %q", out.String(), want)
		}
	})

	t.Run("absent_role_args_names_lane_key", func(t *testing.T) {
		ctx := soh567LayeredConfig(with(map[string]string{"lane_review_args": "--lane-token"}))
		var out strings.Builder
		doctorCodexNetwork(ctx, env, root, &Say{Out: &out})
		want := designer + soh567NetworkLine("inspector", "lane.review.args")
		if out.String() != want {
			t.Fatalf("network warning output=%q, want %q", out.String(), want)
		}
	})

	t.Run("hand_built_without_layers_keeps_lane_key", func(t *testing.T) {
		// Spawn parity control: a hand-built Config without Layers keeps the
		// legacy empty-means-absent reading (configLayerPresent in spawn),
		// so an empty merged entry alone does not suppress the lane key.
		entries := map[string]core.ConfigEntry{}
		for k, v := range with(map[string]string{
			"lane_review_args": "--lane-token", "role_inspector_args": "",
		}) {
			entries[k] = core.ConfigEntry{Value: v, Source: "project"}
		}
		ctx := &core.Config{Entries: entries}
		var out strings.Builder
		doctorCodexNetwork(ctx, env, root, &Say{Out: &out})
		want := designer + soh567NetworkLine("inspector", "lane.review.args")
		if out.String() != want {
			t.Fatalf("network warning output=%q, want %q", out.String(), want)
		}
	})
}

// F1 second place (review): doctorRoleOverrides stayed silent when a
// present-but-empty role.<role>.args overrides non-empty lane args.
func TestSoh567DoctorRoleOverridesPresentEmpty(t *testing.T) {
	root := t.TempDir()
	env := platform.Env{"PATH": "", "SOHO_SKILL_DIR": root, "SOHO_ROLES": filepath.Join(root, "roles")}
	run := func(t *testing.T, ctx *core.Config) string {
		t.Helper()
		var out strings.Builder
		doctorRoleOverrides("build", []string{"implementer"}, ctx, env, root, &Say{Out: &out})
		return out.String()
	}
	base := map[string]string{"lane_build_roles": "implementer", "lane_build_kind": "grok", "lane_build_args": "--group"}

	t.Run("empty_role_args_overrides_nonempty_lane_args", func(t *testing.T) {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		values["role_implementer_args"] = ""
		got := run(t, soh567LayeredConfig(values))
		want := "doctor: role.implementer.args= (project) overrides lane.build.args=--group (project)\n"
		if got != want {
			t.Fatalf("role override output=%q, want %q", got, want)
		}
	})

	t.Run("nonempty_role_args_still_overrides_lane_args", func(t *testing.T) {
		values := map[string]string{}
		for k, v := range base {
			values[k] = v
		}
		values["role_implementer_args"] = "--role"
		got := run(t, soh567LayeredConfig(values))
		want := "doctor: role.implementer.args=--role (project) overrides lane.build.args=--group (project)\n"
		if got != want {
			t.Fatalf("role override output=%q, want %q", got, want)
		}
	})

	t.Run("absent_role_args_stays_silent", func(t *testing.T) {
		if got := run(t, soh567LayeredConfig(base)); got != "" {
			t.Fatalf("role override output=%q, want silence", got)
		}
	})

	t.Run("empty_role_args_with_empty_lane_args_stays_silent", func(t *testing.T) {
		values := map[string]string{
			"lane_build_roles": "implementer", "lane_build_kind": "grok",
			"lane_build_args": "", "role_implementer_args": "",
		}
		if got := run(t, soh567LayeredConfig(values)); got != "" {
			t.Fatalf("role override output=%q, want silence (no lane value is shadowed)", got)
		}
	})
}
