package ompevents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// SessionFromJournal reads the session UUID from an announced legacy OMP
// journal filename (<UTC-milliseconds>_<uuid>.jsonl). It returns "" for any
// other name, so an announced non-OMP session can never arm an event receipt.
func SessionFromJournal(path string) string {
	base := filepath.Base(path)
	if !strings.HasSuffix(base, ".jsonl") {
		return ""
	}
	stem := strings.TrimSuffix(base, ".jsonl")
	i := strings.LastIndex(stem, "_")
	if i < 0 {
		return ""
	}
	id := stem[i+1:]
	if isUUID(id) {
		return id
	}
	return ""
}

// The template's substitutions are whole expressions, so a value is quoted
// as one TypeScript string literal and can never break out into code. The
// legacy observer keeps a literal terminal (and an inert guard); the native
// Core observer renders its terminal inside the launched process from that
// process's own HC_TERMINAL_ID and refuses to emit when it is not a valid
// terminal name. No other environment value reaches the observer.
const (
	eventFileToken     = `"__SOHO_EVENT_FILE__"`
	generationToken    = `"__SOHO_GENERATION__"`
	terminalExprToken  = "__SOHO_TERMINAL_EXPR__"
	terminalGuardToken = "__SOHO_TERMINAL_GUARD__"
	coreTerminalExpr   = `process.env.HC_TERMINAL_ID ?? ""`
	coreTerminalGuard  = `if (!/^[a-z0-9_-]{1,32}$/.test(TERMINAL)) return;`
)

// Materialize writes a per-launch copy of the bundled observer with its
// placeholders replaced by the private event file, generation token and
// terminal label. The copy lives under the launch's private state directory,
// so no worker shares another worker's evidence path. The caller owns cleanup
// of the returned directory when the worker is released. The terminal is a
// quoted literal and the native terminal guard stays inert, so the legacy
// observer's emitted events are unchanged.
func Materialize(template []byte, stateDir, name, terminal string) (observerPath, eventFile, generation string, err error) {
	if len(template) == 0 || stateDir == "" || name == "" {
		return "", "", "", fmt.Errorf("ompevents: incomplete materialization inputs")
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create a launch generation: %w", err)
	}
	generation = hex.EncodeToString(token[:])
	dir := filepath.Join(stateDir, "omp-events", generation)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create private state: %w", err)
	}
	eventFile = filepath.Join(dir, "events.jsonl")
	body := string(template)
	body = strings.ReplaceAll(body, eventFileToken, strconv.Quote(eventFile))
	body = strings.ReplaceAll(body, generationToken, strconv.Quote(generation))
	body = strings.ReplaceAll(body, terminalExprToken, strconv.Quote(terminal))
	body = strings.ReplaceAll(body, terminalGuardToken, "")
	observerPath = filepath.Join(dir, "observer-v1.ts")
	if err := os.WriteFile(observerPath, []byte(body), 0o600); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot write the private observer: %w", err)
	}
	if err := os.WriteFile(eventFile, nil, 0o600); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create the private event file: %w", err)
	}
	return observerPath, eventFile, generation, nil
}

// MaterializeCore writes a per-launch observer for a managed native Core
// launch under the same private 0700/0600 state. It takes no terminal from
// the caller: the launched OMP process renders its own terminal from
// HC_TERMINAL_ID, so neither the calling terminal nor a worker's guessed name
// can enter the events. A missing or invalid terminal name makes the observer
// emit nothing at all, and the consumer's exact terminal join is a second
// gate. It issues no process query and reads no other environment value.
func MaterializeCore(template []byte, stateDir, name string) (observerPath, eventFile, generation string, err error) {
	if len(template) == 0 || !filepath.IsAbs(stateDir) || name == "" {
		return "", "", "", fmt.Errorf("ompevents: incomplete native materialization inputs")
	}
	body := string(template)
	for _, token := range []string{eventFileToken, generationToken, terminalExprToken, terminalGuardToken} {
		if !strings.Contains(body, token) {
			return "", "", "", fmt.Errorf("ompevents: native observer template is missing %s", token)
		}
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create a launch generation: %w", err)
	}
	generation = hex.EncodeToString(token[:])
	dir := filepath.Join(stateDir, "omp-events", generation)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create private state: %w", err)
	}
	eventFile = filepath.Join(dir, "events.jsonl")
	body = strings.ReplaceAll(body, eventFileToken, strconv.Quote(eventFile))
	body = strings.ReplaceAll(body, generationToken, strconv.Quote(generation))
	body = strings.ReplaceAll(body, terminalExprToken, coreTerminalExpr)
	body = strings.ReplaceAll(body, terminalGuardToken, coreTerminalGuard)
	for _, stale := range []string{"__SOHO_EVENT_FILE__", "__SOHO_GENERATION__", "__SOHO_TERMINAL__", terminalExprToken, terminalGuardToken} {
		if strings.Contains(body, stale) {
			return "", "", "", fmt.Errorf("ompevents: native observer template has an unreplaced token")
		}
	}
	observerPath = filepath.Join(dir, "observer-v1.ts")
	if err := os.WriteFile(observerPath, []byte(body), 0o600); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot write the private observer: %w", err)
	}
	if err := os.WriteFile(eventFile, nil, 0o600); err != nil {
		return "", "", "", fmt.Errorf("ompevents: cannot create the private event file: %w", err)
	}
	return observerPath, eventFile, generation, nil
}

