package transcript

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// copilotReceiptMaxBytes is the read bound of one receipt pass, the same
// ceiling the Claude and pi counters give their longest line: a session file
// larger than this, or with more than this appended since the baseline,
// degrades to the screen-based path instead of costing an unbounded read
// inside the check window.
const copilotReceiptMaxBytes = 64 << 20

// CopilotReceipt is one dispatch's pinned read of a GitHub Copilot CLI
// session events file (session-state/<id>/events.jsonl). ArmCopilotReceipt
// anchors the read before the send: it pins the opened file object (the
// handle's own FileInfo, compared later with os.SameFile — on Windows that
// comparison carries the file ID), its size, and a digest of its whole
// pre-send content, checks the self-attesting session header, and counts the
// user receipts already in the file (the baseline). Grown reports arrival
// only when, on a later read, the same file object still carries exactly the
// pinned prefix and now holds a complete user.message record in the bytes
// appended after the pinned size. A different filesystem object at the same
// path proves nothing even when it repeats the header and the locators —
// path equality and header equality prove neither file continuity nor an
// append — and a truncation or rewind that breaks the pinned prefix proves
// nothing either, so an unanchored rewrite falls back to the uncertain path.
//
// A record counts only when it decodes as a "type":"user.message" entry
// whose data.hasSubmittedTask is the JSON boolean true and whose decoded
// data.content or data.transformedContent is a string carrying both dispatch
// locators (marker and secondMarker) and the attempt token: the event type
// is read from the record itself, never located as a substring, so an
// assistant or system record quoting the locators does not count, and a
// delivery value is never required. The attempt token is the dispatch's
// narrow submission discriminator: dispatch writes it into the one-line
// prompt it sends, so a record missing it cannot be this attempt's send even
// when it repeats both locators (a replayed or stale prompt), and locators
// alone — which a same-second or replayed prompt can also carry — never
// count. A torn or truncated line does not decode and never counts, so a
// partial write that still holds the locator bytes is not a receipt. Each
// read streams the file and keeps only numbers and the digest: it retains,
// logs and returns no line content, matching or not, reads at most the
// pinned prefix plus copilotReceiptMaxBytes appended bytes, and arms nothing
// on a file whose last byte is not a newline (a line still mid-write would
// pin a torn tail), so every pass stays bounded and an oversize or stalled
// transcript degrades to the existing fallback. The text copilot writes
// inside the record is JSON-escaped, so a locator with a backslash or a
// quote must be passed escaped the same way (see transcriptPathMarker in the
// cli package); the content check re-encodes the decoded string the way JSON
// writes it, so an escaped locator matches whether the recorded path is a
// Windows path or a Unix one. The token itself holds only hex digits and a
// dash, so its raw and re-encoded forms are identical.
type CopilotReceipt struct {
	path         string
	sessionID    string
	marker       []byte
	secondMarker []byte
	token        []byte
	size         int64
	prefix       [sha256.Size]byte
	pinInfo      os.FileInfo
	baseline     int
}

// ArmCopilotReceipt pins the receipt read of path for the session named by
// sessionID, and returns the receipt whose Baseline is the count of user
// receipts the file already holds. ok is false when the file cannot be
// opened as a regular file without following a final symlink, when its first
// line is not a session.start self-attesting sessionID, when its last byte
// is not a newline (a record is still being written), when it exceeds the
// read bound, or when it cannot be read to the end. An empty or headerless
// file arms nothing, so the caller keeps the screen-based path.
func ArmCopilotReceipt(path, sessionID, marker, secondMarker, token string) (*CopilotReceipt, bool) {
	r := &CopilotReceipt{path: path, sessionID: sessionID, marker: []byte(marker), secondMarker: []byte(secondMarker), token: []byte(token)}
	f, err := openCopilotEvents(r.path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	r.pinInfo = info
	h := sha256.New()
	trailer := byte(0)
	size, err := io.Copy(h, io.TeeReader(io.LimitReader(f, copilotReceiptMaxBytes+1), &lastByteWriter{&trailer}))
	if err != nil || size > copilotReceiptMaxBytes {
		return nil, false
	}
	if size > 0 && trailer != '\n' {
		return nil, false
	}
	r.size, r.prefix = size, [sha256.Size]byte(h.Sum(nil))
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false
	}
	n, _, ok := scanCopilotEvents(f, sessionID, r.marker, r.secondMarker, r.token)
	if !ok {
		return nil, false
	}
	r.baseline = n
	return r, true
}

