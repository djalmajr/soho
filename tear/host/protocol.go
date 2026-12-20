// The tear host protocol (v4) codec: the JSON-lines channel tear speaks to a
// process host started with `tear test --host '<command>'`.
//
// tear drives the host: it sends one request per line ({v, id, op, ...}) and
// reads one reply per line ({v, id, ok, ...}). Clock and sequence fields are
// u64 values as decimal strings — nothing is coerced: a number where a decimal
// string belongs is a protocol error. A single raw line is capped at 1 MiB
// (MAX_FRAME_BYTES); larger frames arrive split into chunk lines
// ({"v":4,"chunk":{id,seq,total,data}}) and are reassembled here up to the
// protocol's limits (4096 chunks, 16 in-flight streams, 64 MiB reassembled).
// The channel is file descriptors 3 and 4 when tear names them in
// TEAR_CHANNEL_FDS (its default for a host it starts), stdin/stdout when
// driven by hand.
//
// The field shapes here mirror the installed reference decoder in
// @anomaly/tear/dist/host/system/protocol.js (decodeSystemRequest,
// decodeSystemReply, FrameReassembler), which is byte-for-byte what tear
// accepts: every reply carries idle, out, nextTimerNs, timers, events, done,
// decisions (each log with its required 'forced') and nodes; a failed request
// line is answered the way the protocol says — a failed reply of kind
// "protocol" carrying the request's id when it has one; an 'assert' error
// carries a failure with a name; an unknown op fails. A decode failure
// without an id (invalid JSON, a non-object frame, a missing or invalid id)
// is fatal the way the reference's serveSystemOn is: no frame is written and
// serving stops; a JSON null where the reference expects an array, object or
// map is a protocol refusal, never a nil container.
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// protocolVersion is the only host protocol version tear 0.4 speaks (v4).
const protocolVersion = 4

// maxLineBytes is the single-line frame cap (1 MiB), matching tear's
// MAX_FRAME_BYTES; a raw line over it is a protocol error, not a truncated
// frame.
const maxLineBytes = 1024 * 1024

// The chunk-frame limits, matching tear's tear-protocol constants.
const (
	maxChunksPerFrame   = 4096             // MAX_CHUNKS_PER_FRAME
	maxInFlightStreams  = 16               // MAX_IN_FLIGHT_STREAMS
	maxReassembledBytes = 64 * 1024 * 1024 // DEFAULT_MAX_REASSEMBLED_BYTES
	maxSafeIntegerFloat = 1<<53 - 1        // Number.MAX_SAFE_INTEGER
)

// maxSafeID is the largest chunk stream id the reference accepts.
const maxSafeID = int64(maxSafeIntegerFloat)

// messageKinds are the message kinds a reply's out or a turn's deliver may
// carry (MESSAGE_KINDS).
var messageKinds = []string{
	"request", "response", "chunk", "end", "reset",
	"ws-open", "ws-accept", "ws-message", "ws-close",
	"call", "call-return", "enqueue",
}

// errorKinds are the error kinds a failed reply may carry (SYSTEM_ERROR_KINDS).
var errorKinds = []string{
	"defect", "settle-did-work", "no-quiet", "unknown-node", "not-open",
	"unhooked-traffic", "unhooked-time", "webgpu-refused", "protocol", "assert",
}

// Request is one decoded request line: the op plus the raw values of the
// fields the host reads (everything else is validated and ignored).
type Request struct {
	ID  int
	Op  string
	Raw map[string]json.RawMessage
}

// str reads a string field, reporting ok=false when absent.
func (r Request) str(field string) (string, bool) {
	v, ok := r.Raw[field]
	if !ok {
		return "", false
	}
	s, ok := jsonString(v)
	if !ok {
		return "", false
	}
	return s, true
}

// strOrNull reads a string-or-null field.
func (r Request) strOrNull(field string) (string, bool) {
	v, ok := r.Raw[field]
	if !ok || string(v) == "null" {
		return "", false
	}
	s, ok := jsonString(v)
	if !ok {
		return "", false
	}
	return s, true
}

// Reply is one reply line, in the field order and shape tear decodes.
type Reply struct {
	V           int            `json:"v"`
	ID          int            `json:"id"`
	OK          bool           `json:"ok"`
	Result      any            `json:"result,omitempty"`
	Pending     bool           `json:"pending,omitempty"`
	Idle        bool           `json:"idle"`
	Out         []any          `json:"out"`
	NextTimerNs *string        `json:"nextTimerNs"`
	Timers      map[string]any `json:"timers"`
	Events      []any          `json:"events"`
	Done        []any          `json:"done"`
	Decisions   Decisions      `json:"decisions"`
	Nodes       []NodeRef      `json:"nodes"`
	Error       *ErrorBody     `json:"error,omitempty"`
}

// Decisions carries the two schedule streams; this host has no schedulable
// tasks, so both logs are empty (tear reads a missing stream as empty, but
// every log it finds must carry its required 'forced').
type Decisions struct {
	Platform ScheduleLog `json:"platform"`
	Runtime  ScheduleLog `json:"runtime"`
}

// ScheduleLog is one stream's schedule log: no decisions made. 'forced' is a
// required field of every log the reference decoder reads.
type ScheduleLog struct {
	Decisions []any `json:"decisions"`
	Forced    int   `json:"forced"`
}

// NodeRef is one live node of the host.
type NodeRef struct {
	Name string `json:"name"`
}

// ErrorBody is a failed reply's error; kind "assert" carries the failure.
type ErrorBody struct {
	Kind    string   `json:"kind"`
	Message string   `json:"message"`
	Failure *Failure `json:"failure,omitempty"`
}

// Failure is the assertion a check failed: name is the failure's identity.
type Failure struct {
	Name     string `json:"name,omitempty"`
	Message  string `json:"message"`
	Expected any    `json:"expected,omitempty"`
	Observed any    `json:"observed,omitempty"`
	// KnownBug marks the failure as a declared known bug (the reference's
	// knownBug wire field): tear masks it per --masks (skip by default)
	// instead of failing the run, and reports it as a known bug under
	// --masks run.
	KnownBug bool `json:"knownBug,omitempty"`
	// Issue names the ticket tracking a known bug (the reference's issue
	// field), carried next to knownBug.
	Issue string `json:"issue,omitempty"`
}

