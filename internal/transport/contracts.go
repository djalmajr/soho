// Package transport owns the neutral contracts every backend implements so
// that soho can later run on a second transport (herdr-core, "hc") without
// changing caller behavior. It holds only the interfaces and the value types
// they pass; it imports no other internal package. The Herdr backend in
// internal/herdr is the only implementation in stage 1: each of its methods
// delegates to the existing adapter function with the same argv, timeout, and
// parsing, so nothing observable changes.
//
// A method with no existing adapter function (a terminal wait, the job
// workspace calls, the diagnostic probes) is deliberately not part of these
// interfaces yet. Operations join the contracts as the slices that move
// their callers land: the stage-1 Transport and LegacyTransport keep their
// method sets stable so existing consumers and test fakes keep compiling,
// and each new capability gets its own interface (Runtime today). A future
// backend may return an *Failure of kind FailureUnsupported before any
// action instead of pretending an absent capability succeeded.
package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Target names a terminal or a pane by the opaque ids a backend reports.
// Machine and ID stay opaque to the caller: the backend encodes its own
// addressing (for example a Herdr machine prefix) and never exposes argv.
type Target struct {
	Machine string
	ID      string
}

// Caller is the identity a process claims from its inherited environment
// (the HERDR_* markers), read without querying a server. Inside is true only
// when the environment says the process runs inside Herdr.
type Caller struct {
	Inside      bool
	PaneID      string
	WorkspaceID string
	TabID       string
}

// Call carries the per-call execution options a caller may set. Stage 1 wires
// only Timeout; the per-call context travels through each method's ctx
// argument. Per-call start callbacks and output merging are added by the
// slices that move their callers, so this slice carries no dead fields.
type Call struct {
	Timeout time.Duration
}

// ProcessResult mirrors the raw outcome of one process run: a nil exit status
// is distinct from zero, a timeout from a signal, raw stdout from stderr, a
// lookup failure, and the resolved executable path.
type ProcessResult struct {
	NotFound bool
	Resolved string
	Status   *int
	Signal   string
	Stdout   string
	Stderr   string
	TimedOut bool
	Error    string
}

// FailureKind classifies a failure without conflating a wire error code with
// a CLI exit status.
type FailureKind string

// The finite failure kinds a backend may report.
const (
	// FailureUnsupported: the backend has no equivalent for the operation.
	FailureUnsupported FailureKind = "unsupported"
	// FailureNotFound: the named target does not exist.
	FailureNotFound FailureKind = "not-found"
	// FailureUnavailable: the backend or server is not reachable.
	FailureUnavailable FailureKind = "unavailable"
	// FailureProtocol: the backend's response was missing or malformed.
	FailureProtocol FailureKind = "protocol"
	// FailureCancelled: the per-call context was cancelled.
	FailureCancelled FailureKind = "cancelled"
	// FailureCommand: the underlying command failed for another reason.
	FailureCommand FailureKind = "command"
	// FailureConflict: the request conflicts with existing state, such as
	// a terminal name the hc core already has live (its name_taken error).
	FailureConflict FailureKind = "conflict"
	// FailureBlocked: the target sits on a prompt only a person can answer
	// (such as hc send's exit 9 or an observed blocked startup); the operation
	// was not completed and the target awaits manual action.
	FailureBlocked FailureKind = "blocked"
	// FailureBusy: the idle guard found the target not idle (hc send's exit
	// 10); the send was not made.
	FailureBusy FailureKind = "busy"
	// FailureRunOutcomeUnknown: the run operation was dispatched but the outcome
	// is uncertain (e.g. response missing or dropped after mutation); the terminal
	// may have been created. Automatic retry or cleanup must be refused.
	FailureRunOutcomeUnknown FailureKind = "run-outcome-unknown"
)

// Failure is a structured transport error. Code carries an observed wire code
// (when there is one); Cause keeps a cancellation or other root error.
type Failure struct {
	Kind    FailureKind
	Code    string
	Message string
	Cause   error
	// Screen is the bounded, cleaned visible screen captured on a start timeout.
	Screen string
}

// Error renders the failure for an error chain.
func (e *Failure) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return string(e.Kind)
}

// Unwrap exposes the root cause for errors.Is/As.
func (e *Failure) Unwrap() error { return e.Cause }

// Reply is the uniform result of a transport method. Value is the parsed
// result; Valid reports that the observation was present and well-formed (a
// valid empty list is Valid with an empty Value); Process is the raw process
// outcome, zero when the backend does not expose it; Err is set when the
// operation failed.
type Reply[T any] struct {
	Value   T
	Valid   bool
	Process ProcessResult
	Err     *Failure
}

// LaunchProfileLabel is the terminal label key the hc core's terminal.run
// request already accepts for the caller's resolved launch profile; the
// label value is a portable profile identifier, never a kind, model or
// config payload.
const LaunchProfileLabel = "soho.launch_profile"

