// Package gocacheprog implements the GOCACHEPROG protocol (Go 1.24+) as a
// two-layer cache: reads consult a private directory inside a mutation copy
// first, then a shared Go build cache read-only, and writes go only to the
// private directory, in the layout Go's own disk cache uses. The shared
// directory is never written, renamed, touched or removed.
//
// The protocol is line-delimited JSON on stdin/stdout: the first message is
// a capability announcement (ID 0), then each request (get, put, close) is
// answered with a response echoing its ID. A put with BodySize > 0 is
// followed by a base64-encoded JSON string line holding the body, which is
// decoded as a stream. Blank lines are skipped. See
// $(go env GOROOT)/src/cmd/go/internal/cacheprog/cacheprog.go and
// .../internal/cache/{prog,cache}.go.
package gocacheprog

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// entrySize is the exact length of a cache index line
// "v1 <hex id> <hex out> <size %20d> <unixnano %20d>\n" (cache.go).
const entrySize = 2 + 1 + 64 + 1 + 64 + 1 + 20 + 1 + 20 + 1

// hashSize is the byte length of a cache ID (SHA-256).
const hashSize = 32

type request struct {
	ID       int64  `json:"ID"`
	Command  string `json:"Command"`
	ActionID []byte `json:"ActionID,omitempty"`
	OutputID []byte `json:"OutputID,omitempty"`
	BodySize int64  `json:"BodySize,omitempty"`
}

type response struct {
	ID            int64      `json:"ID"`
	Err           string     `json:"Err,omitempty"`
	KnownCommands []string   `json:"KnownCommands,omitempty"`
	Miss          bool       `json:"Miss,omitempty"`
	OutputID      []byte     `json:"OutputID,omitempty"`
	Size          int64      `json:"Size,omitempty"`
	Time          *time.Time `json:"Time,omitempty"`
	DiskPath      string     `json:"DiskPath,omitempty"`
}

// Run serves the protocol on stdin/stdout until EOF or a close request and
// returns the process exit code (always 0). stderr is reserved for fatal
// diagnostics; per-request failures are answered with Err. Nothing in the
// shared directory is ever written, renamed, touched or removed.
func Run(stdin io.Reader, stdout io.Writer, stderr io.Writer, private, shared string) int {
	priv, err := filepath.Abs(private)
	if err != nil {
		fmt.Fprintf(stderr, "gocacheprog: private dir: %v\n", err)
		return 0
	}
	shr := ""
	if shared != "" {
		if abs, err := filepath.Abs(shared); err == nil {
			// A shared layer identical to the private one adds nothing
			// and must never be written through; skip it.
			if samePath(abs, priv) {
				shr = ""
			} else {
				shr = abs
			}
		}
	}
	if err := os.MkdirAll(priv, 0o755); err != nil {
		fmt.Fprintf(stderr, "gocacheprog: private dir: %v\n", err)
		return 0
	}
	in := bufio.NewReaderSize(stdin, 64*1024)
	out := bufio.NewWriterSize(stdout, 64*1024)
	enc := json.NewEncoder(out)
	if err := enc.Encode(response{ID: 0, KnownCommands: []string{"get", "put", "close"}}); err != nil {
		return 0
	}
	if err := out.Flush(); err != nil {
		return 0
	}
	answer := func(r response) {
		_ = enc.Encode(r)
		_ = out.Flush()
	}
	for {
		line, err := readNonBlankLine(in)
		if err != nil {
			return 0
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			// Not a request (no ID to echo): skip and keep serving.
			continue
		}
		switch req.Command {
		case "get":
			answer(handleGet(req, priv, shr))
		case "put":
			answer(handlePut(req, in, priv))
		case "close":
			answer(response{ID: req.ID})
			return 0
		default:
			answer(response{ID: req.ID, Err: fmt.Sprintf("unknown command %q", req.Command)})
		}
	}
}

