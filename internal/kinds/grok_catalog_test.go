package kinds

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// grokInitLine builds one successful initialize reply line whose rows carry
// the given per-model level menus. extra is appended after the requested row
// verbatim (for hostile menus the map form cannot express).
func grokInitLine(t *testing.T, rows map[string][]string, extra string) string {
	t.Helper()
	var models []map[string]any
	for id, levels := range rows {
		efforts := []map[string]any{}
		for _, level := range levels {
			efforts = append(efforts, map[string]any{"value": level})
		}
		models = append(models, map[string]any{
			"modelId": id,
			"_meta":   map[string]any{"supportsReasoningEffort": true, "reasoningEfforts": efforts},
		})
	}
	line, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"agentVersion": "1.0.100",
			"_meta": map[string]any{
				"modelState": map[string]any{"availableModels": models, "currentModelId": "grok-4.6"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + extra
}

func TestParseGrokInitEfforts(t *testing.T) {
	// The determinate menu of the exact row: the menu of the requested
	// custom row differs from the current model's, so selection by id is
	// proved (a currently-selected or neighboring row cannot answer for it).
	stdout := grokInitLine(t, map[string][]string{
		"grok-4.6":       {"xhigh", "high", "medium", "low"},
		"custom/fixture": {"high"},
	}, "")
	if got, ok := ParseGrokInitEfforts(stdout, "custom/fixture"); !ok || !reflect.DeepEqual(got, []string{"high"}) {
		t.Fatalf("custom row levels=%q ok=%v, want [high]", got, ok)
	}
	if got, ok := ParseGrokInitEfforts(stdout, "grok-4.6"); !ok || len(got) != 4 {
		t.Fatalf("current row levels=%q ok=%v, want 4 levels", got, ok)
	}

	for _, tc := range []struct {
		name, stdout, wantError string
	}{
		{"no reply for id 1", strings.Replace(stdout, `"id":1`, `"id":2`, 1), ""},
		{"error reply", `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"nope"}}`, ""},
		{"malformed json", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":`, ""},
		{"no row for the model", grokInitLine(t, map[string][]string{"grok-4.6": {"high"}}, ""), ""},
		{"row without an id", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"high"}]}}]}}}}`, ""},
		{"duplicated rows for the model", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"high"}]}},{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"low"}]}}]}}}}`, ""},
		{"menu absent", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true}}]}}}}`, ""},
		{"menu null", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":null}}]}}}}`, ""},
		{"menu empty", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[]}}]}}}}`, ""},
		{"entry without a value", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"high"},{}]}}]}}}}`, ""},
		{"entry with a non-string value", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":7}]}}]}}}}`, ""},
		{"efforts false", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":false,"reasoningEfforts":[{"value":"high"}]}}]}}}}`, ""},
		{"no modelState", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{}}}`, ""},
		{"row without _meta", `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture"}]}}}}`, ""},
		{"banner only", "Grok build 1.0.100\n", ""},
		{"pretty-printed reply is not a framed line", "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {}\n}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseGrokInitEfforts(tc.stdout, "custom/fixture")
			if ok || got != nil {
				t.Fatalf("parsed %q ok=%v from %s, want inconclusive", got, ok, tc.stdout)
			}
		})
	}

	t.Run("duplicated successful replies", func(t *testing.T) {
		line := grokInitLine(t, map[string][]string{"custom/fixture": {"high"}}, "")
		if _, ok := ParseGrokInitEfforts(line+"\n"+line, "custom/fixture"); ok {
			t.Fatal("two successful replies parsed instead of refusing the ambiguous response")
		}
		// The second reply names only the current model: the ambiguity is in
		// the envelope, not in a duplicated row, so only the one-successful-
		// reply guard refuses it.
		other := grokInitLine(t, map[string][]string{"grok-4.6": {"xhigh"}}, "")
		if _, ok := ParseGrokInitEfforts(line+"\n"+other, "custom/fixture"); ok {
			t.Fatal("two successful replies with different rows parsed")
		}
	})

	t.Run("menu values with control characters survive verbatim", func(t *testing.T) {
		line := `{"jsonrpc":"2.0","id":1,"result":{"_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"high\t"}]}}]}}}}`
		got, ok := ParseGrokInitEfforts(line, "custom/fixture")
		if !ok || !reflect.DeepEqual(got, []string{"high\t"}) {
			t.Fatalf("levels=%q ok=%v", got, ok)
		}
	})
}

