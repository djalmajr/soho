//go:build windows

package queue

import (
	"context"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// DefaultDir is unsupported on Windows.
func DefaultDir(env platform.Env) (string, error) {
	return "", ErrUnsupported
}

// EnsureDir is unsupported on Windows.
func EnsureDir(dir string) error {
	return ErrUnsupported
}

// Enqueue is unsupported on Windows.
func Enqueue(o Options, p Priority, label, project string) (*Ticket, error) {
	return nil, ErrUnsupported
}

// EnqueueWith is unsupported on Windows.
func EnqueueWith(o Options, p Priority, label, project string, spec EnqueueSpec) (*Ticket, error) {
	return nil, ErrUnsupported
}

// WeightFor is unsupported on Windows: the queue never runs there,
// so the declared values or the defaults stand.
func WeightFor(dir, repoPath, label string, declaredMemory int64, declaredCores float64) (int64, float64) {
	return Weight(nil, declaredMemory, declaredCores)
}

// WeightForCwd is unsupported on Windows: the queue never runs
// there, so the declared values or the defaults stand.
func WeightForCwd(dir, cwd, label string, declaredMemory int64, declaredCores float64) (int64, float64) {
	mem, cores, _, _ := WeightForCwdWithGuesses(dir, cwd, label, declaredMemory, declaredCores)
	return mem, cores
}

// WeightForWithGuesses is unsupported on Windows: with no record,
// the guess is the absence of a declaration.
func WeightForWithGuesses(dir, repoPath, label string, declaredMemory int64, declaredCores float64) (int64, float64, bool, bool) {
	mem, cores := Weight(nil, declaredMemory, declaredCores)
	memGuess, coresGuess := guessFromRecord(nil, declaredMemory, declaredCores)
	return mem, cores, memGuess, coresGuess
}

// WeightForCwdWithGuesses is unsupported on Windows: with no
// record, the guess is the absence of a declaration.
func WeightForCwdWithGuesses(dir, cwd, label string, declaredMemory int64, declaredCores float64) (int64, float64, bool, bool) {
	return WeightForWithGuesses(dir, "", label, declaredMemory, declaredCores)
}

// defaultProcReader is unsupported on Windows: check 3 never runs
// there, so the reading always fails.
func defaultProcReader() procReader {
	return func() ([]procInfo, error) {
		return nil, ErrUnsupported
	}
}

// Remove is unsupported on Windows.
func (t *Ticket) Remove() error {
	return ErrUnsupported
}

// Release is unsupported on Windows.
func (h *Hold) Release() error {
	return ErrUnsupported
}

// TryAcquire is unsupported on Windows.
func TryAcquire(o Options, t *Ticket) (*Hold, bool, error) {
	return nil, false, ErrUnsupported
}

// Acquire is unsupported on Windows.
func Acquire(ctx context.Context, o Options, t *Ticket, poll time.Duration, onWait func(Position)) (*Hold, error) {
	return nil, ErrUnsupported
}

// Read is unsupported on Windows.
func Read(o Options) (Snapshot, error) {
	return Snapshot{}, ErrUnsupported
}

// ReadOnly is unsupported on Windows.
func ReadOnly(o Options) (Snapshot, error) {
	return Snapshot{}, ErrUnsupported
}
