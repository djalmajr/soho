package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The checkpoint is resolved by CmdWait, through the same terminal.run
// request as a manual wake. These cases pin the public timeout, not a helper's
// internal return value.
func TestWakeCheckpointTimeout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		argv        []string
		global      string
		role        bool
		wantMillis  float64
		wantWarning bool
	}{
		{name: "default is thirty minutes", argv: []string{"w1", "--wake"}, wantMillis: 1800000},
		{name: "global override", argv: []string{"w1", "--wake"}, global: "10", wantMillis: 600000},
		{name: "role override", argv: []string{"w1", "--wake"}, role: true, wantMillis: 300000},
		{name: "explicit timeout wins", argv: []string{"w1", "--wake", "--timeout", "90s"}, global: "10", wantMillis: 90000},
		{name: "invalid value warns once and uses default", argv: []string{"w1", "--wake"}, global: "invalid", wantMillis: 1800000, wantWarning: true},
		{name: "minutes past the millisecond bound warn and use default", argv: []string{"w1", "--wake"}, global: "18446744073709551615", wantMillis: 1800000, wantWarning: true},
		{name: "minutes just past the int64 millisecond bound warn and use default", argv: []string{"w1", "--wake"}, global: "153722867280913", wantMillis: 1800000, wantWarning: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"w1"}, notFoundRule("wake-w1"))
			if tc.global != "" {
				f.env["SOHO_WAKE_CHECKPOINT_MINUTES"] = tc.global
			}
			if tc.role {
				roster := "w1\tp0a\tclaude\treviewer\n"
				if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
					t.Fatal(err)
				}
				f.env["SOHO_ROLE_REVIEWER_WAKE_CHECKPOINT_MINUTES"] = "5"
			}
			code, msg, out, stderr := f.cmd(t, tc.argv...)
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
			}
			runs := conn.runs(t)
			if len(runs) != 1 {
				t.Fatalf("terminal.run count=%d, want one", len(runs))
			}
			args := stringsOf(runs[0]["argv"])
			if got := wantArgs(args, "--timeout"); got != tc.wantMillis {
				t.Fatalf("child timeout=%v, want %v (argv=%q)", got, tc.wantMillis, args)
			}
			arm := wakeJSON(t, out)
			if arm["timeout_ms"] != tc.wantMillis {
				t.Fatalf("arming timeout_ms=%v, want %v", arm["timeout_ms"], tc.wantMillis)
			}
			warnings := strings.Count(stderr, "invalid value")
			if tc.wantWarning && warnings != 1 {
				t.Fatalf("warnings=%d stderr=%q, want one invalid-value warning", warnings, stderr)
			}
			if !tc.wantWarning && warnings != 0 {
				t.Fatalf("unexpected invalid-value warning: %q", stderr)
			}
		})
	}
}

func TestWakeCheckpointConfigKeys(t *testing.T) {
	for _, key := range []string{"dispatch_wake", "wake_checkpoint_minutes", "role.reviewer.wake_checkpoint_minutes"} {
		if !core.ConfigKeyOk(key) {
			t.Errorf("ConfigKeyOk(%q)=false, want true", key)
		}
	}
	for _, tc := range []struct {
		key, value string
		want       bool
	}{
		{"dispatch_wake", "on", true}, {"dispatch_wake", "off", true}, {"dispatch_wake", "yes", false},
		{"wake_checkpoint_minutes", "1", true}, {"wake_checkpoint_minutes", "30", true}, {"wake_checkpoint_minutes", "0", false}, {"wake_checkpoint_minutes", "-1", false}, {"wake_checkpoint_minutes", "1.5", false}, {"wake_checkpoint_minutes", "abc", false},
		{"role.reviewer.wake_checkpoint_minutes", "5", true}, {"role.reviewer.wake_checkpoint_minutes", "0", false},
	} {
		if got := core.ConfigValueOk(tc.key, tc.value, nil, ""); got != tc.want {
			t.Errorf("ConfigValueOk(%q, %q)=%t, want %t", tc.key, tc.value, got, tc.want)
		}
	}
}

func TestWakeCheckpointUsesHighestRole(t *testing.T) {
	for _, tc := range []struct {
		name         string
		roster       string
		reviewer     string
		implementer  string
		wantMillis   float64
		wantWarnings int
	}{
		{name: "larger role last", roster: "w1\tp0a\tclaude\treviewer\nw2\tp0a\tclaude\timplementer\n", reviewer: "5", implementer: "10", wantMillis: 600000},
		{name: "larger role first", roster: "w1\tp0a\tclaude\timplementer\nw2\tp0a\tclaude\treviewer\n", reviewer: "5", implementer: "10", wantMillis: 600000},
		{name: "two lower role invalid values warn once", roster: "w1\tp0a\tclaude\treviewer\nw2\tp0a\tclaude\treviewer\n", reviewer: "invalid", implementer: "invalid", wantMillis: 1800000, wantWarnings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			name := WakeName([]string{"w1", "w2"})
			f := newWakeFixture(t, conn, []string{"w1", "w2"}, notFoundRule(name))
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(tc.roster), 0o600); err != nil {
				t.Fatal(err)
			}
			f.env["SOHO_ROLE_REVIEWER_WAKE_CHECKPOINT_MINUTES"] = tc.reviewer
			f.env["SOHO_ROLE_IMPLEMENTER_WAKE_CHECKPOINT_MINUTES"] = tc.implementer
			code, _, out, stderr := f.cmd(t, "w1", "w2", "--wake")
			if code != 0 {
				t.Fatalf("code=%d stderr=%q, want exit 0", code, stderr)
			}
			arm := wakeJSON(t, out)
			if arm["timeout_ms"] != tc.wantMillis {
				t.Fatalf("timeout_ms=%v, want %v", arm["timeout_ms"], tc.wantMillis)
			}
			if got := strings.Count(stderr, "invalid value"); got != tc.wantWarnings {
				t.Fatalf("warnings=%d stderr=%q, want %d", got, stderr, tc.wantWarnings)
			}
		})
	}
}

