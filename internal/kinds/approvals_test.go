package kinds

import (
	"reflect"
	"strings"
	"testing"
)

func TestKindUnsandboxedApprovalArgs(t *testing.T) {
	full := map[string][]string{
		"codex":    {"-s", "workspace-write", "-a", "never"},
		"claude":   {"--permission-mode", "bypassPermissions", "--settings", `{"enableAllProjectMcpServers":true}`},
		"grok":     {"--permission-mode", "bypassPermissions", "--always-approve"},
		"agy":      {"--dangerously-skip-permissions"},
		"opencode": {"--auto"}, "pi": {"--approve"},
	}
	edits := map[string][]string{
		"claude": {"--permission-mode", "acceptEdits"},
		"codex":  {"-s", "workspace-write", "-a", "on-request"},
		"grok":   {"--permission-mode", "acceptEdits"},
		"agy":    {"--mode", "accept-edits"},
		"pi":     nil, "opencode": nil,
	}
	auto := map[string][]string{
		"claude": {"--permission-mode", "auto"}, "grok": {"--permission-mode", "auto"},
		"codex": {"--approve-for-me"},
		"agy":   {"--mode", "auto"}, "opencode": {"--auto"}, "pi": nil,
	}
	for kind, args := range full {
		t.Run(kind, func(t *testing.T) {
			for _, mode := range []string{"ask", "edits", "auto", "full", "unsandboxed"} {
				want, warning := args, ""
				if mode == "ask" {
					want = nil
				}
				if mode == "auto" {
					want = auto[kind]
				}
				if mode == "edits" {
					want = edits[kind]
					switch kind {
					case "pi":
						warning = "pi has no approval prompts (its tools run as-is); approvals=edits is a no-op (restrict tools with --tools/--exclude-tools after --)"
					case "opencode":
						warning = "opencode has no edits approvals flag; use approvals=full (--auto) or per-tool permissions in opencode.json"
					}
				}
				if mode == "unsandboxed" {
					switch kind {
					case "codex":
						want = []string{"-s", "danger-full-access", "-a", "never"}
					case "claude":
					default:
						warning = kind + " has no separate sandbox switch; approvals=unsandboxed runs as full"
					}
				}
				var warnings []string
				got, err := KindApprovalArgs(kind, mode, func(s string) { warnings = append(warnings, s) })
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s args=%q want=%q err=%v", mode, got, want, err)
				}
				if warning == "" && len(warnings) != 0 || warning != "" && !reflect.DeepEqual(warnings, []string{warning}) {
					t.Fatalf("%s warnings=%q want=%q", mode, warnings, warning)
				}
			}
		})
	}
	t.Run("retired kinds carry no approval mapping", func(t *testing.T) {
		// The retired kinds left the mapping with the catalog: a retired kind
		// behaves exactly like any non-listed kind — no flags, no error, and
		// the generic "no approvals mapping" warning on a mode that would
		// need flags (every launch consumer refuses the kind before asking).
		for _, kind := range []string{"cursor", "gemini"} {
			for _, mode := range []string{"ask", "edits", "auto", "full", "unsandboxed"} {
				var warnings []string
				got, err := KindApprovalArgs(kind, mode, func(s string) { warnings = append(warnings, s) })
				if err != nil || len(got) != 0 {
					t.Fatalf("%s %s args=%q err=%v", kind, mode, got, err)
				}
				wantWarnings := 1
				if mode == "ask" {
					wantWarnings = 0
				}
				if mode == "unsandboxed" {
					wantWarnings = 2
				}
				if len(warnings) != wantWarnings {
					t.Fatalf("%s %s warnings=%q want %d", kind, mode, warnings, wantWarnings)
				}
				if wantWarnings > 0 && !strings.Contains(warnings[len(warnings)-1], "no approvals mapping for kind '"+kind+"'") {
					t.Fatalf("%s %s warnings=%q", kind, mode, warnings)
				}
			}
		}
	})
}