// Terminal is one registered agent (a terminal) as a backend reports it.
// Fields the backend does not report are zero. State is the reported
// agent_status (empty when absent); Sequence is the state_change_seq.
type Terminal struct {
	Target   Target
	Name     string
	PaneID   string
	State    string
	Sequence json.RawMessage
	// LegacyWorkingClaudeReply carries the same successful Herdr agent get
	// response used for State and Sequence. Wait uses it for strict identity
	// corroboration without issuing a second pre-screen command.
	LegacyWorkingClaudeReply string `json:"-"`
	// NativeState is the terminal record's actual string lifecycle as
	// reported by the backend (e.g. hc record's actual "live" or "finished";
	// missing/non-string stays empty), independent of mapped agent activity
	// in State. Source metadata for local verification, never a public field.
	NativeState string
	// NativePID is the terminal's own top-level positive integer process ID
	// as reported by the backend's typed record (e.g. the hc get record's
	// top-level "pid", never a foreground child's or a caller's guess). Zero
	// means unknown: an absent, zero, negative, non-integer or overflowing
	// value stays zero, never coerced. It is source metadata for a local
	// identity join, never a public field, and it does not by itself assert
	// liveness, a qualified address or any other caller policy.
	NativePID int64
	// NativeArgv is the argv of the same native record Get just read, in
	// record order and byte-exact, with no shell split, configuration read
	// or second lookup. Nil means the record did not carry a well-formed
	// array of strings; a caller that needs launch flags must fail closed
	// rather than infer them from a roster row or an active config.
	NativeArgv []string `json:"-"`
	// Parent is the native terminal address of its parent, or empty when
	// the backend reports none. ParentKnown is false when the backend sent a
	// parent that is not a string: Parent "" then proves nothing. Source
	// metadata, never public fields.
	Parent      string
	ParentKnown bool
	// Msg carries the message the terminal record reports next to its
	// state word (the hc status message, "" when the backend reports
	// none), so a consumer that maps the state word can also carry the
	// reported cause.
	Msg string
	// Cwd is the working directory the terminal record reports ("" when
	// the backend does not report one), so a consumer that trusts the
	// terminal record can compare it with the registration.
	Cwd string
	// CurrentCwd is the nonempty foreground cwd reported by hc, independent
	// of Cwd's existing launch-directory projection. Native init alone uses it.
	CurrentCwd string
	// WorkspaceID is the workspace or session the terminal record itself
	// names ("" when it does not): the herdr record's workspace_id or the
	// hc record's soho.session label (with the hc-<address> fallback the
	// session resolution uses). Source metadata for local discovery, never
	// a public field.
	WorkspaceID string
	// SessionLabel is the hc record's explicit soho.session label, without
	// the hc-<address> fallback ("" when the record has none, and on
	// herdr): the membership a labeled hc listing selects. Source metadata,
	// never a public field.
	SessionLabel string
	// ProgramHints are the executable hints the terminal record itself
	// names, in record order: the herdr record's agent identifier alone,
	// or the hc record's status app followed by the argv[0] basename when
	// present and different. Hints only; canonical kind matching stays in
	// the kinds catalog.
	ProgramHints []string
	// LaunchProfile is the optional launch profile the terminal record
	// reports under the soho.launch_profile label; the zero value means
	// unknown or unreported. The hc backend's Get populates it from the
	// record's labels (an actual string at the exact label key); the herdr
	// backend leaves it zero. Internal source metadata for a future live
	// guard; never a public field.
	LaunchProfile string
	// Reported is the terminal record's top-level reported flag, true only
	// when the record reports the actual bool true (for hc, the worker has
	// reported a status); absent, null, false or another type stay the zero
	// value, never coerced. Source metadata for local verification, never a
	// public field.
	Reported bool
	// ReporterApp is the app the terminal record's status names (the hc
	// record's status.app, "" when the record reports none or the value is
	// not a string), kept distinct from ProgramHints so a consumer can read
	// the reported app without parsing the hint order. Source metadata for
	// local verification, never a public field.
	ReporterApp string
}

// Scope selects which terminals a listing covers. All lists every live
// local terminal of the machine, independent of the caller's workspace and
// terminal (no caller or HC_TERMINAL_ID resolution): herdr's agent listing
// and hc's unfiltered listing. With All false the backend keeps its
// caller-scoped form: herdr lists the caller's agents, and hc lists the
// caller's soho.session terminals. Window listings cover the panes of the
// selected workspace (All: every workspace).
type Scope struct {
	WorkspaceID string
	All         bool
}

// Read selects the screen source and, optionally, a line count for a read.
// Pane reads the pane itself rather than a registered agent, so it works
// before (or without) one.
type Read struct {
	Source string
	Lines  *int
	Pane   bool
}

// Send carries a prompt for a terminal. The stage-1 backend always submits
// Text as a prompt and returns the merged output. Queue lifts the idle guard
// where the backend has one (the hc backend omits its --if idle, so the text
// is typed even while the worker works; a blocked worker still refuses, and
// --force is never passed); the herdr backend has no such guard and ignores
// it.
type Send struct {
	Text  string
	Queue bool
}

// Start names an agent-start request. With no profile or overrides the Herdr backend encodes it as
// `agent start <name> --kind <kind> --pane <pane> --timeout <timeout>`, with
// Args after a "--" when there are any. Timeout is the agent timeout in
// milliseconds, passed through unchanged; the wrapper timeout the caller may
// set is the per-call Call.Timeout.
type Start struct {
	Name    string
	Kind    string
	PaneID  string
	Timeout string
	Args    []string

	// StartupDialog observes a visible screen on a not-ready poll. It may
	// handle a dialog using the supplied terminal address, or block startup.
	// The hc backend calls it at most once per second; other backends ignore it.
	StartupDialog func(context.Context, string, string) StartupDialogAction

	// Cwd is the worker's working directory. The herdr backend ignores it
	// (its pane already has a cwd); the hc backend passes it as --cwd when
	// it is non-empty.
	Cwd string

	// LaunchProfile names the launch profile the caller resolved for this
	// start ("" for the pass-through profile). Herdr admits explicit profiles
	// only through its capability-gated private configured-start protocol.
	LaunchProfile string

	// EnvOverrides are the explicit per-child environment entries the
	// backend merges into the child's environment alongside its mandatory
	// transport marker; nil or empty leaves the child's environment
	// unchanged. Never the caller's whole environment.
	EnvOverrides map[string]string

	// EnvFrom is the explicit executor snapshot that `spawn --env-from`
	// hands over for a kind that carries it on a channel of its own (fx):
	// the hc backend validates the launch profile against EnvOverrides
	// alone, then merges this snapshot into the child environment, and a
	// name both carry keeps the EnvOverrides value. Nil or empty adds
	// nothing. The legacy Herdr backend ignores it.
	EnvFrom map[string]string

	// WorkerEnv holds the environment entries worker.env.<NAME> resolved
	// to (SOH-860): NAMEs the caller validated before any terminal exists
	// — the portable identifier grammar, none reserved — with the
	// {repo_root} placeholder already expanded to the repository root of
	// the worker's cwd. The hc backend merges them into the child
	// environment after the launch-profile validation saw the profile
	// channel alone, as the base layer: an explicit --env-from name wins
	// over the family and the launch profile's EnvOverrides win over both.
	// Values never reach a warning or a JSON field; the name alone does.
	// Empty adds nothing. The legacy Herdr backend ignores it; the caller
	// warns there that the family is not applied. Windows applies it.
	WorkerEnv map[string]string

	// LoginShell is the absolute path of the user's login shell that the
	// hc backend starts the worker through ("" for off, the worker started
	// directly). With it set the backend runs
	// `<LoginShell> -l -c 'exec "$0" "$@"' <agent executable> <Args…>`, so the
	// profile runs first and the agent then replaces the shell; no argument
	// is ever interpolated into a command string. The caller validates the
	// shell before any terminal exists; the backend only refuses a value that
	// is not absolute. The herdr backend ignores it.
	LoginShell string

	// RegistryDir, when non-empty, is the caller's resolved state root handed
	// to the child as SOHO_REGISTRY_DIR: absolute, without NUL, CR or LF.
	// Agent, when non-empty, is the roster name the child registers under,
	// handed as SOHO_AGENT: it must satisfy ValidTerminalName. They are
	// dedicated fields because the reserved names stay refused in
	// EnvOverrides. Empty adds nothing. The herdr backend ignores both.
	RegistryDir string
	Agent       string

	// EnvDrop removes named entries at the native macOS or Linux worker's
	// final exec, after any login shell profile. Empty keeps the normal
	// launch. The legacy Herdr backend ignores it.
	EnvDrop []string

	// PathPrepend holds the directories worker.path_prepend resolved to,
	// in order; each is an existing absolute directory the caller validated
	// before any terminal exists (SOH-781). The native Core backend
	// prepends them to the child's own PATH at exec by wrapping the
	// program — after the EnvDrop and HooksOff wraps and before the login
	// shell, so with login_shell=on the prepend applies after the profile
	// loads — as `/bin/sh -c 'PATH=<dirs>:$PATH; export PATH; exec "$0"
	// "$@"'`; the directories travel quoted into the command string, so no
	// name is parsed, expanded or split by the shell. Empty keeps the
	// normal launch. The legacy Herdr backend ignores it; the caller warns
	// there and on Windows that the key is not applied. The argv in Args
	// stays the agent's own, unwrapped.
	PathPrepend []string

	// HooksOff is the resolved worker.hooks_off value ("checklist",
	// "feedback" or "all"); empty means nothing changes. The native Core
	// backend wraps the worker program — after any launch-profile
	// validation, worker-exit supervisor and jail have derived their
	// argv, at the same point EnvDrop is applied and before any login
	// shell — so the worker starts as
	// `env SOHO_HOOKS_OFF=<value> <program> <args…>`; a jailed launch
	// additionally forwards the SOHO_HOOKS_OFF name into the jail. The
	// legacy Herdr backend never wraps: it keeps the release argv and
	// warns that the value is not applied. The Core refuses SOHO_*
	// environment overrides, so the variable travels as an assignment in
	// the wrapped argv, never in EnvOverrides. Each backend re-checks the
	// value and ignores an invalid one; when the native `env` program
	// cannot be resolved the start keeps the plain command and warns,
	// without refusing. The argv in Args stays the agent's own, unwrapped.
	HooksOff string

	// WorkerExit, when non-nil, asks the native backend to start this worker
	// under the private workerexit supervisor in the given short owned root.
	// The backend wraps the already resolved assistant program and its argv
	// after its own executable lookup and before env-drop and login-shell
	// wrapping, so the final exec order is login shell -> env filter ->
	// supervisor -> assistant. No user-facing argument is changed.
	WorkerExit *WorkerExitLaunch

	// ResolvedExecutable is the absolute assistant executable path the
	// caller already resolved and probed for this start ("" when the caller
	// has none). The hc backend launches that exact path and runs no PATH
	// lookup of its own: a second lookup could open another assistant than
	// the one the caller resolved. A relative value is refused with
	// FailureCommand before any terminal exists. Once the path is no longer
	// a usable executable the backend refuses with FailureUnavailable and
	// never falls back to a PATH lookup. Empty keeps the existing lookup.
	// The herdr backend ignores it.
	ResolvedExecutable string

	// WorkerJail, when non-nil, additionally asks the native backend to run
	// the assistant inside the verified ai-jail PTY proxy, between the
	// supervisor and the assistant, so the final exec order is login shell ->
	// env filter -> supervisor -> jail -> assistant. It is opt-in only: with
	// a nil field the backend never looks up the jail executable and the
	// launch is exactly the path above. The backend admits it only for a
	// managed native macOS Claude worker on the plain supervisor and refuses
	// every unsupported, unavailable or malformed case before the terminal
	// exists, with a fixed message. The caller owns the directories named
	// here; the backend never creates them. A caller that must relaunch or
	// reopen this worker carries the spec, so the opt-in never silently
	// degrades to the unjailed path.
	WorkerJail *WorkerJailLaunch
}

