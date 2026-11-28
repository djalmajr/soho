package workerexit

import (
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
	Root      string
	ID        string
	Workspace string
	Identity  Identity
	Program   string
	ProgramID string
	PGID      int
	Requested bool
}

type legacyIndexRecord struct {
	Version   int      `json:"version"`
	Pane      string   `json:"pane"`
	Root      string   `json:"root"`
	ID        string   `json:"id"`
	Workspace string   `json:"workspace"`
	Identity  Identity `json:"identity"`
	Program   string   `json:"program"`
	ProgramID string   `json:"program_id,omitempty"`
	PGID      int      `json:"pgid"`
	Requested bool     `json:"requested,omitempty"`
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
	return &LegacyLaunch{Root: session.Root, ID: session.ID, Workspace: workspace, Program: program, ProgramID: legacyProgramIDFromPath(program)}, nil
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
		Version:   indexVersion,
		Pane:      pane,
		Root:      launch.Root,
		ID:        launch.ID,
		Workspace: launch.Workspace,
		Identity:  launch.Identity,
		Program:   launch.Program,
		ProgramID: launch.ProgramID,
		PGID:      launch.PGID,
		Requested: launch.Requested,
	})
}

func writeLegacyIndex(path string, rec legacyIndexRecord) error {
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
	return &LegacyLaunch{Root: rec.Root, ID: rec.ID, Workspace: rec.Workspace, Identity: rec.Identity, Program: rec.Program, ProgramID: rec.ProgramID, PGID: rec.PGID, Requested: rec.Requested}, nil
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
