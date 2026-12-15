package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh629SendFixture is a transport=hc project: caller t1 of session sX,
// roster rows worker->t7 and deadworker->tdead under <state>/sX, and a
// fake Core answering the gets and sends the test names.
func soh629SendFixture(t *testing.T, rules []fakecli.Rule) hcGuardFixture {
	t.Helper()
	f := newHcGuardFixture(t)
	sd := filepath.Join(f.root, "state", "sX")
	if err := os.MkdirAll(sd, 0700); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tt7\tclaude\timplementer\t\t\t\t\t\t\t\t\n" +
		"deadworker\ttdead\tclaude\timplementer\t\t\t\t\t\t\t\t\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0600); err != nil {
		t.Fatal(err)
	}
	f.env["HC_TERMINAL_ID"] = "t1"
	f.env["SOHO_FAKECLI_CONFIG"] = filepath.Join(f.root, "bin")
	f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
	all := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"get", "t7", "--json"}, Stdout: `{"address":"t7","name":"worker","state":"live","labels":{"soho.session":"sX"},"status":{"state":"idle","turn":3}}`},
		{Argv: []string{"get", "t9", "--json"}, Stdout: `{"address":"t9","state":"live","status":{"state":"idle","turn":1}}`},
		{Argv: []string{"get", "machine1/t9", "--json"}, Stdout: `{"address":"t9","state":"live","status":{"state":"idle","turn":1}}`},
		{Argv: []string{"get", "tdead", "--json"}, Stdout: `{"address":"tdead","state":"finished"}`},
		{Argv: []string{"send", "--json", "--", "t7"}, ArgvPrefix: true, Stdout: `{"turn":4,"started":true}`},
		{Argv: []string{"send", "--json", "--", "t9"}, ArgvPrefix: true, Stdout: `{"turn":2,"started":true}`},
		{Argv: []string{"send", "--json", "--", "machine1/t9"}, ArgvPrefix: true, Stdout: `{"turn":2,"started":true}`},
	}
	if _, err := fakecli.Install(t, filepath.Join(f.root, "bin"), "hc", append(all, rules...)); err != nil {
		t.Fatal(err)
	}
	return f
}

func soh629SendCalls(t *testing.T, f hcGuardFixture) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.root, "bin", "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var sends []fakecli.Call
	for _, c := range calls {
		if len(c.Argv) > 0 && c.Argv[0] == "send" {
			sends = append(sends, c)
		}
	}
	return sends
}

// TestSoh629SendResolvesRosterAndSendsExactText is E1: the roster name
// resolves to the worker's terminal and the text reaches Core as one
// argument, byte-for-byte, with no --wait.
func TestSoh629SendResolvesRosterAndSendsExactText(t *testing.T) {
	f := soh629SendFixture(t, nil)
	text := "hello $HOME; rm -rf / 'quoted' \"dq\" $(whoami) `tick` --wait"
	code, out, stderr := f.run(t, "send", "worker", text)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if out != "sent to t7\n" {
		t.Fatalf("out=%q, want sent to t7", out)
	}
	sends := soh629SendCalls(t, f)
	if len(sends) != 1 {
		t.Fatalf("sends=%#v", sends)
	}
	want := []string{"send", "--json", "--", "t7", text}
	if strings.Join(sends[0].Argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("send argv=%q, want %q", sends[0].Argv, want)
	}
	for _, a := range sends[0].Argv {
		if a == "--wait" {
			t.Fatalf("send used --wait: %q", sends[0].Argv)
		}
	}
	// Message words join like the legacy send.
	code, _, stderr = f.run(t, "send", "worker", "one", "two three")
	if code != 0 {
		t.Fatalf("words: code=%d stderr=%q", code, stderr)
	}
	sends = soh629SendCalls(t, f)
	if len(sends) != 2 || sends[1].Argv[len(sends[1].Argv)-1] != "one two three" {
		t.Fatalf("joined sends=%#v", sends)
	}
}

// TestSoh629SendAcceptsCoreAddresses is E2: a bare t… address and a
// <machine>/t… address are accepted without a roster row.
func TestSoh629SendAcceptsCoreAddresses(t *testing.T) {
	f := soh629SendFixture(t, nil)
	if code, out, stderr := f.run(t, "send", "t9", "bare address"); code != 0 {
		t.Fatalf("bare: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if code, out, stderr := f.run(t, "send", "machine1/t9", "remote address"); code != 0 {
		t.Fatalf("machine: code=%d out=%q stderr=%q", code, out, stderr)
	}
	sends := soh629SendCalls(t, f)
	if len(sends) != 2 {
		t.Fatalf("sends=%#v", sends)
	}
	if got := sends[0].Argv[3] + " " + sends[0].Argv[4]; got != "t9 bare address" {
		t.Fatalf("bare send=%q", sends[0].Argv)
	}
	if got := sends[1].Argv[3] + " " + sends[1].Argv[4]; got != "machine1/t9 remote address" {
		t.Fatalf("machine send=%q", sends[1].Argv)
	}
}

// TestSoh629SendRefusesUnknownAndDead is E3: an unknown name, a name
// outside the roster and a dead terminal exit with the legacy code 4 and
// nothing is sent.
func TestSoh629SendRefusesUnknownAndDead(t *testing.T) {
	f := soh629SendFixture(t, nil)
	for _, tc := range []struct{ name, target, wantStderr string }{
		{"unknown name", "ghost", "no agent named 'ghost'"},
		{"outside roster", "outsider", "no agent named 'outsider'"},
		{"dead terminal", "deadworker", "gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, stderr := f.run(t, "send", tc.target, "hello")
			if code != 4 {
				t.Fatalf("code=%d out=%q stderr=%q, want legacy 4", code, out, stderr)
			}
			if !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr=%q, want containing %q", stderr, tc.wantStderr)
			}
			if sends := soh629SendCalls(t, f); len(sends) != 0 {
				t.Fatalf("nothing may be sent, sends=%#v", sends)
			}
		})
	}
}

// TestSoh629SendRefusesWorkerSender keeps the legacy sender refusal on hc:
// a rostered worker reports through its report file, not by message.
func TestSoh629SendRefusesWorkerSender(t *testing.T) {
	f := soh629SendFixture(t, nil)
	f.env["HC_TERMINAL_ID"] = "t7"
	code, _, stderr := f.run(t, "send", "deadworker", "hello")
	if code != 2 || !strings.Contains(stderr, "reports through its report file") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if sends := soh629SendCalls(t, f); len(sends) != 0 {
		t.Fatalf("sends=%#v", sends)
	}
}
