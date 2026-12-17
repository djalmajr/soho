package cli

// SOH-784 stage a: soho stats runs on transport=hc. The hc entry guard no
// longer refuses stats; the command reads only the state dir's files, and
// under hc the session state under .soho/hc-<id> is the same shape legacy
// reads (briefs + dispatch sidecars + settled reports).

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// copyFileWithTimes writes src's content and modification times to dst.
func copyFileWithTimes(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dst, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
}

// TestSoh784StatsReadsTheHcStateDirAndMatchesTheLegacyTable is the E1/D2
// proof: an hc terminal (fake hc serving the caller's session) whose state
// dir .soho/hc-t1 holds one brief, its dispatch sidecar and its settled
// report runs soho stats with exit 0, and the table it prints is byte-for-
// byte the table the legacy transport prints for the same files (same
// content, same modification times) under its own state dir.
func TestSoh784StatsReadsTheHcStateDirAndMatchesTheLegacyTable(t *testing.T) {
	const agent, stamp = "worker", "20260928T120000"
	const sidecar = `{"version":1,"submission":"accepted","kind":"pi","model":"qwen3.8-27b","effort":"high"}`
	const report = "# worker report\n\nfindings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n"

	// The legacy half: the same three files under the legacy fixture's
	// state dir, and the table legacy prints for them.
	f := newCommandFixture(t)
	f.pair(agent, stamp, "implementer", report, 0, sidecar)
	legacyOut, legacyErrOut, legacyCode := f.invoke("stats")
	if legacyCode != 0 || legacyErrOut != "" {
		t.Fatalf("legacy stats: exit=%d stderr=%q stdout=%q", legacyCode, legacyErrOut, legacyOut)
	}
	if !strings.Contains(legacyOut, "implementer") {
		t.Fatalf("legacy stats table lacks the pair's role row: %q", legacyOut)
	}
	legacyBriefs := filepath.Join(f.state, "ws", "briefs")
	legacyReports := filepath.Join(f.state, "ws", "reports")

	// The hc half: one hc terminal t1 whose record carries no
	// soho.session label, so the session is the hc-<address> fallback
	// hc-t1 and the state dir is <root>/.soho/hc-t1.
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live"}`},
	}); err != nil {
		t.Fatal(err)
	}
	hcState := filepath.Join(root, ".soho", "hc-t1")
	for _, dir := range []string{filepath.Join(hcState, "briefs"), filepath.Join(hcState, "reports"), filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ src, dst string }{
		{filepath.Join(legacyBriefs, agent+"-"+stamp+".md"), filepath.Join(hcState, "briefs", agent+"-"+stamp+".md")},
		{filepath.Join(legacyBriefs, agent+"-"+stamp+".dispatch.json"), filepath.Join(hcState, "briefs", agent+"-"+stamp+".dispatch.json")},
		{filepath.Join(legacyReports, agent+"-"+stamp+".md"), filepath.Join(hcState, "reports", agent+"-"+stamp+".md")},
	} {
		copyFileWithTimes(t, p.src, p.dst)
	}
	t.Chdir(root)
	env := envFrom(fakecli.Env(testutil.CleanEnv(t), bin))
	env["HOME"] = root
	env["USERPROFILE"] = root
	env["SOHO_DIR"] = filepath.Join(root, ".soho")
	env["TMPDIR"] = filepath.Join(root, "tmp")
	env["HC_TERMINAL_ID"] = "t1"
	env["SOHO_TRANSPORT"] = "hc"
	env["SOHO_FAKECLI_CONFIG"] = bin
	env["GORACE"] = fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()})
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	code := Run([]string{"stats"}, env.Clone())
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 0 {
		t.Fatalf("hc stats: exit=%d stderr=%q stdout=%q", code, errOut.String(), out.String())
	}
	if out.String() != legacyOut {
		t.Fatalf("hc table differs from the legacy table for the same files:\nhc     = %q\nlegacy = %q", out.String(), legacyOut)
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if len(c.Argv) < 1 || c.Argv[0] != "get" {
			t.Fatalf("unexpected hc call %q: stats reads the state dir's files, not the transport", c.Argv)
		}
	}
}

// TestSoh784MetricsStaysRefusedUnderHc is the E2 proof: metrics is not in
// this slice's scope and stays on the hc refusal with the DJA-604 line,
// before any read or write of its own.
func TestSoh784MetricsStaysRefusedUnderHc(t *testing.T) {
	f := newHcGuardFixture(t)
	// Warm the process-level skill bundle cache once, before the snapshot:
	// the first config load in this process writes $HOME/.cache/soho (the
	// bundled skill snapshot), a process-level artifact, not a command
	// effect (the guard table does the same).
	f.run(t, "config")
	before := treePaths(t, f.root)
	code, out, errOut := f.run(t, "metrics")
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (out=%q stderr=%q)", code, out, errOut)
	}
	if want := "soho: metrics " + hcRefusalLine + "\n"; errOut != want {
		t.Fatalf("stderr = %q, want exactly %q", errOut, want)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want nothing before the refusal", out)
	}
	after := treePaths(t, f.root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusal touched the tree: before %#v after %#v", before, after)
	}
}
