package cli

// SOH-752: when gc's close of a registered idle orphan is refused by the
// release close path (releaseOrphan dies with its exit-10 "pass --force"
// sentence because its own re-read no longer reads idle or done) but gc's
// re-read after that refusal reads idle again, gc keeps the terminal with
// its own fixed reason — "close refused; the terminal stays (run soho
// release <name> --close to retry)" — and never echoes release's refusal
// text, whose --force advice does not fit gc (gc has no such flag).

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

func TestSoh752RefusedCloseStillIdleKeepsGcSentence(t *testing.T) {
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
		"reg-stubborn\tt2\tcodex\t2026-10-31T00:00:00Z\n"), 0o600); err != nil {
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

	term := func(address, name, parent, status string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":%s,"cwd":%q,"labels":{"soho.session":"sX"},%s}`,
			address, name, parent, root, status)
	}
	idle := `"status":{"state":"idle","app":"codex"}`
	listing := `{"terminals":[` + strings.Join([]string{
		term("t1", "orchestrator", `null`, `"status":{"state":"idle","app":"claude-code"}`),
		term("t2", "reg-stubborn", `"t1"`, idle),
	}, ",") + `]}`
	liveRecordState := func(address, name, state string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":"t1","cwd":%q,"reported":true,"labels":{"soho.session":"sX"},"status":{"state":%q,"app":"codex"},"pid":4242}`,
			address, name, root, state)
	}
	// The staged disagreement: gc's re-read before the close reads idle
	// (call 1), releaseOrphan's own re-read reads working (call 2, its
	// exit-10 refusal), and gc's re-read after the refusal reads idle
	// again (call 3). Both the by-name and the by-address argv carry the
	// same sequence, and a generic idle rule catches any later read.
	sequence := func(argv []string) []fakecli.Rule {
		return []fakecli.Rule{
			{Argv: argv, ArgvPrefix: true, Call: 1, Stdout: liveRecordState("t2", "reg-stubborn", "idle")},
			{Argv: argv, ArgvPrefix: true, Call: 2, Stdout: liveRecordState("t2", "reg-stubborn", "working")},
			{Argv: argv, ArgvPrefix: true, Call: 3, Stdout: liveRecordState("t2", "reg-stubborn", "idle")},
			{Argv: argv, ArgvPrefix: true, Stdout: liveRecordState("t2", "reg-stubborn", "idle")},
		}
	}
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"kill", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t2","state":"finished"}`},
		{Argv: []string{"rm", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t2"}`},
	}
	rules = append(rules, sequence([]string{"get", "reg-stubborn", "--json"})...)
	rules = append(rules, sequence([]string{"get", "t2", "--json"})...)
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

	oldOut, oldErr := platform.Stdout, platform.Stderr
	var outBuf, errBuf bytes.Buffer
	platform.Stdout, platform.Stderr = &outBuf, &errBuf
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return Run([]string{"gc", "--yes"}, env)
	}()
	out, errOut := outBuf.String(), errBuf.String()
	calls, callsErr := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
	if callsErr != nil && !os.IsNotExist(callsErr) {
		t.Fatal(callsErr)
	}

	wantKept := "kept orphan worker terminal t2 reg-stubborn (released without --close; " +
		"close refused; the terminal stays (run soho release reg-stubborn --close to retry))"
	if code != 0 || errOut != "" || !strings.Contains(out, wantKept) {
		t.Fatalf("code=%d stdout=%q stderr=%q; want kept line %q; hc calls=%v", code, out, errOut, wantKept, calls)
	}
	if strings.Contains(out, "--force") || strings.Contains(errOut, "--force") {
		t.Fatalf("gc echoed release's --force advice: stdout=%q stderr=%q; hc calls=%v", out, errOut, calls)
	}
	if strings.Contains(out, "released reg-stubborn") {
		t.Fatalf("stdout=%q; the refused terminal must stay, not be released", out)
	}
	for _, prefix := range [][]string{{"kill", "t2"}, {"rm", "t2"}} {
		if indexes := hcCallIndexes(calls, prefix); len(indexes) != 0 {
			t.Fatalf("%v was called (indexes %v); the refused close must not kill or remove the terminal; calls=%v", prefix, indexes, calls)
		}
	}
	registry, err := os.ReadFile(filepath.Join(sd, "released-panes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(registry), "reg-stubborn\tt2\t") {
		t.Fatalf("released-panes row lost after the refused close: %q", registry)
	}
}
