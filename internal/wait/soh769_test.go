package wait

// SOH-769: `soho wait --format concise|detailed` (default detailed) through
// one writer object (output.go) built at flag parsing and handed only to the
// emit seams. The concise lines below are the settled field set {agent,
// status, report, verdict, verdict_effective, partial, findings, warnings}
// kept in that order when present and non-empty (verdict_effective and
// partial ride right after verdict, stage b review F2); the detailed
// controls are the lines the baseline printed (the emit seams are pure
// pass-throughs for the zero writer, and the existing wait suite pins the
// same detailed lines). Every test drives the real CmdWait/CmdStatus entry
// points, so the flag parse and the writer are exercised together.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh769RunWait runs CmdWait with the fixture's config and env and returns
// the captured stdout, stderr and exit code.
func soh769RunWait(t *testing.T, cwd string, ctx *core.Config, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := CmdWait(argv, ctx, env, cwd)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), errOut.String()
}

// soh769Normalize replaces a fixture's state directory in captured output so
// two runs on two fixtures can be compared byte for byte. The output is JSON,
// so on Windows the directory appears with its separators escaped; there the
// rest of a path under it is spelled with "/" too, as the wanted lines are.
func soh769Normalize(out, sd string) string {
	if runtime.GOOS != "windows" {
		return strings.ReplaceAll(out, sd, "<sd>")
	}
	parts := strings.Split(out, strings.ReplaceAll(sd, `\`, `\\`))
	for i := 1; i < len(parts); i++ {
		tail, rest, _ := strings.Cut(parts[i], `"`)
		parts[i] = strings.ReplaceAll(tail, `\\`, "/") + `"` + rest
	}
	return strings.Join(parts, "<sd>")
}

// soh769Exit2 runs fn and requires the usage refusal: a *platform.ExitError
// with code 2 and the named message (never a return, never another panic,
// never a different exit-2 failure downstream). It requires the stdout
// written before the refusal to stay empty: an invalid --format exits
// before any wait runs.
func soh769Exit2(t *testing.T, what, wantMsg string, run func()) {
	t.Helper()
	var out, errOut bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := 0
	msg := ""
	func() {
		defer func() {
			r := recover()
			exitErr, ok := r.(*platform.ExitError)
			if !ok {
				t.Fatalf("%s: recovered %v (code %d), want a *platform.ExitError usage refusal", what, r, code)
			}
			code = exitErr.Code
			msg = exitErr.Msg
		}()
		run()
	}()
	if code != 2 {
		t.Fatalf("%s: exit code %d, want 2 (stdout %q stderr %q)", what, code, out.String(), errOut.String())
	}
	if !strings.Contains(msg, wantMsg) {
		t.Fatalf("%s: refusal message %q, want it to contain %q", what, msg, wantMsg)
	}
	if out.Len() != 0 {
		t.Fatalf("%s: refused after writing stdout %q; the refusal must precede any wait output", what, out.String())
	}
}

// soh769TopKeys returns the top-level keys of a JSON object line in order,
// by walking it once: a key is a string immediately followed by ':' at
// nesting depth 0.
func soh769TopKeys(t *testing.T, line string) []string {
	t.Helper()
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
		return nil
	}
	body := line[1 : len(line)-1]
	var keys []string
	depth := 0
	inString := false
	escaped := false
	key := ""
	wantKey := true
	for i := 0; i < len(body); i++ {
		c := body[i]
		if inString {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			} else if wantKey && depth == 0 {
				key += string(c)
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			if wantKey && depth == 0 {
				key = ""
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ':':
			if depth == 0 && key != "" {
				keys = append(keys, key)
				key = ""
				wantKey = false
			}
		case ',':
			if depth == 0 {
				wantKey = true
			}
		}
	}
	return keys
}

func soh769EqualKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestSoh769FormatDoneLineBothFormats covers the done emitter: the concise
// line keeps exactly agent, status, report, verdict, verdict_effective and
// findings (the count rides even at zero) in that order, and drops severity,
// every other accreted field and the absent partial count; the detailed
// control is byte-identical between the default run and the explicit
// --format detailed run.
func TestSoh769FormatDoneLineBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		rules := []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":5}}}`},
			{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true, Stdout: "done screen\n"},
		}
		f := newStatusViewFixture(t, "worker\tp0a\tclaude\treviewer\t\t\t\t\t\t\t\t\n", rules)
		report := filepath.Join(f.sd, "reports", "worker.md")
		if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(report, []byte(reviewReportBody(0, 0, 0, 0, "pass")), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		argv := append([]string{"worker", "--timeout", "5000"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 0 {
			t.Fatalf("done wait exit=%d stdout=%q stderr=%q, want 0", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	// Detailed control: the default run and the explicit detailed run are
	// byte-identical once the fixture paths are normalized.
	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	if defaultOut != detailedOut {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
	}
	for _, want := range []string{`"verdict":"pass"`, `"findings":0`, `"severity"`, `"verdict_effective":"pass"`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed done line is missing %s: %s", want, detailedOut)
		}
	}

	// Concise: exactly the settled field set, in order, with the counts.
	conciseOut := run(t, "--format", "concise")
	wantConcise := `{"agent":"worker","status":"done","report":"<sd>/reports/worker.md","verdict":"pass","verdict_effective":"pass","findings":0}` + "\n"
	if conciseOut != wantConcise {
		t.Fatalf("concise done line=%s, want %s", conciseOut, wantConcise)
	}
}

// TestSoh769FormatDonePartialItemBothFormats covers the stage b review F2
// case: a report carrying a partial item has verdict_effective fail in the
// detailed line even though the report header says pass; the concise line
// keeps verdict, verdict_effective and partial right after each other (in
// the settled order, before findings), so a concise reader never sees pass
// where the detailed line says fail. The detailed control is byte-identical
// between the default run and the explicit detailed run.
func TestSoh769FormatDonePartialItemBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		rules := []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":5}}}`},
			{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true, Stdout: "done screen\n"},
		}
		f := newStatusViewFixture(t, "worker\tp0a\tclaude\treviewer\t\t\t\t\t\t\n", rules)
		report := filepath.Join(f.sd, "reports", "worker.md")
		if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
			t.Fatal(err)
		}
		body := reviewReportBody(0, 0, 0, 0, "pass") + "- [partial] one item still open\n"
		if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		argv := append([]string{"worker", "--timeout", "5000"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 0 {
			t.Fatalf("done wait exit=%d stdout=%q stderr=%q, want 0", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	// Detailed control: the default run and the explicit detailed run are
	// byte-identical once the fixture paths are normalized, and the partial
	// item turns the effective verdict fail under the pass header.
	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	if defaultOut != detailedOut {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
	}
	for _, want := range []string{`"verdict":"pass"`, `"verdict_effective":"fail"`, `"partial":1`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed done line is missing %s: %s", want, detailedOut)
		}
	}

	// Concise: verdict, verdict_effective and partial ride in that order,
	// right after report and before findings.
	conciseOut := run(t, "--format", "concise")
	wantConcise := `{"agent":"worker","status":"done","report":"<sd>/reports/worker.md","verdict":"pass","verdict_effective":"fail","partial":1,"findings":0}` + "\n"
	if conciseOut != wantConcise {
		t.Fatalf("concise done line=%s, want %s", conciseOut, wantConcise)
	}
}

// TestSoh769FormatGoneWorkerBothFormats covers the ended-worker emitter:
// the concise line keeps agent and status (the gone line's report is empty,
// so report drops), and the detailed control is unchanged.
func TestSoh769FormatGoneWorkerBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		rules := []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stderr: `{"error":{"code":"agent_not_found"}}`, Code: 137},
		}
		f := newStatusViewFixture(t, "worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n", rules)
		argv := append([]string{"worker", "--timeout", "5000"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 6 {
			t.Fatalf("gone wait exit=%d stdout=%q stderr=%q, want 6", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	if defaultOut != detailedOut {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
	}
	if !strings.Contains(detailedOut, `"status":"gone"`) {
		t.Fatalf("detailed gone line is missing its status: %s", detailedOut)
	}

	conciseOut := run(t, "--format", "concise")
	wantConcise := `{"agent":"worker","status":"gone"}` + "\n"
	if conciseOut != wantConcise {
		t.Fatalf("concise gone line=%s, want %s", conciseOut, wantConcise)
	}
}

// TestSoh769FormatQuotaBothFormats covers the quota emitter: the concise
// line keeps agent and status (a quota stop carries no report, so report
// drops), and the detailed control is unchanged.
func TestSoh769FormatQuotaBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		f := newAnyFinalFixture(t, "idle", quotaScreen)
		argv := append([]string{"settled", "--timeout", "2000"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 11 {
			t.Fatalf("quota wait exit=%d stdout=%q stderr=%q, want 11", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	if defaultOut != detailedOut {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
	}
	for _, want := range []string{`"status":"quota"`, `"lane"`, `"kind"`, `"model"`, `"match"`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed quota line is missing %s: %s", want, detailedOut)
		}
	}

	conciseOut := run(t, "--format", "concise")
	wantConcise := `{"agent":"settled","status":"quota"}` + "\n"
	if conciseOut != wantConcise {
		t.Fatalf("concise quota line=%s, want %s", conciseOut, wantConcise)
	}
}

// TestSoh769FormatTimeoutCheckpointBothFormats covers the timeout emitter:
// the concise line keeps agent and status (the checkpoint line carries no
// report), and the detailed line keeps its full key order. The elapsed and
// age values are timing-dependent, so the comparison is on the key order
// and the settled fields, not on the numbers.
func TestSoh769FormatTimeoutCheckpointBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		rules := []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working","state_change_seq":5}}}`},
			{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true, Stdout: "still working on the brief\n"},
		}
		f := newStatusViewFixture(t, "worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n", rules)
		f.env["SOHO_WAIT_POLL_MS"] = "1"
		argv := append([]string{"worker", "--timeout", "300"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 9 {
			t.Fatalf("timeout wait exit=%d stdout=%q stderr=%q, want 9", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	defaultKeys := soh769TopKeys(t, strings.TrimSpace(defaultOut))
	detailedKeys := soh769TopKeys(t, strings.TrimSpace(detailedOut))
	if len(defaultKeys) == 0 || !soh769EqualKeys(defaultKeys, detailedKeys) {
		t.Fatalf("default and --format detailed timeout key orders differ:\ndefault=%v\ndetailed=%v\nout=%q", defaultKeys, detailedKeys, defaultOut)
	}
	for _, want := range []string{`"status":"timeout"`, `"elapsed_ms"`, `"state"`, `"checkpoint"`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed timeout line is missing %s: %s", want, detailedOut)
		}
	}

	conciseOut := run(t, "--format", "concise")
	wantConcise := `{"agent":"worker","status":"timeout"}` + "\n"
	if strings.TrimSpace(conciseOut) != strings.TrimSpace(wantConcise) {
		t.Fatalf("concise timeout line=%s, want %s", conciseOut, wantConcise)
	}
}

// TestSoh769FormatCollaborationLineBothFormats covers the collaboration
// emitter: the concise line keeps agent, status and report, and drops the
// assignment, phase, round, revision and delivery; the detailed line keeps
// all of them in the settled order.
func TestSoh769FormatCollaborationLineBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		f := newAnyCollabFixture(t, string(collaboration.AwaitingOrchestrator))
		argv := append([]string{"author", "--timeout", "2000"}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 10 {
			t.Fatalf("collaboration wait exit=%d stdout=%q stderr=%q, want 10", code, out, stderr)
		}
		return soh769Normalize(out, f.sd)
	}

	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	defaultKeys := soh769TopKeys(t, strings.TrimSpace(defaultOut))
	detailedKeys := soh769TopKeys(t, strings.TrimSpace(detailedOut))
	if len(defaultKeys) == 0 || !soh769EqualKeys(defaultKeys, detailedKeys) {
		t.Fatalf("default and --format detailed collaboration key orders differ:\ndefault=%v\ndetailed=%v\nout=%q", defaultKeys, detailedKeys, defaultOut)
	}
	for _, want := range []string{`"status":"collaborating"`, `"assignment"`, `"phase"`, `"round"`, `"revision"`, `"delivery"`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed collaboration line is missing %s: %s", want, detailedOut)
		}
	}

	conciseOut := run(t, "--format", "concise")
	for _, dropped := range []string{"assignment", "phase", "round", "revision", "delivery"} {
		if strings.Contains(conciseOut, dropped) {
			t.Fatalf("concise collaboration line carries %s: %s", dropped, conciseOut)
		}
	}
	if !strings.Contains(conciseOut, `"agent":"author"`) || !strings.Contains(conciseOut, `"status":"collaborating"`) || !strings.Contains(conciseOut, `"report":`) {
		t.Fatalf("concise collaboration line is missing its kept fields: %s", conciseOut)
	}
}

// TestSoh769FormatUnwatchedWakeLineBothFormats covers the structural
// emitter: the unwatched summary with its rearm command (the wake arming
// hint of the loop) passes through the writer unchanged in both formats,
// while the settled agent line beside it is projected in concise.
func TestSoh769FormatUnwatchedWakeLineBothFormats(t *testing.T) {
	unwatchedLine := func(t *testing.T, extra ...string) string {
		t.Helper()
		f := newAnyFinalFixture(t, "idle", refusalScreen)
		argv := append([]string{"settled", "working", "--any", "--timeout", anyFinalTimeout}, extra...)
		code, out, stderr := soh769RunWait(t, f.cwd, f.ctx, f.env, argv...)
		if code != 14 {
			t.Fatalf("any wait exit=%d stdout=%q stderr=%q, want 14", code, out, stderr)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if strings.Contains(line, `"unwatched"`) {
				return line
			}
		}
		t.Fatalf("no unwatched summary line in %q", out)
		return ""
	}

	detailed := unwatchedLine(t)
	concise := unwatchedLine(t, "--format", "concise")
	if detailed != concise {
		t.Fatalf("the unwatched wake line differs between formats:\ndetailed=%s\nconcise=%s", detailed, concise)
	}
	wantRearm := "soho wait working --wake --any --timeout " + anyFinalTimeout
	if !strings.Contains(concise, wantRearm) {
		t.Fatalf("concise unwatched line is missing the rearm command %q: %s", wantRearm, concise)
	}

	// The settled agent line beside it is still projected in concise.
	f := newAnyFinalFixture(t, "idle", refusalScreen)
	_, out, _ := soh769RunWait(t, f.cwd, f.ctx, f.env, "settled", "working", "--any", "--timeout", anyFinalTimeout, "--format", "concise")
	refusalSeen := false
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, `"status":"provider-refusal"`) {
			refusalSeen = true
			if strings.Contains(line, `"lane"`) || strings.Contains(line, `"cause"`) {
				t.Fatalf("concise settled line is not projected: %s", line)
			}
		}
	}
	if !refusalSeen {
		t.Fatalf("no provider-refusal line in %q", out)
	}
}

// TestSoh769FormatWakeArmedLineBothFormats covers the wake arming emitter:
// the armed line is structural — it names the child terminal the wake arms,
// not an agent's wait status — so it carries the same bytes in both formats:
// the default run and the --format concise run print the identical line, and
// every structural field survives (the concise projection keeps only
// agent/status/report/verdict/findings/warnings, so it would empty this
// line). It is the armed-line test the writer round defers here: the guard
// of the structural pass-through of the arming line.
func TestSoh769FormatWakeArmedLineBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"w1"}, notFoundRule("wake-w1"))
		code, msg, out, stderr := f.cmd(t, append([]string{"w1", "--wake", "--timeout", "600000"}, extra...)...)
		if code != 0 || msg != "" {
			t.Fatalf("wake exit=%d msg=%q stderr=%q, want 0", code, msg, stderr)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 1 || !strings.Contains(lines[0], `"wake":"armed"`) {
			t.Fatalf("stdout=%q, want exactly one armed line", out)
		}
		return lines[0]
	}

	defaultLine := run(t)
	conciseLine := run(t, "--format", "concise")
	if defaultLine != conciseLine {
		t.Fatalf("the armed wake line differs between formats:\ndefault=%s\nconcise=%s", defaultLine, conciseLine)
	}
	// The structural fields survive in both formats; a projection of this
	// line would drop all of them (none is in the concise keep-set).
	for _, want := range []string{`"agents":["w1"]`, `"terminal":"t9"`, `"name":"wake-w1"`, `"timeout_ms":600000`, `"replaced":[]`} {
		if !strings.Contains(conciseLine, want) {
			t.Fatalf("concise armed line is missing %s: %s", want, conciseLine)
		}
	}
}

