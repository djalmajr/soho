package ompevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// The decision sidecar lives in the same owned generation as the observer. One
// maximum record of headroom is left unwritten by the producer and treated as
// saturation by the reader; both sides use this same boundary.
const (
	DecisionFile          = "decisions.jsonl"
	DecisionMaxFileBytes  = 64 << 10
	DecisionMaxRecordSize = 512
	DecisionDataLimit     = DecisionMaxFileBytes - DecisionMaxRecordSize
	// DecisionUnknownThreshold is the largest sidecar whose remaining
	// writable headroom still fits one maximum record. Anything larger means
	// the producer would drop the next fact, so the reader reports unknown.
	DecisionUnknownThreshold = DecisionDataLimit - DecisionMaxRecordSize
	DecisionMinTS            = 1_000_000_000
	DecisionMaxTS            = 100_000_000_000_000
)

var (
	decisionFileToken = `"` + "__SOHO_DECISION_FILE__" + `"`
	modelRequestToken = `"` + "__SOHO_MODEL_REQUEST_FILE__" + `"`
	modelReceiptToken = `"` + "__SOHO_MODEL_RECEIPT_FILE__" + `"`
	decisionToolName  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	decisionCallID    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// DecisionFact is one bounded approval fact. The mode appears only on a request
// and approved only on a resolution; a raw call id, reason or tool argument is
// never represented.
type DecisionFact struct {
	V          int
	Type       string
	PID        int64
	Session    string
	Terminal   string
	Generation string
	TS         int64
	Tool       string
	Call       string
	Mode       string
	Approved   *bool
}

var decisionBaseKeys = map[string]bool{
	"v": true, "type": true, "pid": true, "session": true, "terminal": true,
	"generation": true, "ts": true, "tool": true, "call": true,
}

// decisionField decodes one non-null key with its exact JSON type. An absent
// key and an explicit JSON null are both refused, so a type-forbidden key
// cannot hide as null.
func decisionField(fields map[string]json.RawMessage, key string, target any) bool {
	raw, ok := fields[key]
	if !ok || string(raw) == "null" {
		return false
	}
	return json.Unmarshal(raw, target) == nil
}

var decisionTools = map[string]bool{
	"read": true, "write": true, "edit": true, "bash": true,
	"grep": true, "glob": true, "web": true, "other": true,
}

// ParseDecisions accepts a whole sidecar file and fails closed on any extra
// key, wrong JSON type, malformed line, missing newline or forbidden record.
// A zero-length file is a valid empty fact set.
func ParseDecisions(data []byte) ([]DecisionFact, bool) {
	if len(data) > DecisionUnknownThreshold {
		return nil, false
	}
	if len(data) == 0 {
		return nil, true
	}
	if data[len(data)-1] != '\n' {
		return nil, false
	}
	lines := bytes.Split(data[:len(data)-1], []byte("\n"))
	out := make([]DecisionFact, 0, len(lines))
	for _, line := range lines {
		if len(line) == 0 || len(line) >= DecisionMaxRecordSize || !decisionKeysUnique(line) {
			return nil, false
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(line, &fields) != nil || len(fields) == 0 {
			return nil, false
		}
		var typ string
		if !decisionField(fields, "type", &typ) ||
			(typ != "approval_requested" && typ != "approval_resolved") {
			return nil, false
		}
		for key := range fields {
			if !decisionBaseKeys[key] {
				if typ == "approval_requested" && key == "mode" {
					continue
				}
				if typ == "approval_resolved" && key == "approved" {
					continue
				}
				return nil, false
			}
			if typ == "approval_requested" && key == "approved" {
				return nil, false
			}
			if typ == "approval_resolved" && key == "mode" {
				return nil, false
			}
		}
		var fact DecisionFact
		if !decisionField(fields, "v", &fact.V) || fact.V != 1 ||
			!decisionField(fields, "pid", &fact.PID) || fact.PID <= 0 ||
			!decisionField(fields, "session", &fact.Session) ||
			!decisionField(fields, "terminal", &fact.Terminal) ||
			!decisionField(fields, "generation", &fact.Generation) ||
			!decisionField(fields, "ts", &fact.TS) ||
			!decisionField(fields, "tool", &fact.Tool) ||
			!decisionField(fields, "call", &fact.Call) {
			return nil, false
		}
		fact.Type = typ
		if fact.TS < DecisionMinTS || fact.TS > DecisionMaxTS ||
			!validDecisionText(fact.Session) || !transport.ValidTerminalName(fact.Terminal) ||
			!safeGeneration(fact.Generation) || !decisionToolName.MatchString(fact.Tool) ||
			!decisionTools[fact.Tool] || !decisionCallID.MatchString(fact.Call) {
			return nil, false
		}
		if typ == "approval_requested" {
			if !decisionField(fields, "mode", &fact.Mode) || !validApprovalMode(fact.Mode) {
				return nil, false
			}
		} else {
			var approved bool
			if !decisionField(fields, "approved", &approved) {
				return nil, false
			}
			fact.Approved = &approved
		}
		out = append(out, fact)
	}
	return out, true
}

// decisionKeysUnique refuses a record whose JSON object repeats a key, which
// encoding/json would otherwise resolve by last-wins and could mix two
// identities into one accepted fact.
func decisionKeysUnique(line []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(line))
	var objects []map[string]bool
	expectKey := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		switch value := token.(type) {
		case json.Delim:
			switch rune(value) {
			case '{':
				objects = append(objects, map[string]bool{})
				expectKey = true
			case '}':
				if len(objects) == 0 {
					return false
				}
				objects = objects[:len(objects)-1]
				expectKey = true
			case '[':
				objects = append(objects, nil)
				expectKey = false
			case ']':
				if len(objects) == 0 {
					return false
				}
				objects = objects[:len(objects)-1]
				expectKey = true
			}
		case string:
			if expectKey && len(objects) > 0 && objects[len(objects)-1] != nil {
				current := objects[len(objects)-1]
				if current[value] {
					return false
				}
				current[value] = true
				expectKey = false
			} else {
				expectKey = true
			}
		default:
			expectKey = true
		}
	}
}