// WorkerJailLaunch carries only what the native backend needs to assemble
// the jail wrapper for one worker: the two directories the worker writes
// that the worktree itself does not cover, plus any declared read-only
// paths inside the worktree. The worktree is the launch Cwd; the assistant
// binary and the Git metadata mappings are derived from the launch itself.
// Both paths are absolute directories the caller prepared; private means no
// other worker or shared registry writes there.
type WorkerJailLaunch struct {
	// SessionDir is the worker's private harness/session directory: the
	// prearranged Claude session directory (handed to the worker as
	// CLAUDE_CONFIG_DIR by the backend) and nothing else's store.
	SessionDir string
	// ReportDir is the worker's own report directory, never a shared or
	// another worker's report tree.
	ReportDir string
	// ReadOnlyPaths are absolute paths of existing regular files or
	// directories strictly inside the launch Cwd that the jail maps
	// read-only over the writable worktree (SOH-623 stage b). The backend
	// canonicalizes and admits each one at launch; anything else refuses
	// the launch. Empty leaves the jail argv unchanged.
	ReadOnlyPaths []string
}

// WorkerExitLaunch names the short owned directory that an already prepared
// workerexit session allocated. The backend validates it and never creates or
// adopts a root itself.
type WorkerExitLaunch struct {
	Root string
	// Adapter names the private runtime the supervisor child should run
	// instead of the assistant CLI directly. Empty keeps the generic path.
	Adapter string
}

// StartupDialogAction directs readiness polling after a dialog observation.
type StartupDialogAction uint8

const (
	StartupDialogContinue StartupDialogAction = iota
	StartupDialogHandled
	StartupDialogBlocked
)

// ConfiguredLaunchPreflight is optional and leaves existing method sets intact.
// Callers must invoke it before placement, adoption, shell clearing, report
// retirement or reopen release. Success reserves no authority: Start repeats
// validation and the capability probe. Empty profile and overrides are inert.
// Name and PaneID may be empty before allocation; provided identifiers and all
// other known inputs are validated without inventing replacements. Start still
// requires actual nonempty identifiers and validates the complete bound frame;
// preflight cannot guarantee future identifiers, metadata size or native state.
// Configured replies require Valid and Err checks even when native status is 0.
type ConfiguredLaunchPreflight interface {
	PreflightConfiguredStart(context.Context, Start, Call) Reply[bool]
}

// ConfiguredLaunchReuse optionally observes an existing worker's native profile
// before rename, role/report changes or ready emission. Start must describe the
// complete expected request, including the actual current Name and PaneID.
// Success requires Valid, nil Err and true Value; native exit 0 alone is not
// qualification. Observation reserves no identity and applies no new overrides
// to the running process; ordinary reuse compatibility checks still apply.
type ConfiguredLaunchReuse interface {
	PreflightConfiguredReuse(context.Context, Start, Call) Reply[bool]
}

// CallerCheck is the outcome of the caller-pane check: whether this process
// actually runs in the pane the caller claims. State is "verified",
// "mismatch", or "unknown".
type CallerCheck struct {
	State    string
	Pane     string
	ShellPID int
	Reason   string // short

	// Session, PaneSession and ShownIn describe a mismatch for the refusal
	// text (DJA-406). Session is this process's Claude Code session
	// (CLAUDE_CODE_SESSION_ID), PaneSession the one herdr reports for the
	// claimed pane, ShownIn the single other pane that shows this process's
	// session. Each is "" when it is not known or not valid.
	Session     string
	PaneSession string
	ShownIn     string
	// CodexSession is diagnostic only for a shared Codex executor mismatch;
	// ShownIn then names the unique other pane with that Codex session.
	CodexSession string
}

