package testenv

import "testing"

func TestHostPublicDirUsesPublic(t *testing.T) {
	publicDir := t.TempDir()
	t.Setenv("PUBLIC", publicDir)
	if got := HostPublicDir(); got != publicDir {
		t.Fatalf("HostPublicDir() = %q, want PUBLIC value %q", got, publicDir)
	}

	t.Setenv("PUBLIC", "")
	if got := HostPublicDir(); got != "" {
		t.Fatalf("HostPublicDir() = %q with empty PUBLIC", got)
	}
}
