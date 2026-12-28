package wait

// SOH-587 stage b1: the settle-time verification of the Verify: lines. The
// fixtures settle a report like the metrics ones, with a composed brief that
// carries the Worktree: line and the Verify: lines under test, and drive
// WaitFor once (or twice for the one-run-per-report rule). The commands are
// the real, fast system ones (true, false, echo, pwd, sleep, touch): the
// gate starts them from the wait process's own environment, so they resolve
// through the host PATH.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// verifyCriticalRoster is the implementer roster with the critical role the
// verification also runs for (SOH-587 decision 1).
const verifyCriticalRoster = "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tp0a\tclaude\tcritical-implementer\tanthropic\t\t\t20260930T210000\tclaude-opus\ttask\tcritical-implementer\tcritical\t0\t0\thigh\n"

// verifyRosterWithCwd is the metrics implementer roster with the worker's
// cwd (column 6) set: where the verification runs when the brief carries no
// Worktree: line.
func verifyRosterWithCwd(cwd string) string {
	return strings.Replace(metricsImplementerRoster, "anthropic\t\t\t20260930T210000", "anthropic\t\t"+cwd+"\t20260930T210000", 1)
}

// verifyBrief is the composed brief of the fixtures: the Type line the
// metrics reader expects, an optional Worktree: line and the Verify: lines
// under test.
func verifyBrief(worktree, verifyLines string) string {
	body := "# Brief — verify probe\n\nType: backend\n\n"
	if worktree != "" {
		body += "Worktree: " + worktree + "\n\n"
	}
	return body + verifyLines + "\n"
}

type verifyFixture struct {
	sd     string
	ctx    *core.Config
	env    platform.Env
	report string
	base   string
}

func newVerifyFixture(t *testing.T, roster, reportBody, brief string) *verifyFixture {
	t.Helper()
	f := newQueuedProbeFixture(t, "idle", "5", "done screen\n", nil)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(f.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(reportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if brief != "" {
		if err := os.WriteFile(filepath.Join(filepath.Dir(report), "worker.brief.md"), []byte(brief), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.env["HERDR_WORKSPACE_ID"] = "ws"
	return &verifyFixture{sd: f.sd, ctx: f.ctx, env: f.env, base: filepath.Dir(filepath.Dir(f.sd)), report: report}
}

func (f *verifyFixture) set(key, value string) {
	f.ctx.Entries[key] = core.ConfigEntry{Value: value}
}

// run drives WaitFor once with the friction log captured beside the state
// dir; it returns stdout, stderr, the friction log and the exit code.
func (f *verifyFixture) run(t *testing.T) (string, string, string, int) {
	t.Helper()
	friction := filepath.Join(f.base, "friction.log")
	oldFriction := frictionLogFile
	SetFrictionLogFile(friction)
	var stdout, stderr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stdout, &stderr
	code := WaitFor([]string{"worker"}, f.sd, f.ctx, f.env, 5000, false, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	SetFrictionLogFile(oldFriction)
	flog, _ := os.ReadFile(friction)
	return stdout.String(), stderr.String(), string(flog), code
}

// resetVerifyConfigWarned gives each test its own once-per-run warning state:
// the map is process-wide, and one `soho wait` process is one run.
func resetVerifyConfigWarned(t *testing.T) {
	t.Helper()
	old := verifyConfigWarned
	verifyConfigWarned = map[string]bool{}
	t.Cleanup(func() { verifyConfigWarned = old })
}

// verifyPOSIXOnly skips on Windows: the commands of this stage are the real
// POSIX ones the card names (true, false, echo, pwd, sleep, touch), and the
// gate runs them through the host PATH. The refusal paths that never run a
// command are tested there too; the command paths stay for the host suites.
func verifyPOSIXOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Verify: commands of SOH-587 stage b1 are POSIX programs")
	}
}

// verifyDoneLine parses the settled wait line out of the wait output.
func verifyDoneLine(t *testing.T, out string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, `"status":"done"`) {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("done line is not JSON: %v: %q", err, line)
		}
		return value
	}
	t.Fatalf("no done line in wait output: %q", out)
	return nil
}

func verifyItems(t *testing.T, value map[string]any) []map[string]any {
	t.Helper()
	raw, ok := value["verify"]
	if !ok {
		t.Fatalf("wait line has no verify field: %v", value)
	}
	array, ok := raw.([]any)
	if !ok {
		t.Fatalf("verify is not an array: %v", raw)
	}
	items := make([]map[string]any, 0, len(array))
	for _, entry := range array {
		item, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("verify entry is not an object: %v", entry)
		}
		items = append(items, item)
	}
	return items
}

