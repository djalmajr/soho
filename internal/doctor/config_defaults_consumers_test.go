package doctor

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestConfigDefaultsConsumerDoctorEmptyConfig(t *testing.T) {
	t.Run("config line uses the table defaults", func(t *testing.T) {
		got := paneColumnsDoctor(t, nil)
		want := "ok     config: layout=split approvals= auto_approve=off reuse_workers=on multi_role=on worker_context=\n"
		if !strings.Contains(got, want) {
			t.Fatalf("missing exact empty-config line %q:\n%s", want, got)
		}
		if strings.Contains(got, "config: multi_role='split' is not on|off") {
			t.Fatalf("empty multi_role produced an invalid-value warning:\n%s", got)
		}
	})
	t.Run("empty hooks_review does not warn", func(t *testing.T) {
		got := paneColumnsDoctor(t, nil)
		if strings.Contains(got, "config: hooks_review=") {
			t.Fatalf("empty hooks_review produced a warning:\n%s", got)
		}
	})
	t.Run("pane_columns with unset regrid does not warn", func(t *testing.T) {
		got := paneColumnsDoctor(t, map[string]string{"pane_columns": "1,2,3"})
		if strings.Contains(got, "config: pane_columns is set but regrid=off") {
			t.Fatalf("unset regrid produced the off warning:\n%s", got)
		}
	})
	t.Run("init reports the split layout", func(t *testing.T) {
		env, root := paneContextFixture(t, []fakecli.Rule{
			{Argv: []string{"--version"}, Stdout: "herdr 1.2.3\n"},
			{Argv: []string{"status", "server"}, Stdout: "server 1.2.3\n"},
			{Argv: []string{"agent", "get", "w0test:p0a"}, Stdout: `{"result":{"agent":{"name":"orchestrator"}}}`},
			{Argv: []string{"pane", "get", "w0test:p0a"}, Stderr: `{"error":{"code":"pane_gone","message":"pane is not alive"}}`, Code: 1},
		})
		env["HERDR_PANE_ID"], env["HERDR_WORKSPACE_ID"] = "w0test:p0a", "ws"
		out, _ := runCmdInit(t, env, root)
		if !strings.Contains(out, `"layout": "split"`) {
			t.Fatalf("init did not report layout=split:\n%s", out)
		}
	})
}
