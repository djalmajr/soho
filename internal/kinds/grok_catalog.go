package kinds

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

// The bounded Grok effort preflight (issue #565): before a fresh Grok worker
// opens with an explicit model and effort, soho asks the harness's own catalog,
// in the worker's own execution context, whether that exact model advertises a
// determinate effort menu that excludes the requested level. The launcher does
// not run the query itself: a query from the launcher answers for the
// launcher's Grok profile, and the warning is about the worker's. Instead the
// launcher runs one bounded helper (this package's GrokCatalogProbe, entered
// through the private soho mode GrokCatalogProbeMode) in the context the worker
// will run in — the pane shell on the legacy transport, hc exec on Core — and
// the helper performs one initialize exchange over
// `grok agent --no-leader stdio`: it holds stdin open until the matching
// successful reply arrives (an immediate EOF can make the harness exit 0 with
// no reply), then waits for the child, and exits 0 only on that full
// outcome. Everything the exchange cannot answer firmly stays inconclusive:
// no second guess, no clamp, no launch change.
const (
	grokEffortProbeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}` + "\n"
	grokEffortProbeOutput  = 1 << 20
)

// GrokCatalogOutcome is one worker-context probe result as the transport
// surfaced it. Run reports that a probe attempt happened on a path this spawn
// can run it on. Code is the helper's exit code (0 only when the child answered
// the initialize line with the matching successful reply and then exited 0; the
// helper exits 2 when its deadline ended the exchange). TimedOut names that
// timeout distinctly, so no caller has to read an exit code to learn it. Reply
// is the helper's captured stdout: the framed JSON-RPC lines it read from grok.
// Truncated names an output bound the exchange cut.
type GrokCatalogOutcome struct {
	Run       bool
	NotFound  bool
	TimedOut  bool
	Truncated bool
	Code      int
	Reply     string
}

// GrokEffortCatalogWarning returns the one-line warning for a worker-context
// probe outcome: non-empty only when the probe ran, succeeded (exit 0, no
// timeout, no truncation, grok present) and its reply determinately shows the
// row of exactly model advertising a non-empty effort menu without effort.
// Every other outcome returns "": a probe that did not run or could not reach
// the worker context, a helper or grok that failed or timed out, output past
// the bound, or a reply the parse refuses (malformed, an error row, no or
// duplicated row for model, incomplete per-model capability data). The exit
// code is a hard guard: a reply from a child that exited non-zero is not a
// successful query. Nothing from the reply beyond the row's id and level
// values reaches the message: no raw catalog, path, endpoint, env value or
// provider diagnostic.
func GrokEffortCatalogWarning(model, effort string, out GrokCatalogOutcome) string {
	if model == "" || effort == "" || !out.Run || out.NotFound || out.TimedOut || out.Truncated {
		return ""
	}
	if out.Code != 0 || len(out.Reply) > grokEffortProbeOutput {
		return ""
	}
	levels, ok := ParseGrokInitEfforts(out.Reply, model)
	if !ok || len(levels) == 0 {
		return ""
	}
	for _, level := range levels {
		if level == effort {
			return ""
		}
	}
	quoted := make([]string, 0, len(levels))
	for _, level := range levels {
		quoted = append(quoted, textutil.QuoteControls(level))
	}
	return fmt.Sprintf("grok model %s does not list effort %s (its native menu lists %s); the worker opens with the requested argument and grok applies its own fallback",
		textutil.QuoteControls(model), textutil.QuoteControls(effort), strings.Join(quoted, ", "))
}

// GrokCatalogProbeTimeout is the bound one worker-context catalog query gets:
// the model-listing timeout (SOHO_MODELS_TIMEOUT, 20 s fallback). It is the
// same budget the other harness listings use, so one slow CLI costs the same
// delay wherever soho reads it.
func GrokCatalogProbeTimeout(env platform.Env) int { return modelListTimeout(env) }

// GrokCatalogProbeMode is the private soho entry point of the catalog helper,
// routed in cmd/soho before any configuration, state or transport work, like
// the worker-exit supervisor. It runs one bounded initialize exchange against
// the grok on its own PATH, in its own cwd, so it answers for the Grok profile
// of the shell it runs in. Flags: --cwd <dir> (chdir first), --timeout-ms <n>
// (the whole-exchange bound), --receipt <path> (write the outcome receipt
// there atomically; without it the reply goes to stdout) and --not-after <ms>
// (the wall-clock deadline of the caller's receipt wait; past it the helper
// publishes nothing, because the caller has removed the receipt path it was
// writing to).
// Exit 0 means the exchange succeeded and the reply is determinate; exit 1 means
// inconclusive (including a missing grok); exit 2 means the deadline ended the
// exchange; exit 4 means a malformed invocation. The helper is limited to this
// one catalog query: no session, no prompt, no inference request.
// --grok selects the absolute executable resolved for the worker.
const GrokCatalogProbeMode = "--soho-grok-catalog-probe"

// GrokCatalogProbeArgv is the argv the launcher runs the helper with, after
// its own executable path. The timeout travels in argv because the worker
// context does not inherit the launcher's environment (hc exec runs the
// program with the core's environment). notAfterUnixMs is the wall-clock
// instant the launcher stops waiting for the receipt (its own clock, the
// exchange bound plus the receipt grace): a pane's shell is not stopped when
// that wait ends, so past this instant a publish would land where the launcher
// already removed its receipt, and the helper skips it. 0 names no deadline
// and keeps the older publish-always contract.
func GrokCatalogProbeArgv(cwd string, timeoutMs int, receipt string, notAfterUnixMs int64, grokProgram string) []string {
	argv := []string{GrokCatalogProbeMode, "--cwd", cwd, "--timeout-ms", strconv.Itoa(timeoutMs)}
	if receipt != "" {
		argv = append(argv, "--receipt", receipt)
	}
	if notAfterUnixMs > 0 {
		argv = append(argv, "--not-after", strconv.FormatInt(notAfterUnixMs, 10))
	}
	if grokProgram != "" {
		argv = append(argv, "--grok", grokProgram)
	}
	return argv
}

// GrokCatalogReceipt is the outcome receipt the helper writes in receipt mode.
// Exit carries the same code the helper exits with; Stdout is the captured
// grok output; Truncated names an output bound the exchange cut.
type GrokCatalogReceipt struct {
	Exit      int    `json:"exit"`
	Stdout    string `json:"stdout"`
	Truncated bool   `json:"truncated"`
}

// GrokCatalogProbe runs the helper. It returns the exit code and a write error
// when the receipt could not be placed.
func GrokCatalogProbe(args []string) (int, error) {
	cwd, timeoutMs, receipt, grokProgram := "", 0, "", ""
	var notAfter int64
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--cwd", "--timeout-ms", "--receipt", "--not-after", "--grok":
			if i+1 >= len(args) {
				return 4, nil
			}
			i++
			switch args[i-1] {
			case "--cwd":
				cwd = args[i]
			case "--receipt":
				receipt = args[i]
			case "--not-after":
				n, err := strconv.ParseInt(args[i], 10, 64)
				if err != nil || n <= 0 {
					return 4, nil
				}
				notAfter = n
			case "--grok":
				grokProgram = args[i]
			default:
				n, err := strconv.Atoi(args[i])
				if err != nil || n <= 0 {
					return 4, nil
				}
				timeoutMs = n
			}
		default:
			return 4, nil
		}
	}
	if cwd == "" || timeoutMs <= 0 {
		return 4, nil
	}
	// The caller's receipt deadline: a pane's shell that starts this helper
	// past it (or an exchange that runs past it) answers nothing — the caller
	// stopped waiting and removed its receipt path, so any file published now
	// would sit in the session directory unreaped. Refuse before the exchange,
	// and check again at publish time for a publish that straddles cleanup.
	// The publish window closes one receipt-poll interval before the deadline:
	// the check and the rename are separate steps, so a publish accepted right
	// at the deadline could still land after the caller's cleanup; closing the
	// window short makes the check a sufficient condition, and a receipt that
	// is accepted still has a full poll interval left to be read.
	pastDeadline := func() bool {
		return notAfter > 0 && !platform.Now().Before(time.UnixMilli(notAfter).Add(-grokCatalogPublishMargin))
	}
	if pastDeadline() {
		return 2, nil
	}
	if grokProgram != "" && !filepath.IsAbs(grokProgram) {
		// The name travels from the launcher's resolved worker executable; a
		// bare name here would search the filtered PATH the flag exists to skip.
		return 4, nil
	}
	if err := os.Chdir(cwd); err != nil {
		return 4, nil
	}
	harnessArgs := []string{"agent", "--no-leader", "stdio"}
	exchangeOpts := platform.ExchangeOptions{
		Env:       platform.EnvFromOS(),
		Cwd:       cwd,
		Write:     grokEffortProbeRequest,
		Match:     grokInitReplyMatched,
		TimeoutMs: timeoutMs,
		Bound:     grokEffortProbeOutput,
	}
	var r platform.ExchangeResult
	if grokProgram != "" {
		// The launcher resolved the worker's executable from the unfiltered
		// environment; run that exact program and skip the PATH search, so a
		// worker context with PATH removed still answers for its own harness.
		r = platform.ExchangeExecutable(grokProgram, harnessArgs, exchangeOpts)
	} else {
		r = platform.ExchangeCli("grok", harnessArgs, exchangeOpts)
	}
	code := grokCatalogHelperCode(r)
	var err error
	if receipt != "" {
		if pastDeadline() {
			// The exchange answered, but the caller stopped waiting while it
			// ran: publish nothing rather than leave the receipt (or its
			// partial file) behind.
			return code, nil
		}
		if grokCatalogPublishHook != nil {
			// The publish seam: see grokCatalogPublishHook. Production leaves
			// it nil; the pause a pane's shell could take here (after the
			// check, before the write) is what the tests inject.
			grokCatalogPublishHook(receipt)
		}
		err = writeCatalogReceipt(receipt, GrokCatalogReceipt{Exit: code, Stdout: r.Stdout, Truncated: r.Truncated})
		if err != nil && errors.Is(err, fs.ErrNotExist) {
			// The receipt directory is gone: the caller cleaned up between the
			// deadline check and the publish, and the publish lost the race it
			// was allowed to run. That is the designed outcome, not a failure
			// to report on the pane's stderr.
			err = nil
		}
	} else {
		_, _ = os.Stdout.WriteString(r.Stdout)
	}
	return code, err
}

// grokCatalogHelperCode maps one exchange result onto the helper's exit code:
// 2 when a deadline ended the exchange, 0 only when the matching reply
// arrived and the child then exited 0, 1 for every other outcome (missing
// grok, no matching reply, a non-zero child, truncated output).
func grokCatalogHelperCode(r platform.ExchangeResult) int {
	if r.TimedOut || r.Error == "ETIMEDOUT" {
		return 2
	}
	if !r.Matched || r.NotFound || r.Truncated || r.Status == nil || *r.Status != 0 {
		return 1
	}
	return 0
}

// grokInitReplyMatched reports whether one stdout line is a successful
// initialize reply for request id 1. Only the envelope is inspected here; the
// catalog itself is parsed once, by the launcher, from the collected reply.
func grokInitReplyMatched(line []byte) bool {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" || trimmed[0] != '{' {
		return false
	}
	var reply grokInitReply
	if err := json.Unmarshal([]byte(trimmed), &reply); err != nil {
		return false
	}
	return reply.JSONRPC == "2.0" && reply.Result != nil && reply.Error == nil &&
		strings.TrimSpace(string(reply.ID)) == "1"
}

// writeCatalogReceipt publishes the receipt with a rename, so a polling
// launcher never sees a half-written file. It must not create directories:
// on the legacy path the receipt lives in a directory the caller owns and
// removes when it stops waiting, and a publish that lands after that cleanup
// has to fail rather than recreate the directory and leave it behind.
func writeCatalogReceipt(path string, r GrokCatalogReceipt) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	part := path + ".part"
	if err := os.WriteFile(part, data, 0o600); err != nil {
		return err
	}
	return os.Rename(part, path)
}

// grokProbeReceiptGrace is the window the launcher-side bound adds to the
// exchange bound: the time the worker's shell needs to start the helper and the
// helper needs to publish its receipt after the exchange itself is over.
const grokProbeReceiptGrace = 2 * time.Second

// grokCatalogPublishMargin closes the helper's publish window this far before
// the caller's deadline, so the deadline check and the rename cannot straddle
// the caller's cleanup. It covers the interval a polling backend reads the
// receipt at (internal/herdr polls every 20 ms); a receipt published inside the
// window still has the margin left to be read before the wait ends.
const grokCatalogPublishMargin = 50 * time.Millisecond

// CatalogReceiptTimeout is the launcher-side bound for one worker-context
// catalog query: the exchange bound the helper was given plus the grace the
// receipt needs to land.
func CatalogReceiptTimeout(timeoutMs int) time.Duration {
	return time.Duration(timeoutMs)*time.Millisecond + grokProbeReceiptGrace
}

// ParseCatalogReceipt reads one helper receipt. An empty body, a body past the
// output bound and an unparsable body all report a probe that ran and gave no
// successful query: a helper that could not report its answer is not evidence.
func ParseCatalogReceipt(data []byte) GrokCatalogOutcome {
	if len(data) == 0 {
		return GrokCatalogOutcome{Run: true, Code: 1}
	}
	if len(data) > grokEffortProbeOutput*2 {
		return GrokCatalogOutcome{Run: true, Code: 1, Truncated: true}
	}
	var r GrokCatalogReceipt
	if err := json.Unmarshal(data, &r); err != nil {
		return GrokCatalogOutcome{Run: true, Code: 1}
	}
	return GrokCatalogOutcome{Run: true, Code: r.Exit, Reply: r.Stdout, Truncated: r.Truncated}
}

// grokCatalogPublishHook, when set, runs between the publish-time deadline
// check and the receipt write, with the receipt path. Production leaves it
// nil. A test holds the window open on it (the pause the pane's shell or a
// descheduled helper could take there) to pin behavior inside that window:
// the caller's cleanup landing at that instant must leave nothing behind and
// must not recreate the receipt directory.
var grokCatalogPublishHook func(receiptPath string)

// grokInitReply is one JSON-RPC line of the initialize exchange. Only the
// envelope fields the probe needs are typed; every other field (session
// identity, commands, provider data) is ignored and never reprinted.
type grokInitReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  *grokInitResult `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type grokInitResult struct {
	Meta *struct {
		ModelState *struct {
			AvailableModels []grokInitModel `json:"availableModels"`
		} `json:"modelState"`
	} `json:"_meta"`
}

