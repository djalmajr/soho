package cli

// SOH-772: reopen refuses a symlinked or dangling-symlink sidecar entry
// before anything closes. The sidecar reader returns the fixed
// invalid-sidecar error for every entry that is not a plain regular
// file (spawn.ReadJailReadOnlySidecar), and reopen turns it into exit 2
// before the release half: the roster is untouched, no kill or rm verb
// runs, and no replacement launch starts.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSoh772ReopenRefusesSymlinkSidecarsBeforeClosing(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, f *reopenHcFixture)
	}{
		{
			name: "sidecar is a symlink to a regular file",
			seed: func(t *testing.T, f *reopenHcFixture) {
				gate, _ := soh623WriteGateFiles(t, f)
				if err := os.MkdirAll(filepath.Join(f.sd, "jail-readonly"), 0o700); err != nil {
					t.Fatal(err)
				}
				// A valid absolute line inside the target, so the
				// refusal can only come from the entry type.
				target := filepath.Join(f.cwd, "target.txt")
				if err := os.WriteFile(target, []byte(gate+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(f.sd, "jail-readonly", "worker.txt")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			},
		},
		{
			name: "sidecar is a dangling symlink",
			seed: func(t *testing.T, f *reopenHcFixture) {
				if err := os.MkdirAll(filepath.Join(f.sd, "jail-readonly"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(f.cwd, "nowhere.txt"), filepath.Join(f.sd, "jail-readonly", "worker.txt")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			},
		},
		{
			name: "jail-readonly directory is a symlink",
			seed: func(t *testing.T, f *reopenHcFixture) {
				gate, _ := soh623WriteGateFiles(t, f)
				realDir := filepath.Join(f.root, "real-jail-readonly")
				if err := os.MkdirAll(realDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(realDir, "worker.txt"), []byte(gate+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(realDir, filepath.Join(f.sd, "jail-readonly")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			session := filepath.Join(f.root, "session")
			jailRow(t, f, session, "ai-jail:v1:"+session)
			installReopenJailTool(t, f, reopenJailCapabilitiesOK)
			tc.seed(t, f)
			before, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, "reopen", "worker")
			if code != 2 {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want exit 2", code, out, errText)
			}
			wantMsg := "reopen: invalid stored worker jail read-only sidecar"
			if !strings.Contains(errText, wantMsg) {
				t.Fatalf("stderr=%q, want %q", errText, wantMsg)
			}
			after, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
			if err != nil || string(before) != string(after) {
				t.Fatalf("the refusal changed the roster: before %q after %q err=%v", before, after, err)
			}
			if verbs := reopenHcVerbLog(t, f); strings.Contains(verbs, "kill") || strings.Contains(verbs, "rm ") {
				t.Fatalf("the refusal closed the old worker: %q", verbs)
			}
			if _, err := os.Stat(f.rpcRequest); !os.IsNotExist(err) {
				t.Fatalf("the refusal started a replacement: %v", err)
			}
		})
	}
}
