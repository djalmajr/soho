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

// TestSoh629SendDelegatesAssignmentForms is F2: the --assignment/--type
// forms delegate to the peer send (which refuses them here with its own
// messages), never to the hc parser's unknown-option refusal.
func TestSoh629SendDelegatesAssignmentForms(t *testing.T) {
	t.Run("assignment_without_type", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		code, _, stderr := f.run(t, "send", "worker", "hello", "--assignment")
		if code != 2 || !strings.Contains(stderr, "--assignment expects a value") {
			t.Fatalf("code=%d stderr=%q, want the delegated --assignment refusal", code, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 0 {
			t.Fatalf("nothing may be sent, sends=%#v", sends)
		}
	})
	t.Run("assignment_with_type", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		code, _, stderr := f.run(t, "send", "worker", "hello", "--assignment", "asg1", "--type", "ready")
		if code != 2 || !strings.Contains(stderr, "only review.question is free text") {
			t.Fatalf("code=%d stderr=%q, want the delegated --type refusal", code, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 0 {
			t.Fatalf("nothing may be sent, sends=%#v", sends)
		}
	})
	t.Run("type_without_assignment", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		code, _, stderr := f.run(t, "send", "worker", "hello", "--type", "review.question")
		if code != 2 || !strings.Contains(stderr, "--assignment and --type must be passed together") {
			t.Fatalf("code=%d stderr=%q, want the delegated pair refusal", code, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 0 {
			t.Fatalf("nothing may be sent, sends=%#v", sends)
		}
	})
}

// TestSoh629SendFromFile is F2: --file sends the file body with its
// trailing newlines trimmed, as one argument; a missing file refuses
// exit 2 with nothing sent.
func TestSoh629SendFromFile(t *testing.T) {
	t.Run("file_present", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		path := filepath.Join(f.root, "msg.txt")
		if err := os.WriteFile(path, []byte("first line\nsecond $HOME\n\n\n"), 0600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.run(t, "send", "worker", "--file", path)
		if code != 0 || out != "sent to t7\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		sends := soh629SendCalls(t, f)
		if len(sends) != 1 {
			t.Fatalf("sends=%#v", sends)
		}
		want := []string{"send", "--json", "--", "t7", "first line\nsecond $HOME"}
		if strings.Join(sends[0].Argv, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("send argv=%q, want %q", sends[0].Argv, want)
		}
	})
	t.Run("file_missing", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		code, _, stderr := f.run(t, "send", "worker", "--file", filepath.Join(f.root, "no-such.txt"))
		if code != 2 || !strings.Contains(stderr, "cannot read --file") {
			t.Fatalf("code=%d stderr=%q, want exit 2 cannot-read", code, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 0 {
			t.Fatalf("nothing may be sent, sends=%#v", sends)
		}
	})
}

// TestSoh629SendBlockedAndOtherFailure is F2: a Core blocked send (hc
// exit 9) maps to exit 17, and any other send failure maps to the legacy
// unavailable exit 4.
func TestSoh629SendBlockedAndOtherFailure(t *testing.T) {
	t.Run("blocked", func(t *testing.T) {
		f := soh629SendFixture(t, []fakecli.Rule{
			{Argv: []string{"get", "t8", "--json"}, Stdout: `{"address":"t8","state":"live","status":{"state":"idle","turn":1}}`},
			{Argv: []string{"send", "--json", "--", "t8"}, ArgvPrefix: true, Code: 9, Stderr: "blocked on a prompt"},
		})
		code, out, stderr := f.run(t, "send", "t8", "hello")
		if code != 17 || !strings.Contains(stderr, "blocked on a prompt") {
			t.Fatalf("code=%d out=%q stderr=%q, want blocked exit 17", code, out, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 1 {
			t.Fatalf("the blocked attempt must be the only send, sends=%#v", sends)
		}
	})
	t.Run("other_failure", func(t *testing.T) {
		f := soh629SendFixture(t, []fakecli.Rule{
			{Argv: []string{"get", "t10", "--json"}, Stdout: `{"address":"t10","state":"live","status":{"state":"idle","turn":1}}`},
			{Argv: []string{"send", "--json", "--", "t10"}, ArgvPrefix: true, Code: 1, Stderr: "boom"},
		})
		code, out, stderr := f.run(t, "send", "t10", "hello")
		if code != 4 || out != "" || !strings.Contains(stderr, "unavailable") {
			t.Fatalf("code=%d out=%q stderr=%q, want unavailable exit 4", code, out, stderr)
		}
		if sends := soh629SendCalls(t, f); len(sends) != 1 {
			t.Fatalf("the failed attempt must be the only send, sends=%#v", sends)
		}
	})
}

// TestSoh629SendHcTimeoutSpellings is F3: the hc --timeout parser accepts
// the same spellings as the legacy parser with the same milliseconds (the
// JS Number() spellings through peer.ParsePositiveInt, durations through
// core.ParseTimeoutMS), and refuses 0 as the legacy parser does.
func TestSoh629SendHcTimeoutSpellings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    string
		wantMS int64
		wantOK bool
	}{
		{"1e3", "1e3", 1000, true},
		{"12.0", "12.0", 12, true},
		{"0x10", "0x10", 16, true},
		{"500ms", "500ms", 500, true},
		{"2s", "2s", 2000, true},
		{"0", "0", 0, false},
		{"malformed", "abc", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms, ok := sendHcTimeoutMS(tc.raw)
			if ok != tc.wantOK || (ok && ms != tc.wantMS) {
				t.Fatalf("sendHcTimeoutMS(%q) = %d, %v; want %d, %v", tc.raw, ms, ok, tc.wantMS, tc.wantOK)
			}
			f := soh629SendFixture(t, nil)
			code, _, stderr := f.run(t, "send", "worker", "hello", "--timeout", tc.raw)
			if tc.wantOK && tc.wantMS < 500 {
				// A 12 ms budget cannot carry a fake-Core round trip; the
				// helper assertion above proves the milliseconds, and the
				// handler must not answer with the exit-2 timeout refusal.
				if code == 2 || strings.Contains(stderr, "--timeout expects") {
					t.Fatalf("accepted spelling refused as malformed: code=%d stderr=%q", code, stderr)
				}
			} else if tc.wantOK {
				if code != 0 {
					t.Fatalf("accepted spelling: code=%d stderr=%q", code, stderr)
				}
				if sends := soh629SendCalls(t, f); len(sends) != 1 {
					t.Fatalf("sends=%#v", sends)
				}
			} else {
				if code != 2 || !strings.Contains(stderr, "--timeout expects") {
					t.Fatalf("refused spelling: code=%d stderr=%q, want exit 2", code, stderr)
				}
				if sends := soh629SendCalls(t, f); len(sends) != 0 {
					t.Fatalf("nothing may be sent, sends=%#v", sends)
				}
			}
		})
	}
}

// TestSoh629SendAddressWithoutCallerTerminal is F4: a Core address is
// sent as given with no HC_TERMINAL_ID and no session/state resolution,
// while a roster name still needs the caller's session (exit 2).
func TestSoh629SendAddressWithoutCallerTerminal(t *testing.T) {
	t.Run("address_without_caller_terminal", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		delete(f.env, "HC_TERMINAL_ID")
		code, out, stderr := f.run(t, "send", "t9", "hello")
		if code != 0 || out != "sent to t9\n" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		code, out, stderr = f.run(t, "send", "machine1/t9", "remote")
		if code != 0 || out != "sent to machine1/t9\n" {
			t.Fatalf("machine: code=%d out=%q stderr=%q", code, out, stderr)
		}
		sends := soh629SendCalls(t, f)
		if len(sends) != 2 || sends[0].Argv[3] != "t9" || sends[1].Argv[3] != "machine1/t9" {
			t.Fatalf("sends=%#v", sends)
		}
	})
	t.Run("roster_name_without_caller_terminal", func(t *testing.T) {
		f := soh629SendFixture(t, nil)
		delete(f.env, "HC_TERMINAL_ID")
		code, _, stderr := f.run(t, "send", "worker", "hello")
		if code != 2 || !strings.Contains(stderr, "not inside an hc terminal (HC_TERMINAL_ID is not set)") {
			t.Fatalf("code=%d stderr=%q, want exit 2 without a caller terminal", code, stderr)
		}
		// The refusal happens before any Core call: no calls file at all.
		callsPath := filepath.Join(f.root, "bin", "hc.calls.jsonl")
		if raw, err := os.ReadFile(callsPath); err == nil && len(raw) != 0 {
			t.Fatalf("no Core call may happen, calls=%q", raw)
		} else if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})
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
