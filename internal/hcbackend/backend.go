// Package hcbackend is the herdr-core (hc) backend for the transport
// contracts (internal/transport): the second implementation alongside the
// Herdr backend (internal/herdr), for transport=hc (DJA-604 stage 2b).
// internal/backend selects it when the resolved transport mode is hc.
//
// Every hc call goes through the per-instance runner of the internal/hc
// client the constructor builds (default: platform.RunCli for "hc"); there
// is no package-global seam. Each launch is clamped to the herdr rule's
// timeout: the call's timeout when it names one, else 30s. Methods this
// slice does not implement return a *transport.Failure of kind
// FailureUnsupported naming the method and "with transport=hc". The Window
// surface is no-ops (hc has no panes, tabs, layout or focus, and herdr-app
// owns them), except Split and CreateTab, which must produce a pane and so
// fail as unsupported.
package hcbackend

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// SessionLabel is the terminal label that carries the soho session id the
// backend scopes its roster by.
const SessionLabel = "soho.session"

// defaultRecentLines is the history line count a recent-unwrapped read asks
// for when the request names none: the count every current
// recent-unwrapped caller passes.
const defaultRecentLines = 40

// hcTimeoutDefault is the herdr rule's default (herdr.Timeout) for an hc
// launch that carries no call timeout of its own.
const hcTimeoutDefault = 30 * time.Second

// ErrNotInHcTerminal is returned by Session (and the backend's session
// resolution) when HC_TERMINAL_ID is not set: the process is not inside an
// hc terminal.
var ErrNotInHcTerminal = errors.New("not inside an hc terminal: HC_TERMINAL_ID is not set")

// New builds the hc backend's Services for the environment the process was
// given. It never runs hc itself: the first launch happens on the first
// method that needs one (the session read among them).
func New(env platform.Env) transport.Services {
	return NewWithClient(env, hc.New(env))
}

// NewWithClient builds the hc backend's Services using the provided hc client.
func NewWithClient(env platform.Env, client *hc.Client) transport.Services {
	b := &backend{env: env, client: client}
	return transport.Services{Runtime: b, Window: b, Legacy: b, Terminal: b}
}

// backend implements all four transport interfaces. Window methods are
// no-ops (or unsupported where they must produce a pane); the Legacy and the
// remaining Transport/Runtime methods this slice does not implement refuse
// as unsupported.
type backend struct {
	env          platform.Env
	client       *hc.Client
	sessionMu    sync.Mutex
	sessionDone  bool
	sessionValue string
	sessionErr   error

	abs               func(string) (string, error)
	readyRemaining    func(time.Time) time.Duration
	readyContext      func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	envDropExecutable func() (string, error)
	caller            callerState
	// hooksOffWarned remembers the (agent name, hooks_off value) pairs this
	// instance has already warned about, so spawn retries on the same
	// backend instance do not repeat the unresolvable-`env` warning
	// (SOH-749 F3). One instance serves one invocation's retries.
	hooksOffMu     sync.Mutex
	hooksOffWarned map[string]bool
}

// warnHooksOffOnce records a (agent name, value) hooks_off warning the
// first time this backend instance sees the pair and reports whether the
// caller should print it.
func (b *backend) warnHooksOffOnce(name, value string) bool {
	b.hooksOffMu.Lock()
	defer b.hooksOffMu.Unlock()
	if b.hooksOffWarned == nil {
		b.hooksOffWarned = map[string]bool{}
	}
	key := name + "\x00" + value
	if b.hooksOffWarned[key] {
		return false
	}
	b.hooksOffWarned[key] = true
	return true
}

// Compile-time proof of the optional capability the Grok effort preflight
// (issue #565) asks the runtime for: the worker-context execution above.
var _ transport.WorkerExec = (*backend)(nil)

func (b *backend) readinessRemaining(deadline time.Time) time.Duration {
	if b.readyRemaining != nil {
		return b.readyRemaining(deadline)
	}
	return time.Until(deadline)
}

func (b *backend) readinessContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if b.readyContext != nil {
		return b.readyContext(ctx, timeout)
	}
	return context.WithTimeout(ctx, timeout)
}

func (b *backend) absPath(path string) (string, error) {
	if b.abs != nil {
		return b.abs(path)
	}
	return filepath.Abs(path)
}

// Session.

// Session resolves the soho session id the caller's own terminal carries:
// the soho.session label of `hc get $HC_TERMINAL_ID --json`, or
// "hc-<address>" when the label is absent. Outside an hc terminal it is an
// error.
func Session(env platform.Env) (string, error) {
	b := &backend{env: env, client: hc.New(env)}
	return b.session(context.Background(), transport.Call{})
}

// session resolves the session through the instance's runner, lazily and
// within the request's budget (ctx and call, through run). The value is
// memoized, so no later call issues the session read again; so is a failure
// the read met with the full default budget, judged before the read. A
// failure under a shorter budget, or one the request's cancellation caused,
// is not memoized: a later call with more time reads again. The lock is not
// held across the read, so a caller never waits on another caller's read;
// concurrent first reads may each launch, and the first stored result wins.
func (b *backend) session(ctx context.Context, call transport.Call) (string, error) {
	b.sessionMu.Lock()
	if b.sessionDone {
		value, err := b.sessionValue, b.sessionErr
		b.sessionMu.Unlock()
		return value, err
	}
	b.sessionMu.Unlock()
	full := fullBudget(ctx, call)
	value, err := b.sessionOf(ctx, call)
	if err != nil && !errors.Is(err, ErrNotInHcTerminal) && (!full || (ctx != nil && ctx.Err() != nil)) {
		return value, err
	}
	b.sessionMu.Lock()
	defer b.sessionMu.Unlock()
	if !b.sessionDone {
		b.sessionValue, b.sessionErr, b.sessionDone = value, err, true
	}
	return b.sessionValue, b.sessionErr
}

func (b *backend) sessionOf(ctx context.Context, call transport.Call) (string, error) {
	addr := b.env.Get("HC_TERMINAL_ID")
	if addr == "" {
		return "", ErrNotInHcTerminal
	}
	out, err := b.run(ctx, call, "get", addr)
	if err != nil {
		return "", err
	}
	return sessionFromGet(out)
}

// fullBudget reports whether a launch under ctx and call runs with the
// default 30s: no call timeout, a live parent, and no parent deadline
// sooner than it.
func fullBudget(ctx context.Context, call transport.Call) bool {
	if call.Timeout > 0 {
		return false
	}
	if ctx != nil {
		if ctx.Err() != nil {
			return false
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < hcTimeoutDefault {
			return false
		}
	}
	return true
}

// sessionFromGet extracts the session from one decoded hc get record: the
// soho.session label when it names one, else "hc-<address>".
func sessionFromGet(stdout string) (string, error) {
	obj, ok := terminalObject(stdout)
	if !ok {
		return "", errors.New("hc get returned no terminal record")
	}
	if session := sessionOfRecord(obj); session != "" {
		return session, nil
	}
	return "", errors.New("hc get returned no soho.session label and no address for the session fallback")
}

// sessionLabelOfRecord is one terminal record's explicit soho.session
// label ("" when it has none): the value a labeled listing selects.
func sessionLabelOfRecord(obj *jsonjs.Object) string {
	if labels, ok := obj.Get("labels"); ok {
		if labelsObj, ok := labels.(*jsonjs.Object); ok {
			if v, ok := labelsObj.Get(SessionLabel); ok {
				if label, isString := v.(string); isString && label != "" {
					return label
				}
			}
		}
	}
	return ""
}

// sessionOfRecord is one terminal record's soho session: the soho.session
// label when it names one, else the "hc-<address>" fallback the session
// resolution uses ("" when the record names neither).
func sessionOfRecord(obj *jsonjs.Object) string {
	if label := sessionLabelOfRecord(obj); label != "" {
		return label
	}
	if v, ok := obj.Get("address"); ok {
		if address, isString := v.(string); isString && address != "" {
			return "hc-" + address
		}
	}
	return ""
}

// Shared helpers.

// run applies the herdr rule's timeout to one hc launch: the call's
// timeout when it names one, else 30s, nested as the context deadline the
// runner inherits — the internal/hc Launch seam carries no timeout
// argument, so the deadline is the clamp the launch runs under.
func (b *backend) run(ctx context.Context, call transport.Call, args ...string) (string, error) {
	timeout := hcTimeoutDefault
	if call.Timeout > 0 {
		timeout = call.Timeout
	}
	if ctx == nil {
		// Transport consumers may pass a nil context (core.Orphans does).
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return b.client.Run(ctx, args...)
}

// addr renders one target for an hc call: the id, or the machine-prefixed
// address hc documents for a remote terminal (machine/t7).
func addr(target transport.Target) string {
	if target.Machine != "" {
		return target.Machine + "/" + target.ID
	}
	return target.ID
}

// failure maps one failed hc launch onto a transport failure: exit 3 is the
// named target not existing, a missing binary and every other failure are
// the backend being unreachable; the cause is the hc error's own text.
func failure(err error) *transport.Failure {
	var hcErr *hc.Error
	if errors.As(err, &hcErr) {
		if hcErr.Exit == hc.ExitNotFound {
			return &transport.Failure{Kind: transport.FailureNotFound, Message: hcErr.Error(), Cause: err}
		}
		return &transport.Failure{Kind: transport.FailureUnavailable, Message: hcErr.Error(), Cause: err}
	}
	return &transport.Failure{Kind: transport.FailureUnavailable, Message: err.Error(), Cause: err}
}

// notFound reports whether the failed launch was hc's not-found exit (3).
func notFound(err error) bool {
	var hcErr *hc.Error
	return errors.As(err, &hcErr) && hcErr.Exit == hc.ExitNotFound
}

// unsupported names one method that has no hc equivalent this slice
// implements, the way the contracts expect a second backend to refuse.
func unsupported(method string) *transport.Failure {
	return &transport.Failure{Kind: transport.FailureUnsupported, Message: method + " is not supported with transport=hc"}
}

// terminalObject decodes one hc get stdout as the terminal record; the bool
// is false when it is not a JSON object.
func terminalObject(stdout string) (*jsonjs.Object, bool) {
	v, err := jsonjs.Parse([]byte(stdout))
	if err != nil {
		return nil, false
	}
	obj, ok := v.(*jsonjs.Object)
	return obj, ok
}

// stateOf maps one terminal record onto soho's state words: a finished
// terminal is gone, a live one carries its 7501 word (idle, working,
// blocked, done, error — passed through as reported, never inferred), and a
// live one with no status is unknown.
func stateOf(obj *jsonjs.Object) string {
	if v, ok := obj.Get("state"); ok {
		if state, isString := v.(string); isString && state == "finished" {
			return "gone"
		}
	}
	raw, ok := obj.Get("status")
	if !ok || raw == nil {
		return "unknown"
	}
	if word, isString := raw.(string); isString && word != "" {
		return word
	}
	status, ok := raw.(*jsonjs.Object)
	if !ok {
		return "unknown"
	}
	if v, ok := status.Get("state"); ok {
		if word, isString := v.(string); isString && word != "" {
			return word
		}
	}
	return "unknown"
}

// nativeStateOf extracts the terminal record's raw string lifecycle
// ("live", "finished", etc.). Missing or non-string values return "".
func nativeStateOf(obj *jsonjs.Object) string {
	if obj == nil {
		return ""
	}
	if v, ok := obj.Get("state"); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// statusMsgOf returns the terminal record's status message (the hc
// status.msg, "" when the record reports none) exactly as hc wrote it, so
// a consumer that maps the state word can also carry the reported cause.
func statusMsgOf(obj *jsonjs.Object) string {
	raw, ok := obj.Get("status")
	if !ok || raw == nil {
		return ""
	}
	status, ok := raw.(*jsonjs.Object)
	if !ok {
		return ""
	}
	if v, ok := status.Get("msg"); ok {
		if msg, isString := v.(string); isString {
			return msg
		}
	}
	return ""
}

// turnRaw returns a terminal record's turn counter exactly as hc wrote it:
// an unsigned 64-bit integer literal (the schema's uint64), read from the
// raw JSON and never passed through float64, so every value keeps its
// identity. An absent or malformed turn is no sequence.
func turnRaw(record json.RawMessage) json.RawMessage {
	var rec struct {
		Turn json.RawMessage `json:"turn"`
	}
	if json.Unmarshal(record, &rec) != nil {
		return nil
	}
	text := string(rec.Turn)
	if text == "" {
		return nil
	}
	if _, err := strconv.ParseUint(text, 10, 64); err != nil {
		return nil
	}
	return json.RawMessage(text)
}

// listRecords returns the raw JSON of each terminal in an `hc ls` answer,
// in order, for the fields read byte for byte (turnRaw).
func listRecords(stdout string) []json.RawMessage {
	var list struct {
		Terminals []json.RawMessage `json:"terminals"`
	}
	if json.Unmarshal([]byte(stdout), &list) != nil {
		return nil
	}
	return list.Terminals
}

// listTurn is the turn of the i-th record of an `hc ls` answer, or no
// sequence when the raw list does not line up.
func listTurn(records []json.RawMessage, i int) json.RawMessage {
	if i < 0 || i >= len(records) {
		return nil
	}
	return turnRaw(records[i])
}

// nameOf reads the record's name ("" when the terminal is unnamed).
func nameOf(obj *jsonjs.Object) string {
	if v, ok := obj.Get("name"); ok {
		if name, isString := v.(string); isString {
			return name
		}
	}
	return ""
}

// parentOf reads the record's parent address ("" when absent or not a string).
func parentOf(obj *jsonjs.Object) string {
	parent, _ := listedParent(obj)
	return parent
}

// addressOf reads the record's address ("" when absent).
func addressOf(obj *jsonjs.Object) string {
	if v, ok := obj.Get("address"); ok {
		if address, isString := v.(string); isString {
			return address
		}
	}
	return ""
}

// listedAddress is a listing record's terminal address. A record whose
// address is missing, not a string or empty is a protocol failure that
// refuses the whole listing: callers use a valid listing as proof that a
// terminal is absent, and a record without identity proves nothing.
func listedAddress(rec *jsonjs.Object) (string, *transport.Failure) {
	if address := addressOf(rec); address != "" {
		return address, nil
	}
	return "", &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a terminal without an address"}
}

// listedParent reads the record's parent: "" and known when it is omitted,
// the string when it is one. A parent of any other type is unknown, never
// "no parent", and never fails the listing the other consumers read.
func listedParent(rec *jsonjs.Object) (parent string, known bool) {
	value, ok := rec.Get("parent")
	if !ok {
		return "", true
	}
	parent, ok = value.(string)
	return parent, ok
}

// cwdOf reads the record's cwd ("" when the terminal reports none).
func cwdOf(obj *jsonjs.Object) string {
	if v, ok := obj.Get("cwd"); ok {
		if cwd, isString := v.(string); isString && cwd != "" {
			return cwd
		}
	}
	if raw, ok := obj.Get("foreground"); ok && raw != nil {
		if fg, ok := raw.(*jsonjs.Object); ok {
			if v, ok := fg.Get("cwd"); ok {
				if cwd, isString := v.(string); isString && cwd != "" {
					return cwd
				}
			}
		}
	}
	return ""
}

// currentCwdOf preserves the provenance of a reported foreground directory.
func currentCwdOf(obj *jsonjs.Object) string {
	if raw, ok := obj.Get("foreground"); ok {
		if foreground, ok := raw.(*jsonjs.Object); ok {
			if raw, ok := foreground.Get("cwd"); ok {
				if cwd, ok := raw.(string); ok {
					return cwd
				}
			}
		}
	}
	return ""
}

// programHints renders one terminal record's program hints: the nonempty
// status app first, then foreground.name when present and different, then the
// basename of argv[0] when present and different (both slash styles normalized
// for the basename; no shell parsing and no other argv element is inspected).
// Hints only: canonical kind matching stays in the kinds catalog.
func programHints(obj *jsonjs.Object) []string {
	var hints []string
	if raw, ok := obj.Get("status"); ok && raw != nil {
		if status, ok := raw.(*jsonjs.Object); ok {
			if v, ok := status.Get("app"); ok {
				if app, isString := v.(string); isString && app != "" {
					hints = append(hints, app)
				}
			}
		}
	}
	if raw, ok := obj.Get("foreground"); ok && raw != nil {
		if fg, ok := raw.(*jsonjs.Object); ok {
			if v, ok := fg.Get("name"); ok {
				if name, isString := v.(string); isString && name != "" {
					if len(hints) == 0 || hints[0] != name {
						hints = append(hints, name)
					}
				}
			}
		}
	}
	if raw, ok := obj.Get("argv"); ok {
		if args, ok := raw.([]any); ok && len(args) > 0 {
			if exe, ok := args[0].(string); ok && exe != "" {
				if base := executableBase(exe); base != "" {
					dup := false
					for _, h := range hints {
						if h == base {
							dup = true
							break
						}
					}
					if !dup {
						hints = append(hints, base)
					}
				}
			}
		}
	}
	return hints
}

// executableBase takes the basename of an executable path with both slash
// styles normalized (a bare name is its own basename).
func executableBase(exe string) string {
	return path.Base(strings.ReplaceAll(exe, "\\", "/"))
}

// launchProfileOf reads the record's soho.launch_profile label: an actual
// string at the exact label key ("" when the labels are absent, not a map,
// or the label is missing, null or not a string).
func launchProfileOf(obj *jsonjs.Object) string {
	if labels, ok := obj.Get("labels"); ok {
		if labelsObj, ok := labels.(*jsonjs.Object); ok {
			if v, ok := labelsObj.Get(transport.LaunchProfileLabel); ok {
				if profile, isString := v.(string); isString {
					return profile
				}
			}
		}
	}
	return ""
}

// reportedOf reads the record's top-level reported flag: true only when it
// is the actual bool true (absent, null, false or another type stay false,
// never coerced).
func reportedOf(obj *jsonjs.Object) bool {
	if v, ok := obj.Get("reported"); ok {
		if reported, isBool := v.(bool); isBool && reported {
			return true
		}
	}
	return false
}

// reporterAppOf reads the record's status.app: an actual string ("" when the
// status is absent, null or not a map, or the app is missing, null or not a
// string).
func reporterAppOf(obj *jsonjs.Object) string {
	raw, ok := obj.Get("status")
	if !ok || raw == nil {
		return ""
	}
	status, ok := raw.(*jsonjs.Object)
	if !ok {
		return ""
	}
	if v, ok := status.Get("app"); ok {
		if app, isString := v.(string); isString {
			return app
		}
	}
	return ""
}

// nativePIDOf reads the top-level "pid" of the hc get record already fetched
// by Get. Only a bare, positive base-10 integer that fits in int64 qualifies:
// a string, fraction, exponent, null, boolean, zero, negative or overflow
// stays zero, never coerced, and a nested foreground pid is never substituted
// for a missing top-level one. It parses the same record bytes; it issues no
// process query and makes no guess about the caller or its children.
func nativePIDOf(stdout string) int64 {
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &record); err != nil {
		return 0
	}
	raw, ok := record["pid"]
	if !ok {
		return 0
	}
	pid, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// createdMSOf reads the record's top-level numeric creation timestamp with the
// same strict integer rule as nativePIDOf. A string, fraction, overflow or
// absent field stays zero; no coercion or clock guessing is allowed.
func createdMSOf(stdout string) int64 {
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &record); err != nil {
		return 0
	}
	raw, ok := record["created_ms"]
	if !ok {
		return 0
	}
	value, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || value <= 0 {
		return 0
	}
	return value
}

// processRecord keeps one successful hc read's raw record on the reply's
// Process (the exit zero and the record's stdout), so a later slice can read
// how, complete and why out of it.
func processRecord(stdout string) transport.ProcessResult {
	zero := 0
	return transport.ProcessResult{Status: &zero, Stdout: stdout}
}

// readLines maps one read request onto hc's --lines count: visible is the
// screen alone, recent-unwrapped is the history above it with the request's
// Lines (or defaultRecentLines when the request names none). The bool is
// false for a source with no hc equivalent.
func readLines(read transport.Read) (int, bool) {
	switch read.Source {
	case "visible":
		return 0, true
	case "recent-unwrapped":
		if read.Lines != nil {
			return *read.Lines, true
		}
		return defaultRecentLines, true
	default:
		return 0, false
	}
}

// keysHC maps soho's key names onto hc's key names (hc's are lowercase:
// "enter", "ctrl+c", …). Every name soho's commands send today is listed; a
// name not in the map is unsupported, never a guess.
var keysHC = map[string]string{
	"Enter":     "enter",
	"enter":     "enter",
	"esc":       "esc",
	"Esc":       "esc",
	"tab":       "tab",
	"Tab":       "tab",
	"up":        "up",
	"Up":        "up",
	"down":      "down",
	"Down":      "down",
	"t":         "t",
	"ctrl+c":    "ctrl+c",
	"ctrl+u":    "ctrl+u",
	"shift+tab": "shift+tab",
}

// Transport.

// Caller returns the identity claimed from the inherited environment:
// inside when HC_TERMINAL_ID is set, the terminal's address as the pane id,
// the resolved soho session as the workspace id, and no tab. The session
// resolution may issue the instance's one hc get on the first read (it is
// memoized per Services); the environment fields themselves are pure.
func (b *backend) Caller() transport.Caller {
	pane := b.env.Get("HC_TERMINAL_ID")
	session, _ := b.session(context.Background(), transport.Call{})
	return transport.Caller{Inside: pane != "", PaneID: pane, WorkspaceID: session, TabID: ""}
}

// Current is not supported with transport=hc: resolving the caller's
// identity beyond the environment needs a backend herdr-core does not offer
// yet.
func (b *backend) Current(ctx context.Context, call transport.Call) transport.Reply[transport.Caller] {
	return transport.Reply[transport.Caller]{Err: unsupported("Current")}
}

// CheckCaller verifies the calling process runs in the terminal
// HC_TERMINAL_ID claims (SOH-224, caller_check.go) with the legacy
// contract; unknown when its ancestry cannot be read.
func (b *backend) CheckCaller(ctx context.Context, call transport.Call) transport.Reply[transport.CallerCheck] {
	return b.checkCallerNative(ctx, call)
}

// List returns the terminals of the caller's soho session: `hc ls` filtered
// on the soho.session label, which is mandatory — unfiltered, `hc ls` lists
// the user's other terminals too. The request's scope is not honored: the
// session label is the roster scope, and finished terminals are not part of
// the live roster. Scope.All instead lists every live local terminal of the
// machine (listAllLocal): one unfiltered `hc ls`, no caller session read.
func (b *backend) List(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.Terminal] {
	if scope.All {
		return b.listAllLocal(ctx, call)
	}
	session, err := b.session(ctx, call)
	if err != nil {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "cannot resolve the soho.session label: " + err.Error(), Cause: err}}
	}
	out, err := b.run(ctx, call, "ls", "--label", SessionLabel+"="+session)
	if err != nil {
		// A roster query names no target, so even an exit 3 is the backend
		// being unavailable, never a target not found.
		f := failure(err)
		f.Kind = transport.FailureUnavailable
		return transport.Reply[[]transport.Terminal]{Err: f}
	}
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no JSON: " + err.Error(), Cause: err}}
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no list record"}}
	}
	rawList, ok := obj.Get("terminals")
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no terminals list"}}
	}
	list, ok := rawList.([]any)
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-array terminals list"}}
	}
	records := listRecords(out)
	terms := make([]transport.Terminal, 0, len(list))
	for i, item := range list {
		rec, ok := item.(*jsonjs.Object)
		if !ok {
			return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-object terminal"}}
		}
		address, bad := listedAddress(rec)
		if bad != nil {
			return transport.Reply[[]transport.Terminal]{Err: bad}
		}
		parent, parentKnown := listedParent(rec)
		terms = append(terms, transport.Terminal{
			Target:      transport.Target{ID: address},
			Parent:      parent,
			ParentKnown: parentKnown,
			Name:        nameOf(rec),
			PaneID:      address,
			State:       stateOf(rec),
			NativeState: nativeStateOf(rec),
			Sequence:    listTurn(records, i),
		})
	}
	return transport.Reply[[]transport.Terminal]{Value: terms, Valid: true}
}