// View is one pane or tab as a backend reports it. Raw keeps the backend's
// original object for callers that need fields beyond the projection.
type View struct {
	ID          string
	PaneID      string
	TabID       string
	WorkspaceID string
	Label       string
	RootPane    string
	Revision    int
	Raw         json.RawMessage
}

// TabFields is the parsed identity of a tab (its label and root pane),
// kept whatever the exit status: a failed tab get can still print a tab
// with a root pane, and the caller may want it.
type TabFields struct {
	Label string
	Root  string
}

// Open describes how a window split or tab is created.
type Open struct {
	Anchor      string
	Direction   string
	Cwd         string
	WorkspaceID string
	Label       string
	Ratio       *string
	NoFocus     bool
	Env         map[string]string
}

// Move describes a pane move.
type Move struct {
	Pane       string
	Tab        string
	Split      string
	TargetPane string
	Ratio      string
	Label      string
	NewTab     bool
	NoFocus    bool
}

// Focus selects a focus target: an agent by Target, or a pane by Direction
// and PaneID.
type Focus struct {
	Target    Target
	TabID     string
	PaneID    string
	Direction string
}

// Transport is the reusable runtime surface over a backend's terminals:
// identity, roster, per-terminal input and reads, and close. The stage-1
// Herdr backend is the only implementation. A method is present only when an
// existing adapter function backs it; operations without one (a terminal
// wait) join the contracts in the slice that moves their caller.
type Transport interface {
	// Caller returns the identity claimed from the inherited environment.
	// It is pure and never queries a server.
	Caller() Caller
	// Current resolves the calling pane's actual identity from the backend,
	// distinct from the inherited claim.
	Current(ctx context.Context, call Call) Reply[Caller]
	// CheckCaller verifies the calling process runs in the claimed pane.
	CheckCaller(ctx context.Context, call Call) Reply[CallerCheck]
	// List returns the registered terminals (agents). Scope.All lists every
	// live local terminal of the machine without resolving the caller and
	// projects the additive record metadata (WorkspaceID, ProgramHints,
	// Cwd, Msg) where the source reports it; with All false the backend
	// keeps its caller-scoped listing.
	List(ctx context.Context, scope Scope, call Call) Reply[[]Terminal]
	// Get reads one terminal's state.
	Get(ctx context.Context, target Target, call Call) Reply[Terminal]
	// Send submits a prompt to a terminal and returns the merged output.
	// The hc backend pastes and submits through `hc send` and returns the
	// raw SendResult record (its turn and started carry the arrival proof)
	// instead of merged output; a worker that sits on a person's prompt is
	// FailureBlocked and a non-idle worker (without Send.Queue) is
	// FailureBusy.
	Send(ctx context.Context, target Target, send Send, call Call) Reply[string]
	// Keys sends raw keys; pane selects the pane channel, otherwise the
	// agent channel.
	Keys(ctx context.Context, target Target, keys string, pane bool, call Call) Reply[bool]
	// Read returns a terminal's screen, or a pane's screen when Read.Pane.
	Read(ctx context.Context, target Target, read Read, call Call) Reply[string]
	// Close closes a terminal's pane.
	Close(ctx context.Context, target Target, call Call) Reply[bool]
}

// Window is a backend's presentation/workspace capability: panes, tabs,
// layout, focus, titles, and notifications. It is optional; a backend without
// a window reports a nil Window rather than coupling the runtime to one.
type Window interface {
	// Layout returns the raw layout for the current pane, or for pane.
	Layout(ctx context.Context, pane string, call Call) Reply[json.RawMessage]
	// ListPanes lists panes, scoped as Scope selects.
	ListPanes(ctx context.Context, scope Scope, call Call) Reply[[]View]
	// ListTabs lists the tabs of a workspace.
	ListTabs(ctx context.Context, workspace string, call Call) Reply[[]View]
	// Tab reads one tab's label and root pane.
	Tab(ctx context.Context, tab string, call Call) Reply[View]
	// CreateTab creates a tab and reports it.
	CreateTab(ctx context.Context, open Open, call Call) Reply[View]
	// RenameTab renames a tab.
	RenameTab(ctx context.Context, tab, label string, call Call) Reply[bool]
	// Split splits a pane and reports the new pane.
	Split(ctx context.Context, open Open, call Call) Reply[View]
	// Move moves a pane and reports where it landed.
	Move(ctx context.Context, move Move, call Call) Reply[View]
	// Focus focuses an agent, or a pane by direction.
	Focus(ctx context.Context, focus Focus, call Call) Reply[bool]
	// Title sets or clears (nil) a pane's title.
	Title(ctx context.Context, pane string, title *string, call Call) Reply[bool]
	// Notify shows a system notification. The stage-1 backend plays the
	// fixed "done" sound; an explicit sound parameter is a later slice.
	Notify(ctx context.Context, title, body string, call Call) Reply[bool]
}