// CopilotReceiptWindow is the first-send probe for a pane whose typed
// session only appears during the dispatch's own send (the stock Copilot
// hook publishes the pane's session once the first user prompt is
// submitted): there is no pre-send read to anchor a CopilotReceipt on, so
// one bounded read of the now-resolved events file answers the whole
// question. It returns the count of user receipts the file already holds
// that carry the locators and the attempt token, or -1 — no proof, distinct
// from a genuine zero — when the file cannot be opened as a regular file
// without following a final symlink, exceeds the read bound, lacks the
// session.start header self-attesting sessionID, or cannot be read to the
// end — including a file that grows past the bound while the read runs,
// which is refused on the bytes actually scanned. A record appended after
// the file's last newline is still being
// written and simply does not decode yet: it does not poison the window, and
// a later pass counts it once complete. Because a count only grows with the
// attempt token this dispatch put in its prompt, any positive count here is
// this attempt's submitted record, and the caller reads -1 or 0 as "no
// arrival proof" and keeps the screen-based path.
func CopilotReceiptWindow(path, sessionID, marker, secondMarker, token string) int {
	f, err := openCopilotEvents(path)
	if err != nil {
		return -1
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > copilotReceiptMaxBytes {
		return -1
	}
	n, _, ok := scanCopilotEvents(f, sessionID, []byte(marker), []byte(secondMarker), []byte(token))
	if !ok {
		return -1
	}
	return n
}

// lastByteWriter keeps the final byte seen by the digest pass.
type lastByteWriter struct{ p *byte }

func (w *lastByteWriter) Write(b []byte) (int, error) {
	if len(b) > 0 {
		*w.p = b[len(b)-1]
	}
	return len(b), nil
}

// Baseline is the count of matching user receipts the file held when the
// receipt was armed.
func (r *CopilotReceipt) Baseline() int { return r.baseline }

// Grown reports whether the pinned file object now holds a matching
// user.message record in the bytes appended after the pinned size, with the
// pinned pre-send prefix intact. A missing file, an unreadable file, a
// foreign or replaced object (a failed os.SameFile on the handle's FileInfo,
// which on Windows compares file IDs), a truncated or rewritten prefix, a
// torn appended record or an over-bound append reports false (never an
// arrival), which keeps the uncertain path.
func (r *CopilotReceipt) Grown() bool {
	f, err := openCopilotEvents(r.path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(r.pinInfo, info) {
		return false
	}
	if info.Size() < r.size {
		return false
	}
	h := sha256.New()
	if size, err := io.CopyN(h, f, r.size); err != nil || size != r.size || !bytes.Equal(h.Sum(nil), r.prefix[:]) {
		// The pinned prefix no longer stands as it was (a truncation, a
		// rewind, a rewrite): continuity is broken and nothing proves here.
		return false
	}
	if info.Size()-r.size > copilotReceiptMaxBytes {
		// More than the read bound was appended since arming: the append is
		// oversized as a whole, so it proves nothing even when a matching
		// record sits in the first copilotReceiptMaxBytes bytes (clipping
		// instead would let a receipt inside the clip stand on a file whose
		// growth the bound was meant to refuse).
		return false
	}
	appended := info.Size() - r.size
	window := make([]byte, appended)
	if size, err := io.ReadFull(f, window); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) || int64(size) != appended {
		return false
	}
	matched := 0
	scanner := bufio.NewScanner(bytes.NewReader(window))
	scanner.Buffer(make([]byte, 0, 64*1024), copilotReceiptMaxBytes)
	for scanner.Scan() {
		if copilotUserReceiptLine(scanner.Bytes(), r.marker, r.secondMarker, r.token) {
			matched++
		}
	}
	if scanner.Err() != nil {
		return false
	}
	return matched > 0
}

func openCopilotEvents(path string) (*os.File, error) {
	f, err := platform.OpenRegularFileNoFollow(path)
	if errors.Is(err, errors.ErrUnsupported) {
		// A platform without an atomic no-follow open: refuse a symlink at
		// the path by hand, then keep the regular-file gate on the handle.
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, os.ErrInvalid
		}
		f, err = platform.OpenRegularFile(path)
	}
	return f, err
}