// The warning is a pure function of the worker-context outcome the transport
// reported: exit 0 with a determinate menu is the only successful query, and the
// exit code is a hard guard (a valid menu from a child that exited 1 is not a
// successful query). Nothing here runs a process; the helper itself is exercised
// by the fixture tests below, and the launch path by internal/spawn.
func TestGrokEffortCatalogWarningOutcome(t *testing.T) {
	reply := grokInitLine(t, map[string][]string{
		"grok-4.6":       {"xhigh", "high", "medium", "low"},
		"custom/fixture": {"high"},
	}, "")
	warning := GrokEffortCatalogWarning("custom/fixture", "xhigh", GrokCatalogOutcome{Run: true, Code: 0, Reply: reply})
	if !strings.Contains(warning, "grok model custom/fixture does not list effort xhigh") ||
		!strings.Contains(warning, "(its native menu lists high)") {
		t.Fatalf("warning=%q", warning)
	}
	if strings.ContainsAny(warning, "\n\r") {
		t.Fatalf("warning is not one line: %q", warning)
	}

	for _, tc := range []struct {
		name    string
		outcome GrokCatalogOutcome
	}{
		// The reproduced failure: the same valid reply from a child that
		// exited 1 must not warn.
		{"child exited 1", GrokCatalogOutcome{Run: true, Code: 1, Reply: reply}},
		{"child exited 2", GrokCatalogOutcome{Run: true, Code: 2, Reply: reply}},
		{"child exited 127", GrokCatalogOutcome{Run: true, Code: 127, Reply: reply}},
		{"no probe ran", GrokCatalogOutcome{Code: 0, Reply: reply}},
		{"grok missing", GrokCatalogOutcome{Run: true, NotFound: true, Code: 1, Reply: reply}},
		{"deadline ended the exchange", GrokCatalogOutcome{Run: true, TimedOut: true, Code: 2, Reply: reply}},
		{"output past the bound", GrokCatalogOutcome{Run: true, Truncated: true, Code: 0, Reply: reply}},
		{"reply past the bound", GrokCatalogOutcome{Run: true, Code: 0, Reply: reply + strings.Repeat("y", grokEffortProbeOutput)}},
		{"no reply", GrokCatalogOutcome{Run: true, Code: 0}},
		{"malformed reply", GrokCatalogOutcome{Run: true, Code: 0, Reply: "not json\n"}},
		{"effort listed", GrokCatalogOutcome{Run: true, Code: 0, Reply: reply}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, effort := "custom/fixture", "xhigh"
			if tc.name == "effort listed" {
				effort = "high"
			}
			if got := GrokEffortCatalogWarning(model, effort, tc.outcome); got != "" {
				t.Fatalf("inconclusive outcome %s warned: %q", tc.name, got)
			}
		})
	}
	if got := GrokEffortCatalogWarning("", "xhigh", GrokCatalogOutcome{Run: true, Code: 0, Reply: reply}); got != "" {
		t.Fatalf("empty model warned: %q", got)
	}
	if got := GrokEffortCatalogWarning("custom/fixture", "", GrokCatalogOutcome{Run: true, Code: 0, Reply: reply}); got != "" {
		t.Fatalf("empty effort warned: %q", got)
	}
}

func TestParseCatalogReceipt(t *testing.T) {
	reply := grokInitLine(t, map[string][]string{"custom/fixture": {"high"}}, "")
	body, err := json.Marshal(GrokCatalogReceipt{Exit: 0, Stdout: reply})
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if !out.Run || out.Code != 0 || out.Reply != reply {
		t.Fatalf("receipt outcome=%+v", out)
	}
	if got := ParseCatalogReceipt(nil); !got.Run || got.Code != 1 || got.Reply != "" {
		t.Fatalf("empty receipt outcome=%+v, want an inconclusive probe that ran", got)
	}
	if got := ParseCatalogReceipt([]byte("{")); !got.Run || got.Code != 1 {
		t.Fatalf("unparsable receipt outcome=%+v", got)
	}
	huge, err := json.Marshal(GrokCatalogReceipt{Exit: 0, Stdout: strings.Repeat("z", 2*grokEffortProbeOutput)})
	if err != nil {
		t.Fatal(err)
	}
	if got := ParseCatalogReceipt(huge); got.Code == 0 || !got.Truncated || got.Reply != "" {
		t.Fatalf("a receipt past the bound parsed as a successful query (code %d, truncated %t, reply %d bytes)", got.Code, got.Truncated, len(got.Reply))
	}
	if got := CatalogReceiptTimeout(1234); got != 1234*time.Millisecond+grokProbeReceiptGrace {
		t.Fatalf("call timeout=%s, want the exchange bound plus the receipt grace", got)
	}
}