func verifyEvidenceDir(t *testing.T, value map[string]any) string {
	t.Helper()
	dir, ok := value["verify_log"].(string)
	if !ok || dir == "" {
		t.Fatalf("wait line has no verify_log: %v", value)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("verify_log %q is not a directory: %v", dir, err)
	}
	return dir
}

func gateEvidenceJSON(t *testing.T, dir string, n int, name string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(n)+"."+name))
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("%s is not JSON: %v: %q", name, err, data)
	}
	return value
}

func assertVerified(t *testing.T, item map[string]any, line int, command string) {
	t.Helper()
	if got := item["line"]; got != float64(line) {
		t.Fatalf("line = %v, want %d", got, line)
	}
	if got := item["command"]; got != command {
		t.Fatalf("command = %v, want %q", got, command)
	}
	if got := item["status"]; got != "verified" {
		reason, _ := item["reason"]
		t.Fatalf("status = %v (reason %v), want verified", got, reason)
	}
	if _, hasReason := item["reason"]; hasReason {
		t.Fatalf("a verified item carries a reason: %v", item)
	}
}

func assertStatus(t *testing.T, item map[string]any, status, reason string) {
	t.Helper()
	if got := item["status"]; got != status {
		t.Fatalf("status = %v (reason %v), want %s", got, item["reason"], status)
	}
	if got := item["reason"]; got != reason {
		t.Fatalf("reason = %v, want %q", got, reason)
	}
}

func TestVerifyExitExpectations(t *testing.T) { // mutation: dropping the exit comparison verifies every exit
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok\nVerify: false → exit 1\nVerify: true → exit 1\nVerify: false → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 4 {
		t.Fatalf("want 4 items, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "true")
	assertVerified(t, items[1], 8, "false")
	assertStatus(t, items[2], "failed", "exit 0, expected 1")
	assertStatus(t, items[3], "failed", "exit 1, expected 0")
	evidence := verifyEvidenceDir(t, value)
	for n := 1; n <= 4; n++ {
		result := gateEvidenceJSON(t, evidence, n, "result.json")
		if result["wait_joined"] != true {
			t.Fatalf("item %d result = %v, want wait_joined", n, result)
		}
	}
}

func TestVerifyTextExpectations(t *testing.T) { // mutation: the text comparison ignores case or reads one stream only
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: echo hello → hello\nVerify: echo hello → goodbye\nVerify: echo Hello → hello")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 3 {
		t.Fatalf("want 3 items, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "echo hello")
	assertStatus(t, items[1], "failed", "output lacks goodbye")
	// The expectation is case-sensitive: "Hello" is not "hello".
	assertStatus(t, items[2], "failed", "output lacks hello")
}

func TestVerifyTimeout(t *testing.T) { // mutation: not reading verify_timeout_seconds keeps the 300s default
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: sleep 30 → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	f.set("verify_timeout_seconds", "1")
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	assertStatus(t, items[0], "not-run", "timeout")
	evidence := verifyEvidenceDir(t, value)
	command := gateEvidenceJSON(t, evidence, 1, "command.json")
	if command["bound"] != "1s" {
		t.Fatalf("command.json bound = %v, want 1s", command["bound"])
	}
	result := gateEvidenceJSON(t, evidence, 1, "result.json")
	if result["context_expired"] != true || result["wait_joined"] != true {
		t.Fatalf("result = %v, want the bound expired and the process joined", result)
	}
	// The process the bound ended is reaped: on Unix the termination signal
	// is recorded; Windows ends the direct child without a signal name.
	if runtime.GOOS != "windows" && result["signal"] == "" {
		t.Fatalf("result = %v, want the terminating signal recorded", result)
	}
}

func TestVerifyMissingWorktree(t *testing.T) { // mutation: a missing worktree runs in another directory anyway
	resetVerifyConfigWarned(t)
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	brief := verifyBrief(missing, "Verify: true → ok\nVerify: echo hi → hi")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %v", len(items), items)
	}
	reason := "worktree " + missing + " does not exist"
	assertStatus(t, items[0], "not-run", reason)
	assertStatus(t, items[1], "not-run", reason)
	// No evidence exists: nothing ran, and the log directory is empty.
	entries, err := os.ReadDir(verifyEvidenceDir(t, value))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("evidence directory holds %d entries, want none", len(entries))
	}
}

func TestVerifyShellSyntaxRefused(t *testing.T) { // mutation: dropping the shell-syntax check runs the operator as an argument
	resetVerifyConfigWarned(t)
	cases := []struct {
		name    string
		command func(marker string) string
		token   string
	}{
		{"and-and", func(m string) string { return "touch " + m + " && echo done" }, "&&"},
		{"or-or", func(m string) string { return "touch " + m + " || echo done" }, "||"},
		{"pipe", func(m string) string { return "echo done | touch " + m }, "|"},
		{"semicolon", func(m string) string { return "true; touch " + m }, ";"},
		{"output-redirect", func(m string) string { return "echo done > " + m }, ">"},
		{"input-redirect", func(m string) string { return "cat " + m + " < " + m }, "<"},
		{"command-substitution", func(m string) string { return "touch $(echo " + m + ")" }, "$("},
		{"backtick", func(m string) string { return "touch `echo " + m + "`" }, "`"},
		// The leftmost construct names the reason.
		{"leftmost", func(m string) string { return "true; touch " + m + " && echo done" }, ";"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "marker")
			brief := verifyBrief(dir, "Verify: "+tc.command(marker)+" → ok")
			f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
			out, _, _, code := f.run(t)
			if code != 0 {
				t.Fatalf("code=%d", code)
			}
			value := verifyDoneLine(t, out)
			items := verifyItems(t, value)
			if len(items) != 1 {
				t.Fatalf("want 1 item, got %d: %v", len(items), items)
			}
			assertStatus(t, items[0], "not-run", "shell syntax is not run ("+tc.token+")")
			if _, err := os.Lstat(marker); err == nil {
				t.Fatal("the refused command ran: the marker exists")
			}
		})
	}
}