// LegacyTransport holds operations with no equivalent in a second backend.
// Stage 1 exposes the process-info read, the exact rename contract, the raw
// agent existence check, the raw one-attempt knowledge probe, the raw agent
// read with caller-owned exit handling, the raw agent list with the
// projection-free objects, the raw one-attempt agent get with caller-owned
// fail-open handling, the raw pane current and pane get reads with
// caller-owned exit and body handling, the local session-transcript path
// resolutions (one agent get plus a local file), the local transcript
// compact-boundary and user-marker counts, the raw job workspace and pane
// steps with the job's round-up timeout and caller-owned parsing, and the
// raw peer agent steps (the machine-prefixed agent get, the agent wait, the
// waiting and bare agent prompts, the agent read with a source and an
// optional line count, the agent send-keys) plus the raw session snapshot
// and machine list with the caller's context, timeout and parsing, the raw
// doctor version, status-server and skill reads (no deadline when the call
// names none), and the raw herdr plugin-management steps (the plugin list,
// the ref-bounded install, the config-dir, the verb-bounded remove, and the
// server config reload) with the caller's bounded timeout and parsing.
type LegacyTransport interface {
	// ProcessInfo returns the raw process info a backend reports for a pane.
	ProcessInfo(ctx context.Context, target Target, call Call) Reply[json.RawMessage]
	// Rename renames the agent the backend resolves for the target's id with
	// its exact rename call, and reports whether it succeeded. The raw
	// process result stays on the reply for callers that parse its error
	// output.
	Rename(ctx context.Context, target Target, name string, call Call) Reply[bool]
	// AgentGetOK is the raw one-attempt existence check: one agent get on
	// the target's id, Value true only when the call is not a lookup
	// failure and exits 0. It never retries and does not parse the body,
	// so an exit-0 answer without an agent_status still reports true.
	AgentGetOK(ctx context.Context, target Target, call Call) Reply[bool]
	// AgentGetKnown is the raw one-attempt knowledge check for a target on
	// its own machine (the machine prefix the target names): one agent get,
	// Value true only when the call exits 0 and its body carries a
	// non-empty string agent_status. A timeout, a lookup failure and every
	// failed call report false with the cause; an exit-0 body without a
	// usable agent_status is a well-formed observation of false, not an
	// error.
	AgentGetKnown(ctx context.Context, target Target, call Call) Reply[bool]
	// AgentReadRaw runs the exact `agent read <id> --source <source>
	// --lines <lines>` call once and returns the raw process result (Value
	// carries the stdout) so the caller keeps its own fallback output and
	// exit-code handling.
	AgentReadRaw(ctx context.Context, target Target, source, lines string, call Call) Reply[string]
	// AgentListRaw runs `agent list` once with the call's timeout and returns
	// the raw agent objects the adapter parses (one JSON value per agent),
	// so callers that read fields beyond the terminal projection keep them.
	// The adapter's die-on-failure behavior happens inside the wrapped call,
	// exactly as the caller's recover used to catch it.
	AgentListRaw(ctx context.Context, call Call) Reply[[]json.RawMessage]
	// AgentGetRaw runs one `agent get <id>` with the call's timeout and
	// returns the raw process result (Value carries the stdout, possibly
	// empty) so the caller keeps its own fail-open and body-parsing
	// handling. It never retries and does not parse the body.
	AgentGetRaw(ctx context.Context, target Target, call Call) Reply[string]
	// TabGetRaw runs one `tab get <tab>` with the call's timeout and
	// returns the parsed tab fields (label and root pane) whatever the exit
	// status — a failed call can still print a tab with a root pane — with
	// the raw process result so the caller keeps its own exit-status
	// judgment. It never retries and, unlike Tab, keeps the parsed fields
	// on the Value alongside Err.
	TabGetRaw(ctx context.Context, tab string, call Call) Reply[TabFields]
	// PaneCurrentRaw runs `pane current --current` once with the call's
	// timeout and returns the raw process result (Value carries the stdout)
	// so the caller keeps its own exit-status handling. It never retries and
	// does not parse the body.
	PaneCurrentRaw(ctx context.Context, call Call) Reply[string]
	// PaneGetRaw runs one `pane get <id>` with the call's timeout and
	// returns the raw process result (Value carries the stdout, possibly
	// empty) so the caller keeps its own exit-status and body-parsing
	// handling. It never retries and does not parse the body.
	PaneGetRaw(ctx context.Context, target Target, call Call) Reply[string]
	// ClaudeTranscriptPath resolves the Claude Code session transcript path
	// the target's agent get reports (one agent get, the backend's fixed
	// timeout, the backend's path derivation), Value "" when any data is
	// missing.
	ClaudeTranscriptPath(ctx context.Context, target Target) Reply[string]
	// PiSessionPath resolves the pi session file path the target's agent
	// get reports (one agent get, the backend's fixed timeout, the
	// backend's path derivation), Value "" when any data is missing. The
	// backend's call takes no per-call context, so ctx is not forwarded.
	PiSessionPath(ctx context.Context, target Target) Reply[string]
	// CopilotSessionPath resolves the GitHub Copilot CLI session events
	// file path the target's agent get reports (one agent get, the
	// backend's fixed timeout, the backend's path derivation, the call's
	// context), Value "" when any data is missing.
	CopilotSessionPath(ctx context.Context, target Target) Reply[string]
	// CopilotReceiptProbe re-resolves the target's recorded GitHub Copilot
	// session and counts, in one pass over one bounded local read (one agent
	// get, the backend's fixed timeout, the call's context), the user
	// receipts whose record carries the given locators and attempt token.
	// Value is negative when no bounded window can be proved — the session
	// does not resolve, the file is oversized, unreadable, or its header
	// does not self-attest the resolved session — so a negative value means
	// "no arrival proof", never a zero, and the caller keeps the
	// screen-based fallback.
	CopilotReceiptProbe(ctx context.Context, target Target, marker, secondMarker, token string) Reply[int]
	// WorkspaceCreateRaw runs one `workspace create --cwd <cwd> --label
	// <label> [--env KEY=VALUE ...] --no-focus` with the --env pairs sorted
	// by key, the call's timeout rounded up to whole milliseconds (an
	// explicit zero keeps "no deadline"), and returns the raw process result
	// (Value carries the stdout) so the caller keeps its own exit-status and
	// body-parsing handling. It never retries, does not parse the body, and
	// fails exactly when the job's one-step run fails: a not-found binary,
	// a timeout, a nil status or a non-zero status.
	WorkspaceCreateRaw(ctx context.Context, cwd, label string, env map[string]string, call Call) Reply[string]
	// WorkspaceCloseRaw runs one `workspace close <id>` with the call's
	// timeout rounded up to whole milliseconds (an explicit zero keeps "no
	// deadline") and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status handling. It never
	// retries, does not parse the body, and fails exactly when the job's
	// one-step run fails: a not-found binary, a timeout, a nil status or a
	// non-zero status.
	WorkspaceCloseRaw(ctx context.Context, id string, call Call) Reply[string]
	// WorkspaceListRaw runs one `workspace list` with the call's timeout
	// rounded up to whole milliseconds (an explicit zero keeps "no
	// deadline") and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status and body-parsing
	// handling. It never retries, does not parse the body, and fails exactly
	// when the job's one-step run fails: a not-found binary, a timeout, a
	// nil status or a non-zero status.
	WorkspaceListRaw(ctx context.Context, call Call) Reply[string]
	// PaneListRaw runs one `pane list --workspace <id>` with the call's
	// timeout rounded up to whole milliseconds (an explicit zero keeps "no
	// deadline") and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status and body-parsing
	// handling. It never retries, does not parse the body, and fails exactly
	// when the job's one-step run fails: a not-found binary, a timeout, a
	// nil status or a non-zero status.
	PaneListRaw(ctx context.Context, workspaceID string, call Call) Reply[string]
	// PaneRunRaw runs one `pane run <pane> <argv...>` with the call's
	// timeout rounded up to whole milliseconds (an explicit zero keeps "no
	// deadline") and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status handling. It never
	// retries, does not parse the body, and fails exactly when the job's
	// one-step run fails: a not-found binary, a timeout, a nil status or a
	// non-zero status.
	PaneRunRaw(ctx context.Context, paneID string, argv []string, call Call) Reply[string]
	// AgentGetMachineRaw runs one `agent get <id>` with the machine prefix
	// the target's machine names (no prefix when the machine is empty or
	// local) and the call's timeout, and returns the raw process result
	// (Value carries the stdout, possibly empty) so the caller keeps its own
	// fail-open, timeout and body-parsing handling. It never retries and
	// does not parse the body.
	AgentGetMachineRaw(ctx context.Context, target Target, call Call) Reply[string]
	// AgentWaitRaw runs one `agent wait <id> --until idle --until done
	// --timeout <timeoutMS>` with the machine prefix the target's machine
	// names and the call's timeout as the process timeout, and returns the
	// raw process result (Value carries the stdout) so the caller keeps its
	// own TimedOut, structured-error and exit-status handling. timeoutMS is
	// the logical wait bound rendered into the argv; the process timeout is
	// the call's, which the caller sums. It never retries and does not parse
	// the body.
	AgentWaitRaw(ctx context.Context, target Target, timeoutMS int, call Call) Reply[string]
	// AgentPromptWaitRaw runs one `agent prompt <id> <body> --wait --until
	// working --until blocked --until idle --until done --timeout
	// <timeoutMS>` with the machine prefix the target's machine names, the
	// call's timeout as the process timeout, and merged output (the raw
	// result's stdout holds the merged stream), and returns the raw process
	// result (Value carries the stdout) so the caller keeps its own TimedOut,
	// structured-error and exit-status handling. timeoutMS is the logical
	// wait bound rendered into the argv; the process timeout is the call's,
	// which the caller sums. It never retries and does not parse the body.
	AgentPromptWaitRaw(ctx context.Context, target Target, body string, timeoutMS int, call Call) Reply[string]
	// AgentPromptRaw runs one bare `agent prompt <id> <body>` (no wait
	// flags) with the machine prefix the target's machine names and the
	// call's timeout, and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status, timeout and
	// structured-error handling. It never retries and does not parse the
	// body.
	AgentPromptRaw(ctx context.Context, target Target, body string, call Call) Reply[string]
	// AgentReadSourceRaw runs one `agent read <id> --source <source>` with
	// the machine prefix the target's machine names, an optional `--lines
	// <n>` when lines is non-nil, and the call's timeout, and returns the
	// raw process result (Value carries the stdout) so the caller keeps its
	// own fallback and exit-status handling. It never retries and does not
	// parse the body.
	AgentReadSourceRaw(ctx context.Context, target Target, source string, lines *int, call Call) Reply[string]
	// AgentSendKeysRaw runs one `agent send-keys <id> <key>` with the machine
	// prefix the target's machine names and the call's timeout, and returns
	// the raw process result: Value is true only when the call is not a
	// lookup failure and exits 0, and the raw result stays on the reply for
	// the caller's own exit-status judgment. It never retries and does not
	// parse the output.
	AgentSendKeysRaw(ctx context.Context, target Target, key string, call Call) Reply[bool]
	// SnapshotRaw runs one `api snapshot` with the machine prefix the
	// target's machine names and the call's timeout, and returns the raw
	// process result (Value carries the stdout) so the caller keeps its own
	// exit-status and body-parsing handling. The per-call context bounds the
	// run. It never retries and does not parse the body.
	SnapshotRaw(ctx context.Context, target Target, call Call) Reply[string]
	// MachineListRaw runs one `machine list --json` with the call's timeout
	// and returns the raw process result (Value carries the stdout) so the
	// caller keeps its own exit-status and body-parsing handling. The
	// per-call context bounds the run. It never retries and does not parse
	// the body.
	MachineListRaw(ctx context.Context, call Call) Reply[string]
	// VersionRaw runs one `--version` with no deadline (the doctor's legacy
	// contract: a zero or negative call timeout keeps the unbounded run) and
	// returns the raw process result (Value carries the stdout) so the
	// caller keeps its own exit-status and output handling. It never
	// retries and does not parse the body.
	VersionRaw(ctx context.Context, call Call) Reply[string]
	// StatusServerRaw runs one `status server` with no deadline (a zero or
	// negative call timeout keeps the unbounded run, the doctor's legacy
	// contract) and returns the raw process result (Value carries the
	// stdout) so the caller keeps its own exit-status and version parsing.
	// It never retries and does not parse the body.
	StatusServerRaw(ctx context.Context, call Call) Reply[string]
	// SkillRaw runs one `--skill` with no deadline (a zero or negative call
	// timeout keeps the unbounded run, the doctor's legacy contract) and
	// returns the raw process result (Value carries the stdout) so the
	// caller keeps its own exit-status and file comparison. It never
	// retries and does not parse the body.
	SkillRaw(ctx context.Context, call Call) Reply[string]
	// PluginListRaw runs one `plugin list --json` with the call's timeout
	// (a zero or negative one keeps no deadline) and returns the raw process
	// result (Value carries the stdout) so the caller keeps its own
	// exit-status and list parsing. It never retries and does not parse the
	// body.
	PluginListRaw(ctx context.Context, call Call) Reply[string]
	// PluginInstallRefRaw runs one `plugin install djalmajr/soho/plugin
	// --ref <ref> --yes` with the call's timeout (a zero or negative one
	// keeps no deadline) and returns the raw process result (Value carries
	// the stdout) so the caller keeps its own exit-status handling. It
	// never retries and does not parse the body.
	PluginInstallRefRaw(ctx context.Context, ref string, call Call) Reply[string]
	// PluginConfigDirRaw runs one `plugin config-dir <pluginID>` with the
	// call's timeout (a zero or negative one keeps no deadline) and returns
	// the raw process result (Value carries the stdout) so the caller keeps
	// its own exit-status and dir parsing. It never retries and does not
	// parse the body.
	PluginConfigDirRaw(ctx context.Context, pluginID string, call Call) Reply[string]
	// PluginRemoveRaw runs one `plugin <verb> <pluginID>` (verb is the
	// caller's uninstall/unlink choice) with the call's timeout (a zero or
	// negative one keeps no deadline) and returns the raw process result
	// (Value carries the stdout) so the caller keeps its own exit-status
	// handling. It never retries and does not parse the body.
	PluginRemoveRaw(ctx context.Context, verb, pluginID string, call Call) Reply[string]
	// ServerReloadConfigRaw runs one `server reload-config` with the call's
	// timeout (a zero or negative one keeps no deadline) and returns the raw
	// process result (Value carries the stdout) so the caller keeps its own
	// exit-status handling. It never retries and does not parse the body.
	ServerReloadConfigRaw(ctx context.Context, call Call) Reply[string]
}

