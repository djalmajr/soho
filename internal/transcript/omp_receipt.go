package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// ompReceiptMaxBytes bounds each read and parse of the post-send suffix.
const ompReceiptMaxBytes = 256 << 10

// OMPReceipt records the opened journal's identity and pre-send end offset.
// For a warm receipt info is pinned before the send; for a cold receipt it is
// pinned on the first post-send observation of a regular file at the path.
type OMPReceipt struct {
	path   string
	info   os.FileInfo
	offset int64
	cold   bool
	expect ompSessionExpectation
}

// ompSessionExpectation binds a newly created journal to the session the
// dispatch announced. Both values come from the announced filename, never
// from mutable file metadata; host path spelling (such as the header's cwd)
// is deliberately not part of the comparison.
type ompSessionExpectation struct {
	id        string
	timestamp string
}

// OpenOMPReceipt captures a record boundary without reading retained history.
func OpenOMPReceipt(ctx context.Context, path string) (OMPReceipt, bool) {
	receipt, ok := runOMPReceiptIO(ctx, func() OMPReceipt {
		expected, err := os.Lstat(path)
		if err != nil || !expected.Mode().IsRegular() {
			return OMPReceipt{}
		}
		file, info := openOMPJournal(ctx, path, expected, platform.OpenRegularFileNoFollow)
		if file == nil {
			return OMPReceipt{}
		}
		defer file.Close()
		end := info.Size()
		if end > 0 {
			var boundary [1]byte
			if _, err := file.ReadAt(boundary[:], end-1); err != nil || boundary[0] != '\n' {
				return OMPReceipt{}
			}
		}
		if !ompJournalCurrent(ctx, path, info) {
			return OMPReceipt{}
		}
		return OMPReceipt{path: path, info: info, offset: end}
	})
	return receipt, ok && receipt.info != nil
}

// OpenOMPColdReceipt arms a receipt for a journal the dispatch announced but
// that is not there yet. Only an exact fs.ErrNotExist establishes absence:
// access errors, a malformed or ambiguous filename, a busy I/O permit and an
// elapsed budget all fail closed. The announced filename supplies the id and
// UTC-millisecond timestamp a later journal must carry. No file identity is
// pinned here; CountCold pins the first regular-file identity after the send.
func OpenOMPColdReceipt(ctx context.Context, path string) (OMPReceipt, bool) {
	expect, ok := parseOMPJournalName(filepath.Base(path))
	if !ok {
		return OMPReceipt{}, false
	}
	absent, ok := runOMPReceiptIO(ctx, func() bool {
		_, err := os.Lstat(path)
		return errors.Is(err, fs.ErrNotExist)
	})
	if !ok || !absent {
		return OMPReceipt{}, false
	}
	return OMPReceipt{path: path, cold: true, offset: 0, expect: expect}, true
}

// Count reads complete appended JSONL records from the pinned inode. confirm,
// when set, must also hold within this observation's I/O budget.
func (r OMPReceipt) Count(ctx context.Context, marker string, confirm func() bool) (int, bool) {
	if r.info == nil || marker == "" {
		return 0, false
	}
	count, ok := runOMPReceiptIO(ctx, func() int {
		file, info := openOMPJournal(ctx, r.path, r.info, platform.OpenRegularFileNoFollow)
		if file == nil {
			return -1
		}
		defer file.Close()
		size := info.Size() - r.offset
		if size < 0 || size > ompReceiptMaxBytes {
			return -1
		}
		data := make([]byte, int(size))
		if size != 0 {
			if _, err := file.ReadAt(data, r.offset); err != nil || data[len(data)-1] != '\n' {
				return -1
			}
		}
		n := 0
		markerBytes := []byte(marker)
		for len(data) > 0 {
			var line []byte
			line, data, _ = bytes.Cut(data, []byte{'\n'})
			line = bytes.TrimSpace(line)
			if ctx.Err() != nil || len(line) == 0 || line[0] != '{' || !json.Valid(line) {
				return -1
			}
			if piUserMarkerLine(line, markerBytes) {
				n++
			}
		}
		if ctx.Err() != nil || (confirm != nil && !confirm()) || !ompJournalCurrent(ctx, r.path, info) {
			return -1
		}
		return n
	})
	return count, ok && count >= 0
}

// ompColdResult is the value a cold observation hands back to the caller.
// observed is the identity of the regular file at the announced path during
// this call; ok requires a complete header-validated prefix with exactly one
// marker on a stable inode.
type ompColdResult struct {
	observed os.FileInfo
	count    int
	ok       bool
}

