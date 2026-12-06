package cli

// SOH-560 dispatch writer layer: a roster row carrying the stored --ai-jail
// opt-in sends its report only to the private per-agent directory the spawn
// staged below the caller's resolved registry (<registry>/reports/<agent>).
// The receipt's report, the last-report file and the task-report pointer's
// current name the same scoped destination and keep the atomic publication
// contract; composed briefs stay in the briefs dir; amendments extend the
// history inside the scoped directory; a queued send that does not roll the
// scoped pointer forward leaves it off. A row without the marker keeps the
// exact flat target, a malformed marker refuses with exit 2, and an
// unstaged, symlinked, file-planted or scratch-bound target refuses with
// nothing sent, no pointer and no directory created. The fake-hc fixture is
// the one the ordinary hc dispatch tests use (fakecli rules through
// newDispatchHcFixture); the codex-row scratch control rides the same
// fixture with the marker absent.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const jailDispatchRosterHeader = "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"

// jailDispatchRules scripts one claude worker under the given 7501 state:
// idle answers a guarded send, working answers the guarded send with busy
// and the plain queue send with the given start result.
func jailDispatchRules(state string, queueSend *fakecli.Rule) []fakecli.Rule {
	guarded := fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`}
	if state == "working" {
		guarded = fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`}
	}
	rules := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, state)},
		guarded,
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
	}...)
	if queueSend != nil {
		rules = append(rules, *queueSend)
	}
	return rules
}

// jailDispatchFixture builds the hc dispatch fixture on a worker row of the
// given kind and cwd whose optional jail column carries marker. The
// spawn-staged <sd>/reports/worker directory stands only when stage is set.
func jailDispatchFixture(t *testing.T, kind, cwd, marker string, stage bool, rules []fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	f := newDispatchHcFixture(t, rules)
	row := []string{"worker", "t7", kind, "implementer", "anthropic", "0", cwd, "now", "claude-sonnet-4", "auto", "implementer", "", "", "--no-daemon", "high"}
	for len(row) < 20 {
		row = append(row, "")
	}
	if marker != "" {
		row = append(row, marker)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(jailDispatchRosterHeader+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stage {
		if err := os.MkdirAll(filepath.Join(f.sd, "reports", "worker"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func jailDispatchReceipt(t *testing.T, out string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &obj); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out, err)
	}
	return obj
}

func jailDispatchString(t *testing.T, obj map[string]any, key string) string {
	t.Helper()
	s, _ := obj[key].(string)
	if s == "" {
		t.Fatalf("receipt %v has no %s", obj, key)
	}
	return s
}

// jailDispatchStamp reads the pinned dispatch stamp back from the composed
// brief the run wrote into the briefs dir.
func jailDispatchStamp(t *testing.T, f *dispatchHcFixture) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
	if err != nil {
		t.Fatal(err)
	}
	stamp := ""
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "worker-") || !strings.HasSuffix(name, ".md") {
			continue
		}
		if stamp != "" {
			t.Fatalf("two composed briefs stand: %v", entries)
		}
		stamp = strings.TrimSuffix(strings.TrimPrefix(name, "worker-"), ".md")
	}
	if stamp == "" {
		t.Fatal("no composed brief was written")
	}
	return stamp
}

