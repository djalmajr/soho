package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestSoh269DoctorKeptWorkerOkLine(t *testing.T) {
	fixed := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	oldNow := platform.Now
	platform.Now = func() time.Time { return fixed }
	t.Cleanup(func() { platform.Now = oldNow })

	warning := "warn   worker 'worker' finished its task 31 min ago and is still open: release it (soho release worker --close), or keep it with a reason you state to the user\n"
	for _, tc := range []struct {
		name   string
		record func(report string) string // "" writes no record
		want   string
	}{
		{
			name: "kept for the current report (tab form accept writes)",
			record: func(report string) string {
				return report + "\t2026-11-16T11:40:00Z\tkeep: reuse for the fix round\n"
			},
			want: "ok     worker worker kept open: reuse for the fix round\n",
		},
		{
			name: "kept for the current report (space form)",
			record: func(report string) string {
				return report + " 2026-11-16T11:40:00Z keep: reuse for the fix round\n"
			},
			want: "ok     worker worker kept open: reuse for the fix round\n",
		},
		{
			name: "kept for an older report does not silence the warning",
			record: func(report string) string {
				old := filepath.Join(filepath.Dir(report), "worker-old.md")
				return old + "\t2026-11-15T11:40:00Z\tkeep: reuse for the fix round\n"
			},
			want: warning,
		},
		{
			name: "closed acceptance for the current report keeps the warning",
			record: func(report string) string {
				return report + "\t2026-11-16T11:40:00Z\n"
			},
			want: warning,
		},
		{
			name:   "no record keeps the warning byte-identical",
			record: func(string) string { return "" },
			want:   warning,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			sd := filepath.Join(root, "state", "ws")
			for _, dir := range []string{bin, filepath.Join(sd, "wait"), filepath.Join(sd, "reports")} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(sd, "agents.tsv"), "worker\tt2\tpi\timplementer\n")
			report := filepath.Join(sd, "reports", "worker.md")
			write(report, "report\n")
			at := fixed.Add(-31 * time.Minute)
			if err := os.Chtimes(report, at, at); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(sd, "last-report-worker"), report+"\n")
			if record := tc.record(report); record != "" {
				if err := os.MkdirAll(filepath.Join(sd, "accepted"), 0o700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(sd, "accepted", "worker"), record)
			}
			if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
				{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","name":"orchestrator","state":"live","labels":{"soho.session":"ws"}}`},
				{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t2","name":"worker","state":"live","status":{"state":"idle"}}]}`},
				{Argv: []string{"get", "worker", "--json"}, Stdout: `{"address":"t2","name":"worker","state":"live","status":{"state":"idle"}}`},
			}); err != nil {
				t.Fatal(err)
			}
			env := platform.Env{"HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "PATH": bin, "SOHO_FAKECLI_CONFIG": bin, "SOHO_DIR": filepath.Join(root, "state"), "SOHO_TRANSPORT": "hc", "SOHO_SKILL_DIR": filepath.Join(root, "skill"), "HERDR_ENV": "1", "HERDR_PANE_ID": "t1", "HERDR_WORKSPACE_ID": "ws", "HC_TERMINAL_ID": "t1"}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
			var out strings.Builder
			doctorDoneOpen(ctx, backend.New(env), env, root, &Say{Out: &out})
			if out.String() != tc.want {
				t.Fatalf("got %q want %q", out.String(), tc.want)
			}
		})
	}
}
