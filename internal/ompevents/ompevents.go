// Package ompevents consumes the bounded evidence a versioned native OMP
// observer writes about one managed launch. It is deliberately a read-only
// consumer: it never sends input, never changes worker state, and never
// becomes a parallel source of truth for worker lifecycle. The established
// transport, roster, journal and screen checks remain authoritative; an event
// receipt can only add evidence that is bound to the exact launch generation,
// and it fails closed on stale, repeated, ambiguous, malformed, redirected or
// replaced evidence.
package ompevents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	// ObserverAsset is the versioned, byte-verified bundled observer. OMP
	// watches loaded extensions, so a new payload must use a new filename and
	// retain the published versions.
	ObserverAsset = "omp-event-observer-v1.ts"
	// ShutdownAsset is the separately versioned, byte-verified cooperative
	// close extension. It is never loaded on legacy or unmanaged launches.
	ShutdownAsset = "omp-shutdown-v1.ts"
	// MaxFileBytes bounds one read of the observer event file.
	MaxFileBytes = 256 << 10
	// MaxRecordBytes bounds one NDJSON record.
	MaxRecordBytes = 8 << 10
)

// Expectation binds evidence to exactly one managed launch generation. Pane,
// Terminal and Session come from the live pane read at dispatch/compact time;
// Generation is the opaque per-launch token materialized by spawn. All fields
// are required: a missing field can never admit evidence.
type Expectation struct {
	Name       string
	Pane       string
	Terminal   string
	Session    string
	Generation string
}

func (e Expectation) complete() bool {
	return e.Name != "" && e.Pane != "" && e.Terminal != "" && isUUID(e.Session) && e.Generation != ""
}

