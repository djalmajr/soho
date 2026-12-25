package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// SOH-727 reopen layer: a stored config-dir marker (roster column 21) is
// re-carried as --config-dir to the replacement spawn; a malformed marker
// refuses before the release half closes the old worker.

func configDirReopenRow(t *testing.T, f *reopenHcFixture, marker string) {
	t.Helper()
	row := []string{"worker", "t7", "claude", "implementer", "anthropic", "1", f.cwd, "now", "", "auto", "implementer", "", "", "", "high", "inherit"}
	for len(row) < 21 {
		row = append(row, "")
	}
	row = append(row, marker)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReopenConfigDirCarriesStoredChoice(t *testing.T) {
	f := newReopenHcFixture(t)
	dir := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	configDirReopenRow(t, f, "config-dir:v1:"+dir)
	code, out, errText := f.run(t, "reopen", "worker")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	request, err := os.ReadFile(f.rpcRequest)
	if err != nil {
		t.Fatalf("no terminal.run request: %v", err)
	}
	// The request is JSON: compare the encoded path, whose backslashes are
	// escaped on Windows.
	encodedDir, _ := json.Marshal(dir)
	if !strings.Contains(string(request), `"CLAUDE_CONFIG_DIR"`) || !strings.Contains(string(request), string(encodedDir)) {
		t.Fatalf("replacement launch does not carry CLAUDE_CONFIG_DIR=%q:\n%s", dir, request)
	}
	if !strings.Contains(out, `"config_dir_from":"flag"`) {
		t.Fatalf("spawn JSON does not name the re-carried config_dir: %q", out)
	}
	fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t")
	if len(fields) != 24 || fields[21] != "config-dir:v1:"+dir {
		t.Fatalf("replacement row lost the stored choice: %q", fields)
	}
}

func TestReopenConfigDirRefusesMalformedBeforeClosing(t *testing.T) {
	for _, marker := range []string{
		"config-dir:v2:/somewhere/profile",
		"config-dir:v1:relative/profile",
		"config-dir:v1:",
		"other:v1:/somewhere/profile",
	} {
		t.Run(marker, func(t *testing.T) {
			f := newReopenHcFixture(t)
			configDirReopenRow(t, f, marker)
			before, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, "reopen", "worker")
			if code != 2 || out != "" || !strings.Contains(errText, "reopen: invalid stored --config-dir directory") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
			}
			after, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil || string(before) != string(after) {
				t.Fatalf("the refusal changed the roster: before %q after %q err=%v", before, after, err)
			}
			if verbs := reopenHcVerbLog(t, f); strings.Contains(verbs, "kill") || strings.Contains(verbs, "rm ") {
				t.Fatalf("the refusal closed the old worker: %q", verbs)
			}
		})
	}
}

// F2: reopen --kind to a different kind refuses before closing the old
// worker; the stored profile belongs to the row kind's variable.
func TestReopenConfigDirRefusesKindChange(t *testing.T) {
	f := newReopenHcFixture(t)
	dir := filepath.Join(t.TempDir(), "claude-profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	configDirReopenRow(t, f, "config-dir:v1:"+dir)
	before, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	code, out, errText := f.run(t, "reopen", "worker", "--kind", "codex")
	want := "reopen: 'worker' has a config dir for kind 'claude'; changing the kind would hand it to 'codex'. Release it and spawn the new kind instead"
	if code != 2 || out != "" || !strings.Contains(errText, want) {
		t.Fatalf("exit=%d stdout=%q stderr=%q, want code 2 containing %q", code, out, errText, want)
	}
	if after, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv")); err != nil || string(after) != string(before) {
		t.Fatalf("the refusal changed the roster: %q (%v)", after, err)
	}
	if verbs := reopenHcVerbLog(t, f); strings.Contains(verbs, "kill") || strings.Contains(verbs, "rm ") {
		t.Fatalf("the refusal closed the old worker: %q", verbs)
	}
}
