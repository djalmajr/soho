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
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// The shutdown extension's substitutions are whole quoted expressions, so a
// private path can never break out into TypeScript code. The terminal is the
// same expression and guard the observer uses: it is rendered inside the
// launched process from that process's own HC_TERMINAL_ID.
const (
	shutdownGenerationToken = `"__SOHO_GENERATION__"`
	shutdownRequestToken    = `"__SOHO_REQUEST_FILE__"`
	shutdownReceiptToken    = `"__SOHO_RECEIPT_FILE__"`
	shutdownMaxBytes        = 4096
)

// ShutdownRequest is the short-lived, single-use proof a release writes for
// one managed OMP launch. It carries identity only: no input, draft or
// credential is ever placed in this file.
type ShutdownRequest struct {
	V          int    `json:"v"`
	Generation string `json:"generation"`
	Terminal   string `json:"terminal"`
	Session    string `json:"session"`
	PID        int64  `json:"pid"`
	RequestID  string `json:"request_id"`
	DeadlineMS int64  `json:"deadline_ms"`
}

// ShutdownReceipt is the extension's bounded acknowledgement. It is not proof
// of completion: only a typed Core departure can prove that.
type ShutdownReceipt struct {
	V          int    `json:"v"`
	Generation string `json:"generation"`
	Terminal   string `json:"terminal"`
	Session    string `json:"session"`
	PID        int64  `json:"pid"`
	RequestID  string `json:"request_id"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
}

// NewShutdownRequestID returns a random 32-hex request id. The id is the only
// key a release uses to clear its own request, so a receipt from an earlier
// attempt cannot answer a later one.
func NewShutdownRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

// MaterializeShutdownCore writes the separately versioned close extension into
// an already minted generation directory. It shares the observer's generation
// and private 0700/0600 state but never edits the observer bytes or event
// file. A missing token or an existing symlink fails closed.
func MaterializeShutdownCore(template []byte, stateDir, generation string) (string, error) {
	if len(template) == 0 || !filepath.IsAbs(stateDir) || !safeGeneration(generation) {
		return "", fmt.Errorf("ompevents: incomplete shutdown materialization inputs")
	}
	body := string(template)
	for _, token := range []string{shutdownGenerationToken, shutdownRequestToken, shutdownReceiptToken, terminalExprToken, terminalGuardToken} {
		if !strings.Contains(body, token) {
			return "", fmt.Errorf("ompevents: shutdown template is missing %s", token)
		}
	}
	dir := filepath.Join(stateDir, "omp-events", generation)
	if !ownedEventsDir(filepath.Join(stateDir, "omp-events")) {
		return "", fmt.Errorf("ompevents: managed event directory is not owned")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("ompevents: launch generation directory is not owned")
	}
	request := filepath.Join(dir, "shutdown-request.json")
	receipt := filepath.Join(dir, "shutdown-receipt.json")
	body = strings.ReplaceAll(body, shutdownGenerationToken, strconv.Quote(generation))
	body = strings.ReplaceAll(body, shutdownRequestToken, strconv.Quote(request))
	body = strings.ReplaceAll(body, shutdownReceiptToken, strconv.Quote(receipt))
	body = strings.ReplaceAll(body, terminalExprToken, coreTerminalExpr)
	body = strings.ReplaceAll(body, terminalGuardToken, coreTerminalGuard)
	for _, stale := range []string{shutdownGenerationToken, shutdownRequestToken, shutdownReceiptToken, "__SOHO_GENERATION__", "__SOHO_REQUEST_FILE__", "__SOHO_RECEIPT_FILE__", terminalExprToken, terminalGuardToken} {
		if strings.Contains(body, stale) {
			return "", fmt.Errorf("ompevents: shutdown template has an unreplaced token")
		}
	}
	path := filepath.Join(dir, ShutdownAsset)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("ompevents: cannot write the private shutdown extension: %w", err)
	}
	return path, nil
}

// shutdownFile returns one exact file in an owned generation directory. It
// never follows a symlink in the managed events directory or on the leaf.
func shutdownFile(ctx context.Context, stateDir, name string, leaf string) (string, os.FileInfo, bool) {
	if ctx.Err() != nil || !filepath.IsAbs(stateDir) || name == "" ||
		strings.ContainsAny(name, "/\\\t\r\n") || strings.HasPrefix(name, ".") {
		return "", nil, false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return "", nil, false
	}
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok {
		return "", nil, false
	}
	genDir := filepath.Join(dir, state.Generation)
	info, err := os.Lstat(genDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", nil, false
	}
	if filepath.Dir(filepath.Join(genDir, leaf)) != genDir {
		return "", nil, false
	}
	path := filepath.Join(genDir, leaf)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return "", nil, false
	}
	return path, fi, true
}

// WriteShutdownRequest publishes one bounded 0600 request by atomic rename and
// re-reads it through a no-follow open. A redirected or partially written
// request is never published as the launch's proof.
func WriteShutdownRequest(ctx context.Context, stateDir, name string, req ShutdownRequest) bool {
	if ctx.Err() != nil || req.V != 1 || !safeGeneration(req.Generation) ||
		!transportTerminal(req.Terminal) || req.Session == "" || req.PID <= 0 ||
		!isRequestID(req.RequestID) || req.DeadlineMS <= 0 {
		return false
	}
	path, _, ok := shutdownFileForWrite(ctx, stateDir, name, req.Generation)
	if !ok {
		return false
	}
	body, err := json.Marshal(req)
	if err != nil || len(body) >= shutdownMaxBytes {
		return false
	}
	body = append(body, '\n')
	tmp := path + ".tmp-" + req.RequestID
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
	observed, ok := readShutdownJSON(ctx, path)
	if !ok {
		return false
	}
	var back ShutdownRequest
	return json.Unmarshal(observed.body, &back) == nil && back == req
}

// shutdownFileForWrite differs from shutdownFile only in taking the generation
// from the request rather than the binding; the caller must have already
// proved they agree.
func shutdownFileForWrite(ctx context.Context, stateDir, name, generation string) (string, os.FileInfo, bool) {
	if ctx.Err() != nil || !filepath.IsAbs(stateDir) || !safeGeneration(generation) ||
		name == "" || strings.ContainsAny(name, "/\\\t\r\n") || strings.HasPrefix(name, ".") {
		return "", nil, false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return "", nil, false
	}
	state, ok := ReadLaunchState(ctx, stateDir, name)
	if !ok || state.Generation != generation {
		return "", nil, false
	}
	genDir := filepath.Join(dir, generation)
	info, err := os.Lstat(genDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", nil, false
	}
	path := filepath.Join(genDir, "shutdown-request.json")
	fi, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, false
	}
	if err == nil && !fi.Mode().IsRegular() {
		return "", nil, false
	}
	return path, fi, true
}

type observedJSON struct {
	body []byte
	info os.FileInfo
}

func readShutdownJSON(ctx context.Context, path string) (observedJSON, bool) {
	var out observedJSON
	if ctx.Err() != nil {
		return out, false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 2 || info.Size() > shutdownMaxBytes {
		return out, false
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return out, false
	}
	body, err := func() ([]byte, error) {
		defer func() { _ = file.Close() }()
		return io.ReadAll(io.LimitReader(file, shutdownMaxBytes+1))
	}()
	if err != nil || len(body) == 0 || len(body) > shutdownMaxBytes || body[len(body)-1] != '\n' {
		return out, false
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || current.Size() != info.Size() || ctx.Err() != nil {
		return out, false
	}
	return observedJSON{body: body, info: info}, true
}

// ReadShutdownReceipt accepts only a well-formed receipt bound to the entire
// request tuple: version, generation, terminal, current session, native PID
// and request id, plus a valid state and fixed reason. A receipt that only
// repeats an id, or names another session, PID or generation, fails closed.
func ReadShutdownReceipt(ctx context.Context, stateDir, name string, req ShutdownRequest) (ShutdownReceipt, bool) {
	var receipt ShutdownReceipt
	if !validShutdownRequest(req) {
		return receipt, false
	}
	path, _, ok := shutdownFile(ctx, stateDir, name, "shutdown-receipt.json")
	if !ok {
		return receipt, false
	}
	observed, ok := readShutdownJSON(ctx, path)
	if !ok || json.Unmarshal(observed.body, &receipt) != nil {
		return ShutdownReceipt{}, false
	}
	if receipt.V != 1 || receipt.RequestID != req.RequestID || receipt.Generation != req.Generation ||
		receipt.Terminal != req.Terminal || receipt.Session != req.Session || receipt.PID != req.PID {
		return ShutdownReceipt{}, false
	}
	if receipt.State != "accepted" && receipt.State != "refused" {
		return ShutdownReceipt{}, false
	}
	if receipt.Reason != "" && receipt.Reason != "identity" && receipt.Reason != "busy" && receipt.Reason != "expired" {
		return ShutdownReceipt{}, false
	}
	return receipt, true
}

// ClearShutdownRequest removes only the exact request this caller posted. A
// stale, replaced or foreign request with the same id cannot be cleared by a
// later launch.
func ClearShutdownRequest(ctx context.Context, stateDir, name string, req ShutdownRequest) bool {
	if !validShutdownRequest(req) {
		return false
	}
	path, _, ok := shutdownFile(ctx, stateDir, name, "shutdown-request.json")
	if !ok {
		return false
	}
	observed, ok := readShutdownJSON(ctx, path)
	if !ok {
		return false
	}
	var current ShutdownRequest
	if json.Unmarshal(observed.body, &current) != nil || current != req {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && os.SameFile(observed.info, info) && os.Remove(path) == nil
}

func validShutdownRequest(req ShutdownRequest) bool {
	return req.V == 1 && safeGeneration(req.Generation) && transportTerminal(req.Terminal) &&
		req.Session != "" && req.PID > 0 && isRequestID(req.RequestID) && req.DeadlineMS > 0
}

func isRequestID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}

func transportTerminal(terminal string) bool {
	return len(terminal) >= 1 && len(terminal) <= 32 && !strings.ContainsAny(terminal, "/\\\t\r\n ")
}
