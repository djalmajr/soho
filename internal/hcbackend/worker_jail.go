package hcbackend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// The worker jail (SOH-560) is the opt-in write boundary for a managed
// native worker: the verified ai-jail PTY proxy becomes the supervisor's
// child, so the final exec order is login shell -> env filter -> supervisor
// -> jail -> assistant. The supervisor, the env filter and the login shell
// stay outside the jail; the assistant and its argv go inside it after a
// literal "--", element by element, never rewritten.
//
// Admission is narrow on purpose: native macOS, kind claude, the plain
// supervisor (no adapter), no launch profile. Every unsupported mode, every
// unavailable tool case and every malformed or ambiguous grant refuses with
// one fixed, value-free message before the terminal exists, so no assistant
// argv, path value or environment value crosses the refusal boundary. A nil
// spec never reaches any code in this file.
//
// Every granted path is checked and mapped at its physical coordinates: a
// caller may hand a usable platform alias (a /tmp-style symlinked root),
// but the jail resolves it once, up front, and grants only the resolved
// directory. The read-only Git allowance nests only the checkout's own
// metadata inside the writable worktree; on ai-jail 3.6.0 (receipt
// /private/tmp/s560gitguard.IeMcbo) that exact shape denies writes to the
// metadata while still allowing reads.

// jailExecutableName is the sandbox tool looked up through the same
// executable lookup as every other assistant here.
const jailExecutableName = "ai-jail"

const (
	// jailCapabilitiesMaxOutput bounds the probe's stdout capture.
	jailCapabilitiesMaxOutput = 64 << 10
	// jailCapabilitiesWaitDelay bounds the probe even when the tool exits
	// on cancellation but a kept-open grandchild still holds the stdout
	// pipe: after the context ends, exec force-closes the pipes this long
	// after the process is gone.
	jailCapabilitiesWaitDelay = 1 * time.Second
	// jailMetadataMaxBytes is the hard read bound for the Git pointer and
	// commondir files: a document larger than this is refused whole,
	// before any parsing.
	jailMetadataMaxBytes = 4096
	// jailMinimumMajor and jailMinimumMinor name the first ai-jail release
	// whose documented capabilities API and proxy flags this launch uses
	// (verified on 3.6.0).
	jailMinimumMajor = 3
	jailMinimumMinor = 6
	// jailSchemaVersion is the only capabilities schema understood here.
	jailSchemaVersion = 1
)

// jailCapabilitiesTimeout bounds the admission probe: the tool answers its
// own capability query from local data. A var so the bounded-pipe test can
// shorten it without weakening the production bound.
var jailCapabilitiesTimeout = 2 * time.Second

// jailFixedFlags are the proxy flags every jailed launch passes, in this
// exact order: clean policy state, no version-manager hooking, no preset
// that widens writes (worktree, agent-state), no status-bar redraw around
// the PTY, the terminal identity exchange passed through, and no network in
// this offline slice. No --exec, no harness presets, no blanket PTY grant.
var jailFixedFlags = []string{"--clean", "--no-mise", "--no-worktree", "--no-agent-state", "--no-status-bar", "--terminal-passthrough", "--no-network"}

// jailSessionEnvName is how the private session directory reaches the
// assistant: the existing child-environment mechanism, plus a name-only
// forward, so the value never travels on argv.
const jailSessionEnvName = "CLAUDE_CONFIG_DIR"

// jailForwardedEnvNames are the always-forwarded environment names, in this
// exact order: the two terminal identity names readiness needs and the
// private session directory. Core socket, registry and agent control
// markers are never forwarded. EnvDrop removes names outside the jail, so
// any overlap with a forwarded name is refused before the terminal exists:
// the value would be gone while the forward still names it.
var jailForwardedEnvNames = []string{"TERM_PROGRAM", "TERM_PROGRAM_VERSION", jailSessionEnvName}

// jailHooksOffEnvName is forwarded into the jail only when this launch
// carries a valid worker.hooks_off value (SOH-749): the native backend's
// outer `env SOHO_HOOKS_OFF=<value>` wrap sets the variable on the
// supervisor/jail process, outside the jail, and this name-only forward
// (like CLAUDE_CONFIG_DIR) carries it to the jailed assistant. Unset or
// invalid leaves the jail argv byte-identical.
const jailHooksOffEnvName = "SOHO_HOOKS_OFF"

// jailForwardedNames returns this launch's forwarded jail env names: the
// always-forwarded names, plus the hooks-off name when the launch's
// worker.hooks_off value is valid.
func jailForwardedNames(start transport.Start) []string {
	names := append([]string(nil), jailForwardedEnvNames...)
	if platform.HooksOffValueOk(start.HooksOff) {
		names = append(names, jailHooksOffEnvName)
	}
	return names
}