// listAllLocal lists every live local terminal of the machine for Scope.All:
// one unfiltered `hc ls` (no --label, no --all, one --json) without
// resolving the caller session or calling hc get. A finished (gone) record
// and a machine-prefixed (remote) address are not part of the local
// listing; an unknown state stays listed. A failed launch is unavailable
// and a malformed record refuses the whole list (no partial).
func (b *backend) listAllLocal(ctx context.Context, call transport.Call) transport.Reply[[]transport.Terminal] {
	out, err := b.run(ctx, call, "ls")
	if err != nil {
		// A machine listing names no target, so even an exit 3 is the
		// backend being unavailable, never a target not found.
		f := failure(err)
		f.Kind = transport.FailureUnavailable
		return transport.Reply[[]transport.Terminal]{Err: f}
	}
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no JSON: " + err.Error(), Cause: err}}
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no list record"}}
	}
	rawList, ok := obj.Get("terminals")
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no terminals list"}}
	}
	list, ok := rawList.([]any)
	if !ok {
		return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-array terminals list"}}
	}
	records := listRecords(out)
	terms := make([]transport.Terminal, 0, len(list))
	for i, item := range list {
		rec, ok := item.(*jsonjs.Object)
		if !ok {
			return transport.Reply[[]transport.Terminal]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-object terminal"}}
		}
		address, bad := listedAddress(rec)
		if bad != nil {
			return transport.Reply[[]transport.Terminal]{Err: bad}
		}
		parent, parentKnown := listedParent(rec)
		// A finished record is gone, and a machine-prefixed address is a
		// remote terminal, not part of the local listing.
		if stateOf(rec) == "gone" || strings.Contains(address, "/") {
			continue
		}
		terms = append(terms, transport.Terminal{
			Target:       transport.Target{ID: address},
			Parent:       parent,
			ParentKnown:  parentKnown,
			Name:         nameOf(rec),
			PaneID:       address,
			State:        stateOf(rec),
			NativeState:  nativeStateOf(rec),
			Sequence:     listTurn(records, i),
			Msg:          statusMsgOf(rec),
			Cwd:          cwdOf(rec),
			CurrentCwd:   currentCwdOf(rec),
			WorkspaceID:  sessionOfRecord(rec),
			SessionLabel: sessionLabelOfRecord(rec),
			ProgramHints: programHints(rec),
		})
	}
	return transport.Reply[[]transport.Terminal]{Value: terms, Valid: true}
}

// Get reads one terminal's state. Exit 3 (not found) and a finished terminal
// are the gone state with no error, like the Herdr backend; any other
// failure is unavailable with the cause; a live terminal with no status is
// unknown. The reply's Value also carries the record's source metadata: the
// soho.launch_profile label, the top-level reported flag and the status app,
// and the record's own top-level positive integer pid (NativePID, zero when
// it is absent or not an exact positive integer). None of these fields makes
// a policy decision for the caller.
func (b *backend) Get(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[transport.Terminal] {
	out, err := b.run(ctx, call, "get", addr(target))
	if err != nil {
		if notFound(err) {
			return transport.Reply[transport.Terminal]{Value: transport.Terminal{Target: target, State: "gone"}, Valid: true}
		}
		return transport.Reply[transport.Terminal]{Value: transport.Terminal{Target: target, State: "unavailable"}, Valid: true, Err: failure(err)}
	}
	obj, ok := terminalObject(out)
	if !ok {
		return transport.Reply[transport.Terminal]{Value: transport.Terminal{Target: target, State: "unknown"}, Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc get returned no terminal record"}}
	}
	address := addressOf(obj)
	parent, parentKnown := listedParent(obj)
	return transport.Reply[transport.Terminal]{
		Value: transport.Terminal{
			Target:        transport.Target{ID: address, Machine: target.Machine},
			Name:          nameOf(obj),
			PaneID:        address,
			Parent:        parent,
			ParentKnown:   parentKnown,
			State:         stateOf(obj),
			NativeState:   nativeStateOf(obj),
			NativePID:     nativePIDOf(out),
			NativeArgv:    argvOf(obj),
			Sequence:      turnRaw(json.RawMessage(out)),
			Msg:           statusMsgOf(obj),
			Cwd:           cwdOf(obj),
			CurrentCwd:    currentCwdOf(obj),
			WorkspaceID:   sessionOfRecord(obj),
			ProgramHints:  programHints(obj),
			LaunchProfile: launchProfileOf(obj),
			Reported:      reportedOf(obj),
			ReporterApp:   reporterAppOf(obj),
		},
		Valid: true,
	}
}

// Send pastes the prompt into the terminal and presses Enter: `hc send
// --if <guard> -- <target> <text>` (the -- ends the options, so a text that
// starts with a dash is a value), without --force, which is never passed.
// Queue lifts the guard (a blocked worker still refuses it) and runs with
// no capability probes, exactly today's `hc send -- <target> <text>`. The
// ordinary (non-queue) send selects its --if guard through the client's
// SendIfGuard under one deadline shared by every probe and the send: ready
// only when the local parser and the serving enum prove it, idle only when
// both prove idle, and a refusal is the capability failure with zero input.
// When idle is selected and a fresh get reports done, one unguarded send is
// used: hc has no done guard, and done means the turn ended at the prompt.
// This leaves a window for status changes between get and send; it is never
// retried. Otherwise the send retains its proven guard. The reply's Value is the
// raw SendResult record: its started flag is the immediate arrival proof
// and its turn the turn the send started. A worker that sits on a person's
// prompt is FailureBlocked, a worker whose status mismatches the guard that
// was actually used is FailureBusy, and a finished or removed terminal is
// FailureNotFound; anything else takes the backend's usual mapping.
func (b *backend) Send(ctx context.Context, target transport.Target, send transport.Send, call transport.Call) transport.Reply[string] {
	if send.Queue {
		args := []string{"send", "--", addr(target), send.Text}
		out, err := b.run(ctx, call, args...)
		return b.sendReply(target, out, err, "")
	}
	return b.sendGuarded(ctx, target, send, call)
}

// sendGuarded is the ordinary (non-queue) send with the proven --if guard:
// one deadline (the call's timeout, else the 30s default) clamps every
// probe and the send together, so the probes never extend the call's
// budget or outrun its cancellation; a guard refusal is the capability
// failure with zero input — the send is never issued. If the proven guard is
// idle, one get immediately before the send permits an unguarded send only
// for done, because hc lacks a done guard and the agent is at its prompt.
// The status can change in this window; the send is never retried.
func (b *backend) sendGuarded(ctx context.Context, target transport.Target, send transport.Send, call transport.Call) transport.Reply[string] {
	timeout := hcTimeoutDefault
	if call.Timeout > 0 {
		timeout = call.Timeout
	}
	if ctx == nil {
		ctx = context.Background()
	}
	shared, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	guard, err := b.client.SendIfGuard(shared, machineOf(addr(target)))
	if err != nil {
		return transport.Reply[string]{Err: guardRefusal(addr(target), err)}
	}
	address := addr(target)
	args := []string{"send", "--if", guard, "--", address, send.Text}
	var resolved *jsonjs.Object
	if guard == hc.GuardIdle || guard == hc.GuardReady { // SOH-496: ready resolves its selector too
		if record, getErr := b.client.Run(shared, "get", address); getErr == nil {
			if obj, ok := terminalObject(record); ok && nativeStateOf(obj) != "finished" {
				resolved = obj
				if raw, ok := obj.Get("status"); ok {
					if status, ok := raw.(*jsonjs.Object); ok {
						if state, ok := status.Get("state"); ok && guard == hc.GuardIdle && state == "done" {
							args = []string{"send", "--", address, send.Text}
						}
					}
				}
			}
		}
	}
	out, err := b.client.Run(shared, args...)
	if args[1] == "--if" && startingSendRefusedBeforeWrite(err, address, resolved) {
		err = hcStartingSendRefusal{err}
	}
	return b.sendReply(target, out, err, guard)
}

// machineOf names the machine one effective hc address is on: the segment
// before the first slash of a machine/id address, "" when the address is a
// local terminal id. An embedded machine/id in the target's id is a remote
// address too, never a local one.
func machineOf(address string) string {
	i := strings.Index(address, "/")
	if i <= 0 {
		return ""
	}
	return address[:i]
}

// guardRefusal renders one guard refusal (the probes proved no --if guard)
// as the send that never happened: a probe launch failure keeps the
// backend's usual unavailable mapping, metadata that parsed but proved no
// common guard is a protocol failure — neither is busy or blocked, so no
// consumer settles, downgrades or resends.
func guardRefusal(name string, err error) *transport.Failure {
	kind := transport.FailureProtocol
	var hcErr *hc.Error
	if errors.As(err, &hcErr) || errors.Is(err, hc.ErrNotInstalled) {
		kind = transport.FailureUnavailable
	}
	return &transport.Failure{Kind: kind, Message: "cannot prove the --if guard for worker " + name + ": " + err.Error(), Cause: err}
}

// sendReply maps one hc send launch onto the send reply: exit 9 is the
// blocked worker, exit 10 the status mismatch against the guard that was
// actually used (idle stays "not idle", ready is "not ready"), exit 11 the
// finished or removed terminal; every other failure takes the backend's
// usual mapping. The queue path passes no guard, keeping today's message.
func (b *backend) sendReply(target transport.Target, out string, err error, guard string) transport.Reply[string] {
	if err != nil {
		var hcErr *hc.Error
		if errors.As(err, &hcErr) {
			name := addr(target)
			switch hcErr.Exit {
			case hc.ExitBlocked:
				return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureBlocked, Message: fmt.Sprintf("worker %s is blocked: a person must answer its prompt", name)}}
			case hc.ExitStatusMismatch:
				want := "idle"
				if guard == hc.GuardReady {
					want = "ready"
				}
				failure := &transport.Failure{Kind: transport.FailureBusy, Message: "worker " + name + " is not " + want}
				if guard != "" {
					// Only a guarded send's mismatch proves that hc typed
					// nothing: keep the hc exit as the cause so
					// SendRefusedBeforeWrite can tell it from a Busy that
					// soho builds itself.
					failure.Cause = err
				}
				return transport.Reply[string]{Err: failure}
			case hc.ExitFinished:
				return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureNotFound, Message: hcErr.Error(), Cause: err}}
			}
		}
		return transport.Reply[string]{Err: failure(err)}
	}
	return transport.Reply[string]{Value: out, Valid: true}
}

