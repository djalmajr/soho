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
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"w1", "w2"})
	f := newWakeFixture(t, conn, []string{"w1", "w2"}, notFoundRule(name))
	roster := "w1\tp0a\tclaude\treviewer\nw2\tp0a\tclaude\timplementer\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_ROLE_REVIEWER_WAKE_CHECKPOINT_MINUTES"] = "5"
	f.env["SOHO_ROLE_IMPLEMENTER_WAKE_CHECKPOINT_MINUTES"] = "10"
	code, _, out, stderr := f.cmd(t, "w1", "w2", "--wake")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q, want exit 0", code, stderr)
	}
	arm := wakeJSON(t, out)
	if arm["timeout_ms"] != float64(600000) {
		t.Fatalf("timeout_ms=%v, want the highest role checkpoint 600000", arm["timeout_ms"])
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