// Runtime is the second runtime capability: the operations whose caller
// slices are landing, kept apart from Transport so the stage-1 method set
// (and the consumers and test fakes pinned to it) stay stable. The Herdr
// backend implements it; a second backend may report an unsupported failure
// before acting.
type Runtime interface {
	// Start starts an agent of the request's kind in its pane with its
	// timeout and optional args, and returns the merged output the backend
	// captured, so the caller can read the backend's start markers from it.
	// The herdr backend's Value is that merged output; the hc backend
	// returns the new terminal's address (t7) on success, and also carries
	// it on the readiness failures (blocked, exited, timeout) once the
	// terminal exists, so the caller can close the terminal the start left.
	// Explicit Herdr profiles/overrides instead use private configured stdin
	// and return only a fixed success marker. Callers must check Valid and Err,
	// including native exit 0 with a malformed or unready configured result.
	Start(ctx context.Context, start Start, call Call) Reply[string]
	// CallerAgentName returns the agent that hosts the caller's claimed
	// pane, read with one agent get on that pane; a pane without a readable
	// agent is a failure with an empty value.
	CallerAgentName(ctx context.Context, call Call) Reply[string]
	// SendText sends raw text to the pane the target names, without
	// submitting, and reports whether the send succeeded.
	SendText(ctx context.Context, target Target, text string, call Call) Reply[bool]
	// GetGone reports whether the pane the target names is already gone: the
	// pane get fails with the pane-not-found code. A present pane, or a
	// failure for another reason, reports false.
	GetGone(ctx context.Context, target Target, call Call) Reply[bool]
}