func samePath(a, b string) bool {
	ca, errA := filepath.EvalSymlinks(a)
	cb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return ca == cb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// entryPaths returns the -a and -d paths for idHex under dir.
func entryPaths(dir, idHex string) (aPath, dPath string) {
	sub := filepath.Join(dir, idHex[:2])
	return filepath.Join(sub, idHex+"-a"), filepath.Join(sub, idHex+"-d")
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// lookupEntry validates one layer's entry for actionID and returns a hit
// response. Any defect (unparseable line, wrong action, body missing, a
// directory, a link, a short file, a size that disagrees, a foreign
// version) is a miss, never an error. Only reads happen here: file times
// are never touched.
func lookupEntry(req request, dir string) (response, bool) {
	miss := response{ID: req.ID, Miss: true}
	if len(req.ActionID) != hashSize {
		return miss, false
	}
	idHex := hex.EncodeToString(req.ActionID)
	aPath, _ := entryPaths(dir, idHex)
	if !isRegularFile(aPath) {
		return miss, false
	}
	raw, err := os.ReadFile(aPath)
	if err != nil || len(raw) != entrySize {
		return miss, false
	}
	// Fixed layout: "v1 <64 hex> <64 hex> <20 size> <20 unixnano>\n".
	if raw[0] != 'v' || raw[1] != '1' || raw[2] != ' ' ||
		raw[3+64] != ' ' || raw[3+64+1+64] != ' ' || raw[3+64+1+64+1+20] != ' ' || raw[entrySize-1] != '\n' {
		return miss, false
	}
	if string(raw[3:3+64]) != idHex {
		return miss, false
	}
	outHex := string(raw[3+64+1 : 3+64+1+64])
	outID, err := hex.DecodeString(outHex)
	if err != nil || len(outID) != hashSize {
		return miss, false
	}
	sizeStr := strings.Trim(string(raw[3+64+1+64+1:3+64+1+64+1+20]), " ")
	size, err := strconv.ParseInt(sizeStr, 10, 64)
	if err != nil || size < 0 {
		return miss, false
	}
	tmStr := strings.Trim(string(raw[3+64+1+64+1+20+1:3+64+1+64+1+20+1+20]), " ")
	tm, err := strconv.ParseInt(tmStr, 10, 64)
	if err != nil || tm < 0 {
		return miss, false
	}
	_, dPath := entryPaths(dir, outHex)
	info, err := os.Lstat(dPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		// Missing, a directory, a symlink, or a short/long file: a miss.
		return miss, false
	}
	t := time.Unix(0, tm).UTC()
	return response{ID: req.ID, OutputID: outID, Size: size, Time: &t, DiskPath: dPath}, true
}

func handleGet(req request, private, shared string) response {
	if hit, ok := lookupEntry(req, private); ok {
		return hit
	}
	if shared != "" {
		if hit, ok := lookupEntry(req, shared); ok {
			return hit
		}
	}
	return response{ID: req.ID, Miss: true}
}

// handlePut decodes the streaming body to a temporary file in the private
// directory, verifies it against BodySize, then renames it into the Go
// layout (-d keyed by OutputID, -a keyed by ActionID). No temporary file
// survives a failure, and the private directory is the only place written.
func handlePut(req request, in *bufio.Reader, private string) response {
	if len(req.ActionID) != hashSize || len(req.OutputID) != hashSize || req.BodySize < 0 {
		// Drain a body that may follow so the next request stays aligned.
		if req.BodySize > 0 {
			_, _ = drainBody(in)
		}
		return response{ID: req.ID, Err: "put: bad ActionID, OutputID or BodySize"}
	}
	aPath, _ := entryPaths(private, hex.EncodeToString(req.ActionID))
	_, dPath := entryPaths(private, hex.EncodeToString(req.OutputID))
	if err := os.MkdirAll(filepath.Dir(dPath), 0o755); err != nil {
		if req.BodySize > 0 {
			_, _ = drainBody(in)
		}
		return response{ID: req.ID, Err: err.Error()}
	}
	if err := os.MkdirAll(filepath.Dir(aPath), 0o755); err != nil {
		if req.BodySize > 0 {
			_, _ = drainBody(in)
		}
		return response{ID: req.ID, Err: err.Error()}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dPath), ".soho-gocache-*.tmp")
	if err != nil {
		if req.BodySize > 0 {
			_, _ = drainBody(in)
		}
		return response{ID: req.ID, Err: err.Error()}
	}
	tmpName := tmp.Name()
	fail := func(err error) response {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return response{ID: req.ID, Err: err.Error()}
	}
	var written int64
	if req.BodySize > 0 {
		n, err := decodeBody(in, tmp)
		if err != nil {
			return fail(err)
		}
		written = n
	} else {
		// Empty body: no body line follows.
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return response{ID: req.ID, Err: err.Error()}
	}
	if written != req.BodySize {
		_ = os.Remove(tmpName)
		return response{ID: req.ID, Err: fmt.Sprintf("put: body size %d, want %d", written, req.BodySize)}
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return response{ID: req.ID, Err: err.Error()}
	}
	// The body is content-addressed by its OutputID, so replacing an
	// existing entry with identical content is safe; the rename is atomic.
	if err := os.Rename(tmpName, dPath); err != nil {
		_ = os.Remove(tmpName)
		return response{ID: req.ID, Err: err.Error()}
	}
	entry := fmt.Sprintf("v1 %x %x %20d %20d\n", req.ActionID, req.OutputID, written, time.Now().UnixNano())
	// Write the index through a temp + rename so a concurrent reader
	// never sees a torn entry.
	aTmp, err := os.CreateTemp(filepath.Dir(aPath), ".soho-gocache-*.tmp")
	if err != nil {
		return response{ID: req.ID, Err: err.Error()}
	}
	if _, err := aTmp.WriteString(entry); err != nil {
		_ = aTmp.Close()
		_ = os.Remove(aTmp.Name())
		return response{ID: req.ID, Err: err.Error()}
	}
	if err := aTmp.Close(); err != nil {
		_ = os.Remove(aTmp.Name())
		return response{ID: req.ID, Err: err.Error()}
	}
	if err := os.Rename(aTmp.Name(), aPath); err != nil {
		_ = os.Remove(aTmp.Name())
		return response{ID: req.ID, Err: err.Error()}
	}
	return response{ID: req.ID, DiskPath: dPath, Size: written}
}

// decodeBody reads the base64 JSON-string body line from in, decodes it as
// a stream into dst and returns the decoded byte count. Blank lines before
// the body line are skipped; the body ends at the closing quote.
func decodeBody(in *bufio.Reader, dst io.Writer) (int64, error) {
	br := &bodyReader{in: in}
	dec := base64.NewDecoder(base64.StdEncoding, br)
	n, err := io.Copy(dst, dec)
	if err != nil {
		return n, err
	}
	return n, nil
}

func drainBody(in *bufio.Reader) (int64, error) {
	br := &bodyReader{in: in}
	return io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, br))
}

