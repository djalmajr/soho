// Package pishutdown implements a launch-local, session-bound file channel
// between a managed Soho Pi launch and the Pi extension packaged with it.
//
// The channel is local state for the same OS user. It is not an isolation
// boundary: a hostile process running as that user can read or write the
// files. Native macOS/Linux are the intended targets, but the package uses
// only portable os/crypto/json APIs so it stays buildable on every Go target
// in this repository.
//
// Causal order: Prepare(stateDir) runs before terminal.run and embeds only the
// channel directory and launch ID in the asset. The Pi child reads its own
// HC_TERMINAL_ID at startup; the Go caller independently records the address
// returned by terminal.run and passes it to Request for exact comparison.
// Identity, RequestRecord and Receipt are version 1. The Go caller is the only
// writer and remover of request.json.
package pishutdown

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	// Version is the only record version this package reads or writes.
	Version = 1

	identityFileName = "identity.json"
	requestFileName  = "request.json"
	receiptFileName  = "receipt.json"
	assetFileName    = "extension.ts"

	// maxRecordBytes bounds every record read from or written to the channel.
	maxRecordBytes = 64 * 1024

	pollInterval = 10 * time.Millisecond

	stateAccepted  = "accepted"
	stateRefused   = "refused"
	stateCompleted = "completed"

	indexDirName       = "pishutdown"
	indexRecordVersion = 1
	maxAddressBytes    = 256
	maxIndexRecordSize = 4096
	maxAssetBytes      = 1 << 20

	assetConfigMarker = "const config: Config = "
)

var (
	errTooLarge = errors.New("pishutdown: record exceeds size limit")
	errTrailing = errors.New("pishutdown: trailing data after record")

	// ErrNotManaged means the state root has no launch index for the exact
	// terminal address: that row follows the legacy close path.
	ErrNotManaged = errors.New("pishutdown: no managed launch for terminal")
	// ErrUnreadable means an index entry exists but cannot be read as a
	// bounded, non-symlinked regular file.
	ErrUnreadable = errors.New("pishutdown: launch index unreadable")
	// ErrMismatched means an index entry parsed but its version, address,
	// launch ID or directory fails strict validation.
	ErrMismatched = errors.New("pishutdown: launch index mismatched")
)

// indexRecord is the bounded, restricted entry that ties one prepared launch
// to the exact Core address returned by terminal.run.
type indexRecord struct {
	Version  int    `json:"version"`
	Address  string `json:"address"`
	LaunchID string `json:"launchID"`
	Dir      string `json:"dir"`
}

// Launch describes one prepared, private channel instance, created before the
// native child exists.
type Launch struct {
	// Dir is the absolute 0700 channel directory.
	Dir string
	// AssetPath is the absolute 0600 TypeScript asset passed to Pi with -e.
	AssetPath string
	// LaunchID is the random id bound into every record of this launch.
	LaunchID string
}

// Identity is the version-1 record published by the Pi extension on
// session_start. The extension fills TerminalID from its own process's
// HC_TERMINAL_ID, never from the template or the caller's environment.
type Identity struct {
	Version    int    `json:"version"`
	LaunchID   string `json:"launchID"`
	SessionID  string `json:"sessionID"`
	Nonce      string `json:"nonce"`
	TerminalID string `json:"terminalID"`
}

// RequestRecord is the version-1 request written by Go. It repeats the
// identity it targets and adds a unique RequestID and an absolute deadline.
type RequestRecord struct {
	Version    int    `json:"version"`
	LaunchID   string `json:"launchID"`
	SessionID  string `json:"sessionID"`
	Nonce      string `json:"nonce"`
	TerminalID string `json:"terminalID"`
	RequestID  string `json:"requestID"`
	DeadlineMS int64  `json:"deadlineMS"`
}

// Receipt is the version-1 record published by the Pi extension. State is
// "accepted" (shutdown invoked), "refused" (stale, expired or busy) or
// "completed" (this extension's quit callback ran). Only a receipt that
// repeats the outstanding request's whole tuple is ever consumed. A completed
// receipt is the raw callback, not proof of actual process departure.
type Receipt struct {
	Version    int    `json:"version"`
	LaunchID   string `json:"launchID"`
	SessionID  string `json:"sessionID"`
	Nonce      string `json:"nonce"`
	TerminalID string `json:"terminalID"`
	RequestID  string `json:"requestID"`
	State      string `json:"state"`
}

