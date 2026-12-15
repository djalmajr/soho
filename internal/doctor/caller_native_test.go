package doctor

// SOH-224 F1 (doctor half): a native caller mismatch repeats the gate's
// HC_TERMINAL_ID line, never the legacy inherited-HERDR_* remedy.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestDoctorNativeCallerMismatchUsesNativeText(t *testing.T) {
	// The declared record carries this test process's real parent pid but a
	// creation time ten minutes ahead, so the real start identity of that
	// pid falls before the creation window: the reused-pid native
	// mismatch, with no process-table seam beyond the ancestry override
	// the legacy caller tests already use. (testutil.CallerShellPIDs are
	// scripted fixture pids, not live processes, so their start identity
	// is unreadable; the parent pid started moments ago, inside a
	// now-based window, so the window must be moved ahead of it.)
	shell := os.Getppid()
	if shell <= 1 {
		t.Skip("no live parent pid to carry the declared record")
	}
	record := fmt.Sprintf(`{"address":"t1","name":"orch","state":"live","pid":%d,"created_ms":%d,"status":{"state":"working","app":"codex"}}`, shell, time.Now().Add(10*time.Minute).UnixMilli())
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: record},
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[` + record + `]}`},
		{Argv: []string{"--version", "--json"}, Stdout: "hc 0.1.14\n"},
		{Argv: []string{"server", "status", "--json"}, Stdout: doctorHcStatusJSON + "\n"},
		{Argv: []string{"connect", "--json"}, Stdout: doctorHcHelloOK + "\n"},
		{AnyArgs: true, Stdout: "{}\n"},
	}); err != nil {
		t.Fatal(err)
	}
	env, root := doctorHcEnv(t, bin)
	env["SOHO_TRANSPORT"] = "hc"
	env["SOHO_SKILL_DIR"] = filepath.Join(root, "skill")
	env["HC_TERMINAL_ID"] = "t1"
	t.Cleanup(platform.OverrideAncestorParents(map[int]int{os.Getpid(): shell, shell: 1}))
	var out strings.Builder
	DoctorCheck(doctorHcCtx("hc"), env, root, &out)
	got := out.String()
	want := fmt.Sprintf("HC_TERMINAL_ID='t1' is a live terminal but this process does not run in it (its process tree reaches the terminal's pid %d with a different start time, so the pid was reused)", shell)
	if !strings.Contains(got, want) {
		t.Fatalf("doctor output missing the native mismatch line %q:\n%s", want, got)
	}
	if strings.Contains(got, "inherited HERDR_*") || strings.Contains(got, "HERDR_PANE_ID='t1'") {
		t.Fatalf("doctor output carries the legacy remedy for a native mismatch:\n%s", got)
	}
}
