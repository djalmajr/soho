package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// [E4] mutation-copy prints no socket-length warning, even under a long
// copies_dir: the length check lives in `soho doctor` (internal/core).
// A long root therefore succeeds silently apart from unrelated lines.
func TestMutationCopySocketNoWarningLongRoot(t *testing.T) {
	f := newMutationCopyFixture(t)
	longDir := filepath.Join(f.root, strings.Repeat("a", 120))
	writeConfigFile(t, filepath.Join(f.source, ".agents", "soho.conf"), "copies_dir="+longDir+"\n")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--print-path")
	dest := strings.TrimSuffix(out, "\n")
	if code != 0 || out != dest+"\n" || dest == "" {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want 0 and exactly the copy path", code, out, stderr)
	}
	for _, leak := range []string{"copies root ", "Unix socket paths", "sun_path", "socket tests fail only"} {
		if strings.Contains(stderr, leak) {
			t.Fatalf("stderr=%q; mutation-copy must not print the socket warning (%q leaked)", stderr, leak)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dest, "tracked.txt")); err != nil || string(data) != "v1\n" {
		t.Fatalf("copy sentinel err=%v data=%q; copy must exist", err, data)
	}
}