// LaunchState is the small binding a dispatch or compact reader needs to find
// a launch's event file. It is persisted by spawn under the private state dir
// keyed by worker name.
type LaunchState struct {
	Generation        string `json:"generation"`
	EventFile         string `json:"event_file"`
	Terminal          string `json:"terminal"`
	LaunchModel       string `json:"launch_model,omitempty"`
	EffectiveAtLaunch string `json:"effective_at_launch,omitempty"`
	ModelState        string `json:"model_state,omitempty"`
	// RecoveryPending marks a managed launch whose start was blocked by
	// OMP's first-use setup wizard: the binding is joined and the terminal
	// retained, but no input path may type into the worker until a
	// dispatch has proven the editor and cleared this mark.
	RecoveryPending bool `json:"recovery_pending,omitempty"`
}

// StatePath returns the private-state path that holds one worker's binding.
func StatePath(stateDir, name string) string {
	return filepath.Join(stateDir, "omp-events", name+".json")
}

// ReadLaunchState reads a worker binding under an owned private-state
// directory. It mirrors the strict receipt reads: the managed directory and
// the binding itself must be regular files without a symlink in the managed
// path, the generation must be the exact token spawn minted, the JSON must be
// a single well-formed object with only the expected shape, and the file must
// still be the same inode after the read. Anything else fails closed, so a
// redirected, malformed or replaced binding cannot point a consumer at
// another launch's evidence.
func ReadLaunchState(ctx context.Context, stateDir, name string) (LaunchState, bool) {
	var state LaunchState
	if ctx.Err() != nil || stateDir == "" || name == "" ||
		strings.ContainsAny(name, "/\\\t\r\n") || strings.HasPrefix(name, ".") {
		return state, false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return state, false
	}
	path := filepath.Join(dir, name+".json")
	if filepath.Dir(path) != dir {
		return state, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return state, false
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return state, false
	}
	body, err := func() ([]byte, error) {
		defer func() { _ = file.Close() }()
		return io.ReadAll(io.LimitReader(file, 4097))
	}()
	if err != nil || len(body) == 0 || len(body) > 4096 || body[len(body)-1] != '\n' {
		return state, false
	}
	if ctx.Err() != nil || json.Unmarshal(body, &state) != nil {
		return state, false
	}
	if !safeGeneration(state.Generation) || state.EventFile == "" || !filepath.IsAbs(state.EventFile) ||
		strings.ContainsAny(state.EventFile, "\t\r\n") ||
		filepath.Dir(state.EventFile) != filepath.Join(dir, state.Generation) {
		return LaunchState{}, false
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || current.Size() != info.Size() || ctx.Err() != nil {
		return LaunchState{}, false
	}
	return state, true
}

// ownedEventsDir reports whether the managed events directory is a real
// directory and not itself a symlink. Ancestors may be symlinks (a temp root
// on macOS is), but the managed directory and the files inside it may not be
// redirected.
func ownedEventsDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	_, err = filepath.EvalSymlinks(dir)
	return err == nil
}