// jailUnsupported, jailExecutableUnavailable, jailUnavailable and
// jailLaunchInvalid are the fixed, value-free refusals. They name no path,
// kind, version or argument.
func jailUnsupported() *transport.Failure {
	return &transport.Failure{Kind: transport.FailureUnsupported, Message: "worker jail is unsupported for this launch"}
}

func jailExecutableUnavailable() *transport.Failure {
	return &transport.Failure{Kind: transport.FailureUnavailable, Message: "worker jail executable is unavailable"}
}

func jailUnavailable() *transport.Failure {
	return &transport.Failure{Kind: transport.FailureUnavailable, Message: "worker jail is unavailable"}
}

func jailLaunchInvalid() *transport.Failure {
	return &transport.Failure{Kind: transport.FailureCommand, Message: "worker jail launch is invalid"}
}

// jailCapabilitiesReport is the bounded view of `ai-jail capabilities
// --json`: the release line, the schema it speaks and the grant request
// kinds. The map and env kinds are the ones the jail launch assembles, so
// their presence is the admission check; anything else in the document is
// not this caller's concern.
type jailCapabilitiesReport struct {
	Version       string   `json:"version"`
	SchemaVersion int      `json:"schema_version"`
	RequestKinds  []string `json:"request_kinds"`
}

// runJailCapabilities is the seam the tests replace: it runs exactly
// `ai-jail capabilities --json` with a bounded timeout, a bounded capture
// and a bounded pipe drain after cancellation, and returns the raw
// document.
var runJailCapabilities = func(ctx context.Context, exe string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, jailCapabilitiesTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, "capabilities", "--json")
	cmd.WaitDelay = jailCapabilitiesWaitDelay
	capture := &jailBoundedBuffer{}
	cmd.Stdout = capture
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil || capture.tooLarge {
		return nil, errors.New("jail capabilities probe failed")
	}
	return capture.buf.Bytes(), nil
}

type jailBoundedBuffer struct {
	buf      bytes.Buffer
	tooLarge bool
}

func (b *jailBoundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > jailCapabilitiesMaxOutput {
		b.tooLarge = true
		return 0, errors.New("jail capabilities output too large")
	}
	return b.buf.Write(p)
}

// jailCapabilitiesAccepted reports whether the probe document is the
// documented capabilities API at the understood schema, from a release at
// or above the verified minimum, offering the grant kinds this launch uses.
func jailCapabilitiesAccepted(raw []byte) bool {
	var report jailCapabilitiesReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return false
	}
	if report.SchemaVersion != jailSchemaVersion || !jailVersionAtLeast(report.Version, jailMinimumMajor, jailMinimumMinor) {
		return false
	}
	kinds := map[string]bool{}
	for _, kind := range report.RequestKinds {
		kinds[kind] = true
	}
	return kinds["map"] && kinds["env"]
}

// jailVersionAtLeast parses "MAJOR.MINOR[.PATCH]" with an optional pre-release
// or build suffix. Anything unparseable is below the minimum.
func jailVersionAtLeast(version string, major, minor int) bool {
	if cut := strings.IndexAny(version, "-+"); cut >= 0 {
		version = version[:cut]
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return false
	}
	gotMajor, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	gotMinor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return gotMajor > major || (gotMajor == major && gotMinor >= minor)
}

// jailAdmitted is the admission result: the canonical jail program, the
// read-only mappings (the assistant's own directories first, then the Git
// metadata), the declared worktree read-only paths, the writable
// mappings, and the canonical launch and session directories.
type jailAdmitted struct {
	jailProgram string
	readOnly    []string
	writable    []string
	cwd         string
	session     string
	// worktreeReadOnly are the sorted canonical declared paths nested
	// read-only inside the writable worktree (SOH-623 stage b).
	worktreeReadOnly []string
}

