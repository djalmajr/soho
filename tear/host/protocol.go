// The tear host protocol (v4) codec: the JSON-lines channel tear speaks to a
// process host started with `tear test --host '<command>'`.
//
// tear drives the host: it sends one request per line ({v, id, op, ...}) and
// reads one reply per line ({v, id, ok, ...}). Clock and sequence fields are
// u64 values as decimal strings; a single line is capped at 1 MiB. The channel
// is file descriptors 3 and 4 when tear names them in TEAR_CHANNEL_FDS (its
// default for a host it starts), stdin/stdout when driven by hand.
//
// The field shapes here mirror the reference decoder in
// @anomaly/tear/dist/host/system/protocol.js (decodeSystemRequest,
// decodeSystemReply), which is byte-for-byte what tear accepts: every reply
// carries idle, out, nextTimerNs, timers, events, done, decisions and nodes;
// an 'assert' error carries a failure with a name; an unknown op fails.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// protocolVersion is the only host protocol version tear 0.4 speaks (v4).
const protocolVersion = 4

// maxLineBytes is the single-line frame cap (1 MiB), matching tear's default.
const maxLineBytes = 1024 * 1024

// Request is one decoded request line: the op plus the raw values of the
// fields the host reads (everything else is ignored).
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
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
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
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return "", false
	}
	return s, true
}

// u64 reads a decimal-string (or numeric) u64 field.
func (r Request) u64(field string) (uint64, bool) {
	v, ok := r.Raw[field]
	if !ok {
		return 0, false
	}
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		n, err := strconv.ParseUint(s, 10, 64)
		return n, err == nil
	}
	var f float64
	if err := json.Unmarshal(v, &f); err == nil {
		return uint64(f), true
	}
	return 0, false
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
// tasks, so both logs are empty (tear reads a missing stream as empty).
type Decisions struct {
	Platform ScheduleLog `json:"platform"`
	Runtime  ScheduleLog `json:"runtime"`
}

// ScheduleLog is one stream's schedule log: no decisions made.
type ScheduleLog struct {
	Decisions []any `json:"decisions"`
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

// parseRequest decodes one request line. Unknown ops are refused here; the
// per-op field checks live in the host.
func parseRequest(line string) (Request, error) {
	var r Request
	var o map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(line))
	if err := dec.Decode(&o); err != nil {
		return r, fmt.Errorf("malformed request line: %w", err)
	}
	r.Raw = o
	if v, ok := o["v"]; ok {
		var n int
		if err := json.Unmarshal(v, &n); err != nil || n != protocolVersion {
			return r, fmt.Errorf("unsupported protocol version %s", string(v))
		}
	}
	if v, ok := o["id"]; ok {
		var f float64
		if err := json.Unmarshal(v, &f); err != nil {
			return r, fmt.Errorf("request id is not a number: %w", err)
		}
		r.ID = int(f)
	}
	v, ok := o["op"]
	if !ok {
		return r, fmt.Errorf("request has no op")
	}
	if err := json.Unmarshal(v, &r.Op); err != nil {
		return r, fmt.Errorf("op is not a string: %w", err)
	}
	switch r.Op {
	case "describe", "open", "choices", "act", "reply", "check", "settle", "turn", "evict", "close":
	default:
		return r, fmt.Errorf("unknown op: %s", r.Op)
	}
	return r, nil
}

// openChannel returns the request reader and the reply writer. tear starts a
// host command with the channel on file descriptors 3 and 4
// (TEAR_CHANNEL_FDS="3,4"); a hand-driven host falls back to stdio.
func openChannel() (io.Reader, io.Writer, error) {
	if fds := os.Getenv("TEAR_CHANNEL_FDS"); fds != "" {
		var r, w int
		if _, err := fmt.Sscanf(fds, "%d,%d", &r, &w); err != nil {
			return nil, nil, fmt.Errorf("TEAR_CHANNEL_FDS %q is not two descriptors", fds)
		}
		return os.NewFile(uintptr(r), "tear-requests"), os.NewFile(uintptr(w), "tear-replies"), nil
	}
	return os.Stdin, os.Stdout, nil
}

// serve is the read-decode-write loop: one request line in, one reply line
// out, until tear hangs up or a reply fails to encode.
func serve(in io.Reader, out io.Writer, handle func(Request) (*Reply, error)) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	writer := bufio.NewWriter(out)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		req, err := parseRequest(line)
		if err != nil {
			reply := newReply(0, nil).failDefect(err.Error())
			writeReply(writer, reply)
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
	return nil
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
