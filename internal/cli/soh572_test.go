package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// SOH-572: with `binds` as a regular file the write is refused (exit 2,
// the same message as before), but bind makes exactly one hc get — the
// inspection of the shown terminal. No session layer resolves for the
// inherited terminal in this fixture, so bind reuses the configuration it
// already loaded instead of loading the full layered config (which reads
// the inherited terminal with a second hc get) only to find the root.
func TestSoh572BindRefusalWithBindsAsFileMakesOneHcGet(t *testing.T) {
	f, bin := newBgFixture(t)
	root := filepath.Join(f.root, "state")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "binds"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "bind", bgShown)
	if code != 2 || out != "" {
		t.Fatalf("code=%d out=%q stderr=%q, want exit 2 with no stdout", code, out, stderr)
	}
	if !strings.HasPrefix(stderr, "soho: bind: cannot record the binding: ") || !strings.Contains(stderr, "is not a directory") || strings.Count(stderr, "\n") != 1 {
		t.Fatalf("stderr=%q, want today's cannot-record refusal", stderr)
	}
	calls := hcCalls(t, bin)
	if len(calls) != 1 || calls[0] != "get "+bgShown+" --json" {
		t.Fatalf("hc calls: %v, want exactly one get of the shown terminal", calls)
	}
}

// SOH-572 / E3: when a session layer does resolve for the inherited
// terminal, bind still loads the full layered config and writes under the
// session state root — the root the identity gate reads — even though
// that load reads the inherited terminal once more.
func TestSoh572BindWithSessionLayerWritesToSessionRoot(t *testing.T) {
	f, bin := newBgFixture(t)
	delete(f.env, "SOHO_DIR")
	agents := filepath.Join(f.root, ".agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "soho.conf"), []byte("state_dir=base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(f.root, "base", "s-"+bgInherit, "session.conf")
	if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("state_dir=redirected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "bind", bgShown)
	if code != 0 || stderr != "" || out != "{\"bound\":\""+bgShown+"\",\"session_id\":\""+bgSessionA+"\"}\n" {
		t.Fatalf("bind: code=%d out=%q stderr=%q", code, out, stderr)
	}
	redirected := filepath.Join(f.root, "redirected")
	rec, found, err := core.ReadBind(redirected, bgSessionA)
	if err != nil || !found || rec.Terminal != bgShown {
		t.Fatalf("binding at the session root: %+v found=%v err=%v", rec, found, err)
	}
	if _, err := os.Lstat(core.BindPath(filepath.Join(f.root, "base"), bgSessionA)); !os.IsNotExist(err) {
		t.Fatalf("a binding was written at the pre-session root: %v", err)
	}
	if calls := hcCalls(t, bin); strings.Join(calls, "|") != "get "+bgShown+" --json|get "+bgInherit+" --json" {
		t.Fatalf("hc calls: %v, want the shown inspection then the session-layer load", calls)
	}
	// The gate reads the same root: the bound job is no longer refused.
	if code, _, stderr := f.run(t, "status"); code != 0 || strings.Contains(stderr, "background job") {
		t.Fatalf("status after bind: code=%d stderr=%q", code, stderr)
	}
}
