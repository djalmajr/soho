package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	ompCoreGeneration = "abcdef0123456789abcdef0123456789"
	ompCoreSession    = "01a21f47-1491-71d6-88da-04729910c367"
	ompForeignSession = "01a21f47-1b84-74f3-b8d8-e034e5987ae9"
	ompCorePID        = int64(54449)
	ompCoreAddress    = "t7"
)

// ompCoreGetArgv is the exact native Core record a managed OMP worker
// reports, including the record's own argv array: the live source for the
// managed launch flags. A blank or missing argv is modelled by passing nil.
func ompCoreGetArgv(session, nativeState, state string, pid int64, profile string, argv []string) string {
	encoded, _ := json.Marshal(argv)
	argvField := ""
	if argv != nil {
		argvField = string(encoded)
	}
	return ompCoreGetRaw(session, nativeState, state, pid, profile, "", argvField)
}

// ompCoreGetRaw builds a record with a literal argv field (for malformed
// vectors) and an optional explicit parent.
func ompCoreGetRaw(session, nativeState, state string, pid int64, profile, parent, argvField string) string {
	labels := `"soho.session":"` + session + `"`
	if profile != "" {
		labels += `,"soho.launch_profile":"` + profile + `"`
	}
	parentField, argv := "", ""
	if parent != "" {
		parentField = `,"parent":"` + parent + `"`
	}
	if argvField != "" {
		argv = `,"argv":` + argvField
	}
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":%q,"reported":true,"labels":{%s},"status":{"state":%q,"app":"omp"},"pid":%d%s%s}`,
		nativeState, labels, state, pid, parentField, argv)
}

type ompCoreFixture struct {
	*dispatchHcFixture
	eventFile  string
	observer   string
	policyPath string
	row        string
	// extraRules answers scripted screens ahead of the settled-editor
	// default; setGetRecord keeps them so a scripted first-use frame
	// survives the identity rewrite the fixture constructor performs.
	extraRules []fakecli.Rule
}

// newOMPCoreFixture builds a managed native Core OMP worker with the exact
// private binding, session_start record and verified managed argv. The send
// reply deliberately has started=false: only the private observer can prove
// receipt on this path.
// ompScreenRead is the visible read of t7 that dispatch's editor-proof
// takes: the given screen answers the read.
func ompScreenRead(t *testing.T, screen string, call int) fakecli.Rule {
	t.Helper()
	rule := ompScreenReadAt(ompCoreAddress, screen)
	rule.Call = call
	return rule
}

// ompScreenReadAt is the visible-read rule for an arbitrary managed address.
func ompScreenReadAt(address, screen string) fakecli.Rule {
	body, err := json.Marshal(map[string]any{"text": screen, "complete": true, "how": "screen"})
	if err != nil {
		panic(err)
	}
	return fakecli.Rule{Argv: []string{"read", address, "--lines", "0", "--json"}, Stdout: string(body)}
}

// ompEditorScreenText is the live managed composer footer: the settled editor
// takes input, so dispatch is admitted on it.
const ompEditorScreenText = "π > ◔ Fixture Model > 🗑 work ▶── 22% ── 33K─\n╰─ ⇧⇥ to change thinking effort\n"

// ompWizardScreenText is a settled first-use setup wizard frame: step line,
// question, provider picker and the wizard footer as last visible content.
const ompWizardScreenText = `
   ████████████
      ██  ██
      ▒▒  ██
      omp
Setup step 1 of 6
Sign in to your providers
╭─ Select provider to login ────────────────────╮
│ ❯ Anthropic (Claude Pro/Max)                │ │
╰───────────────────────────────────────────────╯
↑/↓ select · ⏎ confirm · ⎋ skip · ⌃C exit setup
`

// ompEditorRead is the default visible-read answer of a managed worker whose
// editor is settled; a caller rule placed before it can answer a wizard.
func ompEditorRead() fakecli.Rule {
	body, _ := json.Marshal(map[string]any{"text": ompEditorScreenText, "complete": true, "how": "screen"})
	return fakecli.Rule{Argv: []string{"read", ompCoreAddress, "--lines", "0", "--json"}, Stdout: string(body)}
}

func newOMPCoreFixture(t *testing.T, rules ...fakecli.Rule) *ompCoreFixture {
	t.Helper()
	all := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"send", "--if", "idle", "--json", "--", ompCoreAddress}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
	}...)
	all = append(all, rules...)
	// The dispatch editor-proof reads the visible screen after admission;
	// unless a caller rule answers it first, the editor is settled.
	all = append(all, ompEditorRead())
	f := newDispatchHcFixture(t, all)
	// SOH-920: these fixtures test the OMP send and compact paths; the
	// dispatch's own wake arm is tested in dispatch_wake_test.go.
	f.env["SOHO_DISPATCH_WAKE"] = "off"
	policy, err := spawn.OMPManagedPolicy(f.env, f.root, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.sd, "omp-events")
	genDir := filepath.Join(dir, ompCoreGeneration)
	if err := os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eventFile := filepath.Join(genDir, "events.jsonl")
	observer := filepath.Join(genDir, "observer-v1.ts")
	if err := os.WriteFile(observer, []byte("private observer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(ompevents.LaunchState{Generation: ompCoreGeneration, EventFile: eventFile, Terminal: ompCoreAddress})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.json"), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	// The native roster has a blank argv column; the live Core record is the
	// only source of the managed launch flags.
	row := strings.Join([]string{
		"worker", ompCoreAddress, "omp", "implementer", "", "0", "", "now", "fixture/model", "ask",
		"implementer", "", "", "", "high", "inherit", "", "--approval-mode always-ask",
	}, "\t")
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\tmcp\te2e\tmpapproval\n" + row + "\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	oc := &ompCoreFixture{dispatchHcFixture: f, eventFile: eventFile, observer: observer, policyPath: policy, row: row}
	oc.writeEvents(t, "", "")
	oc.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, oc.healthyArgv()))
	return oc
}

// healthyArgv is the exact managed argv shape from the native record.
func (f *ompCoreFixture) healthyArgv() []string {
	return []string{"/bin/omp", "--approval-mode", "always-ask", "--model", "fixture/model", "--thinking", "high", "--config", f.policyPath, "-e", f.observer}
}

func (f *ompCoreFixture) argvWithShutdown() []string {
	return append(f.healthyArgv(), "-e", filepath.Join(filepath.Dir(f.eventFile), ompevents.ShutdownAsset))
}

// argvWithDecision is the fully activated 15-token managed shape.
func (f *ompCoreFixture) argvWithDecision() []string {
	return append(f.argvWithShutdown(), "-e", filepath.Join(filepath.Dir(f.eventFile), ompevents.DecisionAsset))
}

