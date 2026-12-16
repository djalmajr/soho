package gate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

func runGateCfg(t *testing.T, cfg gateRunConfig, prefix, bound string, argv ...string) outcome {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{prefix, bound, "--"}, argv...)
	code := runWithConfig("", args, &out, &errOut, cfg)
	return outcome{code: code, out: out.String(), errOut: errOut.String(), prefix: prefix}
}

func runGateCfgIn(t *testing.T, cfg gateRunConfig, dir, prefix, bound string, argv ...string) outcome {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{prefix, bound, "--"}, argv...)
	code := runWithConfig(dir, args, &out, &errOut, cfg)
	return outcome{code: code, out: out.String(), errOut: errOut.String(), prefix: prefix}
}

func preflightString(mode string, extra ...string) string {
	return strings.Join(helperArgs(mode, extra...), " ")
}

func assertNoMarker(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Fatalf("marker %s exists, want nothing started", path)
	}
}

func TestSoh604FailingPreflightStopsMainExit125(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	never := filepath.Join(dir, "later-preflight-ran")
	cfg := gateRunConfig{Preflight: preflightString("preflight-fail") + "; " + preflightString("touch", never)}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 125 {
		t.Fatalf("code=%d stdout=%q stderr=%q, want 125", got.code, got.out, got.errOut)
	}
	for _, want := range []string{"preflight failed", "preflight-fail", "exited 7", "missing thing"} {
		if !strings.Contains(got.errOut, want) {
			t.Fatalf("stderr %q lacks %q", got.errOut, want)
		}
	}
	if strings.Contains(got.errOut, "second line") {
		t.Fatalf("stderr %q carries more than the first line", got.errOut)
	}
	assertNoMarker(t, marker)
	assertNoMarker(t, never)
	if _, err := os.Stat(filepath.Join(dir, "run.result.json")); err == nil {
		t.Fatal("a result file exists for a run that never started")
	}
}

func TestSoh604PreflightRunsWithoutShell(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "shell-ran")
	main := filepath.Join(dir, "main-ran")
	// Shell syntax is ordinary argv to the helper: no substitution runs.
	cfg := gateRunConfig{Preflight: preflightString("echo") + " $(touch " + marker + ") `touch " + marker + "` ; " + preflightString("echo")}
	// The ';' above separates commands, so this also covers two commands.
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", main)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the gate to run", got.code, got.errOut)
	}
	assertNoMarker(t, marker)
	if _, err := os.Stat(main); err != nil {
		t.Fatal("the main command did not run after passing preflights")
	}
}

