package queue

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TurnEnvVar names the environment variable a gate hands its child: the
// path of the turn file of the gate run (<prefix>.turn). A program that
// waits for a turn writes there, and a program that does not wait writes
// nothing.
const TurnEnvVar = "SOHO_TURN_FILE"

// TurnWaitLimit is how long a gate waits for a turn before it ends the
// child as in a normal limit. The wait is separate from the execution
// bound: the bound counts only the time the command runs.
const TurnWaitLimit = 2 * time.Hour

// TurnState is the one line a turn file can hold.
type TurnState int

const (
	// TurnNone means there is no usable turn file: absent, a link, a
	// non-regular file, over 1 KiB, or content that is not one of the
	// two lines. Readers treat it as no file at all.
	TurnNone TurnState = iota
	// TurnWaiting means the program has not got its turn yet.
	TurnWaiting
	// TurnRunning means the program has its turn.
	TurnRunning
)

// TurnPathFor is the turn file of a gate run with the given prefix.
func TurnPathFor(prefix string) string { return prefix + ".turn" }

// ReadTurnFile reads the turn file at path. It returns ok=false for
// every file that is not exactly one `waiting <RFC 3339>` or
// `running <RFC 3339>` line: a link, a non-regular file, a file over
// 1 KiB and malformed content all count as no file. The timestamp is
// the one written in the line.
func ReadTurnFile(path string) (state TurnState, at time.Time, ok bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024 {
		return TurnNone, time.Time{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return TurnNone, time.Time{}, false
	}
	line := strings.TrimSuffix(string(data), "\n")
	line = strings.TrimSuffix(line, "\r")
	fields := strings.Fields(line)
	if len(fields) != 2 {
		return TurnNone, time.Time{}, false
	}
	at, err = time.Parse(time.RFC3339Nano, fields[1])
	if err != nil {
		return TurnNone, time.Time{}, false
	}
	switch fields[0] {
	case "waiting":
		return TurnWaiting, at, true
	case "running":
		return TurnRunning, at, true
	}
	return TurnNone, time.Time{}, false
}

// WriteTurnFile writes one turn line to path through a temporary file
// in the same directory and a rename, so a reader in another process
// sees the old line or the new one, never a part. The caller warns and
// goes on when it fails.
func WriteTurnFile(path string, state TurnState, at time.Time) error {
	word := ""
	switch state {
	case TurnWaiting:
		word = "waiting"
	case TurnRunning:
		word = "running"
	default:
		return fmt.Errorf("turn state %d has no line", int(state))
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".turn-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := fmt.Fprintf(tmp, "%s %s\n", word, at.UTC().Format(time.RFC3339Nano)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