// newReply starts a reply for a request: the fields every reply carries.
func newReply(id int, nodes []string) *Reply {
	timers := map[string]any{}
	refs := make([]NodeRef, 0, len(nodes))
	for _, n := range nodes {
		timers[n] = nil
		refs = append(refs, NodeRef{Name: n})
	}
	return &Reply{
		V:         protocolVersion,
		ID:        id,
		OK:        true,
		Idle:      true,
		Out:       []any{},
		Timers:    timers,
		Events:    []any{},
		Done:      []any{},
		Decisions: Decisions{Platform: ScheduleLog{Decisions: []any{}}, Runtime: ScheduleLog{Decisions: []any{}}},
		Nodes:     refs,
	}
}

// okResult completes a reply with a result value.
func (r *Reply) okResult(result any) *Reply {
	r.OK = true
	r.Result = result
	return r
}

// failDefect completes a reply as a host defect (a protocol surprise, a bug
// in the host itself): tear surfaces it as an infrastructure failure.
func (r *Reply) failDefect(message string) *Reply {
	r.OK = false
	r.Error = &ErrorBody{Kind: "defect", Message: message}
	return r
}

// failProtocol completes a reply as a refused request line: the way the
// protocol answers a request that fails strict decoding, carrying the
// request's id when the line gave one.
func (r *Reply) failProtocol(message string) *Reply {
	r.OK = false
	r.Error = &ErrorBody{Kind: "protocol", Message: message}
	return r
}

// failAssert completes a reply as a failed check: the named assertion broke.
func (r *Reply) failAssert(name, message string, expected, observed any) *Reply {
	r.OK = false
	r.Error = &ErrorBody{
		Kind:    "assert",
		Message: message,
		Failure: &Failure{Name: name, Message: message, Expected: expected, Observed: observed},
	}
	return r
}

// line encodes the reply as one JSON line.
func (r *Reply) line() (string, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	if len(b) > maxLineBytes {
		return "", fmt.Errorf("reply exceeds the %d-byte line cap", maxLineBytes)
	}
	return string(b), nil
}

// ---------------------------------------------------------------------------------------------
// Strict request decoding, mirroring decodeSystemRequest.

// decodeWhere prefixes the field errors of one request line, as the
// reference's Reader does ("<op> request: ...").
type decodeWhere string

func (w decodeWhere) fail(format string, args ...any) error {
	return fmt.Errorf("%s: %s", string(w), fmt.Sprintf(format, args...))
}

// jsonNumber reports whether raw holds a JSON number and returns its value;
// a string, bool, null, object or array is not a number, exactly as the
// reference's typeof checks say.
func jsonNumber(raw json.RawMessage) (float64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, false
	}
	if c := s[0]; c != '-' && (c < '0' || c > '9') {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, false
	}
	return f, true
}

// isJSONNull reports whether raw holds the JSON null literal: where the
// reference expects an array, object or map, null is a refusal, never a nil
// container (Go's json.Unmarshal would read null into a nil slice or map).
func isJSONNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

// scanJSONString scans one raw JSON string token. It returns the byte after
// the closing quote, or lone=true when an escape denotes an unpaired UTF-16
// surrogate. Backslash pairs are consumed as escapes: `\\ud800` is literal
// text, while `\\\ud800` contains a real surrogate escape.
func scanJSONString(input string, start int) (end int, lone bool) {
	for i := start + 1; i < len(input); {
		switch input[i] {
		case '"':
			return i + 1, false
		case '\\':
			if i+1 >= len(input) {
				return 0, false
			}
			if input[i+1] != 'u' {
				i += 2
				continue
			}
			if i+6 > len(input) {
				return 0, false
			}
			code, ok := jsonHex4(input[i+2 : i+6])
			if !ok {
				return 0, false
			}
			if code >= 0xd800 && code <= 0xdbff {
				if i+12 <= len(input) && input[i+6] == '\\' && input[i+7] == 'u' {
					low, lowOK := jsonHex4(input[i+8 : i+12])
					if lowOK && low >= 0xdc00 && low <= 0xdfff {
						i += 12
						continue
					}
				}
				return 0, true
			}
			if code >= 0xdc00 && code <= 0xdfff {
				return 0, true
			}
			i += 6
		default:
			i++
		}
	}
	return 0, false
}