func TestVerifyOffRunsNothing(t *testing.T) { // mutation: dropping the verify=off gate runs with verify off
	resetVerifyConfigWarned(t)
	marker := filepath.Join(t.TempDir(), "marker")
	brief := verifyBrief(t.TempDir(), "Verify: touch "+marker+" → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	f.set("verify", "off")
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	if _, ok := value["verify"]; ok {
		t.Fatalf("verify=off still sets verify: %v", value)
	}
	if _, ok := value["verify_log"]; ok {
		t.Fatalf("verify=off still sets verify_log: %v", value)
	}
	if _, err := os.Lstat(marker); err == nil {
		t.Fatal("verify=off ran the command")
	}
	if _, err := os.Stat(filepath.Join(f.sd, "verify")); err == nil {
		t.Fatal("verify=off created the evidence directory")
	}
}

func TestVerifyWarnRuns(t *testing.T) {
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	f.set("verify", "warn")
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "true")
}

func TestVerifyOtherRoleRunsNothing(t *testing.T) { // mutation: dropping the role gate runs every role
	resetVerifyConfigWarned(t)
	marker := filepath.Join(t.TempDir(), "marker")
	brief := verifyBrief(t.TempDir(), "Verify: touch "+marker+" → ok")
	f := newVerifyFixture(t, metricsReviewerRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	if _, ok := value["verify"]; ok {
		t.Fatalf("a reviewer settles with a verify field: %v", value)
	}
	if _, err := os.Lstat(marker); err == nil {
		t.Fatal("a reviewer ran the command")
	}
}

func TestVerifyCriticalImplementerRuns(t *testing.T) { // mutation: only implementer runs and critical-implementer stays out
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, verifyCriticalRoster, metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "true")
}

func TestVerifyOncePerReport(t *testing.T) { // mutation: dropping the claim runs a settled report twice
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	out1, _, _, code1 := f.run(t)
	if code1 != 0 {
		t.Fatalf("code=%d", code1)
	}
	if len(verifyItems(t, verifyDoneLine(t, out1))) != 1 {
		t.Fatal("the first settle did not verify")
	}
	// The claim file names the report it claimed for, created exclusively.
	claim, err := os.ReadFile(verifyClaimFile(f.sd, "worker", f.report))
	if err != nil {
		t.Fatal(err)
	}
	if string(claim) != f.report+"\n" {
		t.Fatalf("claim = %q, want %q", claim, f.report+"\n")
	}
	out2, _, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("code=%d", code2)
	}
	value2 := verifyDoneLine(t, out2)
	if _, ok := value2["verify"]; ok {
		t.Fatalf("the second settle ran the verification again: %v", value2)
	}
	// One evidence directory: a second run would leave a second one (or a
	// refusal inside the same one).
	entries, err := os.ReadDir(filepath.Join(f.sd, "verify"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("verify dir holds %d entries, want 1: %v", len(entries), entries)
	}
}

