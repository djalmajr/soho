package transcript

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestOMPReceiptIOCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	exited := make(chan struct{})
	result := make(chan bool, 1)
	t.Cleanup(func() {
		close(release)
		<-exited
		select {
		case ompReceiptIO <- struct{}{}:
			<-ompReceiptIO
		case <-time.After(time.Second):
			t.Error("completed I/O left the probe slot occupied")
		}
	})
	go func() {
		_, ok := runOMPReceiptIO(ctx, func() int {
			close(started)
			<-release
			close(exited)
			return 42
		})
		result <- ok
	}()
	<-started
	cancel()
	select {
	case ok := <-result:
		if ok {
			t.Fatal("cancelled observation reported a result")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled observation waited for stalled I/O")
	}
	if _, ok := runOMPReceiptIO(t.Context(), func() int { return 7 }); ok {
		t.Fatal("started another probe while the stalled worker owned the slot")
	}
}

func TestOMPNewCompactions(t *testing.T) {
	// The supported path needs the platform's atomic no-follow open:
	// openOMPJournal reads through platform.OpenRegularFileNoFollow, which
	// refuses with errors.ErrUnsupported where no such open exists
	// (internal/platform/regular_open_other.go). The fail-closed refusal is
	// proven by TestOMPReceiptIOCancellation and the callers' refusals.
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("OMP journal receipt: unsupported on windows (no atomic no-follow open)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	prefix := `{"type":"session","version":3,"id":"01a21ef9-429e-73c3-a9ef-c154bedc9bc8"}` + "\n" +
		`{"type":"compaction","id":"aaaaaaaa","fromExtension":false}` + "\n"
	if err := os.WriteFile(path, []byte(prefix), 0o600); err != nil {
		t.Fatal(err)
	}
	offset := int64(len(prefix))
	appended := `{"type":"compaction","id":"89c8e64d","fromExtension":false}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(appended)
	_ = f.Close()
	ids, ok := OMPNewCompactions(t.Context(), path, offset)
	if !ok || len(ids) != 1 || ids[0] != "89c8e64d" {
		t.Fatalf("new compactions = %#v, %v", ids, ok)
	}
	if ids, ok := OMPNewCompactions(t.Context(), path, 0); !ok || len(ids) != 2 {
		t.Fatalf("all compactions = %#v, %v", ids, ok)
	}
	t.Run("automatic excluded", func(t *testing.T) {
		auto := `{"type":"compaction","id":"bbbbbbbb","fromExtension":true}` + "\n"
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		_, _ = f.WriteString(auto)
		_ = f.Close()
		ids, ok := OMPNewCompactions(t.Context(), path, offset)
		if !ok || len(ids) != 1 || ids[0] != "89c8e64d" {
			t.Fatalf("automatic compaction leaked: %#v, %v", ids, ok)
		}
	})
	t.Run("incomplete tail refused", func(t *testing.T) {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		_, _ = f.WriteString(`{"type":"compaction","id":"`)
		_ = f.Close()
		if _, ok := OMPNewCompactions(t.Context(), path, offset); ok {
			t.Fatal("incomplete journal tail admitted")
		}
	})
}
