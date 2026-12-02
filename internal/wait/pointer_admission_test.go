package wait

// SOH-560 admission contracts for wait's raw command paths: the pointer is
// decided through the shared classification before anything observes, lists
// or completes on it. A peer's nested path with a present report — even one
// carrying the working-final marker its own path would settle on — is the
// ordinary absence: the status never calls it done, the renamed lookup
// never lists that directory, the recorded-role lookup draws no sidecar
// from it, and the real wait loop settles settled-no-report instead of
// done. The worker's own nested report keeps every completion the flat one
// has, and a planted link inside the worker's own nested dir is never a
// rename candidate.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const admissionRoster = "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n"

var admissionProbe = []fakecli.Rule{{Argv: []string{"agent", "get", "unused"}}}

// TestStatusRawOwnNestedDone: on the command path the worker's own nested
// report with the working-final marker renders the same done line the flat
// form renders.
func TestStatusRawOwnNestedDone(t *testing.T) {
	f := newNotInRosterFixture(t, admissionRoster, admissionProbe)
	sd := filepath.Join(f.state, "ws")
	report := filepath.Join(sd, "reports", "worker", "worker-final.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("final report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "wait", "worker.report-working-final"), []byte(reportIdentity(report, info)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := f.run(t, []string{"worker"})
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "worker\tdone\t"+report+"\t") {
		t.Fatalf("status code=%d out=%q stderr=%q, want the nested done line", code, out, errOut)
	}
}

// TestStatusRawPeerNestedNeverDone: the same state with the pointer naming
// the same file name under another worker's nested directory — and the
// working-final marker matching that path, the very pair that settles a
// report — is the ordinary absence: no done, no peer path, no probe of the
// peer's report.
func TestStatusRawPeerNestedNeverDone(t *testing.T) {
	f := newNotInRosterFixture(t, admissionRoster, admissionProbe)
	sd := filepath.Join(f.state, "ws")
	peer := filepath.Join(sd, "reports", "other", "worker-final.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte("peer report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(peer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(peer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "wait", "worker.report-working-final"), []byte(reportIdentity(peer, info)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := f.run(t, []string{"worker"})
	if strings.Contains(out, peer) || strings.Contains(out, "\tdone\t") {
		t.Fatalf("status code=%d out=%q stderr=%q, want the peer nested pointer to stay an ordinary absence", code, out, errOut)
	}
}

// TestResolveRenamedReportRefusedPointerNoListing: a pointer into a peer's
// nested directory is decided before the directory is listed: the fresh,
// uniquely qualifying candidate in that directory is never taken and the
// outcome is the plain absence, not a resolution inside a peer's dir.
func TestResolveRenamedReportRefusedPointerNoListing(t *testing.T) {
	sd := t.TempDir()
	peer := filepath.Join(sd, "reports", "other", "worker-answer.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte("# peer rename\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := filepath.Join(sd, "last-report-worker")
	if err := os.WriteFile(pointer, []byte(peer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(pointer)
	if err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(peer, later, later); err != nil {
		t.Fatal(err)
	}
	report, warn := resolveRenamedReport(sd, "worker", peer, platform.Env{})
	if report != "" || warn != "" {
		t.Fatalf("resolve=(%q, %q), want the refused pointer to resolve to the plain absence", report, warn)
	}
}

// TestResolveRenamedReportOwnNestedSkipsLink: inside the worker's own
// nested dir a candidate must be a real regular entry: a planted symlink
// named like the worker's rename is skipped (its target carries no report
// prefix), so the lookup keeps waiting for the dispatched report instead
// of resolving through the link.
func TestResolveRenamedReportOwnNestedSkipsLink(t *testing.T) {
	sd := t.TempDir()
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(dir, "worker-dispatched.md")
	pointer := filepath.Join(sd, "last-report-worker")
	if err := os.WriteFile(pointer, []byte(expected+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "target.md"), filepath.Join(dir, "worker-answer.md")); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	target := filepath.Join(dir, "target.md")
	if err := os.WriteFile(target, []byte("# behind the link\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(pointer)
	if err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	if err := os.Chtimes(target, later, later); err != nil {
		t.Fatal(err)
	}
	report, warn := resolveRenamedReport(sd, "worker", expected, platform.Env{})
	if report != expected || warn != "" {
		t.Fatalf("resolve=(%q, %q), want the dispatched report with no link-followed rename", report, warn)
	}
}

// TestRecordedTaskRolePeerNestedNoSidecar: an ineligible nested pointer
// guides no sidecar read — the peer directory's sidecar for the same report
// name contributes no role — while the worker's own nested sidecar keeps
// guiding exactly as before.
func TestRecordedTaskRolePeerNestedNoSidecar(t *testing.T) {
	sd := t.TempDir()
	peerDir := filepath.Join(sd, "reports", "other")
	if err := os.MkdirAll(peerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerDir, "worker-x.md"), []byte("peer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerDir, "worker-x.dispatch.json"), []byte(`{"role":"reviewer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(filepath.Join(peerDir, "worker-x.md")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RecordedTaskRole(sd, "worker"); got != "" {
		t.Fatalf("role=%q, want a peer nested pointer to contribute no sidecar role", got)
	}
	ownDir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(ownDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ownDir, "worker-x.md"), []byte("own\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ownDir, "worker-x.dispatch.json"), []byte(`{"role":"implementer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "last-report-worker"), []byte(filepath.Join(ownDir, "worker-x.md")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := RecordedTaskRole(sd, "worker"); got != "implementer" {
		t.Fatalf("role=%q, want the own nested sidecar to keep guiding", got)
	}
}

// TestPeerNestedPointerSettlesNoReport: the real wait loop on a pointer
// naming a peer's existing nested report never completes on it — the run
// settles settled-no-report, never done.
func TestPeerNestedPointerSettlesNoReport(t *testing.T) {
	f := newBackgroundFixture(t, backgroundShellScreen, nil)
	platform.Now = time.Now
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "0"}
	f.env["HERDR_WORKSPACE_ID"] = "ws"
	peer := filepath.Join(f.sd, "reports", "other", "worker-20261202T000000.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte("# peer report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(peer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := f.waitForRun(t, 20000)
	if code != 6 || !strings.Contains(out, `"status":"settled-no-report"`) || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q, want settled-no-report / exit 6: a peer nested pointer never settles done", code, out)
	}
}