// TestSoh769FormatInvalidValueExits2 covers the flag guard: an invalid
// --format value, and --format with no value, exit 2 at flag parsing,
// before any wait runs and before any stdout line.
func TestSoh769FormatInvalidValueExits2(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{}
	cwd := t.TempDir()
	soh769Exit2(t, "wait --format bogus", "wait: --format must be concise or detailed", func() {
		cmdWait([]string{"worker", "--format", "bogus"}, ctx, env, cwd, nil)
	})
	soh769Exit2(t, "wait --format with no value", "wait: --format expects a value", func() {
		cmdWait([]string{"worker", "--format"}, ctx, env, cwd, nil)
	})
	soh769Exit2(t, "wait --format DETAILED (case-sensitive)", "wait: --format must be concise or detailed", func() {
		cmdWait([]string{"worker", "--format", "DETAILED"}, ctx, env, cwd, nil)
	})
}

// TestSoh769StatusRefusesFormat covers the status refusal: status takes no
// --format, in either spelling and at any position, and the refusal is a
// usage error (exit 2), never a silent ignore.
func TestSoh769StatusRefusesFormat(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	env := platform.Env{}
	cwd := t.TempDir()
	for _, argv := range [][]string{
		{"worker", "--format", "concise"},
		{"--format", "concise", "worker"},
		{"--format=detailed"},
		{"worker", "--format=concise"},
	} {
		argv := argv
		soh769Exit2(t, "status "+strings.Join(argv, " "), "status: takes no --format", func() {
			CmdStatus(argv, ctx, env, cwd)
		})
	}
}

