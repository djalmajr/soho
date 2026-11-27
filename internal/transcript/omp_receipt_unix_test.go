//go:build unix

package transcript

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const (
	ompColdName        = "2026-09-29T00-00-00-000Z_01a0ea76-0c00-7400-b091-e3998e515889.jsonl"
	ompColdMillisName  = "2026-09-29T00-00-00-946Z_01a0ea76-0fb2-7400-b091-e3998e515889.jsonl"
	ompColdID          = "01a0ea76-0c00-7400-b091-e3998e515889"
	ompColdStamp       = "2026-09-29T00:00:00.000Z"
	ompColdMillisID    = "01a0ea76-0fb2-7400-b091-e3998e515889"
	ompColdMillisStamp = "2026-09-29T00:00:00.946Z"
	ompMarker          = "/briefs/worker.md"
	ompColdUser        = `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"/briefs/worker.md"}]}}` + "\n"
	ompColdTitle       = `{"type":"title","title":"OMP fixture"}` + "\n"
)

func ompColdSession(version, id, stamp string) string {
	return fmt.Sprintf(`{"type":"session","version":%s,"id":%q,"timestamp":%q}`, version, id, stamp) + "\n"
}

func ompColdGoodJournal() string {
	return ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + ompColdUser
}

func TestOMPReceiptSuffix(t *testing.T) {
	const marker = "/briefs/worker.md"
	user := `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"/briefs/worker.md"}]}}` + "\n"
	metadata := `{"type":"model_usage","completion":"/briefs/worker.md"}` + "\n"
	for _, tc := range []struct {
		name, suffix string
		want         int
		ok           bool
	}{
		{"baseline only", "", 0, true},
		{"one user and metadata", metadata + user, 1, true},
		{"incomplete user line", strings.TrimSuffix(user, "\n"), 0, false},
		{"duplicate user lines", user + user, 2, true},
		{"malformed record with user line", "{broken}\n" + user, 0, false},
		{"oversize unrelated line with user line", strings.Repeat(" ", ompReceiptMaxBytes) + metadata + user, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(user), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r, ok := OpenOMPReceipt(ctx, path)
			if !ok || r.offset != int64(len(user)) {
				t.Fatalf("baseline offset=%d ok=%v", r.offset, ok)
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := f.WriteString(tc.suffix)
			closeErr := f.Close()
			if writeErr != nil || closeErr != nil {
				t.Fatalf("append=%v close=%v", writeErr, closeErr)
			}
			count, ok := r.Count(ctx, marker, nil)
			if ok != tc.ok || (ok && count != tc.want) {
				t.Fatalf("count=%d ok=%v, want %d/%v", count, ok, tc.want, tc.ok)
			}
		})
	}
	t.Run("incomplete baseline", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(path, []byte(strings.TrimSuffix(user, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, ok := OpenOMPReceipt(ctx, path); ok {
			t.Fatal("incomplete baseline armed a receipt")
		}
	})
}

func TestOMPReceiptOpenSwap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(path, saved string) error
	}{
		{"different regular inode", func(path, _ string) error { return os.WriteFile(path, []byte("other\n"), 0o600) }},
		{"symlink to original inode", func(path, saved string) error { return os.Symlink(saved, path) }},
		{"fifo", func(path, _ string) error { return syscall.Mkfifo(path, 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path, saved := filepath.Join(dir, "journal"), filepath.Join(dir, "saved")
			if err := os.WriteFile(path, []byte("original\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			expected, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			file, _ := openOMPJournal(t.Context(), path, expected, func(path string) (*os.File, error) {
				if err := os.Rename(path, saved); err != nil {
					t.Fatal(err)
				}
				if err := tc.replace(path, saved); err != nil {
					t.Fatal(err)
				}
				f, err := platform.OpenRegularFileNoFollow(path)
				if removeErr := os.Remove(path); removeErr != nil {
					t.Fatal(removeErr)
				}
				if restoreErr := os.Rename(saved, path); restoreErr != nil {
					t.Fatal(restoreErr)
				}
				return f, err
			})
			if file != nil {
				_ = file.Close()
				t.Fatal("reviewed a descriptor opened through the replaced path")
			}
		})
	}
}

func TestOMPColdReceiptArm(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		existing   bool
		expired    bool
		want       bool
	}{
		{"exactly absent", ompColdName, false, false, true},
		{"nonzero milliseconds", ompColdMillisName, false, false, true},
		{"wrong separator", "2026-09-29T00:00:00.946Z_" + ompColdID + ".jsonl", false, false, false},
		{"wrong literal T", "2026-09-29X00-00-00-000Z_" + ompColdID + ".jsonl", false, false, false},
		{"wrong literal Z", ompColdName[:23] + "X" + ompColdName[24:], false, false, false},
		{"already present", ompColdName, true, false, false},
		{"wrong extension", strings.TrimSuffix(ompColdName, ".jsonl") + ".json", false, false, false},
		{"invalid timestamp value", "2026-99-99T00-00-00-000Z_" + ompColdID + ".jsonl", false, false, false},
		{"non-uuid suffix", "2026-09-29T00-00-00-000Z_not-a-uuid.jsonl", false, false, false},
		{"ambiguous name", "2026-09-29T00-00-00-000Z_" + ompColdID + "_extra.jsonl", false, false, false},
		{"elapsed budget", ompColdName, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.file)
			if tc.existing {
				if err := os.WriteFile(path, []byte(ompColdGoodJournal()), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if tc.expired {
				cancel()
			} else {
				defer cancel()
			}
			r, ok := OpenOMPColdReceipt(ctx, path)
			if ok != tc.want {
				t.Fatalf("arm=%v want=%v", ok, tc.want)
			}
			if ok {
				want := ompSessionExpectation{id: ompColdID, timestamp: ompColdStamp}
				if tc.file == ompColdMillisName {
					want = ompSessionExpectation{id: ompColdMillisID, timestamp: ompColdMillisStamp}
				}
				if !r.cold || r.offset != 0 || r.info != nil || r.expect != want {
					t.Fatalf("cold arm state=%+v want=%+v", r, want)
				}
			}
		})
	}
	t.Run("non ENOENT preflight", func(t *testing.T) {
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, ok := OpenOMPColdReceipt(ctx, filepath.Join(blocker, ompColdName)); ok {
			t.Fatal("ENOTDIR established absence")
		}
	})
}