func jsonHex4(s string) (int, bool) {
	value := 0
	for i := 0; i < len(s); i++ {
		value <<= 4
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			value += int(c - '0')
		case c >= 'a' && c <= 'f':
			value += int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value += int(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

// hasLoneSurrogateEscape reports whether any raw JSON string token in raw
// contains a lone surrogate escape. Scanning complete tokens also covers
// object keys, which encoding/json would otherwise replace during Unmarshal.
func hasLoneSurrogateEscape(raw json.RawMessage) bool {
	input := strings.TrimSpace(string(raw))
	for i := 0; i < len(input); {
		if input[i] != '"' {
			i++
			continue
		}
		end, lone := scanJSONString(input, i)
		if lone {
			return true
		}
		if end == 0 {
			return false
		}
		i = end
	}
	return false
}

// hasLoneSurrogateEscapeInObjectKeys checks raw object keys before encoding/json
// replaces them. Decoder offsets retain the original key token, including its
// escapes, while Decode skips each value without losing the next key boundary.
func hasLoneSurrogateEscapeInObjectKeys(raw json.RawMessage) bool {
	input := strings.TrimSpace(string(raw))
	decoder := json.NewDecoder(strings.NewReader(input))
	if _, err := decoder.Token(); err != nil {
		return false
	}
	for decoder.More() {
		start := int(decoder.InputOffset())
		if _, err := decoder.Token(); err != nil {
			return false
		}
		end := int(decoder.InputOffset())
		segment := input[start:end]
		if quote := strings.IndexByte(segment, '"'); quote >= 0 {
			if hasLoneSurrogateEscape(json.RawMessage(segment[quote:])) {
				return true
			}
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return false
		}
	}
	return false
}

// jsonStringError keeps the existing shape error, but says why a string was
// refused when its raw token contains a lone surrogate escape.
func jsonStringError(raw json.RawMessage, field, requirement string) error {
	if hasLoneSurrogateEscape(raw) {
		return fmt.Errorf("'%s' contains a lone surrogate escape", field)
	}
	return fmt.Errorf("'%s' must be %s", field, requirement)
}

// jsonString reports whether raw holds a JSON string and returns it.
func jsonString(raw json.RawMessage) (string, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s[0] != '"' {
		return "", false
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", false
	}
	if hasLoneSurrogateEscape(raw) {
		return "", false
	}
	return out, true
}

// jsonBool reports whether raw holds a JSON boolean and returns it.
func jsonBool(raw json.RawMessage) (bool, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "true" {
		return true, true
	}
	if s == "false" {
		return false, true
	}
	return false, false
}

// jsonInt reads a JSON integer field in min..max (the reference's int).
func jsonInt(raw json.RawMessage, field string, min, max float64) (int, error) {
	f, ok := jsonNumber(raw)
	if !ok || f != math.Trunc(f) || f < min || f > max {
		return 0, fmt.Errorf("'%s' must be an integer in %d..%d", field, int64(min), int64(max))
	}
	return int(f), nil
}

var u64Pattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// u64String reads a decimal u64 string field (the reference's u64): nothing
// is coerced, so a number where a decimal string belongs is an error.
func u64String(raw json.RawMessage, field string) (uint64, error) {
	s, ok := jsonString(raw)
	if !ok {
		return 0, jsonStringError(raw, field, "a decimal u64 string")
	}
	if !u64Pattern.MatchString(s) {
		return 0, fmt.Errorf("'%s' must be a decimal u64 string", field)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("'%s' must fit in 64 bits", field)
	}
	return n, nil
}

// decodeKeys refuses every key outside allowed (the reference's keys).
func decodeKeys(o map[string]json.RawMessage, where decodeWhere, allowed ...string) error {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !slices.Contains(allowed, k) {
			return where.fail("unknown field '%s'", k)
		}
	}
	return nil
}

// decodeHas reads a required field (the reference's has).
func decodeHas(o map[string]json.RawMessage, field string) (json.RawMessage, error) {
	v, ok := o[field]
	if !ok {
		return nil, fmt.Errorf("missing field '%s'", field)
	}
	return v, nil
}

// decodeStr reads a required string field.
func decodeStr(o map[string]json.RawMessage, where decodeWhere, field string) (string, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return "", where.fail("%s", err)
	}
	s, ok := jsonString(v)
	if !ok {
		return "", where.fail("%s", jsonStringError(v, field, "a string"))
	}
	return s, nil
}

// decodeNonEmpty reads a required non-empty string field.
func decodeNonEmpty(o map[string]json.RawMessage, where decodeWhere, field string) (string, error) {
	s, err := decodeStr(o, where, field)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", where.fail("'%s' must not be empty", field)
	}
	return s, nil
}

// decodeStrOrNull reads a required string-or-null field.
func decodeStrOrNull(o map[string]json.RawMessage, where decodeWhere, field string) (string, bool, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return "", false, where.fail("%s", err)
	}
	if strings.TrimSpace(string(v)) == "null" {
		return "", false, nil
	}
	s, ok := jsonString(v)
	if !ok {
		return "", false, where.fail("%s", jsonStringError(v, field, "a string or null"))
	}
	return s, true, nil
}

// decodeBool reads a required boolean field.
func decodeBool(o map[string]json.RawMessage, where decodeWhere, field string) (bool, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return false, where.fail("%s", err)
	}
	b, ok := jsonBool(v)
	if !ok {
		return false, where.fail("'%s' must be a boolean", field)
	}
	return b, nil
}

// decodeU64 reads a required decimal u64 string field.
func decodeU64(o map[string]json.RawMessage, where decodeWhere, field string) (uint64, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return 0, where.fail("%s", err)
	}
	n, err := u64String(v, field)
	if err != nil {
		return 0, where.fail("%s", err)
	}
	return n, nil
}

// decodeStrings reads a required array of strings field.
func decodeStrings(o map[string]json.RawMessage, where decodeWhere, field string) ([]string, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return nil, where.fail("%s", err)
	}
	if isJSONNull(v) {
		return nil, where.fail("'%s' must be an array of strings", field)
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(v, &raws); err != nil {
		return nil, where.fail("'%s' must be an array of strings", field)
	}
	out := make([]string, 0, len(raws))
	for _, raw := range raws {
		s, ok := jsonString(raw)
		if !ok {
			return nil, where.fail("%s", jsonStringError(raw, field, "an array of strings"))
		}
		out = append(out, s)
	}
	return out, nil
}

// decodeStringMap reads a required object-of-strings field.
func decodeStringMap(o map[string]json.RawMessage, where decodeWhere, field string) (map[string]string, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return nil, where.fail("%s", err)
	}
	if isJSONNull(v) {
		return nil, where.fail("'%s' must be an object", field)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil {
		return nil, where.fail("'%s' must be an object", field)
	}
	if hasLoneSurrogateEscapeInObjectKeys(v) {
		return nil, where.fail("'%s' contains a lone surrogate escape", field)
	}
	out := map[string]string{}
	for k, raw := range m {
		s, ok := jsonString(raw)
		if !ok {
			return nil, where.fail("%s", jsonStringError(raw, field+"."+k, "a string"))
		}
		out[k] = s
	}
	return out, nil
}

// decodeObject reads a required object field as raw members.
func decodeObject(o map[string]json.RawMessage, where decodeWhere, field string) (map[string]json.RawMessage, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return nil, where.fail("%s", err)
	}
	if isJSONNull(v) {
		return nil, where.fail("'%s' must be an object", field)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil {
		return nil, where.fail("'%s' must be an object", field)
	}
	return m, nil
}

// decodeArray reads a required array field.
func decodeArray(o map[string]json.RawMessage, where decodeWhere, field string) ([]json.RawMessage, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return nil, where.fail("%s", err)
	}
	if isJSONNull(v) {
		return nil, where.fail("'%s' must be an array", field)
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(v, &raws); err != nil {
		return nil, where.fail("'%s' must be an array", field)
	}
	return raws, nil
}

