package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// mutationCopySizeLine is the exact stderr line SOH-441 adds to a successful
// mutation-copy run, computed from the built copy with core.DirSize (the
// shared walk copyDirSize also uses), never from the run's own output.
func mutationCopySizeLine(dest string) string {
	return fmt.Sprintf("mutation-copy: copy size %s\n", core.HumanSize(core.DirSize(dest)))
}

// SOH-441 E1: mutation-copy prints the copy's size on stderr (one line,
// human units) after it is built; stdout stays unchanged in both modes, so
// a --print-path consumer still captures exactly one path. This fixture
// has no registered worker, so unrelated warnings may precede the size
// line; the size line itself is asserted exactly, as the sole size line
// and the last line of stderr.
func TestSoh441MutationCopyPrintsSizeOnStderr(t *testing.T) {
	for _, pathMode := range []bool{true, false} {
		f := newMutationCopyFixture(t)
		dest := filepath.Join(f.tmp, "soho-mutation-sized")
		args := []string{"--source", f.source, "--dest", dest}
		if pathMode {
			args = append(args, "--print-path")
		}
		code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, args...)
		if code != 0 {
			t.Fatalf("pathMode=%t exit=%d stdout=%q stderr=%q", pathMode, code, out, stderr)
		}
		if pathMode {
			if out != dest+"\n" {
				t.Fatalf("pathMode stdout=%q, want exactly %q", out, dest+"\n")
			}
		} else if decodedCopy(t, out).Copy != dest {
			t.Fatalf("JSON stdout=%q, want copy %q", out, dest)
		}
		want := mutationCopySizeLine(dest)
		if strings.Count(stderr, "mutation-copy: copy size ") != 1 || !strings.HasSuffix(stderr, want) {
			t.Fatalf("pathMode=%t stderr=%q, want exactly one size line %q as the last line", pathMode, stderr, want)
		}
	}
}

// SOH-441 E1 variant: a copy over 1 KiB prints human units (KB), not raw
// bytes, and the size covers the whole built copy.
func TestSoh441MutationCopySizeHumanUnits(t *testing.T) {
	f := newMutationCopyFixture(t)
	big := filepath.Join(f.source, "big.txt")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 3000)), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(f.tmp, "soho-mutation-big")
	code, out, stderr := runMutationCopyCmd(t, f, f.root, nil, "--source", f.source, "--dest", dest, "--print-path")
	if code != 0 || out != dest+"\n" {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	want := mutationCopySizeLine(dest)
	if !strings.Contains(want, " KB\n") {
		t.Fatalf("fixture did not reach KB units: %q", want)
	}
	if strings.Count(stderr, "mutation-copy: copy size ") != 1 || !strings.HasSuffix(stderr, want) {
		t.Fatalf("stderr=%q, want exactly one size line %q as the last line", stderr, want)
	}
}
