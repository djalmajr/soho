package spawn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// Issue #565, from the launcher's side: a fresh Grok spawn with an explicit
// model and effort dispatches one bounded catalog helper into the execution
// context the worker is about to get, and warns on stderr before the launch
// only when that query succeeds and establishes that the requested model
// excludes the effort. These tests exercise the spawn consumer: the transport
// round trip is stood in for (the seam this package already uses for its other
// one-call dependencies), the dispatched program really runs in a worker
// context (grok_worker_fixture_test.go), and the launch's argv, stdout JSON and
// worker environment are asserted intact in every case.

const grokProbeArgv = "agent --no-leader stdio"

// grokReply builds one successful initialize reply line from rows of
// {modelId, []string levels}; the rows keep their order, so selection by id
// cannot pass by accident of ordering.
func grokReply(t *testing.T, rows [][2]any) string {
	t.Helper()
	var modelJSON, list []string
	for _, row := range rows {
		id := row[0].(string)
		levels := row[1].([]string)
		efforts := make([]string, 0, len(levels))
		for _, level := range levels {
			efforts = append(efforts, `{"value":"`+level+`"}`)
		}
		modelJSON = append(modelJSON, `{"modelId":"`+id+`","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[`+strings.Join(efforts, ",")+`]}}`)
		list = append(list, id)
	}
	return `{"jsonrpc":"2.0","id":1,"result":{"agentVersion":"1.0.100","_meta":{"modelState":{"availableModels":[` +
		strings.Join(modelJSON, ",") + `],"currentModelId":"` + rows[0][0].(string) + `"}}}}`
}

// grokCatalogReceipt mirrors the receipt fields the consumer reads.
type grokCatalogReceipt struct {
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout"`
	Truncated bool   `json:"truncated"`
}

// workerProbeCalls returns the harness queries recorded in dir, each paired
// with the stage record the worker-context fixture published.
func workerProbeCalls(t *testing.T, dir string) []grokWorkerFixtureRecord {
	t.Helper()
	return grokWorkerQueries(t, dir)
}

func grokPreflightWarningLine(model, effort string, menu []string) string {
	return "soho: warning: grok model " + model + " does not list effort " + effort +
		" (its native menu lists " + strings.Join(menu, ", ") +
		"); the worker opens with the requested argument and grok applies its own fallback\n"
}

// assertFreshLaunchIntact proves the warning path left the launch as requested:
// the spawn JSON reports the fresh worker with the requested model and effort,
// and the agent start argv still carries both flags.
func assertFreshLaunchIntact(t *testing.T, out string, calls []fakecli.Call, model, effort string) {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatalf("JSON %s: %v", out, err)
	}
	if obj["effort"] != effort || obj["model"] != model || obj["reused"] == true {
		t.Fatalf("fresh spawn JSON=%s", out)
	}
	var start []string
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
			start = call.Argv
		}
	}
	if start == nil {
		t.Fatalf("no agent start in %v", calls)
	}
	joined := "\x00" + strings.Join(start, "\x00") + "\x00"
	if !strings.Contains(joined, "\x00--model\x00"+model+"\x00") || !strings.Contains(joined, "\x00--reasoning-effort\x00"+effort+"\x00") {
		t.Fatalf("launch argv lost the requested model/effort: %q", start)
	}
}

// The reproduced failure, on the fresh legacy path: one identical valid catalog
// reply, and only the catalog child's exit code changes. The warning follows
// the exit code; the launch keeps the requested model and effort either way.
func TestSpawnGrokEffortPreflightExitStatus(t *testing.T) {
	warnLine := grokPreflightWarningLine("custom/x", "xhigh", []string{"high"})
	for _, childExit := range []int{0, 1} {
		t.Run("catalog_exit_"+strconv.Itoa(childExit), func(t *testing.T) {
			f := newSpawnFixture(t, freshSpawnRules())
			configureSpawnFixture(t, &f)
			f.env["HERDR_PANE_ID"] = "p1"
			callerGrokListing(t, f.bin, "grok-4.6", "custom/x")
			reply := grokReply(t, [][2]any{{"grok-4.6", []string{"xhigh", "high", "medium", "low"}}, {"custom/x", []string{"high"}}})
			workerDir := grokWorkerFixtureDir(t, f.root)
			worker := grokWorkerEnv(t, f.env, workerDir, "answer", reply, childExit)
			d := &grokProbeDispatch{}
			stubWorkerExec(t, worker, d, "")
			code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--model", "custom/x", "--effort", "xhigh"})
			if code != 0 {
				t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
			}
			assertFreshLaunchIntact(t, out, calls, "custom/x", "xhigh")
			warned := strings.Contains(stderr, "does not list effort")
			if warned != (childExit == 0) {
				t.Fatalf("catalog exit %d warned=%t, want a warning only for exit 0: stderr=%q", childExit, warned, stderr)
			}
			if childExit == 0 {
				if got := strings.Count(stderr, warnLine); got != 1 {
					t.Fatalf("warning lines=%d, want 1: stderr=%q", got, stderr)
				}
				if !strings.Contains(frictionLog(t, f), strings.TrimSuffix(strings.TrimPrefix(warnLine, "soho: warning: "), "\n")) {
					t.Fatalf("warning missing from the friction log: %s", frictionLog(t, f))
				}
			}
			// The consumer judged the receipt the program published, and the
			// code in it is the harness child's own exit code.
			var receipt grokCatalogReceipt
			if err := json.Unmarshal(d.body, &receipt); err != nil {
				t.Fatalf("receipt %s: %v", d.body, err)
			}
			if receipt.Exit != childExit || !strings.Contains(receipt.Stdout, "custom/x") {
				t.Fatalf("receipt=%s, want exit %d with the valid reply", d.body, childExit)
			}
			if got := workerProbeCalls(t, workerDir); len(got) != 1 {
				t.Fatalf("worker-context harness queries=%d, want exactly one per fresh launch", len(got))
			}
			// The exchange order, from the harness's own record: it saw stdin
			// close only after it had emitted the reply (the immediate-EOF
			// shape the brief measured makes the harness exit 0 with none).
			closed := grokWorkerClosedEOF(t, workerDir)
			if len(closed) != 1 || !closed[0].SawEOF {
				t.Fatalf("the helper did not close stdin after the matching reply: %+v", closed)
			}
			// The launcher never queried its own profile.
			if got := callerProbeCalls(t, f.bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile: %v", got)
			}
		})
	}
}

// The profile-context failure: model, effort and cwd stay constant while the
// caller's and the worker's Grok profiles vary independently. The warning
// follows the worker's profile, which is the context the dispatched program ran
// in. Each case also asserts the probe's actual launch context (cwd, PATH) from
// the fixture's own record.
func TestSpawnGrokEffortPreflightWorkerProfile(t *testing.T) {
	workerDirOf := func(f spawnFixture) string { return filepath.Join(f.root, "wctx") }
	for _, tc := range []struct {
		name       string
		callerIds  []string
		workerRows [][2]any
		warn       string
	}{
		{
			// The worker's menu excludes xhigh while the caller's profile
			// accepts it: the worker's answer decides.
			name:       "worker-high-only-warns",
			callerIds:  []string{"grok-4.6", "custom/x"},
			workerRows: [][2]any{{"custom/x", []string{"high"}}},
			warn:       grokPreflightWarningLine("custom/x", "xhigh", []string{"high"}),
		},
		{
			// The caller's menu excludes xhigh while the worker accepts it: the
			// reproduced false positive must not come back.
			name:       "caller-high-only-stays-quiet",
			callerIds:  []string{"custom/x"},
			workerRows: [][2]any{{"custom/x", []string{"xhigh", "high"}}},
		},
		{
			// Both profiles exclude xhigh: the positive case still warns.
			name:       "both-high-only-warns",
			callerIds:  []string{"custom/x"},
			workerRows: [][2]any{{"custom/x", []string{"high"}}},
			warn:       grokPreflightWarningLine("custom/x", "xhigh", []string{"high"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpawnFixture(t, freshSpawnRules())
			configureSpawnFixture(t, &f)
			f.env["HERDR_PANE_ID"] = "p1"
			callerGrokListing(t, f.bin, tc.callerIds...)
			workerDir := grokWorkerFixtureDir(t, f.root)
			worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, tc.workerRows), 0)
			d := &grokProbeDispatch{}
			stubWorkerExec(t, worker, d, "")
			code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--model", "custom/x", "--effort", "xhigh"})
			if code != 0 {
				t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
			}
			assertFreshLaunchIntact(t, out, calls, "custom/x", "xhigh")
			if tc.warn == "" {
				if strings.Contains(stderr, "does not list effort") || strings.Contains(frictionLog(t, f), "does not list effort") {
					t.Fatalf("unexpected effort warning: %s", stderr)
				}
			} else if got := strings.Count(stderr, tc.warn); got != 1 {
				t.Fatalf("warning lines=%d, want 1: stderr=%q", got, stderr)
			}
			probes := workerProbeCalls(t, workerDirOf(f))
			if len(probes) != 1 {
				t.Fatalf("worker-context harness queries=%d, want exactly one per fresh launch", len(probes))
			}
			// The probe's actual launch context, from the fixture's record: the
			// worker's PATH and the worker's cwd, and the harness's own stdio
			// argv.
			if probes[0].Cwd != resolveFixturePath(t, f.cwd) {
				t.Fatalf("probe cwd=%q, want the worker cwd %q", probes[0].Cwd, f.cwd)
			}
			// PATH is compared verbatim: the child records the string the
			// dispatch handed it, with no symlink resolution.
			if got := probes[0].Path; got != workerDirOf(f) {
				t.Fatalf("probe PATH=%q, want the worker context's bin %q", got, workerDirOf(f))
			}
			if probes[0].Argv != grokProbeArgv {
				t.Fatalf("harness argv=%q, want %q", probes[0].Argv, grokProbeArgv)
			}
			if got := callerProbeCalls(t, f.bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile: %v", got)
			}
		})
	}
}

// The dispatched request itself: the launcher's own executable in the private
// helper mode, the worker's cwd and the configured bound, a receipt inside the
// session directory that the probe removes, and a call bound covering the
// exchange plus the receipt window.
func TestSpawnGrokEffortPreflightDispatch(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	f.env["SOHO_MODELS_TIMEOUT"] = "3"
	callerGrokListing(t, f.bin, "custom/x")
	workerDir := grokWorkerFixtureDir(t, f.root)
	worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), 0)
	d := &grokProbeDispatch{}
	stubWorkerExec(t, worker, d, "")

	// Compare the deadline with the clock used to build the request. The
	// subprocess uses real time and may spend part of its window answering.
	clock := platform.Now
	now := clock().Truncate(time.Millisecond)
	platform.Now = func() time.Time { return now }
	t.Cleanup(func() { platform.Now = clock })

	code, out, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--model", "custom/x", "--effort", "xhigh"})
	if code != 0 {
		t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{self, kinds.GrokCatalogProbeMode, "--cwd", f.cwd, "--timeout-ms", "3000"}
	if len(d.req.Argv) < len(want) || strings.Join(d.req.Argv[:len(want)], "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("dispatched argv=%q, want the launcher's own executable in the private mode with the worker cwd and bound", d.req.Argv)
	}
	// The caller's receipt deadline rides along, so a pane-side start after the
	// caller stopped waiting publishes nothing into the session directory.
	deadline, ok := probeNotAfter(t, d.req.Argv)
	if !ok {
		t.Fatalf("dispatched argv=%q, want the caller receipt deadline after the bound", d.req.Argv)
	}
	if window := deadline.Sub(now); window != 5*time.Second {
		t.Fatalf("caller receipt window=%s, want 5s", window)
	}
	if d.req.Cwd != f.cwd {
		t.Fatalf("request cwd=%q, want the worker cwd %q", d.req.Cwd, f.cwd)
	}
	if d.req.PaneID == "" {
		t.Fatal("the request named no pane: the query would not run in the worker's pane")
	}
	if want := 5 * time.Second; d.req.Timeout < want || d.call.Timeout < want {
		t.Fatalf("bounds=%s/%s, want the 3s exchange bound plus the 2s receipt grace", d.req.Timeout, d.call.Timeout)
	}
	receiptDir := filepath.Dir(d.req.Receipt)
	wantSessionDir := filepath.Join(f.state, "ws")
	if filepath.Dir(receiptDir) != wantSessionDir || filepath.Base(d.req.Receipt) != "receipt.json" || !strings.HasPrefix(filepath.Base(receiptDir), "grok-catalog-") {
		t.Fatalf("receipt=%q, want one inside a private grok-catalog- directory under the session directory %q", d.req.Receipt, wantSessionDir)
	}
	if _, err := os.Stat(receiptDir); !os.IsNotExist(err) {
		t.Fatalf("the probe left its private receipt directory behind: %v", err)
	}
	if d.run.NotFound || d.run.TimedOut || d.run.Error != "" {
		t.Fatalf("the dispatched helper did not run: %+v", d.run)
	}
}

