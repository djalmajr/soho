package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const stopHookInput = `{"hook_event_name":"Stop","stop_hook_active":false}`

type stopHookFixture struct {
	env       platform.Env
	cwd       string
	sd        string
	bin       string
	installed bool
}

func newStopHookFixture(t *testing.T, agents ...string) *stopHookFixture {
	t.Helper()
	env, cwd := commandFixture(t)
	bin := filepath.Join(filepath.Dir(cwd), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(env["SOHO_DIR"], "sW")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &stopHookFixture{env: env, cwd: cwd, sd: sd, bin: bin}
	f.env["SOHO_TRANSPORT"] = "hc"
	f.env["HC_TERMINAL_ID"] = "t1"
	f.env["PATH"] = bin
	f.env["SOHO_FAKECLI_CONFIG"] = bin
	f.setRoster(t, "p0a", agents...)
	f.install(t, `{"terminals":[]}`)
	return f
}

func (f *stopHookFixture) setRoster(t *testing.T, pane string, agents ...string) {
	t.Helper()
	var rows strings.Builder
	for _, agent := range agents {
		rows.WriteString(agent + "\t" + pane + "\tclaude\tnorole\n")
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(rows.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *stopHookFixture) report(t *testing.T, agent, name, body string) string {
	t.Helper()
	report := filepath.Join(f.sd, "reports", name)
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-"+agent), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return report
}

func (f *stopHookFixture) wake(t *testing.T, address, agents, owner string) {
	t.Helper()
	for _, dir := range []string{filepath.Join(f.sd, "wakes"), filepath.Join(f.sd, "wake-owners")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wakes", address), []byte(agents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wake-owners", address), []byte(owner+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *stopHookFixture) install(t *testing.T, listing string) {
	t.Helper()
	f.installRule(t, fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: listing})
}

func (f *stopHookFixture) installRule(t *testing.T, rule fakecli.Rule) {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sW"}}`},
		rule,
	}
	if f.installed {
		config := filepath.Join(f.bin, "hc.json")
		raw, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		document["rules"] = rules
		updated, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(config, updated, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	f.installed = true
}

func (f *stopHookFixture) run(t *testing.T, input string) (int, string, string) {
	t.Helper()
	old := hookStdin
	hookStdin = strings.NewReader(input)
	defer func() { hookStdin = old }()
	return runIn(t, []string{"hook", "stop"}, f.env, f.cwd)
}

func (f *stopHookFixture) assertSilent(t *testing.T, input string) {
	t.Helper()
	code, out, stderr := f.run(t, input)
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want silent exit 0", code, out, stderr)
	}
}

func stopHookBlock(reason string) string {
	raw, err := json.Marshal(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{Decision: "block", Reason: reason})
	if err != nil {
		panic(err)
	}
	return string(raw) + "\n"
}

func TestHookStopResolvesTransportFromProject(t *testing.T) {
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	delete(f.env, "SOHO_TRANSPORT")
	if err := os.MkdirAll(filepath.Join(f.cwd, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cwd, ".agents", "soho.conf"), []byte("transport=hc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestHookStopBlocksOnceWithExactReason(t *testing.T) {
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "# Report\n\nWorking.\n")
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("first: code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
	code, out, stderr = f.run(t, stopHookInput)
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("second: code=%d stdout=%q stderr=%q, want silence", code, out, stderr)
	}
}

func TestHookStopBlocksTwoAgentsInRosterOrder(t *testing.T) {
	f := newStopHookFixture(t, "b", "a")
	f.report(t, "b", "b.md", "working b")
	f.report(t, "a", "a.md", "working a")
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: b, a are working with no live wake; arm one before ending the turn: soho wait b a --wake --any")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestHookStopSilentConditions(t *testing.T) {
	t.Run("transport is not hc", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.env["SOHO_TRANSPORT"] = "herdr"
		f.assertSilent(t, stopHookInput)
	})
	t.Run("session stop hook off", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		if err := os.WriteFile(filepath.Join(f.sd, "session.conf"), []byte("stop_hook=off\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.assertSilent(t, stopHookInput)
	})
	t.Run("no caller terminal", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		delete(f.env, "HC_TERMINAL_ID")
		f.assertSilent(t, stopHookInput)
	})
	t.Run("stop hook already active", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.assertSilent(t, `{"hook_event_name":"Stop","stop_hook_active":true}`)
	})
	t.Run("stop hook off", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		if err := os.MkdirAll(filepath.Join(f.cwd, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.cwd, ".agents", "soho.conf"), []byte("stop_hook=off\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.assertSilent(t, stopHookInput)
	})
	t.Run("worker caller", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.setRoster(t, "t1", "a")
		f.assertSilent(t, stopHookInput)
	})
	t.Run("no roster", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		if err := os.Remove(filepath.Join(f.sd, "agents.tsv")); err != nil {
			t.Fatal(err)
		}
		f.assertSilent(t, stopHookInput)
	})
	t.Run("no state directory", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		if err := os.RemoveAll(f.sd); err != nil {
			t.Fatal(err)
		}
		f.assertSilent(t, stopHookInput)
	})
	t.Run("Core error", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.installRule(t, fakecli.Rule{Argv: []string{"ls", "--json"}, Code: 1, Stderr: "listing failed"})
		f.assertSilent(t, stopHookInput)
	})
	t.Run("invalid input", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.assertSilent(t, "not-json")
	})
}

