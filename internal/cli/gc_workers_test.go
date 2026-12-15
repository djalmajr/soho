package cli

// SOH-435: gc lists the caller's orphan worker terminals in the dry run
// and, with --yes, closes only a registered idle or done one through the
// release close path (releaseOrphan). An unregistered terminal, a
// registered working one, a terminal of another parent or with unknown
// parent, and a terminal running no known assistant are listed or ignored
// and never closed.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

type gcWorkerFixture struct {
	root string
	sd   string
	bin  string
	env  platform.Env
	gone string
}

func newGcWorkerFixture(t *testing.T) *gcWorkerFixture {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	state, bin := filepath.Join(root, "state"), filepath.Join(root, "bin")
	home, conf := filepath.Join(root, "conf"), filepath.Join(root, "home")
	sd := filepath.Join(state, "sX")
	for _, dir := range []string{state, filepath.Join(sd, "wait"), home, conf, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\n"+
		"reg-idle\tt2\tcodex\t2026-10-31T00:00:00Z\n"+
		"reg-working\tt3\tcodex\t2026-10-31T00:00:00Z\n"+
		"foreign\tt9\tcodex\t2026-10-31T00:00:00Z\n"+
		"unknown-parent\tt8\tcodex\t2026-10-31T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteCopies(sd, []core.CopyRow{}); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteProcs(sd, []core.ProcRow{}); err != nil {
		t.Fatal(err)
	}
	oldDisk, oldSwap := platform.DiskFree, platform.SwapUsage
	platform.DiskFree = func(string) (int64, int64, bool) {
		return int64(60) * 1024 * 1024 * 1024, int64(100) * 1024 * 1024 * 1024, true
	}
	platform.SwapUsage = func(platform.Env) (int64, int64, bool) {
		return int64(30) * 1024 * 1024 * 1024, int64(100) * 1024 * 1024 * 1024, true
	}
	t.Cleanup(func() { platform.DiskFree, platform.SwapUsage = oldDisk, oldSwap })

	gone := filepath.Join(root, "gone-wt")
	term := func(address, name, parent, cwd, status string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":%s,"cwd":%q,"labels":{"soho.session":"sX"},%s}`,
			address, name, parent, cwd, status)
	}
	idle := `"status":{"state":"idle","app":"codex"}`
	working := `"status":{"state":"working","app":"codex"}`
	listing := `{"terminals":[` + strings.Join([]string{
		term("t1", "orchestrator", `null`, root, `"status":{"state":"idle","app":"claude-code"}`),
		term("t2", "reg-idle", `"t1"`, root, idle),
		term("t3", "reg-working", `"t1"`, root, working),
		term("t4", "stray-gone", `"t1"`, gone, idle),
		term("t5", "stray", `"t1"`, root, idle),
		term("t6", "child-shell", `"t1"`, root, `"foreground":{"name":"zsh"}`),
		term("t7", "wake-w1", `"t1"`, root, idle),
		term("t8", "unknown-parent", `42`, root, idle),
		term("t9", "foreign", `"t99"`, root, idle),
	}, ",") + `]}`
	liveRecord := func(address, name string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":"t1","cwd":%q,"reported":true,"labels":{"soho.session":"sX"},"status":{"state":"idle","app":"codex"},"pid":4242}`,
			address, name, root)
	}
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"get", "reg-idle", "--json"}, ArgvPrefix: true, Stdout: liveRecord("t2", "reg-idle")},
		{Argv: []string{"get", "t2", "--json"}, ArgvPrefix: true, Stdout: liveRecord("t2", "reg-idle")},
		{Argv: []string{"get", "t3", "--json"}, ArgvPrefix: true, Stdout: liveRecord("t3", "reg-working")},
		{Argv: []string{"get", "t8", "--json"}, ArgvPrefix: true, Stdout: liveRecord("t8", "unknown-parent")},
		{Argv: []string{"get", "t9", "--json"}, ArgvPrefix: true, Stdout: liveRecord("t9", "foreign")},
		{Argv: []string{"kill", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t2","state":"finished"}`},
		{Argv: []string{"rm", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t2"}`},
	}
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	path := bin
	if gitPath, err := exec.LookPath("git"); err == nil {
		gitBin := filepath.Dir(gitPath)
		if runtime.GOOS != "windows" {
			gitBin = t.TempDir()
			if err := os.Symlink(gitPath, filepath.Join(gitBin, "git")); err != nil {
				t.Fatal(err)
			}
		}
		path = strings.Join([]string{bin, gitBin}, string(os.PathListSeparator))
	}
	env := platform.Env{
		"PATH": path, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"GORACE":   fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off",
	}
	return &gcWorkerFixture{root: root, sd: sd, bin: bin, env: env, gone: gone}
}

func (f *gcWorkerFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return Run(append([]string{"gc"}, args...), f.env)
	}()
	return code, out.String(), stderr.String()
}

func (f *gcWorkerFixture) hcCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

func TestSoh435GcListsOrphanWorkerTerminals(t *testing.T) {
	f := newGcWorkerFixture(t)
	code, out, _ := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d out=%q", code, out)
	}
	for _, want := range []string{
		"orphan worker terminals:",
		"orphan worker terminal t2 reg-idle (released without --close)",
		"orphan worker terminal t3 reg-working (released without --close)",
		"orphan worker terminal t4 stray-gone (not in the roster or the released registry; its cwd no longer exists)",
		"orphan worker terminal t5 stray (not in the roster or the released registry)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout=%q, want line %q", out, want)
		}
	}
	for _, ignored := range []string{"child-shell", "wake-w1", "unknown-parent", "foreign"} {
		if strings.Contains(out, ignored) {
			t.Fatalf("stdout=%q names %q, which must be ignored", out, ignored)
		}
	}
	for _, call := range f.hcCalls(t) {
		if len(call.Argv) > 0 && call.Argv[0] == "kill" {
			t.Fatalf("dry run killed a terminal: %v", call.Argv)
		}
	}
}

