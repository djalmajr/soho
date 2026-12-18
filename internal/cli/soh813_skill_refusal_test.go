package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSoh813SkillRefusalFollowsAgentsSymlinkOutside(t *testing.T) {
	f := newSkillWriteFixture(t)
	outside := filepath.Join(f.root, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.skill, ".agents")); err != nil {
		t.Skipf("symlink not supported here: %v", err)
	}
	code, out, errOut := runIn(t, []string{"config", "set", "max_workers", "5"}, f.env, f.skill)
	if code != 0 {
		t.Fatalf("config set with .agents symlink outside skill: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	data, err := os.ReadFile(filepath.Join(outside, "soho.conf"))
	if err != nil || string(data) != "max_workers=5\n" {
		t.Fatalf("outside config=%q err=%v, want max_workers=5", data, err)
	}
}