func TestHookStopNoCoreVariants(t *testing.T) {
	t.Run("B1b.3 HC_TERMINAL_ID unset", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		delete(f.env, "HC_TERMINAL_ID")
		start := time.Now()
		code, out, stderr := f.run(t, stopHookInput)
		if code != 0 || out != "" || stderr != "" || time.Since(start) >= 4*time.Second {
			t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, time.Since(start))
		}
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
		if err == nil && len(calls) != 0 {
			t.Fatalf("Core calls = %#v, want none", calls)
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})
	t.Run("B1b.4 legacy Herdr", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.env["HERDR_ENV"] = "1"
		delete(f.env, "SOHO_TRANSPORT")
		start := time.Now()
		code, out, stderr := f.run(t, stopHookInput)
		if code != 0 || out != "" || stderr != "" || time.Since(start) >= 4*time.Second {
			t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, time.Since(start))
		}
		calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
		if err == nil && len(calls) != 0 {
			t.Fatalf("Core calls = %#v, want none", calls)
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})
}

func TestHookStopBackgroundBinding(t *testing.T) {
	f, bin := newBgFixture(t)
	bgBind(t, f, bgShown)
	old := hookStdin
	hookStdin = strings.NewReader(stopHookInput)
	defer func() { hookStdin = old }()
	before := len(hcCalls(t, bin))
	code, out, stderr := f.run(t, "hook", "stop")
	if code != 0 || out != "" || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
	calls := hcCalls(t, bin)
	if len(calls) <= before {
		t.Fatal("the Stop hook made no Core call")
	}
	for _, call := range calls[before:] {
		if call == "get "+bgShown+" --json" {
			return
		}
	}
	t.Fatalf("the bound terminal was not used after binding: %v", calls[before:])
}

func TestHookStopLiveWakeAndCompleteReportFiltering(t *testing.T) {
	t.Run("live wake covers its agent", func(t *testing.T) {
		f := newStopHookFixture(t, "a", "b")
		f.report(t, "a", "a.md", "working a")
		f.report(t, "b", "b.md", "working b")
		f.wake(t, "t9", "a\n", "t1")
		f.install(t, `{"terminals":[{"address":"t9","state":"live","parent":"t1"}]}`)
		code, out, stderr := f.run(t, stopHookInput)
		want := stopHookBlock("soho: b is working with no live wake; arm one before ending the turn: soho wait b --wake --any")
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
		}
	})
	t.Run("stale wake does not cover", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working")
		f.wake(t, "t9", "a\n", "t1")
		f.install(t, `{"terminals":[]}`)
		code, out, _ := f.run(t, stopHookInput)
		want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
		if code != 0 || out != want {
			t.Fatalf("code=%d stdout=%q, want %q", code, out, want)
		}
	})
	t.Run("complete report is not named", func(t *testing.T) {
		f := newStopHookFixture(t, "a", "b")
		f.report(t, "a", "a.md", "# Report\n\nDone.\n\n<!-- soho:report-complete -->\n")
		f.report(t, "b", "b.md", "working b")
		code, out, stderr := f.run(t, stopHookInput)
		want := stopHookBlock("soho: b is working with no live wake; arm one before ending the turn: soho wait b --wake --any")
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
		}
	})
}