// jailAdmit applies every gate and path rule of a jailed launch and is the
// single admission the final launch wrap and the read-only CLI preflight
// share, so both bind the same canonical paths. It creates and writes
// nothing. reportMayBePending serves the preflight alone: a report
// directory the caller has not staged yet is admitted at its resolved
// future coordinates; every other rule, including the ones on a report
// directory that already exists, binds exactly as in the launch.
func (b *backend) jailAdmit(ctx context.Context, start transport.Start, program string, cwd string, envOverrides map[string]string, reportMayBePending bool) (jailAdmitted, *transport.Failure) {
	var none jailAdmitted
	jail := start.WorkerJail
	if runtime.GOOS != "darwin" || start.Kind != "claude" || start.LaunchProfile != "" || start.WorkerExit == nil || start.WorkerExit.Adapter != "" {
		return none, jailUnsupported()
	}
	resolved, found := platform.FindExecutable(jailExecutableName, b.env, platform.Current())
	if !found {
		return none, jailExecutableUnavailable()
	}
	looked, err := b.absPath(resolved)
	if err != nil || !filepath.IsAbs(looked) {
		return none, jailExecutableUnavailable()
	}
	aiJail, ok := jailCanonicalFile(looked)
	if !ok {
		return none, jailExecutableUnavailable()
	}
	raw, err := runJailCapabilities(ctx, aiJail)
	if err != nil || !jailCapabilitiesAccepted(raw) {
		return none, jailUnavailable()
	}
	if !jailGrantSyntax(program) {
		return none, jailLaunchInvalid()
	}
	cProgram, ok := jailCanonicalFile(program)
	if !ok {
		return none, jailLaunchInvalid()
	}
	launcherDir, ok := jailCanonicalDir(filepath.Dir(program))
	if !ok {
		return none, jailLaunchInvalid()
	}
	// The launcher directory and the directory of the canonical binary are
	// both read-only mappings; they differ exactly when the launcher is a
	// symlink (the usual "claude" name pointing at a versioned binary).
	readOnly := []string{launcherDir}
	if binaryDir := filepath.Dir(cProgram); binaryDir != launcherDir {
		readOnly = append(readOnly, binaryDir)
	}

	// The worktree grant is the launch cwd; every granted path is checked
	// and later mapped at its physical coordinates, so a symlinked
	// ancestor can never select a mapping the caller did not grant.
	cCwd, ok := jailCanonicalDir(cwd)
	if !ok {
		return none, jailLaunchInvalid()
	}
	gitDirs, ok := jailGitMetadataDirs(cCwd)
	if !ok {
		return none, jailLaunchInvalid()
	}
	cSession, ok := jailCanonicalDir(jail.SessionDir)
	if !ok {
		return none, jailLaunchInvalid()
	}
	cReport, ok := jailCanonicalReportDir(jail.ReportDir, reportMayBePending)
	if !ok {
		return none, jailLaunchInvalid()
	}
	writable := []string{cCwd, cSession, cReport}
	// Two writable roots that nest (or alias each other) erase the
	// worktree/report/session boundary inside the jail: the outer scope
	// could rewrite the inner one. They must be pairwise disjoint.
	for i := range writable {
		for j := i + 1; j < len(writable); j++ {
			if writable[i] == writable[j] || jailPathContains(writable[i], writable[j]) || jailPathContains(writable[j], writable[i]) {
				return none, jailLaunchInvalid()
			}
		}
	}
	// A read-only scope that contains or equals a writable one is ambiguous
	// confinement; the verified shape nests only the worktree's own Git
	// metadata inside the writable worktree.
	for _, ro := range append(readOnly, gitDirs...) {
		for _, rw := range writable {
			if jailPathContains(ro, rw) || ro == rw {
				return none, jailLaunchInvalid()
			}
		}
	}
	// Read-only Git metadata contained in a writable private scope (or the
	// other way round) is the same ambiguity on the other side.
	for _, gitDir := range gitDirs {
		for _, rw := range []string{cSession, cReport} {
			if jailPathContains(gitDir, rw) || jailPathContains(rw, gitDir) || gitDir == rw {
				return none, jailLaunchInvalid()
			}
		}
	}
	// The shared registry keeps its own write boundary. The report grant is
	// the one worker-private directory inside it: its canonical coordinates
	// must be exactly <canonical registry>/reports/<agent>, so a symlinked
	// `reports` ancestor can never redirect the grant (or staging through
	// the same rules the preflight mirrors) outside the registry subtree.
	// The parent `reports` and the registry itself stay ungranted. Platform
	// aliases above the registry are resolved like everywhere else.
	//
	// The registry's own `briefs` directory is the one read-only mount a
	// jailed worker gets inside the registry: the composed brief the worker
	// is dispatched to read lives there at its existing flat path, and the
	// child reaches it only through this grant. It is mounted at exactly
	// <canonical registry>/briefs — a symlink at the component is refused
	// even when it resolves inside the registry, because the mount must
	// name the directory the registry itself owns — and it overlaps no
	// writable grant. Addresses, the socket and the registry root itself
	// stay outside the mapping, and no write grant is added for briefs.
	if start.RegistryDir != "" {
		cRegistry, ok := jailCanonicalDir(start.RegistryDir)
		if !ok {
			return none, jailLaunchInvalid()
		}
		agent := start.Agent
		if agent == "" {
			agent = start.Name
		}
		if agent == "" || agent == "." || agent == ".." || strings.ContainsAny(agent, "/\\\x00\r\n\t") ||
			cReport != filepath.Join(cRegistry, "reports", agent) {
			return none, jailLaunchInvalid()
		}
		if info, err := os.Lstat(filepath.Join(cRegistry, "reports")); err == nil &&
			(!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return none, jailLaunchInvalid()
		}
		for _, rw := range writable {
			if rw == cRegistry || jailPathContains(rw, cRegistry) {
				return none, jailLaunchInvalid()
			}
		}
		cBriefs, ok := jailCanonicalBriefDir(cRegistry, reportMayBePending)
		if !ok {
			return none, jailLaunchInvalid()
		}
		// The brief mount may not overlap a writable grant in either
		// direction: a writable scope inside briefs would let the worker
		// rewrite the briefs it is only allowed to read, and a brief scope
		// over a writable one would make the read-only mount ambiguous.
		for _, rw := range writable {
			if rw == cBriefs || jailPathContains(cBriefs, rw) || jailPathContains(rw, cBriefs) {
				return none, jailLaunchInvalid()
			}
		}
		readOnly = append(readOnly, cBriefs)
	}
	// Declared worktree read-only paths (SOH-623): canonical files or dirs
	// strictly inside the cwd, overlapping no Git metadata, session, report
	// or pre-existing read-only grant; anything else refuses the launch.
	worktreeReadOnly, ok := jailAdmitReadOnlyPaths(jail.ReadOnlyPaths, cCwd, gitDirs, cSession, cReport, readOnly)
	if !ok {
		return none, jailLaunchInvalid()
	}
	// Environment boundary: no forwarded name may be dropped outside the
	// jail, and the caller may not pre-empt the session directory with a
	// different value.
	dropped := map[string]bool{}
	for _, name := range start.EnvDrop {
		dropped[name] = true
	}
	for _, name := range jailForwardedNames(start) {
		if dropped[name] {
			return none, jailLaunchInvalid()
		}
	}
	if existing, present := envOverrides[jailSessionEnvName]; present && !jailSameDir(existing, cSession) {
		return none, jailLaunchInvalid()
	}
	admitted := jailAdmitted{jailProgram: aiJail, cwd: cCwd, session: cSession, writable: writable, worktreeReadOnly: worktreeReadOnly}
	admitted.readOnly = append(append(make([]string, 0, len(readOnly)+len(gitDirs)), readOnly...), gitDirs...)
	return admitted, nil
}

