package agentexec

import "testing"

func TestRetiredKindRecognition(t *testing.T) {
	for _, tc := range []struct{ selector, want string }{
		{"cursor", "cursor"},
		{"Cursor", "cursor"},
		{"cursor-agent", "cursor"},
		{"cursor-agent.exe", "cursor"},
		{"cursor-agent.CMD", "cursor"},
		{`C:\tools\cursor-agent.exe`, "cursor"},
		{"/usr/local/bin/cursor-agent", "cursor"},
		{"gemini", "gemini"},
		{"gemini-cli", "gemini"},
		{"gemini.exe", "gemini"},
		{"grok", ""},
		{"agy", ""},
		{"opencode", ""},
		{"", ""},
		// Model IDs are outside this contract: a gemini-* model name is
		// never a retired kind selector.
		{"gemini-3.1-pro", ""},
		{"gemini-flash", ""},
	} {
		if got := RetiredKind(tc.selector); got != tc.want {
			t.Errorf("RetiredKind(%q)=%q, want %q", tc.selector, got, tc.want)
		}
	}
}

func TestRetiredMessageIsStable(t *testing.T) {
	for _, kind := range []string{"cursor", "gemini"} {
		want := "worker kind '" + kind + "' is retired; choose an active kind from 'soho kinds'"
		if got := RetiredMessage(kind); got != want {
			t.Errorf("RetiredMessage(%q)=%q, want %q", kind, got, want)
		}
	}
}