// headerValue reads one header value the way the reference's isHeaderValue
// does: a string, or an array of two or more strings. It returns the value's
// text (the raw array when it is one); the host validates headers, it never
// replays them.
func headerValue(raw json.RawMessage) (string, bool) {
	if s, ok := jsonString(raw); ok {
		return s, true
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) < 2 {
		return "", false
	}
	for _, item := range arr {
		if _, ok := jsonString(item); !ok {
			return "", false
		}
	}
	return strings.TrimSpace(string(raw)), true
}

// decodeHeaders reads a headers field (the reference's headers): an object
// whose values are strings or arrays of two or more strings. A null, an
// array or a scalar is refused — the reference's obj check admits no other
// shape.
func decodeHeaders(o map[string]json.RawMessage, where decodeWhere, field string) (map[string]string, error) {
	v, err := decodeHas(o, field)
	if err != nil {
		return nil, where.fail("%s", err)
	}
	if isJSONNull(v) {
		return nil, where.fail("'%s' must be an object", field)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(v, &m); err != nil || m == nil {
		return nil, where.fail("'%s' must be an object", field)
	}
	if hasLoneSurrogateEscapeInObjectKeys(v) {
		return nil, where.fail("'%s' contains a lone surrogate escape", field)
	}
	out := map[string]string{}
	for k, raw := range m {
		s, ok := headerValue(raw)
		if !ok {
			return nil, where.fail("%s", jsonStringError(raw, field+"."+k, "a string or an array of two or more strings"))
		}
		out[k] = s
	}
	return out, nil
}

var strictBase64 = regexp.MustCompile(`^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$`)

// decodeBody reads a message body: { text } or { bytes } base64.
func decodeBody(raw json.RawMessage, where decodeWhere, field string) error {
	var b map[string]json.RawMessage
	if err := json.Unmarshal(raw, &b); err != nil {
		return where.fail("'%s' must be an object", field)
	}
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) != 1 || (keys[0] != "text" && keys[0] != "bytes") {
		return where.fail("'%s' must be { text } or { bytes }", field)
	}
	if keys[0] == "text" {
		if _, ok := jsonString(b["text"]); !ok {
			return where.fail("%s", jsonStringError(b["text"], field+".text", "a string"))
		}
		return nil
	}
	s, ok := jsonString(b["bytes"])
	if !ok {
		return where.fail("%s", jsonStringError(b["bytes"], field+".bytes", "base64"))
	}
	if !strictBase64.MatchString(s) {
		return where.fail("'%s.bytes' must be base64", field)
	}
	return nil
}

// decodeMessage reads one message, strictly (the reference's readMessage):
// the common fields, the payload of its kind, and 'seq' only when withSeq.
func decodeMessage(raw json.RawMessage, where decodeWhere, withSeq bool) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", where.fail("'message' must be an object")
	}
	kind, err := decodeStr(m, where, "kind")
	if err != nil {
		return "", err
	}
	if !slices.Contains(messageKinds, kind) {
		return "", where.fail("unknown message kind '%s'", kind)
	}
	fields := []string{"seq", "conn", "from", "to", "kind"}
	switch kind {
	case "request":
		fields = append(fields, "method", "url", "headers", "body")
	case "response":
		fields = append(fields, "status", "headers", "body", "stream")
	case "chunk":
		fields = append(fields, "body")
	case "end":
	case "reset":
		fields = append(fields, "reason")
	case "ws-open":
		fields = append(fields, "url", "protocols")
	case "ws-accept":
		fields = append(fields, "protocol")
	case "ws-message":
		fields = append(fields, "body")
	case "ws-close":
		fields = append(fields, "code", "reason")
	case "call":
		fields = append(fields, "target", "method", "args")
	case "call-return":
		fields = append(fields, "result", "error")
	case "enqueue":
		fields = append(fields, "queue", "body")
	}
	if err := decodeKeys(m, where, fields...); err != nil {
		return "", err
	}
	for _, f := range []string{"conn", "from", "to"} {
		if _, err := decodeNonEmpty(m, where, f); err != nil {
			return "", err
		}
	}
	if withSeq {
		if _, err := decodeU64(m, where, "seq"); err != nil {
			return "", err
		}
	} else if _, ok := m["seq"]; ok {
		return "", where.fail("a sent message has no 'seq': tear numbers it")
	}
	switch kind {
	case "request":
		if _, err := decodeNonEmpty(m, where, "method"); err != nil {
			return "", err
		}
		if _, err := decodeNonEmpty(m, where, "url"); err != nil {
			return "", err
		}
		if _, err := decodeHeaders(m, where, "headers"); err != nil {
			return "", err
		}
		body, err := decodeHas(m, "body")
		if err == nil && strings.TrimSpace(string(body)) != "null" {
			if err := decodeBody(body, where, "body"); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", where.fail("%s", err)
		}
	case "response":
		status, err := decodeHas(m, "status")
		if err != nil {
			return "", where.fail("%s", err)
		}
		if _, err := jsonInt(status, "status", 100, 599); err != nil {
			return "", where.fail("%s", err)
		}
		if _, err := decodeHeaders(m, where, "headers"); err != nil {
			return "", err
		}
		if _, ok := m["stream"]; ok {
			if b, ok := jsonBool(m["stream"]); !ok || !b {
				return "", where.fail("'stream' must be true when present")
			}
			if _, ok := m["body"]; ok {
				return "", where.fail("a response has 'body' or 'stream', not both")
			}
			break
		}
		body, err := decodeHas(m, "body")
		if err != nil {
			return "", where.fail("%s", err)
		}
		if err := decodeBody(body, where, "body"); err != nil {
			return "", err
		}
	case "chunk", "ws-message":
		body, err := decodeHas(m, "body")
		if err != nil {
			return "", where.fail("%s", err)
		}
		if err := decodeBody(body, where, "body"); err != nil {
			return "", err
		}
	case "reset":
		if _, err := decodeStr(m, where, "reason"); err != nil {
			return "", err
		}
	case "ws-open":
		if _, err := decodeNonEmpty(m, where, "url"); err != nil {
			return "", err
		}
		if _, err := decodeStrings(m, where, "protocols"); err != nil {
			return "", err
		}
	case "ws-accept":
		if _, _, err := decodeStrOrNull(m, where, "protocol"); err != nil {
			return "", err
		}
	case "ws-close":
		code, err := decodeHas(m, "code")
		if err != nil {
			return "", where.fail("%s", err)
		}
		if _, err := jsonInt(code, "code", 0, 65535); err != nil {
			return "", where.fail("%s", err)
		}
		if _, err := decodeStr(m, where, "reason"); err != nil {
			return "", err
		}
	case "call":
		for _, f := range []string{"target", "method"} {
			if _, err := decodeNonEmpty(m, where, f); err != nil {
				return "", err
			}
		}
		if _, err := decodeArray(m, where, "args"); err != nil {
			return "", err
		}
	case "call-return":
		_, hasResult := m["result"]
		_, hasError := m["error"]
		if hasResult == hasError {
			return "", where.fail("a call-return has exactly one of 'result' or 'error'")
		}
		if hasError {
			if _, err := decodeStr(m, where, "error"); err != nil {
				return "", err
			}
		}
	case "enqueue":
		if _, err := decodeNonEmpty(m, where, "queue"); err != nil {
			return "", err
		}
		body, err := decodeHas(m, "body")
		if err != nil {
			return "", where.fail("%s", err)
		}
		if err := decodeBody(body, where, "body"); err != nil {
			return "", err
		}
	}
	return kind, nil
}

