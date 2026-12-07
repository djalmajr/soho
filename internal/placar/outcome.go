package placar

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// The scoreboard file (SOH-584 fatia 2): <state root>/placar.jsonl, one JSON
// object per slice, keyed by project plus slice. Every whole transaction —
// lock, read, change and rename — runs under the exclusive file lock
// <state root>/placar.jsonl.lock (review F2), so two writers cannot
// interleave a read with the other's write. The file is written atomically
// (a temporary file in the same directory at mode 0600, then the rename),
// and a content over the 4 MiB bound is refused before the temporary file is
// created (review F3). It is read under the fatia 1 rules plus a 4 MiB
// bound: a symlink or an over-bound file is an exit-4 refusal without
// writing; every line is kept byte for byte — invalid lines are warned on
// stderr, blank lines are kept as structural (review F1).

// maxJSONLBytes bounds the placar.jsonl read and write (decision 5).
const maxJSONLBytes = 4 << 20

// jsonlFileName is the scoreboard file name inside the state root.
const jsonlFileName = "placar.jsonl"

// outcomeVocabulary is the closed post-merge outcome list (decision 2).
var outcomeVocabulary = []string{"merged", "reverted", "ci-broken", "retrabalho"}

// maxRefBytes is the --ref bound of the outcome subcommand (decision 4).
const maxRefBytes = 200

// recordFields are the nine record fields an upsert refreshes; the record
// keeps its outcome and outcome_ref (decision 3).
var recordFields = []string{"date", "project", "slice", "type", "model", "harness", "minutes", "rounds", "first_review"}

// recordID is the unique key of a record: project plus slice.
type recordID struct{ project, slice string }

// jsonlRecord is one parsed record line.
type jsonlRecord struct {
	line int // 0-based index into jsonlLoad.lines
	obj  *jsonjs.Object
}

// jsonlLoad is the parsed placar.jsonl: every line as written (the bytes are
// kept for the rewrite), the records it identifies by their key, whether the
// file ended with a newline, and the 1-based line numbers of the invalid
// lines (kept as they are, warned on stderr).
type jsonlLoad struct {
	path            string
	lines           [][]byte
	trailingNewline bool
	records         map[recordID]*jsonlRecord
	invalid         []int
}

// loadJSONL reads the scoreboard file under the fatia 1 read rules (os.Lstat:
// a regular file, never a symlink) and the 4 MiB bound. The second result is
// the exit-4 refusal message, "" when the load is usable; a missing file is a
// valid empty load. A line that is not JSON, or not a JSON object, is invalid:
// kept byte for byte as written and numbered for the warning. A valid object
// without a string project and slice is another project's or a foreign line:
// kept and never matched. A blank line is structural: kept as written, never
// a record and never warned (SOH-584 review F1).
func loadJSONL(path string) (jsonlLoad, string) {
	load := jsonlLoad{path: path, records: map[recordID]*jsonlRecord{}}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return load, ""
		}
		return load, "placar: cannot read " + path + ": " + err.Error()
	}
	if !info.Mode().IsRegular() {
		return load, "placar: " + path + " is not a regular file; refusing to write"
	}
	if info.Size() > maxJSONLBytes {
		return load, "placar: " + path + " is over the 4 MiB limit; refusing to write"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return load, "placar: cannot read " + path + ": " + err.Error()
	}
	if int64(len(raw)) > maxJSONLBytes {
		return load, "placar: " + path + " is over the 4 MiB limit; refusing to write"
	}
	load.lines, load.trailingNewline = splitJSONLLines(raw)
	for i, line := range load.lines {
		// Only a copy is decoded (WHATWG UTF-8, CRLF as LF) for the parse;
		// the stored line keeps the bytes as written (review F1).
		text := platform.DecodeText(line)
		if strings.TrimSpace(text) == "" {
			continue // a blank line is structural: kept, never a record
		}
		value, perr := jsonjs.Parse([]byte(text))
		obj, isObj := value.(*jsonjs.Object)
		if perr != nil || !isObj {
			load.invalid = append(load.invalid, i+1)
			continue
		}
		project, pOK := stringField(obj, "project")
		slice, sOK := stringField(obj, "slice")
		if !pOK || !sOK {
			continue
		}
		load.records[recordID{project: project, slice: slice}] = &jsonlRecord{
			line: i, // the record's own line, not the last one (second review F1)
			obj:  obj,
		}
	}
	return load, ""
}

// splitJSONLLines splits the file into its lines as written: the segments
// between the newlines, the carriage returns of a CRLF file kept inside them,
// and the file's final newline recorded separately instead of becoming an
// empty last line. An empty file follows the one-record-per-line convention
// and ends with a newline.
func splitJSONLLines(raw []byte) (lines [][]byte, trailingNewline bool) {
	if len(raw) == 0 {
		return nil, true
	}
	trailingNewline = raw[len(raw)-1] == '\n'
	lines = bytes.Split(raw, []byte{'\n'})
	if trailingNewline {
		lines = lines[:len(lines)-1] // the final newline is the file's, not a line
	}
	return lines, trailingNewline
}

// stringField reads one string field of a parsed object.
func stringField(obj *jsonjs.Object, key string) (string, bool) {
	v, present := obj.Get(key)
	s, ok := v.(string)
	return s, present && ok
}

