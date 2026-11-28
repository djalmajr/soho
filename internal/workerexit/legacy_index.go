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
)

// LegacyLaunch is the private binding of one newly allocated legacy Gemini
// pane. It is keyed by the exact wN:pN pane address and never becomes a user
// argument or a Core identity.
type LegacyLaunch struct {
	Root        string
	ID          string
	Workspace   string
	Identity    Identity
	Program     string
	ProgramID   string
	PGID        int
	ShellPID    int
	ShellStart  string
	Requested   bool
	PlannedOnly bool
	Started     bool
	RootID      string
	LeafIDs     map[string]string
}

type legacyIndexRecord struct {
	Version     int               `json:"version"`
	Pane        string            `json:"pane"`
	Root        string            `json:"root"`
	ID          string            `json:"id"`
	Workspace   string            `json:"workspace"`
	Identity    Identity          `json:"identity"`
	Program     string            `json:"program"`
	ProgramID   string            `json:"program_id,omitempty"`
	PGID        int               `json:"pgid"`
	ShellPID    int               `json:"shell_pid,omitempty"`
	ShellStart  string            `json:"shell_start,omitempty"`
	Requested   bool              `json:"requested,omitempty"`
	PlannedOnly bool              `json:"planned_only,omitempty"`
	Started     bool              `json:"started,omitempty"`
	RootID      string            `json:"root_id,omitempty"`
	LeafIDs     map[string]string `json:"leaf_ids,omitempty"`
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
		Version:     indexVersion,
		Pane:        pane,
		Root:        launch.Root,
		ID:          launch.ID,
		Workspace:   launch.Workspace,
		Identity:    launch.Identity,
		Program:     launch.Program,
		ProgramID:   launch.ProgramID,
		PGID:        launch.PGID,
		ShellPID:    launch.ShellPID,
		ShellStart:  launch.ShellStart,
		Requested:   launch.Requested,
		PlannedOnly: launch.PlannedOnly,
		Started:     launch.Started,
		RootID:      launch.RootID,
		LeafIDs:     launch.LeafIDs,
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

func readLegacyIndex(path string, rec *legacyIndexRecord) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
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

// LookupLegacyLaunch reads the exact pane's private binding. A missing entry
// is ErrNotManaged; a malformed entry is distinct so it can never fall back.
func LookupLegacyLaunch(stateDir, pane string) (*LegacyLaunch, error) {
	if !ValidLegacyTerminal(pane) {
		return nil, ErrMismatched
	}
	path, err := legacyIndexPath(stateDir, pane)
	if err != nil {
		return nil, err
	}
	var rec legacyIndexRecord
	if err := readLegacyIndex(path, &rec); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotManaged
		}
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
	return &LegacyLaunch{Root: rec.Root, ID: rec.ID, Workspace: rec.Workspace, Identity: rec.Identity, Program: rec.Program, ProgramID: rec.ProgramID, PGID: rec.PGID, ShellPID: rec.ShellPID, ShellStart: rec.ShellStart, Requested: rec.Requested, PlannedOnly: rec.PlannedOnly, Started: rec.Started, RootID: rec.RootID, LeafIDs: rec.LeafIDs}, nil
}