// The helper's own argv and mode contract.
func TestGrokCatalogProbeArgvAndMode(t *testing.T) {
	t.Run("worker executable and receipt deadline travel together", func(t *testing.T) {
		program := filepath.Join(t.TempDir(), "worker tools", "grok")
		got := GrokCatalogProbeArgv("/tmp/w", 20000, "/tmp/r.json", 1700000000123, program)
		want := []string{"--soho-grok-catalog-probe", "--cwd", "/tmp/w", "--timeout-ms", "20000", "--receipt", "/tmp/r.json", "--not-after", "1700000000123", "--grok", program}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("argv = %q, want %q", got, want)
		}
	})
	argv := GrokCatalogProbeArgv("/tmp/w", 20000, "", 0, "")
	// The mode is argv[1]: the pane's shell runs the launcher's own executable,
	// and the private mode routes it before any CLI work.
	if strings.Join(argv, " ") != GrokCatalogProbeMode+" --cwd /tmp/w --timeout-ms 20000" {
		t.Fatalf("argv=%v", argv)
	}
	if got := GrokCatalogProbeArgv("/tmp/w", 20000, "/tmp/r.json", 0, ""); !strings.HasSuffix(strings.Join(got, " "), "--receipt /tmp/r.json") {
		t.Fatalf("receipt argv=%v", got)
	}
	// The caller's receipt deadline travels in argv only when it names one.
	if got := GrokCatalogProbeArgv("/tmp/w", 20000, "", 1700000000123, ""); strings.Join(got, " ") != GrokCatalogProbeMode+" --cwd /tmp/w --timeout-ms 20000 --not-after 1700000000123" {
		t.Fatalf("deadline argv=%v", got)
	}
	if got := GrokCatalogProbeArgv("/tmp/w", 20000, "", 0, ""); strings.Join(got, " ") != GrokCatalogProbeMode+" --cwd /tmp/w --timeout-ms 20000" {
		t.Fatalf("zero deadline argv=%v, want no --not-after", got)
	}
	if GrokCatalogProbeMode != "--soho-grok-catalog-probe" {
		t.Fatalf("mode=%q", GrokCatalogProbeMode)
	}
	// The malformed invocations name a cwd that really exists and a PATH with no
	// grok, so exit 4 can only come from the argument parser: with a missing cwd
	// the later chdir refusal answers for a deadline the parser accepted, and a
	// helper that accepted a bad deadline would run its exchange against the
	// machine's own harness.
	cwd, emptyPath := t.TempDir(), t.TempDir()
	fromCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(fromCwd) })
	t.Setenv("PATH", emptyPath)
	for _, bad := range [][]string{
		{},
		{"--cwd", cwd},
		{"--cwd", cwd, "--timeout-ms", "0"},
		{"--cwd", cwd, "--timeout-ms", "abc"},
		{"--cwd", cwd, "--timeout-ms", "1000", "--surprise"},
		{"--cwd", cwd, "--timeout-ms", "1000", "--not-after"},
		{"--cwd", cwd, "--timeout-ms", "1000", "--not-after", "soon"},
		{"--cwd", cwd, "--timeout-ms", "1000", "--not-after", "-5"},
		{"--cwd", cwd, "--timeout-ms", "1000", "--not-after", "0"},
	} {
		if code, err := GrokCatalogProbe(bad); code != 4 || err != nil {
			t.Fatalf("malformed %v: code=%d err=%v, want the fixed refusal", bad, code, err)
		}
	}
	// The refusal is the parser's, not the harness's: a bad deadline must not
	// reach the exchange, so the empty PATH found no harness to query.
	if _, err := os.Stat(filepath.Join(emptyPath, "grok")); !os.IsNotExist(err) {
		t.Fatalf("the PATH fixture installed a harness: %v", err)
	}
}