// setGetRecord replaces the scripted Core observation before dispatch, so an
// identity that is foreign to this managed launch can be exercised at the
// public entry point.
func (f *ompCoreFixture) setGetRecord(t *testing.T, get string) {
	f.setGetRecords(t, get, "")
}

// setGetRecords scripts a distinct second read of the same address, so a
// change between admission and the pre-send arm is deterministic.
func (f *ompCoreFixture) setGetRecords(t *testing.T, first, second string) {
	f.scriptGetRecords(t, first, second, 2, 0, "")
}

// setGetRecordsWaitedSecond answers the numbered read of the address only
// after the wait file exists, so a bounded observation call can run out of
// time in flight: the caller's own record is already logged, and a fixture
// goroutine crosses the deadline while that call blocks.
func (f *ompCoreFixture) setGetRecordsWaitedSecond(t *testing.T, first, second string, call int, waitFile string) {
	f.scriptGetRecords(t, first, second, call, 0, waitFile)
}

func (f *ompCoreFixture) scriptGetRecords(t *testing.T, first, second string, call, delayMS int, waitFile string) {
	t.Helper()
	gets := []fakecli.Rule{{Argv: []string{"get", ompCoreAddress, "--json"}, ArgvPrefix: true, Stdout: first}}
	if second != "" {
		gets = append([]fakecli.Rule{{Argv: []string{"get", ompCoreAddress, "--json"}, ArgvPrefix: true, Call: call, Delay: delayMS, WaitFile: waitFile, Stdout: second}}, gets...)
	}
	all := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}...)
	all = append(all, gets...)
	all = append(all, fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", ompCoreAddress}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`})
	all = append(all, f.extraRules...)
	all = append(all, ompEditorRead())
	// The executable is already installed; rewrite only its script config so
	// the same fake answers with the foreign Core record.
	body, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(f.bin, "hc.calls.jsonl"), Rules: all})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.bin, "hc.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

// scriptScreenRead answers the dispatch editor-proof reads with the given
// rule ahead of the settled-editor default, through any later identity
// rewrite, so a scripted first-use frame decides phase one of a transition.
func (f *ompCoreFixture) scriptScreenRead(t *testing.T, rule fakecli.Rule) {
	t.Helper()
	f.extraRules = append(f.extraRules, rule)
	f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv()))
}

// clearScriptedScreenReads drops the scripted first-use frames — the
// operator finished or skipped the remaining setup steps — and restores the
// settled-editor default for every later visible read.
func (f *ompCoreFixture) clearScriptedScreenReads(t *testing.T) {
	t.Helper()
	f.extraRules = nil
	f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv()))
}

// bindRecoveryPending marks the fixture binding the way a blocked managed
// spawn does, so a test can exercise the first-use recovery contract.
func (f *ompCoreFixture) bindRecoveryPending(t *testing.T) {
	t.Helper()
	if !ompevents.MarkStartupRecovery(context.Background(), f.sd, "worker") {
		t.Fatal("could not mark the fixture binding as pending first-use recovery")
	}
}

// recoveryPending reports the persisted first-use recovery mark.
func (f *ompCoreFixture) recoveryPending(t *testing.T) bool {
	t.Helper()
	state, ok := ompevents.ReadLaunchState(context.Background(), f.sd, "worker")
	if !ok {
		t.Fatal("the fixture binding is unreadable")
	}
	return state.RecoveryPending
}

// setCompactWait makes the single guarded send wait until the test has
// appended the native receipt, so the first bounded proof read sees it.
func (f *ompCoreFixture) setCompactWait(t *testing.T, waitFile string) {
	t.Helper()
	path := filepath.Join(f.bin, "hc.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	for i := range cfg.Rules {
		if len(cfg.Rules[i].Argv) > 1 && cfg.Rules[i].Argv[0] == "send" && cfg.Rules[i].Argv[1] == "--if" {
			cfg.Rules[i].WaitFile = waitFile
		}
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *ompCoreFixture) writeEvents(t *testing.T, session, firstTS string) {
	t.Helper()
	if session == "" {
		session = ompCoreSession
	}
	if firstTS == "" {
		firstTS = "100"
	}
	line := fmt.Sprintf(`{"v":1,"type":"session_start","pid":%d,"session":%q,"terminal":%q,"generation":%q,"ts":%s}`+"\n",
		ompCorePID, session, ompCoreAddress, ompCoreGeneration, firstTS)
	if err := os.WriteFile(f.eventFile, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ompCoreEvent(typ string, ts int64, session, source, digest string) string {
	r := ompevents.Record{V: 1, Type: typ, PID: ompCorePID, Session: session, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: ts, Source: source, SHA256: digest}
	body, _ := json.Marshal(r)
	return string(body) + "\n"
}

func ompCoreSwitchEvent(ts int64, session, prev string) string {
	r := ompevents.Record{V: 1, Type: "session_switch", PID: ompCorePID, Session: session, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: ts, Prev: prev}
	body, _ := json.Marshal(r)
	return string(body) + "\n"
}

func ompTextDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// watchOMPCoreReceipt appends event records once the single guarded send has
// been observed. mode separates the discriminating cases at the same seam.
func (f *ompCoreFixture) watchOMPCoreReceipt(t *testing.T, mode string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		callsPath := filepath.Join(f.bin, "hc.calls.jsonl")
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(callsPath)
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) < 7 || call.Argv[0] != "send" || call.Argv[1] != "--if" {
						continue
					}
					text := call.Argv[len(call.Argv)-1]
					digest := ompTextDigest(text)
					source, badDigest := "interactive", ""
					switch mode {
					case "wrong-source":
						source = "tool"
					case "wrong-digest":
						badDigest = ompTextDigest("some other brief")
					}
					now := time.Now().UnixMilli()
					use := digest
					if badDigest != "" {
						use = badDigest
					}
					var body string
					body += ompCoreEvent("input", now, ompCoreSession, source, use)
					if mode == "duplicate" {
						body += ompCoreEvent("input", now+1, ompCoreSession, source, use)
					}
					if mode != "no-turn" {
						body += ompCoreEvent("turn_start", now+5, ompCoreSession, "", "")
						body += ompCoreEvent("turn_end", now+10, ompCoreSession, "", "")
					}
					if mode == "switch" {
						// A second valid session under the same PID/address,
						// as OMP /new would create, must not replace the one
						// admitted before the send.
						body += ompCoreSwitchEvent(now+20, ompForeignSession, ompCoreSession)
					}
					file, err := os.OpenFile(f.eventFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
					if err == nil {
						_, _ = file.WriteString(body)
						_ = file.Close()
					}
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
}

func (f *ompCoreFixture) changeRowAfterSend(t *testing.T, effort string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		callsPath := filepath.Join(f.bin, "hc.calls.jsonl")
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(callsPath)
			if err == nil {
				for _, call := range calls {
					if len(call.Argv) >= 2 && call.Argv[0] == "send" {
						cols := strings.Split(f.row, "\t")
						cols[14] = effort
						_ = os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\tmcp\te2e\tmpapproval\n"+strings.Join(cols, "\t")+"\n"), 0o600)
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
}

func ompCoreAsserts(t *testing.T, f *ompCoreFixture, code int, out, stderr, wantStatus string) {
	t.Helper()
	if status := dispatchHcOutputStatus(t, out); status != wantStatus {
		t.Fatalf("code=%d status=%q want %q out=%s stderr=%s", code, status, wantStatus, out, stderr)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestDispatchHcManagedOMPCoreReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name, mode, wantStatus string
		wantCode               int
		shutdown               bool
	}{
		{name: "interactive input with completed turn", mode: "ok", wantStatus: "submitted", wantCode: 0},
		{name: "interactive input with shutdown extension", mode: "ok", wantStatus: "submitted", wantCode: 0, shutdown: true},
		{name: "missing completed turn", mode: "no-turn", wantStatus: "not-received", wantCode: 15},
		{name: "wrong digest", mode: "wrong-digest", wantStatus: "not-received", wantCode: 15},
		{name: "wrong source", mode: "wrong-source", wantStatus: "not-received", wantCode: 15},
		{name: "duplicate input", mode: "duplicate", wantStatus: "not-received", wantCode: 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			if tc.shutdown {
				f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithShutdown()))
			}
			f.watchOMPCoreReceipt(t, tc.mode)
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != tc.wantCode {
				t.Fatalf("code=%d want %d out=%s stderr=%s", code, tc.wantCode, out, stderr)
			}
			ompCoreAsserts(t, f, code, out, stderr, tc.wantStatus)
			sends := hcSends(f.hcCalls(t))
			if len(sends) != 1 {
				t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
			}
			if !slices.Equal(sends[0].Argv[:5], []string{"send", "--if", "idle", "--json", "--"}) || sends[0].Argv[5] != ompCoreAddress {
				t.Fatalf("send argv = %#v, want the exact roster address %s", sends[0].Argv, ompCoreAddress)
			}
			if !strings.Contains(out, `"wait_status":"`+tc.wantStatus+`"`) {
				t.Fatalf("out=%s, want wait_status %s", out, tc.wantStatus)
			}
		})
	}
}

func TestDispatchHcManagedOMPCoreNoRepeatAfterSend(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name, mode string
		changeRow  bool
	}{
		{name: "row change after send", mode: "ok", changeRow: true},
		{name: "session switch after send", mode: "switch"},
		{name: "timeout after send", mode: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			if tc.mode != "none" {
				f.watchOMPCoreReceipt(t, tc.mode)
			}
			if tc.changeRow {
				f.changeRowAfterSend(t, "low")
			}
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != 15 {
				t.Fatalf("code=%d want 15 out=%s stderr=%s", code, out, stderr)
			}
			ompCoreAsserts(t, f, code, out, stderr, "not-received")
			if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
				t.Fatalf("sends=%d want exactly one (no resend): %#v", len(sends), sends)
			}
		})
	}
}

