package cli

import (
	"strings"
	"testing"
)

// SOH-729: `soho handoff <terminal> --plan` (either flag position) runs
// under SOHO_NOWRITE=1 because it changes nothing; every other handoff
// form keeps the read-only refusal byte-identical (E1, E2).

const nowriteHandoffRefusalPrefix = "soho: soho: SOHO_NOWRITE=1 is read-only: only these invocations run (the plugin's reads): 'doctor', 'roster [--scope workspace|server] [--json]', 'explain', 'config [get <key>]', 'config set <key> <value> --dry-run [--json]', 'inventory --json', 'pressure --json', 'hook reminder|doctor|inbound [--codex|--pi]', 'hook feedback', 'hook stop', 'report <agent>|--file <path> [--json]', 'job status|wait|events|collect --id <id> [flags]', 'job list [--state <state>]', 'review-context <range> [--cwd <dir>] without --out', 'roles [--json]', 'friction' with the read options --since, --level, --command, --agent, --summary, --patterns, --json, 'collect <agent> [--lines N] [--verify]', 'copies', 'procs', 'status [agents...]', 'gc' without --yes [--older-than <hours>] [--include-unregistered] [--verbose], 'collaborate status <assignment> [--json]', 'capabilities --json', 'update --check [--json] [--channel stable|rc]', 'update --plan [--json] [--channel stable|rc] [--version vTAG]', 'release-status [--json] [--branch <name>] [--no-pr]', 'handoff --plan <terminal>', 'task list [--project <dir>] [--all] [--done] [--json]', 'task show <n> [--json]'; rejected: "

func TestNowriteHandoffPlanAdmittedPastReadOnlyGate(t *testing.T) {
	nr := newNowriteReads(t, true)
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"trailing flag", []string{"handoff", "t9", "--plan"}},
		{"leading flag", []string{"handoff", "--plan", "t9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := nr.runNowrite(t, tc.argv...)
			if strings.Contains(errOut, "SOHO_NOWRITE=1 is read-only") {
				t.Fatalf("code=%d out=%q err=%q: read-only gate still refuses the plan", code, out, errOut)
			}
			// Past the gate it meets the next refusal of this fixture,
			// which has no hc transport.
			if code != 2 || out != "" || !strings.Contains(errOut, "handoff: needs transport=hc") {
				t.Fatalf("code=%d out=%q err=%q, want the transport refusal past the read-only gate", code, out, errOut)
			}
		})
	}
}

func TestNowriteHandoffPlanOtherFormsRefused(t *testing.T) {
	nr := newNowriteReads(t, true)
	const tail = " — unset SOHO_NOWRITE to write\n"
	for _, tc := range []struct {
		name     string
		argv     []string
		rejected string
	}{
		{"real handoff", []string{"handoff", "t9"}, "handoff (1 extra argument not allowed)"},
		{"extra argument", []string{"handoff", "t9", "--plan", "extra"}, "handoff (3 extra arguments not allowed)"},
		{"plan without terminal", []string{"handoff", "--plan"}, "handoff (1 extra argument not allowed)"},
		{"flag-like terminal", []string{"handoff", "-x", "--plan"}, "handoff (2 extra arguments not allowed)"},
		{"flag-like terminal after --plan", []string{"handoff", "--plan", "-x"}, "handoff (2 extra arguments not allowed)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errOut := nr.runNowrite(t, tc.argv...)
			if code != 2 || out != "" {
				t.Fatalf("code=%d out=%q err=%q, want the read-only refusal", code, out, errOut)
			}
			want := nowriteHandoffRefusalPrefix + tc.rejected + tail
			if errOut != want {
				t.Fatalf("stderr:\n got:  %q\nwant: %q", errOut, want)
			}
		})
	}
}