func TestSoh604PassingPreflightRunsGateAsBefore(t *testing.T) {
	dir := t.TempDir()
	cfg := gateRunConfig{Preflight: preflightString("echo") + "; " + preflightString("exit", "0")}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || got.errOut != "" {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	res := readResult(t, filepath.Join(dir, "run"))
	if res.NativeExit != 0 || !res.WaitJoined {
		t.Fatalf("result = %+v", res)
	}
}

func fakeLookPath(goOK bool) func(string) (string, error) {
	return func(name string) (string, error) {
		if name == "go" && !goOK {
			return "", errors.New("exec: \"go\": executable file not found in $PATH")
		}
		return "/fake/" + name, nil
	}
}

func writeFile604(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSoh604InferencePackageJSONLintWithoutNodeModules(t *testing.T) {
	dir := t.TempDir()
	writeFile604(t, filepath.Join(dir, "package.json"), `{"scripts":{"lint":"eslint ."}}`)
	marker := filepath.Join(dir, "main-ran")
	cfg := gateRunConfig{LookPath: fakeLookPath(true)}
	got := runGateCfgIn(t, cfg, dir, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 125 || !strings.Contains(got.errOut, "node_modules") || !strings.Contains(got.errOut, "inferred") {
		t.Fatalf("code=%d stderr=%q, want 125 naming node_modules", got.code, got.errOut)
	}
	assertNoMarker(t, marker)

	// With node_modules present the inference does not stop the gate.
	if err := os.Mkdir(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	got = runGateCfgIn(t, cfg, dir, filepath.Join(dir, "run2"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("with node_modules: code=%d stderr=%q", got.code, got.errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("main did not run with node_modules present")
	}
}

func TestSoh604InferencePackageJSONWithoutLintPasses(t *testing.T) {
	dir := t.TempDir()
	writeFile604(t, filepath.Join(dir, "package.json"), `{"scripts":{"build":"make"}}`)
	marker := filepath.Join(dir, "main-ran")
	cfg := gateRunConfig{LookPath: fakeLookPath(false)}
	got := runGateCfgIn(t, cfg, dir, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want no inference without a lint script", got.code, got.errOut)
	}
}

func TestSoh604InferenceGoModWithoutGoOnPath(t *testing.T) {
	dir := t.TempDir()
	writeFile604(t, filepath.Join(dir, "go.mod"), "module example.com/x\n\ngo 1.22\n")
	marker := filepath.Join(dir, "main-ran")
	got := runGateCfgIn(t, gateRunConfig{LookPath: fakeLookPath(false)}, dir, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 125 || !strings.Contains(got.errOut, "go") || !strings.Contains(got.errOut, "PATH") {
		t.Fatalf("code=%d stderr=%q, want 125 naming go on PATH", got.code, got.errOut)
	}
	assertNoMarker(t, marker)

	got = runGateCfgIn(t, gateRunConfig{LookPath: fakeLookPath(true)}, dir, filepath.Join(dir, "run2"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("with go on PATH: code=%d stderr=%q", got.code, got.errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("main did not run with go on PATH")
	}
}

func TestSoh604ExplicitPreflightSkipsInference(t *testing.T) {
	dir := t.TempDir()
	writeFile604(t, filepath.Join(dir, "package.json"), `{"scripts":{"lint":"eslint ."}}`)
	writeFile604(t, filepath.Join(dir, "go.mod"), "module example.com/x\n")
	marker := filepath.Join(dir, "main-ran")
	cfg := gateRunConfig{Preflight: preflightString("exit", "0"), LookPath: fakeLookPath(false)}
	got := runGateCfgIn(t, cfg, dir, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the explicit key to replace the inferences", got.code, got.errOut)
	}
}

func TestSoh604NoKeyNoInferenceControlUnchanged(t *testing.T) {
	dir := t.TempDir()
	got := runGateCfgIn(t, gateRunConfig{LookPath: fakeLookPath(false)}, dir, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || got.errOut != "" {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	res := readResult(t, filepath.Join(dir, "run"))
	if want := got.summaryLine(res); got.out != want {
		t.Fatalf("stdout %q, want %q", got.out, want)
	}
	if text := readFile(t, filepath.Join(dir, "run.stdout")); text != "out-line\n" {
		t.Fatalf("stdout file %q", text)
	}
}

func TestSoh604ConfigKeysAndProjectReaders(t *testing.T) {
	for _, key := range []string{"gate.preflight", "gate.queue"} {
		if !core.ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = false", key)
		}
	}
	if !core.ConfigValueOk("gate.queue", "on", nil, "") || !core.ConfigValueOk("gate.queue", "off", nil, "") {
		t.Fatal("gate.queue on/off must validate")
	}
	if core.ConfigValueOk("gate.queue", "yes", nil, "") {
		t.Fatal("gate.queue=yes must not validate")
	}
	cmds, ok := core.ParseGatePreflight("test -d web/node_modules; command -v eslint")
	if !ok || len(cmds) != 2 || cmds[0][1] != "-d" || cmds[1][0] != "command" {
		t.Fatalf("ParseGatePreflight = %v, %v", cmds, ok)
	}
	if _, ok := core.ParseGatePreflight("echo hi;"); ok {
		t.Fatal("a trailing ';' must refuse (empty command)")
	}
	if _, ok := core.ParseGatePreflight(""); !ok {
		t.Fatal("the empty value must parse to no commands")
	}
	ctx := &core.Config{
		Entries: map[string]core.ConfigEntry{},
		Layers: []core.ConfigLayer{
			{Source: "user", Entries: map[string]core.ConfigEntry{"gate_preflight": {Value: "user-cmd", Source: "user"}, "gate_queue": {Value: "on", Source: "user"}}},
			{Source: "project", Entries: map[string]core.ConfigEntry{"gate_preflight": {Value: "project-cmd", Source: "project"}}},
		},
	}
	if got := core.GatePreflight(ctx); got != "project-cmd" {
		t.Fatalf("GatePreflight = %q, want the project layer only", got)
	}
	if core.GateQueueOn(ctx) {
		t.Fatal("GateQueueOn must ignore the user layer (project key, default off)")
	}
}

type fakeQueue struct {
	takes, releases int
	orderFile       string
	fail            bool
	err             error
}

func (f *fakeQueue) acquire(ctx context.Context) (func(), error) {
	f.takes++
	if f.orderFile != "" {
		appendLine(f.orderFile, "take")
	}
	if f.fail {
		if f.err != nil {
			return nil, f.err
		}
		return nil, errors.New("queue full")
	}
	return func() {
		f.releases++
		if f.orderFile != "" {
			appendLine(f.orderFile, "release")
		}
	}, nil
}

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line + "\n")
	_ = f.Close()
}

// skipGateQueueOnWindows gates the queue-slot tests: on Windows the gate
// warns and runs without a slot (internal/gate/gate.go), and
// TestSoh540GateQueueWindowsWarnsAndRunsWithoutSlot covers that path on
// every platform (SOH-760).
func skipGateQueueOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("gate.queue is not supported on Windows; running without a queue slot")
	}
}

func TestSoh540GateQueueOnTakesAndReleasesOnSuccess(t *testing.T) {
	skipGateQueueOnWindows(t)
	dir := t.TempDir()
	order := filepath.Join(dir, "order.txt")
	fq := &fakeQueue{orderFile: order}
	cfg := gateRunConfig{
		QueueOn:   true,
		Acquire:   fq.acquire,
		Preflight: preflightString("record", order, "preflight"),
	}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", filepath.Join(dir, "main-ran"))...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q", got.code, got.errOut)
	}
	if fq.takes != 1 || fq.releases != 1 {
		t.Fatalf("takes=%d releases=%d, want 1/1", fq.takes, fq.releases)
	}
	if text := readFile(t, order); text != "preflight\ntake\nrelease\n" {
		t.Fatalf("order = %q, want preflight before take, release last", text)
	}
}

func TestSoh540GateQueueOnReleasesOnFailure(t *testing.T) {
	skipGateQueueOnWindows(t)
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("exit", "3")...)
	if got.code != 3 {
		t.Fatalf("code=%d stderr=%q, want the program's 3", got.code, got.errOut)
	}
	if fq.takes != 1 || fq.releases != 1 {
		t.Fatalf("takes=%d releases=%d, want 1/1 even on failure", fq.takes, fq.releases)
	}
}

func TestSoh540GateQueueOffTakesNothing(t *testing.T) {
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: false, Acquire: fq.acquire}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || fq.takes != 0 || fq.releases != 0 {
		t.Fatalf("code=%d takes=%d releases=%d stderr=%q, want 0/0/0", got.code, fq.takes, fq.releases, got.errOut)
	}
}

func TestSoh540GateQueuePreflightRunsBeforeSlot(t *testing.T) {
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire, Preflight: preflightString("preflight-fail")}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 125 {
		t.Fatalf("code=%d stderr=%q, want 125 from the failing preflight", got.code, got.errOut)
	}
	if fq.takes != 0 || fq.releases != 0 {
		t.Fatalf("takes=%d releases=%d, want no slot when the preflight fails", fq.takes, fq.releases)
	}
}

func TestSoh540GateQueueAcquireFailureStopsMain(t *testing.T) {
	skipGateQueueOnWindows(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	fq := &fakeQueue{fail: true, err: errors.New("no slot")}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 125 || !strings.Contains(got.errOut, "queue") || !strings.Contains(got.errOut, "no slot") {
		t.Fatalf("code=%d stderr=%q, want 125 naming the queue failure", got.code, got.errOut)
	}
	assertNoMarker(t, marker)
	if fq.takes != 1 || fq.releases != 0 {
		t.Fatalf("takes=%d releases=%d, want 1/0 (no hold to release)", fq.takes, fq.releases)
	}
}

func TestSoh604PreflightHangingPastBoundExit125(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	cfg := gateRunConfig{Preflight: preflightString("sleep-ms", "10000")}
	done := make(chan outcome, 1)
	go func() { done <- runGateCfg(t, cfg, filepath.Join(dir, "run"), "1s", helperArgs("touch", marker)...) }()
	select {
	case got := <-done:
		if got.code != 125 {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 125", got.code, got.out, got.errOut)
		}
		for _, want := range []string{"preflight failed", "sleep-ms", "timed out", "1s"} {
			if !strings.Contains(got.errOut, want) {
				t.Fatalf("stderr %q lacks %q", got.errOut, want)
			}
		}
	case <-time.After(6 * time.Second):
		t.Fatal("hanging preflight did not end the gate within 6s (bound is 1s)")
	}
	assertNoMarker(t, marker)
}

func TestSoh604PreflightFinishingWithinBoundRunsMain(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	cfg := gateRunConfig{Preflight: preflightString("sleep-ms", "50")}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the gate to run", got.code, got.errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("main did not run after an in-time preflight")
	}
}

func TestSoh540GateQueueInsideHeldSlotSkipsTake(t *testing.T) {
	skipGateQueueOnWindows(t)
	t.Setenv("SOHO_QUEUE_HELD", "1")
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire, HeldSlot: func() bool { return true }}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the main command to run", got.code, got.errOut)
	}
	if fq.takes != 0 || fq.releases != 0 {
		t.Fatalf("takes=%d releases=%d, want 0/0 inside a held slot", fq.takes, fq.releases)
	}
	if n := strings.Count(got.errOut, "already holding a slot"); n != 1 {
		t.Fatalf("stderr %q mentions the held slot %d times, want once", got.errOut, n)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("main did not run inside the held slot")
	}
}