// TestSoh769FormatWakeObserverArgv covers the --format pass-through to the
// observer child: when the caller was given a format, the child's argv
// carries --format <value> before --observe, so the child prints in the same
// format; when the caller was not given one, nothing is added and the argv
// stays the one the arming table pins.
func TestSoh769FormatWakeObserverArgv(t *testing.T) {
	run := func(t *testing.T, extra ...string) []string {
		t.Helper()
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"w1"}, notFoundRule("wake-w1"))
		code, msg, out, stderr := f.cmd(t, append([]string{"w1", "--wake", "--timeout", "600000"}, extra...)...)
		if code != 0 || msg != "" {
			t.Fatalf("wake exit=%d msg=%q stderr=%q, want 0", code, msg, stderr)
		}
		runs := conn.runs(t)
		if len(runs) != 1 {
			t.Fatalf("runs=%v, want exactly one child", runs)
		}
		if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 1 || !strings.Contains(lines[0], `"wake":"armed"`) {
			t.Fatalf("stdout=%q, want exactly one armed line", out)
		}
		return stringsOf(runs[0]["argv"])
	}

	t.Run("flag_given_appends_the_format_value", func(t *testing.T) {
		argv := run(t, "--format", "concise")
		want := []string{"wait", "w1", "--timeout", "600000", "--format", "concise", "--observe"}
		if len(argv) < 2 || argv[0] == "" {
			t.Fatalf("argv=%q, want the launcher path first", argv)
		}
		if got := argv[1:]; !reflect.DeepEqual(got, want) {
			t.Fatalf("child argv=%q, want %q", got, want)
		}
	})

	t.Run("flag_not_given_adds_nothing", func(t *testing.T) {
		argv := run(t)
		want := []string{"wait", "w1", "--timeout", "600000", "--observe"}
		if len(argv) < 2 {
			t.Fatalf("argv=%q, want the launcher path first", argv)
		}
		if got := argv[1:]; !reflect.DeepEqual(got, want) {
			t.Fatalf("child argv=%q, want %q", got, want)
		}
		for _, arg := range argv {
			if arg == "--format" {
				t.Fatalf("child argv=%q holds --format without the flag being given", argv)
			}
		}
	})

	t.Run("explicit_detailed_rides_along", func(t *testing.T) {
		argv := run(t, "--format", "detailed")
		want := []string{"wait", "w1", "--timeout", "600000", "--format", "detailed", "--observe"}
		if len(argv) < 2 {
			t.Fatalf("argv=%q, want the launcher path first", argv)
		}
		if got := argv[1:]; !reflect.DeepEqual(got, want) {
			t.Fatalf("child argv=%q, want %q", got, want)
		}
	})
}