// Outcome is the bounded consumer result. Unavailable, Refused and Deadline
// are kept distinct so a caller can never mistake a missing or stale record
// for success.
type Outcome int

const (
	// OutcomeUnavailable means no usable identity was present: absent, malformed,
	// oversized, symlinked, or not matching this launch and expected terminal.
	OutcomeUnavailable Outcome = iota
	// OutcomeCompleted means a matching receipt reported this extension's quit
	// callback. The caller must still observe normal Core departure separately.
	OutcomeCompleted
	// OutcomeRefused means a matching receipt refused the request (stale/refused).
	OutcomeRefused
	// OutcomeDeadline means the caller's deadline elapsed without a matching
	// completed or refused receipt inside that deadline.
	OutcomeDeadline
)

func (o Outcome) String() string {
	switch o {
	case OutcomeCompleted:
		return "completed"
	case OutcomeRefused:
		return "refused"
	case OutcomeDeadline:
		return "deadline"
	case OutcomeUnavailable:
		return "unavailable"
	default:
		return fmt.Sprintf("Outcome(%d)", int(o))
	}
}

// Prepare creates a fresh private channel directory under stateDir and writes
// a launch-local TypeScript asset into it. It runs before terminal.run, so it
// embeds only the absolute channel directory and the generated launch ID as a
// single encoding/json literal; no terminal address, shell variable or
// hand-built code is interpolated. stateDir must already exist as a
// non-symlinked directory.
func Prepare(stateDir string) (*Launch, error) {
	if stateDir == "" {
		return nil, errors.New("pishutdown: empty state directory")
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("pishutdown: state directory: %w", err)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return nil, fmt.Errorf("pishutdown: state directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("pishutdown: state directory is not a real directory")
	}

	for attempts := 0; attempts < 8; attempts++ {
		id, err := randomHex(16)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(abs, "pishutdown-"+id)
		if err := os.Mkdir(dir, 0700); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, fmt.Errorf("pishutdown: create channel directory: %w", err)
		}
		dinfo, err := os.Lstat(dir)
		if err != nil || dinfo.Mode()&os.ModeSymlink != 0 || !dinfo.IsDir() {
			return nil, errors.New("pishutdown: channel directory is not a real directory")
		}
		launch := &Launch{
			Dir:       dir,
			AssetPath: filepath.Join(dir, assetFileName),
			LaunchID:  id,
		}
		text, err := Extension(launch)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(launch.AssetPath, []byte(text), 0600); err != nil {
			return nil, fmt.Errorf("pishutdown: write extension asset: %w", err)
		}
		return launch, nil
	}
	return nil, errors.New("pishutdown: could not allocate a unique launch id")
}

// Request publishes one bounded, atomic request for the identity currently in
// the channel and waits, within ctx, for a receipt matching that exact
// request. expectedTerminalID is the address of the actual Core child recorded
// independently by the caller; it must equal the identity's terminal exactly.
// The context must carry a deadline; the same deadline is written as an
// absolute Unix-millisecond value in the request so Pi can reject latent
// delivery on its own. A missing, malformed or mismatched record is never a
// success. The caller's request is removed only when its own request ID is
// still in place, on every outcome including completion.
func Request(ctx context.Context, launch *Launch, expectedTerminalID string) (Outcome, error) {
	if launch == nil || launch.Dir == "" {
		return OutcomeUnavailable, errors.New("pishutdown: nil launch")
	}
	if expectedTerminalID == "" {
		return OutcomeUnavailable, errors.New("pishutdown: empty expected terminal id")
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return OutcomeUnavailable, errors.New("pishutdown: context has no deadline")
	}
	if err := ctx.Err(); err != nil {
		return OutcomeDeadline, nil
	}

	var ident Identity
	if err := readBoundedJSON(filepath.Join(launch.Dir, identityFileName), &ident); err != nil {
		return OutcomeUnavailable, nil
	}
	if !ident.valid(launch, expectedTerminalID) {
		return OutcomeUnavailable, nil
	}

	// Recheck after the identity read and before publishing: a retry that lost
	// its deadline in this window must not leave a new request behind.
	if err := ctx.Err(); err != nil {
		return OutcomeDeadline, nil
	}

	reqID, err := randomHex(16)
	if err != nil {
		return OutcomeUnavailable, err
	}
	req := RequestRecord{
		Version:    Version,
		LaunchID:   ident.LaunchID,
		SessionID:  ident.SessionID,
		Nonce:      ident.Nonce,
		TerminalID: ident.TerminalID,
		RequestID:  reqID,
		DeadlineMS: deadline.UnixMilli(),
	}
	if err := writeBoundedJSONAtomic(filepath.Join(launch.Dir, requestFileName), req); err != nil {
		return OutcomeUnavailable, err
	}

	outcome := awaitReceipt(ctx, launch.Dir, ident, reqID)
	clearOwnRequest(launch.Dir, reqID)
	return outcome, nil
}