func TestVerifyNewReportRunsAgain(t *testing.T) { // mutation: the claim blocks a new report too
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	if _, _, _, code := f.run(t); code != 0 {
		t.Fatalf("code=%d", code)
	}
	// A new report is a new task: the marker of the old one must not block it.
	report2 := filepath.Join(f.sd, "reports", "worker2.md")
	if err := os.WriteFile(report2, []byte(metricsImplementerReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(report2), "worker2.brief.md"), []byte(brief), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(report2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	if _, ok := value["verify"]; !ok {
		t.Fatalf("a new report did not run the verification: %v", value)
	}
}

func TestVerifyWorktreeLineIsTheCwd(t *testing.T) { // mutation: the worktree line is ignored and the roster cwd wins
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	worktree := t.TempDir()
	other := t.TempDir()
	brief := verifyBrief(worktree, "Verify: pwd → "+worktree+"\nVerify: pwd → "+other)
	f := newVerifyFixture(t, verifyRosterWithCwd(other), metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "pwd")
	assertStatus(t, items[1], "failed", "output lacks "+other)
	// The evidence records the worktree as the command's cwd.
	command := gateEvidenceJSON(t, verifyEvidenceDir(t, value), 1, "command.json")
	if command["cwd"] != worktree {
		t.Fatalf("command.json cwd = %v, want %q", command["cwd"], worktree)
	}
}

func TestVerifyRosterCwdIsTheFallback(t *testing.T) { // mutation: without the worktree line nothing resolves and every item refuses
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	rosterCwd := t.TempDir()
	brief := verifyBrief("", "Verify: pwd → "+rosterCwd)
	f := newVerifyFixture(t, verifyRosterWithCwd(rosterCwd), metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	// Without a Worktree: line the brief starts at the Verify: line on line 5.
	assertVerified(t, items[0], 5, "pwd")
}

func TestVerifyFencedWorktreeLineIsIgnored(t *testing.T) { // mutation: the fence mask is dropped and a fenced Worktree: line wins
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	rosterCwd := t.TempDir()
	fenced := t.TempDir()
	brief := "# Brief — verify probe\n\nType: backend\n\n```\nWorktree: " + fenced + "\n```\n\nVerify: pwd → " + rosterCwd + "\n"
	f := newVerifyFixture(t, verifyRosterWithCwd(rosterCwd), metricsImplementerReport, brief)
	out, _, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	// The Verify: line sits on line 9; the fenced Worktree: line is ignored,
	// so the command runs in the roster cwd and finds it.
	assertVerified(t, items[0], 9, "pwd")
}

func TestVerifyInvalidConfigKeepsDefaults(t *testing.T) { // mutation: an invalid value is honored instead of the default
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	brief := verifyBrief(dir, "Verify: true → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	f.set("verify", "maybe")
	f.set("verify_timeout_seconds", "abc")
	out, errText, flog, code := f.run(t)
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	// Both invalid values warn once, with the default standing.
	for _, want := range []string{
		"soho: warning: invalid value 'maybe' for verify; using the default on",
		"soho: warning: invalid value 'abc' for verify_timeout_seconds; using the default 300",
	} {
		if n := strings.Count(errText, want); n != 1 {
			t.Fatalf("want the warning exactly once (%d), got %d: stderr=%q", 1, n, errText)
		}
		if n := strings.Count(flog, want[len("soho: warning: "):]); n != 1 {
			t.Fatalf("friction log must carry the warning exactly once: %q", flog)
		}
	}
	// The default on runs the verification, with the default 300s bound.
	value := verifyDoneLine(t, out)
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items), items)
	}
	assertVerified(t, items[0], 7, "true")
	command := gateEvidenceJSON(t, verifyEvidenceDir(t, value), 1, "command.json")
	if command["bound"] != "5m0s" {
		t.Fatalf("command.json bound = %v, want the default 5m0s", command["bound"])
	}
}

func TestVerifyInvalidWorktreeLineRefuses(t *testing.T) { // mutation: an invalid Worktree line is treated as absent
	resetVerifyConfigWarned(t)
	rosterCwd := t.TempDir()
	cases := []struct {
		name string
		line string
	}{
		{"relative", "Worktree: relative/dir"},
		{"unclosed-backtick", "Worktree: `/absolute/never-closed"},
		{"empty-value", "Worktree:"},
		{"empty-value-spaces", "Worktree:    "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "marker")
			brief := "# Brief — verify probe\n\nType: backend\n\n" + tc.line + "\n\nVerify: touch " + marker + " → ok\n"
			// The roster cwd exists: F1 is that the invalid line must not
			// fall back to it and run there.
			f := newVerifyFixture(t, verifyRosterWithCwd(rosterCwd), metricsImplementerReport, brief)
			out, _, _, code := f.run(t)
			if code != 0 {
				t.Fatalf("code=%d", code)
			}
			value := verifyDoneLine(t, out)
			items := verifyItems(t, value)
			if len(items) != 1 {
				t.Fatalf("want 1 item, got %d: %v", len(items), items)
			}
			assertStatus(t, items[0], "not-run", "Worktree line is not an absolute path")
			if _, err := os.Lstat(marker); err == nil {
				t.Fatal("the invalid Worktree line ran the command in another directory")
			}
		})
	}
}