func TestSoh540GateQueueUnverifiedHeldEnvStillTakes(t *testing.T) {
	skipGateQueueOnWindows(t)
	t.Setenv("SOHO_QUEUE_HELD", "1")
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire, HeldSlot: func() bool { return false }}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || fq.takes != 1 || fq.releases != 1 {
		t.Fatalf("code=%d takes=%d releases=%d stderr=%q, want 0/1/1: the variable alone is no proof", got.code, fq.takes, fq.releases, got.errOut)
	}
}

func TestSoh540GateQueueOutsideHeldSlotTakes(t *testing.T) {
	skipGateQueueOnWindows(t)
	t.Setenv("SOHO_QUEUE_HELD", "")
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire, HeldSlot: func() bool { return true }}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || fq.takes != 1 || fq.releases != 1 {
		t.Fatalf("code=%d takes=%d releases=%d stderr=%q, want 0/1/1 outside a held slot", got.code, fq.takes, fq.releases, got.errOut)
	}
}

func setGateGOOS(t *testing.T, goos string) {
	t.Helper()
	old := gateGOOS
	gateGOOS = goos
	t.Cleanup(func() { gateGOOS = old })
}

func TestSoh540GateQueueWindowsWarnsAndRunsWithoutSlot(t *testing.T) {
	setGateGOOS(t, "windows")
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...)
	if got.code != 0 {
		t.Fatalf("code=%d stderr=%q, want the main command to run without a slot", got.code, got.errOut)
	}
	if fq.takes != 0 || fq.releases != 0 {
		t.Fatalf("takes=%d releases=%d, want 0/0 on Windows", fq.takes, fq.releases)
	}
	if n := strings.Count(got.errOut, "not supported on Windows"); n != 1 {
		t.Fatalf("stderr %q warns about Windows %d times, want once", got.errOut, n)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("main did not run on the Windows path")
	}
}

