package doctor

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestDoctorProjectRolesBasedOn(t *testing.T) {
	skillBody := "---\nkind: reviewer\n---\nskill body\n"
	current := fmt.Sprintf("%x", sha256.Sum256([]byte(skillBody)))[:12]
	different := "000000000000"
	if current == different {
		different = "ffffffffffff"
	}
	for _, tc := range []struct {
		name, projectBody string
		age               time.Duration
		wantWarns         int
		wantContains      []string
		wantNotContains   []string
	}{
		{
			name:        "E1 matching based_on older override stays silent",
			projectBody: "---\nbased_on: " + current + "\n---\nchanged\n",
			age:         -time.Hour,
		},
		{
			name:            "E2 different based_on warns naming both hashes",
			projectBody:     "---\nbased_on: " + different + "\n---\nchanged\n",
			age:             -time.Hour,
			wantWarns:       1,
			wantContains:    []string{"project role reviewer was reviewed against skill role " + different + ", and the skill's role is now " + current + "; compare with ", " and update based_on"},
			wantNotContains: []string{"overrides the skill's and is older than it"},
		},
		{
			name:            "E2 different based_on warns even when override is newer",
			projectBody:     "---\nbased_on: " + different + "\n---\nchanged\n",
			age:             time.Hour,
			wantWarns:       1,
			wantContains:    []string{"was reviewed against skill role " + different + ", and the skill's role is now " + current},
			wantNotContains: []string{"overrides the skill's and is older than it"},
		},
		{
			name:         "E3 no based_on older override warns with clause and real hash",
			projectBody:  "changed\n",
			age:          -time.Hour,
			wantWarns:    1,
			wantContains: []string{"project role reviewer overrides the skill's and is older than it (2026-10-20T11:00:00Z < 2026-10-20T12:00:00Z); diff them or move your additions to .agents/soho-roles/reviewer.append.md, or record based_on: " + current + " in its frontmatter to keep it on purpose"},
		},
		{
			name:         "E4 malformed based_on warns and does not suppress stale warning",
			projectBody:  "---\nbased_on: NOT-HEX!\n---\nchanged\n",
			age:          -time.Hour,
			wantWarns:    2,
			wantContains: []string{"project role reviewer has malformed based_on", "expected 12 lowercase hex characters", "overrides the skill's and is older than it"},
		},
		{
			name:         "E4 malformed based_on: 13 hex characters",
			projectBody:  "---\nbased_on: 0123456789abc\n---\nchanged\n",
			age:          -time.Hour,
			wantWarns:    2,
			wantContains: []string{"project role reviewer has malformed based_on", "overrides the skill's and is older than it"},
		},
		{
			name:         "E4 malformed based_on: 11 hex characters",
			projectBody:  "---\nbased_on: 0123456789a\n---\nchanged\n",
			age:          -time.Hour,
			wantWarns:    2,
			wantContains: []string{"project role reviewer has malformed based_on", "overrides the skill's and is older than it"},
		},
		{
			name:         "E4 malformed based_on: 12 uppercase hex characters",
			projectBody:  "---\nbased_on: 0123456789AB\n---\nchanged\n",
			age:          -time.Hour,
			wantWarns:    2,
			wantContains: []string{"project role reviewer has malformed based_on", "overrides the skill's and is older than it"},
		},
		{
			name:         "E4 malformed based_on: 12 non-hex characters",
			projectBody:  "---\nbased_on: 0123456789xz\n---\nchanged\n",
			age:          -time.Hour,
			wantWarns:    2,
			wantContains: []string{"project role reviewer has malformed based_on", "overrides the skill's and is older than it"},
		},
		{
			name:        "E5 identical override stays silent",
			projectBody: skillBody,
			age:         -time.Hour,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			skill := t.TempDir()
			now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
			env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "PATH": "", "SOHO_SKILL_DIR": skill, "SOHO_DIR": filepath.Join(root, "state"), "SOHO_LANES": "off"}
			write := func(p, s string) {
				t.Helper()
				if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(p, []byte(s), 0600); e != nil {
					t.Fatal(e)
				}
			}
			skillFile := filepath.Join(skill, "roles", "reviewer.md")
			write(skillFile, skillBody)
			if e := os.Chtimes(skillFile, now, now); e != nil {
				t.Fatal(e)
			}
			projectFile := filepath.Join(root, ".agents", "soho-roles", "reviewer.md")
			write(projectFile, tc.projectBody)
			when := now.Add(tc.age)
			if e := os.Chtimes(projectFile, when, when); e != nil {
				t.Fatal(e)
			}
			var out strings.Builder
			say := &Say{Out: &out}
			doctorProjectRoles(env, root, say)
			if say.Warn != tc.wantWarns {
				t.Fatalf("warnings=%d want %d out=%s", say.Warn, tc.wantWarns, out.String())
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output missing %q: %s", want, out.String())
				}
			}
			for _, unwanted := range tc.wantNotContains {
				if strings.Contains(out.String(), unwanted) {
					t.Fatalf("output unexpectedly contains %q: %s", unwanted, out.String())
				}
			}
			if strings.HasPrefix(tc.name, "E2") && !strings.Contains(out.String(), skillFile) {
				t.Fatalf("E2 output missing skill role path %q: %s", skillFile, out.String())
			}
		})
	}
}