// hcStartingSendRefusal marks a refusal from the guarded send itself, so the
// same hc error from a capability probe cannot trigger a resend. Its text
// and underlying hc error stay available to existing diagnostics.
type hcStartingSendRefusal struct{ error }

func (r hcStartingSendRefusal) Unwrap() error { return r.error }

// startingSendRefusedBeforeWrite accepts only the complete startup refusal
// for this terminal. Every supplied proof must independently match hc's
// no-write statement, optionally followed by its read-and-retry advice.
func startingSendRefusedBeforeWrite(err error, selector string, resolved *jsonjs.Object) bool {
	var hcErr *hc.Error
	if !errors.As(err, &hcErr) || hcErr.Exit != 5 || hcErr.Kind != "unavailable" {
		return false
	}
	reason, inline, hasInline := strings.Cut(strings.TrimSpace(hcErr.Message), " (")
	subject, ok := strings.CutSuffix(reason, " is still starting: its output has not settled")
	if !ok || !matchesSendSubject(subject, selector, resolved) {
		return false
	}
	if hcErr.Hint != "" && !sendNoWriteProof(hcErr.Hint, selector, resolved) {
		return false
	}
	if !hasInline {
		return hcErr.Hint != ""
	}
	proof, closed := strings.CutSuffix(inline, ")")
	return closed && sendNoWriteProof(proof, selector, resolved)
}

func sendNoWriteProof(proof, selector string, resolved *jsonjs.Object) bool {
	const statement = "nothing was typed"
	if proof == statement {
		return true
	}
	readTarget, ok := strings.CutPrefix(proof, statement+"; check hc read ")
	if !ok {
		return false
	}
	readTarget, ok = strings.CutSuffix(readTarget, ", then retry")
	return ok && matchesSendSubject(readTarget, selector, resolved)
}

// matchesSendSubject accepts the exact send selector or an alias proven by
// the get already done before an idle-guard send. A record must bind that
// selector to its address and name before either can serve as an alias.
func matchesSendSubject(subject, selector string, resolved *jsonjs.Object) bool {
	if subject == "" {
		return false
	}
	if subject == selector {
		return true
	}
	if resolved == nil {
		return false
	}
	address, name := addressOf(resolved), nameOf(resolved)
	if address == "" || !validHcName(name) {
		return false
	}
	name = addr(transport.Target{ID: name, Machine: machineOf(address)})
	return (selector == address && subject == name) || (selector == name && subject == address)
}

// SendRefusedBeforeWrite reports whether a failed Send proves that no byte
// reached the terminal: hc rejected its status guard (exit 10), or hc
// refused the guarded send while starting and explicitly proved no write.
// Capability probe failures, timeouts and synthesized busy results are
// outside this retry contract.
func SendRefusedBeforeWrite(f *transport.Failure) bool {
	if f == nil {
		return false
	}
	if f.Kind == transport.FailureUnavailable {
		var refusal hcStartingSendRefusal
		return errors.As(f.Cause, &refusal)
	}
	var hcErr *hc.Error
	return f.Kind == transport.FailureBusy && errors.As(f.Cause, &hcErr) && hcErr.Exit == hc.ExitStatusMismatch
}

// Keys sends one key on the terminal's channel (hc has one channel; the
// pane flag is not honored). A key soho does not map is
// FailureUnsupported, never a guess at hc's name for it.
func (b *backend) Keys(ctx context.Context, target transport.Target, keys string, pane bool, call transport.Call) transport.Reply[bool] {
	mapped, ok := hcKeyName(keys)
	if !ok {
		return transport.Reply[bool]{Err: &transport.Failure{Kind: transport.FailureUnsupported, Message: fmt.Sprintf("key %q is not supported with transport=hc", keys)}}
	}
	if _, err := b.run(ctx, call, "keys", addr(target), mapped); err != nil {
		return transport.Reply[bool]{Err: failure(err)}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// Read returns the terminal's screen (source "visible", --lines 0) or its
// history above the screen (source "recent-unwrapped", --lines N: the
// request's Lines, or defaultRecentLines when the request names none). The
// raw hc read record (text, complete, how, why) stays on the reply's
// Process for the later slices; a source with no hc equivalent is
// FailureUnsupported.
func (b *backend) Read(ctx context.Context, target transport.Target, read transport.Read, call transport.Call) transport.Reply[string] {
	lines, ok := readLines(read)
	if !ok {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnsupported, Message: fmt.Sprintf("read source %q is not supported with transport=hc", read.Source)}}
	}
	out, err := b.run(ctx, call, "read", addr(target), "--lines", strconv.Itoa(lines))
	if err != nil {
		return transport.Reply[string]{Err: failure(err)}
	}
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc read returned no JSON: " + err.Error(), Cause: err}}
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc read returned no read record"}}
	}
	text := ""
	if v, ok := obj.Get("text"); ok {
		if s, isString := v.(string); isString {
			text = s
		}
	}
	return transport.Reply[string]{Value: text, Valid: true, Process: processRecord(out)}
}