// The paths that cannot establish the worker's catalog stay silent and keep the
// launch: a backend that could not be reached, a transport that refused the
// run, a program whose receipt never arrived, a deadline that ended the
// exchange, a harness that exited cleanly with no reply, and a pane this spawn
// did not open.
func TestSpawnGrokEffortPreflightInconclusive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		kind     string
		workerEx int
		ran      bool
	}{
		{name: "worker-context-unreachable", mode: "unavailable"},
		{name: "transport-refused-the-run", mode: "refused"},
		{name: "receipt-never-arrived", mode: "no-receipt", kind: "answer", ran: true},
		{name: "deadline-ended-the-exchange", kind: "hang", ran: true},
		{name: "harness-exited-with-no-reply", kind: "exit-without-reply", ran: true},
		{name: "harness-exited-127", kind: "answer", workerEx: 127, ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpawnFixture(t, freshSpawnRules())
			configureSpawnFixture(t, &f)
			f.env["HERDR_PANE_ID"] = "p1"
			f.env["SOHO_MODELS_TIMEOUT"] = "1"
			// The caller's own profile would exclude the effort: none of these
			// paths may consult it.
			callerGrokListing(t, f.bin, "custom/x")
			workerDir := grokWorkerFixtureDir(t, f.root)
			kind := tc.kind
			if kind == "" {
				kind = "answer"
			}
			worker := grokWorkerEnv(t, f.env, workerDir, kind, grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), tc.workerEx)
			d := &grokProbeDispatch{}
			stubWorkerExec(t, worker, d, tc.mode)
			code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--model", "custom/x", "--effort", "xhigh"})
			if code != 0 {
				t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
			}
			assertFreshLaunchIntact(t, out, calls, "custom/x", "xhigh")
			if strings.Contains(stderr, "does not list effort") || strings.Contains(frictionLog(t, f), "does not list effort") {
				t.Fatalf("an inconclusive worker catalog warned: %s", stderr)
			}
			if d.req.Argv == nil {
				t.Fatal("the consumer never reached the transport")
			}
			wantQueries := 0
			if tc.ran {
				wantQueries = 1
			}
			if got := len(workerProbeCalls(t, workerDir)); got != wantQueries {
				t.Fatalf("worker-context harness queries=%d, want %d", got, wantQueries)
			}
		})
	}
	t.Run("no-effort-pin-asks-nothing", func(t *testing.T) {
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		f.env["HERDR_PANE_ID"] = "p1"
		// A grok role with no effort pin: the worker opens on the harness's own
		// default, so there is no requested level to check and no query runs.
		if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: grok\nmodel: grok-4.7\napprovals: ask\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		callerGrokListing(t, f.bin, "custom/x")
		workerDir := grokWorkerFixtureDir(t, f.root)
		worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), 0)
		d := &grokProbeDispatch{}
		stubWorkerExec(t, worker, d, "")
		code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 {
			t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			t.Fatalf("JSON %s: %v", out, err)
		}
		if obj["model"] != "grok-4.7" || obj["effort"] == "xhigh" || obj["reused"] == true {
			t.Fatalf("fresh spawn JSON=%s", out)
		}
		for _, call := range calls {
			for _, arg := range call.Argv {
				if arg == "--reasoning-effort" {
					t.Fatalf("a launch with no effort pin sent an effort argument: %v", call.Argv)
				}
			}
		}
		if d.req.Argv != nil {
			t.Fatalf("a launch with no effort pin dispatched a catalog query: %+v", d.req.Argv)
		}
		if got := workerProbeCalls(t, workerDir); len(got) != 0 {
			t.Fatalf("a launch with no effort pin ran the harness query: %v", got)
		}
	})
	t.Run("pane-this-spawn-did-not-open", func(t *testing.T) {
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		f.env["HERDR_PANE_ID"] = "p1"
		callerGrokListing(t, f.bin, "custom/x")
		workerDir := grokWorkerFixtureDir(t, f.root)
		worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), 0)
		d := &grokProbeDispatch{}
		stubWorkerExec(t, worker, d, "")
		// --pane places the worker in a pane this spawn did not create, so the
		// shell's state is unknown: no command is written into it.
		code, out, stderr, calls := runCmdSpawn(t, f, []string{"worker", "--pane", "given:p1", "--model", "custom/x", "--effort", "xhigh"})
		if code != 0 {
			t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
		}
		assertFreshLaunchIntact(t, out, calls, "custom/x", "xhigh")
		if strings.Contains(stderr, "does not list effort") {
			t.Fatalf("a given pane got an effort warning: %s", stderr)
		}
		if d.req.Argv != nil {
			t.Fatalf("a pane this spawn did not open was dispatched to: %+v", d.req.Argv)
		}
		if got := workerProbeCalls(t, workerDir); len(got) != 0 {
			t.Fatalf("a given pane ran the harness query: %v", got)
		}
	})
}

// A runtime without the worker-exec capability gives the consumer no way to
// query the worker's context, and no dispatch happens: the guard is the type
// assertion on the backend, so a runtime that lacks it must report "no probe
// attempted" without reaching the round trip.
func TestSpawnGrokWorkerCatalogNoWorkerExec(t *testing.T) {
	previous := grokWorkerExec
	t.Cleanup(func() { grokWorkerExec = previous })
	grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, _ transport.Call) transport.Reply[transport.WorkerExecResult] {
		t.Fatalf("a runtime without the capability was dispatched to: %+v", req)
		return transport.Reply[transport.WorkerExecResult]{}
	}
	out := grokWorkerCatalog(transport.Services{Runtime: runtimeWithoutWorkerExec{}}, "p2", true, t.TempDir(), t.TempDir(), platform.Env{}, "", nil, "")
	if out.Run || out.Code != 0 || out.Reply != "" {
		t.Fatalf("outcome=%+v, want no probe attempted", out)
	}
	if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != "" {
		t.Fatalf("a backend without the capability warned: %q", got)
	}
}

// The native fresh path (transport=hc) through the hc backend's own execution
// surface: one `hc exec --json` carrying the same private-mode argv in the
// core's context, with the exec record's exit code as the only evidence of a
// successful query. Only exit 0 warns, and the requested argv stays on
// terminal.run either way.
func TestSpawnHcGrokEffortPreflight(t *testing.T) {
	for _, recordCode := range []int{0, 1} {
		t.Run("catalog_exit_"+strconv.Itoa(recordCode), func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "implementer", "grok")
			env["SOHO_MODELS_TIMEOUT"] = "3"
			body, err := json.Marshal(map[string]any{
				"code":   recordCode,
				"stdout": base64.StdEncoding.EncodeToString([]byte(grokReply(t, [][2]any{{"grok-4.6", []string{"xhigh", "high"}}, {"custom/x", []string{"high"}}}) + "\n")),
			})
			if err != nil {
				t.Fatal(err)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")},
				fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: string(body) + "\n"},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			callerGrokListing(t, bin, "grok-4.6", "custom/x")
			res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{Model: "custom/x", Effort: "xhigh"})
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, calls := spawnHcWithConn(t, bin, []string{"implementer", "--model", "custom/x", "--effort", "xhigh"}, ctx, env, cwd, conn)
			warnLine := grokPreflightWarningLine("custom/x", "xhigh", []string{"high"})
			got := strings.Count(stderr.String(), warnLine)
			if recordCode == 0 {
				if got != 1 {
					t.Fatalf("warning lines=%d, want 1: stderr=%q", got, stderr.String())
				}
			} else if got != 0 || strings.Contains(stderr.String(), "does not list effort") {
				t.Fatalf("catalog exit %d warned (%d lines): stderr=%q", recordCode, got, stderr.String())
			}
			if !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("unexpected spawn result: %s", out.String())
			}
			// The caller's own profile was read for the listing and never
			// queried for a catalog.
			if got := callerProbeCalls(t, bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile under transport=hc: %v", got)
			}
			var exec []string
			for _, call := range calls {
				if len(call.Argv) > 0 && call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
					exec = call.Argv
				}
			}
			if exec == nil {
				t.Fatalf("no hc exec call in %v", calls)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			joined := "\x00" + strings.Join(exec, "\x00") + "\x00"
			for _, want := range []string{"\x00exec\x00--json\x00--cwd\x00" + cwd + "\x00--timeout\x005\x00--\x00", "\x00" + self + "\x00" + kinds.GrokCatalogProbeMode + "\x00--cwd\x00" + cwd + "\x00--timeout-ms\x003000\x00"} {
				if !strings.Contains(joined, want) {
					t.Fatalf("exec argv=%q, want %q in it", exec, want)
				}
			}
			// The Core answer travels in hc exec's own record, so no receipt path
			// is handed to the program and the launcher created no receipt file to
			// carry one (F4 of review gh565-rev-10).
			if strings.Contains(joined, "\x00--receipt\x00") {
				t.Fatalf("the Core dispatch was given a receipt path: %q", exec)
			}
			if !strings.Contains(joined, "\x00--not-after\x00") {
				t.Fatalf("the Core dispatch carried no caller deadline: %q", exec)
			}
			// No receipt directory survives in the session state directory either: on
			// this path the launcher never creates one, and the read-only case in
			// TestGrokWorkerCatalogCoreNeedsNoReceiptDirectory is what proves it does
			// not need one.
			if left := grokCatalogLeftovers(t, state); len(left) != 0 {
				t.Fatalf("the Core probe wrote into the session state directory: %v", left)
			}
			argv := hcRunArgv(t, conn)
			runJoined := "\x00" + strings.Join(argv, "\x00") + "\x00"
			want := strings.Join(hcAgentArgs(t, "implementer", res, ctx, env, cwd), "\x00")
			if !strings.Contains(runJoined, "\x00"+want+"\x00") {
				t.Fatalf("terminal.run argv=%q, want the herdr-path args %q", argv, want)
			}
		})
	}
}

