package workerexit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// LegacyLaunch is the private binding of one newly allocated legacy Gemini
// pane. It is keyed by the exact wN:pN pane address and never becomes a user
// argument or a Core identity.
type LegacyLaunch struct {
	Root         string
	ID           string
	Workspace    string
	Identity     Identity
	Program      string
	ProgramID    string
	PGID         int
	ShellPID     int
	ShellStart   string
	Requested    bool
	PlannedOnly  bool
	Started      bool
	RootID       string
	ProofRootID  string
	ProofToken   string
	ProofVersion int
	LeafIDs      map[string]string
}

type legacyIndexRecord struct {
	Version      int               `json:"version"`
	Pane         string            `json:"pane"`
	Root         string            `json:"root"`
	ID           string            `json:"id"`
	Workspace    string            `json:"workspace"`
	Identity     Identity          `json:"identity"`
	Program      string            `json:"program"`
	ProgramID    string            `json:"program_id,omitempty"`
	PGID         int               `json:"pgid"`
	ShellPID     int               `json:"shell_pid,omitempty"`
	ShellStart   string            `json:"shell_start,omitempty"`
	Requested    bool              `json:"requested,omitempty"`
	PlannedOnly  bool              `json:"planned_only,omitempty"`
	Started      bool              `json:"started,omitempty"`
	RootID       string            `json:"root_id,omitempty"`
	ProofRootID  string            `json:"proof_root_id,omitempty"`
	ProofToken   string            `json:"proof_root_token,omitempty"`
	ProofVersion int               `json:"proof_version,omitempty"`
	LeafIDs      map[string]string `json:"leaf_ids,omitempty"`
}

const legacyIndexFilePrefix = "legacy-"

func legacyIndexPath(stateDir, pane string) (string, error) {
	root, err := indexRoot(stateDir)
	if err != nil {
		return "", err
	}
	if err := checkIndexDir(root, true); err != nil {
		return "", err
	}
	name := legacyIndexFilePrefix + strings.ReplaceAll(pane, ":", "-") + ".json"
	return filepath.Join(root, name), nil
}

// isProven reports whether the launch was prepared and carried creation-time
// proof through this design. Records written before the proof design decode
// and remain intact but are never adopted: they classify as unproven.
func isProven(launch *LegacyLaunch) bool {
	return launch != nil && launch.ProofVersion == legacyProofVersion &&
		launch.RootID != "" && launch.ProofRootID != ""
}

// PrepareLegacyLaunch allocates the short owned root, prepares the private
// gemini alias inside it and records the binding in the caller's registry.
func PrepareLegacyLaunch(stateDir, workspace, executable, program string) (*LegacyLaunch, error) {
	session, err := Prepare(stateDir, "gemini", workspace)
	if err != nil {
		return nil, err
	}
	if err := PrepareLegacyGeminiLauncher(session.Root, executable, program); err != nil {
		_ = os.RemoveAll(session.Root)
		return nil, err
	}
	launch := &LegacyLaunch{Root: session.Root, ID: session.ID, Workspace: workspace, Program: program, ProgramID: legacyProgramIDFromPath(program), PlannedOnly: true}
	CaptureLegacyAssetIDs(launch)
	return launch, nil
}

// RecordLegacyLaunch binds the exact pane and verified receipt to the
// prepared root. An unbound or ambiguous record is refused.
func RecordLegacyLaunch(stateDir, pane string, launch *LegacyLaunch) error {
	if !ValidLegacyTerminal(pane) || launch == nil || !validSessionFields(launch.Root, launch.ID) ||
		!ValidLegacyIdentity(launch.Identity) || launch.PGID <= 0 || launch.PGID != launch.Identity.SupervisorPID {
		return ErrMismatched
	}
	if _, err := checkRoot(launch.Root); err != nil {
		return err
	}
	path, err := legacyIndexPath(stateDir, pane)
	if err != nil {
		return err
	}
	return writeLegacyIndex(path, legacyIndexRecord{
		Version:      indexVersion,
		Pane:         pane,
		Root:         launch.Root,
		ID:           launch.ID,
		Workspace:    launch.Workspace,
		Identity:     launch.Identity,
		Program:      launch.Program,
		ProgramID:    launch.ProgramID,
		PGID:         launch.PGID,
		ShellPID:     launch.ShellPID,
		ShellStart:   launch.ShellStart,
		Requested:    launch.Requested,
		PlannedOnly:  launch.PlannedOnly,
		Started:      launch.Started,
		RootID:       launch.RootID,
		ProofRootID:  launch.ProofRootID,
		ProofToken:   launch.ProofToken,
		ProofVersion: launch.ProofVersion,
		LeafIDs:      launch.LeafIDs,
	})
}