// wrapWorkerJail turns the resolved assistant launch into the jailed one and
// returns the jail program, argv, the canonical launch directory terminal.run
// must carry, and the child-environment map, or the one fixed refusal. The
// grant rules are jailAdmit's; this function only assembles the child
// environment and the argv from the admitted canonical mappings, so the
// preflight and the launch bind the same admission. It never creates a
// directory and never touches the filesystem outside stat and the Git
// metadata reads its grants are built from.
//
// The assistant element after "--" stays the launcher's resolved path (its
// basename is part of how the assistant identifies itself: the orchestrator's
// t170q receipt shows a versioned physical path behaving differently from
// the "claude" symlink). Grants, containment and the terminal.run cwd travel
// only in canonical coordinates.
func (b *backend) wrapWorkerJail(ctx context.Context, start transport.Start, program string, args []string, cwd string, envOverrides map[string]string) (string, []string, string, map[string]string, *transport.Failure) {
	admitted, failure := b.jailAdmit(ctx, start, program, cwd, envOverrides, false)
	if failure != nil {
		return "", nil, "", nil, failure
	}
	env := make(map[string]string, len(envOverrides)+1)
	for name, value := range envOverrides {
		env[name] = value
	}
	env[jailSessionEnvName] = admitted.session

	forwarded := jailForwardedNames(start)
	argv := make([]string, 0, len(jailFixedFlags)+2*len(admitted.readOnly)+2*len(admitted.worktreeReadOnly)+len(forwarded)+2+len(args))
	argv = append(argv, jailFixedFlags...)
	for _, ro := range admitted.readOnly {
		argv = append(argv, "--map", ro)
	}
	for i, rw := range admitted.writable {
		argv = append(argv, "--rw-map", rw)
		if i == 0 {
			for _, ro := range admitted.worktreeReadOnly {
				argv = append(argv, "--map", ro)
			}
		}
	}
	for _, name := range forwarded {
		argv = append(argv, "--env", name)
	}
	argv = append(argv, "--")
	argv = append(argv, program)
	argv = append(argv, args...)
	return admitted.jailProgram, argv, admitted.cwd, env, nil
}

// PreflightWorkerJail answers, read-only and with no terminal and no
// directory of its own, whether the exact jailed launch the caller is about
// to request is admissible: it binds the same admission the final launch
// applies, except that a report directory not yet staged is admitted at its
// resolved future coordinates. Admission is not a reservation: the final
// launch revalidates, and a caller that stages the report directory must
// revalidate after staging. The failure is one of this file's fixed,
// value-free refusals; a spec-free request is a caller error, refused as an
// invalid launch.
func PreflightWorkerJail(ctx context.Context, env platform.Env, program string, start transport.Start) *transport.Failure {
	if start.WorkerJail == nil {
		return jailLaunchInvalid()
	}
	b := &backend{env: env}
	_, failure := b.jailAdmit(ctx, start, program, start.Cwd, start.EnvOverrides, true)
	return failure
}

