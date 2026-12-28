package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestConfigQueueHeavy(t *testing.T) {
	if !ConfigKeyOk("queue.heavy") {
		t.Fatal("queue.heavy must be known to ConfigKeyOk")
	}
	for _, value := range []string{"make e2e, scripts/full.sh", "make e2e", "", "  ", "scripts/full.sh"} {
		if !ConfigValueOk("queue.heavy", value, platform.Env{}, "") {
			t.Errorf("queue.heavy=%q must be accepted", value)
		}
	}
	for _, value := range []string{"make e2e,,scripts/full.sh", "make e2e,", ",make e2e", "make e2e; rm -rf", "make $(x)", "make a|b", "make 'x'", "make `x`"} {
		if ConfigValueOk("queue.heavy", value, platform.Env{}, "") {
			t.Errorf("queue.heavy=%q must be refused", value)
		}
	}
	prefixes, ok := ParseQueueHeavy("make e2e, scripts/full.sh")
	if !ok || len(prefixes) != 2 || len(prefixes[0]) != 2 || prefixes[0][0] != "make" || prefixes[0][1] != "e2e" || len(prefixes[1]) != 1 || prefixes[1][0] != "scripts/full.sh" {
		t.Fatalf("ParseQueueHeavy=%v,%v", prefixes, ok)
	}

	// Project layer only: a user value never supplies it, project wins.
	env := platform.Env{"HOME": t.TempDir(), "USERPROFILE": t.TempDir()}
	root := t.TempDir()
	write := func(file, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(platform.UserConfigPath(platform.Current(), env), "queue.heavy=make user\n")
	write(filepath.Join(root, ".agents", "soho.conf"), "queue.heavy=make e2e\n")
	ctx := LoadConfig(env, root)
	if got := QueueHeavy(&ctx); len(got) != 1 || len(got[0]) != 2 || got[0][0] != "make" || got[0][1] != "e2e" {
		t.Fatalf("QueueHeavy=%v, want [[make e2e]] from the project layer", got)
	}
	if got := QueueHeavyRaw(&ctx); got != "make e2e" {
		t.Fatalf("QueueHeavyRaw=%q, want make e2e", got)
	}
	write(filepath.Join(root, ".agents", "soho.conf"), "queue.heavy=make e2e; bad\n")
	ctx = LoadConfig(env, root)
	if got := QueueHeavy(&ctx); len(got) != 0 {
		t.Fatalf("QueueHeavy with invalid project value=%v, want none", got)
	}
	// User-only value does not leak into the project-only reader.
	write(filepath.Join(root, ".agents", "soho.conf"), "")
	ctx = LoadConfig(env, root)
	if got := QueueHeavy(&ctx); len(got) != 0 {
		t.Fatalf("QueueHeavy with only a user value=%v, want none", got)
	}
	if got := QueueHeavyRaw(&ctx); got != "" {
		t.Fatalf("QueueHeavyRaw with only a user value=%q, want empty", got)
	}
}