// decodeCalls reads the open calls of a choices/check/reply request (the
// reference's readCalls/readOpenCall).
func decodeCalls(o map[string]json.RawMessage, where decodeWhere) error {
	raws, err := decodeArray(o, where, "calls")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, raw := range raws {
		at := fmt.Sprintf("calls[%d]", i)
		callWhere := decodeWhere(string(where) + " (" + at + ")")
		var c map[string]json.RawMessage
		if err := json.Unmarshal(raw, &c); err != nil || c == nil {
			return callWhere.fail("'calls[%d]' must be an object", i)
		}
		if err := decodeKeys(c, callWhere, "id", "service", "method", "path", "headers", "body", "started"); err != nil {
			return err
		}
		id, err := decodeNonEmpty(c, callWhere, "id")
		if err != nil {
			return err
		}
		if seen[id] {
			return callWhere.fail("'calls' has open call id '%s' twice", id)
		}
		seen[id] = true
		for _, f := range []string{"service", "method", "path"} {
			if _, err := decodeNonEmpty(c, callWhere, f); err != nil {
				return err
			}
		}
		headers, err := decodeHeaders(c, callWhere, "headers")
		if err != nil {
			return err
		}
		// The reference's readOpenCall refuses an empty header name.
		for name := range headers {
			if name == "" {
				return callWhere.fail("an open call's header name must not be empty")
			}
		}
		if _, err := decodeHas(c, "body"); err != nil {
			return callWhere.fail("%s", err)
		}
		if _, err := decodeBool(c, callWhere, "started"); err != nil {
			return err
		}
	}
	return nil
}

// decodeSchedule reads one stream's schedule, strictly (the reference's
// readSchedule): a replay log or a { strategy, seed, ... } schedule.
func decodeSchedule(raw json.RawMessage, where decodeWhere, field string) error {
	sw := decodeWhere(string(where) + " (" + field + ")")
	if strings.TrimSpace(string(raw)) == "null" {
		return sw.fail("'%s' must be a schedule object", field)
	}
	var s map[string]json.RawMessage
	if err := json.Unmarshal(raw, &s); err != nil {
		return sw.fail("'%s' must be a schedule object", field)
	}
	if _, ok := s["replay"]; ok {
		if err := decodeKeys(s, sw, "replay", "calls"); err != nil {
			return err
		}
		raws, err := decodeArray(s, sw, "replay")
		if err != nil {
			return err
		}
		for i, entry := range raws {
			ew := decodeWhere(fmt.Sprintf("%s.replay[%d]", field, i))
			var e map[string]json.RawMessage
			if err := json.Unmarshal(entry, &e); err != nil {
				return ew.fail("'%s.replay' entry must be an object", field)
			}
			if err := decodeKeys(e, ew, "at", "pick", "among", "nth"); err != nil {
				return err
			}
			at, err := decodeHas(e, "at")
			if err != nil {
				return ew.fail("%s", err)
			}
			if _, err := jsonInt(at, "at", 0, maxSafeIntegerFloat); err != nil {
				return ew.fail("%s", err)
			}
			pick, err := decodeHas(e, "pick")
			if err != nil {
				return ew.fail("%s", err)
			}
			if _, err := jsonInt(pick, "pick", 0, maxSafeIntegerFloat); err != nil {
				return ew.fail("%s", err)
			}
			if _, ok := e["among"]; ok {
				if _, err := decodeStrings(e, ew, "among"); err != nil {
					return err
				}
			}
			if nth, ok := e["nth"]; ok {
				if _, err := jsonInt(nth, "nth", 1, maxSafeIntegerFloat); err != nil {
					return err
				}
			}
		}
		if calls, ok := s["calls"]; ok {
			if _, err := jsonInt(calls, "calls", 1, maxSafeIntegerFloat); err != nil {
				return err
			}
		}
		return nil
	}
	if err := decodeKeys(s, sw, "strategy", "seed", "depth", "points", "calls"); err != nil {
		return err
	}
	strategy, err := decodeStr(s, sw, "strategy")
	if err != nil {
		return err
	}
	if strategy != "random" && strategy != "pct" {
		return sw.fail("'%s.strategy' must be \"random\" or \"pct\"", field)
	}
	if _, err := decodeU64(s, sw, "seed"); err != nil {
		return err
	}
	for _, key := range []string{"depth", "points", "calls"} {
		if v, ok := s[key]; ok {
			if _, err := jsonInt(v, key, 1, maxSafeIntegerFloat); err != nil {
				return err
			}
		}
	}
	return nil
}