// jailCanonicalReportDir is jailCanonicalDir for the report grant. The
// pending mode serves the read-only preflight: a not-yet-staged directory
// that does not exist is admitted at the coordinates the staging will
// create, by resolving its nearest existing ancestor and appending the base
// name; anything that already stands at the path faces the launch's exact
// rules, so a file or a symlink is never adopted by either path.
func jailCanonicalReportDir(path string, pending bool) (string, bool) {
	if !jailGrantSyntax(path) {
		return "", false
	}
	if !pending {
		return jailCanonicalDir(path)
	}
	var missing []string
	for cur := path; ; {
		info, err := os.Lstat(cur)
		if err == nil {
			// The preflight answers with the staging outcome, and staging
			// never creates through, nor reuses, a symlink at the report
			// path itself: the worker's private report subtree is a real
			// directory the caller owns or nothing at all. Usable
			// platform aliases remain allowed on the ancestors.
			if len(missing) == 0 && info.Mode()&os.ModeSymlink != 0 {
				return "", false
			}
			canonical, ok := jailCanonicalDir(cur)
			if !ok {
				return "", false
			}
			for i := len(missing) - 1; i >= 0; i-- {
				canonical = filepath.Join(canonical, missing[i])
			}
			return canonical, true
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

// jailCanonicalBriefDir returns the read-only brief mount for an already
// canonical registry: exactly <cRegistry>/briefs, standing as a real
// directory in physical coordinates. A symlink at the briefs component is
// refused even when it resolves inside the registry — the mount follows the
// one directory the registry itself owns, never a planted pointer — and so
// are a file or any other shape. The pending mode serves the read-only
// preflight: a briefs directory the caller has not created yet (state-tree
// initialization creates it before the launch admits the spec) is admitted
// at those exact future coordinates; anything already standing there faces
// the launch's rules, so neither path adopts a symlink or a file.
func jailCanonicalBriefDir(cRegistry string, pending bool) (string, bool) {
	path := filepath.Join(cRegistry, "briefs")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if !pending {
			return "", false
		}
		// cRegistry is canonical and the component is one plain name, so
		// the not-yet-created coordinates are already physical ones.
		return path, true
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	// Below a canonical registry a non-symlink directory is its own
	// physical path; the re-check refuses only a race that changed it.
	canonical, ok := jailCanonicalDir(path)
	if !ok || canonical != path {
		return "", false
	}
	return canonical, true
}

// jailGrantSyntax accepts only an absolute, cleaned path at least two
// levels under the root, without control characters. A ':' is refused
// whole: ai-jail separates a mapping's source from its destination with
// ':', so a path containing one cannot travel as a bare mapping.
func jailGrantSyntax(path string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
		return false
	}
	if strings.ContainsAny(path, "\x00\r\n:") {
		return false
	}
	if len(strings.Split(strings.TrimPrefix(path, string(filepath.Separator)), string(filepath.Separator))) < 2 {
		return false
	}
	return true
}

// jailCanonicalDir resolves the full physical path (every ancestor, not
// just the final component), re-checks the resolved coordinates with the
// same syntax rules and requires a real directory. The returned value is
// the only form containment checks and the jail argv may use; a usable
// platform alias is preserved by resolving it here, never by mapping it.
func jailCanonicalDir(path string) (string, bool) {
	if !jailGrantSyntax(path) {
		return "", false
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !jailGrantSyntax(canonical) {
		return "", false
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return canonical, true
}

// jailCanonicalFile is the file-side twin of jailCanonicalDir: the full
// physical path of an existing regular file, in canonical coordinates.
func jailCanonicalFile(path string) (string, bool) {
	if !jailGrantSyntax(path) {
		return "", false
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !jailGrantSyntax(canonical) {
		return "", false
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return canonical, true
}

// jailSameDir reports whether a caller-supplied value names the canonical
// directory, tolerating an alias only where it resolves to exactly it.
func jailSameDir(value, canonical string) bool {
	if value == canonical {
		return true
	}
	resolved, err := filepath.EvalSymlinks(value)
	return err == nil && resolved == canonical
}

// jailReadRegularCapped reads at most limit bytes of a regular file in
// bounded memory through the shared platform primitive: the open is
// no-follow and nonblocking, and the regular-file check runs on the open
// handle, so a symlink, a fifo (or a swap into one) is refused without
// ever blocking the preflight.
func jailReadRegularCapped(path string, limit int64) ([]byte, bool) {
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, false
	}
	return body, true
}

// jailGitMetadataDirs returns the read-only Git metadata directories, in
// canonical coordinates, for the already-canonical worktree: the .git
// directory, or, for a linked worktree, the absolute administrative
// directory the .git pointer names plus its common directory. Anything
// else (no metadata, a symlink, a nonregular or oversized pointer, a
// relative or ambiguous target, an unreadable common directory) refuses:
// that metadata cannot be kept verifiably read-only.
func jailGitMetadataDirs(cwd string) ([]string, bool) {
	gitPath := filepath.Join(cwd, ".git")
	info, err := os.Lstat(gitPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	if info.IsDir() {
		return []string{gitPath}, true
	}
	if !info.Mode().IsRegular() {
		return nil, false
	}
	body, ok := jailReadRegularCapped(gitPath, jailMetadataMaxBytes)
	if !ok {
		return nil, false
	}
	const pointer = "gitdir: "
	line := strings.TrimRight(string(body), "\r\n")
	if !strings.HasPrefix(line, pointer) || strings.ContainsAny(line, "\r\n\x00") {
		return nil, false
	}
	adminDir, ok := jailCanonicalDir(line[len(pointer):])
	if !ok {
		return nil, false
	}
	commonBody, ok := jailReadRegularCapped(filepath.Join(adminDir, "commondir"), jailMetadataMaxBytes)
	if !ok || len(commonBody) == 0 {
		return nil, false
	}
	commonLine := strings.TrimRight(string(commonBody), "\r\n")
	if commonLine == "" || strings.ContainsAny(commonLine, "\r\n\x00") {
		return nil, false
	}
	if !filepath.IsAbs(commonLine) {
		commonLine = filepath.Join(adminDir, commonLine)
	}
	commonDir, ok := jailCanonicalDir(filepath.Clean(commonLine))
	if !ok {
		return nil, false
	}
	return []string{adminDir, commonDir}, true
}

// jailPathContains reports whether outer is a strict path ancestor of
// inner. The non-descendant test is the parent component itself ("..") or
// a proper traversal below it ("../x"): a sibling or child whose name
// merely starts with two dots ("..cache") is a real descendant.
func jailPathContains(outer, inner string) bool {
	rel, err := filepath.Rel(outer, inner)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// jailMaxReadOnlyPaths bounds the declared read-only maps so argv stays
// bounded (SOH-623 stage b): past it the launch is refused whole.
const jailMaxReadOnlyPaths = 256

// jailAdmitReadOnlyPaths admits the declared read-only paths (SOH-623
// stage b): each must canonicalize as an existing regular file or
// directory strictly inside the canonical cwd (never the cwd itself),
// be unique in canonical coordinates, and overlap neither the Git
// metadata dirs, the session or report dirs, nor any pre-existing
// read-only grant (launcher, binary or briefs), in either direction.
// The admitted paths come back sorted. A final-component symlink is
// refused, as for the brief and report dirs; ancestors resolve through
// the canonical helpers, so a platform alias above the cwd still lands
// on the canonical coordinates every containment check here uses.
//
// On darwin and windows, whose filesystems may fold case and Unicode
// composition (SOH-770), uniqueness and overlap additionally compare
// the case-folded canonical path and the filesystem identity, and a
// non-NFC canonical path is refused: EvalSymlinks preserves the
// caller's case and composition, so a byte compare alone admits a
// case variant of a Git-metadata path and a case- or
// normalization-variant duplicate. golang.org/x/text is not a
// dependency of this module, so the NFC refusal is the generated-table
// check jailRefusesNonNFC documents (SOH-771, nfc_table.go); every
// fold check can only refuse more than the byte compare, never admit
// what it refused.
// Linux keeps the byte comparison.
func jailAdmitReadOnlyPaths(declared []string, cCwd string, gitDirs []string, cSession, cReport string, existingReadOnly []string) ([]string, bool) {
	if len(declared) > jailMaxReadOnlyPaths {
		return nil, false
	}
	forbidden := make([]string, 0, len(gitDirs)+2+len(existingReadOnly))
	forbidden = append(forbidden, gitDirs...)
	forbidden = append(forbidden, cSession, cReport)
	forbidden = append(forbidden, existingReadOnly...)
	fold := jailPathsFold()
	forbidFold := make([]string, len(forbidden))
	var forbidInfo []os.FileInfo
	var forbidAncestors [][]os.FileInfo
	if fold {
		forbidInfo = make([]os.FileInfo, len(forbidden))
		forbidAncestors = make([][]os.FileInfo, len(forbidden))
		for i, other := range forbidden {
			forbidFold[i] = jailFoldKey(other)
			if info, err := os.Stat(other); err == nil {
				forbidInfo[i] = info
				forbidAncestors[i] = jailAncestorInfos(other)
			}
		}
	}
	seen := make(map[string]bool, len(declared))
	var seenInfo []os.FileInfo
	admitted := make([]string, 0, len(declared))
	for _, path := range declared {
		canonical, ok := jailCanonicalReadOnlyPath(path)
		if !ok || canonical == cCwd || !jailPathContains(cCwd, canonical) {
			return nil, false
		}
		key := canonical
		var info os.FileInfo
		var ancestors []os.FileInfo
		if fold {
			if jailRefusesNonNFC(canonical) || jailFoldKey(canonical) == jailFoldKey(cCwd) {
				return nil, false
			}
			key = jailFoldKey(canonical)
			stat, err := os.Stat(canonical)
			if err != nil {
				return nil, false
			}
			info = stat
			ancestors = jailAncestorInfos(canonical)
			for _, prev := range seenInfo {
				if os.SameFile(prev, info) {
					return nil, false
				}
			}
		}
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		if info != nil {
			seenInfo = append(seenInfo, info)
		}
		for i, other := range forbidden {
			if canonical == other || jailPathContains(other, canonical) || jailPathContains(canonical, other) {
				return nil, false
			}
			if fold && (key == forbidFold[i] || jailPathContains(forbidFold[i], key) || jailPathContains(key, forbidFold[i])) {
				return nil, false
			}
			if fold && forbidInfo[i] != nil {
				if os.SameFile(info, forbidInfo[i]) || jailSameFileAny(ancestors, forbidInfo[i]) || jailSameFileAny(forbidAncestors[i], info) {
					return nil, false
				}
			}
		}
		admitted = append(admitted, canonical)
	}
	sort.Strings(admitted)
	return admitted, true
}

// jailPathsFold reports whether the platform filesystem may treat paths
// that differ only in case or Unicode composition as the same path
// (darwin APFS, windows NTFS): there, literal comparison is not
// identity. Linux filesystems distinguish those spellings, so the
// byte comparison stands.
func jailPathsFold() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// jailFoldKey is the case-folded path the fold comparisons use.
func jailFoldKey(path string) string {
	if !jailPathsFold() {
		return path
	}
	return strings.ToLower(path)
}

// jailAncestorInfos returns the stat of every ancestor directory of
// path, nearest first, for identity comparison against a grant.
func jailAncestorInfos(path string) []os.FileInfo {
	var infos []os.FileInfo
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil {
			infos = append(infos, info)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return infos
}

// jailSameFileAny reports whether target is the same file as any of
// infos.
func jailSameFileAny(infos []os.FileInfo, target os.FileInfo) bool {
	for _, info := range infos {
		if info != nil && os.SameFile(info, target) {
			return true
		}
	}
	return false
}

// jailRefusesNonNFC reports whether a canonical path on a fold
// platform must refuse as not byte-exact NFC (SOH-770, SOH-771).
// golang.org/x/text is not a dependency of this module, so instead of
// a full NFC normalization this is the smaller fail-closed table
// check SOH-771 settled on (nfc_table.go, generated from
// UnicodeData.txt 17.0.0): a path refuses when it carries a code
// point with a non-zero canonical combining class, a code point in
// the composition-exclusion table (a canonical singleton or a
// primary composite Unicode never recomposes — the Devanagari and
// Bengali nukta letters U+0958 and U+09DF, whose decomposed
// spellings U+0915+U+093C and U+09AF+U+09BC carry the nukta marks
// U+093C/U+09BC and refuse by class), a composable Hangul jamo
// sequence, or an adjacent primary-composite pair whose second code
// point has combining class zero. A decomposed spelling of a
// primary composite is therefore refused in every script: it
// either carries a non-zero-class mark, spells the pair, or is a
// Hangul sequence. The check also refuses the NFC-stable spelling
// of a letter plus a non-composing mark, which is fail-closed and
// names no alias. Plain ASCII and precomposed Latin-1 such as
// caf\u00e9 carry none of these and pass, as does a variation
// selector (combining class zero, not excluded). Nothing here
// admits a path the byte compare refused.
func jailRefusesNonNFC(path string) bool {
	var prev rune
	for _, r := range path {
		if jailRuneInRanges(r, jailNonZeroCCCRanges) || jailRuneInRanges(r, jailCompositionExcludedRanges) {
			return true
		}
		if (jailHangulLead(prev) && jailHangulVowel(r)) ||
			(jailHangulSyllable(prev) && jailHangulTrailing(r)) ||
			jailZeroCCCPair(prev, r) {
			return true
		}
		prev = r
	}
	return false
}

func jailHangulLead(r rune) bool {
	return 0x1100 <= r && r <= 0x115F || 0xA960 <= r && r <= 0xA97C
}

func jailHangulVowel(r rune) bool {
	return 0x1160 <= r && r <= 0x11A7 || 0xD7B0 <= r && r <= 0xD7C6
}

func jailHangulTrailing(r rune) bool {
	return 0x11A8 <= r && r <= 0x11FF || 0xD7CB <= r && r <= 0xD7FB
}

// jailHangulSyllable reports whether r is a precomposed Hangul
// syllable with no trailing consonant yet, so a following trailing
// jamo would compose with it into a decomposed spelling.
func jailHangulSyllable(r rune) bool {
	return 0xAC00 <= r && r <= 0xD7A3 && (r-0xAC00)%28 == 0
}

// jailMaxReadOnlyDirEntries bounds the entries read from one declared
// directory (SOH-771): past it the launch is refused whole. It is a
// variable, not a constant, so a test can inject a small bound instead
// of creating ten thousand files to cross it.
var jailMaxReadOnlyDirEntries = 10000

// jailReadOnlyDirChunk is the number of entries one ReadDir call asks
// for while scanning a declared directory (SOH-771): entries are
// counted as they are read and the scan refuses the moment the bound
// is passed, without reading a further chunk, so one flat directory
// is never read or sorted whole.
const jailReadOnlyDirChunk = 256

// jailDirScanRefuses reports whether the canonical declared directory
// must refuse whole (SOH-771): an explicit stack opens each directory
// once and reads it in chunks of jailReadOnlyDirChunk, without
// following a symlink, and a symlink or any other non-regular,
// non-directory entry inside refuses, as a declared symlink path does
// today. A regular file anywhere inside that already carries a
// second hard link refuses too (SOH-770 for a declared file, SOH-771
// for a declared directory): the jail's read-only map matches the
// directory, so a pre-planted alias outside it would write the
// protected inode through the other name. A directory's own link
// count is not an alias signal and never refuses by itself.
func jailDirScanRefuses(canonical string) bool {
	entries := 0
	stack := []string{canonical}
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		file, err := os.Open(dir)
		if err != nil {
			return true
		}
		for {
			dirEntries, readErr := file.ReadDir(jailReadOnlyDirChunk)
			for _, entry := range dirEntries {
				entries++
				if entries > jailMaxReadOnlyDirEntries {
					file.Close()
					return true
				}
				if jailDirEntryRefuses(entry, filepath.Join(dir, entry.Name()), &stack) {
					file.Close()
					return true
				}
			}
			if errors.Is(readErr, io.EOF) {
				break
			}
			if readErr != nil {
				file.Close()
				return true
			}
			if len(dirEntries) == 0 {
				break
			}
		}
		file.Close()
	}
	return false
}

// jailDirEntryRefuses reports whether one entry read from a declared
// directory refuses the scan (SOH-771). A subdirectory is pushed onto
// the stack instead of refusing. The entry type from the directory
// read decides where the filesystem reported one; a regular file
// (which reports no type bits) and an entry whose type the
// filesystem did not report (ModeIrregular) both fall back to Info
// (an Lstat, as the former whole-directory walk used), which also
// supplies the hard-link identity a regular file needs.
func jailDirEntryRefuses(entry os.DirEntry, path string, stack *[]string) bool {
	typ := entry.Type()
	if typ&os.ModeIrregular == 0 {
		if typ&os.ModeSymlink != 0 {
			return true
		}
		if typ.IsDir() {
			*stack = append(*stack, path)
			return false
		}
		if typ != 0 && !typ.IsRegular() {
			return true
		}
	}
	info, err := entry.Info()
	if err != nil {
		return true
	}
	if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		return true
	}
	if info.IsDir() {
		*stack = append(*stack, path)
		return false
	}
	_, linked := platform.HardlinkIdentity(info)
	return linked
}

// jailCanonicalReadOnlyPath is the file-or-dir twin of jailCanonicalDir
// and jailCanonicalFile for one declared read-only path: a symlink at the
// final component is refused whole, then the matching helper resolves
// the full physical path and requires a real directory or regular file.
// A regular file that already carries a second hard link is refused
// whole (SOH-770): the jail's read-only map matches the declared path,
// so a pre-planted alias would write the protected inode through the
// other name. A declared directory is scanned the same way (SOH-771,
// jailDirScanRefuses).
func jailCanonicalReadOnlyPath(path string) (string, bool) {
	if !jailGrantSyntax(path) {
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if info.IsDir() {
		canonical, ok := jailCanonicalDir(path)
		if !ok || jailDirScanRefuses(canonical) {
			return "", false
		}
		return canonical, true
	}
	if info.Mode().IsRegular() {
		if _, linked := platform.HardlinkIdentity(info); linked {
			return "", false
		}
		return jailCanonicalFile(path)
	}
	return "", false
}