// The login-shell case on native Core (issue #565, the crossed menus): with
// login_shell=on the worker's Grok profile is the one the login shell's profile
// selects, and hc exec can only run the helper with the core's own environment.
// A warning from that query would name a menu the worker does not have, so the
// consumer must reuse the spawn's effective launch decision, stay inconclusive
// and keep the launch. loginMode names how the key was set: the explicit
// environment, the project configuration file, or neither (the bundled default
// keeps the probe on). Each row states the warnings and exec calls the case
// must show.
func TestSpawnHcGrokEffortPreflightLoginShell(t *testing.T) {
	skipLoginShellOnWindows(t)
	// The core's catalog answer for the spawned model in every row: it excludes
	// the requested level, so a query that reaches the launcher warns.
	coreMenu := []string{"high"}
	for _, tc := range []struct {
		name      string
		loginMode string
		levels    []string
		warns     bool
		execCalls int
	}{
		// login_shell=on through the environment: the worker's Grok profile is
		// the one that shell's profile selects, and the host measured that this
		// core menu excludes a level the worker accepts. A query would warn on a
		// menu the worker does not have, so no query runs and the case is
		// inconclusive.
		{name: "env-on", loginMode: "env-on", levels: coreMenu, execCalls: 0},
		// The other crossed pair: the core's menu accepts the level and the
		// login menu is the one that excludes it. The same rule applies — the
		// worker's menu is not established, so no query runs and nothing warns,
		// and the requested argument still goes to the worker.
		{name: "env-on-lists", loginMode: "env-on", levels: []string{"xhigh", "high"}, execCalls: 0},
		// The same through the project configuration file: the key resolves from
		// the project layer the same way the launch decision does.
		{name: "project-on", loginMode: "project-on", levels: coreMenu, execCalls: 0},
		// login_shell=off through the environment: the worker starts directly on
		// the core's profile, so this menu is the worker's real menu and the
		// warning must fire.
		{name: "env-off-excludes", loginMode: "env-off", levels: coreMenu, warns: true, execCalls: 1},
		// The control for the two rows above: the core's menu accepts the level
		// and the worker starts directly, so nothing warns.
		{name: "env-off-lists", loginMode: "env-off", levels: []string{"xhigh", "high"}, execCalls: 1},
		// Neither the environment nor the project file sets the key: the
		// bundled default is off, so the probe stays on.
		{name: "default-off", loginMode: "default", levels: coreMenu, warns: true, execCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "grok")
			env["SOHO_MODELS_TIMEOUT"] = "3"
			shell := filepath.Join(filepath.Dir(bin), "shells", "zsh")
			if err := os.MkdirAll(filepath.Dir(shell), 0o700); err != nil {
				t.Fatal(err)
			}
			writeShell(t, shell, 0o700)
			env["SHELL"] = shell
			switch tc.loginMode {
			case "env-on":
				env["SOHO_LOGIN_SHELL"] = "on"
			case "env-off":
				env["SOHO_LOGIN_SHELL"] = "off"
			case "project-on":
				if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(cwd, ".agents", "soho.conf"), []byte("login_shell=on\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				project := core.LoadConfig(env, cwd)
				ctx = &project
			}
			body, err := json.Marshal(map[string]any{
				"code":   0,
				"stdout": base64.StdEncoding.EncodeToString([]byte(grokReply(t, [][2]any{{"grok-4.6", []string{"xhigh", "high"}}, {"custom/x", tc.levels}}) + "\n")),
			})
			if err != nil {
				t.Fatal(err)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")},
				fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: string(body) + "\n"},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			callerGrokListing(t, bin, "grok-4.6", "custom/x")
			res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{Model: "custom/x", Effort: "xhigh"})
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, calls := spawnHcWithConn(t, bin, []string{"implementer", "--model", "custom/x", "--effort", "xhigh"}, ctx, env, cwd, conn)
			warnLine := grokPreflightWarningLine("custom/x", "xhigh", tc.levels)
			wantWarnings := 0
			if tc.warns {
				wantWarnings = 1
			}
			if got := strings.Count(stderr.String(), warnLine); got != wantWarnings {
				t.Fatalf("warning lines=%d, want %d: stderr=%q", got, wantWarnings, stderr.String())
			}
			if !tc.warns && strings.Contains(stderr.String(), "does not list effort") {
				t.Fatalf("unexpected effort warning: %s", stderr.String())
			}
			if !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("unexpected spawn result: %s", out.String())
			}
			execCalls := 0
			for _, call := range calls {
				if len(call.Argv) > 0 && call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
					execCalls++
				}
			}
			if execCalls != tc.execCalls {
				t.Fatalf("hc exec calls=%d, want %d: %v", execCalls, tc.execCalls, calls)
			}
			// The login-shell decision the probe consulted is the one the launch
			// carries: terminal.run is wrapped in the shell when and only when
			// the key resolves on, and the requested arguments survive either way.
			argv := hcRunArgv(t, conn)
			want := strings.Join(hcAgentArgs(t, "implementer", res, ctx, env, cwd), "\x00")
			if !strings.Contains("\x00"+strings.Join(argv, "\x00")+"\x00", "\x00"+want+"\x00") {
				t.Fatalf("terminal.run argv=%q, want the herdr-path args %q", argv, want)
			}
			wrapped := argv[0] == shell
			if wrapped != (tc.loginMode == "env-on" || tc.loginMode == "project-on") {
				t.Fatalf("terminal.run wrapped=%t for %s, argv=%q", wrapped, tc.loginMode, argv)
			}
			if wrapped && (argv[1] != "-l" || argv[2] != "-c" || argv[3] != loginShellScript) {
				t.Fatalf("login wrapper=%q", argv[:4])
			}
			if got := callerProbeCalls(t, bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile: %v", got)
			}
		})
	}
}

// runtimeWithoutWorkerExec has the transport method set the production backends
// expose minus the optional worker-exec capability.
type runtimeWithoutWorkerExec struct{ transport.Transport } // A reused worker never probes: the catalog read belongs to the fresh launch
// only. The roster row pins the model and effort the request resolves to, and
// the worker's own menu excludes that effort, so any probe on the reuse path
// would also print the warning.
func TestSpawnGrokEffortPreflightReuseStaysQuiet(t *testing.T) {
	f := newSpawnFixture(t, append([]fakecli.Rule{idleHerdrRule("worker")}, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	callerGrokListing(t, f.bin, "grok-4.7")
	workerDir := grokWorkerFixtureDir(t, f.root)
	worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"grok-4.7", []string{"medium"}}}), 0)
	d := &grokProbeDispatch{}
	stubWorkerExec(t, worker, d, "")
	f.roster(t, reuseFullRow("worker", "worker", f.cwd))
	f.env["HERDR_PANE_ID"] = "p1"
	code, out, stderr, _ := runCmdSpawn(t, f, []string{"worker"})
	if code != 0 {
		t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatalf("JSON %s: %v", out, err)
	}
	if obj["reused"] != true {
		t.Fatalf("reuse branch not reached: %s (stderr %s)", out, stderr)
	}
	if got := workerProbeCalls(t, workerDir); len(got) != 0 {
		t.Fatalf("reuse probed the worker catalog: %v", got)
	}
	if d.req.Argv != nil {
		t.Fatalf("reuse dispatched a catalog query: %+v", d.req.Argv)
	}
	if strings.Contains(stderr, "does not list effort") {
		t.Fatalf("reuse warned: %s", stderr)
	}
}

// Admission (preflight) opens nothing and must spend no probe.
func TestSpawnGrokEffortPreflightAdmissionOnly(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	callerGrokListing(t, f.bin, "grok-4.6", "custom/x")
	workerDir := grokWorkerFixtureDir(t, f.root)
	worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), 0)
	d := &grokProbeDispatch{}
	stubWorkerExec(t, worker, d, "")
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &strings.Builder{}, &strings.Builder{}
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					t.Fatalf("preflight exited: %d %s", e.Code, e.Msg)
				}
				panic(value)
			}
		}()
		PreflightFreshSpawn([]string{"worker", "--model", "custom/x", "--effort", "xhigh"}, f.ctx, f.env, f.cwd)
	}()
	if got := callerProbeCalls(t, f.bin); len(got) != 0 {
		t.Fatalf("admission probed the caller's catalog: %v", got)
	}
	if got := workerProbeCalls(t, workerDir); len(got) != 0 {
		t.Fatalf("admission probed the worker's catalog: %v", got)
	}
	if d.req.Argv != nil {
		t.Fatalf("admission dispatched a catalog query: %+v", d.req.Argv)
	}
}

// An unrelated kind on the fresh path never runs the probe: the catalog read is
// keyed to kind grok only. The fixture's codex fake has no rules at all, so any
// codex CLI call (and the resulting exit) would fail the spawn.
func TestSpawnGrokEffortPreflightOtherKindQuiet(t *testing.T) {
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	if _, err := fakecli.Install(t, f.bin, "codex", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "roles", "worker.md"), []byte("---\nkind: codex\napprovals: ask\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["HERDR_PANE_ID"] = "p1"
	callerGrokListing(t, f.bin, "gpt-5.2-codex")
	workerDir := grokWorkerFixtureDir(t, f.root)
	worker := grokWorkerEnv(t, f.env, workerDir, "answer", grokReply(t, [][2]any{{"gpt-5.2-codex", []string{"high"}}}), 0)
	d := &grokProbeDispatch{}
	stubWorkerExec(t, worker, d, "")
	code, out, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--model", "gpt-5.2-codex", "--effort", "xhigh"})
	if code != 0 {
		t.Fatalf("exit=%d out=%s stderr=%s", code, out, stderr)
	}
	if strings.Contains(stderr, "does not list effort") {
		t.Fatalf("codex spawn warned: %s", stderr)
	}
	if got := workerProbeCalls(t, workerDir); len(got) != 0 {
		t.Fatalf("codex spawn probed the grok catalog: %v", got)
	}
}

// The mapping from one worker-exec reply onto the probe outcome, for both
// channels a backend can report through: the receipt file a pane run leaves
// behind, and the direct exit-code report hc exec gives. Each inconclusive form
// a backend can produce is refused, and only exit 0 with a determinate reply
// warns.
func TestGrokCatalogOutcomeMapping(t *testing.T) {
	reply := grokReply(t, [][2]any{{"custom/x", []string{"high"}}})
	warn := "grok model custom/x does not list effort xhigh (its native menu lists high); the worker opens with the requested argument and grok applies its own fallback"
	receiptReply := func(t *testing.T, exit int, truncated bool) transport.Reply[transport.WorkerExecResult] {
		t.Helper()
		body, err := json.Marshal(grokCatalogReceipt{Exit: exit, Stdout: reply, Truncated: truncated})
		if err != nil {
			t.Fatal(err)
		}
		return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Receipt: body}, Valid: true}
	}
	reportReply := func(exit int, timedOut, truncated bool) transport.Reply[transport.WorkerExecResult] {
		code := exit
		return transport.Reply[transport.WorkerExecResult]{
			Value: transport.WorkerExecResult{Status: &code, Stdout: reply, TimedOut: timedOut, Truncated: truncated},
			Valid: true,
		}
	}
	failed := func(kind transport.FailureKind, res transport.WorkerExecResult) transport.Reply[transport.WorkerExecResult] {
		return transport.Reply[transport.WorkerExecResult]{Value: res, Err: &transport.Failure{Kind: kind, Message: "the worker context gave no answer"}}
	}
	for _, tc := range []struct {
		name      string
		reply     transport.Reply[transport.WorkerExecResult]
		wantRun   bool
		wantCode  int
		timedOut  bool
		truncated bool
		warns     bool
	}{
		{"receipt exit 0", receiptReply(t, 0, false), true, 0, false, false, true},
		{"receipt exit 1", receiptReply(t, 1, false), true, 1, false, false, false},
		{"receipt exit 127", receiptReply(t, 127, false), true, 127, false, false, false},
		{"receipt exit 2 names a timeout", receiptReply(t, 2, false), true, 2, true, false, false},
		{"receipt truncated", receiptReply(t, 0, true), true, 0, false, true, false},
		{"report exit 0", reportReply(0, false, false), true, 0, false, false, true},
		{"report exit 1", reportReply(1, false, false), true, 1, false, false, false},
		{"report truncated", reportReply(0, false, true), true, 0, false, true, false},
		{"report timeout", failed(transport.FailureCommand, transport.WorkerExecResult{TimedOut: true}), true, 1, true, false, false},
		{"refused dispatch", failed(transport.FailureCommand, transport.WorkerExecResult{}), true, 1, false, false, false},
		{"worker context unreachable", failed(transport.FailureUnavailable, transport.WorkerExecResult{}), true, 1, false, false, false},
		{"grok missing", failed(transport.FailureNotFound, transport.WorkerExecResult{NotFound: true}), true, 1, false, false, false},
		// A backend that reports an empty result claims the run happened and
		// left nothing behind: that is evidence of nothing, not success. The
		// paths that never ran a query (no capability, a context this spawn
		// does not own) never reach this mapping; grokWorkerCatalog returns the
		// zero outcome for them.
		{"empty result from the transport", transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{}, Valid: true}, true, 1, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := grokCatalogOutcome(tc.reply)
			if out.Run != tc.wantRun || out.Code != tc.wantCode || out.TimedOut != tc.timedOut || out.Truncated != tc.truncated {
				t.Fatalf("outcome=%+v, want run=%t code=%d timedOut=%t truncated=%t", out, tc.wantRun, tc.wantCode, tc.timedOut, tc.truncated)
			}
			got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out)
			if tc.warns && got != warn {
				t.Fatalf("warning=%q, want %q", got, warn)
			}
			if !tc.warns && got != "" {
				t.Fatalf("an inconclusive outcome warned: %q", got)
			}
		})
	}
}

// The guards that keep the query out of contexts it cannot answer for: a pane
// this spawn did not open, no cwd, no session directory, and a native worker
// whose launch is wrapped in a login shell (the guard reads the spawn's own
// effective login-shell decision, the same value the start request carries).
// Nothing is dispatched, so nothing can be warned. The capability guard has its own test above.
func TestGrokWorkerCatalogGuards(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pane       string
		owned      bool
		cwd        string
		loginShell string
	}{
		{"a pane this spawn did not open", "p2", false, "/worker", ""},
		{"a worker with no cwd", "p2", true, "", ""},
		// The worker is about to be wrapped in a login shell, whose profile
		// picks the Grok profile the worker gets; hc exec cannot enter it.
		{"a worker behind a login shell", "p2", true, "/worker", "/bin/zsh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := grokWorkerExec
			t.Cleanup(func() { grokWorkerExec = previous })
			grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, _ transport.Call) transport.Reply[transport.WorkerExecResult] {
				t.Fatalf("dispatched for %s: %+v", tc.name, req)
				return transport.Reply[transport.WorkerExecResult]{}
			}
			out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, tc.pane, tc.owned, tc.cwd, t.TempDir(), platform.Env{}, tc.loginShell, nil, "")
			if out.Run || out.Code != 0 || out.Reply != "" {
				t.Fatalf("outcome=%+v, want no probe attempted", out)
			}
			if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != "" {
				t.Fatalf("a context that could not be confirmed warned: %q", got)
			}
		})
	}
}

