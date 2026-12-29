package queue

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
)

// Fit decides whether a waiting job may start beside the running
// ones, from its weight and the machine's capacity: the sums of the
// weights in memory and in cores stay inside the capacity, and the
// memory available now, minus what the running jobs may still grow,
// minus the job's own weight, stays above the reserve. The first
// grantable job of a round is the only one that can pay for a
// process-table reading; status never reads the table at all.

// capacity is the usable part of the machine for grants: the total
// minus the reserve, for memory and for cores. A dimension is
// usable only when its total was read; ReserveBytes and
// ReserveCores keep the reserve part for check 3. TotalBytes and
// TotalCores keep the totals for status's capacity line.
type capacity struct {
	MemoryBytes  int64
	Cores        float64
	ReserveBytes int64
	ReserveCores float64
	TotalBytes   int64
	TotalCores   float64
	MemoryOK     bool
	CoresOK      bool
}

// capacityFromMachine folds one machine reading into the capacity
// for a reserve percent (0 to 90). The capacity is never below
// 1 GiB or 1 core, so a small machine or a high reserve still
// admits a job.
func capacityFromMachine(m hostpressure.Machine, reservePercent int) capacity {
	if reservePercent < 0 {
		reservePercent = 0
	}
	if reservePercent > 90 {
		reservePercent = 90
	}
	var c capacity
	if m.MemoryTotalBytes != nil && *m.MemoryTotalBytes > 0 {
		total := *m.MemoryTotalBytes
		c.TotalBytes = total
		c.MemoryBytes = percentOf(total, 100-reservePercent)
		if c.MemoryBytes < 1<<30 {
			c.MemoryBytes = 1 << 30
		}
		c.ReserveBytes = percentOf(total, reservePercent)
		c.MemoryOK = true
	}
	if m.CPUs != nil && *m.CPUs >= 1 {
		total := float64(*m.CPUs)
		c.TotalCores = total
		c.Cores = total * float64(100-reservePercent) / 100
		if c.Cores < 1 {
			c.Cores = 1
		}
		c.ReserveCores = total * float64(reservePercent) / 100
		c.CoresOK = true
	}
	return c
}

// percentOf returns n * pct / 100 without overflow for a percentage
// from 0 to 100.
func percentOf(n int64, pct int) int64 {
	if n <= 0 || pct <= 0 {
		return 0
	}
	if pct >= 100 {
		return n
	}
	return n/100*int64(pct) + n%100*int64(pct)/100
}

// ticketWeight is the weight a ticket or a holder record counts
// for: the recorded weight when it is in range, else the default
// (4 GiB, 4 cores). A record of an older soho, a record that cannot
// be read and a hostile number (negative, NaN, enormous) all count
// as the default.
func ticketWeight(t Ticket) (int64, float64) {
	mem := t.WeightMemoryBytes
	if mem <= 0 || mem > maxSanityBytes {
		mem = defaultWeightMemory
	}
	cores := t.WeightCores
	if math.IsNaN(cores) || math.IsInf(cores, 0) || cores <= 0 || cores > maxWeightCores {
		cores = defaultWeightCores
	}
	return mem, cores
}

// holderWeight is the weight a running job counts for at now, in
// every sum and in the growth it may still do. It is the one place
// that says so: today it is the weight of its ticket.
func holderWeight(h Holder, now time.Time) (int64, float64) {
	_ = now
	return ticketWeight(h.Ticket)
}

// maxWeightCores bounds a recorded weight in cores: a job asking
// for more than a million cores is a hostile number, not a job.
const maxWeightCores = 1e6

