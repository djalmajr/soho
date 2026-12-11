package wait

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
)

// SOH-703: a live dispatch refusal record (`<sd>/refused/<agent>.json`,
// written by internal/dispatch) makes wait print the refused line and
// exit 2 instead of settling on the worker's previous report.

type refusedWaitFixture struct {
	sd   string
	env  platform.Env
	ctx  *core.Config
	root string
}

func newRefusedWaitFixture(t *testing.T) *refusedWaitFixture {
	t.Helper()
	root := t.TempDir()
	sd := filepath.Join(root, "state")
	for _, dir := range []string{filepath.Join(sd, "wait"), filepath.Join(root, "home"), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &refusedWaitFixture{
		sd:   sd,
		root: root,
		env: platform.Env{
			"PATH":              filepath.Join(root, "bin"),
			"HOME":              filepath.Join(root, "home"),
			"USERPROFILE":       filepath.Join(root, "home"),
			"XDG_CONFIG_HOME":   filepath.Join(root, "home"),
			"TMPDIR":            root,
			"SOHO_WAIT_POLL_MS": "1",
		},
		ctx: &core.Config{Entries: map[string]core.ConfigEntry{}},
	}
}

func (f *refusedWaitFixture) writePointer(t *testing.T, current string) {
	t.Helper()
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker.current.md"), "current", current, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(f.sd, "worker", pointer); err != nil {
		t.Fatal(err)
	}
}

func (f *refusedWaitFixture) writeRecord(t *testing.T, priorCurrent string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version":       1,
		"at":            "2026-12-12T01:30:00Z",
		"brief":         "/tmp/oversize.md",
		"message":       "brief /tmp/oversize.md: over the slice size limits",
		"prior_current": priorCurrent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "refused", "worker.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *refusedWaitFixture) runWait(t *testing.T) (int, string) {
	t.Helper()
	var out bytes.Buffer
	oldOut := platform.Stdout
	platform.Stdout = &out
	t.Cleanup(func() { platform.Stdout = oldOut })
	code := WaitFor([]string{"worker"}, f.sd, f.ctx, f.env, 5000, false, f.root)
	platform.Stdout = oldOut
	return code, out.String()
}

func wantRefusedLine(t *testing.T, code int, out string) {
	t.Helper()
	if code != 2 {
		t.Fatalf("code=%d out=%q, want exit 2", code, out)
	}
	line := strings.TrimSpace(out)
	var got map[string]any
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	want := map[string]any{
		"agent":  "worker",
		"status": "refused",
		"brief":  "/tmp/oversize.md",
		"cause":  "brief /tmp/oversize.md: over the slice size limits",
		"next":   "nothing was sent; resolve the cause and run soho dispatch again",
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s=%v, want %v (line %q)", key, got[key], value, line)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("line %q carries extra fields %v", line, got)
	}
}

func TestWaitRefusedRankJustBelowActionable(t *testing.T) {
	if !(WaitRank(2) < WaitRank(10) && WaitRank(2) > WaitRank(4)) {
		t.Fatalf("WaitRank(2)=%d WaitRank(10)=%d WaitRank(4)=%d, want 2 just below 10 and above 4", WaitRank(2), WaitRank(10), WaitRank(4))
	}
}

func TestWaitRefusedWithOldSettledReport(t *testing.T) {
	f := newRefusedWaitFixture(t)
	oldReport := filepath.Join(f.sd, "reports", "worker-old.md")
	if err := os.MkdirAll(filepath.Dir(oldReport), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldReport, []byte("# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.writePointer(t, oldReport)
	f.writeRecord(t, oldReport)
	code, out := f.runWait(t)
	wantRefusedLine(t, code, out)
	if strings.Contains(out, `"done"`) || strings.Contains(out, "settled-no-report") {
		t.Fatalf("a live refusal must not settle on the old report: %q", out)
	}
}

func TestWaitRefusedWithoutReport(t *testing.T) {
	f := newRefusedWaitFixture(t)
	f.writeRecord(t, "")
	code, out := f.runWait(t)
	wantRefusedLine(t, code, out)
	if strings.Contains(out, "settled-no-report") {
		t.Fatalf("a live refusal must not print settled-no-report: %q", out)
	}
}

func TestWaitRefusedSupersededKeepsDonePath(t *testing.T) {
	f := newBackgroundFixture(t, idleScreenNoBackground, nil)
	platform.Now = time.Now
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "0"}
	report := filepath.Join(f.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The pointer moved to this report after the refusal, so the record
	// (prior_current elsewhere) is superseded and wait is unchanged.
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker.current.md"), "current", report, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(f.sd, "worker", pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1, "at": "2026-12-12T01:30:00Z", "brief": "/tmp/oversize.md",
		"message": "brief /tmp/oversize.md: over the slice size limits", "prior_current": "/old/report.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "refused", "worker.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := f.waitForRun(t, 20000)
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("code=%d out=%q, want the unchanged done path", code, out)
	}
	if strings.Contains(out, "refused") {
		t.Fatalf("a superseded refusal changed wait: %q", out)
	}
}

// F4/E4: with several agents watched, one live refusal arms none of
// them — not even the agent without a refusal — and exits 2.
func TestWaitWakeRefusedMultiAgentArmsNone(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"worker", "scout"})
	if err := os.MkdirAll(filepath.Join(f.sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1, "at": "2026-12-12T01:30:00Z", "brief": "/tmp/oversize.md",
		"message": "brief /tmp/oversize.md: over the slice size limits", "prior_current": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "refused", "worker.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, out, _ := f.cmd(t, "worker", "scout", "--wake")
	if code != 2 {
		t.Fatalf("code=%d out=%q, want exit 2", code, out)
	}
	if !strings.Contains(out, `"agent":"worker","status":"refused"`) {
		t.Fatalf("out=%q, want the refused line for worker", out)
	}
	if strings.Contains(out, "scout") || strings.Contains(out, "armed") {
		t.Fatalf("out=%q, want no arming of any agent, scout included", out)
	}
	if runs := conn.runs(t); len(runs) != 0 {
		t.Fatalf("transport runs=%v, want none", runs)
	}
	if connects := conn.connectCount(); connects != 0 {
		t.Fatalf("terminal.run connects=%d, want 0", connects)
	}
}

func TestWaitWakeRefusedArmsNothing(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"worker"})
	if err := os.MkdirAll(filepath.Join(f.sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version": 1, "at": "2026-12-12T01:30:00Z", "brief": "/tmp/oversize.md",
		"message": "brief /tmp/oversize.md: over the slice size limits", "prior_current": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "refused", "worker.json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, out, _ := f.cmd(t, "worker", "--wake")
	if code != 2 {
		t.Fatalf("code=%d out=%q, want exit 2", code, out)
	}
	if !strings.Contains(out, `"status":"refused"`) || strings.Contains(out, "armed") {
		t.Fatalf("out=%q, want the refused line and no arming", out)
	}
	if runs := conn.runs(t); len(runs) != 0 {
		t.Fatalf("transport runs=%v, want none", runs)
	}
	if connects := conn.connectCount(); connects != 0 {
		t.Fatalf("terminal.run connects=%d, want 0", connects)
	}
}