// countingReader counts the bytes pulled from the wrapped reader.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// scanCopilotEvents reads the events stream from its current position,
// requires the self-attesting session header as its first line, and counts
// the matching user receipts; it returns the count, the number of bytes it
// actually pulled from the stream, and ok, which is false when the header is
// missing or foreign, the stream failed, or the stream actually held more
// than copilotReceiptMaxBytes. The limit is enforced on the bytes read, not
// on metadata checked before the open and not per line: a file that grows
// past the bound while the scan runs refuses the pass just like one that was
// already oversized, however short its individual records are, so no
// second-stage scan spends more than the advertised aggregate cap even under
// concurrent appends. The consumed count stops at copilotReceiptMaxBytes+1
// on a larger stream — the one extra byte is the overflow witness.
func scanCopilotEvents(r io.Reader, sessionID string, marker, secondMarker, token []byte) (int, int64, bool) {
	// Session lines hold whole prompts and run far past the scanner's
	// 64 KiB default token, so the buffer may grow before a line counts.
	limited := &countingReader{r: io.LimitReader(r, copilotReceiptMaxBytes+1)}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 0, 64*1024), copilotReceiptMaxBytes)
	if !scanner.Scan() {
		return 0, limited.n, false
	}
	if !copilotEventsHeaderOK(scanner.Bytes(), sessionID) {
		return 0, limited.n, false
	}
	n := 0
	for scanner.Scan() {
		if copilotUserReceiptLine(scanner.Bytes(), marker, secondMarker, token) {
			n++
		}
	}
	if scanner.Err() != nil || limited.n > copilotReceiptMaxBytes {
		return 0, limited.n, false
	}
	return n, limited.n, true
}

// copilotEventsHeaderOK reports whether one raw line is the session.start
// record self-attesting the bound session id.
func copilotEventsHeaderOK(line []byte, sessionID string) bool {
	header := parsed(string(line))
	return str(get(header, "type")) == "session.start" && str(get(header, "data", "sessionId")) == sessionID
}

// copilotUserReceiptLine reports whether one raw events line is a complete
// user.message record with hasSubmittedTask true, both locators and the
// attempt token inside one decoded content string. The raw marker bytes are
// a prefilter; the content check decodes first, so a locator that only
// appears in another field, in another record type, or in an undecodable
// fragment never counts.
func copilotUserReceiptLine(line, marker, secondMarker, token []byte) bool {
	if !bytes.Contains(line, marker) || !bytes.Contains(line, secondMarker) || !bytes.Contains(line, token) {
		return false
	}
	entry := parsed(string(line))
	if str(get(entry, "type")) != "user.message" {
		return false
	}
	data := get(entry, "data")
	if get(data, "hasSubmittedTask") != true {
		return false
	}
	for _, key := range [...]string{"content", "transformedContent"} {
		value := get(data, key)
		if _, isString := value.(string); !isString {
			continue
		}
		encoded := []byte(jsonjs.Stringify(value))
		if bytes.Contains(encoded, marker) && bytes.Contains(encoded, secondMarker) && bytes.Contains(encoded, token) {
			return true
		}
	}
	return false
}
