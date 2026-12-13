package job

import "testing"

func TestReportEnvItems(t *testing.T) {
	items := reportItems("- [env] no ports; host: go test ./...\n- [env]\n```\n- [env] fenced reason\n```\n- [env] reason [done]\n- [env] [env] repeated\n- [done] delivered\n")
	// SOH-722: "- [env] reason [done]" and "- [env] [env] repeated" keep
	// their leading env marker (with a reason) instead of being dropped.
	if len(items) != 5 || items[0].Estado != "env" || items[1].Estado != "partial" || items[2].Estado != "env" || items[3].Estado != "env" || items[4].Estado != "done" {
		t.Fatalf("items=%+v", items)
	}
	t.Logf("items=%+v", items)
}
