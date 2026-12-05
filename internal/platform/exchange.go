package platform

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The bounded stdio exchange (issue #565): the caller writes one request to a
// child whose stdin stays open, reads framed reply lines until one matches,
// closes stdin only then, and waits for the child under one deadline.
// RunOptions.Input cannot express this order: it feeds a reader that reaches EOF
// at once, and a CLI harness can exit with status 0 before it wrote its reply,
// so an immediate EOF proves nothing about the answer (measured:
// `grok agent --no-leader stdio` exits 0 with no reply when stdin closes at
// once, and answers with the caller's own configuration when run outside the
// context the worker will get).

// The reply line ceiling of one exchange. The stream as a whole is bounded by
// ExchangeOptions.Bound; this is the scanner's own limit for a single line.
const maxExchangeLine = 1 << 20

// ExchangeOptions configures one bounded exchange.
type ExchangeOptions struct {
	Context  context.Context
	Env      Env
	Platform string
	Cwd      string
	// Write is the request. It is written once, after the child starts, and
	// stdin stays open until Match accepts a line or the exchange ends.
	Write string
	// Match decides which reply line ends the wait for the child. The line
	// excludes its newline. A nil Match never fires, so stdin closes at EOF,
	// at the bound, or at the deadline.
	Match func(line []byte) bool
	// TimeoutMs bounds the whole exchange: the write, the read, the close of
	// stdin and the wait. A child still running at the deadline is ended and
	// the result names the timeout.
	TimeoutMs int
	// Bound is the byte ceiling for each captured stream. Output past it is
	// dropped, Truncated names the overrun, and line reading stops so a
	// chatty child cannot grow the caller's memory without limit.
	Bound int
}

// ExchangeResult is one exchange outcome. Matched reports a line the caller's
// Match accepted. Status, Signal, TimedOut and Error follow the RunResult
// rules: a child that was waited for carries a non-nil Status (a non-zero code
// is not an Error), and a deadline that ended the child sets TimedOut with
// Error ETIMEDOUT and leaves Status nil, so an exchange that never reached the
// child's exit is never read as a success. Stdout and Stderr hold the captured
// output up to Bound.
type ExchangeResult struct {
	NotFound  bool
	Resolved  string
	Matched   bool
	Stdout    string
	Stderr    string
	Status    *int
	Signal    string
	TimedOut  bool
	Truncated bool
	Error     string
}

// ExchangeCli runs one bounded exchange with a CLI found on the env's PATH.
func ExchangeCli(exe string, args []string, opts ExchangeOptions) ExchangeResult {
	platform := opts.Platform
	if platform == "" {
		platform = Current()
	}
	resolved, ok := FindExecutable(exe, opts.Env, platform)
	if !ok {
		return ExchangeResult{NotFound: true}
	}
	return exchangeResolved(resolved, args, opts)
}

// ExchangeExecutable runs one bounded exchange with an absolute executable
// path, without searching PATH.
func ExchangeExecutable(executable string, args []string, opts ExchangeOptions) ExchangeResult {
	if !filepath.IsAbs(executable) {
		return ExchangeResult{NotFound: true}
	}
	return exchangeResolved(executable, args, opts)
}

// exchangeResolved runs the exchange in the contract's order. The child's
// output is read on a dedicated pipe that only this function closes, so the
// deadline is enforced here rather than by the exec package's own watcher (which
// only runs inside Wait): a child that answers and then holds the pipe open is
// cut off at the deadline, and its exit status stays nil.
func exchangeResolved(resolved string, args []string, opts ExchangeOptions) ExchangeResult {
	result := ExchangeResult{Resolved: resolved}
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	cancel := func() {}
	if opts.TimeoutMs > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(opts.TimeoutMs)*time.Millisecond)
	}
	defer cancel()
	stopPlatform := opts.Platform
	if stopPlatform == "" {
		stopPlatform = Current()
	}
	cmd := exec.CommandContext(ctx, resolved, args...)
	// The stop rule runResolved applies: SIGTERM on Unix so a child with a
	// handler can reap what it spawned, Kill on Windows where no signal is
	// delivered. Whether the stop was delivered is recorded for the post-Wait
	// assembly: on Windows a delivered kill is the only evidence that the
	// reap carries the kill's exit code rather than the child's own.
	var cancelSucceeded atomic.Bool
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		var err error
		if stopPlatform == "win32" {
			err = cmd.Process.Kill()
		} else {
			err = cmd.Process.Signal(syscall.SIGTERM)
		}
		if err == nil {
			cancelSucceeded.Store(true)
		}
		return err
	}
	cmd.WaitDelay = waitDelay
	cmd.Env = opts.Env.List()
	cmd.Dir = opts.Cwd
	inReader, inWriter, err := os.Pipe()
	if err != nil {
		result.Error = errorCode(err)
		return result
	}
	defer inReader.Close()
	outReader, outWriter, err := os.Pipe()
	if err != nil {
		result.Error = errorCode(err)
		return result
	}
	defer outReader.Close()
	stderr := &boundedBuffer{bound: opts.Bound}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inReader, outWriter, stderr
	if err := cmd.Start(); err != nil {
		result.Error = errorCode(err)
		_ = inWriter.Close()
		return result
	}
	// The parent holds no write end open, so the read end reaches EOF when the
	// child exits.
	if err := inReader.Close(); err != nil {
		result.Error = errorCode(err)
	}
	if err := outWriter.Close(); err != nil {
		result.Error = errorCode(err)
	}
	if opts.Write != "" {
		// The child's pipe is the only writer left, so a child that reads a
		// line sees it now. The request is one small framed line, far under
		// the OS pipe buffer, so this write completes without the child
		// reading; a caller with a request that can exceed a pipe buffer
		// would need the write on its own bounded goroutine.
		if _, err := inWriter.Write([]byte(opts.Write)); err != nil && result.Error == "" {
			result.Error = errorCode(err)
		}
	}
	var mu sync.Mutex
	var out bytes.Buffer
	var sawBound bool
	closeStdin := sync.OnceFunc(func() {
		if err := inWriter.Close(); err != nil && result.Error == "" {
			result.Error = errorCode(err)
		}
	})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		scanner := bufio.NewScanner(outReader)
		scanner.Buffer(make([]byte, 32<<10), maxExchangeLine)
		for scanner.Scan() {
			line := scanner.Bytes()
			mu.Lock()
			if out.Len()+len(line)+1 > opts.Bound {
				// Past the ceiling the caller has what it asked for. Keep
				// reading and discarding so the child never blocks on a pipe
				// nobody drains; its exit ends the read.
				if !sawBound {
					sawBound = true
					mu.Unlock()
					closeStdin()
					continue
				}
				mu.Unlock()
				continue
			}
			out.Write(line)
			out.WriteByte('\n')
			fired := !result.Matched && opts.Match != nil && opts.Match(line)
			if fired {
				result.Matched = true
			}
			mu.Unlock()
			if fired {
				closeStdin()
			}
		}
		if err := scanner.Err(); err != nil {
			// The line reader stopped early: a single line past the scanner's
			// own ceiling, or a read the deadline ended. What it did not read
			// may hold the match or the overrun, so stdout stops being trusted
			// and the exchange reports the overrun like any bound it passed.
			// Keep draining after that point: the scanner holds no read lock,
			// so a drain read on the same descriptor is safe, and a child
			// still writing its overlong line must not block until the
			// deadline ends a run that can be reported at the child's exit.
			mu.Lock()
			sawBound = true
			mu.Unlock()
			closeStdin()
			_, _ = io.Copy(io.Discard, outReader)
		}
	}()
	timedOut := false
	if opts.TimeoutMs > 0 {
		select {
		case <-readDone:
		case <-ctx.Done():
			timedOut = true
			// Unblock the reader; it holds no descriptor the child needs.
			_ = outReader.Close()
		}
	} else {
		<-readDone
	}
	if timedOut {
		// The deadline ended the exchange. The child is stopped by the
		// context's own cancellation, which Wait then reaps.
		_ = inWriter.Close()
	}
	<-readDone
	closeStdin()
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) && result.Error == "" {
			result.Error = errorCode(err)
		}
	}
	if state := cmd.ProcessState; state != nil {
		if signal := processSignal(&exec.ExitError{ProcessState: state}); signal != "" {
			result.Signal = signal
		} else if state.ExitCode() >= 0 {
			status := state.ExitCode()
			result.Status = &status
		}
		result.TimedOut = timedOut || (result.Status == nil && result.Signal != "")
		// The deadline ends the exchange in two places: the read above chose
		// the context (timedOut), or the child closed its stdout and outlived
		// the read, and the stop fired inside the wait. In both, the reap is
		// not the child's own exit: on Windows the stop is a
		// TerminateProcess kill whose exit code the ProcessState carries (no
		// signal is reported there), and that code would leak into the
		// timeout as a Status (the #574 shape: ETIMEDOUT with a non-nil
		// Status), or with the read finished first, read as a plain nonzero
		// exit with no timeout at all. The contract names the deadline and
		// leaves Status nil. A late clock alone never normalizes: the stop
		// must be evidenced — the read path, a signal reap under an elapsed
		// deadline, or a delivered kill under an elapsed deadline on Windows
		// — so a genuine exit of a child that ended before the deadline keeps
		// its status.
		if timedOut || (errors.Is(ctx.Err(), context.DeadlineExceeded) &&
			(result.Signal != "" || (stopPlatform == "win32" && cancelSucceeded.Load()))) {
			result.TimedOut = true
			result.Status = nil
			result.Error = "ETIMEDOUT"
		}
	} else if timedOut {
		result.TimedOut = true
		result.Error = "ETIMEDOUT"
	}
	mu.Lock()
	result.Stdout = out.String()
	result.Truncated = sawBound || stderr.over
	mu.Unlock()
	result.Stderr = stderr.buf.String()
	return result
}

// boundedBuffer keeps the first Bound bytes and flags any overrun. It never
// fails a Write, so the child is not stopped by the caller's ceiling.
type boundedBuffer struct {
	buf   bytes.Buffer
	bound int
	over  bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	want := len(p)
	if free := b.bound - b.buf.Len(); free > 0 {
		if want > free {
			b.buf.Write(p[:free])
			b.over = true
			return len(p), nil
		}
		b.buf.Write(p)
		return want, nil
	}
	b.over = true
	return len(p), nil
}
