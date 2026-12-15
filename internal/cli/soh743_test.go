package cli

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestSoh743SendBusyExits17 is SOH-743: a busy native Core send (hc exit
// 10, the status mismatch the backend maps to FailureBusy) exits 17,
// the busy half of the blocked-or-busy contract the blocked case in
// TestSoh629SendBlockedAndOtherFailure already covers. Removing the
// FailureBusy branch in cmdSendHc (send_hc.go) drops this to the
// unavailable exit 4, so this test fails under that mutant.
func TestSoh743SendBusyExits17(t *testing.T) {
	f := soh629SendFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "t11", "--json"}, Stdout: `{"address":"t11","state":"live","status":{"state":"idle","turn":1}}`},
		{Argv: []string{"send", "--json", "--", "t11"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"the terminal is working"}}`},
	})
	code, out, stderr := f.run(t, "send", "t11", "hello")
	if code != 17 {
		t.Fatalf("code=%d out=%q stderr=%q, want busy exit 17", code, out, stderr)
	}
	if out != "" || !strings.Contains(stderr, "is busy") {
		t.Fatalf("out=%q stderr=%q, want the busy refusal on stderr and nothing on stdout", out, stderr)
	}
	if sends := soh629SendCalls(t, f); len(sends) != 1 {
		t.Fatalf("the busy attempt must be the only send, sends=%#v", sends)
	}
}