// Close ends the terminal's program and removes its record: `hc kill`
// then `hc rm`. A kill that exits 3, or that reports the program already
// finished, still runs the rm; an rm that exits 3 counts as closed. So a
// Close is safe for a live terminal, an already finished one, and the
// terminal a failed start left behind. Closed means the record is gone:
// a terminal whose record is already removed reports closed.
func (b *backend) Close(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	id := addr(target)
	if _, err := b.run(ctx, call, "kill", id); err != nil {
		// An exit-3 kill found no terminal to end; a kill that reports the
		// program already finished exits 0 with the finished record. Either
		// way the record may still need its rm, so only a kill that failed
		// for another reason stops the close.
		if !notFound(err) {
			return transport.Reply[bool]{Err: failure(err)}
		}
	}
	if _, err := b.run(ctx, call, "rm", id); err != nil {
		// An rm that exits 3 found no record to remove: the terminal is
		// closed.
		if notFound(err) {
			return transport.Reply[bool]{Value: true, Valid: true}
		}
		return transport.Reply[bool]{Err: failure(err)}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// rawStringField reads one top-level string of a terminal record without
// folding it into Get's state word.
func rawStringField(obj *jsonjs.Object, key string) string {
	if v, ok := obj.Get(key); ok {
		if s, isString := v.(string); isString {
			return s
		}
	}
	return ""
}

// argvOf reads the record's argument vector. A malformed vector is nil, so
// it can never carry a managed marker.
func argvOf(obj *jsonjs.Object) []string {
	v, ok := obj.Get("argv")
	if !ok {
		return nil
	}
	values, ok := v.([]any)
	if !ok {
		return nil
	}
	argv := make([]string, 0, len(values))
	for _, value := range values {
		s, ok := value.(string)
		if !ok {
			return nil
		}
		argv = append(argv, s)
	}
	return argv
}

// signalField classifies the record's signal by JSON type. Only an explicit
// null is a normal departure; a missing key, a string, a number or any other
// value is kept distinct for diagnostics and never satisfies NormalExit.
func signalField(obj *jsonjs.Object) (kind, value string) {
	v, ok := obj.Get("signal")
	if !ok {
		return "missing", ""
	}
	switch typed := v.(type) {
	case nil:
		return "null", ""
	case string:
		return "string", typed
	case float64:
		return "number", fmt.Sprint(typed)
	default:
		return "other", fmt.Sprint(typed)
	}
}

// Departure reads the raw record of the exact target address for the managed
// Pi close. A missing record is Present false with no error; a record whose
// address is not the requested one is a protocol failure, never a match.
func (b *backend) Departure(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[transport.CoreDeparture] {
	id := addr(target)
	out, err := b.run(ctx, call, "get", id)
	// A call that outlived its context can come back with an empty stdout and
	// an exit-zero-looking result. Report the expired context, not a bogus
	// empty Core record: a deadline is a bounded refusal, never a departure.
	if cerr := ctx.Err(); cerr != nil {
		return transport.Reply[transport.CoreDeparture]{Err: &transport.Failure{
			Kind:    transport.FailureCancelled,
			Message: cerr.Error(),
			Cause:   cerr,
		}}
	}
	if err != nil {
		if notFound(err) {
			return transport.Reply[transport.CoreDeparture]{Value: transport.CoreDeparture{Present: false}, Valid: true}
		}
		return transport.Reply[transport.CoreDeparture]{Err: failure(err)}
	}
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) != id {
		return transport.Reply[transport.CoreDeparture]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc get returned no record for the exact terminal address"}}
	}
	departure := transport.CoreDeparture{
		Present:     true,
		Address:     addressOf(obj),
		State:       nativeStateOf(obj),
		Reason:      rawStringField(obj, "reason"),
		Name:        nameOf(obj),
		Parent:      parentOf(obj),
		Cwd:         cwdOf(obj),
		WorkspaceID: sessionOfRecord(obj),
		PID:         nativePIDOf(out),
		CreatedMS:   createdMSOf(out),
	}
	departure.SignalKind, departure.SignalValue = signalField(obj)
	departure.Argv = argvOf(obj)
	sum := sha256.Sum256([]byte(strings.Join(departure.Argv, "\x00")))
	departure.ArgvDigest = hex.EncodeToString(sum[:])
	if code, ok := exitCodeOf(obj); ok {
		departure.ExitCode = &code
	}
	return transport.Reply[transport.CoreDeparture]{Value: departure, Valid: true}
}

// RemoveOnly removes the record of an already finished terminal at the exact
// address without killing it. It is the narrow capability the managed Pi
// close uses after it has proved a normal departure. A missing exact record
// reports false (already gone); a live record is a conflict and is left
// untouched.
func (b *backend) RemoveOnly(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	departure := b.Departure(ctx, target, call)
	if departure.Err != nil {
		return transport.Reply[bool]{Err: departure.Err}
	}
	if !departure.Value.Present {
		return transport.Reply[bool]{Value: false, Valid: true}
	}
	if !departure.Value.NormalExit() {
		exit := "missing"
		if departure.Value.ExitCode != nil {
			exit = strconv.Itoa(*departure.Value.ExitCode)
		}
		return transport.Reply[bool]{Err: &transport.Failure{Kind: transport.FailureConflict, Message: fmt.Sprintf("terminal record %s is not a typed normal exit (state %q, reason %q, exit %s, signal %s); it was not removed", departure.Value.Address, departure.Value.State, departure.Value.Reason, exit, departure.Value.SignalDisplay())}}
	}
	if _, err := b.run(ctx, call, "rm", addr(target)); err != nil {
		if notFound(err) {
			return transport.Reply[bool]{Value: false, Valid: true}
		}
		// The scoped removal was attempted but its acknowledgement is
		// uncertain. One short, separately bounded observation of the exact
		// address can establish an authoritative gone. Anything else keeps
		// the state: no second rm and no kill.
		observeCtx, cancel := context.WithTimeout(context.Background(), removeObserveTimeout)
		defer cancel()
		observeCall := call
		observeCall.Timeout = removeObserveTimeout
		observed := b.Departure(observeCtx, target, observeCall)
		if observed.Err == nil && !observed.Value.Present {
			return transport.Reply[bool]{Value: true, Valid: true}
		}
		return transport.Reply[bool]{Err: &transport.Failure{
			Kind:    transport.FailureUnavailable,
			Message: "removal outcome was not proven by an exact gone observation; the terminal and its state were kept",
			Cause:   err,
		}}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// removeObserveTimeout bounds the separate observation after an attempted
// removal whose acknowledgement was lost or cancelled. It is deliberately
// short and independent of the close deadline: it can only confirm an
// authoritative gone, never extend hook or departure policy.
const removeObserveTimeout = 1500 * time.Millisecond

// RemoveCooperative is the scoped removal for a managed cooperative close
// with a typed non-zero exit code. It re-reads the exact record, requires a
// normal zero exit or the expected code with reason exited and an explicit
// null signal, and only then issues the single remove call.
func (b *backend) RemoveCooperative(ctx context.Context, target transport.Target, call transport.Call, code int, id transport.CoreRecordID) transport.Reply[bool] {
	departure := b.Departure(ctx, target, call)
	if departure.Err != nil {
		return transport.Reply[bool]{Err: departure.Err}
	}
	if !departure.Value.Present || departure.Value.Address != addr(target) {
		return transport.Reply[bool]{Value: false, Valid: true}
	}
	// The last read before rm must name the exact same immutable launch, not
	// merely the same address and exit state. Core's rm has no identity
	// parameter, so this checked read is the entire atomic scope we can offer.
	if !id.Qualified() || !departure.Value.ImmutableID().Matches(id) {
		return transport.Reply[bool]{Err: &transport.Failure{
			Kind:    transport.FailureConflict,
			Message: "terminal record identity changed before removal; it was not removed",
		}}
	}
	if !departure.Value.NormalExit() && !departure.Value.CooperativeExit(code) {
		return transport.Reply[bool]{Err: &transport.Failure{
			Kind:    transport.FailureConflict,
			Message: "terminal record is not a typed managed departure; it was not removed",
		}}
	}
	if _, err := b.run(ctx, call, "rm", addr(target)); err != nil {
		if notFound(err) {
			return transport.Reply[bool]{Value: false, Valid: true}
		}
		// The scoped removal was attempted, but the acknowledgement is
		// ambiguous (a timed/cancelled call can return an empty stdout).
		// One short, separately bounded observation of the exact address is
		// the only way to establish that Core already completed the remove.
		// A still-present, replaced or unreadable record keeps everything:
		// there is no second rm, no close/kill and no inferred success.
		observeCtx, cancel := context.WithTimeout(context.Background(), removeObserveTimeout)
		defer cancel()
		observeCall := call
		observeCall.Timeout = removeObserveTimeout
		observed := b.Departure(observeCtx, target, observeCall)
		if observed.Err == nil && !observed.Value.Present {
			return transport.Reply[bool]{Value: true, Valid: true}
		}
		return transport.Reply[bool]{Err: &transport.Failure{
			Kind:    transport.FailureUnavailable,
			Message: "removal outcome was not proven by an exact gone observation; the terminal and its state were kept",
			Cause:   err,
		}}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// Window.

// Layout is a no-op: hc has no panes or layout, and herdr-app owns them.
func (b *backend) Layout(ctx context.Context, pane string, call transport.Call) transport.Reply[json.RawMessage] {
	return transport.Reply[json.RawMessage]{Valid: true}
}

// ListPanes lists the session's terminals as the pane views the core
// helpers read: one view per terminal, its Raw the herdr-shaped pane
// object (its pane_id the terminal address) the way Orphans rebuilds the
// live list from the transport terminals with the field names that
// OrphansOf reads. The soho session is the workspace under transport=hc,
// and the orphan classification is the only consumer that reaches this
// under hc (the layout paths that also read the pane list never run under
// hc). Scope.All lists every live local terminal of the machine instead
// (listAllLocal). A roster query names no target, so a failure is the
// backend being unavailable, never a target not found.
func (b *backend) ListPanes(ctx context.Context, scope transport.Scope, call transport.Call) transport.Reply[[]transport.View] {
	if scope.All {
		// Every live local terminal of the machine, as the contract's
		// Scope.All says, never only the caller's session: a caller terminal
		// that carries no soho.session label is outside its own session
		// listing, and a machine-wide existence check must still see it.
		// Each view's Raw also names the terminal's session as its
		// workspace_id.
		listed := b.listAllLocal(ctx, call)
		if listed.Err != nil {
			return transport.Reply[[]transport.View]{Err: listed.Err}
		}
		views := make([]transport.View, 0, len(listed.Value))
		for _, terminal := range listed.Value {
			raw, _ := json.Marshal(struct {
				PaneID      string `json:"pane_id"`
				WorkspaceID string `json:"workspace_id"`
			}{terminal.PaneID, terminal.WorkspaceID})
			views = append(views, transport.View{ID: terminal.PaneID, PaneID: terminal.PaneID, WorkspaceID: terminal.WorkspaceID, Raw: json.RawMessage(raw)})
		}
		return transport.Reply[[]transport.View]{Value: views, Valid: true}
	}
	session, err := b.session(ctx, call)
	if err != nil {
		return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "cannot resolve the soho.session label: " + err.Error(), Cause: err}}
	}
	out, err := b.run(ctx, call, "ls", "--label", SessionLabel+"="+session)
	if err != nil {
		f := failure(err)
		f.Kind = transport.FailureUnavailable
		return transport.Reply[[]transport.View]{Err: f}
	}
	v, err := jsonjs.Parse([]byte(out))
	if err != nil {
		return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no JSON: " + err.Error(), Cause: err}}
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no list record"}}
	}
	rawList, ok := obj.Get("terminals")
	if !ok {
		return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no terminals list"}}
	}
	list, ok := rawList.([]any)
	if !ok {
		return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-array terminals list"}}
	}
	views := make([]transport.View, 0, len(list))
	for _, item := range list {
		rec, ok := item.(*jsonjs.Object)
		if !ok {
			return transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned a non-object terminal"}}
		}
		address, bad := listedAddress(rec)
		if bad != nil {
			return transport.Reply[[]transport.View]{Err: bad}
		}
		raw, _ := json.Marshal(struct {
			PaneID string `json:"pane_id"`
		}{address})
		views = append(views, transport.View{ID: address, PaneID: address, Raw: json.RawMessage(raw)})
	}
	return transport.Reply[[]transport.View]{Value: views, Valid: true}
}

// ListTabs is a no-op: hc has no tabs, and herdr-app owns them.
func (b *backend) ListTabs(ctx context.Context, workspace string, call transport.Call) transport.Reply[[]transport.View] {
	return transport.Reply[[]transport.View]{Valid: true}
}

// Tab is a no-op: hc has no tabs, and herdr-app owns them.
func (b *backend) Tab(ctx context.Context, tab string, call transport.Call) transport.Reply[transport.View] {
	return transport.Reply[transport.View]{Valid: true}
}

// CreateTab is unsupported: creating a tab must produce a pane, and hc has
// no panes.
func (b *backend) CreateTab(ctx context.Context, open transport.Open, call transport.Call) transport.Reply[transport.View] {
	return transport.Reply[transport.View]{Err: unsupported("CreateTab")}
}

// RenameTab is a no-op: hc has no tabs, and herdr-app owns them.
func (b *backend) RenameTab(ctx context.Context, tab, label string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Valid: true}
}

// Split is unsupported: splitting a pane must produce a pane, and hc has no
// panes.
func (b *backend) Split(ctx context.Context, open transport.Open, call transport.Call) transport.Reply[transport.View] {
	return transport.Reply[transport.View]{Err: unsupported("Split")}
}

// Move is a no-op: hc has no panes, and herdr-app owns them.
func (b *backend) Move(ctx context.Context, move transport.Move, call transport.Call) transport.Reply[transport.View] {
	return transport.Reply[transport.View]{Valid: true}
}

// Focus is a no-op: hc has no focus to move, and herdr-app owns it.
func (b *backend) Focus(ctx context.Context, focus transport.Focus, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Valid: true}
}

// Title is a no-op: hc has no pane titles to set, and herdr-app owns them.
func (b *backend) Title(ctx context.Context, pane string, title *string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Valid: true}
}

// Notify is a no-op: hc offers no notification soho can trigger.
func (b *backend) Notify(ctx context.Context, title, body string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Valid: true}
}

// LegacyTransport.

// AgentGetOK is the raw one-attempt existence check: one hc get on the
// target's id, Value true only when the call is not a lookup failure and
// exits 0. It never retries and does not parse the body.
func (b *backend) AgentGetOK(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	if _, err := b.run(ctx, call, "get", addr(target)); err != nil {
		return transport.Reply[bool]{Err: failure(err)}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// ProcessInfo is not supported with transport=hc.
func (b *backend) ProcessInfo(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[json.RawMessage] {
	return transport.Reply[json.RawMessage]{Err: unsupported("ProcessInfo")}
}

// Rename is not supported with transport=hc: a terminal's name is fixed at
// `hc run --name`, and no rename verb exists.
func (b *backend) Rename(ctx context.Context, target transport.Target, name string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Err: unsupported("Rename")}
}

// AgentGetKnown is not supported with transport=hc.
func (b *backend) AgentGetKnown(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Err: unsupported("AgentGetKnown")}
}

// AgentReadRaw is not supported with transport=hc.
func (b *backend) AgentReadRaw(ctx context.Context, target transport.Target, source, lines string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentReadRaw")}
}

// AgentListRaw lists the session's raw terminal records: the terminals
// array of `hc ls --label soho.session=<s> --json`, one JSON value each, so
// callers that read fields beyond the terminal projection keep them. A
// roster query names no target, so a failure is the backend being
// unavailable, never a target not found.
func (b *backend) AgentListRaw(ctx context.Context, call transport.Call) transport.Reply[[]json.RawMessage] {
	session, err := b.session(ctx, call)
	if err != nil {
		return transport.Reply[[]json.RawMessage]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "cannot resolve the soho.session label: " + err.Error(), Cause: err}}
	}
	out, err := b.run(ctx, call, "ls", "--label", SessionLabel+"="+session)
	if err != nil {
		f := failure(err)
		f.Kind = transport.FailureUnavailable
		return transport.Reply[[]json.RawMessage]{Err: f}
	}
	if !json.Valid([]byte(out)) {
		return transport.Reply[[]json.RawMessage]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no JSON"}}
	}
	records := listRecords(out)
	if records == nil {
		return transport.Reply[[]json.RawMessage]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc ls returned no terminals list"}}
	}
	return transport.Reply[[]json.RawMessage]{Value: records, Valid: true}
}

// AgentGetRaw is not supported with transport=hc.
func (b *backend) AgentGetRaw(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentGetRaw")}
}

// TabGetRaw is not supported with transport=hc.
func (b *backend) TabGetRaw(ctx context.Context, tab string, call transport.Call) transport.Reply[transport.TabFields] {
	return transport.Reply[transport.TabFields]{Err: unsupported("TabGetRaw")}
}

// PaneCurrentRaw is not supported with transport=hc.
func (b *backend) PaneCurrentRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PaneCurrentRaw")}
}

// PaneGetRaw is not supported with transport=hc.
func (b *backend) PaneGetRaw(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PaneGetRaw")}
}

// ClaudeTranscriptPath is not supported with transport=hc: the hc terminal
// record carries no session id to derive the transcript path from.
func (b *backend) ClaudeTranscriptPath(ctx context.Context, target transport.Target) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("ClaudeTranscriptPath")}
}

// PiSessionPath is not supported with transport=hc: the hc terminal record
// carries no session id to derive the session path from.
func (b *backend) PiSessionPath(ctx context.Context, target transport.Target) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PiSessionPath")}
}

// CopilotSessionPath is not supported with transport=hc: the hc terminal
// record carries no session id to derive the session events path from, and
// Core admits no copilot worker.
func (b *backend) CopilotSessionPath(ctx context.Context, target transport.Target) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("CopilotSessionPath")}
}

// CopilotReceiptProbe is not supported with transport=hc: the hc terminal
// record carries no session id to probe, and Core admits no copilot worker.
func (b *backend) CopilotReceiptProbe(ctx context.Context, target transport.Target, marker, secondMarker, token string) transport.Reply[int] {
	return transport.Reply[int]{Err: unsupported("CopilotReceiptProbe")}
}

// WorkspaceCreateRaw is not supported with transport=hc: hc has no
// workspaces.
func (b *backend) WorkspaceCreateRaw(ctx context.Context, cwd, label string, env map[string]string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("WorkspaceCreateRaw")}
}

// WorkspaceCloseRaw is not supported with transport=hc: hc has no
// workspaces.
func (b *backend) WorkspaceCloseRaw(ctx context.Context, id string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("WorkspaceCloseRaw")}
}

// WorkspaceListRaw is not supported with transport=hc: hc has no
// workspaces.
func (b *backend) WorkspaceListRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("WorkspaceListRaw")}
}

// PaneListRaw is not supported with transport=hc: hc has no panes.
func (b *backend) PaneListRaw(ctx context.Context, workspaceID string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PaneListRaw")}
}

// PaneRunRaw is not supported with transport=hc: hc has no panes.
func (b *backend) PaneRunRaw(ctx context.Context, paneID string, argv []string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PaneRunRaw")}
}

// hcExecTimeoutMax is the largest --timeout hc exec accepts (its own default
// is 60 and its ceiling 600), so the backend clamps instead of being refused.
const hcExecTimeoutMax = 600

// ExecWorker runs one program with `hc exec --cwd <cwd> --timeout <s> --
// <argv...>`: the core runs it in the environment a worker of this session
// gets, so a program that reads its profile answers for the worker rather than
// for the caller. This transport reports the outcome itself: hc exec prints one
// record with the program's exit code and its base64 output, so the request's
// Receipt is not used. hc exits with the program's own code, which is why the
// record is read from the raw launch rather than through the client's Run: a
// program that exits non-zero still answers the question. A missing core, a
// timeout or a refusal to run is a failure the caller keeps as "this context
// cannot be confirmed".
func (b *backend) ExecWorker(ctx context.Context, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
	unavailable := func(err error) transport.Reply[transport.WorkerExecResult] {
		return transport.Reply[transport.WorkerExecResult]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "hc exec could not run the worker-context program: " + err.Error(), Cause: err}}
	}
	if len(req.Argv) == 0 {
		return transport.Reply[transport.WorkerExecResult]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "worker exec names no program"}}
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = call.Timeout
	}
	args := []string{"exec", "--json", "--cwd", req.Cwd}
	if timeout > 0 {
		seconds := int64(timeout / time.Second)
		if timeout%time.Second != 0 {
			seconds++
		}
		if seconds > hcExecTimeoutMax {
			seconds = hcExecTimeoutMax
		}
		args = append(args, "--timeout", strconv.FormatInt(seconds, 10))
	}
	args = append(args, "--")
	args = append(args, req.Argv...)
	// SOH-860 (F5): the request's environment entries (the resolved
	// worker.env family a pre-spawn reader carries) merge over the core
	// environment the program runs in — the base layer the final start
	// gives the family. Empty adds nothing and the launch env is used
	// byte for byte; the copy never mutates the client's environment.
	runEnv := b.client.Env
	if len(req.Env) > 0 {
		runEnv = b.client.Env.Clone()
		for name, value := range req.Env {
			runEnv[name] = value
		}
	}
	runCtx := ctx
	if timeout+hcExecCallMargin > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, timeout+hcExecCallMargin)
		defer cancel()
	}
	res := b.client.Launch(runCtx, runEnv, args...)
	if res.NotFound {
		return unavailable(hc.ErrNotInstalled)
	}
	out := transport.WorkerExecResult{TimedOut: res.TimedOut}
	if res.TimedOut {
		return transport.Reply[transport.WorkerExecResult]{
			Value:   out,
			Process: rawProcessResult(res),
			Err:     &transport.Failure{Kind: transport.FailureCommand, Message: "hc exec ended the worker-context program at its timeout"},
		}
	}
	rec, stdout, err := parseHcExecRecord(res.Stdout)
	if err != nil {
		return transport.Reply[transport.WorkerExecResult]{
			Value:   out,
			Process: rawProcessResult(res),
			Err:     &transport.Failure{Kind: transport.FailureProtocol, Message: "hc exec returned no usable exec record: " + err.Error(), Cause: err},
		}
	}
	if rec.TimedOut {
		// The core ended the program at the timeout it was given: the record's
		// output is whatever came out before that, not a completed query.
		out.TimedOut = true
		return transport.Reply[transport.WorkerExecResult]{
			Value:   out,
			Process: rawProcessResult(res),
			Err:     &transport.Failure{Kind: transport.FailureCommand, Message: "hc exec ended the worker-context program at its timeout"},
		}
	}
	if rec.Code == nil {
		return transport.Reply[transport.WorkerExecResult]{
			Value:   out,
			Process: rawProcessResult(res),
			Err:     &transport.Failure{Kind: transport.FailureProtocol, Message: "hc exec returned an exec record with no exit code"},
		}
	}
	out.Status = rec.Code
	out.Stdout = stdout
	out.Truncated = rec.Truncated
	return transport.Reply[transport.WorkerExecResult]{Value: out, Valid: true, Process: rawProcessResult(res)}
}

