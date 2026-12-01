package kinds

// Issue 565: the crush kind's policy surface. Approvals map onto the three
// interactive tiers the pinned 0.104.0 TUI implements, and a tier it cannot
// implement (edits) refuses instead of silently broadening; the model and
// effort flags belong to `crush run` syntax only, so the TUI paths stay
// silent and the pin rides the launch profile instead.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func collectWarns() (func() []string, WarnFunc) {
	var got []string
	return func() []string { return got }, func(msg string) { got = append(got, msg) }
}

func TestCrushApprovalArgsTiers(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		wantArg []string
		wantErr string
	}{
		{mode: "", wantArg: nil},
		{mode: "ask", wantArg: nil},
		{mode: "auto", wantArg: []string{"-y"}},
		{mode: "full", wantArg: []string{"-yy"}},
		{mode: "unsandboxed", wantArg: []string{"-yy"}},
		{mode: "edits", wantErr: "crush has no edits approval tier"},
		{mode: "bogus", wantErr: "invalid approvals"},
	} {
		warns, warn := collectWarns()
		args, err := CrushApprovalArgs(tc.mode, warn)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("mode %q: err=%v, want containing %q", tc.mode, err, tc.wantErr)
			}
			if args != nil {
				t.Fatalf("mode %q: refusal still carried args %v", tc.mode, args)
			}
			continue
		}
		if err != nil {
			t.Fatalf("mode %q: %v", tc.mode, err)
		}
		if len(args) != len(tc.wantArg) {
			t.Fatalf("mode %q: args=%v, want %v", tc.mode, args, tc.wantArg)
		}
		for i := range args {
			if args[i] != tc.wantArg[i] {
				t.Fatalf("mode %q: args=%v, want %v", tc.mode, args, tc.wantArg)
			}
		}
		if tc.mode == "unsandboxed" {
			if len(warns()) != 1 || !strings.Contains(warns()[0], "runs as full") {
				t.Fatalf("unsandboxed warns()=%v", warns())
			}
		} else if len(warns()) != 0 {
			t.Fatalf("mode %q: unexpected warns %v", tc.mode, warns())
		}
	}
}

func TestCrushKindApprovalArgsRoutes(t *testing.T) {
	// The shared KindApprovalArgs entry routes crush to the tier mapper:
	// edits refuses here exactly as it does through CrushApprovalArgs, so
	// no generic path can hand crush an edits flag.
	if _, err := KindApprovalArgs("crush", "edits", func(string) {}); err == nil || !strings.Contains(err.Error(), "edits") {
		t.Fatalf("KindApprovalArgs(crush, edits) err=%v", err)
	}
	args, err := KindApprovalArgs("crush", "auto", func(string) {})
	if err != nil || len(args) != 1 || args[0] != "-y" {
		t.Fatalf("KindApprovalArgs(crush, auto) = %v, %v", args, err)
	}
}

func TestCrushKindNoModelNoEffortFlag(t *testing.T) {
	warns, warn := collectWarns()
	if got := KindModelArgs("crush", "openai/gpt-4o", "low", warn); got != nil {
		t.Fatalf("KindModelArgs(crush) = %v, want nil", got)
	}
	if len(warns()) != 1 || !strings.Contains(warns()[0], "run") || !strings.Contains(warns()[0], "config layer") {
		t.Fatalf("model warns()=%v", warns())
	}
	warns, warn = collectWarns()
	if got := KindEffortArgs("crush", "high", "openai/gpt-4o", platform.Env{}, warn); got != nil {
		t.Fatalf("KindEffortArgs(crush) = %v, want nil", got)
	}
	if len(warns()) != 0 {
		t.Fatalf("effort warns()=%v, want none (the pin carries the effort)", warns())
	}
}

func TestCrushMcpPolicy(t *testing.T) {
	args, ok := KindMcpArgs("crush", "none")
	if !ok || args != nil {
		t.Fatalf("KindMcpArgs(crush, none) = %v, %v; want nil, true (env-profile off switch)", args, ok)
	}
	if args, ok := KindMcpArgs("crush", "inherit"); !ok || args != nil {
		t.Fatalf("KindMcpArgs(crush, inherit) = %v, %v", args, ok)
	}
	if !KindMcpOff("crush") {
		t.Fatal("crush must be listed as a kind that can turn MCP off")
	}
}

func TestCrushFamilyDisplay(t *testing.T) {
	if got := KindFamilyDisplay("crush"); got != "by model" {
		t.Fatalf("KindFamilyDisplay(crush) = %q", got)
	}
}

func TestKnownKindsListsCrush(t *testing.T) {
	for _, k := range KnownKinds {
		if k == "crush" {
			return
		}
	}
	t.Fatalf("KnownKinds = %v, missing crush", KnownKinds)
}