func TestSoh435GcYesClosesOnlyRegisteredIdle(t *testing.T) {
	f := newGcWorkerFixture(t)
	code, out, errText := f.run(t, "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errText)
	}
	for _, want := range []string{
		"released reg-idle (terminal t2 closed; it was no longer in the roster)",
		"kept orphan worker terminal t3 reg-working (released without --close; not idle or done)",
		"kept orphan worker terminal t4 stray-gone (not in the roster or the released registry; its cwd no longer exists; gc closes only registered terminals)",
		"kept orphan worker terminal t5 stray (not in the roster or the released registry; gc closes only registered terminals)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout=%q, want line %q", out, want)
		}
	}
	for _, ignored := range []string{"child-shell", "wake-w1", "unknown-parent", "foreign"} {
		if strings.Contains(out, ignored) {
			t.Fatalf("stdout=%q names %q, which must be ignored", out, ignored)
		}
	}
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t2"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t2"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("kill/rm t2 calls: kills=%v rms=%v all=%v", kills, rms, f.hcCalls(t))
	}
	for _, setup := range []struct {
		verb, address string
	}{
		{"kill", "t3"}, {"kill", "t4"}, {"kill", "t5"}, {"kill", "t8"}, {"kill", "t9"},
		{"rm", "t3"}, {"rm", "t4"}, {"rm", "t5"},
	} {
		if indexes := hcCallIndexes(f.hcCalls(t), []string{setup.verb, setup.address}); len(indexes) != 0 {
			t.Fatalf("%s %s was called: %v", setup.verb, setup.address, indexes)
		}
	}
	registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(registry), "reg-idle\tt2\t") {
		t.Fatalf("registry row kept after close: %q", registry)
	}
	if !strings.Contains(string(registry), "reg-working\tt3\t") {
		t.Fatalf("registry row of the kept working terminal lost: %q", registry)
	}
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		t.Fatalf("herdr was called under hc")
	}
}