func TestHookStopChangedSetAndReportPathBlockAgain(t *testing.T) {
	t.Run("changed set", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "a.md", "working a")
		if code, out, _ := f.run(t, stopHookInput); code != 0 || out == "" {
			t.Fatalf("first code=%d out=%q", code, out)
		}
		f.setRoster(t, "p0a", "a", "b")
		f.report(t, "b", "b.md", "working b")
		code, out, stderr := f.run(t, stopHookInput)
		want := stopHookBlock("soho: a, b are working with no live wake; arm one before ending the turn: soho wait a b --wake --any")
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("second code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
		}
	})
	t.Run("new report path", func(t *testing.T) {
		f := newStopHookFixture(t, "a")
		f.report(t, "a", "one.md", "working one")
		if code, out, _ := f.run(t, stopHookInput); code != 0 || out == "" {
			t.Fatalf("first code=%d out=%q", code, out)
		}
		f.report(t, "a", "two.md", "working two")
		code, out, stderr := f.run(t, stopHookInput)
		want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("second code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
		}
	})
}

func TestHookStopNowriteDoesNotPersistSeenKey(t *testing.T) {
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	f.env["SOHO_NOWRITE"] = "1"
	for i := 0; i < 2; i++ {
		code, out, stderr := f.run(t, stopHookInput)
		want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
		if code != 0 || out != want || stderr != "" {
			t.Fatalf("run %d: code=%d stdout=%q stderr=%q", i, code, out, stderr)
		}
		if _, err := os.Stat(filepath.Join(f.sd, "hook-stop-seen")); !os.IsNotExist(err) {
			t.Fatalf("run %d created hook-stop-seen: %v", i, err)
		}
	}
}

func TestHookStopTimeoutCancelsCoreChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a Unix process and ps")
	}
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "hc.pid")
	script := `#!/bin/sh
export PATH=/usr/bin:/bin
if [ "$1" = "get" ]; then
  printf '%s\n' '{"address":"t1","state":"live","labels":{"soho.session":"sW"}}'
  exit 0
fi
if [ "$1" = "ls" ]; then
  printf '%s\n' "$$" > "$REVIEW_PID_FILE"
  exec sleep 5
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(bin, "hc"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = bin
	f.env["REVIEW_PID_FILE"] = pidFile
	start := time.Now()
	code, out, stderr := f.run(t, stopHookInput)
	elapsed := time.Since(start)
	rawPid, readErr := os.ReadFile(pidFile)
	pid := 0
	identity := ""
	if readErr == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(rawPid)))
		if pid > 0 {
			identity = processIdentity(pid)
			t.Cleanup(func() {
				if identity != "" && processIdentity(pid) == identity {
					_ = syscall.Kill(pid, syscall.SIGTERM)
				}
			})
		}
	}
	if code != 0 || out != "" || stderr != "" || elapsed > 4*time.Second {
		t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, elapsed)
	}
	if readErr != nil || pid <= 0 {
		t.Fatalf("helper did not start the delayed hc process: %v", readErr)
	}
	if identity == "" {
		return
	}
	if after := processIdentity(pid); after != "" {
		if after != identity {
			t.Fatalf("process identity changed; not signaling pid=%d before=%q after=%q", pid, identity, after)
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
		time.Sleep(100 * time.Millisecond)
		t.Fatalf("delayed hc process outlived the hook; ps_after=%q", after)
	}
}

func TestHookStopTimeoutCancelsSlowCallerGet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a Unix process and ps")
	}
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "hc-get.pid")
	countFile := filepath.Join(t.TempDir(), "hc-get.count")
	script := `#!/bin/sh