// rawProcessResult mirrors one raw hc launch onto the reply's process record.
func rawProcessResult(r platform.RunResult) transport.ProcessResult {
	return transport.ProcessResult{NotFound: r.NotFound, Resolved: r.Resolved, Status: r.Status, Signal: r.Signal, Stdout: r.Stdout, Stderr: r.Stderr, TimedOut: r.TimedOut, Error: r.Error}
}

// hcExecCallMargin is the slack this backend gives the exec call over the
// timeout it passes to hc exec, so the core ends the program and reports its
// record before the launch itself is cut off.
const hcExecCallMargin = 5 * time.Second

// hcExecRecord is the one record hc exec --json prints for a run. stdout and
// stderr are base64; code is the program's exit code.
type hcExecRecord struct {
	Code      *int   `json:"code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	TimedOut  bool   `json:"timed_out"`
	Truncated bool   `json:"truncated"`
}

// parseHcExecRecord reads one exec record and decodes its base64 streams. A
// record whose streams are not base64 is refused: the backend reports an
// inconclusive result rather than half an answer.
func parseHcExecRecord(body string) (hcExecRecord, string, error) {
	var rec hcExecRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &rec); err != nil {
		return hcExecRecord{}, "", err
	}
	out, err := base64.StdEncoding.DecodeString(rec.Stdout)
	if err != nil {
		return hcExecRecord{}, "", fmt.Errorf("stdout is not base64: %w", err)
	}
	if _, err := base64.StdEncoding.DecodeString(rec.Stderr); err != nil {
		return hcExecRecord{}, "", fmt.Errorf("stderr is not base64: %w", err)
	}
	return rec, string(out), nil
}

// AgentGetMachineRaw is not supported with transport=hc.
func (b *backend) AgentGetMachineRaw(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentGetMachineRaw")}
}

// AgentWaitRaw is not supported with transport=hc.
func (b *backend) AgentWaitRaw(ctx context.Context, target transport.Target, timeoutMS int, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentWaitRaw")}
}

// AgentPromptWaitRaw is not supported with transport=hc.
func (b *backend) AgentPromptWaitRaw(ctx context.Context, target transport.Target, body string, timeoutMS int, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentPromptWaitRaw")}
}

// AgentPromptRaw is not supported with transport=hc.
func (b *backend) AgentPromptRaw(ctx context.Context, target transport.Target, body string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentPromptRaw")}
}

// AgentReadSourceRaw is not supported with transport=hc.
func (b *backend) AgentReadSourceRaw(ctx context.Context, target transport.Target, source string, lines *int, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("AgentReadSourceRaw")}
}

// AgentSendKeysRaw is not supported with transport=hc.
func (b *backend) AgentSendKeysRaw(ctx context.Context, target transport.Target, key string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Err: unsupported("AgentSendKeysRaw")}
}

// SnapshotRaw is not supported with transport=hc.
func (b *backend) SnapshotRaw(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("SnapshotRaw")}
}

// MachineListRaw is not supported with transport=hc.
func (b *backend) MachineListRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("MachineListRaw")}
}

// VersionRaw is not supported with transport=hc.
func (b *backend) VersionRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("VersionRaw")}
}

// StatusServerRaw is not supported with transport=hc.
func (b *backend) StatusServerRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("StatusServerRaw")}
}

// SkillRaw is not supported with transport=hc.
func (b *backend) SkillRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("SkillRaw")}
}

// PluginListRaw is not supported with transport=hc.
func (b *backend) PluginListRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PluginListRaw")}
}

// PluginInstallRefRaw is not supported with transport=hc.
func (b *backend) PluginInstallRefRaw(ctx context.Context, ref string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PluginInstallRefRaw")}
}

// PluginConfigDirRaw is not supported with transport=hc.
func (b *backend) PluginConfigDirRaw(ctx context.Context, pluginID string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PluginConfigDirRaw")}
}

// PluginRemoveRaw is not supported with transport=hc.
func (b *backend) PluginRemoveRaw(ctx context.Context, verb, pluginID string, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("PluginRemoveRaw")}
}

// ServerReloadConfigRaw is not supported with transport=hc.
func (b *backend) ServerReloadConfigRaw(ctx context.Context, call transport.Call) transport.Reply[string] {
	return transport.Reply[string]{Err: unsupported("ServerReloadConfigRaw")}
}

// Runtime.

// startPollInterval is the readiness poll period after a successful hc run:
// one hc get per interval until the worker reports (DJA-604 slice 2b-2a).
const startPollInterval = 200 * time.Millisecond

// startTimeoutDefaultMs is the readiness deadline when Start.Timeout is
// empty, zero or invalid: the herdr default the spawn side passes.
const startTimeoutDefaultMs = 60000

// validHcName reports whether name is a valid hc terminal name: 1-32
// characters of a-z 0-9 - _.
func validHcName(name string) bool {
	return transport.ValidTerminalName(name)
}

// startTimeout parses the readiness deadline: milliseconds as a decimal
// string, as herdr takes it; empty, zero or invalid mean the default.
func startTimeout(timeout string) time.Duration {
	ms, err := strconv.Atoi(timeout)
	if err != nil || ms <= 0 {
		return time.Duration(startTimeoutDefaultMs) * time.Millisecond
	}
	return time.Duration(ms) * time.Millisecond
}

// startDeadlineSeconds renders the readiness deadline in seconds for the
// timeout message (60000 ms is "60", 250 is "0.25").
func startDeadlineSeconds(deadline time.Duration) string {
	return strconv.FormatFloat(float64(deadline.Milliseconds())/1000, 'g', -1, 64)
}

// Start starts the worker in a new hc terminal of this session and waits
// for its first reported status. The run is dispatched through the native
// terminal.run JSON-RPC client on the per-instance hc client.
// Value carries the new terminal's address on success. Admission is the
// shared launchprofile native status policy: the five kinds carry the empty
// profile and opencode carries exactly its primary profile; an
// unadmitted combination and an invalid name refuse before any launch.
// The five kinds keep the request's own argv and environment aliases,
// with no snapshot and no native validation; the admitted opencode plan
// is cloned and validated before the session read, and a plan the shared
// native validator refuses is a command failure before it. An admitted
// opencode never launches a bare executable name: a missing lookup or a
// failed or non-absolute normalization is the fixed value-free
// unavailable refusal before the terminal exists. After the ordinary
// readiness success, the admitted primary profile is qualified on the same
// get record against the shared ready policy (no second observation). A
// run that fails with hc's name_taken error is a FailureConflict (spawn
// picks the next suffix; this slice does not retry); readiness is one hc
// get per startPollInterval until the deadline.
func (b *backend) Start(ctx context.Context, start transport.Start, call transport.Call) transport.Reply[string] {
	if ctx == nil {
		ctx = context.Background()
	}
	if !launchprofile.NativeStatusSupported(start.Kind, start.LaunchProfile) {
		message := fmt.Sprintf("kind %s does not report status under transport=hc; use transport=herdr", start.Kind)
		switch {
		case start.Kind == "opencode":
			message = "opencode requires launch profile " + launchprofile.OpenCodePrimaryProfile + " under transport=hc"
		case start.Kind == "crush":
			message = "crush requires launch profile " + launchprofile.CrushNativeProfile + " under transport=hc"
		case start.LaunchProfile != "":
			message = "native launch profile is unsupported under transport=hc"
		case start.Kind == "omp":
			message = "managed OMP workers require the legacy Herdr transport. Use transport=herdr"
		case start.Kind == "fx":
			message = "fx requires launch profile " + launchprofile.FxNativeProfile + " under transport=hc"
		}
		return transport.Reply[string]{Err: &transport.Failure{
			Kind:    transport.FailureUnsupported,
			Message: message,
		}}
	}
	if !validHcName(start.Name) {
		return transport.Reply[string]{Err: &transport.Failure{
			Kind:    transport.FailureCommand,
			Message: fmt.Sprintf("worker name '%s' is not a valid hc terminal name (1-32 of a-z 0-9 - _)", start.Name),
		}}
	}
	// Keep the empty-profile pass-through aliases unless an explicit
	// removal needs a per-call snapshot for validation and launch.
	args := start.Args
	envOverrides := start.EnvOverrides
	if len(start.EnvDrop) > maxEnvDropNames {
		return transport.Reply[string]{Err: invalidEnvDrop("environment removal accepts at most 16 names")}
	}
	envDrop := append([]string(nil), start.EnvDrop...)
	if start.Kind == "opencode" || len(envDrop) > 0 || start.WorkerJail != nil {
		args = append([]string(nil), start.Args...)
		envOverrides = make(map[string]string, len(start.EnvOverrides))
		for name, value := range start.EnvOverrides {
			envOverrides[name] = value
		}
	}
	if len(envDrop) > 0 {
		if failure := b.preflightEnvDrop(envDrop, envOverrides); failure != nil {
			return transport.Reply[string]{Err: failure}
		}
	}
	if start.Kind == "omp" {
		if err := validateManagedOMPStartArgs(start.LaunchProfile, args, envOverrides); err != nil {
			// The shared validator's one fixed value-free error: no
			// supplied argument, configuration or environment text
			// reaches the caller.
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureCommand,
				Message: "native launch profile is invalid",
			}}
		}
	} else if start.Kind == "opencode" || start.Kind == "fx" || start.Kind == "crush" {
		if err := launchprofile.ValidateNativeLaunchProfile(start.Kind, start.LaunchProfile, args, envOverrides); err != nil {
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureCommand,
				Message: "native launch profile is invalid",
			}}
		}
	}
	if len(start.WorkerEnv) > 0 || start.EnvFrom != nil {
		// SOH-785 (F1) + SOH-860: the --env-from snapshot and the
		// worker.env.<NAME> family ride their own Start fields. The profile
		// validation above saw EnvOverrides alone, so the profile channel's
		// proof stays intact; the merge now carries the family as the base
		// layer, the snapshot above it and the launch profile's overrides
		// above both, so an explicit --env-from name wins over worker.env
		// and the profile wins over both. The copy never mutates any input
		// map.
		merged := make(map[string]string, len(start.WorkerEnv)+len(start.EnvFrom)+len(envOverrides))
		for name, value := range start.WorkerEnv {
			merged[name] = value
		}
		for name, value := range start.EnvFrom {
			merged[name] = value
		}
		for name, value := range envOverrides {
			merged[name] = value
		}
		envOverrides = merged
	}
	if start.Kind == "opencode" {
		// The managed worker launch turns the TUI session tabs off: opencode
		// 2.x deep-merges OPENCODE_CLI_CONFIG_CONTENT over the user's cli.json,
		// so the worker never creates tabs for the TUI to reopen and nothing is
		// written to the user's configuration. The shared validator above
		// refuses the key in the caller's request, so the value reaching
		// terminal.run is always this canonical rendering; a role's environment
		// removal of the key still wins at the final exec filter below.
		envOverrides[launchprofile.OpenCodeCLIConfigEnv] = launchprofile.OpenCodeTabsOffCLIConfig
	}
	if start.LoginShell != "" && !filepath.IsAbs(start.LoginShell) {
		return loginShellNotAbsolute()
	}
	if start.ResolvedExecutable != "" && !filepath.IsAbs(start.ResolvedExecutable) {
		return resolvedExecutableNotAbsolute()
	}
	session, err := b.session(ctx, call)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: err.Error(), Cause: err}}
	}

	cwd := start.Cwd
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureUnavailable,
				Message: "getwd: " + err.Error(),
				Cause:   err,
			}}
		}
		cwd = wd
	}

	exe := agentexec.Executable(start.Kind)
	program := exe
	if start.ResolvedExecutable != "" {
		// The caller resolved and probed this exact assistant after its own
		// lookup, so a second PATH lookup here could open another assistant.
		// The supplied path is used verbatim; when it no longer names a
		// usable executable the start is refused before any terminal exists,
		// with no fallback to a PATH match.
		if !resolvedExecutableUsable(start.ResolvedExecutable) {
			if cerr := ctx.Err(); cerr != nil {
				return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
			}
			return resolvedExecutableUnavailable()
		}
		program = start.ResolvedExecutable
	}
	if start.ResolvedExecutable == "" {
		resolved, found := platform.FindExecutable(exe, b.env, platform.Current())
		switch {
		case start.Kind == "opencode" && !found:
			// The primary profile never launches a bare executable name: a
			// missing lookup is the fixed value-free refusal before any
			// terminal exists.
			if cerr := ctx.Err(); cerr != nil {
				return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
			}
			return opencodeExecutableUnavailable()
		case found:
			abs, err := b.absPath(resolved)
			if err != nil {
				if cerr := ctx.Err(); cerr != nil {
					return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
				}
				if start.Kind == "opencode" {
					return opencodeExecutableUnavailable()
				}
				return transport.Reply[string]{Err: &transport.Failure{
					Kind:    transport.FailureUnavailable,
					Message: "abs: " + err.Error(),
					Cause:   err,
				}}
			}
			if start.Kind == "opencode" && !filepath.IsAbs(abs) {
				return opencodeExecutableUnavailable()
			}
			program = abs
		}
	}

	if start.WorkerJail != nil {
		// The opt-in write boundary: the verified ai-jail PTY proxy becomes
		// the supervised child right here, before the supervisor wrap below
		// and before the env filter and login shell, so the final exec order
		// is shell -> filter -> supervisor -> jail -> assistant. A nil spec
		// never reaches this branch: no jail lookup, no capabilities probe,
		// the old launch exactly. Every refusal is fixed and value-free and
		// happens before any terminal exists.
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		var failure *transport.Failure
		program, args, cwd, envOverrides, failure = b.wrapWorkerJail(ctx, start, program, args, cwd, envOverrides)
		if failure != nil {
			return transport.Reply[string]{Err: failure}
		}
	}

	if start.WorkerExit != nil {
		// The caller prepared a short owned root before terminal.run. Wrap the
		// already resolved assistant under this executable's private
		// supervisor, before the env filter and the login shell, so the final
		// exec order is shell -> filter -> supervisor -> assistant. A failure
		// here happens before any terminal exists.
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		if !workerexit.ValidRoot(start.WorkerExit.Root) || !filepath.IsAbs(program) {
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureCommand,
				Message: "worker exit launch is invalid",
			}}
		}
		helper, failure := platform.WorkerExecutable()
		if failure != nil {
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureUnavailable,
				Message: "worker exit executable is unavailable",
				Cause:   failure,
			}}
		}
		wrapped := []string{workerexit.Mode, "--root", start.WorkerExit.Root}
		if start.WorkerExit.Adapter != "" {
			// For Codex this refuses an already-remote or foreign-subcommand
			// launch here, before any terminal or child exists. The assistant
			// argv is otherwise passed verbatim: the adapter derives both
			// children's flags from it, and duplicates the -c/--config pairs
			// (MCP servers, Apps, trust, update and effort) to the owned
			// app-server because both processes read the same config.
			if err := workerexit.ValidAdapterArgs(start.WorkerExit.Adapter, args); err != nil {
				return transport.Reply[string]{Err: &transport.Failure{
					Kind:    transport.FailureCommand,
					Message: "native launch profile is invalid",
				}}
			}
			wrapped = append(wrapped, "--adapter", start.WorkerExit.Adapter)
			if start.WorkerExit.Adapter == workerexit.OpenCodeAdapter {
				// --standalone is the managed OpenCode default: the owned
				// runtime replaces it with its authenticated local server
				// connection. Codex flags are never filtered here.
				filtered := args[:0:0]
				for _, arg := range args {
					if arg != "--standalone" {
						filtered = append(filtered, arg)
					}
				}
				args = filtered
			}
		}
		wrapped = append(wrapped, "--")
		wrapped = append(wrapped, program)
		args = append(wrapped, args...)
		program = helper
	}

	if len(envDrop) > 0 {
		// The worker must be an absolute executable before any PATH entry is
		// removed; a bare name could only be resolved by a wrapper.
		if !filepath.IsAbs(program) {
			return transport.Reply[string]{Err: &transport.Failure{
				Kind:    transport.FailureUnavailable,
				Message: "environment removal requires an absolute worker executable path",
			}}
		}
		helper, failure := b.workerEnvExecProgram()
		if failure != nil {
			return transport.Reply[string]{Err: failure}
		}
		argv := platform.WorkerEnvExecArgv(envDrop, program, args)
		program, args = helper, append([]string{platform.WorkerEnvExecMode}, argv...)
	}
	// SOH-749: worker.hooks_off wraps the program here — at the EnvDrop
	// point, after the launch profile, the supervisor and the jail have
	// derived their argv from the agent's own, and before the login
	// shell — so the worker starts as
	// `env SOHO_HOOKS_OFF=<value> <program> <args…>` and inherits the
	// variable through every layer below. An invalid value is ignored;
	// an unresolvable `env` keeps the plain command and warns (no
	// refusal).
	if start.HooksOff != "" {
		if wrappedProgram, wrappedArgs, ok := platform.HooksOffWrap(b.env, program, args, start.HooksOff); ok {
			program, args = wrappedProgram, wrappedArgs
		} else if platform.HooksOffValueOk(start.HooksOff) && b.warnHooksOffOnce(start.Name, start.HooksOff) {
			fmt.Fprintf(platform.Stderr, "soho: warning: worker.hooks_off=%s cannot be applied to this %s launch; SOHO_HOOKS_OFF is not set for '%s'\n", start.HooksOff, start.Kind, start.Name)
		}
	}
	// SOH-781: worker.path_prepend wraps the program here — after the
	// hooks filter and inside the login shell below, so with
	// login_shell=on the prepend applies after the profile loads — by
	// prepending the directories the caller resolved to the child's own
	// PATH at exec. The caller validated the entries and warns on Windows
	// and on the legacy transport that the key is not applied, so a start
	// reaching this point applies them.
	if len(start.PathPrepend) > 0 {
		program, args = pathPrependLaunch(start.PathPrepend, program, args)
	}
	if start.LoginShell != "" {
		program, args = loginShellLaunch(start.LoginShell, program, args)
	}

	budget := hcTimeoutDefault
	if call.Timeout > 0 {
		budget = call.Timeout
	}
	runCtx, runCancel := context.WithTimeout(ctx, budget)
	address, err := b.client.RunTerminal(runCtx, hc.TerminalRun{
		Name:          start.Name,
		Kind:          start.Kind,
		Program:       program,
		Cwd:           cwd,
		Caller:        b.env.Get("HC_TERMINAL_ID"),
		Session:       session,
		Args:          args,
		EnvOverrides:  envOverrides,
		LaunchProfile: start.LaunchProfile,
		RegistryDir:   start.RegistryDir,
		Agent:         start.Agent,
	})
	runCancel()

	if err != nil {
		if errors.Is(err, hc.ErrRunOutcomeUnknown) {
			return transport.Reply[string]{
				Value: address,
				Err: &transport.Failure{
					Kind:    transport.FailureRunOutcomeUnknown,
					Message: err.Error(),
					Cause:   err,
				},
			}
		}
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{
				Err: &transport.Failure{
					Kind:    transport.FailureCancelled,
					Message: cerr.Error(),
					Cause:   cerr,
				},
			}
		}
		return startRunFailure(start.Name, err)
	}

	return b.waitReady(ctx, call, start.Name, address, start.LaunchProfile, session, b.env.Get("HC_TERMINAL_ID"), startTimeout(start.Timeout), start.StartupDialog)
}

// loginShellLaunch wraps the agent launch in the user's login shell: the
// shell runs its profile (-l) and then replaces itself with the agent
// (exec "$0" "$@"). The agent's executable and arguments travel as the
// shell's positional parameters, never inside the command string, so no
// argument is parsed, expanded or split by the shell.
func loginShellLaunch(shell, program string, args []string) (string, []string) {
	wrapped := make([]string, 0, 4+len(args))
	wrapped = append(wrapped, "-l", "-c", `exec "$0" "$@"`, program)
	wrapped = append(wrapped, args...)
	return shell, wrapped
}

// pathPrependLaunch wraps the agent launch so the child's own PATH gains
// the directories before the agent execs (SOH-781): /bin/sh prepends them
// to $PATH, exports it, and then execs the program with its arguments.
// Each directory is single-quoted into the command string — a literal
// single quote inside becomes the quote-escape sequence — so a name with
// spaces, quotes or shell metacharacters survives verbatim, and nothing is
// parsed, expanded or split by the shell.
func pathPrependLaunch(dirs []string, program string, args []string) (string, []string) {
	var script strings.Builder
	script.WriteString("PATH=")
	for i, dir := range dirs {
		if i > 0 {
			script.WriteByte(':')
		}
		script.WriteString(shellSingleQuote(dir))
	}
	script.WriteString(`:$PATH; export PATH; exec "$0" "$@"`)
	wrapped := make([]string, 0, 4+len(args))
	wrapped = append(wrapped, "-c", script.String(), program)
	wrapped = append(wrapped, args...)
	return "/bin/sh", wrapped
}

// shellSingleQuote quotes value for a POSIX shell command string: single
// quotes, with every literal single quote inside replaced by the
// quote-escape sequence, so the value reaches the shell exactly once.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// loginShellNotAbsolute is the backend's one check of the login shell: the
// caller validated the shell, the backend only refuses a relative value.
func loginShellNotAbsolute() transport.Reply[string] {
	return transport.Reply[string]{Err: &transport.Failure{
		Kind:    transport.FailureCommand,
		Message: "login shell must be an absolute path",
	}}
}

// resolvedExecutableUsable is the backend's one check of the caller-supplied
// executable: it must still name a regular executable file. A path the
// caller probed that later disappeared or lost its exec bit is refused; the
// start never falls back to another executable.
func resolvedExecutableUsable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if platform.Current() != "win32" {
		return info.Mode().Perm()&0o111 != 0
	}
	return true
}

// resolvedExecutableUnavailable is the fixed value-free refusal for a
// caller-resolved executable that no longer names a usable file: the path
// the caller selected is gone and no PATH match replaces it.
func resolvedExecutableUnavailable() transport.Reply[string] {
	return transport.Reply[string]{Err: &transport.Failure{
		Kind:    transport.FailureUnavailable,
		Message: "resolved worker executable is unavailable",
	}}
}

// resolvedExecutableNotAbsolute refuses a supplied resolved executable the
// caller did not send as an absolute path, before Core is reached.
func resolvedExecutableNotAbsolute() transport.Reply[string] {
	return transport.Reply[string]{Err: &transport.Failure{
		Kind:    transport.FailureCommand,
		Message: "resolved worker executable must be an absolute path",
	}}
}

// opencodeExecutableUnavailable is the primary profile's fixed value-free
// refusal for its executable requirement: the lookup found no opencode
// executable, or its absolute normalization failed or returned a path that
// is not absolute. No private path or error text crosses the boundary.
func opencodeExecutableUnavailable() transport.Reply[string] {
	return transport.Reply[string]{Err: &transport.Failure{
		Kind:    transport.FailureUnavailable,
		Message: "opencode executable is unavailable for primary launch profile",
	}}
}

// startRunFailure maps one failed hc run onto the transport failure it is:
// hc's name_taken error is a conflict (names are unique on the whole core,
// not only this session), every other hc error is the command having
// failed, and a launch that never resolved is the backend unreachable.
func startRunFailure(name string, err error) transport.Reply[string] {
	var hcErr *hc.Error
	if errors.As(err, &hcErr) {
		if hcErr.Kind == "name_taken" {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureConflict, Message: "name_taken: " + name, Cause: err}}
		}
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: hcErr.Error(), Cause: err}}
	}
	return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: err.Error(), Cause: err}}
}

// waitReady polls one hc get on the new terminal's address per
// startPollInterval until startup is decided: a reported idle or done is
// ready, a blocked status is the blocked failure (the terminal stays; spawn
// decides), a finished terminal or a get that exits 3 is the exited
// failure, and the deadline is the timeout failure carrying the last get
// error it holds. A cancelled ctx stops the poll as a cancellation. Every
// failure reply carries the address in Value, so the caller can close the
// terminal the start left. For the admitted primary launch profile the
// ordinary success is further qualified on the very same get record: the
// strict record metadata must name the created address and satisfy the
// shared ready policy, or the reply is the fixed protocol mismatch. No
// second observation is made, and blocked, exited, cancelled and timeout
// keep their original priority (the qualification runs only after an
// ordinary success). On an ordinary success the managed OMP profile's
// first-use wizard gate then reads the created terminal once (see
// ompFirstUseScreen), and the opencode primary profile's input gate reads
// its interactive session bar the same way.
func (b *backend) waitReady(ctx context.Context, call transport.Call, name, address, expectedProfile, expectedSession, expectedCaller string, deadline time.Duration, dialog func(context.Context, string, string) transport.StartupDialogAction) transport.Reply[string] {
	deadlineAt := time.Now().Add(deadline)
	var lastErr *transport.Failure
	var lastDialogRead time.Time
	for {
		if err := ctx.Err(); err != nil {
			return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureCancelled, Message: err.Error(), Cause: err}}
		}
		if b.readinessRemaining(deadlineAt) <= 0 {
			return b.timeoutReply(ctx, call, name, address, deadline, lastErr)
		}
		getCtx, cancel := b.readinessContext(ctx, b.readinessRemaining(deadlineAt))
		out, err := b.run(getCtx, call, "get", address)
		getCtxErr := getCtx.Err()
		cancel()
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		// A startup deadline interruption is not a completed get result.
		// A shorter per-call timeout leaves getCtx live and stays diagnostic.
		if getCtxErr == context.DeadlineExceeded {
			return b.timeoutReply(ctx, call, name, address, deadline, lastErr)
		}
		if err != nil {
			if notFound(err) {
				return transport.Reply[string]{Value: address, Err: exitedFailure(name, nil)}
			}
			lastErr = failure(err)
		} else {
			rep, perr := readinessReply(name, address, out)
			if rep != nil {
				// Only an ordinary success is qualified, and on the same
				// get record: a record that the strict metadata does not
				// qualify for the admitted profile is a protocol failure
				// with the known address, never a second observation.
				if rep.Err == nil && expectedProfile != "" {
					message := "native primary profile readiness metadata mismatch"
					qualified := primaryProfileReady(out, address)
					if expectedProfile == launchprofile.OMPNativeManagedProfile {
						message = "native managed OMP readiness metadata mismatch"
						qualified = managedOMPReady(out, address, name, expectedSession, expectedCaller)
					} else if expectedProfile == launchprofile.CrushNativeProfile {
						message = "native crush profile readiness metadata mismatch"
						qualified = crushProfileReady(out, address)
					}
					if expectedProfile == launchprofile.FxNativeProfile {
						message = "native fx readiness metadata mismatch"
						qualified = fxNativeReady(out, address)
					}
					if !qualified {
						return transport.Reply[string]{Value: address, Err: &transport.Failure{
							Kind:    transport.FailureProtocol,
							Message: message,
						}}
					}
				}
				// SOH-420: the primary profile's ordinary success is held
				// further until one visible read of this very terminal shows
				// OpenCode's interactive session bar. The reported idle word
				// alone lets a start finish while the TUI still cannot submit
				// what is typed into it, and the first dispatch's brief then
				// sits in the composer unsubmitted (five lost first sends in
				// one night, Cinzel 28/11). The gate adds no timeout of its
				// own: the readiness deadline already running bounds it and
				// the ordinary poll re-checks it, so a bar that draws late
				// still decides ready; when it never draws, the existing
				// startup-timeout failure answers. Blocked, exited,
				// cancelled and timeout keep their original priority: the
				// gate reads only for an ordinary success.
				if rep.Err == nil && expectedProfile == launchprofile.OpenCodePrimaryProfile && !b.openCodeInputReady(ctx, call, address, deadlineAt) {
					lastErr = &transport.Failure{Kind: transport.FailureUnavailable, Message: "opencode input is not ready: its interactive session bar has not been observed"}
				} else if rep.Err == nil && expectedProfile == launchprofile.OMPNativeManagedProfile {
					// GitHub #62: managed OMP 19.1.1 reports idle while its
					// first-use setup wizard (provider sign-in) is still on
					// the screen, so the qualified record alone is not proof
					// the editor can take the first dispatch. One bounded
					// visible read of this very terminal decides on the
					// fresh-start grammar (review F1): the waiting wizard is
					// the blocked failure (the terminal stays; spawn
					// finalizes), and every other frame — a clipped or
					// unavailable read, or ordinary output without the
					// composer, the captured "Setup saved" transition
					// included — keeps polling; only composer evidence admits.
					// GitHub #574: a read the readiness deadline cancelled
					// holds no evidence and must not overwrite the last
					// meaningful first-use diagnostic the failure names.
					eval, observed := b.ompFirstUseScreen(ctx, call, address, deadlineAt)
					switch {
					case eval.Verdict == startup.VerdictBlocked:
						return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureBlocked, Message: "agent " + name + " is blocked during startup: OMP's first-use setup wizard is on its screen; finish the wizard in that terminal or press Escape to skip each remaining step, then dispatch to this worker once its editor is visible"}}
					case !observed:
						// The window closed before a read completed: keep
						// the last meaningful first-use diagnostic instead
						// of degrading it on a read the deadline cancelled.
					case eval.Refuses():
						lastErr = &transport.Failure{Kind: transport.FailureUnavailable, Message: "OMP first-use startup evidence is incomplete: " + eval.Reason}
					default:
						return *rep
					}
				} else {
					return *rep
				}
			} else {
				lastErr = perr
			}
		}
		if dialog != nil && time.Since(lastDialogRead) >= time.Second && b.readinessRemaining(deadlineAt) > 0 {
			lastDialogRead = time.Now()
			readCall := call
			if readCall.Timeout <= 0 || readCall.Timeout > timeoutScreenReadCap {
				readCall.Timeout = timeoutScreenReadCap
			}
			readCtx, cancel := context.WithDeadline(ctx, deadlineAt)
			screen := b.Read(readCtx, transport.Target{ID: address}, transport.Read{Source: "visible"}, readCall)
			action := transport.StartupDialogContinue
			if screen.Err == nil && screen.Valid {
				action = dialog(readCtx, address, screen.Value)
			}
			cancel()
			if err := ctx.Err(); err != nil {
				return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureCancelled, Message: err.Error(), Cause: err}}
			}
			if b.readinessRemaining(deadlineAt) <= 0 {
				return b.timeoutReply(ctx, call, name, address, deadline, lastErr)
			}
			if action == transport.StartupDialogBlocked {
				return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureBlocked, Message: "agent " + name + " is blocked during startup"}}
			}
		}
		wait := startPollInterval
		if remaining := b.readinessRemaining(deadlineAt); wait > remaining {
			wait = remaining
		}
		if wait <= 0 {
			return b.timeoutReply(ctx, call, name, address, deadline, lastErr)
		}
		select {
		case <-ctx.Done():
			return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureCancelled, Message: ctx.Err().Error(), Cause: ctx.Err()}}
		case <-time.After(wait):
		}
	}
}

// openCodeInputReady is the SOH-420 input-readiness gate of the admitted
// opencode primary profile: one visible read of the created terminal,
// bounded by the readiness deadline already running and the backend's
// screen-read cap, decides. The gate never waits on its own: it answers on
// the read it takes, and the caller's readiness poll re-checks it on the
// ordinary interval until the deadline. A cancelled context or a read that
// is refused, invalid or timed out is not proof, and the caller's next
// check reports the cancellation or keeps polling.
func (b *backend) openCodeInputReady(ctx context.Context, call transport.Call, address string, deadlineAt time.Time) bool {
	if b.readinessRemaining(deadlineAt) <= 0 {
		return false
	}
	readCall := call
	if readCall.Timeout <= 0 || readCall.Timeout > timeoutScreenReadCap {
		readCall.Timeout = timeoutScreenReadCap
	}
	readCtx, cancel := context.WithDeadline(ctx, deadlineAt)
	screen := b.Read(readCtx, transport.Target{ID: address}, transport.Read{Source: "visible"}, readCall)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	if screen.Err != nil || !screen.Valid {
		return false
	}
	return openCodeInteractiveScreen(screen.Value)
}

// ompFirstUseScreen is the GitHub #62 first-use gate of a fresh managed
// OMP start: one visible read of the created terminal, bounded by the
// running readiness deadline and the screen-read cap, decides on the
// fresh-start grammar (EvaluateOMPFreshStartScreen): only affirmative
// composer evidence admits the editor. The gate never waits on its own:
// the poll re-checks it on the ordinary interval, so a wizard the operator
// clears in the terminal still decides ready and a screen that never
// resolves answers with the existing startup-timeout failure. A cancelled
// context is not proof; the caller's next check reports the cancellation.
//
// The bool reports whether the gate observed the screen. It is false only
// when the readiness window closed before a read could complete — the
// deadline was already elapsed at entry, or the running read was cancelled
// by it — so the gate holds no new evidence. A read that ran and failed is
// still an observation (screen-unavailable). GitHub #574: the two must be
// told apart, because a read the deadline cancelled is not proof the screen
// is unreadable and must not overwrite the last meaningful first-use
// diagnostic. The caller uses the flag to retain that diagnostic; the
// retained reason is diagnostic only and never grants readiness.
func (b *backend) ompFirstUseScreen(ctx context.Context, call transport.Call, address string, deadlineAt time.Time) (startup.Evaluation, bool) {
	unverified := startup.Evaluation{Verdict: startup.VerdictUnverified, Reason: startup.ReasonScreenUnavailable, Source: startup.SourceVisible}
	if b.readinessRemaining(deadlineAt) <= 0 {
		// The window closed before the gate could read: no observation.
		return unverified, false
	}
	readCall := call
	if readCall.Timeout <= 0 || readCall.Timeout > timeoutScreenReadCap {
		readCall.Timeout = timeoutScreenReadCap
	}
	readCtx, cancel := context.WithDeadline(ctx, deadlineAt)
	screen := b.Read(readCtx, transport.Target{ID: address}, transport.Read{Source: "visible"}, readCall)
	// Capture the read context's state before cancel() masks it: a
	// DeadlineExceeded here means the readiness deadline, not the caller's
	// cancel, ended the read.
	deadlineHit := readCtx.Err() == context.DeadlineExceeded
	cancel()
	if ctx.Err() != nil {
		return unverified, true
	}
	if deadlineHit && screen.Err != nil {
		// The deadline cancelled the read in flight: it proved neither the
		// frame nor the frame's unavailability, so there is no observation.
		return startup.Evaluation{}, false
	}
	return startup.EvaluateOMPFreshStartScreen(screen.Value, screen.Err == nil && screen.Valid), true
}

// openCodeInteractiveBar is the right end of OpenCode's interactive session
// bar, the same grammar the dispatch context reader uses for the opencode
// footer. It is the only screen proof of OpenCode's interactive session
// view this codebase holds.
const openCodeInteractiveBar = "ctrl+p commands"

// openCodeInteractiveScreen reports whether the read visible screen carries
// OpenCode's interactive session bar: a line whose trimmed text ends with
// the bar and is not just the bar (the rendered bar carries the worker's
// cwd, and its context use, to its left).
func openCodeInteractiveScreen(screen string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && trimmed != openCodeInteractiveBar && strings.HasSuffix(trimmed, openCodeInteractiveBar) {
			return true
		}
	}
	return false
}

// readinessReply decides one readiness get. The reply is non-nil when the
// get decides startup (ready, blocked or exited); the failure is non-nil
// when the body is not a terminal record at all (a protocol failure the
// poll retries like any other get failure); both are nil when the worker
// is simply not ready yet (working or error, a null status, not yet
// reported).
func readinessReply(name, address, out string) (*transport.Reply[string], *transport.Failure) {
	obj, ok := terminalObject(out)
	if !ok {
		return nil, &transport.Failure{Kind: transport.FailureProtocol, Message: "hc get returned no terminal record"}
	}
	if v, ok := obj.Get("state"); ok {
		if state, isString := v.(string); isString && state == "finished" {
			return &transport.Reply[string]{Value: address, Err: exitedFailure(name, obj)}, nil
		}
	}
	raw, ok := obj.Get("status")
	if !ok || raw == nil {
		return nil, nil
	}
	status, ok := raw.(*jsonjs.Object)
	if !ok {
		return nil, nil
	}
	word := ""
	if v, ok := status.Get("state"); ok {
		if s, isString := v.(string); isString {
			word = s
		}
	}
	switch word {
	case "blocked":
		message := "agent " + name + " is blocked during startup"
		if m, ok := status.Get("msg"); ok {
			if s, isString := m.(string); isString && s != "" {
				message += ": " + s
			}
		}
		return &transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureBlocked, Message: message}}, nil
	case "idle", "done":
		reported := false
		if v, ok := obj.Get("reported"); ok {
			reported = v == true
		}
		if reported {
			return &transport.Reply[string]{Value: address, Valid: true, Process: processRecord(out)}, nil
		}
	}
	return nil, nil
}

// primaryProfileReady reports whether the get record that the ordinary
// readiness parse decided success is exactly the native primary
// observation: the record's strict fields — the launch profile label, the
// top-level reported flag, the status app, the raw native lifecycle and
// the mapped state word — qualify under launchprofile.OpenCodePrimaryReady, and
// the record's address is the created address. A malformed record, a
// foreign address or any missing or foreign field refuses the success.
func primaryProfileReady(out, address string) bool {
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) != address {
		return false
	}
	return launchprofile.OpenCodePrimaryReady(
		launchProfileOf(obj),
		reportedOf(obj),
		reporterAppOf(obj),
		nativeStateOf(obj),
		stateOf(obj),
	)
}

// fxNativeReady reports whether the get record that the ordinary readiness
// parse decided success is exactly the native fx observation: the record's
// strict fields — the launch profile label, the top-level reported flag, the
// status app naming fx itself, the raw native lifecycle and the mapped state
// word — qualify under launchprofile.FxNativeReady, and the record's address
// is the created address. A foreign app or any missing field refuses the
// success on the same record.
func fxNativeReady(out, address string) bool {
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) != address {
		return false
	}
	return launchprofile.FxNativeReady(
		launchProfileOf(obj),
		reportedOf(obj),
		reporterAppOf(obj),
		nativeStateOf(obj),
		stateOf(obj),
	)
}

// crushProfileReady qualifies the get record that decided ordinary startup
// success for the crush native profile: the created address, the crush
// profile label, the record's own reported flag, the self-reported app
// crush, a live lifecycle and a settled (idle or done) reported activity.
// A record whose app names another program is a protocol mismatch, never a
// pass: the app word is the startup identity proof for this kind.
func crushProfileReady(out, address string) bool {
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) != address {
		return false
	}
	return launchprofile.CrushNativeReady(
		launchProfileOf(obj),
		reportedOf(obj),
		reporterAppOf(obj),
		nativeStateOf(obj),
		stateOf(obj),
	)
}

// managedOMPReady qualifies the get record that decided ordinary startup
// success for the managed native OMP profile. The record must be the created
// address, carry the requested worker name, the managed launch-profile label,
// the caller's own session label and a reported omp app that is still live
// and settled, and report an authoritative positive top-level PID. A Core
// record that names a parent is also checked against the caller address;
// an omitted parent is no claim and is not invented. A mismatch on any of
// these refuses the success on the same record without a second observation.
func managedOMPReady(out, address, name, session, caller string) bool {
	obj, ok := terminalObject(out)
	if !ok || addressOf(obj) != address || nameOf(obj) != name || sessionOfRecord(obj) != session {
		return false
	}
	if parent, known := listedParent(obj); known && parent != "" && caller != "" && parent != caller {
		return false
	}
	return launchprofile.OMPNativeManagedReady(
		launchProfileOf(obj),
		reportedOf(obj),
		reporterAppOf(obj),
		nativeStateOf(obj),
		stateOf(obj),
		nativePIDOf(out),
	)
}

// exitedFailure renders the startup exit, `agent <name> exited during
// startup (exit <code>, <reason>)`, leaving out the parts hc does not
// report (a get that exits 3 knows neither).
func exitedFailure(name string, obj *jsonjs.Object) *transport.Failure {
	code, hasCode := exitCodeOf(obj)
	reason := ""
	if obj != nil {
		if v, ok := obj.Get("reason"); ok {
			if s, isString := v.(string); isString {
				reason = s
			}
		}
	}
	switch {
	case hasCode && reason != "":
		return &transport.Failure{Kind: transport.FailureCommand, Message: fmt.Sprintf("agent %s exited during startup (exit %d, %s)", name, code, reason)}
	case hasCode:
		return &transport.Failure{Kind: transport.FailureCommand, Message: fmt.Sprintf("agent %s exited during startup (exit %d)", name, code)}
	case reason != "":
		return &transport.Failure{Kind: transport.FailureCommand, Message: fmt.Sprintf("agent %s exited during startup (%s)", name, reason)}
	default:
		return &transport.Failure{Kind: transport.FailureCommand, Message: "agent " + name + " exited during startup"}
	}
}

// exitCodeOf reads the record's exit code: jsonjs decodes JSON numbers as
// float64, and an exit code is an integer of one.
func exitCodeOf(obj *jsonjs.Object) (int, bool) {
	if obj == nil {
		return 0, false
	}
	v, ok := obj.Get("exit_code")
	if !ok {
		return 0, false
	}
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// timeoutReply renders the readiness deadline: `agent <name> still not
// ready after <seconds>s`, with the last get error when the poll holds one,
// then the last non-empty visible line of the terminal's screen. The screen
// is read once here, before the reply returns: the caller removes the
// terminal only after it has the reply. A failed read or a blank screen
// adds nothing. The read never sends input.
func (b *backend) timeoutReply(ctx context.Context, call transport.Call, name, address string, deadline time.Duration, lastErr *transport.Failure) transport.Reply[string] {
	message := fmt.Sprintf("agent %s still not ready after %ss", name, startDeadlineSeconds(deadline))
	var savedScreen string
	if lastErr != nil {
		message += ": " + lastErr.Error()
	}
	if ctx.Err() == nil {
		readCall := call
		if readCall.Timeout <= 0 || readCall.Timeout > timeoutScreenReadCap {
			readCall.Timeout = timeoutScreenReadCap
		}
		screen := b.Read(ctx, transport.Target{ID: address}, transport.Read{Source: "visible"}, readCall)
		if screen.Err == nil && screen.Valid {
			savedScreen = cleanTimeoutScreen(screen.Value)
			if line := lastVisibleLine(screen.Value); line != "" {
				message += fmt.Sprintf("; last visible line: %q", line)
			}
		}
	}
	return transport.Reply[string]{Value: address, Err: &transport.Failure{Kind: transport.FailureCommand, Message: message, Cause: lastErr, Screen: savedScreen}}
}

// cleanTimeoutScreen bounds the saved screen by both lines and UTF-8 bytes.
func cleanTimeoutScreen(screen string) string {
	var out strings.Builder
	for i, line := range strings.Split(stripTerminalControlsStream(screen, true), "\n") {
		if i >= 200 {
			break
		}
		if i > 0 {
			if out.Len() == 64*1024 {
				break
			}
			out.WriteByte('\n')
		}
		for _, r := range line {
			if out.Len()+len(string(r)) > 64*1024 {
				return out.String()
			}
			out.WriteRune(r)
		}
	}
	return out.String()
}

// timeoutScreenReadCap bounds the one screen read of a failing start, so a
// Core that hangs on read cannot stretch the failure far past the deadline.
const timeoutScreenReadCap = 5 * time.Second

// maxVisibleLineRunes bounds the screen line a readiness timeout quotes.
const maxVisibleLineRunes = 200

// lastVisibleLine returns the last line of a terminal screen that is not
// blank once cleaned, or "". The screen is untrusted: escape sequences and
// control characters are removed, a tab becomes a space, the line is trimmed
// and cut to maxVisibleLineRunes runes with an ellipsis when cut.
func lastVisibleLine(screen string) string {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(stripTerminalControls(lines[i]))
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > maxVisibleLineRunes {
			line = string(r[:maxVisibleLineRunes]) + "…"
		}
		return line
	}
	return ""
}

// stripTerminalControls drops ANSI escape sequences (CSI, OSC and DCS/SOS/PM/
// APC strings, two-character escapes with their intermediates) and every
// other control character, including the C1 range; a tab becomes a space.
// A string sequence that never terminates is dropped to its end.
func stripTerminalControls(s string) string {
	return stripTerminalControlsStream(s, false)
}

func stripTerminalControlsStream(s string, keepNewlines bool) string {
	rs := []rune(s)
	var out strings.Builder
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\n' && keepNewlines:
			out.WriteByte('\n')
		case r == '\t':
			out.WriteByte(' ')
		case r == 0x1b || r == 0x9b || r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f:
			i = skipEscape(rs, i)
		case r < 0x20 || (r >= 0x7f && r <= 0x9f):
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// skipEscape returns the index of the last rune of the escape sequence that
// starts at rs[i].
func skipEscape(rs []rune, i int) int {
	intro := rs[i]
	if intro == 0x1b {
		if i+1 >= len(rs) {
			return i
		}
		switch rs[i+1] {
		case '[':
			intro = 0x9b
			i++
		case ']':
			intro = 0x9d
			i++
		case 'P', 'X', '^', '_':
			intro = 0x90
			i++
		default:
			// Intermediates (0x20-0x2f) then one final character.
			j := i + 1
			for j < len(rs) && rs[j] >= 0x20 && rs[j] <= 0x2f {
				j++
			}
			if j < len(rs) {
				return j
			}
			return len(rs) - 1
		}
	}
	switch intro {
	case 0x9b:
		// Parameters and intermediates, ended by a final byte 0x40-0x7e.
		j := i + 1
		for j < len(rs) && rs[j] >= 0x20 && rs[j] <= 0x3f {
			j++
		}
		if j < len(rs) && rs[j] >= 0x40 && rs[j] <= 0x7e {
			return j
		}
		return j - 1
	default:
		// A string sequence ends at BEL, ST (ESC \\ or U+009C) or the end.
		for j := i + 1; j < len(rs); j++ {
			if rs[j] == 0x07 || rs[j] == 0x9c {
				return j
			}
			if rs[j] == 0x1b && j+1 < len(rs) && rs[j+1] == '\\' {
				return j + 1
			}
		}
		return len(rs) - 1
	}
}

// CallerAgentName returns the name of the terminal the caller runs in: one
// hc get on HC_TERMINAL_ID, the record's name. An unnamed terminal, like a
// missing one, is a failure with an empty value.
func (b *backend) CallerAgentName(ctx context.Context, call transport.Call) transport.Reply[string] {
	pane := b.env.Get("HC_TERMINAL_ID")
	if pane == "" {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "not inside an hc terminal: HC_TERMINAL_ID is not set"}}
	}
	out, err := b.run(ctx, call, "get", pane)
	if err != nil {
		return transport.Reply[string]{Err: failure(err)}
	}
	obj, ok := terminalObject(out)
	if !ok {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc get returned no terminal record"}}
	}
	name := nameOf(obj)
	if name == "" {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureNotFound, Message: "the caller terminal has no name"}}
	}
	return transport.Reply[string]{Value: name, Valid: true}
}