func (i Identity) valid(launch *Launch, expectedTerminalID string) bool {
	return i.Version == Version &&
		i.LaunchID != "" && i.LaunchID == launch.LaunchID &&
		i.SessionID != "" &&
		i.Nonce != "" &&
		i.TerminalID != "" && i.TerminalID == expectedTerminalID
}

func (r Receipt) matches(i Identity, reqID string) bool {
	return r.Version == Version &&
		r.LaunchID == i.LaunchID &&
		r.SessionID == i.SessionID &&
		r.Nonce == i.Nonce &&
		r.TerminalID == i.TerminalID &&
		r.RequestID == reqID
}

func awaitReceipt(ctx context.Context, dir string, ident Identity, reqID string) Outcome {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	path := filepath.Join(dir, receiptFileName)
	for {
		var rec Receipt
		if err := readBoundedJSON(path, &rec); err == nil && rec.matches(ident, reqID) {
			switch rec.State {
			case stateCompleted:
				// A receipt read at or after expiry is not a success, even if
				// it was written before the deadline.
				if ctx.Err() != nil {
					return OutcomeDeadline
				}
				return OutcomeCompleted
			case stateRefused:
				return OutcomeRefused
			case stateAccepted:
				// Shutdown was invoked; wait for the actual quit callback.
			}
		}
		select {
		case <-ctx.Done():
			return OutcomeDeadline
		case <-ticker.C:
		}
	}
}

func clearOwnRequest(dir, reqID string) {
	path := filepath.Join(dir, requestFileName)
	var cur RequestRecord
	if err := readBoundedJSON(path, &cur); err != nil {
		return
	}
	if cur.RequestID == reqID {
		_ = os.Remove(path)
	}
}

// readBoundedJSON opens with the platform's atomic no-follow, non-blocking
// read and checks the opened descriptor, so a symlink or FIFO planted at the
// path cannot be followed or hold the caller. The read itself is capped at
// maxRecordBytes+1 before decoding, and trailing data is refused.
func readBoundedJSON(path string, dst any) error {
	f, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxRecordBytes {
		return errTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return errTrailing
	}
	return nil
}

func writeBoundedJSONAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxRecordBytes {
		return errTooLarge
	}
	suffix, err := randomHex(8)
	if err != nil {
		return err
	}
	tmp := path + ".tmp-" + suffix
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ManagedLaunchIDFromArgv reads the exact Core record's own argument vector.
// The bool is true when a managed asset argument was seen, even when it is
// malformed or ambiguous: the caller must refuse rather than fall back to a
// destructive legacy close for a live managed terminal whose index is lost.
func ManagedLaunchIDFromArgv(argv []string, stateDir string) (string, bool) {
	root, _, err := indexRoot(stateDir)
	if err != nil {
		return "", true
	}
	id := ""
	seen := 0
	for i, arg := range argv {
		if arg != "-e" || i+1 >= len(argv) {
			continue
		}
		asset := argv[i+1]
		if filepath.Base(asset) != assetFileName {
			continue
		}
		dir := filepath.Dir(asset)
		base := filepath.Base(dir)
		if !strings.HasPrefix(base, "pishutdown-") {
			continue
		}
		seen++
		if len(base) != len("pishutdown-")+32 || !filepath.IsAbs(asset) {
			return "", true
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil || rel != base || !validLaunchID(strings.TrimPrefix(base, "pishutdown-")) {
			return "", true
		}
		candidate := strings.TrimPrefix(base, "pishutdown-")
		if id != "" && id != candidate {
			return "", true
		}
		id = candidate
	}
	if seen == 0 {
		return "", false
	}
	if seen != 1 || id == "" {
		return "", true
	}
	return id, true
}

// RecoverLaunch rebuilds a managed launch from an independently verified
// launch ID: the directory must be a real, unlinked directory under the
// state root and its own asset must carry the matching launch ID and path.
func RecoverLaunch(stateDir, launchID string) (*Launch, error) {
	if !validLaunchID(launchID) {
		return nil, fmt.Errorf("%w: invalid recovered launch id", ErrMismatched)
	}
	root, _, err := indexRoot(stateDir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "pishutdown-"+launchID)
	if err := safeDirWithin(root, dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("%w: recovered launch directory", ErrMismatched)
	}
	asset := filepath.Join(dir, assetFileName)
	f, err := platform.OpenRegularFileNoFollow(asset)
	if err != nil {
		return nil, fmt.Errorf("%w: recovered launch asset: %v", ErrUnreadable, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxAssetBytes+1))
	if err != nil || len(data) > maxAssetBytes {
		return nil, fmt.Errorf("%w: recovered launch asset is unreadable or oversized", ErrUnreadable)
	}
	text := string(data)
	start := strings.Index(text, assetConfigMarker)
	if start < 0 {
		return nil, fmt.Errorf("%w: recovered asset has no config", ErrMismatched)
	}
	rest := text[start+len(assetConfigMarker):]
	end := strings.Index(rest, ";")
	if end < 0 {
		return nil, fmt.Errorf("%w: recovered asset config is malformed", ErrMismatched)
	}
	var cfg extensionConfig
	if err := json.Unmarshal([]byte(rest[:end]), &cfg); err != nil || cfg.LaunchID != launchID || cfg.ChannelDir != dir {
		return nil, fmt.Errorf("%w: recovered asset identity does not match", ErrMismatched)
	}
	return &Launch{Dir: dir, AssetPath: asset, LaunchID: launchID}, nil
}

// indexRoot resolves the index directory only under the caller's known state
// root. A symlinked root, an escaping path and an empty root are refused.
func indexRoot(stateDir string) (root, dir string, err error) {
	if stateDir == "" {
		return "", "", ErrUnreadable
	}
	root, err = filepath.Abs(stateDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", "", fmt.Errorf("%w: state root is not a real directory", ErrUnreadable)
	}
	dir = filepath.Join(root, indexDirName)
	rel, err := filepath.Rel(root, dir)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("%w: index path escapes the state root", ErrUnreadable)
	}
	return root, dir, nil
}

// checkIndexDir refuses a pre-existing symlink or non-directory at the index
// path before any read, write or removal reaches it. With create it makes the
// restricted directory once; without it a missing directory is left missing
// so lookups report ErrNotManaged.
func checkIndexDir(root, dir string, create bool) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		if !create {
			return nil
		}
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: index directory: %v", ErrUnreadable, err)
		}
		info, err = os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: index directory is not a real directory", ErrUnreadable)
	}
	return nil
}

func indexPath(stateDir, address string) (string, error) {
	if address == "" || len(address) > maxAddressBytes {
		return "", fmt.Errorf("%w: invalid terminal address", ErrMismatched)
	}
	root, dir, err := indexRoot(stateDir)
	if err != nil {
		return "", err
	}
	if err := checkIndexDir(root, dir, false); err != nil {
		return "", err
	}
	// hex characters and a fixed suffix cannot escape the index directory.
	path := filepath.Join(dir, hex.EncodeToString([]byte(address))+".json")
	rel, err := filepath.Rel(dir, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: index filename", ErrUnreadable)
	}
	return path, nil
}

