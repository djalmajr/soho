// Package opencodestate reads and cleans the state the `opencode` CLI keeps
// for a soho worker: its session row (opencode's own database) and the TUI
// tab entries that point at it. soho never opens the database itself: the
// session is found and deleted through the `opencode` CLI, so soho stays
// free of opencode's storage format and works wherever opencode runs. The
// tab file is soho's only direct edit, and it is rewritten atomically after
// filtering out exactly the released session's entries.
package opencodestate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// cliTimeoutMs bounds each opencode CLI call. The CLI may start or connect
// to its background service, so the bound is generous but never open-ended.
const cliTimeoutMs = 10_000

// sessionRecordMaxBytes bounds the record read: the record is one short
// line, so anything larger is foreign content and is ignored.
const sessionRecordMaxBytes = 4 << 10

// sessionIDPattern is the form `opencode session list` shows for a session
// id (2.4.5). An id outside it is not passed to the delete command.
var sessionIDPattern = regexp.MustCompile(`^ses_[A-Za-z0-9]{1,128}$`)

// agentNamePattern is the name spawn accepts for a worker. A record is only
// read or written for such a name: the name becomes part of a file name.
var agentNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ErrOpenCodeNotFound reports that the opencode binary is not on PATH, so
// the session was neither deleted nor proved absent. Callers that would
// otherwise read a nil error as a completed delete use it to keep the
// session's tab entries and say so.
var ErrOpenCodeNotFound = errors.New("opencode is not on PATH")

// sessionEntry is one object of `opencode session list --format json`.
type sessionEntry struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Created   int64  `json:"created"`
	Updated   int64  `json:"updated"`
	ProjectID string `json:"projectId"`
	Directory string `json:"directory"`
}

