package install

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// noticesSums builds a SHA256SUMS body in the shape a release that ships
// THIRD_PARTY_NOTICES.md produces: the six artifacts plus the notices file.
// The notices entry is sorted last, as a digest-ordered manifest would do.
func noticesSums(payload []byte) string {
	artifact := artifactNameFor(runtime.GOOS, runtime.GOARCH)
	lines := []string{sha256Hex(payload) + "  " + artifact}
	// The other five artifacts are not served by the fixture; their
	// entries only prove the parser ignores lines for other files.
	for _, name := range []string{
		"soho_darwin_amd64", "soho_darwin_arm64", "soho_linux_amd64",
		"soho_linux_arm64", "soho_windows_amd64.exe", "soho_windows_arm64.exe",
	} {
		if name != artifact {
			lines = append(lines, strings.Repeat("a", 64)+"  "+name)
		}
	}
	lines = append(lines, strings.Repeat("b", 64)+"  THIRD_PARTY_NOTICES.md")
	return strings.Join(lines, "\n") + "\n"
}

// TestInstallAcceptsNoticesAssetInSums proves soho install (and, through
// install.Run, soho update) accepts a SHA256SUMS that carries the seventh
// THIRD_PARTY_NOTICES.md entry alongside the six artifacts.
func TestInstallAcceptsNoticesAssetInSums(t *testing.T) {
	got := runCore(t, fixtureOptions{sumsBody: noticesSums([]byte(fakeBinary))})
	if got.err != nil {
		t.Fatalf("install with a notices entry in SHA256SUMS: %v", got.err)
	}
	installed, err := os.ReadFile(filepath.Join(got.installDir, destinationName(runtime.GOOS)))
	if err != nil {
		t.Fatal(err)
	}
	if string(installed) != fakeBinary {
		t.Fatalf("installed bytes = %q, want the served payload", installed)
	}
}

func TestExpectedDigestIgnoresNoticesEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SHA256SUMS")
	artifact := artifactNameFor(runtime.GOOS, runtime.GOARCH)
	body := sha256Hex([]byte(fakeBinary)) + "  " + artifact + "\n" +
		strings.Repeat("b", 64) + "  THIRD_PARTY_NOTICES.md\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := expectedDigest(path, artifact)
	if err != nil {
		t.Fatalf("expectedDigest with a notices entry: %v", err)
	}
	if got != sha256Hex([]byte(fakeBinary)) {
		t.Fatalf("expectedDigest = %q, want the artifact digest", got)
	}
}