func validLaunchID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// safeDirWithin checks every component from the verified state root to the
// target directory on the opened-path side: a symlink anywhere in that chain
// would otherwise move a read or removal outside the state root.
func safeDirWithin(root, path string) error {
	if path == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: path is not absolute", ErrMismatched)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("%w: path escapes the state root", ErrMismatched)
	}
	if rel == "." {
		return nil
	}
	current := root
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink in launch path", ErrUnreadable)
		}
	}
	return nil
}

// RecordLaunch persists the launch ID keyed by the exact Core address after
// terminal.run returns it. The index entry is a bounded atomic restricted
// write, and a launch directory outside the state root is refused.
func RecordLaunch(stateDir, address string, launch *Launch) error {
	if launch == nil || !validLaunchID(launch.LaunchID) {
		return fmt.Errorf("%w: invalid launch id", ErrMismatched)
	}
	path, err := indexPath(stateDir, address)
	if err != nil {
		return err
	}
	root, _, err := indexRoot(stateDir)
	if err != nil {
		return err
	}
	if err := safeDirWithin(root, launch.Dir); err != nil {
		return err
	}
	info, err := os.Lstat(launch.Dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: launch directory is not a real directory", ErrMismatched)
	}
	if err := checkIndexDir(root, filepath.Dir(path), true); err != nil {
		return err
	}
	return writeBoundedJSONAtomic(path, indexRecord{
		Version:  indexRecordVersion,
		Address:  address,
		LaunchID: launch.LaunchID,
		Dir:      launch.Dir,
	})
}

// LookupLaunch reads the index for an exact Core address. A missing entry is
// ErrNotManaged (legacy close); an unreadable or malformed entry is a
// different error so the managed close can keep the worker and its state.
func LookupLaunch(stateDir, address string) (*Launch, error) {
	path, err := indexPath(stateDir, address)
	if err != nil {
		return nil, err
	}
	// Windows has no atomic no-follow open, so the read below refuses there
	// before it looks at the path. Soho never records a managed launch on
	// Windows: without this check, no pi worker could be closed.
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, ErrNotManaged
	}
	var rec indexRecord
	if err := readBoundedJSON(path, &rec); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotManaged
		}
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	root, _, err := indexRoot(stateDir)
	if err != nil || rec.Version != indexRecordVersion || rec.Address != address ||
		!validLaunchID(rec.LaunchID) || safeDirWithin(root, rec.Dir) != nil {
		return nil, fmt.Errorf("%w: %s", ErrMismatched, address)
	}
	info, err := os.Lstat(rec.Dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("%w: launch directory", ErrMismatched)
	}
	return &Launch{Dir: rec.Dir, AssetPath: filepath.Join(rec.Dir, assetFileName), LaunchID: rec.LaunchID}, nil
}

// DiscardLaunch removes only this launch's own data after a confirmed record
// removal, or a prepared launch after a real launch failure. It removes named
// files in the exact recorded directory and never recurses through a replaced
// root or a symlink.
func DiscardLaunch(stateDir, address string) error {
	path, err := indexPath(stateDir, address)
	if err != nil {
		return err
	}
	var rec indexRecord
	known := readBoundedJSON(path, &rec) == nil
	var first error
	if info, statErr := os.Lstat(path); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			first = fmt.Errorf("%w: symlinked index entry", ErrUnreadable)
		} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	if known {
		root, _, rootErr := indexRoot(stateDir)
		if rootErr == nil && rec.Address == address && validLaunchID(rec.LaunchID) && safeDirWithin(root, rec.Dir) == nil {
			if err := discardDir(root, rec.Dir); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// DiscardPrepared removes a prepared launch that was never indexed because
// terminal.run failed. It removes only named files in the exact launch
// directory under the state root, never a recursive walk through a replaced
// root or a symlink.
func DiscardPrepared(stateDir string, launch *Launch) error {
	if launch == nil {
		return nil
	}
	root, _, err := indexRoot(stateDir)
	if err != nil {
		return err
	}
	if err := safeDirWithin(root, launch.Dir); err != nil {
		return err
	}
	return discardDir(root, launch.Dir)
}

func discardDir(root, dir string) error {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}
	for _, name := range []string{assetFileName, identityFileName, requestFileName, receiptFileName} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	return os.Remove(dir)
}

func randomHex(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("pishutdown: random id: %w", err)
	}
	return hex.EncodeToString(b), nil
}
