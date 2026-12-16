package workerexit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/transport"
)

// Session is the private ownership record for one managed native worker-exit
// launch. It is keyed by the exact Core address only after terminal.run, and
// it never becomes a public terminal argument.
type Session struct {
	// Root is the short exclusive supervisor directory prepared before
	// terminal.run.
	Root string `json:"root"`
	// ID is the random per-launch identifier of the prepared root.
	ID string `json:"id"`
	// Kind is the assistant kind whose CLI the supervisor owns.
	Kind string `json:"kind"`
	// Workspace is the caller's session label the launch was prepared under.
	Workspace string `json:"workspace"`
	// Requested records that an exact cooperative request was acknowledged by
	// the private socket, so an already-finished abnormal code can be
	// classified. It is written only after a positive acknowledgement.
	Requested bool `json:"requested,omitempty"`
	// Identity is the immutable Core record identity observed at the launch.
	// It carries no raw argv, only a digest of it.
	Identity transport.CoreRecordID `json:"identity"`
}

const (
	indexDirName  = "workerexit"
	indexVersion  = 1
	rootPrefix    = "wx-"
	rootParent    = "/tmp"
	maxIndexBytes = 4096
	maxIndexFiles = 256
	rootIDBytes   = 16
	// testRootPrefixEnv is the test-only override for the root directory
	// prefix Prepare creates. Production runs never set it.
	testRootPrefixEnv = "SOHO_WORKEREXIT_TEST_PREFIX"
)

var (
	// ErrNotManaged means the exact address has no managed launch index.
	ErrNotManaged = errors.New("workerexit: no managed launch for terminal")
	// ErrUnreadable marks an index that cannot be read as a bounded private file.
	ErrUnreadable = errors.New("workerexit: launch index unreadable")
	// ErrMismatched marks an index whose version, address or root is wrong.
	ErrMismatched = errors.New("workerexit: launch index mismatched")
)

type indexRecord struct {
	Version   int                    `json:"version"`
	Address   string                 `json:"address"`
	Root      string                 `json:"root"`
	ID        string                 `json:"id"`
	Kind      string                 `json:"kind"`
	Workspace string                 `json:"workspace"`
	Requested bool                   `json:"requested,omitempty"`
	Identity  transport.CoreRecordID `json:"identity"`
}