// WriteLaunchState writes one private launch binding with the same strict
// shape ReadLaunchState accepts. It writes a fresh 0600 file in the owned
// directory and renames it onto the binding, then re-reads and requires the
// exact value, so a redirected or partially written binding is never
// published as an owner's proof.
func WriteLaunchState(ctx context.Context, stateDir, name string, state LaunchState) bool {
	if ctx.Err() != nil || stateDir == "" || name == "" ||
		strings.ContainsAny(name, "/\\\t\r\n") || strings.HasPrefix(name, ".") {
		return false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return false
	}
	path := filepath.Join(dir, name+".json")
	if filepath.Dir(path) != dir || !safeGeneration(state.Generation) ||
		state.EventFile == "" || !filepath.IsAbs(state.EventFile) ||
		strings.ContainsAny(state.EventFile, "\t\r\n") ||
		filepath.Dir(state.EventFile) != filepath.Join(dir, state.Generation) {
		return false
	}
	body, err := json.Marshal(state)
	if err != nil || len(body) >= 4096 {
		return false
	}
	body = append(body, '\n')
	tmp := filepath.Join(dir, name+".json.tmp-"+state.Generation)
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp)
		return false
	}
	read, ok := ReadLaunchState(ctx, stateDir, name)
	return ok && read == state
}

// MarkStartupRecovery records that a bound managed launch is still pending
// its first-use setup, so input-taking paths (independent compact) refuse
// until a dispatch proves the editor and clears the mark. It only flips the
// mark on a binding that already exists; it never rewrites an absent or
// foreign binding.
func MarkStartupRecovery(ctx context.Context, stateDir, name string) bool {
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || state.Terminal == "" {
		return false
	}
	state.RecoveryPending = true
	return WriteLaunchState(ctx, stateDir, name, state)
}

// ClearStartupRecovery confirms first-use recovery after a dispatch proved
// the editor. A binding without the mark is already confirmed and reports
// success without rewriting; the generation itself is never touched.
func ClearStartupRecovery(ctx context.Context, stateDir, name string) bool {
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok {
		return false
	}
	if !state.RecoveryPending {
		return true
	}
	state.RecoveryPending = false
	return WriteLaunchState(ctx, stateDir, name, state)
}

// RecoveryCapture is the outcome of one recovery model capture.
type RecoveryCapture int

const (
	// RecoveryCaptured: the model baseline was sampled on the expected
	// identity and persisted with the recovery mark cleared in one write.
	RecoveryCaptured RecoveryCapture = iota
	// RecoveryCaptureInconclusive: the query produced no receipt, or the
	// launch moved while it ran. Nothing was written, the mark stays, and
	// a later dispatch may retry the capture.
	RecoveryCaptureInconclusive
	// RecoveryCaptureRejected: the binding is unreadable, foreign to the
	// expectation, unmarked, or the write was refused. Nothing was written.
	RecoveryCaptureRejected
)

// CaptureRecoveryModel restores the model-identity baseline on a launch
// that a blocked first-use start retained (GitHub #62 review F2): once a
// dispatch proved the editor, one bounded identity-bound query takes the
// same sample the ordinary ready start took, and the answer is persisted
// onto this binding with the recovery mark in the same write, so a later
// compatible reuse is not refused on the baseline the recovery owes it.
// The mark must be set: a binding without it is already confirmed and this
// call never rewrites it. QueryModel answers only for the exact generation,
// terminal, session and PID of the expectation, and the binding is read
// again before the write: an observation for a different terminal, PID or
// generation, or a binding that moved meanwhile, attaches nothing. An
// unavailable receipt is inconclusive, never a failure: the mark stays for
// the next dispatch to retry.
func CaptureRecoveryModel(ctx context.Context, stateDir, name string, expected DecisionExpectation) RecoveryCapture {
	before, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || !before.RecoveryPending ||
		before.Generation != expected.Generation || before.Terminal != expected.Terminal {
		return RecoveryCaptureRejected
	}
	observation, ok := QueryModel(ctx, stateDir, name, expected)
	if !ok {
		return RecoveryCaptureInconclusive
	}
	after, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || !after.RecoveryPending || after.Generation != before.Generation ||
		after.Terminal != before.Terminal || after.EventFile != before.EventFile {
		return RecoveryCaptureRejected
	}
	after.LaunchModel = observation.Model
	switch observation.Thinking {
	case "unsupported":
		after.ModelState = "unsupported"
		after.EffectiveAtLaunch = ""
	default:
		after.ModelState = "reported"
		after.EffectiveAtLaunch = observation.Effective
	}
	after.RecoveryPending = false
	if !WriteLaunchState(ctx, stateDir, name, after) {
		return RecoveryCaptureRejected
	}
	return RecoveryCaptured
}

// BindCoreTerminal records the exact Core terminal address a fresh Get has
// joined to the launch generation. It only ever fills an empty binding or
// repeats the same address, so a different or unconfirmed terminal cannot
// take ownership of another launch's evidence.
func BindCoreTerminal(ctx context.Context, stateDir, name, terminal string) bool {
	if ctx.Err() != nil || !transport.ValidTerminalName(terminal) {
		return false
	}
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || (state.Terminal != "" && state.Terminal != terminal) {
		return false
	}
	state.Terminal = terminal
	return WriteLaunchState(ctx, stateDir, name, state)
}