// The caller's receipt deadline, as the launcher computes it: a helper started
// past it publishes nothing, so a late pane-side start leaves no receipt in the
// session directory. The refusal runs before the exchange (the fixture records
// no query), with the deadline's own exit code, and stdout mode is unaffected.
func TestGrokCatalogProbePastCallerDeadlinePublishesNothing(t *testing.T) {
	dir, _ := grokInitFixture(t, "answer-then-wait-eof", 0)
	cwd := filepath.Join(dir, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(dir, "receipt.json")
	past := platform.Now().Add(-time.Second).UnixMilli()
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", receipt, "--not-after", strconv.FormatInt(past, 10)})
	if code != 2 || err != nil {
		t.Fatalf("code=%d err=%v, want the deadline code with no write error", code, err)
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatalf("a helper past the caller's deadline published a receipt: %v", err)
	}
	if _, err := os.Stat(receipt + ".part"); !os.IsNotExist(err) {
		t.Fatalf("a helper past the caller's deadline left a partial file: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(dir, "record.json")); !os.IsNotExist(err) {
		t.Fatalf("a helper past the caller's deadline still queried the harness: %v", err)
	}
	// An exchange that runs past the deadline while the caller is gone answers
	// nothing either: the harness really replied (its own record proves the
	// query), and the publish at the deadline check is skipped.
	dir2, _ := grokInitFixture(t, "answer-then-hang", 0)
	receipt2 := filepath.Join(dir2, "receipt.json")
	soon := platform.Now().Add(250 * time.Millisecond).UnixMilli()
	code, err = runGrokCatalogHelperIn(t, []string{"--cwd", dir2, "--timeout-ms", "500", "--receipt", receipt2, "--not-after", strconv.FormatInt(soon, 10)})
	if code != 2 || err != nil {
		t.Fatalf("straddling exchange: code=%d err=%v, want the deadline code", code, err)
	}
	if _, err := os.Stat(receipt2); !os.IsNotExist(err) {
		t.Fatalf("an exchange that outlived the caller's deadline published a receipt: %v", err)
	}
	if rec := readGrokInitRecord(t, dir2); !rec.Printed {
		t.Fatalf("the straddling case never ran the exchange: %+v", rec)
	}
	// The helper writes into the caller's private receipt directory and never
	// recreates it: a publish that races the caller's cleanup (it passes the
	// deadline check, the directory is removed before the write lands) fails
	// inside the missing directory, reports no error (the caller chose to stop
	// waiting; the lost publish is the designed outcome) and leaves no
	// directory behind.
	dir4, _ := grokInitFixture(t, "answer-then-wait-eof", 0)
	cwd4 := filepath.Join(dir4, "work")
	if err := os.MkdirAll(cwd4, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir4, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	future := platform.Now().Add(time.Minute).UnixMilli()
	code, err = runGrokCatalogHelperIn(t, []string{"--cwd", cwd4, "--timeout-ms", "8000", "--receipt", filepath.Join(gone, "receipt.json"), "--not-after", strconv.FormatInt(future, 10)})
	if code != 0 || err != nil {
		t.Fatalf("publish into a removed receipt directory: code=%d err=%v, want the exchange code with the lost publish kept silent", code, err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("the helper recreated the caller's private receipt directory: %v", err)
	}
	// Without a deadline the helper publishes whatever the caller's bound is:
	// the control that keeps the guard itself responsible for the skip above.
	dir3, _ := grokInitFixture(t, "answer-then-hang", 0)
	receipt3 := filepath.Join(dir3, "receipt.json")
	if code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir3, "--timeout-ms", "500", "--receipt", receipt3}); code != 2 || err != nil {
		t.Fatalf("no-deadline control: code=%d err=%v", code, err)
	}
	if _, err := os.ReadFile(receipt3); err != nil {
		t.Fatalf("the control without a deadline published nothing: %v", err)
	}
}

// The publish window between the deadline check and the write, pinned
// deterministically with grokCatalogPublishHook (the seam the review's overlay
// probed by injecting a stall there). What must hold inside that window: the
// caller's cleanup landing at that instant loses the publish cleanly (no error,
// no recreated directory, nothing left), and a publish still inside the window
// lands and reads back whole.
func TestGrokCatalogProbePublishWindowRace(t *testing.T) {
	fixture := func(t *testing.T) (cwd, receiptDir, deadline string) {
		t.Helper()
		dir, _ := grokInitFixture(t, "answer-then-wait-eof", 0)
		cwd = filepath.Join(dir, "work")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		receiptDir = filepath.Join(dir, "receipt-dir")
		if err := os.Mkdir(receiptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		deadline = strconv.FormatInt(platform.Now().Add(time.Minute).UnixMilli(), 10)
		return cwd, receiptDir, deadline
	}
	t.Run("a cleanup landing between the check and the write leaves nothing", func(t *testing.T) {
		cwd, receiptDir, deadline := fixture(t)
		previous := grokCatalogPublishHook
		t.Cleanup(func() { grokCatalogPublishHook = previous })
		grokCatalogPublishHook = func(receiptPath string) {
			// The caller's cleanup lands at this exact instant: the check has
			// passed, the write has not started.
			if filepath.Dir(receiptPath) != receiptDir {
				t.Errorf("the hook saw receipt %q, want it inside %q", receiptPath, receiptDir)
			}
			if err := os.RemoveAll(receiptDir); err != nil {
				t.Errorf("removing the receipt directory: %v", err)
			}
		}
		code, err := runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", filepath.Join(receiptDir, "receipt.json"), "--not-after", deadline})
		if code != 0 || err != nil {
			t.Fatalf("code=%d err=%v, want the exchange code with the lost publish kept silent", code, err)
		}
		if _, err := os.Stat(receiptDir); !os.IsNotExist(err) {
			t.Fatalf("the publish recreated the cleaned-up receipt directory: %v", err)
		}
	})
	t.Run("a publish still inside the window lands and reads back whole", func(t *testing.T) {
		cwd, receiptDir, deadline := fixture(t)
		previous := grokCatalogPublishHook
		t.Cleanup(func() { grokCatalogPublishHook = previous })
		inside := true
		grokCatalogPublishHook = func(string) {
			// The helper is held inside the window (a descheduled shell): the
			// directory is still there, so the timely publish must complete.
			if _, err := os.Stat(receiptDir); err != nil {
				inside = false
			}
			time.Sleep(30 * time.Millisecond)
		}
		receipt := filepath.Join(receiptDir, "receipt.json")
		code, err := runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", receipt, "--not-after", deadline})
		if code != 0 || err != nil || !inside {
			t.Fatalf("code=%d err=%v dir-existed=%t", code, err, inside)
		}
		body, err := os.ReadFile(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if out := ParseCatalogReceipt(body); out.Code != 0 || !strings.Contains(out.Reply, "custom/fixture") {
			t.Fatalf("receipt=%s outcome=%+v", body, out)
		}
		entries, err := os.ReadDir(receiptDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "receipt.json" {
			t.Fatalf("the private directory holds %v, want only receipt.json", entries)
		}
	})
}

// The helper mechanics run against a native Go fixture standing in for the
// harness: this test binary re-executed under the grokInitFixtureRoleEnv role
// and linked into the fixture PATH under the name grok. The role keeps the
// default signal handling, so the helper's own deadline ends it as it ends any
// child. Every assertion below reads the record the fixture itself published,
// so the order (request in, reply out, stdin closed) is the child's own
// observation.
const (
	grokInitFixtureRoleEnv = "SOHO_GROK_INIT_FIXTURE_ROLE"
	grokInitFixtureDirEnv  = "SOHO_GROK_INIT_FIXTURE_DIR"
	grokInitFixtureKindEnv = "SOHO_GROK_INIT_FIXTURE_KIND"
	grokInitFixtureExitEnv = "SOHO_GROK_INIT_FIXTURE_EXIT"
)

// grokInitFixtureRecord is what the fixture publishes about the run it was
// asked to perform.
type grokInitFixtureRecord struct {
	Cwd     string `json:"cwd"`
	Argv    string `json:"argv"`
	GotLine bool   `json:"got_line"`
	SawEOF  bool   `json:"saw_eof"`
	Printed bool   `json:"printed"`
}

func init() {
	if role := os.Getenv(grokInitFixtureRoleEnv); role == "1" {
		os.Exit(runGrokInitFixtureRole())
	}
}

func runGrokInitFixtureRole() int {
	rec := grokInitFixtureRecord{Argv: strings.Join(os.Args[1:], " ")}
	if cwd, err := os.Getwd(); err == nil {
		rec.Cwd = cwd
	}
	dir := os.Getenv(grokInitFixtureDirEnv)
	publish := func() {
		body, _ := json.Marshal(rec)
		_ = os.WriteFile(filepath.Join(dir, "record.json.part"), body, 0o600)
		_ = os.Rename(filepath.Join(dir, "record.json.part"), filepath.Join(dir, "record.json"))
	}
	code, _ := strconv.Atoi(os.Getenv(grokInitFixtureExitEnv))
	line, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
	rec.GotLine = readErr == nil && line == grokEffortProbeRequest
	waitEOF := func() bool {
		_, err := bufio.NewReader(os.Stdin).ReadByte()
		return err != nil
	}
	switch os.Getenv(grokInitFixtureKindEnv) {
	case "answer-then-wait-eof":
		_, _ = os.Stdout.WriteString(grokCatalogFixtureReply + "\n")
		rec.Printed = true
		publish()
		rec.SawEOF = waitEOF()
		publish()
		return code
	case "answer-then-exit-1":
		_, _ = os.Stdout.WriteString(grokCatalogFixtureReply + "\n")
		rec.Printed = true
		publish()
		return code
	case "answer-then-hang":
		_, _ = os.Stdout.WriteString(grokCatalogFixtureReply + "\n")
		rec.Printed = true
		publish()
		time.Sleep(30 * time.Second)
		return 0
	case "answer-then-overlong":
		// The F2 shape at the consumer: a valid reply, then one stdout line
		// past the exchange scanner's own line ceiling (1 MiB, matching
		// maxExchangeLine), then a clean exit 0. The scanner stops on that
		// line without scanning it, so only the scanner error can name the
		// exchange unusable.
		_, _ = os.Stdout.WriteString(grokCatalogFixtureReply + "\n")
		rec.Printed = true
		publish()
		_, _ = os.Stdout.WriteString(strings.Repeat("o", grokEffortProbeOutput+1024) + "\n")
		return code
	case "exit-without-reply":
		publish()
		return code
	}
	publish()
	return 9
}

// grokCatalogFixtureReply is the initialize reply the fixture prints: the
// requested row's menu excludes xhigh, so a probe that completes warns.
const grokCatalogFixtureReply = `{"jsonrpc":"2.0","id":1,"result":{"agentVersion":"fixture","_meta":{"modelState":{"availableModels":[{"modelId":"custom/fixture","_meta":{"supportsReasoningEffort":true,"reasoningEfforts":[{"value":"high"}]}}],"currentModelId":"grok-4.6"}}}}`

// grokInitFixture installs the fixture as the `grok` on PATH and returns the
// resolved fixture directory and the installed executable path.
func grokInitFixture(t *testing.T, kind string, exit int) (dir, target string) {
	t.Helper()
	dir = t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target = filepath.Join(bin, "grok")
	if runtime.GOOS == "windows" {
		target += ".exe"
		t.Setenv("PATHEXT", ".EXE")
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0o700); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Link(self, target); err != nil {
		t.Fatal(err)
	}
	t.Setenv(grokInitFixtureRoleEnv, "1")
	t.Setenv(grokInitFixtureKindEnv, kind)
	t.Setenv(grokInitFixtureDirEnv, dir)
	t.Setenv(grokInitFixtureExitEnv, strconv.Itoa(exit))
	t.Setenv("PATH", bin)
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	return dir, target
}

// runGrokCatalogHelperIn invokes the helper entry point and restores the
// process cwd the helper changes.
func runGrokCatalogHelperIn(t *testing.T, args []string) (int, error) {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	return GrokCatalogProbe(args)
}

func readGrokInitRecord(t *testing.T, dir string) grokInitFixtureRecord {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		t.Fatalf("the fixture published no record: %v", err)
	}
	var rec grokInitFixtureRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(rec.Cwd); err == nil {
		rec.Cwd = resolved
	}
	return rec
}

// The successful exchange: the helper holds stdin open until the harness
// answers (the fixture can only see EOF after it printed its reply), waits for
// the child's exit, publishes the receipt, and exits 0. The child ran the exact
// argv in the cwd the caller named.
func TestGrokCatalogProbeAnswersBeforeEof(t *testing.T) {
	dir, _ := grokInitFixture(t, "answer-then-wait-eof", 0)
	cwd := filepath.Join(dir, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(dir, "receipt.json")
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", receipt})
	if code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	body, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if out.Code != 0 || !strings.Contains(out.Reply, "custom/fixture") {
		t.Fatalf("receipt=%s outcome=%+v", body, out)
	}
	rec := readGrokInitRecord(t, dir)
	if rec.Argv != "agent --no-leader stdio" {
		t.Fatalf("child argv=%q, want the harness's own stdio agent command", rec.Argv)
	}
	if rec.Cwd != cwd {
		t.Fatalf("child cwd=%q, want the worker cwd %q", rec.Cwd, cwd)
	}
	if !rec.GotLine {
		t.Fatalf("the harness did not read the initialize line as one line: %+v", rec)
	}
	if !rec.Printed {
		t.Fatal("the harness published no reply before the receipt")
	}
	if !rec.SawEOF {
		t.Fatal("the helper never closed stdin: the exchange did not end at the reply")
	}
	if out.Reply == "" {
		t.Fatal("the receipt carries no reply")
	}
}

// The exit-code guard at the helper: the same valid reply from a harness that
// exited 1 yields exit 1 (inconclusive) and still publishes what it saw.
func TestGrokCatalogProbeReportsNonZeroChild(t *testing.T) {
	dir, _ := grokInitFixture(t, "answer-then-exit-1", 1)
	receipt := filepath.Join(dir, "receipt.json")
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir, "--timeout-ms", "8000", "--receipt", receipt})
	if code != 1 || err != nil {
		t.Fatalf("code=%d err=%v, want the inconclusive code with no write error", code, err)
	}
	body, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if out.Code != 1 || !strings.Contains(out.Reply, "custom/fixture") {
		t.Fatalf("receipt=%s outcome=%+v", body, out)
	}
	if rec := readGrokInitRecord(t, dir); !rec.Printed {
		t.Fatalf("the fixture printed nothing: %+v", rec)
	}
}

// F2 at the consumer: a harness that answers, then emits one stdout line past
// the exchange's line ceiling and exits 0, yields an unusable exchange, not a
// successful query. The helper exits 1 (inconclusive), the receipt names the
// truncation, and the outcome never warns over output the exchange could not
// capture. The child's clean exit 0 is the point: a hanging child or a nonzero
// exit would fail the existing guards and prove nothing.
func TestGrokCatalogProbeOverlongLineAfterReplyIsInconclusive(t *testing.T) {
	dir, _ := grokInitFixture(t, "answer-then-overlong", 0)
	receipt := filepath.Join(dir, "receipt.json")
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir, "--timeout-ms", "8000", "--receipt", receipt})
	if code != 1 || err != nil {
		t.Fatalf("code=%d err=%v, want the inconclusive code for an unusable exchange", code, err)
	}
	body, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if out.Code != 1 || !out.Truncated {
		t.Fatalf("receipt=%s outcome=%+v, want an inconclusive probe that names the overrun", body, out)
	}
	if got := GrokEffortCatalogWarning("custom/fixture", "xhigh", out); got != "" {
		t.Fatalf("an exchange cut by an overlong line warned: %q", got)
	}
	if rec := readGrokInitRecord(t, dir); !rec.Printed {
		t.Fatalf("the fixture printed nothing: %+v", rec)
	}
}

// A harness that answers and then holds the process open is cut off by the
// deadline: the helper exits 2 and the fixture's own record proves it had
// already emitted the valid reply when the exchange ended.
func TestGrokCatalogProbeDeadlineEndsHangAfterReply(t *testing.T) {
	dir, _ := grokInitFixture(t, "answer-then-hang", 0)
	receipt := filepath.Join(dir, "receipt.json")
	started := time.Now()
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir, "--timeout-ms", "500", "--receipt", receipt})
	elapsed := time.Since(started)
	if code != 2 || err != nil {
		t.Fatalf("code=%d err=%v, want the timeout code", code, err)
	}
	if elapsed < 400*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("the deadline did not bound the exchange: %s", elapsed)
	}
	body, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if out.Code != 2 {
		t.Fatalf("receipt=%s outcome=%+v, want the timeout code", body, out)
	}
	if rec := readGrokInitRecord(t, dir); !rec.Printed {
		t.Fatalf("the helper blocked before the harness emitted its reply: %+v", rec)
	}
	if got := GrokEffortCatalogWarning("custom/fixture", "xhigh", out); got != "" {
		t.Fatalf("a timed-out exchange warned: %q", got)
	}
}

