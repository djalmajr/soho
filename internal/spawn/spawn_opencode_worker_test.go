package spawn

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

func opencodeWorkerRecord(state string) string {
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"},"status":{"state":%q,"app":"opencode"},"pid":54449}`, state)
}

// opencodeInputReadyRead answers the primary-profile Start's input-readiness
// gate (SOH-420): one visible read of the created terminal whose screen
// carries OpenCode's interactive session bar. Every fixture that lets a
// primary Start reach ready scripts this read.
func opencodeInputReadyRead() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, ArgvPrefix: true, Stdout: `{"text":"/repo  3.2K (1%)  ctrl+p commands\n","complete":true,"how":"screen"}`}
}

func TestSpawnNativeOpenCodeUsesOwnedAdapter(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t) // the owned adapter wrapper is built only where worker-exit supervision is built
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "worker", "opencode")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: opencodeWorkerRecord("idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: opencodeWorkerRecord("idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: opencodeWorkerRecord("idle")},
		opencodeInputReadyRead(),
	)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	out, _, calls := spawnHcWithConn(t, bin, []string{"worker", "--model", "provider/model"}, ctx, env, cwd, conn)
	assertHcOnlyReads(t, bin, calls)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn result %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	argv, _ := params["argv"].([]any)
	tokens := make([]string, 0, len(argv))
	for _, token := range argv {
		tokens = append(tokens, fmt.Sprint(token))
	}
	joined := strings.Join(tokens, "\x00")
	if !strings.Contains(joined, workerexit.Mode+"\x00--root") || !strings.Contains(joined, "--adapter\x00opencode") {
		t.Fatalf("adapter argv %q", joined)
	}
	if strings.Contains(joined, "--standalone") {
		t.Fatalf("managed standalone leaked to the wrapper: %q", joined)
	}
	session, err := workerexit.LookupLaunch(filepath.Join(state, "sX"), "t7")
	if err != nil || session.Kind != "opencode" {
		t.Fatalf("index %+v err=%v", session, err)
	}
}