func TestSoh540GateQueueNonWindowsUnchanged(t *testing.T) {
	setGateGOOS(t, "darwin")
	dir := t.TempDir()
	fq := &fakeQueue{}
	cfg := gateRunConfig{QueueOn: true, Acquire: fq.acquire}
	got := runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("echo")...)
	if got.code != 0 || fq.takes != 1 || fq.releases != 1 {
		t.Fatalf("code=%d takes=%d releases=%d stderr=%q, want the slot taken as before", got.code, fq.takes, fq.releases, got.errOut)
	}
}

func TestSoh540GateQueueWaitCanceledRemovesTicket(t *testing.T) {
	skipGateQueueOnWindows(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "main-ran")
	entered := make(chan struct{})
	removals := 0
	acquire := func(ctx context.Context) (func(), error) {
		close(entered)
		<-ctx.Done()
		removals++
		return nil, ctx.Err()
	}
	waitCtx, cancel := context.WithCancel(context.Background())
	cfg := gateRunConfig{
		QueueOn: true,
		Acquire: acquire,
		WaitContext: func() (context.Context, context.CancelFunc) {
			return waitCtx, cancel
		},
	}
	done := make(chan outcome, 1)
	go func() { done <- runGateCfg(t, cfg, filepath.Join(dir, "run"), "30s", helperArgs("touch", marker)...) }()
	select {
	case <-entered:
	case <-time.After(6 * time.Second):
		t.Fatal("gate never started waiting for the slot")
	}
	cancel()
	select {
	case got := <-done:
		if got.code != 125 {
			t.Fatalf("code=%d stdout=%q stderr=%q, want 125", got.code, got.out, got.errOut)
		}
		if !strings.Contains(got.errOut, "queue") {
			t.Fatalf("stderr %q does not name the queue wait", got.errOut)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("canceled slot wait did not end the gate within 6s")
	}
	if removals != 1 {
		t.Fatalf("ticket removals=%d, want 1 after the canceled wait", removals)
	}
	assertNoMarker(t, marker)
}