// probeNotAfter reads the caller's receipt deadline out of one dispatched
// argv, when the launcher put one there.
func probeNotAfter(t *testing.T, argv []string) (time.Time, bool) {
	t.Helper()
	for i, arg := range argv {
		if arg != "--not-after" {
			continue
		}
		if i+1 >= len(argv) {
			t.Fatalf("--not-after with no value in %q", argv)
		}
		ms, err := strconv.ParseInt(argv[i+1], 10, 64)
		if err != nil {
			t.Fatalf("--not-after %q: %v", argv[i+1], err)
		}
		return time.UnixMilli(ms), true
	}
	return time.Time{}, false
}

// grokCatalogLeftovers lists every catalog-probe file or directory the
// dispatch left in the session directory, at any depth: the caller's cleanup
// must remove the whole private receipt directory, so anything whose name
// carries the launcher's receipt prefix, inside a subdirectory included, is a
// leftover a recursive sweep has to find.
func grokCatalogLeftovers(t *testing.T, dir string) []string {
	t.Helper()
	var left []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		if strings.HasPrefix(rel, "grok-catalog-") || strings.Contains(rel, string(filepath.Separator)+"grok-catalog-") {
			left = append(left, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// probeArgvFlag reads one flag's value out of a dispatched helper argv.
func probeArgvFlag(t *testing.T, argv []string, flag string) string {
	t.Helper()
	for i, arg := range argv {
		if arg == flag {
			if i+1 >= len(argv) {
				t.Fatalf("%s with no value in %q", flag, argv)
			}
			return argv[i+1]
		}
	}
	return ""
}

// probeExchangeBound reads the exchange bound the caller gave the helper out of
// one dispatched argv. The helper holds its exchange open for that long before it
// decides about the publish, so the bound and the caller's deadline together say
// how late a straddling publish decision can land.
func probeExchangeBound(t *testing.T, argv []string) time.Duration {
	t.Helper()
	raw := probeArgvFlag(t, argv, "--timeout-ms")
	if raw == "" {
		t.Fatalf("the dispatched argv named no exchange bound: %q", argv)
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		t.Fatalf("--timeout-ms %q: %v", raw, err)
	}
	return time.Duration(ms) * time.Millisecond
}

// probePublishMargin mirrors the margin by which the helper's own publish window
// closes before the caller's deadline (kinds.grokCatalogPublishMargin): after
// that instant the helper must not publish at all, so it is the last instant the
// straddle handshake may still observe an open exchange.
const probePublishMargin = 50 * time.Millisecond

// probeStraddleExchange is the exchange bound the straddle case gives the caller,
// through SOHO_MODELS_TIMEOUT. The caller's receipt window is this bound plus the
// producer's receipt grace, and the helper ends its exchange one bound after it
// starts, so the bound is also the startup budget the straddle release leaves
// before the helper's own deadline falls. The handshake measures what the pane's
// shell and the program's startup really cost inside that budget.
const probeStraddleExchange = 3 * time.Second

// probeStraddleLead is how far past the caller's receipt deadline the stub ends
// the helper's exchange: the shell releases the helper at deadline minus the
// exchange bound plus this lead, so the helper's publish decision, which comes
// when its exchange ends, falls at least this far after the deadline however fast
// or slow the helper starts. That is what makes the publish straddle the cleanup.
// The lead has to stay well under probeStraddleExchange, so that the release
// still leaves a real startup budget for the handshake to measure, and above the
// 20 ms the stub waits past the deadline before it ends the caller's receipt wait,
// so that wait still finds the producer mid-exchange.
const probeStraddleLead = 300 * time.Millisecond

// lateProbeDispatch records the catalog queries a stub pane backend dispatched,
// and keeps their helper processes reachable so a test can wait for the ones
// that start around the caller's deadline.
type lateProbeDispatch struct {
	// startOffset names when the stubbed pane's shell starts the helper,
	// relative to the caller's receipt deadline (positive starts it past the
	// window, where the helper must refuse before it queries anything).
	startOffset time.Duration
	// straddle runs the handshake instead of a fixed offset. The stub releases
	// the helper probeStraddleLead past the instant its exchange bound would end
	// the exchange at the caller's deadline, waits until the worker fixture
	// records the harness query, then ends the receipt wait on the real deadline
	// and requires the receipt and its partial file to be absent. The caller's
	// cleanup therefore lands while the exchange is still open, and the helper's
	// publish decision can only come after it.
	straddle bool
	// startupDelay is what the stubbed pane's shell costs before it begins the
	// helper. The straddle case runs it once at zero and once at the delay a
	// release trial measured, which is the span the committed test assumed.
	startupDelay time.Duration
	// queryDir is the worker context whose fixture records the harness query the
	// straddle handshake waits for.
	queryDir string
	late     bool
	leftover bool
	mu       sync.Mutex
	requests []transport.WorkerExecRequest
	runs     []platform.RunResult
	// deadline, release, started, querySeen and exited carry the straddle
	// handshake's clock: the caller's receipt deadline, when the stub released
	// the helper, when it began the process, when the fixture's query record
	// appeared, and when the helper process exited.
	deadline  time.Time
	release   time.Time
	started   time.Time
	querySeen time.Time
	waitEnded time.Time
	exited    time.Time
	helpers   sync.WaitGroup
}

func (d *lateProbeDispatch) requestAt(t *testing.T, i int) transport.WorkerExecRequest {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.requests) <= i {
		t.Fatalf("%d catalog queries were dispatched, want at least %d", len(d.requests), i+1)
	}
	return d.requests[i]
}

// straddleClock reports the handshake's clock: when the stubbed shell began the
// helper, when the fixture's query record appeared, when the caller's receipt
// wait ended (the instant its cleanup begins), when the helper process exited,
// and the run result the stub collected for it.
func (d *lateProbeDispatch) straddleClock(t *testing.T) (started, querySeen, waitEnded, exited time.Time, runs []platform.RunResult) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.runs) == 0 {
		t.Fatal("no catalog helper run was recorded")
	}
	return d.started, d.querySeen, d.waitEnded, d.exited, append([]platform.RunResult{}, d.runs...)
}

// waitForQuery blocks until the worker-context fixture records one harness query
// and returns the instant the record appeared: the first leg of the straddle
// handshake. The fixture writes the record itself once it has read the request
// line, so it is the child's own evidence that the exchange started, and the
// caller needs no assumption about how long the pane's shell and the program's
// startup take. Nothing appearing by the last instant the helper may begin its
// exchange and still be inside the caller's window fails with what the next run
// needs: the instants, the budget the release left, and the helper runs so far.
func (d *lateProbeDispatch) waitForQuery(t *testing.T, by time.Time) time.Time {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		got := grokWorkerQueries(t, d.queryDir)
		if len(got) == 1 {
			d.mu.Lock()
			seen := time.Now()
			d.querySeen = seen
			d.mu.Unlock()
			return seen
		}
		if len(got) > 1 {
			t.Fatalf("the worker context recorded %d harness queries, want the one straddling query: %+v", len(got), got)
		}
		if !time.Now().Before(by) {
			d.mu.Lock()
			runs := append([]platform.RunResult{}, d.runs...)
			deadline, release := d.deadline, d.release
			d.mu.Unlock()
			t.Fatalf("the worker context recorded no harness query by %s: the last instant the helper can begin its exchange and still be inside the caller's window (the pane's shell began the helper at %s, %s after it released it at %s, which left a startup budget of %s; the caller's deadline is %s)\nhelper runs so far: %+v",
				by.Format(time.RFC3339Nano), d.started.Format(time.RFC3339Nano),
				d.started.Sub(release).Truncate(time.Millisecond),
				release.Format(time.RFC3339Nano),
				by.Sub(d.started).Truncate(time.Millisecond),
				deadline.Format(time.RFC3339Nano), runs)
		}
		<-tick.C
	}
}

// assertReceiptFilesAbsent requires both files one receipt path can account for
// to be absent: the published receipt and the partial file whose rename a helper
// that never finished publishing leaves behind. what names the instant being
// checked, so a failure says which leg of the handshake it belongs to.
func assertReceiptFilesAbsent(t *testing.T, receipt, what string) {
	t.Helper()
	for _, name := range []string{"receipt", "partial"} {
		path := receipt
		if name == "partial" {
			path += ".part"
		}
		switch fi, err := os.Stat(path); {
		case err == nil && fi.Mode().IsRegular():
			t.Fatalf("the %s file %s exists at %s", name, path, what)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			t.Fatalf("stat %s at %s: %v", path, what, err)
		}
	}
}

// stubLateWorkerExec stands in for the legacy pane backend's receipt lifecycle
// (internal/herdr ExecWorker): the command is written into the pane's shell and
// the backend waits for the published receipt only up to the call's timeout.
// In late mode the pane's shell starts the helper at the deadline plus
// startOffset, which is the reproduced failure: the caller has already removed
// its receipt path when the helper publishes. In straddle mode the shell begins
// the helper inside the window and the stub holds the receipt wait open to the
// real deadline, ending it only once the worker fixture's query record proves the
// exchange is open, so the wait, the cleanup that follows it and the helper's
// publish decision are sequenced by observation rather than by an assumed
// startup cost; startupDelay is the cost the stub attributes to the shell, the
// only timing that mode presets. In timely mode the helper runs at once and its
// receipt is read back, as on the main path. leftover makes the stub leave the
// helper's partial file behind the way a killed helper does.
func stubLateWorkerExec(t *testing.T, workerEnv platform.Env, d *lateProbeDispatch) {
	t.Helper()
	previous := grokWorkerExec
	t.Cleanup(func() { grokWorkerExec = previous })
	grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
		runHelper := func(timeoutMs int) platform.RunResult {
			res := platform.RunExecutable(req.Argv[0], append(append([]string{}, req.Argv[1:]...), "--receipt", req.Receipt), platform.RunOptions{
				Env:       workerEnv,
				Cwd:       req.Cwd,
				TimeoutMs: timeoutMs,
			})
			d.mu.Lock()
			d.runs = append(d.runs, res)
			d.exited = time.Now()
			d.mu.Unlock()
			return res
		}
		noReceipt := transport.Reply[transport.WorkerExecResult]{
			Err: &transport.Failure{Kind: transport.FailureCommand, Message: "the worker-context program published no receipt"},
		}
		d.mu.Lock()
		d.requests = append(d.requests, req)
		d.mu.Unlock()
		if d.straddle {
			deadline, ok := probeNotAfter(t, req.Argv)
			if !ok {
				t.Fatalf("a straddling dispatch carried no caller deadline: %q", req.Argv)
			}
			bound := probeExchangeBound(t, req.Argv)
			// The helper ends its exchange bound after it starts, so releasing it
			// here puts the publish decision probeStraddleLead past the deadline
			// however fast or slow the helper starts, and leaves the rest of the
			// deadline for the helper to get started.
			release := deadline.Add(-bound + probeStraddleLead)
			d.mu.Lock()
			d.deadline, d.release = deadline, release
			d.mu.Unlock()
			// The pane's shell writes the command at the release instant, and
			// the startup cost is what it then takes to get the process going.
			<-time.After(time.Until(release))
			if delay := d.startupDelay; delay > 0 {
				<-time.After(delay)
			}
			d.mu.Lock()
			d.started = time.Now()
			d.mu.Unlock()
			// The real backend polls until its wait ends at the call's timeout,
			// the same instant the helper's own deadline falls, so the stub must
			// not be the one that cuts the helper short.
			d.helpers.Add(1)
			go func() {
				defer d.helpers.Done()
				runHelper(int(call.Timeout.Milliseconds()) + 10000)
			}()
			// Handshake leg 1: the exchange is open, proved by the harness's own
			// record, before this caller stops waiting.
			d.waitForQuery(t, deadline.Add(-probePublishMargin))
			<-time.After(time.Until(deadline.Add(20 * time.Millisecond)))
			d.mu.Lock()
			d.waitEnded = time.Now()
			d.mu.Unlock()
			// Handshake leg 2: the caller's receipt directory is still its own
			// here, and the producer had published nothing in it, in time or late.
			assertReceiptFilesAbsent(t, req.Receipt, "the instant the caller stopped waiting")
			return noReceipt
		}
		if d.late {
			deadline, ok := probeNotAfter(t, req.Argv)
			if !ok {
				deadline = time.Now().Add(call.Timeout)
			}
			d.helpers.Add(1)
			go func() {
				defer d.helpers.Done()
				<-time.After(time.Until(deadline.Add(d.startOffset)))
				runHelper(int(call.Timeout.Milliseconds()))
			}()
			<-time.After(time.Until(deadline.Add(20 * time.Millisecond)))
			return noReceipt
		}
		runHelper(int(call.Timeout.Milliseconds()))
		if d.leftover {
			if err := os.WriteFile(req.Receipt+".part", []byte(`{"exit":0}`), 0o600); err != nil {
				t.Error(err)
			}
		}
		body, err := os.ReadFile(req.Receipt)
		if err != nil {
			return noReceipt
		}
		return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Receipt: body}, Valid: true}
	}
}