export PATH=/usr/bin:/bin
if [ "$1" = "get" ]; then
  if [ ! -f "$REVIEW_GET_COUNT" ]; then
    printf '1\n' > "$REVIEW_GET_COUNT"
    printf '%s\n' '{"address":"t1","state":"live","labels":{"soho.session":"sW"}}'
    exit 0
  fi
  printf '%s\n' '{"address":"t1","state":"live","labels":{"soho.session":"sW"}}'
  printf '%s\n' "$$" > "$REVIEW_PID_FILE"
  exec sleep 5
fi
if [ "$1" = "ls" ]; then
  printf '%s\n' '{"terminals":[]}'
  exit 0
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(bin, "hc"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = bin
	f.env["REVIEW_PID_FILE"] = pidFile
	f.env["REVIEW_GET_COUNT"] = countFile
	start := time.Now()
	code, out, stderr := f.run(t, stopHookInput)
	elapsed := time.Since(start)
	rawPid, readErr := os.ReadFile(pidFile)
	pid := 0
	identity := ""
	if readErr == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(rawPid)))
		if pid > 0 {
			identity = processIdentity(pid)
			t.Cleanup(func() {
				if identity != "" && processIdentity(pid) == identity {
					_ = syscall.Kill(pid, syscall.SIGTERM)
				}
			})
		}
	}
	if code != 0 || out != "" || stderr != "" || elapsed > 4*time.Second {
		t.Fatalf("slow get: code=%d stdout=%q stderr=%q elapsed=%v pid=%d identity=%q readErr=%v", code, out, stderr, elapsed, pid, identity, readErr)
	}
	if readErr != nil || pid <= 0 {
		t.Fatalf("helper did not start the delayed hc get: %v", readErr)
	}
	if identity == "" {
		return
	}
	if after := processIdentity(pid); after != "" {
		if after != identity {
			t.Fatalf("process identity changed; not signaling pid=%d before=%q after=%q", pid, identity, after)
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
		time.Sleep(100 * time.Millisecond)
		t.Fatalf("delayed hc get process outlived the hook; ps_after=%q", after)
	}
}

func TestHookStopSlowFirstGetAndHungLs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a Unix process and ps")
	}
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "hc.pid")
	script := `#!/bin/sh
export PATH=/usr/bin:/bin
printf '%s\n' "$$" >> "$REVIEW_PID_FILE"
if [ "$1" = "get" ]; then
  printf '%s\n' '{"address":"t1","state":"live","labels":{"soho.session":"sW"}}'
  exec sleep 5
fi
if [ "$1" = "ls" ]; then
  printf '%s\n' '{"terminals":[]}'
  exec sleep 30
fi
exit 2
`
	if err := os.WriteFile(filepath.Join(bin, "hc"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = bin
	f.env["REVIEW_PID_FILE"] = pidFile
	start := time.Now()
	code, out, stderr := f.run(t, stopHookInput)
	elapsed := time.Since(start)
	if code != 0 || out != "" || stderr != "" || elapsed >= 4*time.Second {
		t.Fatalf("slow first get + hung ls: code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, elapsed)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("fake hc did not start: %v", err)
	}
	pids := strings.Fields(string(raw))
	if len(pids) == 0 {
		t.Fatal("fake hc was not called")
	}
	for _, field := range pids {
		pid, _ := strconv.Atoi(field)
		if pid <= 0 {
			continue
		}
		identity := processIdentity(pid)
		if identity == "" {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
		time.Sleep(100 * time.Millisecond)
		if after := processIdentity(pid); after != "" {
			t.Errorf("fake hc process outlived the hook: pid=%d before=%q after=%q", pid, identity, after)
		}
	}
}

func processIdentity(pid int) string {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=,comm=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestHookStopTimeoutIsSilent(t *testing.T) {
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	f.installRule(t, fakecli.Rule{Argv: []string{"ls", "--json"}, Delay: 3500, Stdout: `{"terminals":[]}`})
	start := time.Now()
	code, out, stderr := f.run(t, stopHookInput)
	if code != 0 || out != "" || stderr != "" || time.Since(start) > 4*time.Second {
		t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, time.Since(start))
	}
	// Let the delayed fake Core call finish so its goroutine is not left in
	// the test process; the hook itself has already returned silently.
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(f.sd, "hook-stop-seen")); !os.IsNotExist(err) {
		t.Fatalf("timeout created hook-stop-seen: %v", err)
	}
}