func TestOMPColdCount(t *testing.T) {
	marker := ompMarker
	for _, tc := range []struct {
		name, body string
		want       int
		ok         bool
	}{
		{"valid journal", ompColdGoodJournal(), 1, true},
		{"user marker before header", ompColdUser + ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp), 0, false},
		{"wrong id", ompColdTitle + ompColdSession("3", "00000000-0000-0000-0000-000000000000", ompColdStamp) + ompColdUser, 0, false},
		{"wrong timestamp", ompColdTitle + ompColdSession("3", ompColdID, "2026-09-29T00:00:00.001Z") + ompColdUser, 0, false},
		{"wrong version", ompColdTitle + ompColdSession("2", ompColdID, ompColdStamp) + ompColdUser, 0, false},
		{"string version", ompColdTitle + ompColdSession(`"3"`, ompColdID, ompColdStamp) + ompColdUser, 0, false},
		{"array version", ompColdTitle + ompColdSession(`[3]`, ompColdID, ompColdStamp) + ompColdUser, 0, false},
		{"array header type", strings.Replace(ompColdGoodJournal(), `"type":"session"`, `"type":["session"]`, 1), 0, false},
		{"array id", strings.Replace(ompColdGoodJournal(), `"id":"`+ompColdID+`"`, `"id":["`+ompColdID+`"]`, 1), 0, false},
		{"array timestamp", strings.Replace(ompColdGoodJournal(), `"timestamp":"`+ompColdStamp+`"`, `"timestamp":["`+ompColdStamp+`"]`, 1), 0, false},
		{"missing header", ompColdTitle + ompColdUser, 0, false},
		{"two headers", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + ompColdSession("3", ompColdID, ompColdStamp) + ompColdUser, 0, false},
		{"duplicate markers", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + ompColdUser + ompColdUser, 2, false},
		{"malformed record", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + "{broken\n" + ompColdUser, 0, false},
		{"marker outside a user record", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + `{"type":"model_usage","completion":"/briefs/worker.md"}` + "\n", 0, false},
		{"unrelated user record", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"/other.md"}]}}` + "\n", 0, false},
		{"oversize record", ompColdTitle + ompColdSession("3", ompColdID, ompColdStamp) + fmt.Sprintf(`{"type":"model_usage","completion":%q}`, strings.Repeat("x", ompReceiptMaxBytes)) + "\n" + ompColdUser, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ompColdName)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			r, ok := OpenOMPColdReceipt(ctx, path)
			if !ok {
				t.Fatal("cold arm failed")
			}
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			n, readable := r.CountCold(ctx, marker, nil)
			if readable != tc.ok || n != tc.want {
				t.Fatalf("count=%d ok=%v want %d/%v", n, readable, tc.want, tc.ok)
			}
		})
	}
	t.Run("nonzero milliseconds bind to the announced filename", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ompColdMillisName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, ok := OpenOMPColdReceipt(ctx, path)
		if !ok || r.expect.id != ompColdMillisID || r.expect.timestamp != ompColdMillisStamp {
			t.Fatalf("cold arm=%v expect=%+v", ok, r.expect)
		}
		body := ompColdTitle + ompColdSession("3", ompColdMillisID, ompColdMillisStamp) + ompColdUser
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); !ok || n != 1 {
			t.Fatalf("nonzero millis count=%d ok=%v", n, ok)
		}
		// A zero-millisecond header at the nonzero filename must not pass.
		pinned := r.info
		wrong := ompColdTitle + ompColdSession("3", ompColdMillisID, ompColdStamp) + ompColdUser
		if err := os.WriteFile(path, []byte(wrong), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); ok || n != 0 {
			t.Fatalf("wrong stamp count=%d ok=%v", n, ok)
		}
		if !os.SameFile(pinned, r.info) {
			t.Fatal("wrong stamp adopted a different inode")
		}
	})
	t.Run("partial write retries on the pinned inode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ompColdName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, ok := OpenOMPColdReceipt(ctx, path)
		if !ok {
			t.Fatal("cold arm failed")
		}
		body := ompColdGoodJournal()
		if err := os.WriteFile(path, []byte(strings.TrimSuffix(body, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); ok || n != 0 {
			t.Fatalf("partial count=%d ok=%v", n, ok)
		}
		pinned := r.info
		if pinned == nil {
			t.Fatal("first regular observation did not pin identity")
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); !ok || n != 1 {
			t.Fatalf("retry count=%d ok=%v", n, ok)
		}
		if !os.SameFile(pinned, r.info) {
			t.Fatal("retry adopted a different inode")
		}
	})
	t.Run("replacement never becomes a new receipt", func(t *testing.T) {
		dir := t.TempDir()
		path, replacement := filepath.Join(dir, ompColdName), filepath.Join(dir, "replacement.jsonl")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, ok := OpenOMPColdReceipt(ctx, path)
		if !ok {
			t.Fatal("cold arm failed")
		}
		body := ompColdGoodJournal()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); !ok || n != 1 {
			t.Fatalf("first count=%d ok=%v", n, ok)
		}
		pinned := r.info
		if err := os.WriteFile(replacement, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); ok || n != 0 {
			t.Fatalf("replacement count=%d ok=%v", n, ok)
		}
		if !os.SameFile(pinned, r.info) {
			t.Fatal("replacement replaced the pinned identity")
		}
	})
	t.Run("symlink is not a cold receipt", func(t *testing.T) {
		dir := t.TempDir()
		path, target := filepath.Join(dir, ompColdName), filepath.Join(dir, "target.jsonl")
		if err := os.WriteFile(target, []byte(ompColdGoodJournal()), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, ok := OpenOMPColdReceipt(ctx, path)
		if !ok {
			t.Fatal("cold arm failed")
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, nil); ok || n != 0 {
			t.Fatalf("symlink count=%d ok=%v", n, ok)
		}
		if r.info != nil {
			t.Fatal("symlink pinned an identity")
		}
	})
	t.Run("confirm must hold", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ompColdName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, ok := OpenOMPColdReceipt(ctx, path)
		if !ok {
			t.Fatal("cold arm failed")
		}
		if err := os.WriteFile(path, []byte(ompColdGoodJournal()), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, ok := r.CountCold(ctx, marker, func() bool { return false }); ok || n != 1 {
			t.Fatalf("declined count=%d ok=%v", n, ok)
		}
	})
}

// TestOMPPreflightSharesDeadline mirrors dispatch's arm order: one bounded
// context covers the warm probe and the optional cold probe. An ambiguous
// warm failure cannot promote an ineligible state, and an expired deadline
// arms neither.
func TestOMPPreflightSharesDeadline(t *testing.T) {
	t.Run("ambiguous warm failure does not promote cold", func(t *testing.T) {
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(blocker, ompColdName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, warmOK := OpenOMPReceipt(ctx, path); warmOK {
			t.Fatal("ENOTDIR armed a warm receipt")
		}
		if _, coldOK := OpenOMPColdReceipt(ctx, path); coldOK {
			t.Fatal("ENOTDIR promoted a cold receipt")
		}
	})
	t.Run("expired deadline arms neither", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ompColdName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		cancel()
		if _, ok := OpenOMPReceipt(ctx, path); ok {
			t.Fatal("expired context armed a warm receipt")
		}
		if _, ok := OpenOMPColdReceipt(ctx, path); ok {
			t.Fatal("expired context armed a cold receipt")
		}
	})
	t.Run("exactly absent arms only cold", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ompColdName)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, warmOK := OpenOMPReceipt(ctx, path)
		cold, coldOK := OpenOMPColdReceipt(ctx, path)
		if warmOK || !coldOK || !cold.cold {
			t.Fatalf("warm=%v cold=%v receipt=%+v", warmOK, coldOK, cold)
		}
	})
}