// F2 of review gh565-rev-4: on the legacy transport the pane's shell is not
// stopped when the caller stops waiting, so a shell that starts the catalog
// helper later than the whole receipt window lets the helper publish after the
// launcher removed its receipt path, and nothing removes it afterwards. The
// dispatched helper carries the caller's deadline and publishes nothing past
// it, so a late helper leaves neither a receipt nor a partial file in the
// session directory; a helper that publishes in time still answers, and a
// later launch is unaffected.
func TestGrokWorkerCatalogLateReceiptLeavesNothing(t *testing.T) {
	reply := grokReply(t, [][2]any{{"custom/x", []string{"high"}}})
	warn := grokPreflightWarningLine("custom/x", "xhigh", []string{"high"})
	launcherEnv := platform.Env{"SOHO_MODELS_TIMEOUT": "1"}
	straddleEnv := platform.Env{"SOHO_MODELS_TIMEOUT": strconv.Itoa(int(probeStraddleExchange / time.Second))}
	workerFixture := func(t *testing.T, launcherEnv platform.Env, kind string, exit int) (platform.Env, string, string) {
		t.Helper()
		root := t.TempDir()
		workerDir := grokWorkerFixtureDir(t, root)
		cwd := filepath.Join(root, "work")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		return grokWorkerEnv(t, launcherEnv, workerDir, kind, reply, exit), cwd, workerDir
	}

	t.Run("a helper started after the window closed publishes nothing", func(t *testing.T) {
		workerEnv, cwd, workerDir := workerFixture(t, launcherEnv, "answer", 0)
		sd := t.TempDir()
		d := &lateProbeDispatch{late: true, startOffset: 80 * time.Millisecond}
		stubLateWorkerExec(t, workerEnv, d)
		before := time.Now()
		out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, launcherEnv, "", nil, "")
		d.helpers.Wait()
		if !out.Run || out.Code != 1 || out.Reply != "" || out.TimedOut {
			t.Fatalf("outcome=%+v, want an inconclusive probe that ran", out)
		}
		if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != "" {
			t.Fatalf("a launch with no receipt warned: %q", got)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("a late helper left %v behind in the session directory %s", left, sd)
		}
		// The answer could no longer be read, so the late helper ran no query
		// at all.
		if got := workerProbeCalls(t, workerDir); len(got) != 0 {
			t.Fatalf("a helper started past the deadline still queried the harness: %+v", got)
		}
		req := d.requestAt(t, 0)
		deadline, ok := probeNotAfter(t, req.Argv)
		if !ok {
			t.Fatalf("the dispatched argv named no caller deadline: %q", req.Argv)
		}
		if skew := deadline.Sub(before); skew < req.Timeout-time.Second || skew > req.Timeout+time.Second {
			t.Fatalf("the caller deadline is %s after the request, want the %s receipt window", skew, req.Timeout)
		}
	})

	// The straddling publish, proven by handshake instead of by an assumed
	// startup cost: the harness's own record shows the exchange was open while
	// this caller still waited, the caller's cleanup then lands on the real
	// deadline with the receipt and its partial file both absent, and the
	// helper's publish decision can only come after it, because the helper was
	// released late enough that its own exchange bound ends past the deadline it
	// carries. The case runs at two startup costs: none, and the 700 ms release
	// trial t19pn measured, which is more than the 600 ms margin this test had
	// assumed and the reason it reported zero harness queries.
	for _, startup := range []struct {
		name  string
		delay time.Duration
	}{
		{"an ordinary process startup", 0},
		{"a 700ms process startup", 700 * time.Millisecond},
	} {
		t.Run("a publish that straddles the caller's cleanup is skipped with "+startup.name, func(t *testing.T) {
			workerEnv, cwd, workerDir := workerFixture(t, straddleEnv, "hang", 0)
			sd := t.TempDir()
			d := &lateProbeDispatch{straddle: true, startupDelay: startup.delay, queryDir: workerDir}
			stubLateWorkerExec(t, workerEnv, d)
			out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, straddleEnv, "", nil, "")
			d.helpers.Wait()
			if !out.Run || out.Code != 1 || out.Reply != "" {
				t.Fatalf("outcome=%+v, want an inconclusive probe that ran", out)
			}
			if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != "" {
				t.Fatalf("a launch with no receipt warned: %q", got)
			}
			// Handshake leg 1: one harness query, recorded by the fixture itself.
			queries := workerProbeCalls(t, workerDir)
			if len(queries) != 1 {
				t.Fatalf("worker-context harness queries=%d, want the one straddling query (helper runs %+v)", len(queries), d.runs)
			}
			started, querySeen, waitEnded, exited, runs := d.straddleClock(t)
			d.mu.Lock()
			deadline, release := d.deadline, d.release
			d.mu.Unlock()
			// Every ordering below compares instants the handshake observed. A
			// zero time is before any deadline, so a case whose query wait was
			// skipped would pass the comparisons vacuously: name the missing
			// observation instead.
			if started.IsZero() || querySeen.IsZero() || waitEnded.IsZero() || exited.IsZero() {
				t.Fatalf("the straddle handshake did not observe every instant it orders (shell began %s, harness query %s, caller wait ended %s, helper exited %s)",
					started.Format(time.RFC3339Nano), querySeen.Format(time.RFC3339Nano),
					waitEnded.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano))
			}
			// The variant's own claim: the pane's shell paid the delay this case
			// declares, or it silently runs as a copy of the ordinary one. The
			// delay is the shell's cost, taken before the helper process exists;
			// the helper's own startup is the harness query minus the begin
			// instant, measured in the log line below.
			if paid := started.Sub(release); paid < startup.delay {
				t.Fatalf("the %q case let the shell begin the helper %s after the release instant %s, under the %s delay it declares",
					startup.name, paid.Truncate(time.Millisecond), release.Format(time.RFC3339Nano), startup.delay)
			}
			if !querySeen.Before(deadline) {
				t.Fatalf("the harness recorded its query at %s, at or past the caller's deadline %s: the exchange opened only after the caller had stopped waiting, so this run never straddled the cleanup", querySeen.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano))
			}
			// The producer was cut off by its own exchange bound, which the
			// release put past the deadline it carries: exit 2 is its deadline
			// code, so the publish decision was made after the cleanup.
			if runs[0].Status == nil || *runs[0].Status != 2 {
				t.Fatalf("the straddling helper reported %+v, want exit 2, the code for a deadline that ended its exchange", runs[0])
			}
			// Handshake legs 1 to 3, in order: query start, caller cleanup,
			// producer completion.
			if !querySeen.Before(waitEnded) || !waitEnded.Before(exited) {
				t.Fatalf("the handshake did not establish query start %s, then caller cleanup %s, then producer completion %s (release %s, deadline %s, helper runs %+v)",
					querySeen.Format(time.RFC3339Nano), waitEnded.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano),
					release.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano), runs)
			}
			t.Logf("measured shell delay %s, measured helper process startup %s (released %s, helper began %s, harness query %s, caller wait ended %s, helper exited %s)",
				started.Sub(release).Truncate(time.Millisecond), querySeen.Sub(started).Truncate(time.Millisecond),
				release.Format("15:04:05.000"),
				started.Format("15:04:05.000"), querySeen.Format("15:04:05.000"),
				waitEnded.Format("15:04:05.000"), exited.Format("15:04:05.000"))
			// The helper was ended by its own bound, past the deadline it
			// carries, so it published nothing: neither the receipt nor the
			// partial file, at that instant or later.
			assertReceiptFilesAbsent(t, d.requestAt(t, 0).Receipt, "the moment the helper exited")
			if !exited.After(deadline.Add(probePublishMargin)) {
				t.Fatalf("the helper exited at %s, not past %s, the caller's deadline %s plus the %s publish margin: its publish decision could still have landed inside the caller's window (released %s, exchange bound %s)",
					exited.Format(time.RFC3339Nano), deadline.Add(probePublishMargin).Format(time.RFC3339Nano),
					deadline.Format(time.RFC3339Nano), probePublishMargin,
					release.Format(time.RFC3339Nano), probeStraddleExchange)
			}
			if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
				t.Fatalf("a publish straddling cleanup left %v behind in the session directory %s (caller wait ended %s, helper exited %s)", left, sd,
					waitEnded.Format(time.RFC3339Nano), exited.Format(time.RFC3339Nano))
			}
		})
	}

	t.Run("a helper that publishes in time still answers, and leaves nothing", func(t *testing.T) {
		workerEnv, cwd, _ := workerFixture(t, launcherEnv, "answer", 0)
		sd := t.TempDir()
		d := &lateProbeDispatch{leftover: true}
		stubLateWorkerExec(t, workerEnv, d)
		out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, launcherEnv, "", nil, "")
		if !out.Run || out.Code != 0 || !strings.Contains(out.Reply, "custom/x") {
			t.Fatalf("outcome=%+v, want the on-time receipt consumed", out)
		}
		if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != strings.TrimSuffix(strings.TrimPrefix(warn, "soho: warning: "), "\n") {
			t.Fatalf("warning=%q, want %q", got, warn)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("the caller left %v behind in the session directory %s", left, sd)
		}
	})

	t.Run("the leftover scan finds a file inside a private directory", func(t *testing.T) {
		// The scan's own claim: a receipt that survived cleanup hides inside
		// the private directory, and a flat ReadDir of the session directory
		// would report the run clean. The walk must name both levels.
		sd := t.TempDir()
		dir := filepath.Join(sd, "grok-catalog-9-9-9")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "receipt.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 2 {
			t.Fatalf("leftovers=%v, want the private directory and the receipt inside it", left)
		}
	})

	t.Run("two concurrent late launches leave nothing for the next one", func(t *testing.T) {
		// The clock is frozen while both launches read it, so the two receipt
		// names can only differ by the per-process sequence: with the real clock
		// the two reads usually land on different ticks and a name that dropped
		// the sequence would pass by luck.
		actualNow := platform.Now
		fixed := time.Now()
		platform.Now = func() time.Time { return fixed }
		workerEnv, cwd, _ := workerFixture(t, launcherEnv, "answer", 0)
		sd := t.TempDir()
		d := &lateProbeDispatch{late: true, startOffset: 80 * time.Millisecond}
		stubLateWorkerExec(t, workerEnv, d)
		var both sync.WaitGroup
		codes := make([]int, 2)
		for i := range codes {
			both.Add(1)
			go func(i int) {
				defer both.Done()
				out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, launcherEnv, "", nil, "")
				codes[i] = out.Code
			}(i)
		}
		both.Wait()
		platform.Now = actualNow
		t.Cleanup(func() { platform.Now = actualNow })
		d.helpers.Wait()
		for i, code := range codes {
			if code != 1 {
				t.Fatalf("launch %d outcome code=%d, want the inconclusive code", i, code)
			}
		}
		d.mu.Lock()
		if len(d.requests) != 2 || d.requests[0].Receipt == d.requests[1].Receipt {
			t.Fatalf("the two launches shared a receipt path: %q", d.requests)
		}
		d.mu.Unlock()
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("two late helpers left %v behind in the session directory %s", left, sd)
		}
		// The next launch reads its own receipt: nothing a late helper left
		// behind answers for it, and nothing of its own was refused.
		d2 := &lateProbeDispatch{}
		stubLateWorkerExec(t, workerEnv, d2)
		out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, launcherEnv, "", nil, "")
		if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got == "" {
			t.Fatalf("the launch after two late ones did not warn: outcome=%+v", out)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("%v left behind after the on-time launch", left)
		}
	})
}

