package spawn

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestSpawnHcClaudeTrustNonClaudeKindKeepsGenericLine is the kind
// discriminator for the folder-trust warning in spawn: the same
// status-blocked fixture that drives TestSpawnHcClaudeTrustStatusBlocked
// for claude (the hc status already reports blocked, so the screen read
// for printing is the one checked) with kind codex and a Claude-like
// trust screen keeps the generic blocked line and never the
// claude folder-trust line.
func TestSpawnHcClaudeTrustNonClaudeKindKeepsGenericLine(t *testing.T) {
	for _, kind := range []string{"codex", "grok"} {
		t.Run(kind, func(t *testing.T) { spawnHcTrustNonClaudeKind(t, kind) })
	}
}

func spawnHcTrustNonClaudeKind(t *testing.T, kind string) {
	statusBlocked := `{"address":"t7","name":"reviewer","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":"blocked","msg":"permission prompt","app":"` + kind + `"},"pid":54449}`
	cwd, bin, _, env, cfg := hcSpawnFixture(t, "reviewer", kind)
	body, _ := json.Marshal(map[string]string{"text": claudeTrustScreen})
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: statusBlocked},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: string(body)},
		fakecli.Rule{Argv: []string{"read", "t7", "--lines", "40", "--json"}, Stdout: string(body)},
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"reviewer", "--timeout", "60000"}, cfg, env, cwd, conn, nil)
	code := 0
	if exit != nil {
		code = exit.Code
	}
	if code != 7 {
		t.Fatalf("exit=%+v want=7 (code %d) stderr=%s out=%s calls=%v", exit, code, stderr, out, calls)
	}
	if !spawnJSONHasField(t, out.String(), `"status": "blocked_at_startup"`) || !strings.Contains(out.String(), claudeTrustScreen) {
		t.Fatalf("missing status or screen: %s", out)
	}
	if !strings.Contains(stderr.String(), "is blocked during startup (update prompt") {
		t.Fatalf("missing generic blocked line: %s", stderr)
	}
	if strings.Contains(stderr.String(), "folder-trust dialog") {
		t.Fatalf("claude folder-trust line present for kind %s: %s", kind, stderr)
	}
	for _, call := range calls {
		switch call.Argv[0] {
		case "send", "keys":
			t.Fatalf("unexpected call (dialog must never be answered): %v", call.Argv)
		}
	}
}