// TestDispatchHcManagedOMPCoreRefusesBeforeWrites is the managed native OMP
// refusal proof on every platform: each case refuses with its fixed
// diagnostic (internal/cli/dispatch.go), nothing is sent and nothing is
// written. On Windows the no-follow open is missing
// (internal/platform/regular_open_other.go), so the admission itself fails
// and every live-record case refuses at dispatch.go:443; the cases below
// name that refusal through wantUnsupported.
func TestDispatchHcManagedOMPCoreRefusesBeforeWrites(t *testing.T) {
	healthyGet := func(f *ompCoreFixture) string {
		return ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv())
	}
	withFlagValue := func(argv []string, flag, value string) []string {
		out := slices.Clone(argv)
		for i, arg := range out {
			if arg == flag && i+1 < len(out) {
				out[i+1] = value
				return out
			}
		}
		return append(out, flag, value)
	}
	// The fixed refusal diagnostics of internal/cli/dispatch.go: the amend
	// without a prior dispatch (348), the flag gate (433-435), the legacy
	// reason (440-442), the unproven admission (443) and the pre-send
	// identity rechecks (765, 1092).
	const (
		refuseFlags    = "dispatch: managed native OMP dispatch accepts only an ordinary idle same-role brief; --amend, --resend, --queue and --role overrides are not supported yet; nothing was sent"
		refuseNoPrior  = "dispatch: --amend needs an earlier dispatch to 'worker' (nothing to amend)"
		refuseLegacy   = "dispatch: managed OMP workers require the legacy Herdr transport. Use transport=herdr"
		refuseUnproven = "dispatch: managed native OMP launch identity or policy could not be proven from the live terminal record; nothing was sent"
		refuseDrift    = "dispatch: managed native OMP identity changed before the send; nothing was sent"
	)
	// wantErr is the exact refusal line on the supported path.
	// wantUnsupported replaces it where the no-follow open is missing
	// (Windows): the launch-state read fails inside admission, so the cases
	// that change the live record after admission refuse at the admission
	// gate itself instead of reaching the pre-send recheck.
	for _, tc := range []struct {
		name            string
		setup           func(*testing.T, *ompCoreFixture)
		args            []string
		wantErr         string
		wantUnsupported string
	}{
		{name: "foreign identity before admission", wantErr: refuseLegacy, setup: func(t *testing.T, f *ompCoreFixture) {
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, "", f.healthyArgv()))
		}},
		{name: "obsolete binding terminal", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			statePath := filepath.Join(f.sd, "omp-events", "worker.json")
			body, _ := os.ReadFile(statePath)
			var state ompevents.LaunchState
			_ = json.Unmarshal(body, &state)
			state.Terminal = "t8"
			updated, _ := json.Marshal(state)
			_ = os.WriteFile(statePath, append(updated, '\n'), 0o600)
		}},
		{name: "missing argv", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, nil))
		}},
		{name: "malformed argv", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			f.setGetRecord(t, ompCoreGetRaw("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, "", `["omp",7,"--config"]`))
		}},
		{name: "missing observer flag value", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := f.healthyArgv()
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv[:len(argv)-1]))
		}},
		{name: "foreign config from live record", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := withFlagValue(f.healthyArgv(), "--config", f.policyPath+"-other")
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "foreign observer from live record", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := withFlagValue(f.healthyArgv(), "-e", f.observer+"-other")
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "foreign shutdown extension", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := f.argvWithShutdown()
			argv[len(argv)-1] = filepath.Join(filepath.Dir(filepath.Dir(f.eventFile)), ompevents.ShutdownAsset)
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "reordered shutdown extension", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := f.argvWithShutdown()
			argv[10], argv[12] = argv[12], argv[10]
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "duplicate shutdown extension", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := f.argvWithShutdown()
			argv = append(argv, argv[len(argv)-2:]...)
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "conflicting approval flag", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := append(f.healthyArgv(), "--yolo")
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "automatic approval override", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := append(f.healthyArgv(), "--auto-approve")
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "changed opening argv between admission and send", wantErr: refuseDrift, wantUnsupported: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := withFlagValue(f.healthyArgv(), "--config", f.policyPath+"-other")
			f.setGetRecords(t, healthyGet(f), ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "changed parent between admission and send", wantErr: refuseDrift, wantUnsupported: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			encoded, _ := json.Marshal(f.healthyArgv())
			f.setGetRecords(t, healthyGet(f), ompCoreGetRaw("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, "t9", string(encoded)))
		}},
		{name: "changed pid between admission and send", wantErr: refuseDrift, wantUnsupported: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			f.setGetRecords(t, healthyGet(f), ompCoreGetArgv("sX", "live", "idle", ompCorePID+1, kinds.OMPNativeManagedProfile, f.healthyArgv()))
		}},
		{name: "same-role policy drift", wantErr: refuseUnproven, setup: func(t *testing.T, f *ompCoreFixture) {
			argv := withFlagValue(f.healthyArgv(), "--config", f.policyPath+"-other")
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
		}},
		{name: "amendment refused", args: []string{"--amend"}, wantErr: refuseNoPrior},
		{name: "resend refused", args: []string{"--resend"}, wantErr: refuseFlags},
		{name: "queue refused", args: []string{"--queue"}, wantErr: refuseFlags},
		{name: "cross-role refused", args: []string{"--role", "reviewer"}, wantErr: refuseFlags},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			priorSidecar := filepath.Join(f.sd, "briefs", "worker-"+core.NowStamp(platform.Now())+".dispatch.json")
			priorMarker := filepath.Join(f.sd, "wait", "worker.not-received")
			if err := os.WriteFile(priorSidecar, []byte("prior-sidecar"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(priorMarker, []byte("42 prior-marker\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"worker", f.brief, "--no-wait"}, tc.args...)
			code, out, stderr := f.run(t, args...)
			if code != 2 || out != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 2 and empty stdout", code, out, stderr)
			}
			want := tc.wantErr
			if !noFollowOpenSupported(t) && tc.wantUnsupported != "" {
				want = tc.wantUnsupported
			}
			if line := "soho: " + want + "\n"; stderr != line {
				t.Fatalf("stderr=%q, want the exact refusal line %q", stderr, line)
			}
			f.assertHcNeverTouchedHerdr(t)
			if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
				t.Fatalf("sends=%d want zero: %#v", len(sends), sends)
			}
			entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(priorSidecar) {
				t.Fatalf("briefs dir=%v err=%v, want only the prior sidecar", entries, err)
			}
			if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
				t.Fatalf("task pointer exists or cannot be checked: %v", err)
			}
			if body, err := os.ReadFile(priorSidecar); err != nil || string(body) != "prior-sidecar" {
				t.Fatalf("prior sidecar changed: %q err=%v", body, err)
			}
			if body, err := os.ReadFile(priorMarker); err != nil || string(body) != "42 prior-marker\n" {
				t.Fatalf("prior wait marker changed: %q err=%v", body, err)
			}
		})
	}
}