// The measured harness shape that immediate EOF produced: a clean exit with no
// reply at all is inconclusive, so the launch proceeds.
func TestGrokCatalogProbeNoReply(t *testing.T) {
	dir, _ := grokInitFixture(t, "exit-without-reply", 0)
	receipt := filepath.Join(dir, "receipt.json")
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir, "--timeout-ms", "8000", "--receipt", receipt})
	if code != 1 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	body, _ := os.ReadFile(receipt)
	out := ParseCatalogReceipt(body)
	if out.Reply != "" {
		t.Fatalf("a harness that never answered produced a reply: %q", out.Reply)
	}
}

// A missing grok is inconclusive with the same exit code, and in stdout mode
// the helper prints the reply it collected.
func TestGrokCatalogProbeMissingGrokAndStdoutMode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", filepath.Join(dir, "no-bin"))
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	if code, err := runGrokCatalogHelperIn(t, []string{"--cwd", dir, "--timeout-ms", "1000"}); code != 1 || err != nil {
		t.Fatalf("missing grok: code=%d err=%v", code, err)
	}
	fixtureDir, _ := grokInitFixture(t, "answer-then-exit-1", 0)
	if code, err := runGrokCatalogHelperIn(t, []string{"--cwd", fixtureDir, "--timeout-ms", "8000"}); code != 0 || err != nil {
		t.Fatalf("stdout mode: code=%d err=%v", code, err)
	}
}