// Paths returns opencode's database path and tab file path for this user:
// $XDG_DATA_HOME (default ~/.local/share)/opencode/opencode.db and
// $XDG_STATE_HOME (default ~/.local/state)/opencode/latest/tui/tabs.json.
// A home that cannot be resolved yields empty strings.
func Paths(env platform.Env) (dbPath, tabsPath string) {
	home := env.Get("HOME")
	if home == "" {
		home = env.Get("USERPROFILE")
	}
	if home == "" {
		return "", ""
	}
	data := env.Get("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	state := env.Get("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(data, "opencode", "opencode.db"),
		filepath.Join(state, "opencode", "latest", "tui", "tabs.json")
}

// runOpenCode runs one opencode CLI call in cwd with a bounded timeout.
// A missing binary comes back as notFound without an error.
func runOpenCode(env platform.Env, cwd string, args ...string) (stdout string, notFound bool, err error) {
	result := platform.RunCli("opencode", args, platform.RunOptions{Env: env, Cwd: cwd, TimeoutMs: cliTimeoutMs})
	if result.NotFound {
		return "", true, nil
	}
	if result.Status == nil || *result.Status != 0 {
		code := -1
		if result.Status != nil {
			code = *result.Status
		}
		return result.Stdout, false, fmt.Errorf("opencode %s failed (exit %d): %s", strings.Join(args, " "), code, strings.TrimSpace(result.Stderr))
	}
	return result.Stdout, false, nil
}

// AmbiguousSessionError reports that more than one session of the directory
// was created inside the worker's window, so no single one can be picked as
// the worker's with certainty: two workers may share one --cwd, and a human
// may open a session in the worker's directory after spawn.
type AmbiguousSessionError struct {
	Count int
	Dir   string
}

func (e *AmbiguousSessionError) Error() string {
	return fmt.Sprintf("%d sessions in %s were created inside the worker's window", e.Count, e.Dir)
}

// FindWorkerSession is the single top-level session of cwd created inside
// the window around notBefore: the id of the session the worker opened when
// soho spawned it. The lookup runs
// `opencode session list --format json --max-count 10000` (the explicit
// count keeps the CLI default of 100 from truncating the listing before the
// filters run) in the worker's own directory. The listing covers the whole
// current project, which is coarser than the directory, so the entry
// filter — directory equal to the worker's, resolved the way the CLI
// stores it so a /var alias still matches, and creation time inside the
// window [notBefore - 10min, now + 5min] — is what keeps the pick safe: the
// worker opens its session when soho spawns it, and a session outside the
// window is somebody else's. Exactly one in-window session of the directory
// is the worker's; zero return no id and no error; two or more return an
// AmbiguousSessionError naming the count and the directory, and delete
// nothing. No error is returned when the opencode CLI is missing: an absent
// CLI is a silent skip. A failing or unparsable listing is an error.
func FindWorkerSession(env platform.Env, cwd string, notBefore time.Time) (string, bool, error) {
	stdout, notFound, err := runOpenCode(env, cwd, "session", "list", "--format", "json", "--max-count", "10000")
	if notFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var entries []sessionEntry
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil {
		return "", false, fmt.Errorf("opencode session list returned unreadable JSON: %v", err)
	}
	want := cwd
	if resolved, rErr := filepath.EvalSymlinks(cwd); rErr == nil {
		want = resolved
	}
	now := platform.Now()
	// The window is anchored on the roster row's start time: a session
	// older than the worker (with slack for clock skew) cannot be its
	// session, and a session created after this release started is not the
	// worker's either — a human may have opened it in the same directory.
	minCreated := notBefore.Add(-10 * time.Minute).UnixMilli()
	maxCreated := now.Add(5 * time.Minute).UnixMilli()
	bestID, bestCreated := "", int64(0)
	inWindow := 0
	for _, entry := range entries {
		if entry.ID == "" {
			continue
		}
		if entry.Directory != cwd && entry.Directory != want {
			continue
		}
		if entry.Created < minCreated || entry.Created > maxCreated {
			continue
		}
		inWindow++
		if entry.Created > bestCreated {
			bestID, bestCreated = entry.ID, entry.Created
		}
	}
	if inWindow > 1 {
		// More than one candidate cannot be told apart: the newest could be
		// a human's session opened after spawn, so none is deleted.
		return "", false, &AmbiguousSessionError{Count: inWindow, Dir: cwd}
	}
	if bestID == "" {
		return "", false, nil
	}
	return bestID, true, nil
}

// DeleteSession deletes one session with the CLI, run in cwd. A missing
// binary is ErrOpenCodeNotFound, never a completed delete: the session still
// exists then, so the caller must keep its tab entries instead of dropping
// them. The `opencode session delete <id>` call does not depend on the
// directory: the id alone selects the session, and cwd only decides which
// project's service the CLI talks to.
func DeleteSession(env platform.Env, cwd, id string) error {
	_, notFound, err := runOpenCode(env, cwd, "session", "delete", id)
	if notFound {
		return ErrOpenCodeNotFound
	}
	return err
}

// SessionRecordPath is where soho records the opencode session of a worker:
// <state dir>/opencode-session-<agent>, one line "<started>\t<id>". The
// start stamp ties the id to the worker generation that recorded it, so a
// later worker reusing the name never inherits it (SOH-619). An empty state
// dir or a name spawn would not accept yields an empty path.
func SessionRecordPath(stateDir, agent string) string {
	if stateDir == "" || !agentNamePattern.MatchString(agent) {
		return ""
	}
	return filepath.Join(stateDir, "opencode-session-"+agent)
}

// RecordSession writes the session of one worker generation: started is the
// roster start stamp of the worker and id its opencode session, replacing
// any earlier record. An empty start, an id outside the opencode ses_ form,
// an empty state dir or an unacceptable agent name is an error: nothing is
// written.
func RecordSession(stateDir, agent, started, id string) error {
	if started == "" {
		return errors.New("no start time")
	}
	if !sessionIDPattern.MatchString(id) {
		return fmt.Errorf("session id %q is not in the opencode 'ses_' form", id)
	}
	path := SessionRecordPath(stateDir, agent)
	if path == "" {
		return errors.New("no state dir or agent")
	}
	if err := os.WriteFile(path, []byte(started+"\t"+id+"\n"), 0o600); err != nil {
		return err
	}
	return nil
}

// SessionRecord is one recorded session: the roster start stamp of the
// worker generation that wrote it and the opencode session id.
type SessionRecord struct {
	Started string
	ID      string
}

// ReadSessionRecord returns the session recorded for agent. The read is
// bounded to 4 KiB (a larger file is not a record) and the content must be
// "<started>\t<id>" with an id in the opencode ses_ form: an older one-column
// record, a foreign id or any other content reports found=false, so release
// drops it instead of deleting an unknown session. A missing record reports
// found=false with no error; an unreadable one is an error.
func ReadSessionRecord(stateDir, agent string) (record SessionRecord, found bool, err error) {
	path := SessionRecordPath(stateDir, agent)
	if path == "" {
		return SessionRecord{}, false, nil
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SessionRecord{}, false, nil
		}
		return SessionRecord{}, false, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, sessionRecordMaxBytes+1))
	if err != nil {
		return SessionRecord{}, false, err
	}
	if len(raw) > sessionRecordMaxBytes {
		return SessionRecord{}, false, nil
	}
	started, id, ok := strings.Cut(strings.TrimSpace(string(raw)), "\t")
	if !ok || started == "" || !sessionIDPattern.MatchString(id) {
		return SessionRecord{}, false, nil
	}
	return SessionRecord{Started: started, ID: id}, true, nil
}

