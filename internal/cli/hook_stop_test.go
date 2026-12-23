package cli

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	skillbundle "github.com/djalmajr/soho/skills"
)

// stopTestProcess ends a leftover test process on every platform. The caller
// checks the process identity first.
func stopTestProcess(pid int) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}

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

// stopHookSnapshot records every path and regular-file hash below roots. A
// missing root and an empty root are different snapshots, so a hook cannot
// hide the creation of a new cache or state directory.
func stopHookSnapshot(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	for _, root := range roots {
		if root == "" {
			continue
		}
		if _, err := os.Lstat(root); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			switch {
			case info.IsDir():
				snapshot[path] = "dir"
			case info.Mode()&os.ModeSymlink != 0:
				target, err := os.Readlink(path)
				if err != nil {
					return err
				}
				snapshot[path] = "link:" + target
			case info.Mode().IsRegular():
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				sum := sha256.Sum256(data)
				snapshot[path] = string(sum[:])
			default:
				snapshot[path] = info.Mode().String()
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func assertStopHookSnapshotUnchanged(t *testing.T, before map[string]string, roots ...string) {
	t.Helper()
	after := stopHookSnapshot(t, roots...)
	for path, value := range after {
		previous, ok := before[path]
		if !ok {
			t.Errorf("Stop hook created %s", path)
		} else if previous != value {
			t.Errorf("Stop hook changed %s", path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			t.Errorf("Stop hook removed %s", path)
		}
	}
}

func writeStopHookProjectTransport(t *testing.T, cwd, mode string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(cwd, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".agents", "soho.conf"), []byte("transport="+mode+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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

func TestHookStopResolvesTransportFromSession(t *testing.T) {
	f := newStopHookFixture(t, "a")
	f.report(t, "a", "a.md", "working")
	delete(f.env, "SOHO_TRANSPORT")
	writeStopHookProjectTransport(t, f.cwd, "herdr")
	if err := os.WriteFile(filepath.Join(f.sd, "session.conf"), []byte("transport=hc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestHookStopDoesNotMaterializeSkill(t *testing.T) {
	variants := []struct {
		name     string
		skillDir bool
		cached   bool
	}{
		{name: "F1.1 SOHO_SKILL_DIR set", skillDir: true},
		{name: "F1.2 cached bundle", cached: true},
		{name: "F1.3 no cache"},
	}
	for _, variant := range variants {
		variant := variant
		t.Run(variant.name+" project", func(t *testing.T) {
			f := newStopHookFixture(t)
			writeStopHookProjectTransport(t, f.cwd, "hc")
			delete(f.env, "SOHO_TRANSPORT")
			cache := filepath.Join(filepath.Dir(f.cwd), "stop-cache")
			home := filepath.Join(filepath.Dir(f.cwd), "stop-home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			f.env["XDG_CACHE_HOME"] = cache
			f.env["HOME"] = home
			f.env["USERPROFILE"] = home
			if variant.skillDir {
				f.env["SOHO_SKILL_DIR"] = testSkillDir(t)
			} else {
				delete(f.env, "SOHO_SKILL_DIR")
				if variant.cached {
					if _, err := skillbundle.Materialize(cache); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := stopHookSnapshot(t, cache, home, f.env["SOHO_DIR"])
			code, out, stderr := f.run(t, stopHookInput)
			assertStopHookSnapshotUnchanged(t, before, cache, home, f.env["SOHO_DIR"])
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
		})
		t.Run(variant.name+" background", func(t *testing.T) {
			f, _ := newBgFixture(t)
			bgBind(t, f, bgShown)
			cache := filepath.Join(f.root, "stop-cache")
			home := filepath.Join(f.root, "stop-home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			f.env["XDG_CACHE_HOME"] = cache
			f.env["HOME"] = home
			f.env["USERPROFILE"] = home
			if variant.skillDir {
				f.env["SOHO_SKILL_DIR"] = testSkillDir(t)
			} else {
				delete(f.env, "SOHO_SKILL_DIR")
				if variant.cached {
					if _, err := skillbundle.Materialize(cache); err != nil {
						t.Fatal(err)
					}
				}
			}
			old := hookStdin
			hookStdin = strings.NewReader(stopHookInput)
			defer func() { hookStdin = old }()
			before := stopHookSnapshot(t, cache, home, f.env["SOHO_DIR"])
			code, out, stderr := f.run(t, "hook", "stop")
			assertStopHookSnapshotUnchanged(t, before, cache, home, f.env["SOHO_DIR"])
			if code != 0 || out != "" || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
			}
		})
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

func TestHookStopNoCoreDoesNotReadStdin(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "no transport"},
		{name: "hc transport", env: map[string]string{"SOHO_TRANSPORT": "hc"}},
		{name: "legacy marker only", env: map[string]string{"HERDR_ENV": "1"}},
		{name: "legacy transport", env: map[string]string{"HERDR_ENV": "1", "SOHO_TRANSPORT": "herdr"}},
		{name: "legacy caller", env: map[string]string{"HERDR_ENV": "1", "HERDR_PANE_ID": "p1", "HERDR_WORKSPACE_ID": "w1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopHookFixture(t, "a")
			f.report(t, "a", "a.md", "working")
			for _, key := range []string{"HC_TERMINAL_ID", "SOHO_TRANSPORT", "HERDR_ENV", "HERDR_PANE_ID", "HERDR_WORKSPACE_ID"} {
				delete(f.env, key)
			}
			for key, value := range tc.env {
				f.env[key] = value
			}
			// The probe records a read instead of timing one, so a slow host
			// cannot fail it.
			probe := &stdinProbe{}
			old := hookStdin
			hookStdin = probe
			defer func() { hookStdin = old }()
			if code := Run([]string{"hook", "stop"}, f.env); code != 0 {
				t.Fatalf("code=%d, want silent exit 0", code)
			}
			if probe.read {
				t.Fatal("the Stop hook read stdin without HC_TERMINAL_ID")
			}
		})
	}
}

type stdinProbe struct{ read bool }

func (p *stdinProbe) Read([]byte) (int, error) {
	p.read = true
	return 0, io.EOF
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

func TestHookStopTimeoutCancelsBackgroundBindInspect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a Unix process and ps")
	}
	f, _ := newBgFixture(t)
	bgBind(t, f, bgShown)
	pidFile := filepath.Join(t.TempDir(), "hc-bind.pid")
	script := `#!/bin/sh
export PATH=/usr/bin:/bin
if [ "$1" = "get" ] && [ "$2" = "tshow" ]; then
  printf '%s\n' "$$" >> "$REVIEW_PID_FILE"
  exec sleep 5
fi
if [ "$1" = "get" ] && [ "$2" = "t13ss" ]; then
  printf '%s\n' '{"address":"t13ss","state":"live","created_ms":500,"labels":{"soho.session":"s-t13ss"},"status":{"app":"claude-code","state":"working"}}'
  exit 0
fi
if [ "$1" = "ls" ]; then
  printf '%s\n' '{"terminals":[]}'
  exit 0
fi
exit 2
`
	bindBin := filepath.Join(f.root, "bind-bin")
	if err := os.MkdirAll(bindBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindBin, "hc"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = bindBin
	f.env["REVIEW_PID_FILE"] = pidFile
	old := hookStdin
	hookStdin = strings.NewReader(stopHookInput)
	defer func() { hookStdin = old }()
	start := time.Now()
	code, out, stderr := f.run(t, "hook", "stop")
	elapsed := time.Since(start)
	raw, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("bind-inspection helper did not start: %v", readErr)
	}
	pids := strings.Fields(string(raw))
	if len(pids) == 0 {
		t.Fatal("bind-inspection helper did not record a pid")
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
		t.Cleanup(func() {
			if processIdentity(pid) == identity {
				stopTestProcess(pid)
				time.Sleep(100 * time.Millisecond)
			}
		})
		if after := processIdentity(pid); after != "" {
			if after != identity {
				t.Errorf("process identity changed; not signaling pid=%d before=%q after=%q", pid, identity, after)
			} else {
				t.Errorf("bind-inspection process outlived the hook: pid=%d before=%q after=%q", pid, identity, after)
			}
		}
	}
	if code != 0 || out != "" || stderr != "" || elapsed >= 4*time.Second {
		t.Fatalf("code=%d stdout=%q stderr=%q elapsed=%v", code, out, stderr, elapsed)
	}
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
					stopTestProcess(pid)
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
		stopTestProcess(pid)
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
					stopTestProcess(pid)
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
		stopTestProcess(pid)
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
		t.Cleanup(func() {
			if processIdentity(pid) == identity {
				stopTestProcess(pid)
				time.Sleep(100 * time.Millisecond)
			}
		})
		if after := processIdentity(pid); after != "" {
			if after != identity {
				t.Errorf("process identity changed; not signaling pid=%d before=%q after=%q", pid, identity, after)
			} else {
				t.Errorf("fake hc process outlived the hook: pid=%d before=%q after=%q", pid, identity, after)
			}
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

// SOH-957: a worker released without --close keeps its terminal and its
// session, outside the roster. Its Stop is not the orchestrator's.
func TestHookStopReleasedWorker(t *testing.T) {
	const block = "soho: a is working with no live wake; arm one before ending the turn: soho wait a --wake --any"
	record := func(t *testing.T, f *stopHookFixture, terminal string) {
		t.Helper()
		if _, err := (sessionmeta.Store{StateBase: filepath.Dir(f.sd), SessionID: "sW"}).Register(sessionmeta.Record{Schema: sessionmeta.Schema, ProjectRoot: f.cwd, SessionID: "sW", Terminal: terminal, Name: "orchestrator", Kind: "claude"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name     string
		released string
		prepare  func(*testing.T, *stopHookFixture)
		silent   bool
	}{
		{name: "released caller", released: "b\tt1\tclaude\tnow\n", silent: true},
		{name: "released caller, other orchestrator", released: "b\tt1\tclaude\tnow\n", silent: true, prepare: func(t *testing.T, f *stopHookFixture) { record(t, f, "t9") }},
		{name: "released caller that is the orchestrator", released: "b\tt1\tclaude\tnow\n", prepare: func(t *testing.T, f *stopHookFixture) { record(t, f, "t1") }},
		{name: "another terminal was released", released: "b\tt2\tclaude\tnow\n"},
		{name: "unreadable registry", prepare: func(t *testing.T, f *stopHookFixture) {
			if err := os.Mkdir(filepath.Join(f.sd, "released-panes.tsv"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unreadable orchestrator record", released: "b\tt1\tclaude\tnow\n", prepare: func(t *testing.T, f *stopHookFixture) {
			if err := os.WriteFile(filepath.Join(f.sd, sessionmeta.RecordName), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStopHookFixture(t, "a")
			f.report(t, "a", "a.md", "working")
			if tc.released != "" {
				if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\n"+tc.released), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.prepare != nil {
				tc.prepare(t, f)
			}
			if tc.silent {
				f.assertSilent(t, stopHookInput)
				return
			}
			if code, out, stderr := f.run(t, stopHookInput); code != 0 || out != stopHookBlock(block) || stderr != "" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want the block", code, out, stderr)
			}
		})
	}
}