// decodeSchedules reads the schedules field (the reference's readSchedules):
// an object whose platform/runtime/db streams are each optional.
func decodeSchedules(o map[string]json.RawMessage, where decodeWhere) error {
	s, err := decodeObject(o, where, "schedules")
	if err != nil {
		return err
	}
	if err := decodeKeys(s, where, "platform", "runtime", "db"); err != nil {
		return err
	}
	for _, stream := range []string{"platform", "runtime", "db"} {
		if raw, ok := s[stream]; ok {
			if err := decodeSchedule(raw, where, "schedules."+stream); err != nil {
				return err
			}
		}
	}
	return nil
}

// fatalFrameError is a decode failure the reference leaves without an id —
// invalid JSON, a non-object frame, a missing or invalid id: the reference's
// serveSystemOn rethrows exactly those (ProtocolError.id === undefined), so
// no frame is written and serving stops. Every other decode failure carries
// the request's id and is answered with a protocol reply.
type fatalFrameError struct{ error }

func (f fatalFrameError) Error() string { return f.error.Error() }

func (f fatalFrameError) Unwrap() error { return f.error }

// isFatalFrame reports whether a parseRequest failure is one the reference
// rethrows instead of answering.
func isFatalFrame(err error) bool {
	var f fatalFrameError
	return errors.As(err, &f)
}

// parseRequest decodes one request line strictly, mirroring the reference's
// decodeSystemRequest: a JSON object frame with no trailing content, a
// safe-integer id, version 4, and the exact field set of the op — unknown
// fields, a missing id, trailing JSON and numeric clocks are errors. The
// failures without an id (invalid JSON, a non-object frame, a missing or
// invalid id) come back as fatalFrameError.
func parseRequest(line string) (Request, error) {
	var r Request
	// Raw members only: a number member is not converted here, so an
	// out-of-range value such as 1e999 (Infinity to the reference's
	// JSON.parse) does not hide the id and is judged by its field below.
	if !json.Valid([]byte(line)) {
		return r, fatalFrameError{errors.New("invalid JSON")}
	}
	var raws map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &raws); err != nil || raws == nil {
		return r, fatalFrameError{errors.New("frame must be a JSON object")}
	}
	r.Raw = raws

	// readId: a safe integer >= 0, as a JSON number. The reference's readId
	// failure carries no id: it is fatal, not answerable.
	idRaw, hasID := raws["id"]
	id := 0
	if !hasID {
		return r, fatalFrameError{errors.New("missing or invalid id")}
	}
	if f, ok := jsonNumber(idRaw); ok && f == math.Trunc(f) && f >= 0 && f <= maxSafeIntegerFloat {
		id = int(f)
	} else {
		return r, fatalFrameError{errors.New("missing or invalid id")}
	}
	r.ID = id

	// readVersion: v must be the number 4.
	if v, ok := raws["v"]; !ok {
		return r, fmt.Errorf("unsupported protocol version: undefined (expected %d)", protocolVersion)
	} else if f, ok := jsonNumber(v); !ok || f != protocolVersion {
		return r, fmt.Errorf("unsupported protocol version: %s (expected %d)", strings.TrimSpace(string(v)), protocolVersion)
	}

	opRaw, hasOp := raws["op"]
	where := decodeWhere("request")
	opText := "undefined"
	if hasOp {
		s, ok := jsonString(opRaw)
		if !ok {
			if hasLoneSurrogateEscape(opRaw) {
				return r, where.fail("'op' contains a lone surrogate escape")
			}
			opText = strings.TrimSpace(string(opRaw))
		} else {
			r.Op = s
			where = decodeWhere(s + " request")
			opText = s
		}
	}

	switch r.Op {
	case "describe", "close":
		if err := decodeKeys(raws, where, "v", "id", "op"); err != nil {
			return r, err
		}
	case "open":
		if err := decodeKeys(raws, where, "v", "id", "op", "test", "seed", "nowNs", "nodes", "urls", "dataDir", "sharedDir", "recordDir", "bug", "restart"); err != nil {
			return r, err
		}
		if _, ok := raws["test"]; ok {
			if _, err := decodeNonEmpty(raws, where, "test"); err != nil {
				return r, err
			}
		}
		if _, err := decodeU64(raws, where, "seed"); err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
		nodes, err := decodeStrings(raws, where, "nodes")
		if err != nil {
			return r, err
		}
		seen := map[string]bool{}
		for _, n := range nodes {
			if seen[n] {
				return r, where.fail("'nodes' has duplicates")
			}
			seen[n] = true
		}
		if _, err := decodeStringMap(raws, where, "urls"); err != nil {
			return r, err
		}
		if _, err := decodeStr(raws, where, "dataDir"); err != nil {
			return r, err
		}
		if _, ok := raws["sharedDir"]; ok {
			if _, err := decodeStr(raws, where, "sharedDir"); err != nil {
				return r, err
			}
		}
		if _, ok := raws["recordDir"]; ok {
			if _, err := decodeStr(raws, where, "recordDir"); err != nil {
				return r, err
			}
		}
		if _, _, err := decodeStrOrNull(raws, where, "bug"); err != nil {
			return r, err
		}
		if _, err := decodeBool(raws, where, "restart"); err != nil {
			return r, err
		}
	case "act":
		if err := decodeKeys(raws, where, "v", "id", "op", "node", "nowNs", "action", "schedules"); err != nil {
			return r, err
		}
		if _, err := decodeNonEmpty(raws, where, "node"); err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
		action, err := decodeHas(raws, "action")
		if err != nil {
			return r, where.fail("%s", err)
		}
		if hasLoneSurrogateEscape(action) {
			return r, where.fail("'action' contains a lone surrogate escape")
		}
		if err := decodeSchedules(raws, where); err != nil {
			return r, err
		}
	case "choices", "check":
		if err := decodeKeys(raws, where, "v", "id", "op", "nowNs", "calls"); err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
		if err := decodeCalls(raws, where); err != nil {
			return r, err
		}
	case "turn":
		if err := decodeKeys(raws, where, "v", "id", "op", "node", "nowNs", "deliver", "timers", "schedules"); err != nil {
			return r, err
		}
		node, err := decodeNonEmpty(raws, where, "node")
		if err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
		if err := decodeSchedules(raws, where); err != nil {
			return r, err
		}
		_, hasDeliver := raws["deliver"]
		_, hasTimers := raws["timers"]
		if hasDeliver == hasTimers {
			return r, where.fail("a turn has exactly one of 'deliver' or 'timers'")
		}
		if hasTimers {
			if b, ok := jsonBool(raws["timers"]); !ok || !b {
				return r, where.fail("'timers' must be true")
			}
			break
		}
		if _, err := decodeMessage(raws["deliver"], where, true); err != nil {
			return r, err
		}
		// The delivered message must be addressed to the turn's node.
		var dm map[string]json.RawMessage
		if err := json.Unmarshal(raws["deliver"], &dm); err == nil {
			if to, err := decodeNonEmpty(dm, where, "to"); err == nil && to != node {
				return r, where.fail("delivered message is addressed to '%s', not '%s'", to, node)
			}
		}
	case "settle", "evict":
		if err := decodeKeys(raws, where, "v", "id", "op", "node", "nowNs"); err != nil {
			return r, err
		}
		if _, err := decodeNonEmpty(raws, where, "node"); err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
	case "reply":
		if err := decodeKeys(raws, where, "v", "id", "op", "node", "nowNs", "calls"); err != nil {
			return r, err
		}
		if _, err := decodeNonEmpty(raws, where, "node"); err != nil {
			return r, err
		}
		if _, err := decodeU64(raws, where, "nowNs"); err != nil {
			return r, err
		}
		if err := decodeCalls(raws, where); err != nil {
			return r, err
		}
	default:
		return r, fmt.Errorf("unknown op: %s", opText)
	}
	return r, nil
}