// A timeout override the environment names applies to the helper's bound the
// same way the other listings honour it.
func TestGrokCatalogProbeTimeoutOverride(t *testing.T) {
	if got := GrokCatalogProbeTimeout(platform.Env{}); got != 20000 {
		t.Fatalf("default=%d, want the 20 s model-listing fallback", got)
	}
	if got := GrokCatalogProbeTimeout(platform.Env{"SOHO_MODELS_TIMEOUT": "1.5"}); got != 1500 {
		t.Fatalf("override=%d, want 1500", got)
	}
}
func TestGrokCatalogProbeNamedGrokIgnoresPath(t *testing.T) {
	dir, target := grokInitFixture(t, "answer-then-wait-eof", 0)
	cwd := filepath.Join(dir, "work")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty-path")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", empty)
	receipt := filepath.Join(dir, "receipt.json")
	code, err := runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", receipt, "--grok", target})
	if code != 0 || err != nil {
		t.Fatalf("code=%d err=%v, want the named harness to answer with PATH emptied", code, err)
	}
	body, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	out := ParseCatalogReceipt(body)
	if out.Code != 0 || !strings.Contains(out.Reply, "custom/fixture") {
		t.Fatalf("receipt=%s outcome=%+v", body, out)
	}
	rec := readGrokInitRecord(t, dir)
	if rec.Argv != "agent --no-leader stdio" || rec.Cwd != cwd {
		t.Fatalf("child ran %q in %q", rec.Argv, rec.Cwd)
	}
	// Without the named path, the same emptied PATH cannot reach the harness.
	fresh := filepath.Join(dir, "receipt-nogrok.json")
	code, err = runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", fresh})
	if code != 1 || err != nil {
		t.Fatalf("unresolved harness: code=%d err=%v, want inconclusive", code, err)
	}
	if out := ParseCatalogReceipt(mustReadCatalogReceipt(t, fresh)); out.Code != 1 || out.Reply != "" {
		t.Fatalf("unresolved harness receipt outcome=%+v, want the inconclusive empty reply", out)
	}
	// A missing named executable must not redirect the query to another Grok on PATH.
	t.Setenv("PATH", filepath.Dir(target))
	gone := filepath.Join(dir, "gone", filepath.Base(target))
	missing := filepath.Join(dir, "receipt-gone.json")
	code, err = runGrokCatalogHelperIn(t, []string{"--cwd", cwd, "--timeout-ms", "8000", "--receipt", missing, "--grok", gone})
	if code != 1 || err != nil {
		t.Fatalf("missing harness: code=%d err=%v, want inconclusive", code, err)
	}
	if out := ParseCatalogReceipt(mustReadCatalogReceipt(t, missing)); out.Code != 1 || out.Reply != "" || out.Truncated {
		t.Fatalf("missing harness receipt outcome=%+v, want the inconclusive empty reply", out)
	}
}