func TestOMPCoreDigestUsesExactText(t *testing.T) {
	// The digest pinned before send is of the exact text handed to Send, not
	// of the composed brief path; a path digest must not be accepted.
	text := "Read the file /state/briefs/worker-stamp.md in full and execute it."
	if ompTextDigest(text) == ompTextDigest("/state/briefs/worker-stamp.md") {
		t.Fatal("digest collision between command text and brief path")
	}
	records := []ompevents.Record{
		{V: 1, Type: "session_start", PID: ompCorePID, Session: ompCoreSession, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: 100},
		{V: 1, Type: "input", PID: ompCorePID, Session: ompCoreSession, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: 110, Source: "interactive", SHA256: ompTextDigest(text)},
		{V: 1, Type: "turn_start", PID: ompCorePID, Session: ompCoreSession, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: 120},
		{V: 1, Type: "turn_end", PID: ompCorePID, Session: ompCoreSession, Terminal: ompCoreAddress, Generation: ompCoreGeneration, TS: 130},
	}
	exp := ompevents.Expectation{Name: "worker", Pane: ompCoreAddress, Terminal: ompCoreAddress, Session: ompCoreSession, Generation: ompCoreGeneration}
	if res := ompevents.EvaluateInputCore(records, exp, ompTextDigest(text), 0); res.Decision != ompevents.Accept {
		t.Fatalf("exact text digest was not accepted: %+v", res)
	}
	if res := ompevents.EvaluateInputCore(records, exp, ompTextDigest(text+" "), 0); res.Decision == ompevents.Accept {
		t.Fatalf("changed text was accepted: %+v", res)
	}
}

// ompCoreGetError is the live Core record after an assistant stop: same
// identity and argv, with a typed error state and a secret-bearing message.
func ompCoreGetError(msg string, argv []string) string {
	encoded, _ := json.Marshal(argv)
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"error","app":"omp","msg":%q},"pid":54449,"argv":%s}`, msg, string(encoded))
}

// setGetSequence scripts one exact Core Get per call, so admission, pre-send
// arm and post-proof recheck can differ deterministically.
func (f *ompCoreFixture) setGetSequence(t *testing.T, gets ...string) {
	t.Helper()
	rules := make([]fakecli.Rule, 0, len(gets))
	for i, get := range gets {
		rule := fakecli.Rule{Argv: []string{"get", ompCoreAddress, "--json"}, ArgvPrefix: true, Stdout: get}
		if i < len(gets)-1 {
			rule.Call = i + 1
		}
		rules = append(rules, rule)
	}
	all := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcDispatchCaller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: hcDispatchSessionLS},
	}...)
	all = append(all, rules...)
	all = append(all, fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", ompCoreAddress}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`})
	all = append(all, f.extraRules...)
	all = append(all, ompEditorRead())
	body, err := json.Marshal(struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}{Log: filepath.Join(f.bin, "hc.calls.jsonl"), Rules: all})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.bin, "hc.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ompCoreProviderFixture(t *testing.T, third func(*ompCoreFixture) string) *ompCoreFixture {
	t.Helper()
	f := newOMPCoreFixture(t)
	healthy := ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv())
	// admission, pre-send arm and the immediate pre-send recheck are all
	// healthy; only the post-proof join sees the terminal's typed state.
	f.setGetSequence(t, healthy, healthy, healthy, third(f))
	return f
}

