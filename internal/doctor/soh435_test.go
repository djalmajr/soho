package doctor

// SOH-435: doctor warns about live hc children of the caller that run a
// known assistant and have no roster row, registered or not, saying why:
// released without --close, not in the roster or the released registry,
// and its cwd no longer exists when the terminal's cwd is gone. A terminal
// of another parent, with unknown parent, running no known assistant, or a
// wake- wrapper is never warned about.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestSoh435DoctorWarnsUnregisteredAndCwdGoneChildren(t *testing.T) {
	root := t.TempDir()
	bin, state := filepath.Join(root, "bin"), filepath.Join(root, "state", "ws")
	for _, dir := range []string{bin, state, filepath.Join(root, "skill")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte("rostered\tt11\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeDoctorReleasedPanes(t, root,
		"reg-idle\tt2\tcodex\tnow",
		"reg-gone\tt3\tcodex\tnow",
		"reg-working\tt10\tcodex\tnow",
		"foreign\tt9\tcodex\tnow",
		"unknown-parent\tt8\tcodex\tnow",
	)
	gone := filepath.Join(root, "gone-wt")
	term := func(address, name, parent, cwd, status string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":%s,"cwd":%q,"labels":{"soho.session":"ws"},%s}`,
			address, name, parent, cwd, status)
	}
	idle := `"status":{"state":"idle","app":"codex"}`
	working := `"status":{"state":"working","app":"codex"}`
	fgGone := fmt.Sprintf(`"status":{"state":"idle","app":"codex"},"foreground":{"name":"codex","cwd":%q}`, gone)
	listing := `{"terminals":[` + strings.Join([]string{
		term("t2", "reg-idle", `"t1"`, root, idle),
		term("t3", "reg-gone", `"t1"`, gone, idle),
		term("t4", "stray", `"t1"`, root, idle),
		term("t5", "stray-gone", `"t1"`, gone, idle),
		term("t12", "stray-fg-gone", `"t1"`, root, fgGone),
		term("t6", "child-shell", `"t1"`, root, `"foreground":{"name":"zsh"}`),
		term("t7", "wake-w1", `"t1"`, root, idle),
		term("t8", "unknown-parent", `42`, root, idle),
		term("t9", "foreign", `"t99"`, root, idle),
		term("t10", "reg-working", `"t1"`, root, working),
		term("t11", "rostered", `"t1"`, root, idle),
	}, ",") + `]}`
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"ws"}}`},
		{Argv: []string{"ls", "--json"}, Stdout: listing},
	}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "PATH": bin, "SOHO_FAKECLI_CONFIG": bin, "SOHO_DIR": filepath.Join(root, "state"), "SOHO_TRANSPORT": "hc", "SOHO_SKILL_DIR": filepath.Join(root, "skill"), "HC_TERMINAL_ID": "t1"}
	var out strings.Builder
	s := &Say{Out: &out}
	doctorNativeOrphanChildren(&core.Config{Entries: map[string]core.ConfigEntry{}}, backend.New(env), env, root, s)
	want := strings.Join([]string{
		"warn   orphan terminal: 'reg-idle' (t2, idle) is not in the roster; close it with: soho release reg-idle --close",
		"warn   orphan terminal: 'reg-gone' (t3, idle) is not in the roster (released without --close; its cwd no longer exists); close it with: soho release reg-gone --close",
		"warn   orphan terminal: 'stray' (t4, idle) is not in the roster or the released registry; close it by hand with: hc kill t4 && hc rm t4",
		"warn   orphan terminal: 'stray-gone' (t5, idle) is not in the roster or the released registry; its cwd no longer exists; close it by hand with: hc kill t5 && hc rm t5",
		"warn   orphan terminal: 'stray-fg-gone' (t12, idle) is not in the roster or the released registry; its cwd no longer exists; close it by hand with: hc kill t12 && hc rm t12",
		"warn   orphan terminal: 'reg-working' (t10, working) is not in the roster; close it with: soho release reg-working --close",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("warnings=%q want %q", out.String(), want)
	}
	for _, ignored := range []string{"child-shell", "wake-w1", "unknown-parent", "foreign", "rostered"} {
		if strings.Contains(out.String(), ignored) {
			t.Fatalf("warning names %q, which must be ignored: %q", ignored, out.String())
		}
	}
}