// writeSoh769LiveRefusal plants a live dispatch refusal record for the agent
// (SOH-703): the record file and the task report pointer whose current still
// equals the record's prior_current, so liveRefusal answers it.
func writeSoh769LiveRefusal(t *testing.T, f *wakeFixture, agent string) {
	t.Helper()
	current := filepath.Join(f.sd, "reports", agent+".current.md")
	pointer := jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", agent+".current.md"), "current", current, "history", []any{})
	if err := taskreport.WriteTaskReportPointer(f.sd, agent, pointer); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.sd, "refused"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"version":       1,
		"at":            "2026-12-12T01:30:00Z",
		"brief":         "/tmp/oversize.md",
		"message":       "brief /tmp/oversize.md: over the slice size limits",
		"prior_current": current,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "refused", agent+".json"), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh769FormatWakeRefusedLineBothFormats covers the refused wake emitter
// (wake.go's SOH-703 line): the refused line carries agent/status/brief/cause
// and next, so the writer projects it in concise down to agent and status;
// the detailed control is byte-identical between the default run and the
// explicit detailed run.
func TestSoh769FormatWakeRefusedLineBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"a1"}, notFoundRule("wake-a1"))
		writeSoh769LiveRefusal(t, f, "a1")
		code, msg, out, stderr := f.cmd(t, append([]string{"a1", "--wake", "--timeout", "600000"}, extra...)...)
		if code != 2 || msg != "" {
			t.Fatalf("refused wake exit=%d msg=%q stderr=%q, want exit 2", code, msg, stderr)
		}
		if len(conn.runs(t)) != 0 {
			t.Fatalf("a refused wake armed a child: %v", conn.runs(t))
		}
		return soh769Normalize(out, f.sd)
	}

	defaultOut := run(t)
	detailedOut := run(t, "--format", "detailed")
	if defaultOut != detailedOut {
		t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
	}
	for _, want := range []string{`"status":"refused"`, `"brief":"/tmp/oversize.md"`, `"cause"`, `"next"`} {
		if !strings.Contains(detailedOut, want) {
			t.Fatalf("detailed refused line is missing %s: %s", want, detailedOut)
		}
	}

	conciseOut := run(t, "--format", "concise")
	if got := strings.TrimSpace(conciseOut); got != `{"agent":"a1","status":"refused"}` {
		t.Fatalf("concise refused line=%s, want the agent/status projection", got)
	}
}