// Prepare allocates a unique, short, 0700 owned root before terminal.run. The
// root is a system temp directory so its Unix socket name stays within the
// platform sun_path limit; the caller's state root keeps only the private
// index that correlates it with the exact Core address.
func Prepare(stateDir, kind, workspace string) (*Session, error) {
	prefix, err := prepareRootPrefix()
	if err != nil {
		return nil, err
	}
	root, err := indexRoot(stateDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(rootParent, prefix)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	idBytes := make([]byte, rootIDBytes)
	if _, err := rand.Read(idBytes); err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	return &Session{Root: dir, ID: hex.EncodeToString(idBytes), Kind: kind, Workspace: workspace}, nil
}

// prepareRootPrefix resolves the directory prefix for a new root. The
// SOHO_WORKEREXIT_TEST_PREFIX environment variable is a test-only override:
// when set it must still start with the owned wx- prefix (and carry no path
// separator or glob), so test roots stay recognizable to ValidRoot and to
// the gc scan. An override whose longest possible root would exceed
// MaxRootBytes is also refused, so Prepare never returns a root no consumer
// accepts. MkdirTemp appends a decimal suffix of at most 10 digits (a
// uint32), so the longest root is rootParent + "/" + prefix + 10 digits.
// Unset keeps the production default byte for byte.
func prepareRootPrefix() (string, error) {
	prefix, set := os.LookupEnv(testRootPrefixEnv)
	if !set {
		return rootPrefix, nil
	}
	if !strings.HasPrefix(prefix, rootPrefix) || strings.ContainsAny(prefix, `/\`) || strings.Contains(prefix, "*") {
		return "", fmt.Errorf("workerexit: %s must start with %q and contain no path separator or glob star: %q", testRootPrefixEnv, rootPrefix, prefix)
	}
	if len(rootParent)+1+len(prefix)+10 > MaxRootBytes {
		return "", fmt.Errorf("workerexit: %s too long: %q", testRootPrefixEnv, prefix)
	}
	return prefix, nil
}

// RecordLaunch binds a prepared root to the exact address returned by
// terminal.run. It refuses an address or root that does not match the strict
// index and root shapes.
func RecordLaunch(stateDir, address string, launch *Session) error {
	if !ValidTerminal(address) || launch == nil || !validSession(launch) {
		return ErrMismatched
	}
	root, err := indexRoot(stateDir)
	if err != nil {
		return err
	}
	if err := checkIndexDir(root, true); err != nil {
		return err
	}
	if _, err := checkRoot(launch.Root); err != nil {
		return err
	}
	return writeIndex(indexPathOf(root, address), indexRecord{
		Version:   indexVersion,
		Address:   address,
		Root:      launch.Root,
		ID:        launch.ID,
		Kind:      launch.Kind,
		Workspace: launch.Workspace,
		Requested: launch.Requested,
		Identity:  launch.Identity,
	})
}

// LookupLaunch reads the exact address's private binding. A missing entry is
// ErrNotManaged; a malformed or unusable entry is a different error so a
// managed marker can never silently fall back to a hard close.
func LookupLaunch(stateDir, address string) (*Session, error) {
	if !ValidTerminal(address) {
		return nil, ErrMismatched
	}
	root, err := indexRoot(stateDir)
	if err != nil {
		return nil, err
	}
	var rec indexRecord
	if err := readIndex(indexPathOf(root, address), &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotManaged
		}
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if rec.Version != indexVersion || rec.Address != address || !validSessionFields(rec.Root, rec.ID) {
		return nil, fmt.Errorf("%w: %s", ErrMismatched, address)
	}
	if _, err := checkRoot(rec.Root); err != nil {
		return nil, fmt.Errorf("%w: launch root for %s", ErrMismatched, address)
	}
	return &Session{Root: rec.Root, ID: rec.ID, Kind: rec.Kind, Workspace: rec.Workspace, Requested: rec.Requested, Identity: rec.Identity}, nil
}

// MarkRequested persists that one exact cooperative request was positively
// acknowledged by the private socket for this address. It is called only
// after a successful acknowledgement; a later already-finished abnormal exit
// can then be classified as cooperative instead of an unproven departure.
func MarkRequested(stateDir, address string) error {
	launch, err := LookupLaunch(stateDir, address)
	if err != nil {
		return err
	}
	launch.Requested = true
	return RecordLaunch(stateDir, address, launch)
}

// RecoverLaunch reads the known wrapper shape from a Core record's argv and
// returns the indexed session whose root it names. The bool reports whether a
// managed wrapper marker was seen at all: a marker with no usable index is an
// error for the caller, never an unmanaged fallback.
func RecoverLaunch(stateDir string, argv []string) (*Session, bool, error) {
	root, err := indexRoot(stateDir)
	if err != nil {
		return nil, false, err
	}
	marker := -1
	for i, arg := range argv {
		if arg == Mode {
			if marker >= 0 {
				return nil, true, fmt.Errorf("%w: repeated wrapper marker", ErrMismatched)
			}
			marker = i
		}
	}
	if marker < 0 {
		return nil, false, nil
	}
	if marker+3 >= len(argv) || argv[marker+1] != "--root" || argv[marker+3] != "--" {
		return nil, true, fmt.Errorf("%w: malformed wrapper argv", ErrMismatched)
	}
	dir := argv[marker+2]
	if _, err := checkRoot(dir); err != nil {
		return nil, true, fmt.Errorf("%w: wrapper root", ErrMismatched)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if len(entries) > maxIndexFiles {
		return nil, true, fmt.Errorf("%w: too many index entries", ErrUnreadable)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		var rec indexRecord
		if readIndex(path, &rec) != nil || rec.Root != dir || !validSessionFields(rec.Root, rec.ID) {
			continue
		}
		if _, err := checkRoot(rec.Root); err != nil {
			return nil, true, fmt.Errorf("%w: indexed wrapper root", ErrMismatched)
		}
		return &Session{Root: rec.Root, ID: rec.ID, Kind: rec.Kind, Workspace: rec.Workspace, Requested: rec.Requested, Identity: rec.Identity}, true, nil
	}
	return nil, true, fmt.Errorf("%w: no index for wrapper root", ErrMismatched)
}

// ErrUnprovenAssets marks an owned root whose adapter assets cannot be
// distinguished from a same-shape replacement after a forced close. No such
// asset may be removed without creation-time identity evidence.
var ErrUnprovenAssets = errors.New("workerexit: adapter assets preserved; creation-time ownership proof unavailable")

// UnprovenAssets carries the exact root that was preserved, so the public
// release path can print an actionable diagnostic. It matches ErrUnprovenAssets
// through errors.Is without copying any asset content into the message.
type UnprovenAssets struct{ Root string }

func (e *UnprovenAssets) Error() string {
	return "workerexit: adapter assets at " + e.Root + " preserved; creation-time ownership proof unavailable"
}

func (e *UnprovenAssets) Is(target error) bool { return target == ErrUnprovenAssets }

// checkAdapterLeavesHook reports whether adapter-specific leaves remain in an
// owned root read from the verified index. The unix OpenCode runtime installs
// the detection; other platforms keep the safe no-op. It never deletes: a
// cleanup-time name/owner/mode observation cannot prove creation-time
// identity, so every such leaf is preserved for inspection.
var checkAdapterLeavesHook = func(string) error { return nil }

// DiscardLaunch removes only the index and the owned leaves of this exact
// launch after a proven Core record removal. It never walks a replaced root.
func DiscardLaunch(stateDir, address string) error {
	root, err := indexRoot(stateDir)
	if err != nil {
		return err
	}
	path := indexPathOf(root, address)
	var rec indexRecord
	known := readIndex(path, &rec) == nil
	var first error
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			first = fmt.Errorf("%w: symlinked index", ErrUnreadable)
		} else if err := os.Remove(path); err != nil && first == nil {
			first = err
		}
	}
	if known && validSessionFields(rec.Root, rec.ID) {
		// The index has already been removed at this point. An unproved
		// adapter leaf keeps its root and is reported; it is never guessed at.
		if err := checkAdapterLeavesHook(rec.Root); err != nil && first == nil {
			first = err
		}
		if err := discardRoot(rec.Root); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// DiscardPrepared removes a root that never reached terminal.run.
func DiscardPrepared(stateDir string, launch *Session) error {
	if launch == nil || !validSession(launch) {
		return nil
	}
	if _, err := indexRoot(stateDir); err != nil {
		return err
	}
	// No heuristic adapter-leaf cleanup here: a prepared root that never
	// reached a worker keeps every leaf it owns.
	return discardRoot(launch.Root)
}

func discardRoot(dir string) error {
	if _, err := checkRoot(dir); err != nil {
		return err
	}
	for _, leaf := range []string{SocketFile, ReceiptFile, ReceiptFile + ".tmp", claimName} {
		_ = os.Remove(filepath.Join(dir, leaf))
	}
	return os.Remove(dir)
}

func validSession(s *Session) bool {
	return s != nil && validSessionFields(s.Root, s.ID)
}

func validSessionFields(root, id string) bool {
	return ValidRoot(root) && len(id) == 2*rootIDBytes && ValidNonce(id)
}

// ValidRoot reports whether root has the short owned shape Prepare creates.
// It is a pure path check so the backend can validate a launch request on any
// platform before it resolves or wraps an executable.
func ValidRoot(root string) bool {
	return filepath.IsAbs(root) && filepath.Dir(root) == rootParent &&
		strings.HasPrefix(filepath.Base(root), rootPrefix) && len(root) <= MaxRootBytes
}

func indexRoot(stateDir string) (string, error) {
	if stateDir == "" {
		return "", ErrUnreadable
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return "", ErrUnreadable
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", ErrUnreadable
	}
	return filepath.Join(abs, indexDirName), nil
}

func checkIndexDir(root string, create bool) error {
	if create {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return err
		}
	}
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return ErrUnreadable
	}
	return nil
}

func indexPathOf(root, address string) string {
	return filepath.Join(root, address+".json")
}

func writeIndex(path string, rec indexRecord) error {
	body, err := json.Marshal(rec)
	if err != nil || len(body) >= maxIndexBytes {
		return ErrUnreadable
	}
	body = append(body, '\n')
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnreadable
	}
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp)
		return ErrUnreadable
	}
	return nil
}

func readIndex(path string, rec *indexRecord) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		return ErrUnreadable
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, int64(maxIndexBytes+1)))
	if err != nil {
		return err
	}
	if decodeExact(data, maxIndexBytes, rec) != nil {
		return ErrMismatched
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, after) || after.Size() != info.Size() {
		return ErrUnreadable
	}
	return nil
}
