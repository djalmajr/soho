package cli

// SOH-623 stage c2: `soho run` derives the jail read-only set from the
// brief — with --ai-jail it passes the worker tree's VALIDATION.md (when
// it exists) plus each Read-only: path as --jail-read-only flags and
// refuses a missing path before spawning; without --ai-jail the lines
// print one warning and change nothing.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func soh623WriteTreeFile(t *testing.T, tree, rel string) {
	t.Helper()
	path := filepath.Join(tree, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func soh623DeriveExitCode(t *testing.T, body, tree string, spawnArgs []string) int {
	t.Helper()
	oldFriction := frictionLogPath
	frictionLogPath = ""
	defer func() { frictionLogPath = oldFriction }()
	oldErr := platform.Stderr
	platform.Stderr = &bytes.Buffer{}
	defer func() { platform.Stderr = oldErr }()
	code := 0
	func() {
		defer func() {
			if value := recover(); value != nil {
				if exitErr, ok := value.(*platform.ExitError); ok {
					code = exitErr.Code
				} else {
					panic(value)
				}
			}
		}()
		deriveRunJailReadOnly(body, tree, spawnArgs)
	}()
	return code
}

// [E1] run --ai-jail with two Read-only lines and a VALIDATION.md derives
// three --jail-read-only flags, inserted before the `--` separator; a
// fenced line and a malformed line contribute none.
func TestSoh623RunDerivesJailReadOnlyFlags(t *testing.T) {
	tree := t.TempDir()
	soh623WriteTreeFile(t, tree, "VALIDATION.md")
	soh623WriteTreeFile(t, tree, "gate.sh")
	soh623WriteTreeFile(t, tree, "sub/accept.txt")
	body := "# Goal\nDo it.\nRead-only: gate.sh\nRead-only: sub/accept.txt\nRead-only: ../escape.md\n```\nRead-only: fenced-missing.md\n```\n"
	got := deriveRunJailReadOnly(body, tree, []string{"--ai-jail", "sess", "--kind", "claude", "--", "--native"})
	want := "--ai-jail sess --kind claude --jail-read-only VALIDATION.md --jail-read-only gate.sh --jail-read-only sub/accept.txt -- --native"
	if strings.Join(got, " ") != want {
		t.Fatalf("spawnArgs = %q, want %q", strings.Join(got, " "), want)
	}
	if n := strings.Count(strings.Join(got, " "), "--jail-read-only"); n != 3 {
		t.Fatalf("derived %d --jail-read-only flags, want 3", n)
	}
}

func TestSoh623RunDerivesWithoutValidationOrLines(t *testing.T) {
	tree := t.TempDir()
	soh623WriteTreeFile(t, tree, "gate.sh")
	soh623WriteTreeFile(t, tree, "VALIDATION.md")
	// No VALIDATION.md in this tree's sibling case: the declared paths
	// still derive on their own.
	bare := filepath.Join(tree, "bare")
	soh623WriteTreeFile(t, bare, "gate.sh")
	got := deriveRunJailReadOnly("Read-only: gate.sh\n", bare, []string{"--ai-jail", "sess"})
	if want := "--ai-jail sess --jail-read-only gate.sh"; strings.Join(got, " ") != want {
		t.Fatalf("spawnArgs = %q, want %q", strings.Join(got, " "), want)
	}
	// VALIDATION.md alone (no Read-only lines) still derives under
	// --ai-jail, and a brief declaring it too does not duplicate it.
	got = deriveRunJailReadOnly("Read-only: VALIDATION.md\n", tree, []string{"--ai-jail", "sess"})
	if want := "--ai-jail sess --jail-read-only VALIDATION.md"; strings.Join(got, " ") != want {
		t.Fatalf("spawnArgs = %q, want %q", strings.Join(got, " "), want)
	}
	got = deriveRunJailReadOnly("# Goal\nDo it.\n", tree, []string{"--ai-jail", "sess"})
	if want := "--ai-jail sess --jail-read-only VALIDATION.md"; strings.Join(got, " ") != want {
		t.Fatalf("spawnArgs = %q, want %q", strings.Join(got, " "), want)
	}
}

// [E2] A declared path missing from the worker tree refuses with exit 2
// before any spawn, at the helper and through `run` itself.
func TestSoh623RunReadOnlyMissingPathRefuses(t *testing.T) {
	tree := t.TempDir()
	body := "Read-only: missing623.md\n"
	if code := soh623DeriveExitCode(t, body, tree, []string{"--ai-jail", "sess"}); code != 2 {
		t.Fatalf("derive exit code = %d, want 2", code)
	}

	h := newTM3bHarness(t, tm3bFullBrief()+"Read-only: missing623.md\n")
	prepareRunHarness(t, &h)
	h.env["SOHO_BRIEF_LINT"] = "off"
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--ai-jail", "sess623", "--no-wait")
	if code != 2 || out != "" || !strings.Contains(errText, "missing623.md") {
		t.Fatalf("code=%d out=%q stderr=%q; want exit 2 naming the missing path, nothing spawned", code, out, errText)
	}
	soh592NoSpawnCall(t, filepath.Join(h.root, "bin", "herdr.calls.jsonl"))
}

// [E2] Without --ai-jail the Read-only lines print one warning and the
// run proceeds exactly as before.
func TestSoh623RunReadOnlyWithoutAiJailWarnsOnly(t *testing.T) {
	h := newTM3bHarness(t, tm3bFullBrief()+"Read-only: gate623.sh\nRead-only: accept623.txt\n")
	prepareRunHarness(t, &h)
	soh623WriteTreeFile(t, h.root, "gate623.sh")
	soh623WriteTreeFile(t, h.root, "accept623.txt")
	t.Chdir(h.root)
	code, out, errText := runForTest(t, h, "--no-wait")
	if code != 0 || !strings.Contains(out, `"submitted"`) {
		t.Fatalf("code=%d out=%q stderr=%q; want the plain run to proceed", code, out, errText)
	}
	if n := strings.Count(errText, "Read-only lines apply only with --ai-jail"); n != 1 {
		t.Fatalf("warning printed %d times, want exactly 1 (stderr=%q)", n, errText)
	}
}

// Explicit --jail-read-only passes through `run` like the other spawn
// value flags (stage a's flag), and a missing value is refused.
func TestSoh623SplitRunArgsJailReadOnly(t *testing.T) {
	spawnArgs, dispatchArgs, noWait := splitRunArgs([]string{"--jail-read-only", "gate.sh", "--jail-read-only", "accept.txt", "--no-wait"})
	want := "--jail-read-only gate.sh --jail-read-only accept.txt"
	if strings.Join(spawnArgs, " ") != want || strings.Join(dispatchArgs, " ") != "--no-wait" || !noWait {
		t.Fatalf("spawn=%v dispatch=%v noWait=%v; want spawn %q", spawnArgs, dispatchArgs, noWait, want)
	}
	if _, _, panicked := splitRunArgsResult([]string{"--jail-read-only"}); !panicked {
		t.Fatal("--jail-read-only did not reject a missing value")
	}
}