// SendText is not supported with transport=hc: hc offers no paste without
// Enter, and the next slice merges its callers' sends.
func (b *backend) SendText(ctx context.Context, target transport.Target, text string, call transport.Call) transport.Reply[bool] {
	return transport.Reply[bool]{Err: unsupported("SendText")}
}

// GetGone reports whether the terminal is already gone: `hc get` exits 3,
// the record is removed — the herdr meaning, a pane that is not found. A
// finished terminal whose record still exists is not gone: it still holds
// its name and waits for its rm, so the released-panes registry keeps it.
// A live or finished terminal, or a failure for another reason, reports
// false.
func (b *backend) GetGone(ctx context.Context, target transport.Target, call transport.Call) transport.Reply[bool] {
	_, err := b.run(ctx, call, "get", addr(target))
	return transport.Reply[bool]{Value: err != nil && notFound(err), Valid: true}
}

// Wake blocks on the terminal's news — its turn ends, it blocks, it errors
// or it exits — or the bound checks in (DJA-605 stage 2c): `hc wait
// <addr> --timeout <ceil(max) in seconds>` through b.run with --json placed
// by the client, and a process budget of max + 5 s over the call's own
// budget. The reply's Value is the wake reason hc reports (status, exit,
// output, message, not_started, children), or "" when the bound expired
// with no news (hc's check-in reports ended false); a bound that is not a
// positive duration is refused before any launch, and a stdout without a
// well-formed wait result is a protocol failure.
func (b *backend) Wake(ctx context.Context, target transport.Target, max time.Duration, call transport.Call) transport.Reply[string] {
	if max <= 0 {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "wake needs a positive bound"}}
	}
	sec := int64(math.Ceil(max.Seconds()))
	if sec < 1 {
		sec = 1
	}
	wakeCall := call
	wakeCall.Timeout = max + 5*time.Second
	out, err := b.run(ctx, wakeCall, "wait", addr(target), "--timeout", strconv.FormatInt(sec, 10))
	if err != nil {
		return transport.Reply[string]{Err: failure(err)}
	}
	reason, ok := wakeReason(out)
	if !ok {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc wait returned no wait result"}}
	}
	return transport.Reply[string]{Value: reason, Valid: true}
}