func TestVerifyTwoReportsSameSecond(t *testing.T) { // mutation: the evidence directory is not unique per run
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	// Freeze the clock so both settles land in the same second: the two runs
	// must still get unique evidence directories (F2), and the second run
	// must never read the first one's result.
	oldNow := platform.Now
	frozen := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	platform.Now = func() time.Time { return frozen }
	t.Cleanup(func() { platform.Now = oldNow })
	dir := t.TempDir()
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, verifyBrief(dir, "Verify: true → ok"))
	out1, _, _, code1 := f.run(t)
	if code1 != 0 {
		t.Fatalf("code=%d", code1)
	}
	value1 := verifyDoneLine(t, out1)
	items1 := verifyItems(t, value1)
	if len(items1) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items1), items1)
	}
	assertVerified(t, items1[0], 7, "true")
	// The second report, same second: false → ok must FAIL, not inherit the
	// first run's evidence.
	report2 := filepath.Join(f.sd, "reports", "worker2.md")
	if err := os.WriteFile(report2, []byte(metricsImplementerReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(report2), "worker2.brief.md"), []byte(verifyBrief(dir, "Verify: false → ok")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(report2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out2, _, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("code=%d", code2)
	}
	value2 := verifyDoneLine(t, out2)
	items2 := verifyItems(t, value2)
	if len(items2) != 1 {
		t.Fatalf("want 1 item, got %d: %v", len(items2), items2)
	}
	assertStatus(t, items2[0], "failed", "exit 1, expected 0")
	log1, _ := value1["verify_log"].(string)
	log2, _ := value2["verify_log"].(string)
	if log1 == "" || log1 == log2 {
		t.Fatalf("the two runs share the evidence directory %q", log1)
	}
}

func TestVerifyConcurrentWaitsRunOnce(t *testing.T) { // mutation: a claim without O_EXCL lets both waits run
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	// mktemp creates one uniquely-named file per run, so the run files in
	// the worktree count the runs without any shell.
	brief := verifyBrief(dir, "Verify: mktemp "+dir+"/run-XXXXXX → ok")
	f := newVerifyFixture(t, metricsImplementerRoster, metricsImplementerReport, brief)
	// Two goroutines settle the same report at once: the exclusive claim
	// leaves exactly one of them running the commands.
	lines := make([]*jsonjs.Object, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			obj := jsonjs.O("agent", "worker", "status", "done", "report", f.report)
			checkVerify(f.sd, "worker", f.report, "implementer", obj, f.ctx, f.env)
			lines[i] = obj
		}(i)
	}
	close(start)
	wg.Wait()
	// The command ran exactly once: exactly one run file in the worktree.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "run-") {
			runs++
		}
	}
	if runs != 1 {
		t.Fatalf("the command ran %d times, want exactly 1", runs)
	}
	// Exactly one line carries verify, and its item verified.
	carrying := 0
	for i, obj := range lines {
		raw, ok := obj.Get("verify")
		if !ok {
			continue
		}
		carrying++
		array, _ := raw.([]any)
		if len(array) != 1 {
			t.Fatalf("line %d: verify = %v", i, raw)
		}
		item, _ := array[0].(*jsonjs.Object)
		if item == nil {
			t.Fatalf("line %d: verify item is not an object: %v", i, array[0])
		}
		status, _ := item.Get("status")
		if status != "verified" {
			t.Fatalf("line %d: status = %v, want verified", i, status)
		}
	}
	if carrying != 1 {
		t.Fatalf("%d lines carry verify, want exactly 1", carrying)
	}
	// One claim file per report.
	claims, err := filepath.Glob(filepath.Join(f.sd, "wait", "worker.verify-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Fatalf("%d claim files, want 1: %v", len(claims), claims)
	}
}