// TestDispatchHcJailScopesReceiptAndPointer is acceptance (target): the
// jailed dispatch's report, the last-report file and the pointer's current
// name the same scoped destination under the staged directory; the composed
// brief stays in the briefs dir; the stable task report is the scoped
// current name; the atomic publication discriminator keeps its place; the
// flat name never appears below the reports tree.
func TestDispatchHcJailScopesReceiptAndPointer(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	f := jailDispatchFixture(t, "claude", "", "ai-jail:v1:"+session, true, jailDispatchRules("idle", nil))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	receipt := jailDispatchReceipt(t, out)
	if receipt["wait_status"] != "submitted" {
		t.Fatalf("receipt=%v, want submitted", receipt)
	}
	jailDir := filepath.Join(f.sd, "reports", "worker")
	report := jailDispatchString(t, receipt, "report")
	if filepath.Dir(report) != jailDir {
		t.Fatalf("report=%s, want it inside the staged dir %s", report, jailDir)
	}
	if want := "worker-" + jailDispatchStamp(t, f) + ".md"; filepath.Base(report) != want {
		t.Fatalf("report name=%s, want the same %s the flat target uses", filepath.Base(report), want)
	}
	composed := jailDispatchString(t, receipt, "composed_prompt")
	if filepath.Dir(composed) != filepath.Join(f.sd, "briefs") {
		t.Fatalf("composed prompt=%s, want it in the briefs dir", composed)
	}
	taskReport := jailDispatchString(t, receipt, "task_report")
	if filepath.Dir(taskReport) != jailDir || filepath.Base(taskReport) != strings.TrimSuffix(filepath.Base(report), ".md")+".current.md" {
		t.Fatalf("task_report=%s, want the scoped current name beside %s", taskReport, report)
	}
	lastData, err := os.ReadFile(filepath.Join(f.sd, "last-report-worker"))
	if err != nil {
		t.Fatal(err)
	}
	if string(lastData) != report+"\n" {
		t.Fatalf("last-report-worker=%q, want the scoped report", lastData)
	}
	pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil {
		t.Fatal("missing pointer after the jailed dispatch")
	}
	if current, _ := pointer.Get("current"); current != report {
		t.Fatalf("pointer current=%v, want %s", current, report)
	}
	if !taskreport.PointerAtomicReport(pointer) {
		t.Fatal("the scoped pointer lost the atomic publication discriminator")
	}
	if v, ok := pointer.Get("history"); !ok || len(v.([]any)) != 0 {
		t.Fatalf("pointer history=%v, want empty on the first task", v)
	}
	entries, err := os.ReadDir(filepath.Join(f.sd, "reports"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != "worker" {
		t.Fatalf("reports tree=%v, want only the worker's scoped directory (no flat report)", entries)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestDispatchHcNoMarkerRowKeepsFlatTarget is the no-marker control on the
// same claude row shape: the report keeps the exact flat sd/reports name
// and no per-agent directory is created.
func TestDispatchHcNoMarkerRowKeepsFlatTarget(t *testing.T) {
	f := jailDispatchFixture(t, "claude", "", "", false, jailDispatchRules("idle", nil))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	receipt := jailDispatchReceipt(t, out)
	report := jailDispatchString(t, receipt, "report")
	if filepath.Dir(report) != filepath.Join(f.sd, "reports") {
		t.Fatalf("report=%s, want the flat target under %s", report, filepath.Join(f.sd, "reports"))
	}
	if _, err := os.Stat(filepath.Join(f.sd, "reports", "worker")); !os.IsNotExist(err) {
		t.Fatalf("a markerless dispatch created a per-agent dir (stat=%v)", err)
	}
	pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil {
		t.Fatal("missing pointer after the markerless dispatch")
	}
	if current, _ := pointer.Get("current"); current != report {
		t.Fatalf("pointer current=%v, want %s", current, report)
	}
}

// TestDispatchHcJailAmendKeepsScopedHistory is the amendment case: the new
// report and the prior one stay inside the scoped directory, the pointer's
// history keeps the prior report, and the stable task report keeps its
// scoped path.
func TestDispatchHcJailAmendKeepsScopedHistory(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	f := jailDispatchFixture(t, "claude", "", "ai-jail:v1:"+session, true, jailDispatchRules("idle", nil))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("dispatch: code=%d out=%s stderr=%s", code, out, errText)
	}
	first := jailDispatchString(t, jailDispatchReceipt(t, out), "report")
	firstTaskReport := jailDispatchString(t, jailDispatchReceipt(t, out), "task_report")
	if err := os.WriteFile(first, []byte("# first task report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.brief, []byte("# Goal\n\nAmend the task.\n# Owned files\n\nnone\n# Report\n\ndone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errText = f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 0 {
		t.Fatalf("amendment: code=%d out=%s stderr=%s", code, out, errText)
	}
	amended := jailDispatchReceipt(t, out)
	second := jailDispatchString(t, amended, "report")
	if second == first {
		t.Fatalf("the amendment reused the report path %s", second)
	}
	jailDir := filepath.Join(f.sd, "reports", "worker")
	if filepath.Dir(second) != jailDir || filepath.Dir(first) != jailDir {
		t.Fatalf("amended reports=%s and %s, want both inside %s", first, second, jailDir)
	}
	if got := jailDispatchString(t, amended, "task_report"); got != firstTaskReport {
		t.Fatalf("task_report=%s, want the stable scoped path %s", got, firstTaskReport)
	}
	pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil {
		t.Fatal("missing pointer after the amendment")
	}
	if current, _ := pointer.Get("current"); current != second {
		t.Fatalf("pointer current=%v, want %s", current, second)
	}
	v, ok := pointer.Get("history")
	if !ok {
		t.Fatal("the amendment dropped the pointer history")
	}
	found := false
	for _, item := range v.([]any) {
		if s, _ := item.(string); s == first {
			found = true
			if filepath.Dir(s) != jailDir {
				t.Fatalf("history entry %s left the scoped dir", s)
			}
		}
	}
	if !found {
		t.Fatalf("pointer history=%v, want the prior scoped report %s", v, first)
	}
	if !taskreport.PointerAtomicReport(pointer) {
		t.Fatal("the amended scoped pointer lost the atomic publication discriminator")
	}
}

// TestDispatchHcJailQueueKeepsAndRollsBackScopedPointer exercises the queue
// path, which takes the same target choice: a queued send that started
// publishes the scoped pointer, and one that was not sent restores the
// pointer and last-report to their prior (absent) state without leaving a
// scoped pointer behind.
func TestDispatchHcJailQueueKeepsAndRollsBackScopedPointer(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Run("started keeps the scoped pointer", func(t *testing.T) {
		f := jailDispatchFixture(t, "claude", "", "ai-jail:v1:"+session, true, jailDispatchRules("working",
			&fakecli.Rule{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`}))
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", "--queue")
		if code != 0 {
			t.Fatalf("queue: code=%d out=%s stderr=%s", code, out, errText)
		}
		report := jailDispatchString(t, jailDispatchReceipt(t, out), "report")
		if filepath.Dir(report) != filepath.Join(f.sd, "reports", "worker") {
			t.Fatalf("queued report=%s, want it inside the staged dir", report)
		}
		pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
		if pointer == nil {
			t.Fatal("missing pointer after the queued send")
		}
		if current, _ := pointer.Get("current"); current != report {
			t.Fatalf("pointer current=%v, want %s", current, report)
		}
	})
	t.Run("not-sent rolls the scoped pointer back", func(t *testing.T) {
		f := jailDispatchFixture(t, "claude", "", "ai-jail:v1:"+session, true, jailDispatchRules("working",
			&fakecli.Rule{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`}))
		code, _, errText := f.run(t, "worker", f.brief, "--no-wait", "--queue")
		if code != 4 || !strings.Contains(errText, "prompt submission failed") {
			t.Fatalf("code=%d stderr=%s, want exit 4 with the failed queue submission", code, errText)
		}
		if pointer := taskreport.ReadTaskReportPointer(f.sd, "worker"); pointer != nil {
			t.Fatalf("the failed queue left a pointer: %s", jailDumpPointer(pointer))
		}
		if _, err := os.Stat(filepath.Join(f.sd, "last-report-worker")); !os.IsNotExist(err) {
			t.Fatalf("the failed queue left a last-report (stat=%v)", err)
		}
		entries, err := os.ReadDir(filepath.Join(f.sd, "reports", "worker"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("the failed queue wrote into the scoped dir: %v", entries)
		}
	})
}

func jailDumpPointer(pointer *jsonjs.Object) string {
	return jsonjs.Stringify(pointer)
}

// TestDispatchHcJailNestedNameRefuses is the admitted-name rule: the scoped
// target derives from the roster name as one plain path element, so a
// slashed roster name that matches a staged nested tree still refuses —
// the opt-in cannot redirect the report to another subtree of the registry.
func TestDispatchHcJailNestedNameRefuses(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	f := newDispatchHcFixture(t, jailDispatchRules("idle", nil))
	row := []string{"sub/worker", "t7", "claude", "implementer", "anthropic", "0", "", "now", "claude-sonnet-4", "auto", "implementer", "", "", "--no-daemon", "high"}
	for len(row) < 20 {
		row = append(row, "")
	}
	row = append(row, "ai-jail:v1:"+session)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(jailDispatchRosterHeader+strings.Join(row, "\t")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.sd, "reports", "sub", "worker"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errText := f.run(t, "sub/worker", f.brief, "--no-wait")
	if code != 4 || !strings.Contains(errText, "not staged below this registry") {
		t.Fatalf("code=%d stderr=%q, want exit 4 with the unstaged refusal (out=%s)", code, errText, out)
	}
	if pointer := taskreport.ReadTaskReportPointer(f.sd, "sub/worker"); pointer != nil {
		t.Fatalf("the refusal published a pointer: %s", jailDumpPointer(pointer))
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("the refusal sent something: %#v", sends)
	}
}

// TestDispatchHcJailUnstagedAndMalformedRefuseWithoutSideEffects covers the
// refusals: a missing staged directory (exit 4, and nothing is created in
// its place), a malformed marker (exit 2), and a target whose components
// below the registry are symlinks. None sends, publishes a pointer, writes
// a composed brief or adopts the planted shape.
func TestDispatchHcJailUnstagedAndMalformedRefuseWithoutSideEffects(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		marker  string
		stage   func(t *testing.T, f *dispatchHcFixture)
		wantCod int
		wantMsg string
	}{
		{
			name:    "missing staged dir",
			marker:  "ai-jail:v1:" + session,
			stage:   nil,
			wantCod: 4,
			wantMsg: "not staged below this registry",
		},
		{
			name:   "symlinked target dir",
			marker: "ai-jail:v1:" + session,
			stage: func(t *testing.T, f *dispatchHcFixture) {
				real := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.MkdirAll(real, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, filepath.Join(f.sd, "reports", "worker")); err != nil {
					t.Fatal(err)
				}
			},
			wantCod: 4,
			wantMsg: "not staged below this registry",
		},
		{
			name:   "file planted at the target",
			marker: "ai-jail:v1:" + session,
			stage: func(t *testing.T, f *dispatchHcFixture) {
				if err := os.WriteFile(filepath.Join(f.sd, "reports", "worker"), []byte("planted\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantCod: 4,
			wantMsg: "not staged below this registry",
		},
		{
			name:   "symlinked reports level",
			marker: "ai-jail:v1:" + session,
			stage: func(t *testing.T, f *dispatchHcFixture) {
				real := filepath.Join(t.TempDir(), "elsewhere")
				if err := os.MkdirAll(filepath.Join(real, "reports", "worker"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(f.sd, "reports")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(real, "reports"), filepath.Join(f.sd, "reports")); err != nil {
					t.Fatal(err)
				}
			},
			wantCod: 4,
			wantMsg: "not staged below this registry",
		},
		{
			name:    "relative session",
			marker:  "ai-jail:v1:session/one",
			stage:   nil,
			wantCod: 2,
			wantMsg: "malformed",
		},
		{
			name:    "unknown marker version",
			marker:  "ai-jail:v2:" + session,
			stage:   nil,
			wantCod: 2,
			wantMsg: "malformed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := jailDispatchFixture(t, "claude", "", tc.marker, false, jailDispatchRules("idle", nil))
			if tc.stage != nil {
				tc.stage(t, f)
			}
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != tc.wantCod || !strings.Contains(errText, tc.wantMsg) {
				t.Fatalf("code=%d stderr=%q, want %d with %q (out=%s)", code, errText, tc.wantCod, tc.wantMsg, out)
			}
			if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
				t.Fatalf("the refusal sent something: %#v", sends)
			}
			if pointer := taskreport.ReadTaskReportPointer(f.sd, "worker"); pointer != nil {
				t.Fatalf("the refusal published a pointer: %s", jailDumpPointer(pointer))
			}
			if _, err := os.Stat(filepath.Join(f.sd, "last-report-worker")); !os.IsNotExist(err) {
				t.Fatalf("the refusal wrote last-report (stat=%v)", err)
			}
			briefs, err := os.ReadDir(filepath.Join(f.sd, "briefs"))
			if err != nil {
				t.Fatal(err)
			}
			if len(briefs) != 0 {
				t.Fatalf("the refusal wrote into the briefs dir: %v", briefs)
			}
		})
	}
}

// TestDispatchHcJailScratchRefusedBeforeCreate is the jail+scratch refusal:
// a jailed row that would take the scratch reports dir refuses before any
// scratch level is checked or created, with no pointer and nothing sent.
// The same row without the marker keeps the historic scratch target.
func TestDispatchHcJailScratchRefusedBeforeCreate(t *testing.T) {
	session := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	workerCwd := filepath.Join(t.TempDir(), "workdir")
	if err := os.MkdirAll(workerCwd, 0o700); err != nil {
		t.Fatal(err)
	}
	f := jailDispatchFixture(t, "codex", workerCwd, "ai-jail:v1:"+session, true, jailDispatchRules("idle", nil))
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 2 || !strings.Contains(errText, "scratch reports dir") {
		t.Fatalf("code=%d stderr=%q, want exit 2 with the scratch refusal (out=%s)", code, errText, out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "soho")); !os.IsNotExist(err) {
		t.Fatalf("the refusal created the scratch tree (stat=%v)", err)
	}
	if pointer := taskreport.ReadTaskReportPointer(f.sd, "worker"); pointer != nil {
		t.Fatalf("the refusal published a pointer: %s", jailDumpPointer(pointer))
	}
	if sends := hcSends(f.hcCalls(t)); len(sends) != 0 {
		t.Fatalf("the refusal sent something: %#v", sends)
	}
	f.assertHcNeverTouchedHerdr(t)
	// The historic scratch behavior is unchanged for the same row with no
	// marker: the report and the composed brief take the scratch dir.
	f2 := jailDispatchFixture(t, "codex", workerCwd, "", false, jailDispatchRules("idle", nil))
	code, out, errText = f2.run(t, "worker", f2.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("control: code=%d out=%s stderr=%s", code, out, errText)
	}
	report := jailDispatchString(t, jailDispatchReceipt(t, out), "report")
	if !strings.HasPrefix(report, filepath.Join(f2.root, "soho")+string(filepath.Separator)) {
		t.Fatalf("control report=%s, want the historic scratch target under %s", report, filepath.Join(f2.root, "soho"))
	}
}
