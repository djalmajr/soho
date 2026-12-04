package skill_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	skill "github.com/djalmajr/soho/skills"
)

func TestPublishedSkillDiscovery(t *testing.T) {
	dir, err := skill.Materialize(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	doc := read("SKILL.md")
	front, _, closed := strings.Cut(strings.TrimPrefix(doc, "---\n"), "\n---\n")
	if !strings.HasPrefix(doc, "---\n") || !closed {
		t.Fatal("published skill has no delimited front matter")
	}
	block := regexp.MustCompile(`(?m)^description: >\n((?:  [^\n]+\n)+)`).FindStringSubmatch(front + "\n")
	if block == nil {
		t.Fatal("published skill has no folded discovery description")
	}
	description := strings.Join(strings.Fields(block[1]), " ")
	chars := []rune(description)
	// Compact catalogs show about 80 characters. The longer preview also
	// gives the caller enough space to identify its own planning role.
	compact := strings.ToLower(string(chars[:min(80, len(chars))]))
	var groups []string
	for _, lane := range core.PresetLaneNamesFor("4", "strict") {
		roles := core.PresetLaneRoles(lane, "4", "strict")
		group := lane + " (" + strings.ReplaceAll(roles, ",", ", ") + ")"
		groups = append(groups, group)
		if !strings.Contains(compact, group) {
			t.Errorf("compact preview %q does not show default group %q", compact, group)
		}
	}
	preview := string(chars[:min(250, len(chars))])
	if !strings.Contains(strings.ToLower(preview), strings.Join(groups, " and ")+" are the default worker lanes.") {
		t.Errorf("preview omits the default lane assignment: %q", preview)
	}
	if !strings.Contains(preview, "The caller plans the work.") {
		t.Errorf("preview omits who plans the work: %q", preview)
	}
	for _, hint := range []string{"native Herdr.app/Core", "legacy Herdr TUI", "Verify the invoking backend even when HERDR_ENV and SOHO_TRANSPORT are absent."} {
		if !strings.Contains(description, hint) {
			t.Errorf("discovery description omits backend hint %q", hint)
		}
	}

	// Check the short label in the published skill and in its OpenAI interface.
	shortLabel := func(yaml, key string) string {
		t.Helper()
		for _, line := range strings.Split(yaml, "\n") {
			if value, ok := strings.CutPrefix(line, "  "+key+": "); ok {
				return strings.Trim(strings.TrimSpace(value), `"'`)
			}
		}
		t.Fatalf("missing published metadata field %q", key)
		return ""
	}
	label := shortLabel(front, "short-description")
	display := shortLabel(read("agents/openai.yaml"), "short_description")
	if label == "" || label != display {
		t.Errorf("skill and OpenAI short descriptions differ or are empty: %q, %q", label, display)
	}
}
