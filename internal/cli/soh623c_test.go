package cli

// SOH-623 stage c: reopen replays a jailed worker's recorded read-only
// set from its sidecar. The sidecar is read before the release half
// removes it, so a present set reaches the replacement spawn as
// --jail-read-only flags (and the failure recovery command), a missing
// sidecar replays none, and a sidecar that exists but cannot be trusted
// refuses the reopen before anything is closed.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func soh623SeedSidecar(t *testing.T, f *reopenHcFixture, body string) string {
	t.Helper()
	dir := filepath.Join(f.sd, "jail-readonly")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "worker.txt")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func soh623WriteGateFiles(t *testing.T, f *reopenHcFixture) (gate, accept string) {
	t.Helper()
	gate = filepath.Join(f.cwd, "gate.sh")
	accept = filepath.Join(f.cwd, "acceptance.txt")
	for _, path := range []string{gate, accept} {
		if err := os.WriteFile(path, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return gate, accept
}

func soh623Canonical(t *testing.T, f *reopenHcFixture, path string) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(f.root, path)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, rel)
}

func TestSoh623ReopenReplaysJailReadOnlySidecar(t *testing.T) {
	f := newReopenHcFixture(t)
	session := filepath.Join(f.root, "session")
	jailRow(t, f, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f, reopenJailCapabilitiesOK)
	gate, accept := soh623WriteGateFiles(t, f)
	body := gate + "\n" + accept + "\n"
	sidecar := soh623SeedSidecar(t, f, body)
	code, out, errText := f.run(t, "reopen", "worker")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	request, err := os.ReadFile(f.rpcRequest)
	if err != nil {
		t.Fatalf("no terminal.run request: %v", err)
	}
	run := string(request)
	for _, path := range []string{gate, accept} {
		// The rpcRequest JSON encodes argv tokens; the canonical path
		// itself is the discriminating substring.
		if !strings.Contains(run, soh623Canonical(t, f, path)) {
			t.Fatalf("the replacement launch does not map %s read-only:\n%s", path, run)
		}
	}
	// The release half removed the seeded sidecar; the replacement
	// spawn records the replayed set again, unchanged.
	recorded, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("replacement sidecar not written: %v", err)
	}
	if string(recorded) != body {
		t.Fatalf("replacement sidecar = %q, want the replayed set %q", recorded, body)
	}
}

func TestSoh623ReopenWithoutSidecarPassesNoJailReadOnly(t *testing.T) {
	f := newReopenHcFixture(t)
	session := filepath.Join(f.root, "session")
	jailRow(t, f, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f, reopenJailCapabilitiesOK)
	gate, _ := soh623WriteGateFiles(t, f)
	code, out, errText := f.run(t, "reopen", "worker")
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	request, err := os.ReadFile(f.rpcRequest)
	if err != nil {
		t.Fatalf("no terminal.run request: %v", err)
	}
	if strings.Contains(string(request), soh623Canonical(t, f, gate)) {
		t.Fatalf("a missing sidecar still mapped %s read-only:\n%s", gate, request)
	}
	if verbs := reopenHcVerbLog(t, f); !strings.Contains(verbs, "kill t7 --json") {
		t.Fatalf("the reopen did not run the release half: %q", verbs)
	}
}

func TestSoh623ReopenRefusesCorruptJailReadOnlySidecarBeforeClosing(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, f *reopenHcFixture)
	}{
		{
			name: "non-absolute line",
			seed: func(t *testing.T, f *reopenHcFixture) {
				soh623WriteGateFiles(t, f)
				soh623SeedSidecar(t, f, "gate.sh\n")
			},
		},
		{
			name: "more than 256 lines",
			seed: func(t *testing.T, f *reopenHcFixture) {
				lines := make([]string, 0, 257)
				for i := 0; i < 257; i++ {
					lines = append(lines, filepath.Join(f.cwd, fmt.Sprintf("f%d.txt", i)))
				}
				soh623SeedSidecar(t, f, strings.Join(lines, "\n")+"\n")
			},
		},
		{
			name: "sidecar is a directory",
			seed: func(t *testing.T, f *reopenHcFixture) {
				dir := filepath.Join(f.sd, "jail-readonly", "worker.txt")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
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

func TestSoh623ReopenRecoveryCommandIncludesJailReadOnlyPaths(t *testing.T) {
	f := newReopenHcFixture(t)
	session := filepath.Join(f.root, "session")
	jailRow(t, f, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f, reopenJailCapabilitiesOK)
	gate, accept := soh623WriteGateFiles(t, f)
	soh623SeedSidecar(t, f, gate+"\n"+accept+"\n")
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"start_failed","data":{"kind":"internal"}}}`
	code, out, errText := f.run(t, "reopen", "worker")
	if code == 0 {
		t.Fatalf("a failed replacement spawn returned 0: stdout=%q stderr=%q", out, errText)
	}
	want := "soho: reopen: to recover, run: soho spawn implementer --name worker --fresh --kind claude --cwd " + reopenShellQuote(f.cwd) +
		" --effort high --ai-jail " + reopenShellQuote(session) +
		" --jail-read-only " + reopenShellQuote(gate) +
		" --jail-read-only " + reopenShellQuote(accept) + "\n"
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want the literal recovery line %q", errText, want)
	}
}