func TestDispatchHcManagedOMPProviderStopAfterReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	const secret = "Bearer sk-isolated-fixture-secret"
	f := ompCoreProviderFixture(t, func(f *ompCoreFixture) string { return ompCoreGetError("401 Invalid API key "+secret, f.healthyArgv()) })
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 14 {
		t.Fatalf("code=%d want 14 (provider-error), out=%s stderr=%s", code, out, stderr)
	}
	if status := dispatchHcOutputStatus(t, out); status != "provider-error" {
		t.Fatalf("status=%q want provider-error: %s", status, out)
	}
	if !strings.Contains(out, `"cause":"401 Invalid API key`) || !strings.Contains(out, "redacted") {
		t.Fatalf("cause was not sanitized/redacted: %s", out)
	}
	if strings.Contains(out, secret) || strings.Contains(stderr, secret) {
		t.Fatalf("secret leaked: out=%s stderr=%s", out, stderr)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one (no resend): %#v", len(sends), sends)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestDispatchHcManagedOMPProviderErrorNeedsReceipt(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name, mode string
	}{
		{name: "unproven digest", mode: "wrong-digest"},
		{name: "missing completed turn", mode: "no-turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ompCoreProviderFixture(t, func(f *ompCoreFixture) string {
				return ompCoreGetError("401 Invalid API key (isolated fixture)", f.healthyArgv())
			})
			f.watchOMPCoreReceipt(t, tc.mode)
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != 15 || dispatchHcOutputStatus(t, out) != "not-received" {
				t.Fatalf("code=%d status=%q out=%s stderr=%s, want 15/not-received", code, dispatchHcOutputStatus(t, out), out, stderr)
			}
			if strings.Contains(out, "provider-error") || strings.Contains(stderr, "provider error:") {
				t.Fatalf("provider stop reported without proof: out=%s stderr=%s", out, stderr)
			}
			if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
				t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
			}
		})
	}
}

func TestDispatchHcManagedOMPReportPrecedesProviderStop(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := ompCoreProviderFixture(t, func(f *ompCoreFixture) string {
		return ompCoreGetError("401 Invalid API key (isolated fixture)", f.healthyArgv())
	})
	f.watchOMPCoreReceipt(t, "ok")
	// The report path is selected after the composed pair, so learn it from
	// the pointer dispatch writes before the send and make it nonempty then.
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			ptr, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker"))
			if err == nil {
				path := strings.TrimSpace(string(ptr))
				if path != "" && os.WriteFile(path, []byte("existing report\n"), 0o600) == nil {
					return
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()
	t.Cleanup(func() { <-done })
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
		t.Fatalf("code=%d status=%q out=%s stderr=%s, want submitted", code, dispatchHcOutputStatus(t, out), out, stderr)
	}
	if strings.Contains(out, "provider-error") || strings.Contains(stderr, "provider error:") {
		t.Fatalf("existing report did not take precedence: out=%s stderr=%s", out, stderr)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
	}
}

func TestDispatchHcManagedOMPRecoveredRateLimitStillSubmits(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := ompCoreProviderFixture(t, func(f *ompCoreFixture) string {
		return ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.healthyArgv())
	})
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
		t.Fatalf("code=%d status=%q out=%s stderr=%s, want submitted", code, dispatchHcOutputStatus(t, out), out, stderr)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
	}
}

func TestDispatchHcManagedOMPDecisionTail(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	for _, tc := range []struct {
		name, wantStatus string
		wantCode         int
		change           func([]string) []string
	}{
		{name: "ordered three extensions", wantStatus: "submitted", wantCode: 0},
		{name: "foreign decision generation", wantStatus: "refused", wantCode: 2, change: func(argv []string) []string {
			argv[len(argv)-1] = filepath.Join(filepath.Dir(filepath.Dir(argv[len(argv)-1])), ompevents.DecisionAsset)
			return argv
		}},
		{name: "reordered decision pair", wantStatus: "refused", wantCode: 2, change: func(argv []string) []string {
			argv[12], argv[14] = argv[14], argv[12]
			return argv
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			argv := f.argvWithDecision()
			if tc.change != nil {
				argv = tc.change(argv)
			}
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, argv))
			f.watchOMPCoreReceipt(t, "ok")
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if code != tc.wantCode {
				t.Fatalf("code=%d want %d out=%s stderr=%s", code, tc.wantCode, out, stderr)
			}
			if tc.wantCode == 0 {
				ompCoreAsserts(t, f, code, out, stderr, tc.wantStatus)
			} else if !strings.Contains(stderr, "managed native OMP launch identity or policy could not be proven") {
				t.Fatalf("refused without identity diagnostic: %q", stderr)
			}
		})
	}
}

// TestDispatchHcManagedOMPWizardBlocksUntilEditor is the GitHub #62 consumer
// recovery: the same simulated managed worker, bound by the blocked spawn,
// refuses an ordinary dispatch while the first-use wizard owns the screen —
// nothing is sent and no task pointer is written — and admits the identical
// dispatch once the operator has finished setup and the editor is the
// visible frame.
func TestDispatchHcManagedOMPWizardBlocksUntilEditor(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	// The wizard answers every visible read in phase one: the recovery
	// model has no screen-marker shortcut, so phase two switches the
	// scripted screen by dropping this rule through setGetRecord.
	f.scriptScreenRead(t, ompScreenRead(t, ompWizardScreenText, 0))
	f.bindRecoveryPending(t)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want the wizard refusal with empty stdout", code, out, stderr)
	}
	const refuseWizard = "dispatch: OMP's first-use setup wizard owns the input; finish the wizard in the worker terminal or press Escape there to skip each remaining step, then dispatch again; nothing was sent"
	if line := "soho: " + refuseWizard + "\n"; stderr != line {
		t.Fatalf("stderr=%q, want the exact wizard refusal %q", stderr, line)
	}
	f.assertHcNeverTouchedHerdr(t)
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d want zero while the wizard owns the screen: %#v", len(sends), sends)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task pointer written while the wizard owned the screen: %v", err)
	}
	if !f.recoveryPending(t) {
		t.Fatal("a refused dispatch must leave the launch marked as pending recovery")
	}

	// The operator finished or skipped the remaining steps: the scripted
	// screen becomes the editor and the identical dispatch is admitted.
	f.clearScriptedScreenReads(t)
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr = f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d want 0 after the editor drew: out=%s stderr=%s", code, out, stderr)
	}
	ompCoreAsserts(t, f, code, out, stderr, "submitted")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one after recovery: %#v", len(sends), sends)
	}
	if f.recoveryPending(t) {
		t.Fatal("the admitted dispatch proved the editor and must clear the pending-recovery mark")
	}
}