type grokInitModel struct {
	ModelID string `json:"modelId"`
	Meta    *struct {
		Supports json.RawMessage `json:"supportsReasoningEffort"`
		Efforts  json.RawMessage `json:"reasoningEfforts"`
	} `json:"_meta"`
}

// ParseGrokInitEfforts selects the row of exactly modelID from the initialize
// replies on the probe's stdout (never the current or a neighboring row) and
// returns its level values. Replies are read per newline-delimited JSON-RPC
// line, as the stdio transport frames them; a reply pretty-printed across
// lines parses as no reply and stays inconclusive. ok is false when the whole
// response is refused: no successful reply for id 1, a model row without an
// id, a duplicated row for modelID, no row for modelID, a row whose capability
// data is incomplete (a missing _meta, supportsReasoningEffort false, or an
// effort menu that is absent, null, empty or holds an entry without a string
// value), or more than one successful reply. A hostile entry rejects the whole
// menu rather than being filtered out.
func ParseGrokInitEfforts(stdout, modelID string) ([]string, bool) {
	var match *grokInitModel
	replied := false
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] != '{' {
			continue
		}
		var reply grokInitReply
		if err := json.Unmarshal([]byte(line), &reply); err != nil {
			continue
		}
		if reply.JSONRPC != "2.0" || reply.Result == nil || reply.Error != nil {
			continue
		}
		if strings.TrimSpace(string(reply.ID)) != "1" {
			continue
		}
		if replied {
			return nil, false
		}
		replied = true
		var models []grokInitModel
		if reply.Result.Meta != nil && reply.Result.Meta.ModelState != nil {
			models = reply.Result.Meta.ModelState.AvailableModels
		}
		for i := range models {
			if models[i].ModelID == "" {
				return nil, false
			}
			if models[i].ModelID != modelID {
				continue
			}
			if match != nil {
				return nil, false
			}
			match = &models[i]
		}
	}
	if match == nil {
		return nil, false
	}
	if match.Meta == nil {
		return nil, false
	}
	if len(match.Meta.Supports) > 0 {
		var supports bool
		if err := json.Unmarshal(match.Meta.Supports, &supports); err != nil || !supports {
			return nil, false
		}
	}
	if len(match.Meta.Efforts) == 0 || string(match.Meta.Efforts) == "null" {
		return nil, false
	}
	var entries []struct {
		Value *string `json:"value"`
	}
	if err := json.Unmarshal(match.Meta.Efforts, &entries); err != nil || len(entries) == 0 {
		return nil, false
	}
	levels := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Value == nil || *entry.Value == "" {
			return nil, false
		}
		levels = append(levels, *entry.Value)
	}
	return levels, true
}