// TestSoh769FormatWakeAlreadyCompleteLinesBothFormats covers the
// already-complete wake emitters (the requested and the carried loops) and
// the not-armed structural line: the already-complete line carries
// agent/status/report/next and the writer projects it in concise down to
// agent/status/report (its own subtest per loop); the not-armed line is
// structural and keeps its bytes in both formats (its own subtest); the
// detailed control is byte-identical between the default run and the
// explicit detailed run.
func TestSoh769FormatWakeAlreadyCompleteLinesBothFormats(t *testing.T) {
	linesOf := func(out string) []string {
		return strings.Split(strings.TrimSpace(out), "\n")
	}
	pick := func(lines []string, marker string) string {
		t.Helper()
		for _, line := range lines {
			if strings.Contains(line, marker) {
				return line
			}
		}
		return ""
	}

	// Requested agent already complete: already-complete + not-armed, nothing armed.
	requested := func(t *testing.T, extra ...string) string {
		t.Helper()
		f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"})
		writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
		code, msg, out, stderr := f.cmd(t, append([]string{"a1", "--wake", "--timeout", "600000"}, extra...)...)
		if code != 0 || msg != "" {
			t.Fatalf("wake exit=%d msg=%q stderr=%q, want 0", code, msg, stderr)
		}
		if len(conn.runs(t)) != 0 {
			t.Fatalf("an already-complete wake armed a child: %v", conn.runs(t))
		}
		return soh769Normalize(out, f.sd)
	}

	t.Run("requested_agent_line_is_projected", func(t *testing.T) {
		defaultOut := requested(t)
		detailedOut := requested(t, "--format", "detailed")
		if defaultOut != detailedOut {
			t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
		}
		for _, want := range []string{`"status":"already-complete"`, `"report":`, `"next":"run soho wait a1 to settle it"`} {
			if !strings.Contains(detailedOut, want) {
				t.Fatalf("detailed already-complete line is missing %s: %s", want, detailedOut)
			}
		}
		conciseOut := requested(t, "--format", "concise")
		conciseLines, detailedLines := linesOf(conciseOut), linesOf(detailedOut)
		if len(conciseLines) != 2 || len(detailedLines) != 2 {
			t.Fatalf("lines=%q / %q, want already-complete + not-armed", conciseOut, detailedOut)
		}
		if got := strings.TrimSpace(conciseLines[0]); !strings.HasPrefix(got, `{`) || strings.Contains(got, `"next"`) || !strings.Contains(got, `"agent":"a1"`) || !strings.Contains(got, `"status":"already-complete"`) || !strings.Contains(got, `"report":`) {
			t.Fatalf("concise already-complete line=%s, want the agent/status/report projection", got)
		}
	})

	t.Run("not_armed_line_is_structural", func(t *testing.T) {
		defaultOut := requested(t)
		conciseOut := requested(t, "--format", "concise")
		detailedNotArmed := pick(linesOf(defaultOut), `"wake":"not-armed"`)
		conciseNotArmed := pick(linesOf(conciseOut), `"wake":"not-armed"`)
		if detailedNotArmed == "" || detailedNotArmed != conciseNotArmed {
			t.Fatalf("not-armed line differs between formats:\ndetailed=%s\nconcise=%s", detailedNotArmed, conciseNotArmed)
		}
		for _, want := range []string{`"wake":"not-armed"`, `"reason":"every agent already has a complete report"`} {
			if !strings.Contains(detailedNotArmed, want) {
				t.Fatalf("not-armed line is missing %s: %s", want, detailedNotArmed)
			}
		}
	})

	t.Run("carried_agent_line_is_projected", func(t *testing.T) {
		carried := func(t *testing.T, extra ...string) string {
			t.Helper()
			f, _ := wakeCarryFixture(t, map[string]string{"t9": "a1\n"}, notFoundRule(WakeName([]string{"a3"})))
			writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
			code, msg, out, stderr := f.cmd(t, append([]string{"a3", "--wake", "--timeout", "600000"}, extra...)...)
			if code != 0 || msg != "" {
				t.Fatalf("wake exit=%d msg=%q stderr=%q, want 0", code, msg, stderr)
			}
			return soh769Normalize(out, f.sd)
		}
		defaultOut := carried(t)
		detailedOut := carried(t, "--format", "detailed")
		if defaultOut != detailedOut {
			t.Fatalf("default and --format detailed differ:\ndefault=%s\ndetailed=%s", defaultOut, detailedOut)
		}
		conciseOut := carried(t, "--format", "concise")
		conciseLines, detailedLines := linesOf(conciseOut), linesOf(detailedOut)
		if len(conciseLines) != 2 || len(detailedLines) != 2 {
			t.Fatalf("lines=%q / %q, want already-complete + armed", conciseOut, detailedOut)
		}
		if got := strings.TrimSpace(conciseLines[0]); !strings.HasPrefix(got, `{`) || strings.Contains(got, `"next"`) || !strings.Contains(got, `"agent":"a1"`) || !strings.Contains(got, `"status":"already-complete"`) {
			t.Fatalf("concise carried already-complete line=%s, want the agent/status/report projection", got)
		}
		detailedArmed, conciseArmed := pick(detailedLines, `"wake":"armed"`), pick(conciseLines, `"wake":"armed"`)
		if detailedArmed == "" || detailedArmed != conciseArmed {
			t.Fatalf("armed line differs between formats:\ndetailed=%s\nconcise=%s", detailedArmed, conciseArmed)
		}
		if !strings.Contains(conciseArmed, `"agents":["a3"]`) || !strings.Contains(conciseArmed, `"replaced":["t9"]`) {
			t.Fatalf("concise armed line is missing its structural fields: %s", conciseArmed)
		}
	})
}