// ompCapturedScreen reads a sanitized first-use frame captured from the
// GitHub #62 native receipts, committed under internal/startup/testdata.
func ompCapturedScreen(t *testing.T, name string) string {
	t.Helper()
	input, err := os.ReadFile(filepath.Join(packageDir, "..", "startup", "testdata", name))
	if err != nil {
		t.Fatalf("read captured frame %s: %v", name, err)
	}
	return string(input)
}

// TestDispatchHcManagedOMPSetupSavedFrameWaitsForComposer is the captured
// recovery sequence on one pending generation (GitHub #62 review F1): the
// frame the real receipt holds right after the operator's last Escape —
// artwork with a "Setup saved" toast, the editor not drawn yet — reads as
// ordinary output but proves no composer, so the ordinary dispatch refuses
// before any input or task state and keeps the mark; the very same
// dispatch is admitted once the captured editor frame — the real capture
// with its optional thinking-effort hint removed — answers the read.
func TestDispatchHcManagedOMPSetupSavedFrameWaitsForComposer(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	// The fixture chdirs, so the captured frames load before it is built.
	setupSaved := ompCapturedScreen(t, "omp-setupsaved.txt")
	editorNoHint := ompCapturedScreen(t, "omp-editor-nohint.txt")
	// Fixture precondition (review F1): recovery is proven on a frame that
	// truly lacks the optional hint, never on the hinted footer shape.
	if strings.Contains(editorNoHint, "⇧⇥ to change thinking effort") {
		t.Fatal("fixture precondition: the dispatch recovery proof must run with the thinking-effort hint absent")
	}
	f := newOMPCoreFixture(t)
	f.scriptScreenRead(t, ompScreenRead(t, setupSaved, 0))
	f.bindRecoveryPending(t)
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want the missing-composer refusal with empty stdout", code, out, stderr)
	}
	const refuseNoComposer = "dispatch: OMP is still pending its first-use setup and this frame does not yet prove the editor footer; dispatch again once the composer is visible in the worker terminal; nothing was sent"
	if line := "soho: " + refuseNoComposer + "\n"; stderr != line {
		t.Fatalf("stderr=%q, want the exact missing-composer refusal %q", stderr, line)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d want zero while the editor has not drawn: %#v", len(sends), sends)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task pointer written while the editor had not drawn: %v", err)
	}
	if !f.recoveryPending(t) {
		t.Fatal("a frame without composer evidence must leave the launch marked as pending recovery")
	}

	// The editor draws: the captured hint-free editor frame answers the
	// next read and the identical dispatch recovers the launch. The
	// scripted setup-saved rule is dropped first because a Call 0 rule
	// answers every matching read.
	f.clearScriptedScreenReads(t)
	f.scriptScreenRead(t, ompScreenRead(t, editorNoHint, 0))
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr = f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d want 0 once the composer proves itself: out=%s stderr=%s", code, out, stderr)
	}
	ompCoreAsserts(t, f, code, out, stderr, "submitted")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one after recovery: %#v", len(sends), sends)
	}
	if f.recoveryPending(t) {
		t.Fatal("the admitted dispatch proved the composer and must clear the pending-recovery mark")
	}
}

// TestDispatchHcManagedOMPEditorUnprovenRefuses is the negative: an
// unreadable screen on an otherwise fully proven managed worker is not
// proof of a ready editor. The dispatch refuses before typing or saving
// task state, and the worker and its row stay untouched.
func TestDispatchHcManagedOMPEditorUnprovenRefuses(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	f.scriptScreenRead(t, fakecli.Rule{Argv: []string{"read", ompCoreAddress, "--lines", "0", "--json"}, Call: 1, Code: 1, Stderr: "terminal is not readable"})
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || out != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want the unproven-editor refusal", code, out, stderr)
	}
	const refuseUnproven = "dispatch: cannot prove the OMP editor is ready for input (the visible screen evidence is incomplete); inspect the worker terminal and retry; nothing was sent"
	if line := "soho: " + refuseUnproven + "\n"; stderr != line {
		t.Fatalf("stderr=%q, want the exact unproven refusal %q", stderr, line)
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("sends=%d want zero on an unreadable screen: %#v", len(sends), sends)
	}
	if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
		t.Fatalf("task pointer written on an unreadable screen: %v", err)
	}
}

// watchOMPCoreModel answers every model request of the fixture generation
// with a receipt carrying the exact request identity, the way the managed
// decision extension does.
func watchOMPCoreModel(t *testing.T, sd, generation, model, thinking, effective string, levels []string) {
	t.Helper()
	genDir := filepath.Join(sd, "omp-events", generation)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			raw, err := os.ReadFile(filepath.Join(genDir, ompevents.ModelRequestFile))
			if err != nil {
				continue
			}
			var req map[string]any
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			receipt := map[string]any{"v": 1, "generation": req["generation"], "terminal": req["terminal"],
				"session": req["session"], "pid": req["pid"], "request_id": req["request_id"],
				"model": model, "thinking": thinking, "effective": effective}
			if thinking == "reported" {
				receipt["levels"] = levels
			} else {
				receipt["effective"] = nil
			}
			body, _ := json.Marshal(receipt)
			_ = os.WriteFile(filepath.Join(genDir, ompevents.ModelReceiptFile), append(body, '\n'), 0o600)
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

func ompCoreBinding(t *testing.T, sd string) ompevents.LaunchState {
	t.Helper()
	state, ok := ompevents.ReadLaunchState(context.Background(), sd, "worker")
	if !ok {
		t.Fatal("the fixture binding is unreadable")
	}
	return state
}

// TestDispatchHcManagedOMPRecoveryCapturesModelBaseline is GitHub #62
// review F2 at the dispatch entry: a decision-managed launch retained by
// the setup wizard never took the spawn-side model sample, so the
// dispatch that proves the editor over the pending mark takes the same
// baseline through the decision handler and clears the mark in one write
// — the shape a later compatible reuse of this worker compares against.
// The brief is still sent exactly once, and no warning accompanies the
// confirmed recovery.
func TestDispatchHcManagedOMPRecoveryCapturesModelBaseline(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	// The confirming capture runs a bounded model query before the send, so
	// this fast-arrival fixture gives the send-receipt watcher a window that
	// stays comfortable under race timing.
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "5"
	f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision()))
	f.bindRecoveryPending(t)
	watchOMPCoreModel(t, f.sd, ompCoreGeneration, "fixture/model", "reported", "high", []string{"low", "high"})
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d want 0: out=%s stderr=%s", code, out, stderr)
	}
	ompCoreAsserts(t, f, code, out, stderr, "submitted")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
	}
	if strings.Contains(stderr, "warning") {
		t.Fatalf("a confirmed recovery warned: %s", stderr)
	}
	state := ompCoreBinding(t, f.sd)
	if state.RecoveryPending {
		t.Fatal("the capture must clear the recovery mark")
	}
	if state.LaunchModel != "fixture/model" || state.ModelState != "reported" || state.EffectiveAtLaunch != "high" {
		t.Fatalf("the recovery did not persist the baseline a later reuse compares against: %+v", state)
	}
}