// F4 of review gh565-rev-10: the native Core path reports the run in hc exec's own
// record, so it needs no receipt file and must not depend on a writable session
// directory. The dispatch carries no receipt path, the answer still comes from
// stdout, and a session directory that cannot hold a directory still runs the
// query and warns. The legacy pane path keeps its private receipt directory.
func TestGrokWorkerCatalogCoreNeedsNoReceiptDirectory(t *testing.T) {
	warn := grokPreflightWarningLine("custom/x", "xhigh", []string{"high"})
	reply := grokReply(t, [][2]any{{"custom/x", []string{"high"}}})
	launcherEnv := platform.Env{"SOHO_MODELS_TIMEOUT": "1"}
	cwd := t.TempDir()

	// The hc shape of a reply: hc exec reports the program's own exit code and its
	// stdout in one record, and the request's Receipt is never read.
	coreRun := func(t *testing.T, sd string) (kinds.GrokCatalogOutcome, transport.WorkerExecRequest) {
		t.Helper()
		var got transport.WorkerExecRequest
		previous := grokWorkerExec
		t.Cleanup(func() { grokWorkerExec = previous })
		grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, _ transport.Call) transport.Reply[transport.WorkerExecResult] {
			got = req
			code := 0
			return transport.Reply[transport.WorkerExecResult]{
				Value: transport.WorkerExecResult{Status: &code, Stdout: reply},
				Valid: true,
			}
		}
		return grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "", true, cwd, sd, launcherEnv, "", nil, ""), got
	}

	t.Run("the Core dispatch names no receipt and touches no file", func(t *testing.T) {
		sd := t.TempDir()
		out, req := coreRun(t, sd)
		if req.Receipt != "" {
			t.Fatalf("the Core dispatch named a receipt path %q, where no backend reads one", req.Receipt)
		}
		if _, ok := probeNotAfter(t, req.Argv); !ok {
			t.Fatalf("the Core dispatch carried no caller deadline: %q", req.Argv)
		}
		if !out.Run || out.Code != 0 || !strings.Contains(out.Reply, "custom/x") {
			t.Fatalf("outcome=%+v, want the stdout answer", out)
		}
		if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got != strings.TrimSuffix(strings.TrimPrefix(warn, "soho: warning: "), "\n") {
			t.Fatalf("warning=%q, want %q", got, warn)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("the Core probe touched the session directory: %v", left)
		}
		if entries, err := os.ReadDir(sd); err != nil || len(entries) != 0 {
			t.Fatalf("the Core probe left %d entries in the session directory (err %v), want none", len(entries), err)
		}
	})

	t.Run("a session directory that cannot hold a directory still answers on Core", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("a read-only directory mode does not deny file creation on Windows")
		}
		sd := t.TempDir()
		if err := os.Chmod(sd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
		if f, err := os.MkdirTemp(sd, "probe"); err == nil {
			_ = os.RemoveAll(f)
			t.Skip("this user can still create directories in a 0500 directory")
		}
		out, req := coreRun(t, sd)
		if req.Receipt != "" {
			t.Fatalf("the Core dispatch named a receipt path %q on a read-only session directory", req.Receipt)
		}
		if !out.Run || out.Code != 0 || !strings.Contains(out.Reply, "custom/x") {
			t.Fatalf("outcome=%+v, want the query to run without a writable session directory", out)
		}
		if got := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out); got == "" {
			t.Fatalf("a Core probe over a read-only session directory stayed quiet: outcome=%+v", out)
		}
	})

	t.Run("the legacy pane dispatch still creates and reaps its private directory", func(t *testing.T) {
		root := t.TempDir()
		workerDir := grokWorkerFixtureDir(t, root)
		workerCwd := filepath.Join(root, "work")
		if err := os.MkdirAll(workerCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		workerEnv := grokWorkerEnv(t, launcherEnv, workerDir, "answer", reply, 0)
		sd := t.TempDir()
		d := &lateProbeDispatch{leftover: true}
		stubLateWorkerExec(t, workerEnv, d)
		out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, workerCwd, sd, launcherEnv, "", nil, "")
		if !out.Run || out.Code != 0 {
			t.Fatalf("outcome=%+v, want the pane path to read its receipt", out)
		}
		req := d.requestAt(t, 0)
		if req.Receipt == "" || filepath.Base(req.Receipt) != "receipt.json" || !strings.HasPrefix(filepath.Base(filepath.Dir(req.Receipt)), "grok-catalog-") {
			t.Fatalf("the pane dispatch lost its private receipt layout: %q", req.Receipt)
		}
		if left := grokCatalogLeftovers(t, sd); len(left) != 0 {
			t.Fatalf("the pane path left %v behind", left)
		}
	})

	t.Run("a pane path whose directory cannot be created stays inconclusive", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("a read-only directory mode does not deny file creation on Windows")
		}
		sd := t.TempDir()
		if err := os.Chmod(sd, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
		if probe, err := os.MkdirTemp(sd, "probe"); err == nil {
			_ = os.RemoveAll(probe)
			t.Skip("this user can still create directories in a 0500 directory")
		}
		var dispatched bool
		previous := grokWorkerExec
		t.Cleanup(func() { grokWorkerExec = previous })
		grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, _ transport.WorkerExecRequest, _ transport.Call) transport.Reply[transport.WorkerExecResult] {
			dispatched = true
			return transport.Reply[transport.WorkerExecResult]{}
		}
		out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "p2", true, cwd, sd, launcherEnv, "", nil, "")
		if dispatched || out.Run || out.Reply != "" {
			t.Fatalf("outcome=%+v dispatched=%t, want an inconclusive probe with nothing dispatched", out, dispatched)
		}
	})
}

type backendWithWorkerExec struct {
	transport.Transport
}

func (backendWithWorkerExec) ExecWorker(context.Context, transport.WorkerExecRequest, transport.Call) transport.Reply[transport.WorkerExecResult] {
	panic("the dispatch reached a backend with no round trip stubbed")
}

// The two-installs failure the host reproduced: the caller's PATH and the Core's
// PATH hold different Grok programs under one name, and only the caller's is the
// one the worker launch runs. The query names the resolved worker executable, so
// the warning follows the worker's install in both directions, and the harness's
// own record says which install answered. The last row leaves the executable
// unresolved: the Core's PATH then decides, which is the mismatch this fix
// removes.
func TestGrokWorkerCatalogNamesWorkerExe(t *testing.T) {
	wantWarn := strings.TrimSuffix(strings.TrimPrefix(grokPreflightWarningLine("custom/x", "xhigh", []string{"high"}), "soho: warning: "), "\n")
	menu := func(levels ...string) [][2]any { return [][2]any{{"custom/x", levels}} }
	for _, tc := range []struct {
		name         string
		resolves     bool
		workerLevels []string
		coreLevels   []string
		warns        bool
	}{
		// The worker's install accepts xhigh while the Core's PATH install
		// excludes it: the named executable answers and nothing warns.
		{name: "worker-install-lists", resolves: true, workerLevels: []string{"xhigh", "high"}, coreLevels: []string{"high"}},
		// The other crossed pair: the worker's install excludes xhigh while the
		// Core's PATH install accepts it; the warning must fire.
		{name: "worker-install-excludes", resolves: true, workerLevels: []string{"high"}, coreLevels: []string{"xhigh", "high"}, warns: true},
		// No resolved executable: the context's PATH decides, which is the
		// pre-fix behavior the two rows above disprove.
		{name: "unresolved-falls-back-to-core-path", workerLevels: []string{"xhigh", "high"}, coreLevels: []string{"high"}, warns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			// The install the worker context's PATH selects, and answers for by
			// default: its reply is the core install's menu.
			coreDir := grokWorkerFixtureDir(t, root)
			env := grokWorkerEnv(t, platform.Env{}, coreDir, "answer", grokReply(t, menu(tc.coreLevels...)), 0)
			// The install this spawn resolved for the worker: the same fixture
			// binary under its own directory, answering with its own menu.
			workerDir := filepath.Join(root, "worker-bin")
			if err := os.MkdirAll(workerDir, 0o700); err != nil {
				t.Fatal(err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			workerExe := filepath.Join(workerDir, "grok")
			if runtime.GOOS == "windows" {
				workerExe += ".exe"
				data, err := os.ReadFile(self)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(workerExe, data, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Link(self, workerExe); err != nil {
				t.Fatal(err)
			}
			env[grokWorkerFixtureReplyExeDirEnv] = workerDir
			env[grokWorkerFixtureReplyForExeEnv] = grokReply(t, menu(tc.workerLevels...))
			named := ""
			if tc.resolves {
				named = workerExe
			}
			previous := grokWorkerExec
			t.Cleanup(func() { grokWorkerExec = previous })
			var got transport.WorkerExecRequest
			grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
				got = req
				run := platform.RunExecutable(req.Argv[0], req.Argv[1:], platform.RunOptions{
					Env: env, Cwd: req.Cwd, TimeoutMs: int(call.Timeout.Milliseconds()),
				})
				return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Status: run.Status, Stdout: run.Stdout, TimedOut: run.TimedOut, NotFound: run.NotFound}, Valid: true}
			}
			out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "", true, t.TempDir(), t.TempDir(), platform.Env{}, "", nil, named)
			warn := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out)
			if tc.warns && warn != wantWarn {
				t.Fatalf("warning=%q, want the worker menu's line (outcome %+v)", warn, out)
			}
			if !tc.warns && warn != "" {
				t.Fatalf("unexpected warning %q (outcome %+v)", warn, out)
			}
			joined := strings.Join(got.Argv, " ")
			if tc.resolves {
				if !strings.HasSuffix(joined, " --grok "+workerExe) {
					t.Fatalf("dispatched argv=%q, want the resolved harness named", got.Argv)
				}
			} else if strings.Contains(joined, " --grok ") {
				t.Fatalf("an unresolved spawn named a harness: %q", got.Argv)
			}
			probes := workerProbeCalls(t, coreDir)
			if len(probes) != 1 {
				t.Fatalf("worker-context harness queries=%d, want exactly one: %v", len(probes), probes)
			}
			if probes[0].OwnProfile != tc.resolves {
				t.Fatalf("answered with the worker install's own reply=%t, want %t: %+v", probes[0].OwnProfile, tc.resolves, probes[0])
			}
		})
	}
}