func validDecisionText(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	return !strings.ContainsAny(value, "\x00\t\r\n")
}

func validApprovalMode(mode string) bool {
	return mode == "always-ask" || mode == "write" || mode == "yolo"
}

// DecisionsPath is the private sidecar path for one exact generation.
func DecisionsPath(stateDir, generation string) string {
	return filepath.Join(stateDir, "omp-events", generation, DecisionFile)
}

// ReadDecisions reads the whole sidecar through a no-follow regular-file open
// with a bounded size and an inode check after the read. Absence is a valid
// empty fact set; a symlink, a nonregular file, saturation, a partial tail or
// any malformed record fails closed as unknown.
func ReadDecisions(ctx context.Context, stateDir, generation string) ([]DecisionFact, bool) {
	if ctx.Err() != nil || !filepath.IsAbs(stateDir) || !safeGeneration(generation) {
		return nil, false
	}
	dir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(dir) {
		return nil, false
	}
	genDir := filepath.Join(dir, generation)
	genInfo, err := os.Lstat(genDir)
	if err != nil || !genInfo.IsDir() || genInfo.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	path := DecisionsPath(stateDir, generation)
	if filepath.Dir(path) != genDir {
		return nil, false
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > DecisionUnknownThreshold {
		return nil, false
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return nil, false
	}
	data, err := func() ([]byte, error) {
		defer func() { _ = file.Close() }()
		opened, statErr := file.Stat()
		if statErr != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			return nil, errors.New("decision sidecar inode changed before read")
		}
		return io.ReadAll(io.LimitReader(file, DecisionDataLimit+1))
	}()
	if err != nil || len(data) > DecisionUnknownThreshold {
		return nil, false
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || current.Size() != info.Size() || ctx.Err() != nil {
		return nil, false
	}
	return ParseDecisions(data)
}

// DecisionExpectation pins the sidecar to one exact launch observation.
type DecisionExpectation struct {
	Generation string
	Terminal   string
	Session    string
	PID        int64
}

// PendingApproval reports one unmatched approval request for an exact launch.
// A later matching resolution ends the fact; a resolution without a request is
// ignored. Duplicate requests, more than one pending request, malformed facts
// or an unreadable sidecar are unknown. The result is evidence only: it never
// authorizes an answer and says nothing about terminal readiness.
func PendingApproval(ctx context.Context, stateDir, generation string, expected DecisionExpectation) (tool string, pending, known bool) {
	records, ok := ReadDecisions(ctx, stateDir, generation)
	if !ok {
		return "", false, false
	}
	// Pair in file order. A resolution can only close a request that already
	// exists in this identity's history; an early resolution is ignored when a
	// later request arrives.
	requests := map[string]DecisionFact{}
	seenRequest := map[string]bool{}
	seenResolution := map[string]bool{}
	closed := false
	for _, record := range records {
		if record.Generation != expected.Generation || record.Terminal != expected.Terminal ||
			record.Session != expected.Session || record.PID != expected.PID {
			continue
		}
		switch record.Type {
		case "approval_requested":
			if seenRequest[record.Call] || record.Approved != nil || !validApprovalMode(record.Mode) {
				return "", false, false
			}
			seenRequest[record.Call] = true
			requests[record.Call] = record
		case "approval_resolved":
			if seenResolution[record.Call] || record.Mode != "" || record.Approved == nil {
				return "", false, false
			}
			seenResolution[record.Call] = true
			request, open := requests[record.Call]
			if !open {
				continue
			}
			if request.Tool != record.Tool {
				return "", false, false
			}
			delete(requests, record.Call)
			closed = true
		}
	}
	for _, request := range requests {
		if pending {
			return "", false, false
		}
		tool, pending = request.Tool, true
	}
	return tool, pending, pending || closed
}

// MaterializeDecisionCore writes a byte-verified decision observer into an
// already minted generation directory. It shares the observer's private layout
// and never edits the observer or shutdown assets.
func MaterializeDecisionCore(template []byte, stateDir, generation string) (string, error) {
	if len(template) == 0 || !filepath.IsAbs(stateDir) || !safeGeneration(generation) {
		return "", errors.New("ompevents: incomplete decision materialization inputs")
	}
	body := string(template)
	for _, token := range []string{decisionFileToken, modelRequestToken, modelReceiptToken, shutdownGenerationToken, terminalExprToken, terminalGuardToken} {
		if !strings.Contains(body, token) {
			return "", errors.New("ompevents: decision template is missing a substitution token")
		}
	}
	eventsDir := filepath.Join(stateDir, "omp-events")
	if !ownedEventsDir(eventsDir) {
		return "", errors.New("ompevents: managed event directory is not owned")
	}
	dir := filepath.Join(eventsDir, generation)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("ompevents: launch generation directory is not owned")
	}
	body = strings.ReplaceAll(body, decisionFileToken, strconv.Quote(DecisionsPath(stateDir, generation)))
	body = strings.ReplaceAll(body, modelRequestToken, strconv.Quote(filepath.Join(dir, ModelRequestFile)))
	body = strings.ReplaceAll(body, modelReceiptToken, strconv.Quote(filepath.Join(dir, ModelReceiptFile)))
	body = strings.ReplaceAll(body, shutdownGenerationToken, strconv.Quote(generation))
	body = strings.ReplaceAll(body, terminalExprToken, coreTerminalExpr)
	body = strings.ReplaceAll(body, terminalGuardToken, coreTerminalGuard)
	for _, stale := range []string{"__SOHO_DECISION_FILE__", "__SOHO_MODEL_REQUEST_FILE__", "__SOHO_MODEL_RECEIPT_FILE__", "__SOHO_GENERATION__", terminalExprToken, terminalGuardToken} {
		if strings.Contains(body, stale) {
			return "", errors.New("ompevents: decision template has an unreplaced token")
		}
	}
	path := filepath.Join(dir, DecisionAsset)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return "", errors.New("ompevents: cannot write the private decision observer")
	}
	return path, nil
}