// TestDispatchHcManagedOMPRecoveryInconclusiveKeepsBriefAndMark is the
// retryable half of review F2: when no model receipt answers, the recovery
// is inconclusive, not a failure. The editor is proven, so the brief still
// goes out exactly once; the mark stays, independent compact stays
// registered, the binding gains no model fields, and one warning names the
// retry.
func TestDispatchHcManagedOMPRecoveryInconclusiveKeepsBriefAndMark(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	// The inconclusive capture waits out the bounded query timeout before the
	// send, so this fast-arrival fixture gives the send-receipt watcher a
	// window that stays comfortable under race timing.
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "5"
	f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision()))
	f.bindRecoveryPending(t)
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d want 0: an unavailable model receipt must not refuse the proven editor: out=%s stderr=%s", code, out, stderr)
	}
	ompCoreAsserts(t, f, code, out, stderr, "submitted")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
	}
	const warnLine = "dispatch: the editor is proven but the model baseline of 'worker' could not be sampled; the recovery mark stays and independent compact stays registered until a later dispatch captures it"
	if !strings.Contains(stderr, warnLine) {
		t.Fatalf("stderr=%q, want the retryable-baseline warning", stderr)
	}
	state := ompCoreBinding(t, f.sd)
	if !state.RecoveryPending {
		t.Fatal("an inconclusive capture must leave the mark set for the next dispatch to retry")
	}
	if state.LaunchModel != "" || state.ModelState != "" || state.EffectiveAtLaunch != "" {
		t.Fatalf("an inconclusive capture attached model state anyway: %+v", state)
	}
}

// TestDispatchHcManagedOMPRecoveryOlderGenerationClearsMarkWithoutBaseline
// is the older-generation control: an 11-token launch without the decision
// handler cannot answer a model query, so its recovery keeps the plain
// mark clear — no baseline is invented and no warning is printed.
func TestDispatchHcManagedOMPRecoveryOlderGenerationClearsMarkWithoutBaseline(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	f := newOMPCoreFixture(t)
	f.bindRecoveryPending(t)
	f.watchOMPCoreReceipt(t, "ok")
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d want 0: out=%s stderr=%s", code, out, stderr)
	}
	ompCoreAsserts(t, f, code, out, stderr, "submitted")
	if sends := hcSends(f.hcCalls(t)); len(sends) != 1 {
		t.Fatalf("sends=%d want exactly one: %#v", len(sends), sends)
	}
	if strings.Contains(stderr, "warning") {
		t.Fatalf("the plain mark clear warned: %s", stderr)
	}
	state := ompCoreBinding(t, f.sd)
	if state.RecoveryPending {
		t.Fatal("the older-generation recovery must still clear the mark")
	}
	if state.LaunchModel != "" || state.ModelState != "" || state.EffectiveAtLaunch != "" {
		t.Fatalf("a generation without the decision handler invented a baseline: %+v", state)
	}
}

// TestCompactHcManagedOMPDispatchProofMustMatchIdentity is the GitHub #62
// review F2 negative: the in-dispatch compact phase overrides the pending
// first-use mark only on its own admission re-joining the very identity the
// dispatch proved. A proof naming another launch (or no launch at all) gets
// the standalone refusal unchanged — exit 4 before any input, with the mark
// and the task state intact.
func TestCompactHcManagedOMPDispatchProofMustMatchIdentity(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	foreign := managedOMPCoreID{address: "t9"}
	for _, tc := range []struct {
		name  string
		proof *managedOMPCoreID
	}{
		{name: "proof names another launch", proof: &foreign},
		{name: "no proof was carried", proof: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			unpinCompactNow(t)
			f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision()))
			f.bindRecoveryPending(t)
			waitFile := filepath.Join(f.bin, "compact-ready")
			f.setCompactWait(t, waitFile)
			f.watchCompactCoreEvents(t, "ok", false, waitFile)
			result := func() (result compactStepResult) {
				defer func() {
					if value := recover(); value != nil {
						exitErr, ok := value.(*platform.ExitError)
						if !ok {
							panic(value)
						}
						result.Code = exitErr.Code
					}
				}()
				return compactRunWithScreens("worker", "t7", "omp", "implementer", "", "", 3000, f.ctx, f.env, f.root, true, tc.proof)
			}()
			if result.Code != 4 {
				t.Fatalf("code=%d want 4 (the pending mark still refuses this phase)", result.Code)
			}
			if sends := compactCoreSends(t, f); len(sends) != 0 {
				t.Fatalf("sends=%d want zero (no /compact input): %#v", len(sends), sends)
			}
			if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
				t.Fatalf("refused compact mutated task state: %v", err)
			}
			if !f.recoveryPending(t) {
				t.Fatal("a refused compact must leave the recovery mark for dispatch")
			}
		})
	}
}