// addSaturating adds two non-negative byte counts, saturating at
// math.MaxInt64 instead of wrapping.
func addSaturating(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// fitReason renders the one weight reason: what the job needs and
// what is free in each dimension. A dimension the machine could
// not report is left out of the free part instead of printing
// zero for it.
func fitReason(needMem int64, needCores float64, freeMem int64, freeCores float64, memOK, coresOK bool) string {
	free := make([]string, 0, 2)
	if memOK {
		if freeMem < 0 {
			freeMem = 0
		}
		free = append(free, formatBytes(freeMem))
	}
	if coresOK {
		if freeCores < 0 {
			freeCores = 0
		}
		free = append(free, fmt.Sprintf("%.1f cores", freeCores))
	}
	return fmt.Sprintf("needs %s and %.1f cores; %s are free",
		formatBytes(needMem), needCores, strings.Join(free, " and "))
}

// checkSums decides checks 1 and 2: the weights of the running
// jobs (held holders) plus the granted ones of this round plus the
// job's own weight stay inside the capacity in both dimensions
// that are known. evaluateGrant only calls it while a job is
// running or would be granted beside this one, so a job with no
// running job beside it starts whatever its weight.
func checkSums(w Ticket, held []Holder, granted []Ticket, c capacity, now time.Time) (bool, string) {
	needMem, needCores := ticketWeight(w)
	if !c.MemoryOK && !c.CoresOK {
		return true, ""
	}
	var usedMem int64
	var usedCores float64
	for _, h := range held {
		m, co := holderWeight(h, now)
		usedMem = addSaturating(usedMem, m)
		usedCores += co
	}
	for _, g := range granted {
		m, co := ticketWeight(g)
		usedMem = addSaturating(usedMem, m)
		usedCores += co
	}
	if c.MemoryOK && addSaturating(usedMem, needMem) > c.MemoryBytes {
		return false, fitReason(needMem, needCores, c.MemoryBytes-usedMem, c.Cores-usedCores, c.MemoryOK, c.CoresOK)
	}
	if c.CoresOK && usedCores+needCores > c.Cores {
		return false, fitReason(needMem, needCores, c.MemoryBytes-usedMem, c.Cores-usedCores, c.MemoryOK, c.CoresOK)
	}
	return true, ""
}

// checkGrowth decides check 3: the memory available now, minus
// what the running jobs may still grow, minus the job's own weight,
// stays above the reserve. A running job may still grow by its
// weight minus what its processes use now, never less than zero;
// uses maps a holder's PID to that use, and a holder whose PID is
// absent counts as zero use (a stranger, or a PID that is gone).
// The check is off when the available memory cannot be read.
// freeCores is the capacity's cores free for the reason text.
func checkGrowth(w Ticket, held []Holder, uses map[int]int64, availableBytes *int64, reserveBytes int64, freeCores float64, coresOK bool, now time.Time) (bool, string) {
	if availableBytes == nil || len(held) == 0 {
		return true, ""
	}
	needMem, needCores := ticketWeight(w)
	var growth int64
	for _, h := range held {
		weight, _ := holderWeight(h, now)
		if use := uses[h.Ticket.PID]; use < weight {
			growth = addSaturating(growth, weight-use)
		}
	}
	remaining := *availableBytes - reserveBytes
	if addSaturating(growth, needMem) > remaining {
		// The free memory of the reason is what stays after the
		// reserve and the growth the running jobs may still do;
		// the cores free are the capacity's, as in checks 1 and 2.
		freeMem := *availableBytes - reserveBytes - growth
		if freeMem < 0 {
			freeMem = 0
		}
		return false, fitReason(needMem, needCores, freeMem, freeCores, true, coresOK)
	}
	return true, ""
}

// subtreeRSS sums the resident memory of root and its descendants
// in one process-table reading, by parent chain. A root that is
// not in the reading counts as zero use.
func subtreeRSS(entries []procInfo, root int) int64 {
	if root <= 0 {
		return 0
	}
	children := make(map[int][]int, len(entries))
	byPID := make(map[int]procInfo, len(entries))
	for _, e := range entries {
		byPID[e.PID] = e
		if e.PPID != 0 {
			children[e.PPID] = append(children[e.PPID], e.PID)
		}
	}
	if _, ok := byPID[root]; !ok {
		return 0
	}
	var sum int64
	seen := map[int]bool{}
	stack := []int{root}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		if e, ok := byPID[pid]; ok && e.RSS > 0 {
			sum = addSaturating(sum, e.RSS)
		}
		stack = append(stack, children[pid]...)
	}
	return sum
}

// gapReason decides the start gap: with a job running, the next one
// starts only gap after the start of the newest running one. A
// start in the future by more than the gap (the clock went back)
// is ignored; with no job running there is no gap.
func gapReason(holders []Holder, now time.Time, gap time.Duration) (bool, string) {
	if gap <= 0 {
		return true, ""
	}
	var newest *Holder
	for i := range holders {
		h := &holders[i]
		if h.Since.IsZero() {
			continue
		}
		if h.Since.After(now.Add(gap)) {
			continue // a start more than the gap in the future is ignored
		}
		if newest == nil || h.Since.After(newest.Since) {
			newest = h
		}
	}
	if newest == nil {
		return true, ""
	}
	remaining := newest.Since.Add(gap).Sub(now)
	if remaining <= 0 {
		return true, ""
	}
	secs := int(math.Ceil(remaining.Seconds()))
	return false, fmt.Sprintf("starts in %ds, after %q", secs, sanitizeForLine(holderLabel(*newest)))
}

// procTableBound bounds one process-table reading used by check 3:
// the scan lock is held while it runs, so the others wait at most
// this long.
var procTableBound = 2 * time.Second

var errProcTableTimeout = fmt.Errorf("queue: process table reading timed out")

// readProcTableBounded runs read once, giving up after bound: a
// reading that takes longer than the bound counts as failed, so
// check 3 turns off instead of stalling the scan lock.
func readProcTableBounded(read procReader, bound time.Duration) ([]procInfo, error) {
	if read == nil || bound <= 0 {
		return nil, errProcTableTimeout
	}
	type result struct {
		entries []procInfo
		err     error
	}
	ch := make(chan result, 1)
	go func() {
		entries, err := read()
		ch <- result{entries, err}
	}()
	select {
	case r := <-ch:
		return r.entries, r.err
	case <-time.After(bound):
		return nil, errProcTableTimeout
	}
}
