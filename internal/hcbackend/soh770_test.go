package hcbackend

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-770: case- and Unicode-variant spellings and hard-linked aliases
// of a declared read-only path must refuse before launch (SOH-623
// review F1/F2). These tests drive the real backend.Start against the
// fake Core, like the Soh623 tests, and skip when the filesystem does
// not fold the variant onto the same file (a case-sensitive or
// normalization-sensitive volume cannot produce the alias).

func soh770SameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

func TestSoh770RefusesCaseVariantGitConfig(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	real := filepath.Join(f.gitDir, "config")
	soh623Write(t, real)
	variant := filepath.Join(f.worktree, ".GIT", "config")
	if !soh770SameFile(t, real, variant) {
		t.Skip("filesystem does not fold .GIT onto .git")
	}
	rep, conn := soh623Launch(t, f, []string{variant})
	soh623Refused(t, rep, conn)
}

func TestSoh770RefusesCaseVariantDuplicate(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	real := filepath.Join(f.worktree, "gate", "script.sh")
	soh623Write(t, real)
	variant := filepath.Join(f.worktree, "gate", "SCRIPT.SH")
	if !soh770SameFile(t, real, variant) {
		t.Skip("filesystem is case-sensitive")
	}
	rep, conn := soh623Launch(t, f, []string{real, variant})
	soh623Refused(t, rep, conn)
}

func TestSoh770RefusesUnicodeVariantDuplicate(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	nfc := filepath.Join(f.worktree, "gate", "caf"+string(rune(0x00E9))+".txt")
	nfd := filepath.Join(f.worktree, "gate", "cafe"+string(rune(0x0301))+".txt")
	soh623Write(t, nfc)
	if !soh770SameFile(t, nfc, nfd) {
		t.Skip("filesystem is normalization-sensitive")
	}
	rep, conn := soh623Launch(t, f, []string{nfc, nfd})
	soh623Refused(t, rep, conn)
}

func TestSoh770RefusesNonNFCPathAlone(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	nfc := filepath.Join(f.worktree, "gate", "caf"+string(rune(0x00E9))+".txt")
	nfd := filepath.Join(f.worktree, "gate", "cafe"+string(rune(0x0301))+".txt")
	soh623Write(t, nfc)
	if !soh770SameFile(t, nfc, nfd) {
		t.Skip("filesystem is normalization-sensitive")
	}
	rep, conn := soh623Launch(t, f, []string{nfd})
	soh623Refused(t, rep, conn)
}

func TestSoh770RefusesHardLinkedFile(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	real := filepath.Join(f.worktree, "gate", "script.sh")
	soh623Write(t, real)
	if err := os.Link(real, filepath.Join(f.worktree, "gate", "alias.sh")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if _, linked := platform.HardlinkIdentity(info); !linked {
		t.Skip("filesystem does not report the second link")
	}
	rep, conn := soh623Launch(t, f, []string{real})
	soh623Refused(t, rep, conn)
}

func TestSoh770AdmitsSingleLinkFileAndDir(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	file := filepath.Join(f.worktree, "gate", "script.sh")
	dir := filepath.Join(f.worktree, "acceptance")
	soh623Write(t, file)
	// A directory holding a subdirectory has link count above 1 by
	// construction; declaring it must still admit (directories are
	// unaffected by the hard-link refusal).
	mkdirAll(t, filepath.Join(dir, "nested"))
	rep, conn := soh623Launch(t, f, []string{file, dir})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	tokens := jailRunTokens(t, conn)
	for _, want := range []string{file, dir} {
		count := 0
		for i, token := range tokens {
			if token == "--map" && i+1 < len(tokens) && tokens[i+1] == want {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("--map %s appears %d times in %q", want, count, tokens)
		}
	}
}

func TestSoh770AdmitsNFCPath(t *testing.T) {
	skipUnlessDarwinJail(t)
	f := newJailFixture(t)
	nfc := filepath.Join(f.worktree, "gate", "caf"+string(rune(0x00E9))+".txt")
	soh623Write(t, nfc)
	rep, conn := soh623Launch(t, f, []string{nfc})
	if rep.Err != nil || !rep.Valid {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() == 0 {
		t.Fatal("NFC read-only path never reached terminal.run")
	}
}
