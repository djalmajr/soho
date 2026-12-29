//go:build windows

package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestWindowsUnsupported(t *testing.T) {
	o := Options{Dir: "queue", Slots: 1}
	if _, err := DefaultDir(platform.Env{"HOME": "C:\\home"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("DefaultDir = %v, want ErrUnsupported", err)
	}
	if err := EnsureDir("queue"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("EnsureDir = %v, want ErrUnsupported", err)
	}
	if _, err := Enqueue(o, PriorityNormal, "l", "p"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Enqueue = %v, want ErrUnsupported", err)
	}
	tk := &Ticket{}
	if err := tk.Remove(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Remove = %v, want ErrUnsupported", err)
	}
	h := &Hold{}
	if err := h.Release(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Release = %v, want ErrUnsupported", err)
	}
	if _, _, err := TryAcquire(o, tk); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("TryAcquire = %v, want ErrUnsupported", err)
	}
	if _, err := Acquire(context.Background(), o, tk, 10*time.Millisecond, nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Acquire = %v, want ErrUnsupported", err)
	}
	if _, err := Read(o); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Read = %v, want ErrUnsupported", err)
	}
	// The three pure functions still work.
	if p, err := ParsePriority("e2e"); err != nil || p != PriorityE2E {
		t.Fatalf("ParsePriority = %v %v", p, err)
	}
	if got := Order([]Ticket{{Name: "b", Priority: PriorityNormal}, {Name: "a", Priority: PriorityRelease}}, time.Now(), 0, 0); len(got) != 2 || got[0].Name != "a" {
		t.Fatalf("Order = %+v", got)
	}
}