// Record is one parsed observer line. Unknown well-formed event types are
// parsed into the base fields and ignored by the evaluators; a malformed
// record fails the whole observation.
type Record struct {
	V                  int    `json:"v"`
	Type               string `json:"type"`
	PID                int64  `json:"pid"`
	Session            string `json:"session"`
	Terminal           string `json:"terminal"`
	Generation         string `json:"generation"`
	TS                 int64  `json:"ts"`
	Source             string `json:"source,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	CompactionID       string `json:"compaction_id,omitempty"`
	FromExtension      bool   `json:"from_extension,omitempty"`
	FromExtensionKnown bool   `json:"-"`
	Prev               string `json:"prev,omitempty"`
}

// Parse reads complete newline-terminated NDJSON records. It fails closed on
// any incomplete tail, invalid JSON, missing or wrong-type base field, so a
// truncated or forged file cannot produce a partial receipt.
func Parse(data []byte) ([]Record, bool) {
	if len(data) == 0 {
		return nil, true
	}
	if len(data) > MaxFileBytes || data[len(data)-1] != '\n' {
		return nil, false
	}
	var records []Record
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		if len(line) == 0 {
			continue
		}
		if len(line) > MaxRecordBytes || line[0] != '{' || !json.Valid(line) {
			return nil, false
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, false
		}
		if r.V != 1 || r.Type == "" || r.PID <= 0 || !isUUID(r.Session) || r.Generation == "" || r.TS <= 0 {
			return nil, false
		}
		if r.Type == "session_compact" {
			// The manual marker must be present as an actual JSON Boolean.
			// An absent or null field is not an explicit false: legacy
			// evaluators still read the bool, but Core compact needs proof.
			var marker struct {
				FromExtension *bool `json:"from_extension"`
			}
			if err := json.Unmarshal(line, &marker); err != nil {
				return nil, false
			}
			r.FromExtensionKnown = marker.FromExtension != nil
		}
		records = append(records, r)
	}
	return records, true
}

// Decision is the outcome of an evaluation.
type Decision string

const (
	Accept  Decision = "accept"
	Pending Decision = "pending" // evidence not complete yet; caller keeps its established fallback
	Reject  Decision = "reject"  // evidence is stale, repeated, ambiguous, malformed or replaced
)

type Result struct {
	Decision Decision
	Reason   string
	At       int64 // timestamp (ms) of the accepting event
}

func reject(reason string) Result  { return Result{Decision: Reject, Reason: reason} }
func pending(reason string) Result { return Result{Decision: Pending, Reason: reason} }

// validDigest reports whether s is a lowercase 64-hex SHA-256 digest.
func validDigest(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && s == strings.ToLower(s)
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if !((s[i] >= '0' && s[i] <= '9') || (s[i] >= 'a' && s[i] <= 'f') || (s[i] >= 'A' && s[i] <= 'F')) {
				return false
			}
		}
	}
	return true
}

// sameGeneration reports whether r carries the expected identity. Terminal,
// session and generation are the binding; a matching digest from another
// generation is replacement evidence and must never be accepted.
func sameGeneration(r Record, e Expectation) bool {
	if r.Session != e.Session || r.Generation != e.Generation {
		return false
	}
	// The observer may know its terminal id; when it does, a mismatch is a
	// redirected record and is refused.
	return r.Terminal == "" || r.Terminal == e.Terminal
}

// movedAway returns the index of the first session_switch that leaves the
// expected session, or len(records) when none does. Evidence at or after that
// index belongs to a replaced generation (/new or reopen) and is stale.
func movedAway(records []Record, e Expectation) int {
	for i, r := range records {
		if r.Type == "session_switch" && r.Prev == e.Session && r.Session != e.Session && samePID(records, e, r.PID) {
			return i
		}
	}
	return len(records)
}

func samePID(records []Record, e Expectation, pid int64) bool {
	for _, r := range records {
		if sameGeneration(r, e) {
			return r.PID == pid
		}
	}
	return true
}

// CurrentCoreSession is the pure identity join for a native Core launch. The
// caller supplies the already verified Core terminal name, the authoritative
// positive Core PID and the exact minted generation; every action must supply
// and recheck them. It consumes records already parsed by Parse (no second
// parse, no pathname inference, no transport, no legacy terminal form) and
// returns only the current session UUID as evidence. It requires exactly one
// nonempty session_start bound to all three anchors, accepts a session_switch
// only when its prev is the current UUID and its PID, terminal and generation
// are unchanged, and refuses blank, foreign, replaced, broken-history and
// unbound records anywhere in the sequence. No prompt, response or personal
// metadata is part of the result.
func CurrentCoreSession(records []Record, terminal string, pid int64, generation string) (string, bool) {
	if !transport.ValidTerminalName(terminal) || pid <= 0 || !safeGeneration(generation) {
		return "", false
	}
	current := ""
	starts := 0
	for _, r := range records {
		if !isUUID(r.Session) || r.Terminal != terminal || r.PID != pid || r.Generation != generation {
			return "", false
		}
		switch r.Type {
		case "session_start":
			starts++
			if starts > 1 || current != "" || r.Prev != "" {
				return "", false
			}
			current = r.Session
		case "session_switch":
			if starts != 1 || current == "" || r.Prev != current || r.Session == current {
				return "", false
			}
			current = r.Session
		default:
			if starts != 1 || current == "" || r.Session != current {
				return "", false
			}
		}
	}
	if starts != 1 || current == "" {
		return "", false
	}
	return current, true
}

// OpeningCoreSession is the read-only opening-session proof for reuse. It is
// stricter than CurrentCoreSession: the first record must be the one anchored
// session_start, every following same-generation event must carry that opening
// session, and a second start, a session_switch (including a well-formed /new),
// a record before the start or a foreign UUID refuses reuse. All records must
// belong to the exact terminal, PID and generation; no wire field is added or
// interpreted.
func OpeningCoreSession(records []Record, terminal string, pid int64, generation string) (string, bool) {
	if !transport.ValidTerminalName(terminal) || pid <= 0 || !safeGeneration(generation) || len(records) == 0 {
		return "", false
	}
	first := records[0]
	if first.Type != "session_start" || first.Prev != "" || !isUUID(first.Session) ||
		first.Terminal != terminal || first.PID != pid || first.Generation != generation {
		return "", false
	}
	opening := first.Session
	// The start anchors the whole appended history: no earlier record, no
	// second start, no switch and no foreign (even valid) UUID may appear.
	for _, r := range records[1:] {
		if !isUUID(r.Session) || r.Session != opening || r.Terminal != terminal ||
			r.PID != pid || r.Generation != generation {
			return "", false
		}
		if r.Type == "session_start" || r.Type == "session_switch" {
			return "", false
		}
	}
	return opening, true
}

// EvaluateInput looks for exactly one accepted input matching digest after
// sinceTS, bound to exp, with a corresponding completed turn and no generation
// change in between. A completed native turn is what makes an input "accepted";
// without one the caller retains the established journal check.
func EvaluateInput(records []Record, e Expectation, digest string, sinceTS int64) Result {
	return evaluateInput(records, e, digest, sinceTS, "")
}

// EvaluateInputCore is the strict native-Core variant. It adds the one
// requirement the legacy consumer cannot assume: the matching input must be
// reported by the observer as interactive. A tool- or agent-sourced record
// carrying the same digest cannot prove that a composed brief reached the
// interactive CLI. Everything else — the single post-offset match, the exact
// generation/PID/session, the completed native turn and the refusal of
// duplicates and replacements — is the shared evaluator above.
func EvaluateInputCore(records []Record, e Expectation, digest string, sinceTS int64) Result {
	return evaluateInput(records, e, digest, sinceTS, "interactive")
}

func evaluateInput(records []Record, e Expectation, digest string, sinceTS int64, source string) Result {
	if !e.complete() || !validDigest(digest) {
		return reject("incomplete expectation or malformed input digest")
	}
	limit := movedAway(records, e)
	matches := 0
	var at int
	for i := 0; i < limit; i++ {
		r := records[i]
		if r.Type != "input" || !sameGeneration(r, e) || r.SHA256 != digest || r.TS < sinceTS ||
			(source != "" && r.Source != source) {
			continue
		}
		if !samePID(records, e, r.PID) {
			return reject("input from a different process in the same generation")
		}
		matches++
		at = i
	}
	if matches == 0 {
		// A matching digest after the generation moved away is a replacement.
		for _, r := range records {
			if r.Type == "input" && r.SHA256 == digest && !sameGeneration(r, e) &&
				(source == "" || r.Source == source) {
				return reject("matching input belongs to a replaced generation")
			}
		}
		return pending("no matching accepted input yet")
	}
	if matches > 1 {
		return reject("repeated input for the same brief")
	}
	// The turn that accepts this input must start at or after the input and
	// complete before the generation changes.
	input := records[at]
	turnStarted := false
	for i := at + 1; i < limit; i++ {
		r := records[i]
		if !sameGeneration(r, e) {
			continue
		}
		switch r.Type {
		case "turn_start":
			if r.TS >= input.TS {
				turnStarted = true
			}
		case "turn_end":
			if turnStarted && r.TS >= input.TS {
				return Result{Decision: Accept, Reason: "input with completed native turn", At: r.TS}
			}
		case "agent_end":
			if turnStarted && r.TS >= input.TS {
				return Result{Decision: Accept, Reason: "input with completed agent turn", At: r.TS}
			}
		}
	}
	return pending("input observed, turn not completed yet")
}

// EvaluateCompact proves a directional manual compact: exactly one
// session_compact whose compaction_id matches a journal compaction ID created
// by this command, inside this generation and strictly between afterTS (the
// accepted input / attempt boundary) and beforeTS (the dispatch brief).
func EvaluateCompact(records []Record, e Expectation, journalID string, afterTS, beforeTS int64) Result {
	if !e.complete() || journalID == "" || afterTS <= 0 || beforeTS <= afterTS {
		return reject("incomplete expectation or invalid compact window")
	}
	limit := movedAway(records, e)
	matches := 0
	var at int64
	for i := 0; i < limit; i++ {
		r := records[i]
		if r.Type != "session_compact" || !sameGeneration(r, e) || r.CompactionID != journalID {
			continue
		}
		if r.TS <= afterTS || r.TS >= beforeTS {
			return reject("matching compaction outside the command window")
		}
		if !samePID(records, e, r.PID) {
			return reject("compaction from a different process in the same generation")
		}
		matches++
		at = r.TS
	}
	if matches == 0 {
		// A matching compaction in a replaced generation is stale evidence.
		for _, r := range records {
			if r.Type == "session_compact" && r.CompactionID == journalID && !sameGeneration(r, e) {
				return reject("matching compaction belongs to a replaced generation")
			}
		}
		return pending("no matching native compaction yet")
	}
	if matches > 1 {
		return reject("repeated compaction for the same journal ID")
	}
	return Result{Decision: Accept, Reason: "native compaction matched the journal ID", At: at}
}

// EvaluateCompactNew proves a manual compaction using only record identity and
// the pre-send boundary, never a timestamp: the records supplied must be the
// complete appended suffix pinned before the /compact command. It requires
// exactly one non-extension session_compact with journalID in this generation.
// EvaluateCompactCore proves one manual native-Core compaction from the
// complete suffix appended after a pinned pre-send offset. The three events
// must be in order and bound to the same launch: an interactive input whose
// digest is the exact command, a session_before_compact, and one
// session_compact with a nonempty ID and an explicit non-extension marker.
// A duplicate, a reordered or auto compaction, a replaced generation and a
// digest from another source all fail closed.
func EvaluateCompactCore(records []Record, e Expectation, digest string) Result {
	if !e.complete() || !validDigest(digest) {
		return reject("incomplete expectation or malformed compact input digest")
	}
	// The appended suffix is the whole receipt: no unrelated or repeated
	// event may enter it between the command and its completion.
	if len(records) > 3 {
		return reject("unexpected event in the manual compact receipt")
	}
	types := [...]string{"input", "session_before_compact", "session_compact"}
	for i, record := range records {
		if record.Type != types[i] || !sameGeneration(record, e) || record.PID != records[0].PID {
			return reject("manual compact events are reordered or from a different worker")
		}
		if i > 0 && record.TS < records[i-1].TS {
			return reject("manual compact event time moved backwards")
		}
	}
	if len(records) > 0 && (records[0].Source != "interactive" || records[0].SHA256 != digest) {
		return reject("native input does not match the interactive compact command")
	}
	if len(records) < 3 {
		return pending("no completed compact receipt yet")
	}
	completion := records[2]
	if !completion.FromExtensionKnown || completion.FromExtension || completion.CompactionID == "" {
		return reject("compaction is not explicitly manual or lacks its ID")
	}
	return Result{Decision: Accept, Reason: "ordered interactive compact receipt", At: completion.TS}
}

func EvaluateCompactNew(records []Record, e Expectation, journalID string) Result {
	if !e.complete() || journalID == "" {
		return reject("incomplete expectation or missing compaction ID")
	}
	limit := movedAway(records, e)
	matches := 0
	var at int64
	for i := 0; i < limit; i++ {
		r := records[i]
		if r.Type != "session_compact" || !sameGeneration(r, e) || r.CompactionID != journalID {
			continue
		}
		if r.FromExtension {
			return reject("automatic compaction is not manual proof")
		}
		if !samePID(records, e, r.PID) {
			return reject("compaction from a different process in the same generation")
		}
		matches++
		at = r.TS
	}
	if matches == 0 {
		for _, r := range records {
			if r.Type == "session_compact" && r.CompactionID == journalID && !sameGeneration(r, e) {
				return reject("matching compaction belongs to a replaced generation")
			}
		}
		return pending("no matching native compaction yet")
	}
	if matches > 1 {
		return reject("repeated compaction for the same journal ID")
	}
	return Result{Decision: Accept, Reason: "native manual compaction matched the new journal ID", At: at}
}

// AssetPath resolves and byte-verifies the bundled observer asset. It mirrors
// the managed policy resolver: an absolute, versioned filename at a regular
// file path with exact expected bytes. A skill without the asset yields a
// verification error, which callers treat as "observer unavailable" and keep
// the legacy behavior.
func AssetPath(env platform.Env, cwd string) (string, error) {
	want := ObserverBytes
	if want == "" {
		return "", errors.New("OMP observer asset digest is not compiled into this build")
	}
	skill := platform.SkillDir(env)
	if !filepath.IsAbs(skill) {
		skill = filepath.Join(cwd, skill)
	}
	path, err := filepath.EvalSymlinks(filepath.Join(skill, "templates", ObserverAsset))
	if err != nil {
		return "", fmt.Errorf("native OMP observer %s is unavailable: %w", ObserverAsset, err)
	}
	if !filepath.IsAbs(path) || filepath.Base(path) != ObserverAsset || strings.ContainsAny(path, "\t\r\n") {
		return "", fmt.Errorf("native OMP observer %s requires its versioned filename at an absolute path without tabs or line breaks", ObserverAsset)
	}
	file, err := platform.OpenRegularFile(path)
	if err != nil {
		return "", fmt.Errorf("native OMP observer %s is unreadable: %w", ObserverAsset, err)
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.LimitReader(file, int64(len(want)+1)))
	if err != nil || string(body) != want {
		return "", fmt.Errorf("native OMP observer %s is invalid; reinstall the matching Soho skill", ObserverAsset)
	}
	return path, nil
}

// File is a pinned, bounded reader for one observer event file. A live
// no-follow descriptor is held for the lifetime of the File: every Read
// takes bytes from that pinned inode and fstat of the same handle, so a
// path replacement cannot slip different evidence in. The end offset and
// the pinned identity are captured at Open. The announced path is still
// rechecked on every read, so a symlink, replacement or truncation cannot
// slip a different file in either.
type File struct {
	path   string
	dir    string
	file   *os.File
	info   os.FileInfo
	offset int64
}

// Open pins the current regular file and its end offset as a before-send
// baseline. Only an exact ENOENT establishes a cold absence; permission,
// symlink, directory and replacement errors fail closed. The returned File
// keeps its descriptor open: the caller must Close it.
func Open(ctx context.Context, path, dir string) (File, bool) {
	var zero File
	if ctx.Err() != nil || !filepath.IsAbs(path) || path == "" {
		return zero, false
	}
	clean := filepath.Clean(path)
	if dir != "" && !filepath.IsAbs(dir) {
		return zero, false
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return zero, false
	}
	if !info.Mode().IsRegular() {
		return zero, false
	}
	if beforeOpenFileTestHook != nil {
		beforeOpenFileTestHook()
	}
	file, err := platform.OpenRegularFileNoFollow(clean)
	if err != nil {
		return zero, false
	}
	if openRawFileTestHook != nil {
		openRawFileTestHook(file)
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = file.Close()
		return zero, false
	}
	if !containedIn(clean, dir) || !current(ctx, clean, opened) {
		_ = file.Close()
		return zero, false
	}
	if OpenFileTestHook != nil {
		OpenFileTestHook(file)
	}
	return File{path: clean, dir: dir, file: file, info: opened, offset: opened.Size()}, true
}

// beforeOpenFileTestHook runs between the pathname stat and the open.
var beforeOpenFileTestHook func()

// openRawFileTestHook observes the original descriptor before Open validates it.
var openRawFileTestHook func(*os.File)

// OpenFileTestHook is a test-only observer of the exact descriptor returned
// by a successful Open. The caller of Open retains ownership of the file.
var OpenFileTestHook func(*os.File)

// Close releases the pinned descriptor and is idempotent. A zero or
// already-closed File is a no-op.
func (f *File) Close() {
	if f == nil || f.file == nil {
		return
	}
	_ = f.file.Close()
	f.file = nil
}

// Read returns records appended after the pinned baseline. confirm, when set,
// must also hold at the end of the bounded read. A replaced inode, a shrunk
// file, an incomplete tail or a context deadline fails closed. Reads take
// bytes only from the pinned descriptor; the announced path is still
// rechecked on every read.
func (f *File) Read(ctx context.Context, confirm func() bool) ([]Record, bool) {
	if ctx.Err() != nil || f.file == nil {
		return nil, false
	}
	info, err := f.file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(f.info, info) {
		return nil, false
	}
	size := info.Size() - f.offset
	if size < 0 || size > MaxFileBytes {
		return nil, false
	}
	var data []byte
	if size > 0 {
		data = make([]byte, int(size))
		if _, err := f.file.ReadAt(data, f.offset); err != nil || data[len(data)-1] != '\n' {
			return nil, false
		}
	}
	records, ok := Parse(data)
	if !ok || ctx.Err() != nil || (confirm != nil && !confirm()) || !containedIn(f.path, f.dir) || !current(ctx, f.path, info) {
		return nil, false
	}
	return records, true
}

func current(ctx context.Context, path string, opened os.FileInfo) bool {
	if ctx.Err() != nil {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && os.SameFile(opened, info) && info.Size() == opened.Size() && ctx.Err() == nil
}

// containedIn refuses a redirected event file that resolves outside the
// launch's private state directory. A regular file directly inside dir is
// admitted; a path that escapes through ".." or a symlink is not.
func containedIn(path, dir string) bool {
	if dir == "" {
		return true
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false
	}
	base, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return false
	}
	relResolved, err := filepath.Rel(base, resolved)
	return err == nil && relResolved != ".." && !strings.HasPrefix(relResolved, ".."+string(filepath.Separator))
}

// ReadAll reads the whole event file from offset zero under the same bounded,
// no-follow, regular-file and containment checks as File.Read. It is for
// callers such as compact that must consider records written before they were
// called.
func ReadAll(ctx context.Context, path, dir string) ([]Record, bool) {
	file, ok := Open(ctx, path, dir)
	if !ok {
		return nil, false
	}
	defer file.Close()
	file.offset = 0
	return file.Read(ctx, nil)
}

// Absence reports whether path is exactly absent, so a caller can arm a
// cold baseline. Any other os error fails closed.
func Absence(ctx context.Context, path string) bool {
	if ctx.Err() != nil || !filepath.IsAbs(path) {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}