// CountCold observes a newly created journal and returns the number of exact
// user markers in a complete prefix. The first regular-file identity is
// pinned in the receiver and reused on later polls, so an incomplete write
// can be sampled again without adopting a replacement. The receiver is
// mutated only by the calling goroutine, never by the bounded-I/O worker.
func (r *OMPReceipt) CountCold(ctx context.Context, marker string, confirm func() bool) (int, bool) {
	if !r.cold || r.path == "" || marker == "" || ctx.Err() != nil {
		return 0, false
	}
	pinned := r.info
	result, ok := runOMPReceiptIO(ctx, func() ompColdResult {
		return readOMPColdJournal(ctx, r.path, pinned, r.expect, marker, confirm)
	})
	if !ok {
		return 0, false
	}
	if result.observed != nil && r.info == nil {
		r.info = result.observed
	}
	return result.count, result.ok
}

func readOMPColdJournal(ctx context.Context, path string, pinned os.FileInfo, expect ompSessionExpectation, marker string, confirm func() bool) ompColdResult {
	if ctx.Err() != nil {
		return ompColdResult{}
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return ompColdResult{}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || ctx.Err() != nil {
		return ompColdResult{}
	}
	// The announced path must still name the same regular inode the
	// no-follow handle opened: a symlink or a swapped-in file is refused.
	current, err := os.Lstat(path)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) || ctx.Err() != nil {
		return ompColdResult{}
	}
	result := ompColdResult{observed: info}
	// A different inode at the announced path is a replacement, never a new
	// eligible cold receipt. Keep the originally pinned identity.
	if pinned != nil && !os.SameFile(pinned, info) {
		return result
	}
	size := info.Size()
	if size < 0 || size > ompReceiptMaxBytes {
		return result
	}
	data := make([]byte, int(size))
	if size != 0 {
		if _, err := file.ReadAt(data, 0); err != nil || data[len(data)-1] != '\n' {
			return result
		}
	}
	count, headerOK := validateOMPJournalPrefix(data, expect, marker)
	result.count = count
	if !headerOK || count != 1 {
		return result
	}
	if ctx.Err() != nil || (confirm != nil && !confirm()) || !ompJournalCurrent(ctx, path, info) {
		return result
	}
	result.ok = true
	return result
}

// validateOMPJournalPrefix checks every record of a newline-terminated JSONL
// prefix from offset zero. It accepts the measured leading title record,
// requires exactly one session record whose version is 3 and whose id and
// UTC-millisecond timestamp match the announced filename, and counts the
// exact user markers. An incomplete, malformed, duplicate-header or
// wrong-identity prefix is rejected without a receipt.
func validateOMPJournalPrefix(data []byte, expect ompSessionExpectation, marker string) (int, bool) {
	markerBytes := []byte(marker)
	if len(markerBytes) == 0 {
		return 0, false
	}
	sessions, count := 0, 0
	for len(data) > 0 {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' || !json.Valid(line) {
			return 0, false
		}
		entry := parsed(string(line))
		switch get(entry, "type") {
		case "session":
			sessions++
			if sessions != 1 || get(entry, "version") != float64(3) ||
				get(entry, "id") != expect.id || get(entry, "timestamp") != expect.timestamp {
				return 0, false
			}
		case "title":
			// The measured leading record of a legacy OMP journal.
		default:
			// No record other than the optional leading title may precede
			// the session header: a user marker sampled before it is not
			// bound to the announced session.
			if sessions == 0 {
				return 0, false
			}
		}
		if piUserMarkerLine(line, markerBytes) {
			count++
		}
	}
	if sessions != 1 {
		return 0, false
	}
	return count, true
}

