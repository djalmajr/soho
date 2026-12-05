package core

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// BindVersion is the only version of the binding file this build reads.
const BindVersion = 1

// bindMaxBytes caps the binding file a reader accepts.
const bindMaxBytes = 4096

// bindSessionPattern mirrors the lower-case UUID the Claude Code session
// check trusts (internal/herdr/caller_session.go); it is also what keeps a
// session id out of a path.
var bindSessionPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidBindSession reports whether id may name a binding file.
func ValidBindSession(id string) bool { return bindSessionPattern.MatchString(id) }

// BackgroundJob reports whether the process environment marks a Claude Code
// background job: a non-empty CLAUDE_JOB_DIR of its own.
func BackgroundJob(env platform.Env) bool {
	return env.Get("CLAUDE_JOB_DIR") != ""
}

// BindRecord ties one Claude Code session to the terminal that shows it.
type BindRecord struct {
	Version           int    `json:"version"`
	SessionID         string `json:"session_id"`
	Terminal          string `json:"terminal"`
	BoundMS           int64  `json:"bound_ms"`
	TerminalCreatedMS int64  `json:"terminal_created_ms"`
}

// BindsDir is the directory of the binding files under a state root.
func BindsDir(root string) string { return filepath.Join(root, "binds") }

// BindPath is the binding file of one session; the session must be valid.
func BindPath(root, session string) string {
	return filepath.Join(BindsDir(root), session+".json")
}

// renameBind is the atomic step of WriteBind; a test replaces it.
var renameBind = os.Rename

func (r BindRecord) check() error {
	if r.Version != BindVersion {
		return fmt.Errorf("binding version %d is not supported", r.Version)
	}
	if !ValidBindSession(r.SessionID) {
		return errors.New("binding session id is not a UUID")
	}
	if !transport.ValidTerminalName(r.Terminal) {
		return errors.New("binding terminal is not a valid Core terminal name")
	}
	if r.TerminalCreatedMS <= 0 {
		return errors.New("binding has no terminal creation time")
	}
	return nil
}

// WriteBind records the binding atomically: a temporary file of mode 0600
// in a 0700 directory, renamed over the final name. An existing binding
// directory or file that is a link or another kind of entry is refused and
// never followed. A repeated bind overwrites.
func WriteBind(root string, rec BindRecord) error {
	rec.Version = BindVersion
	if rec.BoundMS == 0 {
		rec.BoundMS = time.Now().UnixMilli()
	}
	if err := rec.check(); err != nil {
		return err
	}
	dir := BindsDir(root)
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory (a link or another entry); refusing to follow it", dir)
		}
	} else if !os.IsNotExist(err) {
		return err
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	final := BindPath(root, rec.SessionID)
	if info, err := os.Lstat(final); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file (a link or a directory); refusing to follow it", final)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	nonce := make([]byte, 4)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.%s.tmp", rec.SessionID, os.Getpid(), hex.EncodeToString(nonce)))
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameBind(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReadBind reads the binding of one session. Absence is (zero, false, nil);
// a link, a directory, an oversized or corrupt file, an unknown version, a
// record that names another session or a malformed field is an error, and a
// caller treats it as no binding at all.
func ReadBind(root, session string) (BindRecord, bool, error) {
	if !ValidBindSession(session) {
		return BindRecord{}, false, errors.New("session id is not a UUID")
	}
	return readBindFile(BindsDir(root), BindPath(root, session), session)
}

func readBindFile(dir, path, session string) (BindRecord, bool, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return BindRecord{}, false, nil
	}
	if err != nil {
		return BindRecord{}, false, err
	}
	if !info.IsDir() {
		return BindRecord{}, false, fmt.Errorf("%s is not a directory", dir)
	}
	info, err = os.Lstat(path)
	if os.IsNotExist(err) {
		return BindRecord{}, false, nil
	}
	if err != nil {
		return BindRecord{}, false, err
	}
	if !info.Mode().IsRegular() {
		return BindRecord{}, false, fmt.Errorf("%s is not a regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return BindRecord{}, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, bindMaxBytes+1))
	if err != nil {
		return BindRecord{}, false, err
	}
	if len(data) > bindMaxBytes {
		return BindRecord{}, false, errors.New("binding file is too large")
	}
	var rec BindRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return BindRecord{}, false, fmt.Errorf("binding file is not valid: %w", err)
	}
	// A valid JSON document ends the file: after the object only whitespace
	// may follow, which is what WriteBind itself leaves. Text or a second
	// object after it is corruption, and the binding is absent like any
	// other unreadable file.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return BindRecord{}, false, fmt.Errorf("binding file is not valid: content follows the binding object: %w", err)
		}
		return BindRecord{}, false, errors.New("binding file is not valid: content follows the binding object")
	}
	if err := rec.check(); err != nil {
		return BindRecord{}, false, err
	}
	if rec.SessionID != session {
		return BindRecord{}, false, errors.New("binding file names another session")
	}
	return rec, true, nil
}

// BindEntry is one file of the binding directory as the doctor reads it.
type BindEntry struct {
	Session string
	Record  BindRecord
	Err     error
}

// ListBinds reads every *.json file of the binding directory without
// changing anything; a file whose name is not a session UUID is reported
// with its error under its own name.
func ListBinds(root string) []BindEntry {
	dir := BindsDir(root)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		return []BindEntry{{Session: "binds", Err: errors.New("the binding directory is not a directory")}}
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		return []BindEntry{{Session: "binds", Err: err}}
	}
	var out []BindEntry
	for _, name := range names {
		base := name.Name()
		if filepath.Ext(base) != ".json" || base[0] == '.' {
			continue
		}
		session := base[:len(base)-len(".json")]
		if !ValidBindSession(session) {
			out = append(out, BindEntry{Session: session, Err: errors.New("the file name is not a session UUID")})
			continue
		}
		rec, _, err := readBindFile(dir, filepath.Join(dir, base), session)
		out = append(out, BindEntry{Session: session, Record: rec, Err: err})
	}
	return out
}

// BindLive reports whether the terminal a binding names still answers live
// with the creation time recorded when it was bound: a closed terminal, or
// an address that hc reused for a new one, no longer holds the binding.
func BindLive(env platform.Env, rec BindRecord) bool {
	info, err := hcbackend.Inspect(env, rec.Terminal)
	return err == nil && info.State == "live" && info.CreatedMS == rec.TerminalCreatedMS
}

// BoundTerminal is the terminal a valid binding of this process's Claude
// Code session names: the session must be a UUID, the file must read
// cleanly and the terminal must still hold it (BindLive). Anything else is
// no binding.
func BoundTerminal(root string, env platform.Env) (string, bool) {
	session := env.Get("CLAUDE_CODE_SESSION_ID")
	if !ValidBindSession(session) {
		return "", false
	}
	rec, found, err := ReadBind(root, session)
	if err != nil || !found || !BindLive(env, rec) {
		return "", false
	}
	return rec.Terminal, true
}