func TestVerifyGateRefusalNeverReadsStaleResult(t *testing.T) { // mutation: the gate refusal reads the planted result anyway
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	// The fabricated state of the review probe: evidence files of a previous
	// exit-0 run already sit in the item's directory. The gate refuses on
	// the existing files; the planted result must never be read.
	stale := `{"pid":4242,"started":"2026-12-06T00:00:00Z","completed":"2026-12-06T00:00:00Z","execution_bound":"30s","native_exit":0,"signal":"","context_expired":false,"wait_joined":true,"wait_error":"","start_error":""}`
	cases := []struct {
		name    string
		plant   []string
		command string
		exit    int
		want    string
		reason  string
	}{
		{"result-only", []string{"1.result.json"}, "false", 0, "not-run", "already exists"},
		{"all-four", []string{"1.command.json", "1.stdout", "1.stderr", "1.result.json"}, "false", 0, "not-run", "already exists"},
		{"command-only", []string{"1.command.json"}, "false", 0, "not-run", "already exists"},
		// Controls: a clean directory runs the command, and the program's own
		// exit 2 stays distinct from the gate's refusal (exit 2 with empty
		// stderr is the program's, read and compared like any other exit).
		{"clean-control", nil, "false", 0, "failed", "exit 1, expected 0"},
		{"native-exit-two", nil, "grep", 3, "failed", "exit 2, expected 3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logDir := t.TempDir()
			for _, name := range tc.plant {
				if err := os.WriteFile(filepath.Join(logDir, name), []byte(stale), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			v := briefverify.Verify{Line: 7, Command: tc.command, Expect: "exit", ExitCode: tc.exit}
			item := runVerifyItem(dir, logDir, "worker", 1, v, 30*time.Second, nil)
			status, reason := verifyItemFields(t, item)
			if status != tc.want {
				t.Fatalf("status = %q (reason %q), want %q", status, reason, tc.want)
			}
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.reason)
			}
		})
	}
}

// E3: a gate that ended on the queue wait limit is not-run with the
// queue reason, never failed and never a plain timeout.
func TestVerifyQueueWaitExpiryIsNotRun(t *testing.T) {
	v := briefverify.Verify{Line: 7, Command: "soho queue run -- go test ./x", Expect: "exit", ExitCode: 0}
	item := compareGateOutcome(v, gateResult{ContextExpired: true, QueueWaitExpired: true, QueueWaitReason: "no turn in the queue after 2h0m0s", NativeExit: -1}, filepath.Join(t.TempDir(), "1"))
	status, reason := verifyItemFields(t, item)
	if status != "not-run" || reason != "no turn in the queue after 2h0m0s" {
		t.Fatalf("status=%q reason=%q, want not-run with the queue reason", status, reason)
	}
	// Without a gate-written reason the default 2-hour reason stands.
	item = compareGateOutcome(v, gateResult{ContextExpired: true, QueueWaitExpired: true}, filepath.Join(t.TempDir(), "1"))
	status, reason = verifyItemFields(t, item)
	if status != "not-run" || reason != "no turn in the queue after 2h0m0s" {
		t.Fatalf("status=%q reason=%q", status, reason)
	}
}

// E1: two Verify lines, one after the other, each waiting longer
// than the gate bound and running after the turn, both verify.
func TestVerifyTwoQueuedLinesBothVerify(t *testing.T) {
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "waiter.sh")
	body := "#!/bin/sh\n" +
		"printf 'waiting %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\" > \"$SOHO_TURN_FILE.tmp\" && mv \"$SOHO_TURN_FILE.tmp\" \"$SOHO_TURN_FILE\"\n" +
		"sleep 1.3\n" +
		"printf 'running %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\" > \"$SOHO_TURN_FILE.tmp\" && mv \"$SOHO_TURN_FILE.tmp\" \"$SOHO_TURN_FILE\"\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	logDir := t.TempDir()
	for _, n := range []int{1, 2} {
		v := briefverify.Verify{Line: n, Command: script, Expect: "exit", ExitCode: 0}
		item := runVerifyItem(dir, logDir, "worker", n, v, time.Second, nil)
		status, reason := verifyItemFields(t, item)
		if status != "verified" {
			t.Fatalf("item %d: status=%q reason=%q, want verified", n, status, reason)
		}
	}
}
