package ompevents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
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

// Materialize writes a per-launch copy of the bundled observer with its
// placeholders replaced by the private event file, generation token and
// terminal label. The copy lives under the launch's private state directory,
// so no worker shares another worker's evidence path. The caller owns cleanup
// of the returned directory when the worker is released.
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
	body = strings.ReplaceAll(body, "__SOHO_EVENT_FILE__", eventFile)
	body = strings.ReplaceAll(body, "__SOHO_GENERATION__", generation)
	body = strings.ReplaceAll(body, "__SOHO_TERMINAL__", terminal)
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
	Generation string `json:"generation"`
	EventFile  string `json:"event_file"`
	Terminal   string `json:"terminal"`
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
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil || resolvedDir != filepath.Clean(dir) {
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
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != filepath.Clean(dir) {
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
	for _, file := range []string{"observer-v1.ts", "events.jsonl"} {
		path := filepath.Join(genDir, file)
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	entries, err := os.ReadDir(genDir)
	if err != nil || len(entries) != 2 {
		return false
	}
	for _, entry := range entries {
		if entry.Name() != "observer-v1.ts" && entry.Name() != "events.jsonl" {
			return false
		}
	}
	if os.Remove(filepath.Join(genDir, "observer-v1.ts")) != nil ||
		os.Remove(filepath.Join(genDir, "events.jsonl")) != nil ||
		os.Remove(genDir) != nil {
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
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != filepath.Clean(dir) {
		return false
	}
	genDir := filepath.Join(dir, generation)
	entries, err := os.ReadDir(genDir)
	if err != nil || len(entries) != 2 {
		return false
	}
	for _, entry := range entries {
		if entry.Name() != "observer-v1.ts" && entry.Name() != "events.jsonl" {
			return false
		}
	}
	for _, file := range []string{"observer-v1.ts", "events.jsonl"} {
		if os.Remove(filepath.Join(genDir, file)) != nil {
			return false
		}
	}
	return os.Remove(genDir) == nil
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