// The removal-list failure in both directions, with the real worker-environment
// helper in the child chain: the dispatched program is run for real in the
// worker context's environment, so the wrap (or its absence) decides which Grok
// profile the harness answered for, and the harness's own record says so. The
// worker context has one profile while GROK_HOME is set and a different one once
// it is removed, and the rows reverse which of the two excludes the requested
// level. Each row states the warnings the case must show.
func TestGrokWorkerCatalogEnvDropUsesWorkerProfile(t *testing.T) {
	if !platform.WorkerEnvExecSupported() {
		t.Skip("the worker environment helper is available only on macOS and Linux")
	}
	const keeper = "DROP_KEEPER"
	// coreRows is the menu of the profile the context has before any removal
	// (GROK_HOME set); workerRows is the menu after GROK_HOME is removed.
	coreRows := [][2]any{{"custom/x", []string{"xhigh", "high"}}}
	workerRows := [][2]any{{"custom/x", []string{"high"}}}
	for _, tc := range []struct {
		name    string
		envDrop []string
		// filteredRows is the menu the worker actually gets, coreRows the menu
		// the unfiltered context would answer with: the two rows below reverse
		// which one excludes xhigh, so a probe that read the wrong one would
		// warn in the opposite way from the expected outcome.
		filteredRows [][2]any
		coreRows     [][2]any
		warns        bool
		// dropsPath names a row that removes PATH: the spawn then hands the
		// query the absolute harness it resolved, so the query runs the worker's
		// own executable and the harness's record must show PATH gone.
		dropsPath bool
	}{
		// The worker's filtered menu accepts xhigh while the unfiltered profile
		// excludes it: the removed name decides, and nothing warns.
		{name: "drop-worker-lists", envDrop: []string{"GROK_HOME"}, filteredRows: [][2]any{{"custom/x", []string{"xhigh", "high"}}}, coreRows: workerRows},
		// The worker's filtered menu excludes xhigh while the unfiltered profile
		// accepts it: the warning must fire.
		{name: "drop-caller-lists", envDrop: []string{"GROK_HOME"}, filteredRows: workerRows, coreRows: coreRows, warns: true},
		// Controls without a removal list: the context's own profile decides.
		{name: "keep-worker-lists", filteredRows: coreRows, coreRows: coreRows},
		{name: "keep-caller-lists", filteredRows: workerRows, coreRows: workerRows, warns: true},
		// PATH removed: the worker still runs the harness the spawn resolved
		// before the removal, so the query runs that same executable and the
		// warning follows its menu, in both directions.
		{name: "drop-path-worker-lists", envDrop: []string{"PATH"}, filteredRows: coreRows, coreRows: coreRows, dropsPath: true},
		{name: "drop-path-caller-lists", envDrop: []string{"PATH"}, filteredRows: workerRows, coreRows: workerRows, warns: true, dropsPath: true},
		// PATH and the Grok home removed together: the removal list decides the
		// profile and the resolved harness still answers.
		{name: "drop-path-and-grok-home", envDrop: []string{"PATH", "GROK_HOME"}, filteredRows: workerRows, coreRows: coreRows, warns: true, dropsPath: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerDir := grokWorkerFixtureDir(t, t.TempDir())
			base := platform.Env{
				"HOME": workerDir, "USERPROFILE": workerDir, "TMPDIR": workerDir,
				"XDG_CONFIG_HOME": workerDir, "PATH": workerDir,
			}
			worker := grokWorkerEnv(t, base, workerDir, "answer", grokReply(t, tc.coreRows), 0)
			// The profile of a worker whose Grok home was removed.
			worker[grokWorkerFixtureReplyWithoutEnv] = grokReply(t, tc.filteredRows)
			worker["GROK_HOME"] = filepath.Join(workerDir, "grok-home")
			worker[grokWorkerFixtureKeeperEnv] = "kept verbatim"
			previous := grokWorkerExec
			t.Cleanup(func() { grokWorkerExec = previous })
			var got transport.WorkerExecRequest
			grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
				got = req
				run := platform.RunExecutable(req.Argv[0], req.Argv[1:], platform.RunOptions{
					Env:       worker,
					Cwd:       req.Cwd,
					TimeoutMs: int(call.Timeout.Milliseconds()),
				})
				if run.Status == nil || *run.Status != 0 {
					return transport.Reply[transport.WorkerExecResult]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "the worker-context program failed"}}
				}
				if req.Receipt != "" {
					t.Fatalf("Core unexpectedly requested a receipt: %q", req.Receipt)
				}
				return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Status: run.Status, Stdout: run.Stdout, TimedOut: run.TimedOut, NotFound: run.NotFound}, Valid: true}
			}
			cwd := t.TempDir()
			// What the spawn's preflight resolves before any removal applies:
			// the harness the worker itself will run, by absolute path. The
			// native spawn records it with and without a removal list, so every
			// row hands the probe this executable.
			grokProgram := filepath.Join(workerDir, "grok")
			out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "", true, cwd, t.TempDir(), platform.Env{}, "", tc.envDrop, grokProgram)
			warn := kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out)
			wantWarn := strings.TrimSuffix(strings.TrimPrefix(grokPreflightWarningLine("custom/x", "xhigh", []string{"high"}), "soho: warning: "), "\n")
			if tc.warns && warn != wantWarn {
				t.Fatalf("warning=%q, want the filtered menu's line (outcome %+v)", warn, out)
			}
			if !tc.warns && warn != "" {
				t.Fatalf("unexpected warning %q (outcome %+v)", warn, out)
			}
			// The child chain the case depends on: the wrap is present exactly
			// when the spawn has names to remove, and it carries the removal
			// names, the delimiter and the unchanged probe argv after them.
			wrapped := len(got.Argv) > 1 && got.Argv[1] == platform.WorkerEnvExecMode
			if wrapped != (len(tc.envDrop) != 0) {
				t.Fatalf("dispatched argv=%q, wrap=%t, want wrap=%t", got.Argv, wrapped, len(tc.envDrop) != 0)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			probe := got.Argv
			if wrapped {
				wantHead := append([]string{self, platform.WorkerEnvExecMode}, tc.envDrop...)
				if strings.Join(got.Argv[:len(wantHead)], "\x00") != strings.Join(wantHead, "\x00") || got.Argv[len(wantHead)] != "--" {
					t.Fatalf("wrap=%q, want the helper first with the removal names before the delimiter", got.Argv[:len(wantHead)+1])
				}
				probe = got.Argv[len(wantHead)+1:]
			}
			if probe[0] != self || probe[1] != kinds.GrokCatalogProbeMode {
				t.Fatalf("probe argv=%q, want the same executable in the private probe mode", probe)
			}
			// The query carries the absolute harness the spawn resolved, with and
			// without a wrap, so neither another program on the core's PATH nor a
			// removed PATH can divert it to another executable.
			joined := strings.Join(probe, " ")
			if !strings.HasSuffix(joined, " --grok "+grokProgram) {
				t.Fatalf("probe argv=%q, want the resolved harness %q named at the end", probe, grokProgram)
			}
			// The harness's own record: which profile it answered for, and the
			// unrelated variable the filter had to leave alone.
			probes := workerProbeCalls(t, workerDir)
			if len(probes) != 1 {
				t.Fatalf("worker-context harness queries=%d, want exactly one", len(probes))
			}
			if probes[0].GrokHome != (len(tc.envDrop) == 0 || !slices.Contains(tc.envDrop, "GROK_HOME")) {
				t.Fatalf("harness answered with GROK_HOME=%t, want %t: %+v", probes[0].GrokHome, !slices.Contains(tc.envDrop, "GROK_HOME"), probes[0])
			}
			if probes[0].Keeper != "kept verbatim" {
				t.Fatalf("unrelated variable after the filter=%q: %+v", probes[0].Keeper, probes[0])
			}
			wantPath := workerDir
			if tc.dropsPath {
				// PATH is gone from the child's environment, and the query still
				// reached the harness: the named absolute path carried it there.
				wantPath = ""
			}
			if probes[0].Path != wantPath {
				t.Fatalf("PATH after the filter=%q, want %q", probes[0].Path, wantPath)
			}
		})
	}
}

// The public consumer on native Core with an environment removal list: the
// catalog query that reaches `hc exec` is wrapped in the worker-environment
// helper with this spawn's removal names, the probe argv travels after the
// delimiter unchanged, the warning follows the menu the wrapped query answers
// with, and the worker's own launch keeps the requested model and effort on top
// of the removal wrap it already had. Each row names the removal list, the menu
// the query answers with and the warnings the case must show.
func TestSpawnHcGrokEffortPreflightEnvDrop(t *testing.T) {
	if !platform.WorkerEnvExecSupported() {
		t.Skip("the worker environment helper is available only on macOS and Linux")
	}
	for _, tc := range []struct {
		name    string
		envDrop []string
		levels  []string
		warns   bool
	}{
		// Removal on, the worker's filtered menu accepts the level: the false
		// alarm from the core's own menu must not appear.
		{name: "drop-worker-lists", envDrop: []string{"DROP_GROK_HOME"}, levels: []string{"xhigh", "high"}},
		// Removal on, the worker's filtered menu excludes it: warn once.
		{name: "drop-caller-lists", envDrop: []string{"DROP_GROK_HOME"}, levels: []string{"high"}, warns: true},
		// Controls with no removal list: the core's menu is the worker's menu.
		{name: "keep-worker-lists", levels: []string{"xhigh", "high"}},
		{name: "keep-caller-lists", levels: []string{"high"}, warns: true},
		// PATH removed: the spawn stays admissible, and the query carries the
		// absolute harness the worker will run, so the removal cannot divert it.
		// Both directions of the menu decide the warning as everywhere else.
		{name: "drop-path-worker-lists", envDrop: []string{"PATH"}, levels: []string{"xhigh", "high"}},
		{name: "drop-path-caller-lists", envDrop: []string{"PATH"}, levels: []string{"high"}, warns: true},
		{name: "drop-path-and-grok-home", envDrop: []string{"PATH", "DROP_GROK_HOME"}, levels: []string{"high"}, warns: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, _, env, ctx := hcSpawnFixture(t, "implementer", "grok")
			env["SOHO_MODELS_TIMEOUT"] = "3"
			agent, err := filepath.Abs(filepath.Join(bin, "grok"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(map[string]any{
				"code":   0,
				"stdout": base64.StdEncoding.EncodeToString([]byte(grokReply(t, [][2]any{{"grok-4.6", []string{"xhigh", "high"}}, {"custom/x", tc.levels}}) + "\n")),
			})
			if err != nil {
				t.Fatal(err)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")},
				fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: string(body) + "\n"},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			callerGrokListing(t, bin, "grok-4.6", "custom/x")
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			args := []string{"implementer", "--model", "custom/x", "--effort", "xhigh", "--fresh"}
			for _, name := range tc.envDrop {
				args = append(args, "--env-drop", name)
			}
			out, stderr, calls := spawnHcWithConn(t, bin, args, ctx, env, cwd, conn)
			warnLine := grokPreflightWarningLine("custom/x", "xhigh", tc.levels)
			wantWarnings := 0
			if tc.warns {
				wantWarnings = 1
			}
			if got := strings.Count(stderr.String(), warnLine); got != wantWarnings {
				t.Fatalf("warning lines=%d, want %d: stderr=%q", got, wantWarnings, stderr.String())
			}
			if !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
				t.Fatalf("unexpected spawn result: %s", out.String())
			}
			if got := callerProbeCalls(t, bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile: %v", got)
			}
			var exec []string
			for _, call := range calls {
				if len(call.Argv) > 0 && call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
					exec = call.Argv
				}
			}
			if exec == nil {
				t.Fatalf("no hc exec call in %v", calls)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			joined := "\x00" + strings.Join(exec, "\x00") + "\x00"
			probe := "\x00" + self + "\x00" + kinds.GrokCatalogProbeMode + "\x00--cwd\x00" + cwd + "\x00--timeout-ms\x003000"
			at := slices.Index(exec, "--not-after")
			if at < 0 || at+1 >= len(exec) {
				t.Fatalf("catalog query missing publication deadline: %q", exec)
			}
			deadline, err := strconv.ParseInt(exec[at+1], 10, 64)
			if err != nil || deadline <= 0 {
				t.Fatalf("invalid publication deadline in query: %q", exec)
			}
			probe += "\x00--not-after\x00" + exec[at+1]
			// The query names the absolute harness this spawn resolved from the
			// caller's environment, in every case: the core's own PATH can hold a
			// different program under the same name, and the worker runs the
			// caller's resolution. Only a removal list adds the environment wrap.
			wantProbe := probe + "\x00--grok\x00" + agent + "\x00"
			if len(tc.envDrop) == 0 {
				if !strings.Contains(joined, "\x00--\x00"+strings.TrimPrefix(wantProbe, "\x00")) {
					t.Fatalf("exec argv=%q, want the probe argv after the delimiter with no wrap", exec)
				}
				if strings.Contains(joined, "\x00"+platform.WorkerEnvExecMode+"\x00") {
					t.Fatalf("an unfiltered spawn wrapped the catalog query: %q", exec)
				}
			} else {
				// The wrapped query names the same absolute harness: the same
				// executable the worker launch below runs, so a removed PATH
				// cannot divert the query to another harness.
				wantWrap := "\x00--\x00" + self + "\x00" + platform.WorkerEnvExecMode + "\x00" +
					strings.Join(tc.envDrop, "\x00") + "\x00--" + wantProbe
				if !strings.Contains(joined, wantWrap) {
					t.Fatalf("exec argv=%q, want the removal wrap before the probe argv %q", exec, wantWrap)
				}
			}
			// The worker's own launch is untouched by the probe's wrap: the
			// removal helper (when asked for) still fronts the worker chain and
			// the agent executable, and the requested model and effort survive.
			argv := hcRunArgv(t, conn)
			res := core.ResolveRoleSettings("implementer", ctx, env, cwd, core.RoleFlags{Model: "custom/x", Effort: "xhigh"})
			want := strings.Join(hcAgentArgs(t, "implementer", res, ctx, env, cwd), "\x00")
			runJoined := "\x00" + strings.Join(argv, "\x00") + "\x00"
			if !strings.Contains(runJoined, "\x00"+want+"\x00") {
				t.Fatalf("terminal.run argv=%q, want the herdr-path args %q", argv, want)
			}
			helperAt := slices.Index(argv, platform.WorkerEnvExecMode)
			agentAt := slices.Index(argv, agent)
			if len(tc.envDrop) == 0 {
				if helperAt >= 0 {
					t.Fatalf("unfiltered worker launch gained a removal wrap: %q", argv)
				}
			} else {
				delimAt := 2 + len(tc.envDrop)
				if helperAt != 1 || strings.Join(argv[2:delimAt], "\x00") != strings.Join(tc.envDrop, "\x00") || argv[delimAt] != "--" || agentAt < helperAt {
					t.Fatalf("filtered worker launch=%q, want the removal helper with %s first", argv, strings.Join(tc.envDrop, ","))
				}
			}
			if agentAt < 1 || argv[agentAt-1] != "--" {
				t.Fatalf("worker launch=%q, want the agent after a delimiter", argv)
			}
		})
	}
}
func TestGrokWorkerCatalogEnvDropRemovesPath(t *testing.T) {
	if !platform.WorkerEnvExecSupported() {
		t.Skip("the worker environment helper is available only on macOS and Linux")
	}
	for _, tc := range []struct {
		name        string
		resolves    bool
		wantWarning bool
	}{
		{name: "named-harness", resolves: true, wantWarning: true},
		{name: "unresolved-harness"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerDir := grokWorkerFixtureDir(t, t.TempDir())
			base := platform.Env{
				"HOME": workerDir, "USERPROFILE": workerDir, "TMPDIR": workerDir,
				"XDG_CONFIG_HOME": workerDir, "PATH": workerDir,
			}
			worker := grokWorkerEnv(t, base, workerDir, "answer", grokReply(t, [][2]any{{"custom/x", []string{"high"}}}), 0)
			worker["GROK_HOME"] = filepath.Join(workerDir, "grok-home")
			previous := grokWorkerExec
			t.Cleanup(func() { grokWorkerExec = previous })
			var got transport.WorkerExecRequest
			var ran platform.RunResult
			grokWorkerExec = func(_ context.Context, _ transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
				got = req
				ran = platform.RunExecutable(req.Argv[0], req.Argv[1:], platform.RunOptions{
					Env: worker, Cwd: req.Cwd, TimeoutMs: int(call.Timeout.Milliseconds()),
				})
				if req.Receipt != "" {
					t.Fatalf("Core unexpectedly requested a receipt: %q", req.Receipt)
				}
				return transport.Reply[transport.WorkerExecResult]{Value: transport.WorkerExecResult{Status: ran.Status, Stdout: ran.Stdout, TimedOut: ran.TimedOut, NotFound: ran.NotFound}, Valid: true}
			}
			out := grokWorkerCatalog(transport.Services{Runtime: backendWithWorkerExec{}}, "", true, t.TempDir(), t.TempDir(), platform.Env{}, "", []string{"PATH"}, namedGrok(tc.resolves, workerDir))
			// The claim is that the removal started the query and the query itself
			// reported its answer or its missing harness. A program that never started
			// would also leave the launcher with a ran-but-inconclusive outcome, so the
			// helper's exit code and stdout is the evidence in both rows.
			if ran.NotFound || ran.TimedOut || ran.Status == nil {
				t.Fatalf("the removal helper never started: %+v (argv=%q)", ran, got.Argv)
			}
			if gotWarning := strings.Contains(strings.Join([]string{kinds.GrokEffortCatalogWarning("custom/x", "xhigh", out)}, ""), "does not list effort xhigh"); gotWarning != tc.wantWarning {
				t.Fatalf("warning=%t, want %t (receipt %+v outcome %+v)", gotWarning, tc.wantWarning, ran, out)
			}
			if !tc.resolves {
				if *ran.Status != 1 || out.Run != true || out.Code != 1 {
					t.Fatalf("helper result=%+v outcome=%+v, want the helper to report exit 1 (grok absent from the filtered PATH)", ran, out)
				}
				if ran.Stdout != "" || out.Reply != "" {
					t.Fatalf("a query with no resolvable harness reported a reply: %+v", ran)
				}
				if calls := workerProbeCalls(t, workerDir); len(calls) != 0 {
					t.Fatalf("a query whose PATH cannot resolve grok still reached the harness: %v", calls)
				}
			} else {
				if *ran.Status != 0 || out.Run != true || out.Code != 0 {
					t.Fatalf("helper result=%+v outcome=%+v, want the named harness to answer despite the removed PATH", ran, out)
				}
				calls := workerProbeCalls(t, workerDir)
				if len(calls) != 1 {
					t.Fatalf("worker-context harness queries=%d, want exactly one through the named path: %+v", len(calls), calls)
				}
				if calls[0].Path != "" {
					t.Fatalf("PATH after the filter=%q, want it gone", calls[0].Path)
				}
			}
			if got.Argv[1] != platform.WorkerEnvExecMode || got.Argv[2] != "PATH" {
				t.Fatalf("dispatched argv=%q, want the PATH removal wrap", got.Argv)
			}
			if got.Argv[0] == "" || !filepath.IsAbs(got.Argv[0]) {
				t.Fatalf("the wrapped query lost its absolute program path: %q", got.Argv[0])
			}
		})
	}
}
func namedGrok(resolves bool, workerDir string) string {
	if !resolves {
		return ""
	}
	return filepath.Join(workerDir, "grok")
}

