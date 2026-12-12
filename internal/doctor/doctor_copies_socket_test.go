package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func copiesSocketLimitForTest(goos string) int {
	switch goos {
	case "darwin":
		return 104
	case "linux":
		return 108
	default:
		return 0
	}
}

// [E1] Doctor with a long copies_dir prints the socket-length warning
// once, with the root, byte count, limit and copies_dir.
func TestDoctorCopiesSocketLongRootWarns(t *testing.T) {
	limit := copiesSocketLimitForTest(runtime.GOOS)
	if limit == 0 {
		t.Skipf("GOOS=%s has no Unix socket path limit", runtime.GOOS)
	}
	_, fixtureRoot, _ := copiesDirConfigFixture(t, "", "")
	longDir := filepath.Join(fixtureRoot, strings.Repeat("a", limit+16))
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir="+longDir+"\n", "")
	got := doctorCheckLayers(t, &ctx, env, root)
	want := fmt.Sprintf("warn   copies root %s is %s bytes: Unix socket paths inside a mutation copy can pass the %s-byte limit and make socket tests fail only in the copy; set copies_dir to a shorter directory (soho config set copies_dir <path> --user)", longDir, strconv.Itoa(len(longDir)), strconv.Itoa(limit))
	if strings.Count(got, want) != 1 {
		t.Fatalf("warning missing or duplicated; want exactly one %q in:\n%s", want, got)
	}
}

// [E2] Doctor with a short root prints no socket warning (control).
func TestDoctorCopiesSocketShortRootSilent(t *testing.T) {
	if copiesSocketLimitForTest(runtime.GOOS) == 0 {
		t.Skipf("GOOS=%s has no Unix socket path limit", runtime.GOOS)
	}
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	shortDir, err := os.MkdirTemp("/tmp", "sc")
	if err != nil {
		t.Skipf("no short copies_dir available: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortDir) })
	resolvedShort, err := filepath.EvalSymlinks(shortDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(resolvedShort)+40 > copiesSocketLimitForTest(runtime.GOOS) {
		t.Skipf("short dir %q still too long for the limit with margin", resolvedShort)
	}
	env["SOHO_COPIES_DIR"] = shortDir
	got := doctorCheckLayers(t, &ctx, env, root)
	if strings.Contains(got, "copies root ") {
		t.Fatalf("short root %q warned:\n%s", resolvedShort, got)
	}
}