func mustReadCatalogReceipt(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the helper published no receipt: %v", err)
	}
	return body
}

func TestGrokCatalogProbeRefusesRelativeExecutable(t *testing.T) {
	fixtureDir, target := grokInitFixture(t, "answer-then-wait-eof", 0)
	emptyPath := filepath.Join(t.TempDir(), "empty-path")
	if err := os.MkdirAll(emptyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", emptyPath)
	beforeCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(beforeCwd) })
	lateReceipt := filepath.Join(t.TempDir(), "late-receipt.json")
	code, err := GrokCatalogProbe([]string{"--cwd", fixtureDir, "--timeout-ms", "1000", "--receipt", lateReceipt, "--grok", filepath.Join("bin", filepath.Base(target))})
	if code != 4 || err != nil {
		t.Fatalf("relative --grok: code=%d err=%v, want the fixed refusal", code, err)
	}
	if afterCwd, err := os.Getwd(); err != nil || afterCwd != beforeCwd {
		t.Fatalf("the refusal ran after the chdir: cwd %q, was %q", afterCwd, beforeCwd)
	}
	if body, err := os.ReadFile(lateReceipt); err == nil {
		t.Fatalf("the refusal published a receipt: %q", body)
	}
	if _, err := os.Stat(filepath.Join(fixtureDir, "record.json")); err == nil {
		t.Fatal("the refusal reached the harness: the fixture published a record")
	}
	absReceipt := filepath.Join(t.TempDir(), "abs-receipt.json")
	if code, err := GrokCatalogProbe([]string{"--cwd", fixtureDir, "--timeout-ms", "5000", "--receipt", absReceipt, "--grok", target}); code != 0 || err != nil {
		t.Fatalf("absolute --grok: code=%d err=%v, want the fixture answer", code, err)
	}
	if _, err := os.ReadFile(absReceipt); err != nil {
		t.Fatalf("the absolute call published no receipt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fixtureDir, "record.json")); err != nil {
		t.Fatalf("the absolute call never reached the harness: %v", err)
	}
}