// ---------------------------------------------------------------------------------------------
// Chunk-frame reassembly, mirroring the reference's FrameReassembler.

type reasmStream struct {
	total    int
	received int
	bytes    int
	parts    [][]byte
}

// frameReassembler turns chunk lines back into complete frames. Ordinary
// non-chunk lines pass straight through.
type frameReassembler struct {
	maxFrameBytes  int
	maxReassembled int
	inFlight       map[string]*reasmStream
	totalInFlight  int
}

func newFrameReassembler() *frameReassembler {
	return &frameReassembler{
		maxFrameBytes:  maxLineBytes,
		maxReassembled: maxReassembledBytes,
		inFlight:       map[string]*reasmStream{},
	}
}

func (fr *frameReassembler) removeStream(id string) *reasmStream {
	removed := fr.inFlight[id]
	if removed == nil {
		return nil
	}
	delete(fr.inFlight, id)
	fr.totalInFlight -= removed.bytes
	if fr.totalInFlight < 0 {
		fr.totalInFlight = 0
	}
	return removed
}

// chunkNumber reads a chunk field that must be a JSON integer, reporting
// ok=false when it is missing, not a number, or not an integer — the
// reference's typeof/Number.isInteger checks, whose message names the field.
func chunkNumber(raw json.RawMessage, field string, min, max float64) (int, bool) {
	f, ok := jsonNumber(raw)
	if !ok || f != math.Trunc(f) || f < min || f > max {
		return 0, false
	}
	return int(f), true
}

// chunkText renders a chunk field for an error message the way String(v)
// does: undefined for a missing value.
func chunkText(raw json.RawMessage, ok bool) string {
	if !ok {
		return "undefined"
	}
	return strings.TrimSpace(string(raw))
}

// pushLine feeds one raw line (newline stripped). It reports the complete
// frame when ready (ok=true), more chunks still needed (ok=false), or the
// line unchanged when it is not a chunk frame (ok=true, frame=line).
func (fr *frameReassembler) pushLine(line string) (string, bool, error) {
	if len(line) > fr.maxFrameBytes {
		return "", false, fmt.Errorf("frame too large: %d bytes exceeds limit %d", len(line), fr.maxFrameBytes)
	}
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") || !strings.Contains(trimmed, `"chunk"`) {
		return line, true, nil
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		// Not valid JSON; let the downstream decoder report the exact error.
		return line, true, nil
	}
	chunkRaw, hasChunk := parsed["chunk"]
	if !hasChunk {
		return line, true, nil
	}
	keys := make([]string, 0, len(parsed))
	for k := range parsed {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if k != "v" && k != "chunk" {
			return "", false, fmt.Errorf("chunk: unknown envelope field '%s'", k)
		}
	}
	vRaw, hasV := parsed["v"]
	if !hasV {
		return "", false, fmt.Errorf("unsupported protocol version: undefined (expected %d)", protocolVersion)
	}
	if f, ok := jsonNumber(vRaw); !ok || f != protocolVersion {
		return "", false, fmt.Errorf("unsupported protocol version: %s (expected %d)", strings.TrimSpace(string(vRaw)), protocolVersion)
	}
	var c map[string]json.RawMessage
	if err := json.Unmarshal(chunkRaw, &c); err != nil {
		return "", false, errors.New("chunk: 'chunk' must be an object")
	}
	ckeys := make([]string, 0, len(c))
	for k := range c {
		ckeys = append(ckeys, k)
	}
	slices.Sort(ckeys)
	for _, k := range ckeys {
		if k != "id" && k != "seq" && k != "total" && k != "data" {
			return "", false, fmt.Errorf("chunk: unknown field '%s'", k)
		}
	}
	idStr, okID := jsonString(c["id"])
	if !okID {
		if hasLoneSurrogateEscape(c["id"]) {
			return "", false, errors.New("chunk: 'id' contains a lone surrogate escape")
		}
		return "", false, errors.New("chunk: 'id' must be a decimal u64 string")
	}
	if !u64Pattern.MatchString(idStr) {
		return "", false, errors.New("chunk: 'id' must be a decimal u64 string")
	}
	idNum, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || idNum > maxSafeID {
		return "", false, fmt.Errorf("chunk: id %s exceeds MAX_ID", idStr)
	}
	total, okTotal := chunkNumber(c["total"], "total", 1, maxSafeIntegerFloat)
	if !okTotal {
		return "", false, errors.New("chunk: 'total' must be at least 1")
	}
	maxChunks := min(maxChunksPerFrame, max(1, fr.maxReassembled))
	if total > maxChunks {
		return "", false, fmt.Errorf("chunk: 'total' %d exceeds limit %d", total, maxChunks)
	}
	seq, okSeq := chunkNumber(c["seq"], "seq", 0, maxSafeIntegerFloat)
	if !okSeq || seq >= total {
		return "", false, fmt.Errorf("chunk: seq %s is out of range for total %d", chunkText(c["seq"], len(c["seq"]) > 0), total)
	}
	dataStr, okData := jsonString(c["data"])
	if !okData {
		if hasLoneSurrogateEscape(c["data"]) {
			return "", false, errors.New("chunk: 'data' contains a lone surrogate escape")
		}
		return "", false, errors.New("chunk: invalid base64 payload")
	}
	if !strictBase64.MatchString(dataStr) {
		return "", false, errors.New("chunk: invalid base64 payload")
	}
	decoded, decErr := base64.StdEncoding.DecodeString(dataStr)
	if decErr != nil {
		return "", false, errors.New("chunk: invalid base64 payload")
	}
	if total > 1 && len(decoded) == 0 {
		return "", false, errors.New("chunk: empty payload in multi-chunk frame")
	}
	if _, exists := fr.inFlight[idStr]; !exists && len(fr.inFlight) >= maxInFlightStreams {
		return "", false, fmt.Errorf("chunk: too many concurrent in-flight streams (limit %d)", maxInFlightStreams)
	}
	if existing := fr.inFlight[idStr]; existing != nil {
		if existing.total != total {
			prev := existing.total
			fr.removeStream(idStr)
			return "", false, fmt.Errorf("chunk: stream %s changed total from %d to %d", idStr, prev, total)
		}
		if seq < len(existing.parts) && existing.parts[seq] != nil {
			fr.removeStream(idStr)
			return "", false, fmt.Errorf("chunk: duplicate seq %d for stream %s", seq, idStr)
		}
	}
	if fr.totalInFlight+len(decoded) > fr.maxReassembled {
		fr.removeStream(idStr)
		return "", false, fmt.Errorf("frame too large: %d bytes exceeds limit %d", fr.totalInFlight+len(decoded), fr.maxReassembled)
	}
	entry := fr.inFlight[idStr]
	if entry == nil {
		entry = &reasmStream{total: total, parts: make([][]byte, total)}
		fr.inFlight[idStr] = entry
	}
	entry.bytes += len(decoded)
	fr.totalInFlight += len(decoded)
	entry.parts[seq] = decoded
	entry.received++
	if entry.received < entry.total {
		return "", false, nil
	}
	finished := fr.removeStream(idStr)
	out := make([]byte, 0, finished.bytes)
	for _, part := range finished.parts {
		out = append(out, part...)
	}
	return string(out), true, nil
}

