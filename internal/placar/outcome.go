package placar

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// The scoreboard file (SOH-584 fatia 2): <state root>/placar.jsonl, one JSON
// object per slice, keyed by project plus slice. The file is written atomically
// (a temporary file in the same directory at mode 0600, then the rename) and
// read under the fatia 1 rules plus a 4 MiB bound: a symlink or an over-bound
// file is an exit-4 refusal without writing; an invalid line is kept as it is
// and warned on stderr.

// maxJSONLBytes bounds the placar.jsonl read (decision 5).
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

// jsonlLoad is the parsed placar.jsonl: every non-empty line as written, the
// records it identifies by their key, and the 1-based line numbers of the
// invalid lines (kept as they are, warned on stderr).
type jsonlLoad struct {
	path    string
	lines   []string
	records map[recordID]*jsonlRecord
	invalid []int
}

// loadJSONL reads the scoreboard file under the fatia 1 read rules (os.Lstat:
// a regular file, never a symlink) and the 4 MiB bound. The second result is
// the exit-4 refusal message, "" when the load is usable; a missing file is a
// valid empty load. A line that is not JSON, or not a JSON object, is invalid:
// kept as written and numbered for the warning. A valid object without a
// string project and slice is another project's or a foreign line: kept and
// never matched.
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
	for i, line := range strings.Split(platform.DecodeText(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		load.lines = append(load.lines, line)
		value, perr := jsonjs.Parse([]byte(line))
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
			line: len(load.lines) - 1,
			obj:  obj,
		}
	}
	return load, ""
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
			load.lines[rec.line] = jsonjs.Stringify(rec.obj)
			continue
		}
		load.lines = append(load.lines, jsonjs.Stringify(fresh))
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
	load.lines[rec.line] = jsonjs.Stringify(rec.obj)
	return true
}

// appendRecord creates the record of a collected row with the outcome, for
// the outcome subcommand when the file holds none (decision 4).
func appendRecord(load *jsonlLoad, r row, outcome, ref string, now time.Time) {
	obj := r.json()
	obj.Set("outcome", outcome)
	setRef(obj, ref)
	obj.Set("updated_at", now.Format(time.RFC3339))
	load.lines = append(load.lines, jsonjs.Stringify(obj))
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

// writeJSONLAtomic rewrites the file atomically (decision 5): a temporary
// file in the same directory at mode 0600, then the rename. A failure removes
// the temporary file and leaves the target untouched.
func writeJSONLAtomic(path string, lines []string) error {
	content := ""
	if len(lines) > 0 {
		content = strings.Join(lines, "\n") + "\n"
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
	if _, err := tmp.WriteString(content); err != nil {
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
	if err := os.Rename(name, path); err != nil {
		return err
	}
	done = true
	return nil
}

// warnInvalidLines warns on stderr about every invalid line kept as it is
// (decision 5).
func warnInvalidLines(load jsonlLoad) {
	for _, n := range load.invalid {
		_, _ = fmt.Fprintf(platform.Stderr, "placar: %s: line %d: invalid JSON, kept as is\n", load.path, n)
	}
}