// TestDispatchHcManagedOMPCompactThenBriefPendingRecovery is GitHub #62
// review F2 at the dispatch entry: the dispatch that proved the editor over
// a pending first-use mark keeps its compacting variant even when the model
// sample stays inconclusive — one /compact and then the brief, in order, on
// the caller's own editor proof. The pending mark describes the missing
// baseline the next dispatch retries, not the editor the caller proved. The
// captured and older-generation controls clear the mark inside the same
// recovery, so their identical compact phase needs no exception at all.
func TestDispatchHcManagedOMPCompactThenBriefPendingRecovery(t *testing.T) {
	skipUnlessManagedOMPEvidence(t)
	const warnLine = "dispatch: the editor is proven but the model baseline of 'worker' could not be sampled; the recovery mark stays and independent compact stays registered until a later dispatch captures it"
	for _, tc := range []struct {
		name     string
		decision bool
		answer   bool
		wantMark bool
		flip     bool // the session changes after compact admission, before its input
		slow     bool // the near-send rejoin read outlives the compact budget
	}{
		{name: "inconclusive sample still compacts then sends", decision: true, wantMark: true},
		{name: "captured baseline compacts then sends", decision: true, answer: true},
		{name: "older generation compacts then sends"},
		{name: "session flip after compact admission refuses the input", decision: true, wantMark: true, flip: true},
		{name: "slow near-send rejoin hits the compact timeout, not a drift refusal", decision: true, wantMark: true, slow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOMPCoreFixture(t)
			unpinCompactNow(t)
			f.env["SOHO_PROMPT_CHECK_SECONDS"] = "5"
			if tc.slow {
				f.env["SOHO_COMPACT_TIMEOUT"] = "1s"
				// GitHub #62 round-3 review F1: on the pending-mark bypass
				// the Core reads are the dispatch admission, the compact
				// admission identity read and the near-send rejoin (the
				// silent sample itself answers nothing). The third read
				// answers only after 9 s while the compact budget is 1 s:
				// the read must die with its own deadline and the compact
				// timeout must answer — not a session-change refusal, not
				// a wait past the limit, and no input.
				healthy := ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision())
				f.scriptGetRecords(t, healthy, healthy, 3, 9000, "")
			} else if tc.decision {
				f.setGetRecord(t, ompCoreGetArgv("sX", "live", "idle", ompCorePID, kinds.OMPNativeManagedProfile, f.argvWithDecision()))
			}
			f.bindRecoveryPending(t)
			if tc.answer {
				watchOMPCoreModel(t, f.sd, ompCoreGeneration, "fixture/model", "reported", "high", []string{"low", "high"})
			}
			if tc.flip {
				oldHook := compactRecoveryRejoinHook
				t.Cleanup(func() { compactRecoveryRejoinHook = oldHook })
				// A manual /new under the same PID and address lands while
				// the compact phase runs, after its admission re-joined
				// the proven session and before the input goes out.
				compactRecoveryRejoinHook = func() {
					line := ompCoreSwitchEvent(9_000_000, "01a21f48-0000-4000-8000-000000000001", ompCoreSession)
					file, err := os.OpenFile(f.eventFile, os.O_APPEND|os.O_WRONLY, 0o600)
					if err != nil {
						t.Error(err)
						return
					}
					defer file.Close()
					if _, err := file.WriteString(line); err != nil {
						t.Error(err)
					}
				}
			}
			waitFile := filepath.Join(f.bin, "compact-ready")
			f.setCompactWait(t, waitFile)
			f.watchCompactCoreEvents(t, "ok", true, waitFile)
			started := time.Now()
			code, out, stderr := f.run(t, "worker", f.brief, "--compact", "--no-wait")
			if tc.slow {
				if code != 9 || !strings.Contains(out, `"status":"timeout"`) ||
					!strings.Contains(stderr, "the compact step of 'worker' did not finish (exit 9); the brief was not sent") {
					t.Fatalf("code=%d out=%q stderr=%q, want the bounded compact timeout", code, out, stderr)
				}
				// A bounded dispatch takes a little over 2 s. The race
				// detector on a loaded two-core host adds more than one
				// second to that (3.07 s against a 3 s limit on the hosted
				// macOS runner, 2026-12-23), so the limit sits between that
				// and the 10 s an unbounded read would need.
				if elapsed := time.Since(started); elapsed > 7*time.Second {
					t.Fatalf("dispatch took %s; the 1s compact budget must bound the rejoin read itself, not just its classification (the silent sample spends one second before the compact phase; the delayed answer alone would need nine)", elapsed)
				}
				if sends := compactCoreSends(t, f); len(sends) != 0 {
					t.Fatalf("sends=%q, want zero input around the slow rejoin", sends)
				}
				if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
					t.Fatalf("the compact timeout wrote task state: %v", err)
				}
				if entries, err := os.ReadDir(filepath.Join(f.sd, "briefs")); err != nil || len(entries) != 0 {
					t.Fatalf("briefs=%v err=%v, want none", entries, err)
				}
				if !f.recoveryPending(t) {
					t.Fatal("the compact timeout must leave the recovery mark for dispatch")
				}
				f.assertHcNeverTouchedHerdr(t)
				return
			}
			if tc.flip {
				if code != 4 || out != "" || !strings.Contains(stderr, "changed before the /compact input") {
					t.Fatalf("code=%d out=%q stderr=%q, want the near-send session refusal", code, out, stderr)
				}
				if sends := compactCoreSends(t, f); len(sends) != 0 {
					t.Fatalf("sends=%q, want zero input after the session flip", sends)
				}
				if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); !os.IsNotExist(err) {
					t.Fatalf("refused compact phase wrote task state: %v", err)
				}
				if !f.recoveryPending(t) {
					t.Fatal("the refused compact phase must leave the recovery mark for dispatch")
				}
				f.assertHcNeverTouchedHerdr(t)
				return
			}
			if code != 0 || dispatchHcOutputStatus(t, out) != "submitted" {
				t.Fatalf("code=%d out=%s stderr=%s, want the brief submitted", code, out, stderr)
			}
			if !strings.Contains(stderr, "compacted 'worker' in ") {
				t.Fatalf("missing compact note: %q", stderr)
			}
			sends := compactCoreSends(t, f)
			if len(sends) != 2 || sends[0] != "/compact" || !strings.HasPrefix(sends[1], "Read the file ") {
				t.Fatalf("sends=%q, want /compact then one brief, in order", sends)
			}
			proofs := 0
			for _, call := range f.hcCalls(t) {
				if len(call.Argv) > 0 && call.Argv[0] == "read" {
					proofs++
				}
			}
			if proofs != 1 {
				t.Fatalf("editor-proof reads = %d, want exactly one (the compact path stays screen-blind)", proofs)
			}
			if got := strings.Contains(stderr, "warning"); got != tc.wantMark {
				t.Fatalf("warning present=%v want %v: %s", got, tc.wantMark, stderr)
			}
			if tc.wantMark && !strings.Contains(stderr, warnLine) {
				t.Fatalf("stderr=%q, want the retryable-baseline warning", stderr)
			}
			state := ompCoreBinding(t, f.sd)
			if state.RecoveryPending != tc.wantMark {
				t.Fatalf("recovery mark=%v want %v", state.RecoveryPending, tc.wantMark)
			}
			if tc.wantMark && (state.LaunchModel != "" || state.ModelState != "" || state.EffectiveAtLaunch != "") {
				t.Fatalf("the inconclusive recovery attached a baseline anyway: %+v", state)
			}
			if tc.answer && (state.LaunchModel != "fixture/model" || state.ModelState != "reported" || state.EffectiveAtLaunch != "high") {
				t.Fatalf("the captured baseline did not persist: %+v", state)
			}
			if _, err := os.Stat(taskreport.TaskReportPointerPath(f.sd, "worker")); err != nil {
				t.Fatalf("task pointer missing: %v", err)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}