func TestWakeCheckpointIncludesCarriedAgents(t *testing.T) {
	for _, tc := range []struct {
		name             string
		carriedMinutes   string
		requestedMinutes string
		wantMillis       float64
	}{
		{name: "carried reviewer is wider", carriedMinutes: "10", requestedMinutes: "5", wantMillis: 600000},
		{name: "lower carried value keeps requested value", carriedMinutes: "5", requestedMinutes: "20", wantMillis: 1200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			live := `{"terminals":[{"address":"t9","name":"wake-reviewer","state":"live","parent":"t1"}]}`
			unionName := WakeName([]string{"implementer", "reviewer"})
			rules := []fakecli.Rule{
				{Argv: []string{"ls", "--json"}, Stdout: live},
				notFoundRule("wake-reviewer"),
				notFoundRule(unionName),
			}
			rules = append(rules, hcCloseRules("t9")...)
			f := newWakeFixture(t, conn, []string{"implementer", "reviewer"}, rules...)
			roster := "implementer\tp0a\tclaude\timplementer\nreviewer\tp0a\tclaude\treviewer\n"
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			writeWakeRecord(t, f, "t9", "reviewer\n")
			f.env["SOHO_ROLE_REVIEWER_WAKE_CHECKPOINT_MINUTES"] = tc.carriedMinutes
			f.env["SOHO_ROLE_IMPLEMENTER_WAKE_CHECKPOINT_MINUTES"] = tc.requestedMinutes
			code, msg, out, stderr := f.cmd(t, "implementer", "--wake")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
			}
			arm := wakeJSON(t, out)
			if arm["timeout_ms"] != tc.wantMillis {
				t.Fatalf("timeout_ms=%v, want %v; arm=%v", arm["timeout_ms"], tc.wantMillis, arm)
			}
			carried := stringsOf(arm["carried"])
			if len(carried) != 1 || carried[0] != "reviewer" {
				t.Fatalf("carried=%v, want reviewer", carried)
			}
			runs := conn.runs(t)
			if len(runs) != 1 {
				t.Fatalf("runs=%v, want one observer", runs)
			}
			argv := stringsOf(runs[0]["argv"])
			if got := wantArgs(argv, "--timeout"); got != tc.wantMillis {
				t.Fatalf("observer timeout=%v, want %v", got, tc.wantMillis)
			}
		})
	}
}

// A --add arm watches only the agents no live wake of the caller covers,
// so its default checkpoint comes from those agents alone.
func TestWakeCheckpointAddUsesUncoveredAgents(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	live := `{"terminals":[{"address":"t8","name":"wake-reviewer","state":"live","parent":"t1"}]}`
	rules := []fakecli.Rule{
		{Argv: []string{"ls", "--json"}, Stdout: live},
		notFoundRule("wake-reviewer"),
		notFoundRule(WakeName([]string{"implementer"})),
		notFoundRule(WakeName([]string{"implementer", "reviewer"})),
	}
	f := newWakeFixture(t, conn, []string{"implementer", "reviewer"}, rules...)
	roster := "implementer\tp0a\tclaude\timplementer\nreviewer\tp0a\tclaude\treviewer\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	writeWakeRecord(t, f, "t8", "reviewer\n")
	f.env["SOHO_ROLE_REVIEWER_WAKE_CHECKPOINT_MINUTES"] = "60"
	f.env["SOHO_ROLE_IMPLEMENTER_WAKE_CHECKPOINT_MINUTES"] = "5"
	code, msg, out, stderr := f.cmd(t, "implementer", "reviewer", "--wake", "--add")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if arm["timeout_ms"] != float64(300000) {
		t.Fatalf("timeout_ms=%v, want 300000 from the uncovered implementer; arm=%v", arm["timeout_ms"], arm)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one observer", runs)
	}
	argv := stringsOf(runs[0]["argv"])
	if got := wantArgs(argv, "--timeout"); got != float64(300000) {
		t.Fatalf("observer timeout=%v, want 300000", got)
	}
}

func TestWakeCheckpointKeepsPlainWaitRoleTimeout(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"w1"},
		fakecli.Rule{Argv: []string{"get", "w1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","name":"w1","state":"live","turn":7,"reported":true,"status":{"state":"idle"}}`},
		notFoundRule("wake-w1"),
	)
	f.ctx.Entries["dispatch_timeout"] = core.ConfigEntry{Value: "1"}
	code, _, out, stderr := f.cmd(t, "w1")
	if code != 9 {
		t.Fatalf("plain wait code=%d out=%q stderr=%q, want the one-millisecond role timeout (9)", code, out, stderr)
	}
	if conn.connectCount() != 0 || len(conn.runs(t)) != 0 {
		t.Fatalf("plain wait armed a wake: connects=%d runs=%v", conn.connectCount(), conn.runs(t))
	}
}