// bodyReader serves the base64 payload of one body line: it skips ahead to
// the opening quote, then returns payload bytes until the closing quote and
// consumes the rest of the line. It reads in chunks, never the whole line.
type bodyReader struct {
	in      *bufio.Reader
	chunk   []byte
	pos     int
	started bool
	done    bool
}

func (b *bodyReader) Read(p []byte) (int, error) {
	if b.done && b.pos >= len(b.chunk) {
		return 0, io.EOF
	}
	if !b.started {
		// Skip whitespace and blank lines up to the opening quote.
		for {
			c, err := b.in.ReadByte()
			if err != nil {
				b.done = true
				return 0, err
			}
			if c == '"' {
				b.started = true
				break
			}
			if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
				continue
			}
			b.done = true
			return 0, fmt.Errorf("body line does not start with a quote")
		}
	}
	for b.pos >= len(b.chunk) {
		chunk, err := b.in.ReadBytes('\n')
		if len(chunk) == 0 {
			b.done = true
			if err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		if i := bytes.IndexByte(chunk, '"'); i >= 0 {
			// Closing quote: payload is chunk[:i]; consume the rest.
			b.chunk = chunk[:i]
			b.pos = 0
			b.done = true // after this chunk, Read returns EOF
			if i+1 < len(chunk) {
				// Remainder of the line after the quote (the newline).
				// ReadBytes already consumed it, so nothing more to do.
			}
			if len(b.chunk) == 0 {
				return 0, io.EOF
			}
			break
		}
		b.chunk = bytes.TrimSuffix(chunk, []byte("\n"))
		b.chunk = bytes.TrimSuffix(b.chunk, []byte("\r"))
		b.pos = 0
		if err != nil {
			// A final chunk without newline at EOF: serve it, then EOF.
			if len(b.chunk) == 0 {
				b.done = true
				return 0, io.EOF
			}
			break
		}
	}
	if b.pos >= len(b.chunk) {
		if b.done {
			return 0, io.EOF
		}
		return 0, io.EOF
	}
	n := copy(p, b.chunk[b.pos:])
	b.pos += n
	return n, nil
}

func readNonBlankLine(in *bufio.Reader) ([]byte, error) {
	for {
		line, err := in.ReadBytes('\n')
		if err != nil {
			if len(line) > 0 {
				// A final unterminated line still counts.
				if len(bytes.TrimSpace(line)) == 0 {
					return nil, io.EOF
				}
				return line, nil
			}
			return nil, err
		}
		if len(bytes.TrimSpace(line)) > 0 {
			return line, nil
		}
	}
}