// Waker is the optional wake capability (DJA-605 stage 2c): block until the
// named terminal has news — its turn ends, it blocks, it errors, it exits —
// or the bound checks in. Only a backend whose CLI can block on one terminal
// implements it; the herdr backend does not. Callers type-assert their
// Transport to it (svc.Runtime.(transport.Waker)) and fall back to a fixed
// sleep when the assertion fails, so a backend without the capability costs
// nothing.
type Waker interface {
	// Wake blocks on the target's news, bounded to max, and returns the wake
	// reason the backend reports for the news, or "" when the bound expired
	// with no news. A wake that finds no news is not an error: the bound
	// check-in is the expected quiet outcome.
	Wake(ctx context.Context, target Target, max time.Duration, call Call) Reply[string]
}

// CoreDeparture is the raw record the managed Pi close needs. It is kept out
// of Terminal so Get's state word and the general Close semantics stay as
// they are: a missing exact record is Present false, and a normal exit is a
// finished record with reason exited, exit code 0 and no signal.
type CoreDeparture struct {
	Present bool
	// Address is the address observed on the record itself. Departure
	// refuses a record whose address is not exactly the requested one.
	Address string
	State   string
	Reason  string
	// ExitCode is nil unless the record carries a JSON number. A string,
	// an absent field and a malformed value are all nil, never zero.
	ExitCode *int
	// SignalKind is "null" only when the record has an explicit JSON null.
	// "missing", "string", "number" and "other" are distinct refusals.
	SignalKind  string
	SignalValue string
	// Argv is the record's own argument vector. A managed launch is
	// recognized only by its generated asset argument at the exact address.
	Argv []string
	// Name, Parent, Cwd and WorkspaceID are the record's own identity labels.
	// CreatedMS is the exact numeric creation timestamp; zero means the
	// record did not carry one. PID is the record's authoritative top-level
	// process ID. All are part of CoreRecordID.
	Name        string
	Parent      string
	Cwd         string
	WorkspaceID string
	PID         int64
	CreatedMS   int64
	// ArgvDigest is a SHA-256 of the raw argv, so a binding can carry the
	// argv identity without storing prompt-bearing argument text.
	ArgvDigest string
}

// CoreRecordID is the immutable identity of one Core terminal record. It is
// read from the same typed record projection for live and finished states and
// is the only basis for deciding that a later record is the same launch.
type CoreRecordID struct {
	Address    string `json:"address"`
	Name       string `json:"name"`
	Parent     string `json:"parent"`
	Workspace  string `json:"workspace"`
	ArgvDigest string `json:"argv_digest"`
	PID        int64  `json:"pid"`
	CreatedMS  int64  `json:"created_ms"`
}

// ImmutableID projects the identity fields that must not change between the
// prepared launch, the cooperative request, the finished record and the final
// read before removal. A zero CreatedMS or PID never matches a qualified ID.
func (d CoreDeparture) ImmutableID() CoreRecordID {
	return CoreRecordID{
		Address: d.Address, Name: d.Name, Parent: d.Parent,
		Workspace: d.WorkspaceID, ArgvDigest: d.ArgvDigest,
		PID: d.PID, CreatedMS: d.CreatedMS,
	}
}

// Matches reports whether two immutable identities are exactly the same.
func (id CoreRecordID) Matches(other CoreRecordID) bool {
	return id == other && id.PID > 0 && id.CreatedMS > 0 && id.Address != ""
}

// Qualified reports whether an identity carries the exact numeric fields the
// managed close requires before it can authorize any action.
func (id CoreRecordID) Qualified() bool {
	return id.Address != "" && id.PID > 0 && id.CreatedMS > 0
}

// Finished reports an existing record in Core's finished state. It does not
// claim a normal exit: the typed predicate below is the only authority for a
// managed remove.
func (d CoreDeparture) Finished() bool {
	return d.Present && d.State == "finished"
}

// NormalExit is the only departure the managed path may act on before a
// remove: the exact record, finished, reason exited, a numeric zero exit code
// and an explicitly null signal. Missing, numeric, string and malformed
// signals cannot satisfy it.
func (d CoreDeparture) NormalExit() bool {
	return d.Present && d.Address != "" && d.State == "finished" &&
		d.Reason == "exited" && d.ExitCode != nil && *d.ExitCode == 0 &&
		d.SignalKind == "null"
}

// CooperativeExit reports an observed, typed cooperative close: the exact
// finished record must name reason "exited", carry the expected numeric exit
// code and an explicit null signal. A string, a missing signal or a different
// code is not an authenticated cooperative outcome.
func (d CoreDeparture) CooperativeExit(code int) bool {
	return d.Present && d.State == "finished" && d.Reason == "exited" &&
		d.ExitCode != nil && *d.ExitCode == code && d.SignalKind == "null"
}

// SignalDisplay names the observed signal for a diagnostic without treating
// any non-null kind as a normal departure.
func (d CoreDeparture) SignalDisplay() string {
	if d.SignalKind == "string" {
		return fmt.Sprintf("string %q", d.SignalValue)
	}
	if d.SignalKind == "" {
		return "missing"
	}
	return d.SignalKind
}

