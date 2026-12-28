package queue

import (
	"fmt"
	"io"
	"time"
)

// MachineWaitPrinter is the one implementation of the machine-wait
// lines shared by `soho queue run` and `soho gate`: the unknown
// warning once per run, the `machine busy:` waiting line repeated
// only when the reason kind changes or 60 seconds pass (the reason,
// not the changing number, is the key), and the one starting-anyway
// line when the maximum passes. The prefix differs (`soho queue:` /
// `soho: gate:`); the lines otherwise do not.
type MachineWaitPrinter struct {
	prefix string
	now    func() time.Time

	lastKey   string
	lastPrint time.Time
	warned    bool
}

func NewMachineWaitPrinter(prefix string) *MachineWaitPrinter {
	return &MachineWaitPrinter{prefix: prefix, now: time.Now}
}

// OnWait reports the machine state of one unsuccessful round. It
// returns true when the round was a machine refusal (the caller
// should not print its own waiting line), and false otherwise.
func (p *MachineWaitPrinter) OnWait(stderr io.Writer, pos Position) bool {
	if pos.Machine.Unknown && !p.warned {
		p.warned = true
		_, _ = fmt.Fprintf(stderr, "%swarning: machine pressure %s unavailable; continuing without that check\n", p.prefix, pos.Machine.UnknownWhat)
	}
	if !pos.Machine.Held {
		return false
	}
	key := "machine|" + pos.Machine.Kind
	rank := pos.Rank
	if rank > pos.Waiting {
		rank = pos.Waiting
	}
	t := p.now()
	if key == p.lastKey && t.Sub(p.lastPrint) < 60*time.Second {
		return true
	}
	p.lastKey = key
	p.lastPrint = t
	_, _ = fmt.Fprintf(stderr, "%s%s waiting: position %d of %d; machine busy: %s\n",
		p.prefix, t.Format("15:04:05"), rank+1, pos.Waiting, pos.Machine.Reason)
	return true
}

// Exceeded prints the one starting-anyway line when the hold waited
// out the machine maximum.
func (p *MachineWaitPrinter) Exceeded(stderr io.Writer, hold *Hold, pressureWait time.Duration) {
	if hold == nil || !hold.MachineExceeded {
		return
	}
	_, _ = fmt.Fprintf(stderr, "%smachine busy for %s over queue_pressure_wait_minutes %s; starting anyway\n",
		p.prefix, hold.MachineWaited, pressureWait)
}