func writeLegacyIndex(path string, rec legacyIndexRecord) error {
	body, err := json.Marshal(rec)
	if err != nil || len(body) >= maxIndexBytes {
		return ErrUnreadable
	}
	body = append(body, '\n')
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return ErrUnreadable
	}
	tmp := path + ".tmp-" + hex.EncodeToString(nonce)
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnreadable
	}
	info, statErr := file.Stat()
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if statErr != nil || writeErr != nil || closeErr != nil || os.Rename(tmp, path) != nil {
		if info != nil {
			if after, err := os.Lstat(tmp); err == nil && os.SameFile(info, after) {
				_ = os.Remove(tmp)
			}
		}
		return ErrUnreadable
	}
	return nil
}

// legacyIndexOpenHook is a nil-by-default fixture seam that observes the
// decoded index handle before the reader either returns it or closes it.
var legacyIndexOpenHook func(*os.File)

// openLegacyIndex reads the exact pane binding and keeps the decoded file
// pinned for callers that retire the generation after cleaning its assets.
func openLegacyIndex(stateDir, pane string) (*legacyIndex, error) {
	if !ValidLegacyTerminal(pane) {
		return nil, ErrMismatched
	}
	path, err := legacyIndexPath(stateDir, pane)
	if err != nil {
		return nil, err
	}
	// Preserve the unmanaged result when this platform has no no-follow
	// opener and no legacy index was ever created.
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotManaged
	} else if err != nil {
		return nil, ErrUnreadable
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotManaged
	}
	if err != nil {
		return nil, ErrUnreadable
	}
	index := &legacyIndex{path: path, file: file}
	if legacyIndexOpenHook != nil {
		legacyIndexOpenHook(file)
	}
	launch, err := index.read(pane)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	index.launch = launch
	return index, nil
}

type legacyIndex struct {
	path   string
	file   *os.File
	info   os.FileInfo
	launch *LegacyLaunch
}

func (index *legacyIndex) read(pane string) (*LegacyLaunch, error) {
	info, err := index.file.Stat()
	if err != nil || !legacyRegular0600OK(info) {
		return nil, ErrUnreadable
	}
	index.info = info
	data, err := io.ReadAll(io.LimitReader(index.file, int64(maxIndexBytes+1)))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, ErrUnreadable
	}
	var rec legacyIndexRecord
	if decodeExact(data, maxIndexBytes, &rec) != nil || index.checkPath() != nil {
		return nil, ErrUnreadable
	}
	if rec.Version != indexVersion ||
		rec.Pane != pane || !validSessionFields(rec.Root, rec.ID) || !ValidLegacyIdentity(rec.Identity) ||
		rec.PGID <= 0 || rec.PGID != rec.Identity.SupervisorPID {
		return nil, ErrMismatched
	}
	if _, err := checkRoot(rec.Root); err != nil {
		return nil, ErrMismatched
	}
	return &LegacyLaunch{
		Root: rec.Root, ID: rec.ID, Workspace: rec.Workspace,
		Identity: rec.Identity, Program: rec.Program, ProgramID: rec.ProgramID,
		PGID: rec.PGID, ShellPID: rec.ShellPID, ShellStart: rec.ShellStart,
		Requested: rec.Requested, PlannedOnly: rec.PlannedOnly, Started: rec.Started,
		RootID: rec.RootID, ProofRootID: rec.ProofRootID, ProofToken: rec.ProofToken, ProofVersion: rec.ProofVersion, LeafIDs: rec.LeafIDs,
	}, nil
}

func (index *legacyIndex) checkPath() error {
	after, err := os.Lstat(index.path)
	if err != nil {
		return err
	}
	if !legacyRegular0600OK(after) || !os.SameFile(index.info, after) ||
		after.Size() != index.info.Size() || !after.ModTime().Equal(index.info.ModTime()) {
		return ErrMismatched
	}
	return nil
}

