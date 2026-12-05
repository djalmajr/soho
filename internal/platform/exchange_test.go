package platform

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	testutil "github.com/djalmajr/soho/internal/testutil/testenv"
)

// The bounded stdio exchange (issue #565): the child answers while its stdin is
// still open, so the caller must not close stdin at once (RunOptions.Input
// reaches EOF immediately and a harness can then exit 0 with no reply), and the
// caller must wait for the child's exit status, because the exit code is part
// of what makes a query successful.
//
// The fixture is a native Go helper: this test binary re-executed for the
// TestExchangeHelperRole case (the repository's own pattern for a child program,
// internal/platform/proc_exec_test.go). The role reads the request line, answers,
// and ends the way its kind says, then publishes a record of what it observed,
// so the test asserts the child's own observation of the order instead of
// inferring it from the parent's view. Every role keeps the default signal
// handling, so the exchange's own stop path ends it as it ends any child.

const (
	exchangeHelperMarker   = "SOHO_EXCHANGE_FIXTURE_ROLE"
	exchangeHelperDirEnv   = "SOHO_EXCHANGE_FIXTURE_DIR"
	exchangeHelperKindEnv  = "SOHO_EXCHANGE_FIXTURE_KIND"
	exchangeHelperExitEnv  = "SOHO_EXCHANGE_FIXTURE_EXIT"
	exchangeInitializeLine = `{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"
	exchangeReplyLine      = `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`
)

// exchangeHelperRecord is what the fixture publishes about the run it was
// asked to perform.
type exchangeHelperRecord struct {
	Cwd     string `json:"cwd"`
	Argv    string `json:"argv"`
	GotLine bool   `json:"got_line"`
	SawEOF  bool   `json:"saw_eof"`
	Printed bool   `json:"printed"`
}

// TestExchangeHelperRole is the fixture program. The marker separates the role
// from a normal suite run of this same case.
func TestExchangeHelperRole(t *testing.T) {
	if os.Getenv(exchangeHelperMarker) != "1" {
		t.Skip("the exchange fixture runs as a child program")
	}
	rec := exchangeHelperRecord{Argv: strings.Join(os.Args[1:], " ")}
	if cwd, err := os.Getwd(); err == nil {
		rec.Cwd = cwd
	}
	publish := func() {
		body, _ := json.Marshal(rec)
		_ = os.WriteFile(filepath.Join(os.Getenv(exchangeHelperDirEnv), "helper.json"), body, 0o600)
	}
	stdin := bufio.NewReader(os.Stdin)
	line, readErr := stdin.ReadString('\n')
	rec.GotLine = readErr == nil && line == exchangeInitializeLine
	deadline := time.After(20 * time.Second)
	eof := func() bool {
		_, err := stdin.ReadByte()
		return err != nil
	}
	eofDone := make(chan bool, 1)
	go func() { eofDone <- eof() }()
	switch os.Getenv(exchangeHelperKindEnv) {
	case "answer-then-wait-eof":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		select {
		case saw := <-eofDone:
			rec.SawEOF = saw
		case <-deadline:
		}
		publish()
		os.Exit(exitAfterEnv())
	case "answer-then-exit":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		os.Exit(exitAfterEnv())
	case "answer-then-hang":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "answer-then-close-stdout-then-hang":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		// The child closes its own stdout and stays alive: the exchange's
		// read ends at the EOF while the process runs on, so only the
		// deadline can end it. The focused stand-in for the kept-open reply
		// pipe, without launching a grandchild to hold it.
		_ = os.Stdout.Close()
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "answer-then-close-stdout-then-exit":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		// The child closes its own stdout and then exits with its own code:
		// the exchange's read ends at the EOF and the wait reaps the genuine
		// exit, well before any deadline.
		_ = os.Stdout.Close()
		os.Exit(exitAfterEnv())
	case "answer-then-overlong":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		// One stdout line past the scanner's own line ceiling, after the
		// matching reply, then a clean exit 0. The line exceeds
		// maxExchangeLine so Scan stops with ErrTooLong before any later
		// line arrives; the child can still exit because after the scanner
		// error the exchange drains the pipe and discards the rest.
		_, _ = os.Stdout.WriteString(strings.Repeat("o", maxExchangeLine+1024) + "\n")
		os.Exit(exitAfterEnv())
	case "answer-then-huge-overlong":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		publish()
		// Same as answer-then-overlong with a line far past the ceiling:
		// the child blocks on the write until the caller drains, so the
		// child's clean exit also proves the scanner-error branch keeps
		// reading the pipe.
		_, _ = os.Stdout.WriteString(strings.Repeat("O", maxExchangeLine+128*1024) + "\n")
		os.Exit(exitAfterEnv())
	case "exit-without-reply":
		// The measured harness shape: the child ends with a clean exit
		// without ever printing a reply (the immediate-EOF run that exits 0
		// with no answer).
		publish()
		os.Exit(exitAfterEnv())
	case "chatter":
		_, _ = os.Stdout.WriteString(exchangeReplyLine + "\n")
		rec.Printed = true
		for i := 0; i < 4000; i++ {
			if _, err := os.Stdout.WriteString(strings.Repeat("x", 200) + "\n"); err != nil {
				break
			}
		}
		publish()
		os.Exit(0)
	}
	publish()
	os.Exit(9)
}

func exitAfterEnv() int {
	code, err := strconv.Atoi(os.Getenv(exchangeHelperExitEnv))
	if err != nil {
		return 9
	}
	return code
}

// exchangeHelper runs the fixture role through the exchange and returns the
// launcher's result plus the record the child published.
func exchangeHelper(t *testing.T, kind string, exit int, opts ExchangeOptions) (ExchangeResult, exchangeHelperRecord, string) {
	t.Helper()
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := Env{}
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env[exchangeHelperMarker] = "1"
	env[exchangeHelperKindEnv] = kind
	env[exchangeHelperDirEnv] = dir
	env[exchangeHelperExitEnv] = strconv.Itoa(exit)
	opts.Env = env
	if opts.Cwd == "" {
		opts.Cwd = dir
	}
	if opts.Write == "" {
		opts.Write = exchangeInitializeLine
	}
	if opts.Match == nil {
		opts.Match = func(line []byte) bool { return strings.Contains(string(line), `"ok":true`) }
	}
	if opts.TimeoutMs == 0 {
		opts.TimeoutMs = 4000
	}
	if opts.Bound == 0 {
		opts.Bound = 1 << 20
	}
	res := ExchangeExecutable(self, []string{"-test.run=^TestExchangeHelperRole$"}, opts)
	var rec exchangeHelperRecord
	body, err := os.ReadFile(filepath.Join(dir, "helper.json"))
	if err != nil {
		t.Fatalf("the fixture published no record (exchange result %+v): %v", res, err)
	}
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return res, rec, dir
}

// The exchange holds stdin open until the child answers, then closes it and
// waits for the child to exit: a fixture that answers and waits for EOF can
// only finish through that order. The request reached the child as one line and
// the child ran in the cwd the caller named.
func TestExchangeAnswersBeforeEof(t *testing.T) {
	res, rec, dir := exchangeHelper(t, "answer-then-wait-eof", 0, ExchangeOptions{})
	if !res.Matched {
		t.Fatalf("no matching reply: %+v", res)
	}
	if res.Status == nil || *res.Status != 0 {
		t.Fatalf("status=%v stdout=%q err=%q, want the child's clean exit", res.Status, res.Stdout, res.Error)
	}
	if res.Signal != "" || res.TimedOut || res.NotFound || res.Truncated || res.Error != "" {
		t.Fatalf("unexpected outcome: %+v", res)
	}
	if !rec.GotLine {
		t.Fatalf("the child did not read the request as one line: %+v", rec)
	}
	if !rec.SawEOF {
		t.Fatal("the child never saw stdin close: the caller did not close stdin after the reply")
	}
	if rec.Cwd != dir {
		t.Fatalf("child cwd=%q, want the requested cwd %q", rec.Cwd, dir)
	}
	if !strings.Contains(res.Stdout, exchangeReplyLine) {
		t.Fatalf("stdout=%q, want the reply", res.Stdout)
	}
}

// The exit code is reported, not swallowed: a child that answered and then
// exited 1 is Matched with Status 1 and no Error, so the caller can require
// exit 0 (the guard issue #565 needs).
func TestExchangeReportsNonZeroExit(t *testing.T) {
	res, rec, _ := exchangeHelper(t, "answer-then-exit", 1, ExchangeOptions{})
	if !res.Matched {
		t.Fatalf("a reply from a failing child was not matched: %+v", res)
	}
	if res.Status == nil || *res.Status != 1 {
		t.Fatalf("status=%v, want 1: %+v", res.Status, res)
	}
	if res.Error != "" || res.TimedOut || res.Signal != "" {
		t.Fatalf("a clean non-zero exit must not read as a failure: %+v", res)
	}
	if !rec.GotLine || !rec.Printed {
		t.Fatalf("record %+v", rec)
	}
}

// A child that exits without answering is not a successful query: Matched
// stays false even with a clean exit 0 (the measured harness shape: immediate
// EOF and exit 0 with no reply).
func TestExchangeNoReplyStaysUnmatched(t *testing.T) {
	res, rec, _ := exchangeHelper(t, "exit-without-reply", 0, ExchangeOptions{})
	if res.Matched {
		t.Fatalf("an unmatched run reported a match: %+v", res)
	}
	if res.Status == nil || *res.Status != 0 {
		t.Fatalf("status=%v, want the child's clean exit", res.Status)
	}
	if !rec.GotLine {
		t.Fatalf("the child did not read the request: %+v", rec)
	}
}

// The deadline ends the exchange when the child answers and then holds the
// process open: the reply is reported, and the outcome names the timeout with
// no exit status, so an unfinished exchange is never a success.
func TestExchangeDeadlineEndsHangAfterReply(t *testing.T) {
	started := time.Now()
	res, rec, _ := exchangeHelper(t, "answer-then-hang", 0, ExchangeOptions{TimeoutMs: 400})
	elapsed := time.Since(started)
	if !res.Matched {
		t.Fatalf("the reply before the hang was not matched: %+v", res)
	}
	if !rec.Printed {
		t.Fatalf("the helper published no reply before blocking: %+v", rec)
	}
	if !res.TimedOut || res.Error != "ETIMEDOUT" || res.Status != nil {
		t.Fatalf("hang-after-reply outcome=%+v, want a deadline that ended the child", res)
	}
	if elapsed < 350*time.Millisecond || elapsed > 8*time.Second {
		t.Fatalf("the deadline did not bound the exchange: %s", elapsed)
	}
}

// The deadline ends a child that answered, closed its own stdout and stayed
// alive: the exchange's read already ended at the EOF, so the timeout must be
// named by the stop path that ended the child, not lost because the read
// finished first. Without the deadline-stop normalization this reap came back
// as a bare signal (no ETIMEDOUT on Unix) or as the Windows kill code read as
// a genuine exit status.
func TestExchangeDeadlineEndsCloseStdoutChild(t *testing.T) {
	started := time.Now()
	res, rec, _ := exchangeHelper(t, "answer-then-close-stdout-then-hang", 0, ExchangeOptions{TimeoutMs: 4000})
	elapsed := time.Since(started)
	if !res.Matched || !rec.Printed {
		t.Fatalf("the reply before the close was not matched: res=%+v rec=%+v", res, rec)
	}
	if !res.TimedOut || res.Error != "ETIMEDOUT" || res.Status != nil {
		t.Fatalf("close-stdout hang outcome=%+v, want the deadline named with no exit status", res)
	}
	if elapsed < 3500*time.Millisecond || elapsed > 15*time.Second {
		t.Fatalf("the exchange did not end at the deadline: %s", elapsed)
	}
}

// A child that closes its own stdout and then exits before the deadline is a
// genuine exchange, not a timeout: the read ends at the EOF and the wait
// reaps the child's exit code, with no timeout fields. A late clock over a
// completed exchange is never inferred as a timeout.
func TestExchangeCloseStdoutGenuineExitKeepsStatus(t *testing.T) {
	res, rec, _ := exchangeHelper(t, "answer-then-close-stdout-then-exit", 2, ExchangeOptions{})
	if !res.Matched || !rec.Printed {
		t.Fatalf("the reply before the close was not matched: res=%+v rec=%+v", res, rec)
	}
	if res.Status == nil || *res.Status != 2 {
		t.Fatalf("status=%v, want the child's own exit 2: %+v", res.Status, res)
	}
	if res.TimedOut || res.Error != "" || res.Signal != "" {
		t.Fatalf("a genuine exit after the stdout close must not read as a timeout: %+v", res)
	}
}

// Output stays bounded: a child that answers and then floods keeps the caller's
// memory bounded and the overrun reported.
func TestExchangeBoundsOutput(t *testing.T) {
	res, _, _ := exchangeHelper(t, "chatter", 0, ExchangeOptions{Bound: 8192})
	if !res.Matched || !res.Truncated {
		t.Fatalf("flooding child: matched=%t truncated=%t len=%d, want a matched run that names the overrun", res.Matched, res.Truncated, len(res.Stdout))
	}
	if len(res.Stdout) > 8192 {
		t.Fatalf("stdout=%d bytes past the 8192 bound", len(res.Stdout))
	}
}

// F2: a matching reply followed by a single stdout line past the scanner's own
// line ceiling is an unusable exchange even when the child exits 0. The
// scanner stops on the overlong line without a scanned line, so the bound
// branch never runs: only the scanner error can mark the exchange truncated.
// Without that mark the result keeps Matched, the clean exit and no overrun,
// and the catalog helper reads the exchange as successful over output it could
// not capture (the guarantee of skills/soho/references/kinds.md).
func TestExchangeOverlongLineAfterReplyIsInconclusive(t *testing.T) {
	res, rec, _ := exchangeHelper(t, "answer-then-overlong", 0, ExchangeOptions{})
	if !res.Matched {
		t.Fatalf("a fixture that printed the reply was not matched: %+v", res)
	}
	if res.Status == nil || *res.Status != 0 || res.Signal != "" {
		t.Fatalf("status=%v signal=%q, want the child's clean exit: %+v", res.Status, res.Signal, res)
	}
	if res.TimedOut || res.Error != "" {
		t.Fatalf("a clean child exit must not read as a timeout or a failure: %+v", res)
	}
	if !res.Truncated {
		t.Fatalf("an overlong line after a matching reply kept the trusted result: %+v", res)
	}
	if !rec.Printed {
		t.Fatalf("the fixture published no reply: %+v", rec)
	}
	if !strings.Contains(res.Stdout, exchangeReplyLine) {
		t.Fatalf("stdout=%q, want the captured reply", res.Stdout)
	}
}

// The scanner-error branch keeps draining the pipe while it stops trusting
// stdout: this overlong line is far past the OS pipe buffer, so the child
// completes the write and exits 0 only if the caller keeps reading after the
// scanner stopped. The exchange must end truncated with the child's clean
// exit, not with the deadline ending a child blocked on the write.
func TestExchangeOverlongLineStillDrainsPipe(t *testing.T) {
	started := time.Now()
	res, rec, _ := exchangeHelper(t, "answer-then-huge-overlong", 0, ExchangeOptions{TimeoutMs: 4000})
	elapsed := time.Since(started)
	if !res.Matched || !res.Truncated {
		t.Fatalf("matched=%t truncated=%t, want the reply kept and the overrun named", res.Matched, res.Truncated)
	}
	if res.Status == nil || *res.Status != 0 {
		t.Fatalf("status=%v signal=%q timedOut=%t error=%q, want the clean exit of a child that was never blocked: %+v", res.Status, res.Signal, res.TimedOut, res.Error, res)
	}
	if res.TimedOut || res.Error != "" || elapsed > 3*time.Second {
		t.Fatalf("the exchange ran to the deadline instead of ending at the child's exit: elapsed=%s %+v", elapsed, res)
	}
	if !rec.Printed {
		t.Fatalf("the fixture published no reply: %+v", rec)
	}
}

// A missing program is a lookup failure with no other claim, and a relative
// path is refused without a search.
func TestExchangeLookup(t *testing.T) {
	if res := ExchangeCli("soho-no-such-cli-anywhere", nil, ExchangeOptions{Env: Env{"PATH": t.TempDir()}, TimeoutMs: 500, Bound: 1024}); !res.NotFound || res.Matched {
		t.Fatalf("missing cli: %+v", res)
	}
	if res := ExchangeExecutable("relative/program", nil, ExchangeOptions{TimeoutMs: 500, Bound: 1024}); !res.NotFound {
		t.Fatalf("relative path: %+v", res)
	}
}

var _ = exec.Command