// TestSoh769FormatWakeAlreadyArmedLineBothFormats covers the already-armed
// wake emitter (the name_taken answer): the line is structural — it names
// the live child, not an agent's wait status — so it keeps its bytes in both
// formats while the writer owns its output.
func TestSoh769FormatWakeAlreadyArmedLineBothFormats(t *testing.T) {
	run := func(t *testing.T, extra ...string) string {
		t.Helper()
		conn := newWakeRPCConn(wakeRPCTaken)
		liveChild := `{"address":"t9","name":"wake-w1","state":"live","parent":"t1","status":{"state":"working"}}`
		f := newWakeFixture(t, conn, []string{"w1"}, fakecli.Rule{Argv: []string{"get", "wake-w1", "--json"}, Stdout: liveChild})
		code, msg, out, stderr := f.cmd(t, append([]string{"w1", "--wake", "--timeout", "600000"}, extra...)...)
		if code != 0 || msg != "" {
			t.Fatalf("already-armed wake exit=%d msg=%q stderr=%q, want 0", code, msg, stderr)
		}
		if len(conn.runs(t)) != 1 {
			t.Fatalf("runs=%v, want exactly one rejected terminal.run", conn.runs(t))
		}
		return strings.TrimSpace(out)
	}

	defaultLine := run(t)
	conciseLine := run(t, "--format", "concise")
	if defaultLine != conciseLine {
		t.Fatalf("the already-armed line differs between formats:\ndefault=%s\nconcise=%s", defaultLine, conciseLine)
	}
	got := wakeJSON(t, defaultLine)
	want := map[string]any{"wake": "already-armed", "agents": []any{"w1"}, "name": "wake-w1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("already-armed JSON %v, want %v", got, want)
	}
}