func (index *legacyIndex) remove() error {
	err := index.checkPath()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(index.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// LookupLegacyLaunch reads the exact pane's private binding. A missing entry
// is ErrNotManaged; a malformed entry is distinct so it can never fall back.
// Earlier records remain readable and are classified as unproven.
func LookupLegacyLaunch(stateDir, pane string) (*LegacyLaunch, error) {
	index, err := openLegacyIndex(stateDir, pane)
	if err != nil {
		return nil, err
	}
	defer index.file.Close()
	return index.launch, nil
}

// RemoveLegacyLaunch removes only the record whose ID still matches the
// caller's verified launch. A replacement is preserved for its own owner.
func RemoveLegacyLaunch(stateDir, pane, id string) error {
	index, err := openLegacyIndex(stateDir, pane)
	if err != nil {
		return err
	}
	defer index.file.Close()
	if index.launch.ID != id {
		return ErrMismatched
	}
	return index.remove()
}

// DiscardLegacyLaunch retires one verified legacy launch. The index is
// removed only after successful cleanup and while the decoded file remains
// at its original path. Unproven assets and their index stay available.
func DiscardLegacyLaunch(stateDir, pane, id string) ([]string, error) {
	index, err := openLegacyIndex(stateDir, pane)
	if err != nil {
		return nil, err
	}
	defer index.file.Close()
	if index.launch.ID != id {
		return nil, ErrMismatched
	}
	if preserved := discardLegacyRoot(index.launch); len(preserved) != 0 {
		return preserved, nil
	}
	return nil, index.remove()
}

// CaptureLegacyAssetIDs records the root, the proof-directory and leaf
// identities of a prepared launch, once, at preparation. Later callers
// (bind, release, cleanup) never re-capture: the prepared identity is the
// only fact the record carries, and a record that never proved the root at
// preparation is never re-stamped by simply observing filenames.
func CaptureLegacyAssetIDs(launch *LegacyLaunch) {
	if launch == nil {
		return
	}
	launch.RootID = legacyNodeID(launch.Root)
	launch.ProofRootID = legacyNodeID(filepath.Join(launch.Root, legacyProofDirName))
	launch.ProofToken = ""
	launch.ProofVersion = 0
	if launch.ProofRootID != "" {
		// The dev:inode alone cannot survive inode reuse: the proof
		// directory is only pinned once a token leaf is written inside it.
		// A capture that cannot write the token leaves the record unproven
		// — an unpinable root never becomes a positive match.
		if token, err := legacyWriteProofToken(launch.Root); err == nil {
			launch.ProofToken = token
			launch.ProofVersion = legacyProofVersion
		}
	}
	launch.LeafIDs = make(map[string]string)
	for _, leaf := range legacyOwnedLeafNames() {
		launch.LeafIDs[leaf] = legacyNodeID(filepath.Join(launch.Root, leaf))
	}
}

func legacyOwnedLeafNames() []string {
	return []string{
		LegacyChildIdentityFile, legacyGeminiLaunchFile, LegacyCompletionFile,
		ReceiptFile, SocketFile, claimName, "gemini",
	}
}

// VerifyLegacyAssetIDs checks that the owned root and every recorded leaf
// still carry the creation-time proof pinned at preparation. A record
// written before the proof design, a proof directory that fails the recorded
// dev:inode and token pair, or a leaf whose proof link does not match the
// leaf are not positive matches; the late completion leaf is bound only
// after it is read.
func VerifyLegacyAssetIDs(launch *LegacyLaunch) bool {
	if launch == nil || !isProven(launch) {
		return false
	}
	root, err := checkRoot(launch.Root)
	if err != nil {
		return false
	}
	if legacyNodeID(root) != launch.RootID {
		return false
	}
	if _, err := legacyProofDirInfo(root); err != nil {
		return false
	}
	if legacyNodeID(filepath.Join(root, legacyProofDirName)) != launch.ProofRootID {
		return false
	}
	dir, err := legacyProofRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	// The dev:inode match alone cannot survive inode reuse: the proof
	// directory only verifies when it still carries the token leaf the
	// producer pinned inside the original.
	if !legacyProofTokenMatches(dir, launch.ProofToken) {
		return false
	}
	for _, leaf := range legacyOwnedLeafNames() {
		info, lerr := dir.Lstat(leaf)
		if lerr != nil {
			if leaf == LegacyCompletionFile && errors.Is(lerr, os.ErrNotExist) {
				continue
			}
			return false
		}
		if !legacyLeafTypeModeOK(leaf, info) {
			return false
		}
		if err := legacyVerifyProofPair(dir, leaf); err != nil {
			return false
		}
	}
	return true
}

// legacyLeafTypeModeOK applies the exact type/mode/owner checks the
// supervisor publishes: a regular 0600 file, a 0600 socket, a 0700 claim
// directory or a symlink.
func legacyLeafTypeModeOK(leaf string, info os.FileInfo) bool {
	switch leaf {
	case claimName:
		return info.IsDir() && info.Mode().Perm() == 0o700 && owned(info)
	case "gemini":
		return info.Mode()&os.ModeSymlink != 0 && owned(info)
	case SocketFile:
		return info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0o600 && owned(info)
	default:
		return info.Mode().IsRegular() && info.Mode().Perm() == 0o600 && owned(info)
	}
}

// BindLegacyCompletionID adds only the positively verified completion inode
// to the index. It never replaces the root or any identity pinned at admission
// and refuses an already recorded but different completion inode.
func BindLegacyCompletionID(ctx context.Context, stateDir, pane, id string) error {
	launch, err := LookupLegacyLaunch(stateDir, pane)
	if err != nil || launch.ID != id || !VerifyLegacyAssetIDs(launch) {
		return ErrMismatched
	}
	path := filepath.Join(launch.Root, LegacyCompletionFile)
	inode := legacyNodeID(path)
	if inode == "" {
		return ErrUnavailable
	}
	completion, err := ReadLegacyCompletion(ctx, launch.Root)
	if err != nil || completion.Identity != launch.Identity {
		return ErrInvalid
	}
	if legacyNodeID(path) != inode || !VerifyLegacyAssetIDs(launch) {
		return ErrMismatched
	}
	if launch.LeafIDs == nil {
		launch.LeafIDs = make(map[string]string)
	}
	// The recorded LeafIDs are a compat field from the pre-proof format and
	// never gate a destructive cleanup; the producer proof is the only
	// identity that decides between the original and a same-type replacement.
	launch.LeafIDs[LegacyCompletionFile] = inode
	return RecordLegacyLaunch(stateDir, pane, launch)
}

// discardLegacyRoot removes only leaves whose creation-time proof still
// matches, never recursively, and returns the names it preserved. It refuses
// up front on an unknown or replaced root and on a missing or mismatched
// private proof directory — a mismatch is the recorded dev:inode, the
// pinned token leaf, the type, mode or ownership disagreeing — and it never
// runs on an asset it cannot verify.
// A confirmed missing name is skipped; an unreadable path is preserved. The
// root and the proof directory are re-checked before their contents are
// cleared, and the index removal stays with the caller.
func discardLegacyRoot(launch *LegacyLaunch) (preserved []string) {
	root, err := checkRoot(launch.Root)
	if err != nil {
		return []string{"root"}
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return []string{"root"}
	}
	if !isProven(launch) || legacyNodeID(root) != launch.RootID {
		return []string{"root"}
	}
	proofPath := filepath.Join(root, legacyProofDirName)
	proofInfo, proofLerr := os.Lstat(proofPath)
	if proofLerr != nil {
		if !errors.Is(proofLerr, os.ErrNotExist) {
			return []string{"root"}
		}
		// A confirmed-missing proof directory cannot authenticate any present
		// leaf: report the leaves actually present, truthfully, and keep the
		// index. An empty root with no durable proof is kept as well — the
		// recorded RootID alone never retires it.
		if preserved := legacyPresentLeafNames(root); len(preserved) != 0 {
			return preserved
		}
		return []string{"root"}
	}
	if !proofInfo.IsDir() || proofInfo.Mode()&os.ModeSymlink != 0 ||
		proofInfo.Mode().Perm() != 0o700 || !owned(proofInfo) ||
		legacyNodeID(proofPath) != launch.ProofRootID {
		// A present but mismatched proof directory is reported as itself,
		// plus the leaves that are actually present.
		preserved := []string{legacyProofDirName}
		return append(preserved, legacyPresentLeafNames(root)...)
	}
	dir, err := legacyProofRoot(root)
	if err != nil {
		return []string{"root"}
	}
	defer dir.Close()
	openedRoot, err := dir.Stat(".")
	if err != nil || !os.SameFile(rootInfo, openedRoot) {
		return []string{"root"}
	}
	openedProof, err := dir.Lstat(legacyProofDirName)
	if err != nil || !os.SameFile(proofInfo, openedProof) {
		return []string{legacyProofDirName}
	}
	if !legacyProofTokenMatches(dir, launch.ProofToken) {
		// The recorded dev:inode matched but the token leaf does not: a
		// same-name replacement that reused the freed inode cannot present
		// the token the original held. Report it as the mismatched proof
		// directory it is, plus the leaves that are actually present.
		preserved := []string{legacyProofDirName}
		return append(preserved, legacyPresentLeafNames(root)...)
	}
	for _, leaf := range legacyOwnedLeafNames() {
		info, lerr := dir.Lstat(leaf)
		if lerr != nil {
			// Confirmed missing (e.g. a missing late completion) is
			// skipped; an unreadable path is never guessed.
			if errors.Is(lerr, os.ErrNotExist) {
				continue
			}
			preserved = append(preserved, leaf)
			continue
		}
		if !legacyLeafTypeModeOK(leaf, info) {
			preserved = append(preserved, leaf)
			continue
		}
		if leaf == claimName {
			if err := legacyClaimLeafDiscard(dir, info, rootInfo, root); err != nil {
				preserved = append(preserved, leaf)
				continue
			}
			continue
		}
		if err := legacyVerifyProofPair(dir, leaf); err != nil {
			preserved = append(preserved, leaf)
			continue
		}
		if err := dir.Remove(leaf); err != nil {
			preserved = append(preserved, leaf)
			continue
		}
	}
	if len(preserved) > 0 {
		return preserved
	}
	// Re-check the recorded root and proof directory identities before
	// clearing anything under them.
	curRoot, err := os.Lstat(root)
	if err != nil || !os.SameFile(curRoot, rootInfo) {
		return []string{"root"}
	}
	curProof, err := os.Lstat(filepath.Join(root, legacyProofDirName))
	if err != nil || !os.SameFile(curProof, proofInfo) {
		return []string{legacyProofDirName}
	}
	// Keep the proof directory available for a retry while a foreign
	// entry keeps the root alive.
	entries, err := os.ReadDir(root)
	if err != nil {
		return []string{"root"}
	}
	for _, entry := range entries {
		if entry.Name() != legacyProofDirName {
			preserved = append(preserved, entry.Name())
		}
	}
	if len(preserved) != 0 {
		return preserved
	}
	for _, name := range legacyProofNames() {
		_ = dir.Remove(legacyProofDirName + "/" + name)
	}
	_ = dir.Remove(legacyProofDirName + "/" + legacyProofTokenName)
	if err := dir.Remove(legacyProofDirName); err != nil {
		if entries, rerr := os.ReadDir(filepath.Join(root, legacyProofDirName)); rerr == nil {
			for _, entry := range entries {
				preserved = append(preserved, legacyProofDirName+"/"+entry.Name())
			}
		} else {
			preserved = append(preserved, legacyProofDirName)
		}
		return preserved
	}
	// Re-check the active root path before final removal.
	return discardLegacyRootEmpty(root, rootInfo)
}

// discardLegacyRootEmpty removes the recorded, owned root once it is
// confirmed empty, after the root identity has been re-checked. Foreign or
// unreadable entries are listed; the root is kept only while something
// remains or the root could not be verified.
func discardLegacyRootEmpty(root string, rootInfo os.FileInfo) (preserved []string) {
	finalRoot, err := os.Lstat(root)
	if err != nil || !os.SameFile(finalRoot, rootInfo) {
		return []string{"root"}
	}
	entries, rerr := os.ReadDir(root)
	if rerr != nil {
		return []string{"root"}
	}
	if len(entries) != 0 {
		for _, entry := range entries {
			preserved = append(preserved, entry.Name())
		}
		return preserved
	}
	if err := os.Remove(root); err != nil {
		if entries, rerr := os.ReadDir(root); rerr == nil && len(entries) != 0 {
			for _, entry := range entries {
				preserved = append(preserved, entry.Name())
			}
			return preserved
		}
		return []string{"root"}
	}
	return nil
}

// legacyRegular0600OK reports whether info is a regular 0600 file owned by
// this user, for the claim marker.
func legacyRegular0600OK(info os.FileInfo) bool {
	return info != nil && info.Mode().IsRegular() && info.Mode().Perm() == 0o600 && owned(info)
}

// legacyClaimAfterMarkerHook is a deterministic same-package seam invoked
// inside the claim-leaf cleanup after the producer's marker is removed and
// before the directory is removed, so tests can exercise the restore path.
var legacyClaimAfterMarkerHook func()

// legacyPresentLeafNames lists the owned leaves that are actually present at
// the root right now. It reports existence, never proof.
func legacyPresentLeafNames(root string) []string {
	var names []string
	for _, leaf := range legacyOwnedLeafNames() {
		if _, err := os.Lstat(filepath.Join(root, leaf)); !errors.Is(err, os.ErrNotExist) {
			names = append(names, leaf)
		}
	}
	return names
}

// legacyClaimLeafDiscard retires one claim leaf: it verifies the directory
// contents before consuming the marker, removes the marker only while it is
// the exact inode the producer created, keeps the marker's proof link until
// the directory is retired, and restores the original marker from the
// retained proof when the directory cannot be removed but still matches its
// pinned identity. A claim directory without its marker, empty or not, is
// preserved: nothing recorded proves which directory the producer created.
func legacyClaimLeafDiscard(dir *os.Root, leafInfo os.FileInfo, rootInfo os.FileInfo, root string) error {
	curRoot, err := os.Lstat(root)
	if err != nil || !os.SameFile(curRoot, rootInfo) {
		return ErrUnavailable
	}
	markerPath := claimName + "/" + legacyClaimMarkerName
	entries, err := os.ReadDir(filepath.Join(root, claimName))
	if err != nil {
		return ErrUnavailable
	}
	if len(entries) == 0 {
		// An empty claim directory without the producer's marker is never
		// adopted: leafInfo was observed by this cleanup, so it cannot prove
		// that the directory is the one the producer created, and the
		// retained marker proof pins only the marker's inode. Preserve it
		// for the operator.
		return ErrUnavailable
	}
	if len(entries) != 1 || entries[0].Name() != legacyClaimMarkerName {
		// An unexpected entry alongside the producer's marker refuses the
		// removal: nothing is consumed and both marker names stay.
		return ErrUnavailable
	}
	info, err := dir.Lstat(markerPath)
	if err != nil || !legacyRegular0600OK(info) {
		return ErrUnavailable
	}
	proofName, ok := legacyProofName(claimName)
	if !ok {
		return ErrUnavailable
	}
	proofPath := legacyProofDirName + "/" + proofName
	proofInfo, err := dir.Lstat(proofPath)
	if err != nil || !os.SameFile(proofInfo, info) {
		return ErrUnavailable
	}
	if err := dir.Remove(markerPath); err != nil {
		return ErrUnavailable
	}
	if legacyClaimAfterMarkerHook != nil {
		legacyClaimAfterMarkerHook()
	}
	after, err := dir.Lstat(claimName)
	if err != nil || !os.SameFile(leafInfo, after) {
		// The directory was replaced mid-cleanup: the unproven path is
		// preserved, and the retained proof is left alone.
		return ErrUnavailable
	}
	if err := dir.Remove(claimName); err != nil {
		// Restore the original marker from the retained proof link, only
		// while the directory still matches its pinned identity. Otherwise
		// preserve the unproven path and leave the proof retained.
		after, lerr := dir.Lstat(claimName)
		if lerr == nil && os.SameFile(leafInfo, after) {
			if _, lerr := dir.Lstat(markerPath); errors.Is(lerr, os.ErrNotExist) {
				_ = dir.Link(proofPath, markerPath)
			}
		}
		return ErrUnavailable
	}
	// The directory is retired; drop the stale marker proof link.
	_ = legacyRemoveProofLink(dir, proofName, info)
	return nil
}

// legacyProofNames returns the allowlisted proof link names, deduplicated.
func legacyProofNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, name := range legacyProofLeafNames {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// DiscardLegacyPlannedRoot removes a root prepared for a launch that never
// started. An unknown or possibly live root is kept for recovery.
func DiscardLegacyPlannedRoot(launch *LegacyLaunch) (preserved []string) {
	if launch == nil || !launch.PlannedOnly || launch.Started {
		return nil
	}
	return discardLegacyRoot(launch)
}
