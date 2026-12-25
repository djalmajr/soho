package core

import (
	"context"
	"io/fs"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/djalmajr/soho/internal/platform"
)

// CopySize is one measured size. Partial says that the walk did not read
// everything (its time ended, or an entry could not be read), so Bytes is
// only a lower bound. The zero value is a whole size of 0 bytes.
type CopySize struct {
	Bytes   int64
	Partial bool
}

// Add sums two sizes; a sum with a partial part is partial.
func (s CopySize) Add(other CopySize) CopySize {
	return CopySize{Bytes: s.Bytes + other.Bytes, Partial: s.Partial || other.Partial}
}

// String prints the size, and always says when it is partial.
func (s CopySize) String() string {
	switch {
	case !s.Partial:
		return HumanSize(s.Bytes)
	case s.Bytes == 0:
		return "size unknown"
	}
	return "at least " + HumanSize(s.Bytes)
}

// CopiesDirSize counts logical file sizes without following symlinks. The
// second result is false when the walk is incomplete: the size is then the
// part that was counted. It returns when ctx ends even if a read of the disk
// does not: the walk runs apart and stops at its next entry.
func CopiesDirSize(ctx context.Context, root string) (int64, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	var total atomic.Int64
	done := make(chan bool, 1)
	go func() { done <- walkCopy(ctx, root, &total) }()
	select {
	case whole := <-done:
		return total.Load(), whole
	case <-ctx.Done():
		return total.Load(), false
	}
}

// walkCopy is the walk itself; a test puts one that does not return here.
var walkCopy = copiesWalk

func copiesWalk(ctx context.Context, root string, total *atomic.Int64) bool {
	known := true
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			known = false
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		if info, e := entry.Info(); e == nil {
			if key, linked := platform.HardlinkIdentity(info); linked {
				if seen[key] {
					return nil
				}
				seen[key] = true
			}
			total.Add(info.Size())
		} else {
			known = false
		}
		return nil
	})
	return known && err == nil && ctx.Err() == nil
}

// CopiesMeasureWorkers is how many directories are measured at the same time.
const CopiesMeasureWorkers = 4

// MeasureCopies measures the paths, at most CopiesMeasureWorkers at a time,
// under the one deadline of ctx, and delivers the sizes in input order on the
// caller's goroutine as each next one is ready. An empty path needs no walk
// and is a whole 0. measure is CopiesDirSize, or a test's stand-in for it.
func MeasureCopies(ctx context.Context, measure func(context.Context, string) (int64, bool), paths []string, consume func(int, CopySize)) {
	jobs := make(chan int, len(paths))
	results := make([]chan CopySize, len(paths))
	for i, path := range paths {
		results[i] = make(chan CopySize, 1)
		if path == "" {
			results[i] <- CopySize{}
		} else {
			jobs <- i
		}
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(CopiesMeasureWorkers, len(jobs)) {
		workers.Go(func() {
			for i := range jobs {
				bytes, whole := measure(ctx, paths[i])
				results[i] <- CopySize{Bytes: bytes, Partial: !whole}
			}
		})
	}
	defer workers.Wait()
	for i := range paths {
		consume(i, <-results[i])
	}
}
