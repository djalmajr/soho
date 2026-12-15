package skill

import (
	"strings"
	"testing"
)

func TestSoh543TestsMirrorProductionPath(t *testing.T) {
	for _, name := range []string{"implementer.md", "critical-implementer.md", "tester.md"} {
		body := roleBody(t, name)
		for _, phrase := range []string{
			"same path production uses",
			"database mode, flags and initialization order",
			"cites in the report the production line it mirrors",
			`Every negative assertion ("does not happen", "stays empty") has a mutant that breaks it`,
		} {
			if !strings.Contains(body, phrase) {
				t.Errorf("%s: missing production-mirroring rule %q", name, phrase)
			}
		}
	}
}

func TestSoh543ReviewerAsksProductionModeQuestion(t *testing.T) {
	body := roleBody(t, "reviewer.md")
	question := "Does each new test run in the same mode as production, citing both lines?"
	if !strings.Contains(body, question) {
		t.Fatalf("reviewer.md: missing fixed question %q", question)
	}
}

func TestSoh659InspectorCapturesFailedWaitEvidence(t *testing.T) {
	body := roleBody(t, "inspector.md")
	for _, phrase := range []string{
		"When a wait fails, before teardown, navigation or a retry",
		"capture a screenshot, the observed URL",
		"observed URL",
		"bounded excerpt of visible text or the accessibility tree",
		"last relevant requests (method, sanitized path, status)",
		"stored beside the report",
		"Strip credentials, sensitive query parameters, cookies, headers and payloads",
		"record which source was unavailable and why",
		"Success is the visible state the brief names, never a presumed route",
		"never spends another login or retry attempt",
	} {
		if !strings.Contains(body, phrase) {
			t.Errorf("inspector.md: missing failed-wait evidence rule %q", phrase)
		}
	}
}