// OMPNewCompactions reads complete JSONL records appended after offset from a
// pinned v3 OMP journal and returns the IDs of manual compaction entries that
// are exactly new in this observation. It fails closed on a truncated tail, a
// malformed record, a replaced inode, an out-of-bounds offset or a moved
// context. Automatic entries (fromExtension=true) and compactions already in
// the retained prefix are not returned. The caller must still match the ID to
// a native event bound to the same launch.
func OMPNewCompactions(ctx context.Context, path string, offset int64) ([]string, bool) {
	type result struct {
		ids []string
		ok  bool
	}
	out, ran := runOMPReceiptIO(ctx, func() result {
		bad := result{}
		expected, err := os.Lstat(path)
		if err != nil || !expected.Mode().IsRegular() {
			return bad
		}
		file, info := openOMPJournal(ctx, path, expected, platform.OpenRegularFileNoFollow)
		if file == nil {
			return bad
		}
		defer func() { _ = file.Close() }()
		size := info.Size() - offset
		if offset < 0 || size < 0 || size > ompReceiptMaxBytes {
			return bad
		}
		data := make([]byte, int(size))
		if size > 0 {
			if _, err := file.ReadAt(data, offset); err != nil || data[len(data)-1] != '\n' {
				return bad
			}
		}
		var ids []string
		for len(data) > 0 {
			var line []byte
			line, data, _ = bytes.Cut(data, []byte{'\n'})
			line = bytes.TrimSpace(line)
			if ctx.Err() != nil || len(line) == 0 || line[0] != '{' || !json.Valid(line) {
				return bad
			}
			entry := parsed(string(line))
			if get(entry, "type") == "compaction" && get(entry, "fromExtension") != true {
				id, _ := get(entry, "id").(string)
				if !ompShortID(id) || ctx.Err() != nil {
					return bad
				}
				ids = append(ids, id)
			}
		}
		if ctx.Err() != nil || !ompJournalCurrent(ctx, path, info) {
			return bad
		}
		return result{ids: ids, ok: true}
	})
	return out.ids, ran && out.ok
}

func ompShortID(s string) bool {
	if len(s) != 8 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// parseOMPJournalName reads the legacy OMP session filename
// <UTC-milliseconds>_<uuid>.jsonl. The millisecond spelling in the header is
// normalized from the filename; a portable birth time is never consulted.
func parseOMPJournalName(name string) (ompSessionExpectation, bool) {
	if !strings.HasSuffix(name, ".jsonl") {
		return ompSessionExpectation{}, false
	}
	stem := strings.TrimSuffix(name, ".jsonl")
	parts := strings.Split(stem, "_")
	if len(parts) != 2 || !ompUUID(parts[1]) {
		return ompSessionExpectation{}, false
	}
	stamp := parts[0]
	if len(stamp) != len("2006-01-02T15-04-05-000Z") || stamp[13] != '-' || stamp[16] != '-' || stamp[19] != '-' {
		return ompSessionExpectation{}, false
	}
	// OMP spells the fractional seconds with a dash; normalize only that
	// separator and the time separators before parsing. A fractional-seconds
	// layout is required: a bare "000" is read literally by time.Parse and
	// rejects every nonzero millisecond.
	timestamp := stamp[:13] + ":" + stamp[14:16] + ":" + stamp[17:19] + "." + stamp[20:]
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", timestamp); err != nil {
		return ompSessionExpectation{}, false
	}
	return ompSessionExpectation{id: parts[1], timestamp: timestamp}, true
}

func ompUUID(s string) bool {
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

func openOMPJournal(ctx context.Context, path string, expected os.FileInfo, open func(string) (*os.File, error)) (*os.File, os.FileInfo) {
	if ctx.Err() != nil {
		return nil, nil
	}
	file, err := open(path)
	if err != nil {
		return nil, nil
	}
	if ctx.Err() == nil {
		info, err := file.Stat()
		if err == nil && info.Mode().IsRegular() && os.SameFile(expected, info) && ctx.Err() == nil {
			return file, info
		}
	}
	_ = file.Close()
	return nil, nil
}

func ompJournalCurrent(ctx context.Context, path string, opened os.FileInfo) bool {
	if ctx.Err() != nil {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && os.SameFile(opened, info) && info.Size() == opened.Size() && ctx.Err() == nil
}

// Regular-file syscalls cannot always be interrupted. Limit the process to
// one optional probe, with the worker owning its handles even after timeout.
// A stalled worker leaves later probes on the ordinary dispatch fallback.
var ompReceiptIO = make(chan struct{}, 1)

func runOMPReceiptIO[T any](ctx context.Context, work func() T) (T, bool) {
	var zero T
	if ctx.Err() != nil {
		return zero, false
	}
	select {
	case ompReceiptIO <- struct{}{}:
	default:
		return zero, false
	}
	done := make(chan T, 1)
	go func() {
		value := zero
		if ctx.Err() == nil {
			value = work()
		}
		<-ompReceiptIO
		done <- value
	}()
	select {
	case <-ctx.Done():
		return zero, false
	case value := <-done:
		return value, ctx.Err() == nil
	}
}