// hcRunAssistantToken reads the assistant executable a submitted terminal.run
// would execute: the token after the worker-exit wrapper's delimiter, or the
// first argv token on a platform without the managed wrapper. An empty string
// means no terminal.run request was written, so callers can name it in their
// own failure text.
func hcRunAssistantToken(t *testing.T, conn *fakeSpawnRPCConn) string {
	t.Helper()
	runs := parseAllTerminalRunReqs(t, conn.getWritten())
	if len(runs) == 0 {
		return ""
	}
	if len(runs) != 1 {
		t.Fatalf("terminal.run requests=%d, want one: %q", len(runs), conn.getWritten())
	}
	params, ok := runs[0]["params"].(map[string]any)
	if !ok {
		t.Fatalf("terminal.run params missing: %v", runs[0])
	}
	values, ok := params["argv"].([]any)
	if !ok {
		t.Fatalf("argv not a slice: %v", params["argv"])
	}
	tokens := make([]string, 0, len(values))
	for _, value := range values {
		tokens = append(tokens, fmt.Sprint(value))
	}
	if len(tokens) == 0 {
		return ""
	}
	modeAt := slices.Index(tokens, workerexit.Mode)
	if modeAt < 0 {
		return tokens[0]
	}
	delimiter := slices.Index(tokens[modeAt:], "--")
	if delimiter < 0 || modeAt+delimiter+1 >= len(tokens) {
		t.Fatalf("worker-exit wrapper carries no delimiter before the assistant: %q", tokens)
	}
	return tokens[modeAt+delimiter+1]
}

// F1 of review gh565-rev-20 (the spawn-level handoff): the catalog query and
// the worker launch must run the same executable the caller's PATH selected.
// Two synthetic Grok installs sit in two PATH directories; the spawn selects
// the first, which is the one the catalog query names. The existing
// worker-exec seam makes that selected file disappear once the real round
// trip answers, before the spawn submits terminal.run, while the alternate
// stays usable: a backend that looked the assistant up again would open the
// alternate, so the refusal, the missing terminal-run request and the empty
// registrations are what carry the handoff. The stable row is the ordinary
// control that the selected install is the one that launches when nothing
// disappears.
func TestSpawnHcGrokSelectedExecutableVanishesBeforeStart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		vanish bool
	}{
		{name: "selected-vanishes-refuses", vanish: true},
		{name: "stable-launches-selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "implementer", "grok")
			env["SOHO_MODELS_TIMEOUT"] = "3"
			ext := ""
			if runtime.GOOS == "windows" {
				env["PATHEXT"] = ".exe"
				ext = ".exe"
			}
			selected := filepath.Join(bin, "grok"+ext)
			alt := filepath.Join(filepath.Dir(bin), "alt")
			if err := os.MkdirAll(alt, 0o700); err != nil {
				t.Fatal(err)
			}
			alternate, err := fakecli.Install(t, alt, "grok", nil)
			if err != nil {
				t.Fatal(err)
			}
			env["PATH"] = bin + string(os.PathListSeparator) + alt
			body, err := json.Marshal(map[string]any{
				"code":   0,
				"stdout": base64.StdEncoding.EncodeToString([]byte(grokReply(t, [][2]any{{"grok-4.6", []string{"xhigh", "high"}}, {"custom/x", []string{"high"}}}) + "\n")),
			})
			if err != nil {
				t.Fatal(err)
			}
			rules := append(hcFixtureRules(),
				fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "implementer", "grok", "idle")},
				fakecli.Rule{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: string(body) + "\n"},
			)
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			callerGrokListing(t, bin, "grok-4.6", "custom/x")
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			// The seam is the catalog-to-start boundary: the real round trip
			// runs, and the selected install disappears once its answer is
			// back, before the spawn submits terminal.run.
			queries := 0
			previous := grokWorkerExec
			t.Cleanup(func() { grokWorkerExec = previous })
			grokWorkerExec = func(ctx context.Context, exec transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
				rep := previous(ctx, exec, req, call)
				if rep.Valid {
					queries++
					if tc.vanish {
						_ = os.Remove(selected)
					}
				}
				return rep
			}
			exit, out, stderr, calls := spawnHcExitWithLaunch(t, bin, []string{"implementer", "--model", "custom/x", "--effort", "xhigh"}, ctx, env, cwd, conn, nil)
			// The catalog query really ran: one real hc exec round trip whose
			// argv named the install this PATH selected, and a determinate
			// answer the consumer used (the menu excludes xhigh, so the one
			// warning line proves the reply was parsed, not just dispatched).
			if queries != 1 {
				argvs := make([][]string, 0, len(calls))
				for _, call := range calls {
					argvs = append(argvs, call.Argv)
				}
				t.Fatalf("catalog queries=%d, want one (hc calls=%v)\nstderr=%q\nout=%q\nexit=%+v", queries, argvs, stderr.String(), out.String(), exit)
			}
			var exec []string
			for _, call := range calls {
				if len(call.Argv) > 0 && call.Argv[0] == "exec" && !hcAccountProbeCall(call.Argv) {
					exec = call.Argv
				}
			}
			if exec == nil {
				t.Fatalf("no hc exec call in %v", calls)
			}
			if !strings.Contains("\x00"+strings.Join(exec, "\x00")+"\x00", "\x00--grok\x00"+selected+"\x00") {
				t.Fatalf("catalog query=%q, want the selected install %s named", exec, selected)
			}
			if got := strings.Count(stderr.String(), grokPreflightWarningLine("custom/x", "xhigh", []string{"high"})); got != 1 {
				t.Fatalf("warning lines=%d, want 1: stderr=%q", got, stderr.String())
			}
			if got := callerProbeCalls(t, bin); len(got) != 0 {
				t.Fatalf("the launcher queried its own grok profile: %v", got)
			}
			if !tc.vanish {
				if exit != nil {
					t.Fatalf("unexpected exit: %+v stderr=%s", exit, stderr.String())
				}
				if !spawnJSONHasField(t, out.String(), `"pane_id": "t7"`) || !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
					t.Fatalf("unexpected spawn result: %s", out.String())
				}
				if got := hcRunAssistantToken(t, conn); got != selected {
					t.Fatalf("assistant=%q, want the selected install %s", got, selected)
				}
				return
			}
			const wantMsg = "resolved worker executable is unavailable"
			if exit == nil || exit.Code != 4 || exit.Msg != wantMsg {
				t.Fatalf("exit=%+v, want exit 4 with %q; the launch went to assistant %q", exit, wantMsg, hcRunAssistantToken(t, conn))
			}
			if written := string(conn.getWritten()); strings.Contains(written, `"terminal.run"`) {
				t.Fatalf("a terminal.run request was submitted on the refused start: %q", written)
			}
			if got := conn.getConnectCount(); got != 0 {
				t.Fatalf("core connects=%d, want none before the refusal", got)
			}
			if _, err := os.Stat(selected); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("selected install %s still present (err=%v)", selected, err)
			}
			if info, err := os.Stat(alternate); err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0) {
				t.Fatalf("the alternate install is not usable: info=%v err=%v", info, err)
			}
			if data, err := os.ReadFile(filepath.Join(state, "sX", "agents.tsv")); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if line != "" && !strings.HasPrefix(line, "#") {
						t.Fatalf("a roster row was written on the refused start: %q", line)
					}
				}
			}
			if session, err := workerexit.LookupLaunch(filepath.Join(state, "sX"), "t7"); !errors.Is(err, workerexit.ErrNotManaged) {
				t.Fatalf("launch index %+v err=%v, want ErrNotManaged", session, err)
			}
		})
	}
}