// upsertRows writes every collected row into the load by its key: an existing
// record keeps its outcome and outcome_ref and gets the refreshed fields; new
// records are appended in collection order (decision 3).
func upsertRows(load *jsonlLoad, rows []row, now time.Time) {
	for _, r := range rows {
		id := recordID{project: r.Project, slice: r.Slice}
		fresh := r.json()
		fresh.Set("outcome", nil)
		fresh.Set("outcome_ref", nil)
		fresh.Set("updated_at", now.Format(time.RFC3339))
		if rec, exists := load.records[id]; exists {
			for _, key := range recordFields {
				v, _ := fresh.Get(key)
				rec.obj.Set(key, v)
			}
			rec.obj.Set("updated_at", now.Format(time.RFC3339))
			load.lines[rec.line] = []byte(jsonjs.Stringify(rec.obj))
			continue
		}
		load.lines = append(load.lines, []byte(jsonjs.Stringify(fresh)))
		load.records[id] = &jsonlRecord{line: len(load.lines) - 1, obj: fresh}
	}
}

// setOutcome records the outcome on an existing record, keeping every other
// field. ok=false when the load holds no record for the id.
func setOutcome(load *jsonlLoad, id recordID, outcome, ref string, now time.Time) bool {
	rec, exists := load.records[id]
	if !exists {
		return false
	}
	rec.obj.Set("outcome", outcome)
	setRef(rec.obj, ref)
	rec.obj.Set("updated_at", now.Format(time.RFC3339))
	load.lines[rec.line] = []byte(jsonjs.Stringify(rec.obj))
	return true
}

// appendRecord creates the record of a collected row with the outcome, for
// the outcome subcommand when the file holds none (decision 4).
func appendRecord(load *jsonlLoad, r row, outcome, ref string, now time.Time) {
	obj := r.json()
	obj.Set("outcome", outcome)
	setRef(obj, ref)
	obj.Set("updated_at", now.Format(time.RFC3339))
	load.lines = append(load.lines, []byte(jsonjs.Stringify(obj)))
	load.records[recordID{project: r.Project, slice: r.Slice}] = &jsonlRecord{
		line: len(load.lines) - 1,
		obj:  obj,
	}
}

// setRef records the --ref value: null when there is none.
func setRef(obj *jsonjs.Object, ref string) {
	if ref == "" {
		obj.Set("outcome_ref", nil)
		return
	}
	obj.Set("outcome_ref", ref)
}

// renameScoreboard publishes the temporary file over the target; a package
// variable so the atomicity test can inject a failure between the temporary
// write and the rename (SOH-584 review F4).
var renameScoreboard = os.Rename

// writeJSONLAtomic rewrites the file atomically (decision 5): a temporary
// file in the same directory at mode 0600, then the rename. The serialized
// content is measured against the 4 MiB bound before the temporary file is
// created (review F3): an over-limit content returns a *jsonlOverLimitError
// without touching the destination. A failure removes the temporary file and
// leaves the target untouched.
func writeJSONLAtomic(path string, lines [][]byte, trailingNewline bool) error {
	var content []byte
	for i, line := range lines {
		if i > 0 {
			content = append(content, '\n')
		}
		content = append(content, line...)
	}
	if trailingNewline && len(lines) > 0 {
		content = append(content, '\n')
	}
	if len(content) > maxJSONLBytes {
		return &jsonlOverLimitError{path: path}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".placar.jsonl-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.WriteString(string(content)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameScoreboard(name, path); err != nil {
		return err
	}
	done = true
	return nil
}

// jsonlOverLimitError reports a serialized content over the 4 MiB bound: the
// write refused before it touches the destination (SOH-584 review F3).
type jsonlOverLimitError struct{ path string }

func (e *jsonlOverLimitError) Error() string {
	return "placar: " + e.path + " would exceed 4 MiB; trim it before writing"
}

// scoreboardRefusal carries a load refusal (a symlink, an over-bound file)
// out of the transaction with its fixed message.
type scoreboardRefusal struct{ msg string }

func (e *scoreboardRefusal) Error() string { return e.msg }

// scoreboardLockPath is the exclusive lock of the scoreboard file: every
// writer — placar --jsonl and placar outcome — takes it before the read and
// holds it through the rename (SOH-584 review F2).
func scoreboardLockPath(path string) string { return path + ".lock" }

// scoreboardLockRetry is how long a writer retries a held scoreboard lock
// before refusing; a package variable so the busy test shortens the window.
var scoreboardLockRetry = 5 * time.Second

// lockScoreboard takes the scoreboard lock with core.TryLockPath, retrying a
// held lock for at most scoreboardLockRetry with a short wait; any other
// failure returns immediately.
func lockScoreboard(path string) (func(), error) {
	deadline := time.Now().Add(scoreboardLockRetry)
	for {
		unlock, err := core.TryLockPath(path)
		if err == nil {
			return unlock, nil
		}
		if !errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// scoreboardTransaction is one whole scoreboard write transaction (SOH-584
// review F2): the exclusive lock, the read, fn's change and the atomic
// rename all run under one lock hold, so two writers cannot interleave a
// read with the other's write. A load refusal comes back as a
// *scoreboardRefusal, a held lock past the retry window as
// core.ErrWorkerLifecycleBusy and an over-limit content as a
// *jsonlOverLimitError; the callers turn them into exit codes.
func scoreboardTransaction(path string, fn func(load *jsonlLoad) error) (jsonlLoad, error) {
	unlock, err := lockScoreboard(scoreboardLockPath(path))
	if err != nil {
		return jsonlLoad{}, err
	}
	defer unlock()
	load, refusal := loadJSONL(path)
	if refusal != "" {
		return load, &scoreboardRefusal{msg: refusal}
	}
	if err := fn(&load); err != nil {
		return load, err
	}
	return load, writeJSONLAtomic(path, load.lines, load.trailingNewline)
}

// warnInvalidLines warns on stderr about every invalid line kept as it is
// (decision 5).
func warnInvalidLines(load jsonlLoad) {
	for _, n := range load.invalid {
		_, _ = fmt.Fprintf(platform.Stderr, "placar: %s: line %d: invalid JSON, kept as is\n", load.path, n)
	}
}