// RemoveLegacyLaunch removes only the record whose ID still matches the
// caller's verified launch. A replacement is preserved for its own owner.
func RemoveLegacyLaunch(stateDir, pane, id string) error {
	launch, err := LookupLegacyLaunch(stateDir, pane)
	if err != nil {
		return err
	}
	if launch.ID != id {
		return ErrMismatched
	}
	path, err := legacyIndexPath(stateDir, pane)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// DiscardLegacyLaunch retires one verified legacy launch: the index is removed
// only when its ID still matches, then the exact owned leaves and the now-empty
// root are removed. A replaced or unexpected leaf is preserved and named in
// the returned list; no recursion follows a replacement.
func DiscardLegacyLaunch(stateDir, pane, id string) (preserved []string, err error) {
	launch, err := LookupLegacyLaunch(stateDir, pane)
	if err != nil {
		return nil, err
	}
	if launch.ID != id {
		return nil, ErrMismatched
	}
	path, err := legacyIndexPath(stateDir, pane)
	if err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	root, err := checkRoot(launch.Root)
	if err != nil {
		return nil, err
	}
	if launch.RootID != "" && legacyNodeID(root) != launch.RootID {
		return legacyOwnedLeafNames(), nil
	}
	type leafKind int
	const (
		regularLeaf leafKind = iota
		socketLeaf
		directoryLeaf
		symlinkLeaf
	)
	for _, leaf := range []struct {
		name string
		kind leafKind
	}{
		{LegacyCompletionFile, regularLeaf},
		{legacyGeminiLaunchFile, regularLeaf},
		{LegacyChildIdentityFile, regularLeaf},
		{ReceiptFile, regularLeaf},
		{SocketFile, socketLeaf},
		{claimName, directoryLeaf},
		{"gemini", symlinkLeaf},
	} {
		leafPath := filepath.Join(root, leaf.name)
		info, statErr := os.Lstat(leafPath)
		if statErr != nil {
			continue
		}
		match := false
		switch leaf.kind {
		case regularLeaf:
			match = info.Mode().IsRegular() && info.Mode().Perm() == 0o600 && owned(info)
		case socketLeaf:
			match = info.Mode()&os.ModeSocket != 0 && info.Mode().Perm() == 0o600 && owned(info)
		case directoryLeaf:
			match = info.IsDir() && info.Mode().Perm() == 0o700 && owned(info)
		case symlinkLeaf:
			match = info.Mode()&os.ModeSymlink != 0 && owned(info)
		}
		recorded := launch.LeafIDs[leaf.name]
		if !match || recorded == "" || legacyNodeID(leafPath) != recorded {
			preserved = append(preserved, leaf.name)
			continue
		}
		if removeErr := os.Remove(leafPath); removeErr != nil {
			preserved = append(preserved, leaf.name)
		}
	}
	// The root is removed only when nothing unexpected remains.
	if len(preserved) == 0 {
		if entries, readErr := os.ReadDir(root); readErr == nil && len(entries) != 0 {
			for _, entry := range entries {
				preserved = append(preserved, entry.Name())
			}
		}
	}
	if len(preserved) == 0 {
		_ = os.Remove(root)
	}
	return preserved, nil
}

// CaptureLegacyAssetIDs records the root and leaf inode identities of a
// prepared launch. It is called on admission and again after a completion
// artifact is published, so cleanup can distinguish exact leaves from
// same-type replacements.
func CaptureLegacyAssetIDs(launch *LegacyLaunch) {
	if launch == nil {
		return
	}
	launch.RootID = legacyNodeID(launch.Root)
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

// RefreshLegacyAssetIDs rewrites the index with the current exact leaf IDs
// after a verified completion artifact appears.
func RefreshLegacyAssetIDs(stateDir, pane, id string) error {
	launch, err := LookupLegacyLaunch(stateDir, pane)
	if err != nil || launch.ID != id {
		return ErrMismatched
	}
	CaptureLegacyAssetIDs(launch)
	return RecordLegacyLaunch(stateDir, pane, launch)
}

// VerifyLegacyAssetIDs checks that the owned root and every recorded leaf
// still carry the identity pinned at admission. An unrecorded leaf is not a
// positive match; the late completion leaf is bound only after it is read.
func VerifyLegacyAssetIDs(launch *LegacyLaunch) bool {
	if launch == nil || launch.RootID == "" || legacyNodeID(launch.Root) != launch.RootID {
		return false
	}
	for _, leaf := range legacyOwnedLeafNames() {
		if leaf == LegacyCompletionFile {
			continue
		}
		recorded := launch.LeafIDs[leaf]
		if recorded == "" || legacyNodeID(filepath.Join(launch.Root, leaf)) != recorded {
			return false
		}
	}
	return true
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
	if existing := launch.LeafIDs[LegacyCompletionFile]; existing != "" && existing != inode {
		return ErrMismatched
	}
	launch.LeafIDs[LegacyCompletionFile] = inode
	return RecordLegacyLaunch(stateDir, pane, launch)
}

// discardLegacyRoot removes only leaves whose pinned identity still matches,
// never recursively, and returns the names it preserved. It never runs on an
// unknown or replaced root.
func discardLegacyRoot(launch *LegacyLaunch) (preserved []string) {
	root, err := checkRoot(launch.Root)
	if err != nil || launch.RootID == "" || legacyNodeID(root) != launch.RootID {
		return []string{"root"}
	}
	for _, leaf := range legacyOwnedLeafNames() {
		path := filepath.Join(root, leaf)
		if _, statErr := os.Lstat(path); statErr != nil {
			continue
		}
		recorded := launch.LeafIDs[leaf]
		if recorded == "" || legacyNodeID(path) != recorded {
			preserved = append(preserved, leaf)
			continue
		}
		if err := os.Remove(path); err != nil {
			preserved = append(preserved, leaf)
		}
	}
	if len(preserved) == 0 {
		if entries, err := os.ReadDir(root); err == nil {
			for _, entry := range entries {
				preserved = append(preserved, entry.Name())
			}
		}
	}
	if len(preserved) == 0 {
		_ = os.Remove(root)
	}
	return preserved
}

// DiscardLegacyPlannedRoot removes a root prepared for a launch that never
// started. An unknown or possibly live root is kept for recovery.
func DiscardLegacyPlannedRoot(launch *LegacyLaunch) (preserved []string) {
	if launch == nil || !launch.PlannedOnly || launch.Started {
		return nil
	}
	return discardLegacyRoot(launch)
}
