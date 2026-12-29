package queue

import (
	"encoding/json"
	"math"
	"strconv"
	"time"
)

// Seen values: a running job whose weight is a guess (see
// guessFromRecord) publishes what it has used so far into its
// holder record, and holderWeight counts it for 1.5 times what
// it showed instead of the full guess, once it is old enough
// and the published value is fresh. A measured or declared
// dimension never shrinks, and a record written by an older
// soho (no guess fields, no seen fields) counts as the full
// ticket weight, exactly as before.

const (
	// seenFirstAge is how long a job must run before its first
	// seen value counts; seenStale is how long a published value
	// stays fresh. Both are bounded by the publishing cadence:
	// the first publish at seenFirstAge, then every seenInterval.
	seenFirstAge  = 5 * time.Minute
	seenStale     = 2 * time.Minute
	seenInterval  = 30 * time.Second
	seenMargin    = 1.5
	seenFloorMem  = int64(1 << 30) // 1 GiB
	seenFloorCore = 1.0
)

// holderWeight is the weight a running job counts for at now, in
// every sum and in the growth it may still do. It is the one place
// that says so: the ticket weight, except that a dimension whose
// weight is a guess counts for 1.5 times what the job showed
// (floored at 1 GiB or 1 core, capped at the ticket weight) when
// the job has run at least seenFirstAge and the published value
// for it is fresh: not older than seenStale and not in the
// future by more than seenStale. Before that, with no published
// value, or with a stale or far-future one, the full ticket
// weight stands. A value out of range (negative, NaN, enormous)
// counts as not published.
func holderWeight(h Holder, now time.Time) (int64, float64) {
	mem, cores := ticketWeight(h.Ticket)
	if !h.Ticket.WeightMemoryGuess && !h.Ticket.WeightCoresGuess {
		return mem, cores
	}
	if h.Since.IsZero() || now.Sub(h.Since) < seenFirstAge || h.SeenAt.IsZero() {
		return mem, cores
	}
	age := now.Sub(h.SeenAt)
	if age > seenStale || age < -seenStale {
		return mem, cores
	}
	if h.Ticket.WeightMemoryGuess {
		if p, ok := validSeenPeak(h.SeenPeakBytes); ok {
			counted := int64(math.Round(float64(p) * seenMargin))
			if counted < seenFloorMem {
				counted = seenFloorMem
			}
			if counted > mem {
				counted = mem
			}
			mem = counted
		}
	}
	if h.Ticket.WeightCoresGuess {
		if c, ok := validSeenCores(h.SeenCores); ok {
			counted := c * seenMargin
			if counted < seenFloorCore {
				counted = seenFloorCore
			}
			if counted > cores {
				counted = cores
			}
			cores = counted
		}
	}
	return mem, cores
}

func validSeenPeak(p *int64) (int64, bool) {
	if p == nil || *p < 0 || *p > maxSanityBytes {
		return 0, false
	}
	return *p, true
}

func validSeenCores(c *float64) (float64, bool) {
	if c == nil || math.IsNaN(*c) || math.IsInf(*c, 0) || *c < 0 || *c > maxWeightCores {
		return 0, false
	}
	return *c, true
}

// parseHolderSeen folds the seen fields of a holder record into
// the Holder's seen values. A field that is missing or not a
// number in range counts as absent, never as a broken record:
// the ticket in the same file still reads.
func parseHolderSeen(rec holderJSON) (peak *int64, cores *float64, at time.Time) {
	if len(rec.SeenPeakBytes) > 0 {
		if v, err := strconv.ParseInt(string(rec.SeenPeakBytes), 10, 64); err == nil && v >= 0 && v <= maxSanityBytes {
			vv := v
			peak = &vv
		}
	}
	if len(rec.SeenCores) > 0 {
		if v, err := strconv.ParseFloat(string(rec.SeenCores), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= maxWeightCores {
			vv := v
			cores = &vv
		}
	}
	if len(rec.SeenAtNS) > 0 {
		if v, err := strconv.ParseInt(string(rec.SeenAtNS), 10, 64); err == nil && v > 0 {
			at = time.Unix(0, v).UTC()
		}
	}
	return peak, cores, at
}

func seenPeakRaw(v int64) json.RawMessage {
	if v < 0 {
		return nil
	}
	return json.RawMessage(strconv.FormatInt(v, 10))
}

func seenCoresRaw(v float64) json.RawMessage {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxWeightCores {
		return nil
	}
	return json.RawMessage(strconv.FormatFloat(v, 'g', -1, 64))
}

func seenAtRaw(t time.Time) json.RawMessage {
	if t.IsZero() {
		return nil
	}
	return json.RawMessage(strconv.FormatInt(t.UnixNano(), 10))
}