// finish verifies no chunked frame was truncated at EOF.
func (fr *frameReassembler) finish() error {
	if len(fr.inFlight) > 0 {
		return fmt.Errorf("truncated chunked frame at EOF (%d incomplete stream(s))", len(fr.inFlight))
	}
	return nil
}

// ---------------------------------------------------------------------------------------------
// The serve loop.

// openChannel returns the request reader and the reply writer. The reference
// consumes FDS and ADDR, then tries FDS, ADDR, TEAR_SOCKET and stdio in that
// order (dist/host/channel.js:127-285). The socket branch also writes its
// token hello before serving (channel.js:77-117, 268-274).
func openChannel() (io.Reader, io.Writer, error) {
	fdsValue := os.Getenv("TEAR_CHANNEL_FDS")
	r, w, hasFDS := channelFds(fdsValue)
	_ = os.Unsetenv("TEAR_CHANNEL_FDS")
	addr := os.Getenv("TEAR_CHANNEL_ADDR")
	_ = os.Unsetenv("TEAR_CHANNEL_ADDR")
	socket := os.Getenv("TEAR_SOCKET")
	if hasFDS {
		return os.NewFile(uintptr(r), "tear-requests"), os.NewFile(uintptr(w), "tear-replies"), nil
	}
	if addr != "" {
		return openChannelAddr(addr)
	}
	if socket != "" {
		return openChannelSocket(socket)
	}
	return os.Stdin, os.Stdout, nil
}

// serve is the read-reassemble-decode-write loop: one request frame in, one
// reply line out, until tear hangs up or a reply fails to encode. A request
// line that fails strict decoding with an id is answered the way the
// protocol says — a failed reply of kind "protocol" carrying that id — and
// serving continues; a decode failure without an id (invalid JSON, a
// non-object frame, a missing or invalid id) is fatal exactly as the
// reference's serveSystemOn is: no frame is written, serving stops, and the
// error comes back to the caller. Chunk lines reassemble up to the
// protocol's limits; a frame truncated at EOF is an error.
func serve(in io.Reader, out io.Writer, handle func(Request) (*Reply, error)) error {
	scanner := bufio.NewScanner(in)
	// The scanner buffer carries slack past the line cap: a frame exactly at
	// the cap (inclusive, as the reference's cap is) reaches pushLine, and a
	// slightly oversized line is refused there with the protocol's own error.
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes+64*1024)
	writer := bufio.NewWriter(out)
	reassembler := newFrameReassembler()
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		frame, ready, err := reassembler.pushLine(line)
		if err != nil {
			return err
		}
		if !ready {
			continue
		}
		req, perr := parseRequest(frame)
		if perr != nil {
			if isFatalFrame(perr) {
				// The reference rethrows an id-less decode
				// failure: no frame, serving stops.
				return perr
			}
			reply := newReply(req.ID, nil).failProtocol(perr.Error())
			if err := writeReply(writer, reply); err != nil {
				return err
			}
			continue
		}
		reply, err := handle(req)
		if err != nil {
			reply = newReply(req.ID, nil).failDefect(err.Error())
		}
		if reply == nil {
			continue
		}
		if reply.Nodes == nil {
			reply.Nodes = []NodeRef{}
		}
		if err := writeReply(writer, reply); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return reassembler.finish()
}

func writeReply(writer *bufio.Writer, reply *Reply) error {
	line, err := reply.line()
	if err != nil {
		return err
	}
	if _, err := writer.WriteString(line + "\n"); err != nil {
		return err
	}
	return writer.Flush()
}