// ManagedCore is the optional Core capability for the Pi graceful-close
// path. It is implemented only by the native Core backend; other backends
// simply do not expose it, and the managed path reports that as unproven
// rather than falling through to a destructive close.
type ManagedCore interface {
	// Departure reads the raw record of the exact target address. A missing
	// record is a valid reply with Present false, not an error.
	Departure(ctx context.Context, target Target, call Call) Reply[CoreDeparture]
	// RemoveOnly removes the record of an already finished terminal without
	// killing it. Value false means the exact record was already gone; a
	// record that is not finished is a failure, never a removal.
	RemoveOnly(ctx context.Context, target Target, call Call) Reply[bool]
}

// ValidTerminalName reports whether name satisfies the native terminal name
// rule: 1-32 characters of a-z 0-9 - _. The hc backend enforces it on every
// start, and callers that derive a terminal name check it with this function,
// so the rule has one definition.
func ValidTerminalName(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// ChildRun is one program run as a child terminal of the caller: not an
// agent, so it has no kind, no readiness poll and no roster row. The child
// carries the caller's soho session label, so it reads the same roster and
// state.
type ChildRun struct {
	// Name is the child's terminal name; it must satisfy ValidTerminalName.
	Name string
	// Program and Args are the child's argv.
	Program string
	Args    []string
	// Cwd is the child's working directory.
	Cwd string
	// Env are the explicit environment entries for the child, merged into
	// its environment alongside the backend's mandatory entries by the
	// backend that supports them. Nil or empty changes nothing. Never the
	// caller's whole environment.
	Env map[string]string
	// NotifyCaller makes the backend type a note into the caller's terminal
	// when the child exits, which is what wakes an orchestrator whose turn
	// has ended.
	NotifyCaller bool
	// OutliveCaller lets the child keep running after the caller's program
	// ended; false ends it with the caller.
	OutliveCaller bool
	// StateDir, when non-empty, is the caller's resolved state root, handed
	// to the child as SOHO_STATE_DIR: absolute, without NUL, CR or LF.
	// Empty adds nothing, and the child resolves its own root.
	StateDir string
	// QueueTask, when above zero, is the number of the task that the child
	// works for, handed to it as SOHO_QUEUE_TASK. It is a field and not an
	// Env entry, because a backend refuses the reserved names there.
	QueueTask int64
}

// ChildRunner is the optional capability to run a program as a child
// terminal of the caller and to clean up the finished record of such a
// child. Only a backend with native terminals implements it; the herdr
// backend does not. Callers type-assert their Runtime to it and refuse the
// request when the assertion fails. It is kept apart from Runtime so the
// consumers and test fakes pinned to that method set stay stable.
type ChildRunner interface {
	// RunChild starts the child and returns at once with its address in
	// Value, without waiting for it or probing it. A name that is already
	// taken is FailureConflict; a run whose outcome is unknown is
	// FailureRunOutcomeUnknown.
	RunChild(ctx context.Context, run ChildRun, call Call) Reply[string]
	// RemoveFinishedChild removes the record of the finished terminal that
	// has exactly this name and whose parent is the caller. Value is true
	// when a record was removed, and false, without an error, when there is
	// none: no such terminal, a live one, or one of another parent.
	RemoveFinishedChild(ctx context.Context, name string, call Call) Reply[bool]
}

// WorkerExec is the optional capability to run one program in the execution
// context of the worker a spawn is preparing: the context whose environment,
// profile and working directory the worker's own agent process will run under.
// A program that reads its environment or asks a CLI for its own configuration
// therefore answers for the worker, not for the caller. Callers type-assert
// their backend to it, and a backend that does not implement it cannot confirm
// that context: the caller keeps its result inconclusive.
//
// Each backend owns how it reaches its worker context and how it learns the
// program's outcome: a native core runs the program and reports its exit status
// and output directly, while a legacy pane run only reports that it wrote the
// command, so that backend passes Receipt to the program and reads the file the
// program publishes. Receipt bytes reach the caller unparsed.
type WorkerExec interface {
	// ExecWorker runs one program in the worker's execution context and
	// reports its outcome. A start that was refused or a run that failed
	// without producing an outcome is a failure. A program that ran and
	// exited non-zero is not a failure: its status is the answer.
	ExecWorker(ctx context.Context, req WorkerExecRequest, call Call) Reply[WorkerExecResult]
}

// WorkerExecRequest is one worker-context program run.
type WorkerExecRequest struct {
	// PaneID names the pane whose shell runs the program. Only the legacy
	// transport has panes; an hc backend ignores it and runs the program in
	// the core's context with Cwd.
	PaneID string
	// Cwd is the working directory the program runs in.
	Cwd string
	// Argv is the program and its arguments; Argv[0] is an absolute path.
	Argv []string
	// Receipt, when non-empty, is a path the program is told to publish its
	// outcome at, in a form the caller and the program agree on outside this
	// contract. A backend whose run cannot report an outcome hands the program
	// that path (appended to Argv is the backend's choice), waits for the file
	// within the call's timeout and returns its bytes; a backend that reports
	// the outcome itself ignores it.
	Receipt string
	// Env, when non-empty, holds environment entries the backend merges
	// over the worker-context environment the program runs in (SOH-860
	// F5): the resolved worker.env family a pre-spawn reader must see at
	// the same precedence the final start gives it — the base layer over
	// the inherited environment. Empty adds nothing; a backend whose run
	// has no environment channel of its own ignores it. Values never
	// reach a diagnostic.
	Env map[string]string
	// Timeout bounds the run, including a backend's wait for a Receipt.
	Timeout time.Duration
}

// WorkerExecResult is one worker-context program run as the backend saw it.
// Status and Stdout are the program's exit status and output when the backend
// could read them from its own run; Receipt holds the bytes of the file the
// program published when the backend had to read it instead. Both are
// reported: a caller that can judge one can ignore the other.
type WorkerExecResult struct {
	Status    *int
	Stdout    string
	Receipt   []byte
	TimedOut  bool
	NotFound  bool
	Truncated bool
}

// ManagedExitCore is the optional scoped removal capability for a managed
// cooperative close whose typed exit code is not the Pi normal zero. It is
// separate from ManagedCore so existing Pi consumers keep their narrow
// remove-only contract. A backend that does not implement it can never remove
// a cooperative non-zero departure.
type ManagedExitCore interface {
	// RemoveCooperative removes the record of an exact finished terminal
	// whose typed departure is either a normal zero exit or the expected
	// cooperative code with reason exited and an explicit null signal.
	RemoveCooperative(ctx context.Context, target Target, call Call, code int, id CoreRecordID) Reply[bool]
}

// Services is the set of capabilities a backend provides, built once per
// invocation. Window, Legacy or Terminal may be nil when a backend lacks
// them. There is no package singleton and no global active backend: a
// caller holds the Services it was given for this invocation.
type Services struct {
	Runtime  Transport
	Window   Window
	Legacy   LegacyTransport
	Terminal Runtime
}
