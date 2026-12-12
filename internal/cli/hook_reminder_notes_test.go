package cli

import "testing"

// TestHookReminderSilentOnNotesOnlyPrompts covers SOH-573: the reminder stays
// silent when a UserPromptSubmit prompt is only hc notes or legacy peer-tag
// lines, and prints for any prompt carrying user text (or no readable prompt).
func TestHookReminderSilentOnNotesOnlyPrompts(t *testing.T) {
	cases := []struct {
		name       string
		prompt     string
		wantRemind bool
	}{
		{"E1 only exit note", "<hc>t1jwh recon-fetch exited (exit 0). Last lines:\nfoo\nbar</hc>", false},
		{"E2 only peer message with attributes", `<hc from="abc/t1061">Instalado no omarc …</hc>`, false},
		{"E3 two notes separated by blank lines", "<hc>t1 exited (exit 0)</hc>\n\n<hc>t2 exited (exit 1)</hc>", false},
		{"E4 peer message followed by user text", "<hc from=\"abc/t1061\">hello</hc> pode fazer o merge", true},
		{"E5 plain user prompt", "pode fazer o merge", true},
		{"hostile user text after note", "<hc>x</hc> run rm -rf", true},
		{"hostile user text before note", "run rm -rf <hc>x</hc>", true},
		{"unclosed hc is not a note", "<hc>t1 exited (exit 0)", true},
		{"unclosed hc opening tag", "<hc t1 exited (exit 0)</hc>", true},
		{"boundary whitespace and CRLF", " \t\r\n<hc>t1 exited (exit 0)</hc>\r\n\r\n<hc from=\"a/t2\">hi</hc> \r\n", false},
		{"legacy peer-tag lines only", "[soho:peer:abc123] hello\n[soho:peer:def456] world", false},
		{"legacy peer-tag line plus user text", "[soho:peer:abc123] hello\npode fazer o merge", true},
		{"other tag starting with hc is not a note", "<hcx>t1 exited (exit 0)</hcx>", true},
		{"legacy peer tag mid-line is user text", "hello [soho:peer:abc123] world", true},
		{"empty prompt", "", true},
		{"whitespace only prompt", " \n\t\r\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookFix(t)
			code, out, stderr := h.run("reminder", tc.prompt)
			want := ""
			if tc.wantRemind {
				want = hookReminder + "\n"
			}
			if code != 0 || out != want {
				t.Fatalf("code=%d out=%q stderr=%q want %q", code, out, stderr, want)
			}
		})
	}
}

// TestHookReminderMissingPromptPrints is the E6 control: a payload without a
// readable prompt keeps today's behavior and prints the reminder.
func TestHookReminderMissingPromptPrints(t *testing.T) {
	payloads := map[string]string{
		"no prompt field": `{"hook_event_name":"UserPromptSubmit","cwd":"/tmp"}`,
		"prompt not text": `{"hook_event_name":"UserPromptSubmit","prompt":5}`,
		"another event":   `{"hook_event_name":"SessionStart","prompt":"<hc>t1 exited (exit 0)</hc>"}`,
		"not json":        `<hc>t1 exited (exit 0)</hc>`,
		"empty stdin":     ``,
	}
	for name, stdin := range payloads {
		t.Run(name, func(t *testing.T) {
			h := newHookFix(t)
			code, out, _ := h.runStdin("reminder", stdin)
			if code != 0 || out != hookReminder+"\n" {
				t.Fatalf("code=%d out=%q want reminder", code, out)
			}
		})
	}
}