// TestSoh769FormatWakeInterruptedLineHelper runs only as the child of
// TestSoh769FormatWakeInterruptedLineBothFormats: it installs the real
// signal handler with the format the env names and terminates itself with
// SIGTERM; the handler prints the interrupted line through the writer and
// exits 128+SIGTERM.
func TestSoh769FormatWakeInterruptedLineHelper(t *testing.T) {
	if os.Getenv("SOHO_SOH769_INTERRUPTED_HELPER") != "1" {
		return
	}
	stop := armWakeSignals([]string{"w1"}, 600000, false, waitWriter{format: os.Getenv("SOHO_SOH769_INTERRUPTED_FORMAT")})
	defer stop()
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("find self: %v", err)
	}
	if err := self.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal self: %v", err)
	}
	time.Sleep(5 * time.Second)
	t.Fatal("the interrupted handler did not exit the process")
}

// TestSoh769FormatWakeInterruptedLineBothFormats covers the observer's
// interrupted line: it is structural, so the handler prints the identical
// line in both formats (the concise run installs a concise writer behind the
// same armWakeSignals the observe child runs). The helper subprocess keeps
// the os.Exit of the handler out of this test process; the detailed line
// shape is the one TestObserveWaitInterruptedBySignal pins through the whole
// CmdWait --observe entry point.
func TestSoh769FormatWakeInterruptedLineBothFormats(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("armWakeSignals installs no handler on Windows (the existing behavior)")
	}
	run := func(t *testing.T, format string) string {
		t.Helper()
		base := t.TempDir()
		cmd := exec.Command(os.Args[0], "-test.run=^TestSoh769FormatWakeInterruptedLineHelper$")
		cmd.Env = []string{
			"PATH=" + testutil.HostPath(),
			"HOME=" + base, "USERPROFILE=" + base, "TMPDIR=" + base, "XDG_CONFIG_HOME=" + base,
			"SOHO_SOH769_INTERRUPTED_HELPER=1", "SOHO_SOH769_INTERRUPTED_FORMAT=" + format,
		}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waited := make(chan error, 1)
		go func() { waited <- cmd.Wait() }()
		var waitErr error
		select {
		case waitErr = <-waited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-waited
			t.Fatalf("the helper did not exit within 30s: stdout/stderr=%q", out.String())
		}
		if waitErr != nil {
			if exit, ok := waitErr.(*exec.ExitError); !ok || exit.ExitCode() != 143 {
				t.Fatalf("helper wait=%v stdout=%q, want exit 143", waitErr, out.String())
			}
		}
		return out.String()
	}

	// The concise writer keeps the structural line whole; only the rearm
	// differs, because SOH-799 makes it carry the caller's --format.
	for _, tc := range []struct{ format, rearm string }{
		{"", "soho wait w1 --wake --timeout 600000"},
		{"concise", "soho wait w1 --wake --timeout 600000 --format concise"},
	} {
		out := run(t, tc.format)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 1 {
			t.Fatalf("format=%q stdout=%q, want exactly one interrupted line", tc.format, out)
		}
		got := wakeJSON(t, lines[0])
		want := map[string]any{
			"wake": "interrupted", "signal": "SIGTERM",
			"agents": []any{"w1"}, "rearm": tc.rearm,
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("format=%q interrupted JSON %v, want %v", tc.format, got, want)
		}
	}
}