// wakeReason maps one hc wait --json stdout onto the wake reason: the
// timeout check-in (ended false) is no news and maps to ""; the news
// carries hc's own reason word. A stdout that is not one well-formed
// WaitResult record is not one.
func wakeReason(stdout string) (string, bool) {
	v, err := jsonjs.Parse([]byte(stdout))
	if err != nil {
		return "", false
	}
	obj, ok := v.(*jsonjs.Object)
	if !ok {
		return "", false
	}
	endedV, okE := obj.Get("ended")
	reasonV, okR := obj.Get("reason")
	reason, isString := reasonV.(string)
	if !okE || !okR || !isString {
		return "", false
	}
	if ended, isBool := endedV.(bool); isBool && !ended {
		return "", true
	}
	return reason, true
}

// childKind is the kind field the terminal.run client requires on every
// request. A child terminal is not an agent: the field is checked for being
// present and is not sent on the wire.
const childKind = "child"

// RunChild runs run.Program as a child terminal of the caller and returns at
// once with the new terminal's address in Value: no readiness poll and no
// probe of the child. The request carries the caller (HC_TERMINAL_ID), the
// caller's soho.session label (so the child reads the same roster and
// state), and the notify and outlive flags the run names, where the zero
// values are the worker spawn's. A name that is not a valid hc terminal name
// is refused before any launch. hc's name_taken error is a FailureConflict,
// as in Start, and a run whose outcome is unknown carries that failure with
// no address.
func (b *backend) RunChild(ctx context.Context, run transport.ChildRun, call transport.Call) transport.Reply[string] {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validHcName(run.Name) {
		return transport.Reply[string]{Err: &transport.Failure{
			Kind:    transport.FailureCommand,
			Message: fmt.Sprintf("terminal name '%s' is not a valid hc terminal name (1-32 of a-z 0-9 - _)", run.Name),
		}}
	}
	session, err := b.session(ctx, call)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: err.Error(), Cause: err}}
	}
	cwd := run.Cwd
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: "getwd: " + err.Error(), Cause: err}}
		}
		cwd = wd
	}
	budget := hcTimeoutDefault
	if call.Timeout > 0 {
		budget = call.Timeout
	}
	runCtx, runCancel := context.WithTimeout(ctx, budget)
	address, err := b.client.RunTerminal(runCtx, hc.TerminalRun{
		Name:          run.Name,
		Kind:          childKind,
		Program:       run.Program,
		Cwd:           cwd,
		Caller:        b.env.Get("HC_TERMINAL_ID"),
		Session:       session,
		Args:          run.Args,
		NotifyCaller:  run.NotifyCaller,
		EndWithCaller: !run.OutliveCaller,
		StateDir:      run.StateDir,
		QueueTask:     run.QueueTask,
		EnvOverrides:  run.Env,
	})
	runCancel()
	if err != nil {
		if errors.Is(err, hc.ErrRunOutcomeUnknown) {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureRunOutcomeUnknown, Message: err.Error(), Cause: err}}
		}
		if cerr := ctx.Err(); cerr != nil {
			return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCancelled, Message: cerr.Error(), Cause: cerr}}
		}
		return startRunFailure(run.Name, err)
	}
	return transport.Reply[string]{Value: address, Valid: true}
}