// Cleanup removes one exact locally owned observer generation and its binding.
// It must be called under the caller's existing state lock and only after the
// worker is confirmed gone. It reads the binding again and refuses to remove
// anything when the generation changed, the managed path contains a symlink,
// or the directory holds a file this launch did not create. It never walks an
// unverified path and never removes a newer binding.
func Cleanup(ctx context.Context, stateDir, name, generation string) bool {
	if ctx.Err() != nil || !safeGeneration(generation) || name == "" || strings.ContainsAny(name, "/\\\t\r\n") {
		return false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return false
	}
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || state.Generation != generation {
		return false
	}
	genDir := filepath.Join(dir, generation)
	info, err := os.Lstat(genDir)
	if err != nil || !info.IsDir() {
		return false
	}
	if !ownedGenerationFiles(genDir) {
		return false
	}
	entries, err := os.ReadDir(genDir)
	if err != nil || len(entries) < 2 {
		return false
	}
	for _, entry := range entries {
		if !generationFileAllowed(entry.Name()) {
			return false
		}
		if !entry.Type().IsRegular() {
			return false
		}
	}
	if removeGenerationFiles(genDir) != nil || os.Remove(genDir) != nil {
		return false
	}
	// Remove the binding only if it still names the generation we just owned.
	after, ok := ReadLaunchState(ctx, stateDir, name)
	if ok && after.Generation == generation {
		_ = os.Remove(StatePath(stateDir, name))
	}
	return true
}

// RemoveGeneration removes an exact minted generation directory after a
// partial materialization. It does not touch a binding and never walks the
// tree: only the two files this package creates are removed.
func RemoveGeneration(ctx context.Context, stateDir, generation string) bool {
	if ctx.Err() != nil || !safeGeneration(generation) {
		return false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return false
	}
	genDir := filepath.Join(dir, generation)
	entries, err := os.ReadDir(genDir)
	if err != nil || len(entries) < 2 {
		return false
	}
	for _, entry := range entries {
		if !generationFileAllowed(entry.Name()) || !entry.Type().IsRegular() {
			return false
		}
	}
	return removeGenerationFiles(genDir) == nil && os.Remove(genDir) == nil
}

// generationFileAllowed is the exact allowlist of files this package may
// create in one generation. The observer and event file are required; the
// three optional close files may be present together or not at all. Any other
// entry, including a symlink, refuses cleanup.
func generationFileAllowed(name string) bool {
	switch name {
	case "observer-v1.ts", "events.jsonl", ShutdownAsset, "shutdown-request.json", "shutdown-receipt.json", DecisionAsset, DecisionFile, ModelRequestFile, ModelReceiptFile:
		return true
	}
	return ownedModelTemp(name, "model-request.json.tmp-") ||
		ownedModelTemp(name, "model-receipt.json.tmp-")
}

// ownedModelTemp admits only this package's bounded temporary names: an
// exact prefix followed by the same 32-hex nonce the request carries.
func ownedModelTemp(name, prefix string) bool {
	return strings.HasPrefix(name, prefix) && safeGeneration(strings.TrimPrefix(name, prefix))
}

func ownedGenerationFiles(genDir string) bool {
	for _, file := range []string{"observer-v1.ts", "events.jsonl"} {
		path := filepath.Join(genDir, file)
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func removeGenerationFiles(genDir string) error {
	for _, file := range []string{"observer-v1.ts", "events.jsonl", ShutdownAsset, "shutdown-request.json", "shutdown-receipt.json", DecisionAsset, DecisionFile, ModelRequestFile, ModelReceiptFile} {
		path := filepath.Join(genDir, file)
		if _, err := os.Lstat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	for _, prefix := range []string{"model-request.json.tmp-", "model-receipt.json.tmp-"} {
		temps, err := filepath.Glob(filepath.Join(genDir, prefix+"*"))
		if err != nil {
			return err
		}
		for _, path := range temps {
			if !ownedModelTemp(filepath.Base(path), prefix) {
				return errors.New("unowned model temporary leaf")
			}
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// CleanupBound reads the binding once and removes exactly the generation it
// names. It is the release-side entry point: one read, one exact generation.
func CleanupBound(ctx context.Context, stateDir, name string) bool {
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok {
		return false
	}
	return Cleanup(ctx, stateDir, name, state.Generation)
}

func safeGeneration(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