// RemoveTabs filters one session out of the opencode TUI tab file: the tab
// entries of any directory, the unread marks keyed by the session id, and
// the global tab entries. A directory entry whose tabs all left is removed
// with it. Everything else keeps its bytes: unrelated sections are carried
// through as raw JSON. The file is rewritten atomically (temporary file
// plus rename) only when something was removed; a missing file or a file
// with no entry for the session changes nothing. An unreadable or
// malformed file is reported and never rewritten.
func RemoveTabs(env platform.Env, id string) (bool, error) {
	if id == "" {
		return false, errors.New("no session id")
	}
	_, tabsPath := Paths(env)
	if tabsPath == "" {
		return false, nil
	}
	info, err := os.Lstat(tabsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", tabsPath)
	}
	raw, err := os.ReadFile(tabsPath)
	if err != nil {
		return false, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return false, fmt.Errorf("%s is not valid JSON: %v", tabsPath, err)
	}
	changed := false
	for _, section := range []string{"cwd", "global"} {
		sectionRaw, ok := root[section]
		if !ok {
			continue
		}
		if section == "global" {
			entry := map[string]json.RawMessage{}
			if err := json.Unmarshal(sectionRaw, &entry); err != nil {
				return false, fmt.Errorf("%s: the global section is not an object: %v", tabsPath, err)
			}
			next, sectionChanged, err := filterEntry(entry, id)
			if err != nil {
				return false, fmt.Errorf("%s: the global section: %v", tabsPath, err)
			}
			if sectionChanged {
				encoded, mErr := json.Marshal(next)
				if mErr != nil {
					return false, mErr
				}
				root["global"] = encoded
				changed = true
			}
			continue
		}
		// The cwd section maps each directory to its tab entry.
		dirs := map[string]json.RawMessage{}
		if err := json.Unmarshal(sectionRaw, &dirs); err != nil {
			return false, fmt.Errorf("%s: the cwd section is not an object: %v", tabsPath, err)
		}
		cwdChanged := false
		for dir, entryRaw := range dirs {
			entry := map[string]json.RawMessage{}
			if err := json.Unmarshal(entryRaw, &entry); err != nil {
				return false, fmt.Errorf("%s: the entry of %s is not an object: %v", tabsPath, dir, err)
			}
			next, entryChanged, err := filterEntry(entry, id)
			if err != nil {
				return false, fmt.Errorf("%s: the entry of %s: %v", tabsPath, dir, err)
			}
			if !entryChanged {
				continue
			}
			changed, cwdChanged = true, true
			if tabsEmpty(next) {
				delete(dirs, dir)
				continue
			}
			encoded, mErr := json.Marshal(next)
			if mErr != nil {
				return false, mErr
			}
			dirs[dir] = encoded
		}
		if cwdChanged {
			encoded, mErr := json.Marshal(dirs)
			if mErr != nil {
				return false, mErr
			}
			root["cwd"] = encoded
		}
	}
	if !changed {
		return false, nil
	}
	out, err := json.Marshal(root)
	if err != nil {
		return false, err
	}
	return true, atomicWrite(tabsPath, append(out, '\n'), info.Mode().Perm())
}

// filterEntry removes the session's tab objects and its unread mark from
// one {tabs, unread} entry, carrying every other field through unchanged.
func filterEntry(entry map[string]json.RawMessage, id string) (map[string]json.RawMessage, bool, error) {
	changed := false
	if tabsRaw, ok := entry["tabs"]; ok {
		var tabs []json.RawMessage
		if err := json.Unmarshal(tabsRaw, &tabs); err != nil {
			return entry, false, fmt.Errorf("tabs is not an array: %v", err)
		}
		kept := make([]json.RawMessage, 0, len(tabs))
		for _, tab := range tabs {
			var probe struct {
				SessionID string `json:"sessionID"`
			}
			if err := json.Unmarshal(tab, &probe); err != nil {
				return entry, false, fmt.Errorf("a tab is not an object: %v", err)
			}
			if probe.SessionID == id {
				changed = true
				continue
			}
			kept = append(kept, tab)
		}
		if changed {
			encoded, err := json.Marshal(kept)
			if err != nil {
				return entry, false, err
			}
			entry["tabs"] = encoded
		}
	}
	if unreadRaw, ok := entry["unread"]; ok {
		var unread map[string]json.RawMessage
		if err := json.Unmarshal(unreadRaw, &unread); err != nil {
			return entry, false, fmt.Errorf("unread is not an object: %v", err)
		}
		if _, has := unread[id]; has {
			delete(unread, id)
			encoded, err := json.Marshal(unread)
			if err != nil {
				return entry, false, err
			}
			entry["unread"] = encoded
			changed = true
		}
	}
	return entry, changed, nil
}

// tabsEmpty reports whether an entry holds no tab left. An entry whose tabs
// field is gone (or empty) leaves nothing for opencode to reopen.
func tabsEmpty(entry map[string]json.RawMessage) bool {
	tabsRaw, ok := entry["tabs"]
	if !ok {
		return true
	}
	var tabs []json.RawMessage
	if err := json.Unmarshal(tabsRaw, &tabs); err != nil {
		return false
	}
	return len(tabs) == 0
}

// atomicWrite writes through a temporary file in the target's directory,
// preserving the target's mode, and renames it into place.
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tabs-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