// RemoveFinishedChild removes the record of the finished terminal that has
// exactly this name and whose parent is the caller (HC_TERMINAL_ID): one
// `hc get <name>`, then Close on its address when the record is finished and
// its parent field is the caller's. No such terminal (exit 3), a live
// terminal, a terminal of another parent and a record without a parent field
// are all Value false with no error, and nothing is closed. A get that fails
// for another reason, or a Close that fails, is the failure; the caller
// decides whether it matters.
func (b *backend) RemoveFinishedChild(ctx context.Context, name string, call transport.Call) transport.Reply[bool] {
	caller := b.env.Get("HC_TERMINAL_ID")
	if caller == "" {
		return transport.Reply[bool]{Err: &transport.Failure{Kind: transport.FailureUnavailable, Message: ErrNotInHcTerminal.Error(), Cause: ErrNotInHcTerminal}}
	}
	out, err := b.run(ctx, call, "get", name)
	if err != nil {
		if notFound(err) {
			return transport.Reply[bool]{Value: false, Valid: true}
		}
		return transport.Reply[bool]{Err: failure(err)}
	}
	obj, ok := terminalObject(out)
	if !ok {
		return transport.Reply[bool]{Err: &transport.Failure{Kind: transport.FailureProtocol, Message: "hc get returned no terminal record"}}
	}
	parent, _ := obj.Get("parent")
	if nameOf(obj) != name || nativeStateOf(obj) != "finished" || parent != caller {
		return transport.Reply[bool]{Value: false, Valid: true}
	}
	address := addressOf(obj)
	if address == "" {
		return transport.Reply[bool]{Value: false, Valid: true}
	}
	closed := b.Close(ctx, transport.Target{ID: address}, call)
	if closed.Err != nil {
		return transport.Reply[bool]{Err: closed.Err}
	}
	return transport.Reply[bool]{Value: true, Valid: true}
}

// Parent reads only the caller's parent from one hc get, using the normal timeout.
func Parent(env platform.Env) (string, error) {
	b := &backend{env: env, client: hc.New(env)}
	out, err := b.run(context.Background(), transport.Call{}, "get", env.Get("HC_TERMINAL_ID"))
	if err != nil {
		return "", err
	}
	var record struct {
		Parent string `json:"parent"`
	}
	if err := json.Unmarshal([]byte(out), &record); err != nil {
		return "", err
	}
	return record.Parent, nil
}

// StatusOfRecord is stateOf exposed to read-only consumers that read one
// `hc get` record themselves. It is the same mapping, with no extra rule:
// finished or missing is gone, a live record's reported status passes
// through, and a live record with no status is unknown. Existing callers of
// stateOf are unchanged. It is placed after every existing declaration so
// their line numbers stay stable.
func StatusOfRecord(obj *jsonjs.Object) string { return stateOf(obj) }

// hcKeyName resolves one soho key name for hc keys. The map keeps its
// entries' meaning (including "t"); "space" and exactly one safe ASCII
// character are the only additions. Anything else stays unsupported, so an
// arbitrary string can never be passed to hc keys.
func hcKeyName(keys string) (string, bool) {
	if mapped, ok := keysHC[keys]; ok {
		return mapped, true
	}
	if keys == "space" {
		return "space", true
	}
	if len(keys) != 1 {
		return "", false
	}
	switch c := keys[0]; {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return keys, true
	case c == '.', c == '_', c == ':', c == '/', c == '-':
		return keys, true
	}
	return "", false
}

const maxEnvDropNames = platform.WorkerEnvExecMaxNames

func (b *backend) preflightEnvDrop(names []string, overrides map[string]string) *transport.Failure {
	for _, name := range names {
		switch platform.WorkerEnvDropNameProblem(name) {
		case platform.WorkerEnvDropNameInvalid:
			return invalidEnvDrop("environment removal requires portable environment names")
		case platform.WorkerEnvDropNameReserved:
			return invalidEnvDrop("environment removal cannot remove reserved routing names")
		}
		if _, present := overrides[name]; present {
			return invalidEnvDrop("environment removal cannot remove a name supplied by an environment override")
		}
	}
	if _, failure := b.workerEnvExecProgram(); failure != nil {
		return failure
	}
	return nil
}

// workerEnvExecProgram resolves the current soho executable that runs the
// internal helper. The seam keeps the refusal testable without depending on
// the test binary's own location.
func (b *backend) workerEnvExecProgram() (string, *transport.Failure) {
	if !platform.WorkerEnvExecSupported() {
		return "", &transport.Failure{
			Kind:    transport.FailureUnsupported,
			Message: "environment removal requires a macOS or Linux Core host",
		}
	}
	resolve := b.envDropExecutable
	if resolve == nil {
		resolve = platform.WorkerExecutable
	}
	path, err := resolve()
	if err != nil || path == "" || !filepath.IsAbs(path) {
		return "", &transport.Failure{
			Kind:    transport.FailureUnavailable,
			Message: "environment removal requires a usable absolute soho executable on the Core host",
		}
	}
	return path, nil
}

func invalidEnvDrop(message string) *transport.Failure {
	return &transport.Failure{Kind: transport.FailureCommand, Message: message}
}

// validateManagedOMPStartArgs is the native Core start shape for a managed OMP
// launch. The first ten tokens are the shared validator's exact policy, model,
// effort and observer shape; the final pair is the separately versioned
// cooperative-close extension. No value from either path reaches an error.
func validateManagedOMPStartArgs(profile string, args []string, overrides map[string]string) error {
	return launchprofile.ValidateNativeLaunchProfile("omp", profile, args, overrides)
}

// managedOMPShutdownPath accepts only the exact versioned, absolute,
// newline-free asset path the managed spawn can have produced. It is a
// path-shape check, not an existence check.
func managedOMPShutdownPath(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsAny(path, "\t\r\n") &&
		len(path) <= 4096 && filepath.Base(path) == "omp-shutdown-v1.ts"
}

// TerminalInfo is what one `hc get` record says about a terminal: the raw
// state word, the app the terminal's status reports, the creation timestamp
// that tells a reused address apart, and the record's soho session
// resolution (the soho.session label when it names one, else the
// "hc-<address>" fallback) — the same value the session resolution uses.
type TerminalInfo struct {
	Address   string
	State     string
	App       string
	CreatedMS int64
	Session   string
}

// Inspect reads one terminal with a single `hc get <address> --json`. The
// address is not trusted: a record that names another address is an error,
// so a bound identity can never be satisfied by a different terminal.
func Inspect(env platform.Env, address string) (TerminalInfo, error) {
	if !transport.ValidTerminalName(address) {
		return TerminalInfo{}, errors.New("not a valid Core terminal name")
	}
	b := &backend{env: env, client: hc.New(env)}
	out, err := b.run(context.Background(), transport.Call{}, "get", address)
	if err != nil {
		return TerminalInfo{}, err
	}
	var record struct {
		Address string `json:"address"`
		State   string `json:"state"`
		Status  *struct {
			App string `json:"app"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &record); err != nil {
		return TerminalInfo{}, errors.New("hc get returned no terminal record")
	}
	if record.Address != address {
		return TerminalInfo{}, errors.New("hc get returned another terminal")
	}
	info := TerminalInfo{Address: record.Address, State: record.State, CreatedMS: createdMSOf(out)}
	if record.Status != nil {
		info.App = record.Status.App
	}
	// The session resolution of the same record: the soho.session label when
	// it names one, else the "hc-<address>" fallback (the address above is
	// the requested one, so the fallback is always this terminal's).
	if obj, ok := terminalObject(out); ok {
		info.Session = sessionOfRecord(obj)
	}
	return info, nil
}

// Label sets one label on one terminal: `hc label <address> <key>=<value>`.
// The address is validated like Inspect validates it; the launch error (a
// missing binary, a non-zero hc exit with its decoded error object) is
// returned as it is. The caller verifies a set label by reading it back.
func Label(env platform.Env, address, key, value string) error {
	if !transport.ValidTerminalName(address) {
		return errors.New("not a valid Core terminal name")
	}
	if key == "" || value == "" || strings.ContainsAny(key+value, "\x00\r\n") {
		return errors.New("the label key or value is not usable")
	}
	b := &backend{env: env, client: hc.New(env)}
	return b.client.Label(context.Background(), address, key+"="+value)
}

// CallerContext returns the identity claimed from the inherited environment,
// resolving the soho session within ctx. The session resolution may issue the
// instance's one hc get on the first read (it is memoized per Services); the
// environment fields themselves are pure.
func (b *backend) CallerContext(ctx context.Context) transport.Caller {
	if ctx == nil {
		ctx = context.Background()
	}
	pane := b.env.Get("HC_TERMINAL_ID")
	session, _ := b.session(ctx, transport.Call{})
	return transport.Caller{Inside: pane != "", PaneID: pane, WorkspaceID: session, TabID: ""}
}
