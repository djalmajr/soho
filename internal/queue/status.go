package queue

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// StatusUsage is the one-line usage for `soho queue status`.
const StatusUsage = "usage: soho queue status [--json]"

// Status executes `soho queue status [--json]` (args are what follows
// `queue`) against the read-only snapshot: it writes nothing to the queue
// state in any mode. It returns 0 on success, 2 on usage errors and 1 when
// the snapshot cannot be read.
func Status(args []string, opts RunConfig, stdout, stderr io.Writer) int {
	if queueUnsupported {
		_, _ = io.WriteString(stderr, "soho queue: not supported on Windows yet\n")
		return 2
	}
	jsonOut, problem := parseStatusArgs(args)
	if problem != "" {
		_, _ = fmt.Fprintf(stderr, "soho queue: %s\n", problem)
		_, _ = fmt.Fprintf(stderr, "soho: %s\n", QueueUsage)
		return 2
	}
	o := opts.options()
	snap, err := ReadOnly(o)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "soho queue: %v\n", err)
		return 1
	}
	now := time.Now()
	machine, cap, available, resolved := runConfigMachineAndCapacity(opts)
	// The snapshot is already read, so the scan lock ReadOnly took
	// is released: the process-table reading below never holds it.
	state := statusCheck3State(now, snap, cap, available, resolved)
	if jsonOut {
		return writeStatusJSON(stdout, snap, now, opts, machine, cap, available, state)
	}
	return writeStatusText(stdout, snap, now, opts, machine, cap, available, state)
}

// parseStatusArgs parses what follows `soho queue`: the `status`
// subcommand and the optional `--json` flag. The returned string names
// the problem, or is empty.
func parseStatusArgs(args []string) (jsonOut bool, problem string) {
	if len(args) == 0 {
		return false, "a subcommand is required"
	}
	if args[0] != "status" {
		return false, fmt.Sprintf("unknown subcommand %q", args[0])
	}
	for _, arg := range args[1:] {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		return false, fmt.Sprintf("unknown argument %q", arg)
	}
	return jsonOut, ""
}

func ageSeconds(now, t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	d := now.Sub(t)
	if d <= 0 {
		return 0
	}
	return int64(d / time.Second)
}

func formatAge(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	return d.Truncate(time.Second).String()
}

func agedTicket(t Ticket, now time.Time, aging time.Duration) bool {
	return effectivePriority(t, now, aging) != t.Priority
}

type holderOut struct {
	Slot              int      `json:"slot"`
	Held              bool     `json:"held"`
	Priority          string   `json:"priority,omitempty"`
	Label             string   `json:"label,omitempty"`
	Project           string   `json:"project,omitempty"`
	PID               int      `json:"pid,omitempty"`
	Since             string   `json:"since,omitempty"`
	AgeSeconds        *int64   `json:"age_seconds,omitempty"`
	MaxHoldSeconds    *int64   `json:"max_hold_seconds,omitempty"`
	OverMaxHold       *bool    `json:"over_max_hold,omitempty"`
	Locks             []string `json:"locks,omitempty"`
	Alone             bool     `json:"alone,omitempty"`
	Parallel          bool     `json:"parallel,omitempty"`
	WeightMemoryBytes int64    `json:"weight_memory_bytes,omitempty"`
	WeightCores       float64  `json:"weight_cores,omitempty"`
	// CountedMemoryBytes and CountedCores are the weight the
	// running job counts for when a guessed dimension shrank;
	// set only then, alongside the ticket weight above.
	CountedMemoryBytes *int64   `json:"counted_memory_bytes,omitempty"`
	CountedCores       *float64 `json:"counted_cores,omitempty"`
	UsualWallMs        *int64   `json:"usual_wall_ms,omitempty"`
	Task               int64    `json:"task,omitempty"`
	Test               bool     `json:"test,omitempty"`
}

func overMaxHold(h Holder, now time.Time) bool {
	return h.MaxHold > 0 && !h.Since.IsZero() && now.Sub(h.Since) > h.MaxHold
}

type waitingOut struct {
	Position          int      `json:"position"`
	Priority          string   `json:"priority"`
	Aged              bool     `json:"aged"`
	Label             string   `json:"label"`
	Project           string   `json:"project"`
	PID               int      `json:"pid"`
	Arrival           string   `json:"arrival"`
	AgeSeconds        int64    `json:"age_seconds"`
	Locks             []string `json:"locks"`
	Alone             bool     `json:"alone,omitempty"`
	Parallel          bool     `json:"parallel,omitempty"`
	BlockedBy         []string `json:"blocked_by"`
	WeightMemoryBytes int64    `json:"weight_memory_bytes"`
	WeightCores       float64  `json:"weight_cores"`
	Task              int64    `json:"task,omitempty"`
	Test              bool     `json:"test,omitempty"`
}

type machineOut struct {
	LoadOneMinute *float64 `json:"load_one_minute"`
	LoadLimit     *float64 `json:"load_limit"`
	CPUs          *int     `json:"cpus"`
	Memory        string   `json:"memory"`
	Holding       bool     `json:"holding"`
	Reason        string   `json:"reason"`
}

type capacityOut struct {
	MemoryBytes          *int64   `json:"memory_bytes"`
	Cores                *float64 `json:"cores"`
	ReservePercent       int      `json:"reserve_percent"`
	FreeMemoryBytes      *int64   `json:"free_memory_bytes"`
	FreeCores            *float64 `json:"free_cores"`
	AvailableMemoryBytes *int64   `json:"available_memory_bytes"`
	StartableMemoryBytes *int64   `json:"startable_memory_bytes"`
}

type statusDocument struct {
	Schema   int          `json:"schema"`
	Slots    int          `json:"slots"`
	Holders  []holderOut  `json:"holders"`
	Waiting  []waitingOut `json:"waiting"`
	Machine  machineOut   `json:"machine"`
	Capacity capacityOut  `json:"capacity"`
}

func buildMachineOut(m MachineState) machineOut {
	return machineOut{
		LoadOneMinute: m.Load,
		LoadLimit:     m.LoadLimit,
		CPUs:          m.CPUs,
		Memory:        m.Memory,
		Holding:       m.Held,
		Reason:        m.Reason,
	}
}

// heldWeight sums the weights of the held holders, saturating the
// memory sum.
func heldWeight(held []Holder, now time.Time) (int64, float64) {
	var mem int64
	var cores float64
	for _, h := range held {
		m, co := holderWeight(h, now)
		mem = addSaturating(mem, m)
		cores += co
	}
	return mem, cores
}

func buildCapacityOut(c capacity, held []Holder, reservePercent int, now time.Time, available *int64, state *check3State) capacityOut {
	out := capacityOut{ReservePercent: reservePercent}
	memUsed, coresUsed := heldWeight(held, now)
	if c.MemoryOK {
		mem := c.MemoryBytes
		out.MemoryBytes = &mem
		free := c.MemoryBytes - memUsed
		if free < 0 {
			free = 0
		}
		out.FreeMemoryBytes = &free
	}
	if c.CoresOK {
		cores := c.Cores
		out.Cores = &cores
		free := c.Cores - coresUsed
		if free < 0 {
			free = 0
		}
		out.FreeCores = &free
	}
	// The available memory comes from the machine reading alone: a
	// failed process-table reading leaves only the startable unknown.
	if available != nil {
		avail := *available
		out.AvailableMemoryBytes = &avail
	}
	if _, start, ok := startableForCapacity(c, held, available, state); ok {
		out.StartableMemoryBytes = start
	}
	return out
}

// startableForCapacity is the check-3 pair of the capacity line
// and the JSON capacity object: the available memory and what
// stays for a new job after the reserve and the growth. With a
// running job it reuses the round's check-3 state (one reading);
// with none, the growth is zero and no reading is needed. It is
// unknown when the available memory or the total cannot be read,
// or when the reading failed.
func startableForCapacity(c capacity, held []Holder, available *int64, state *check3State) (*int64, *int64, bool) {
	if available == nil || !c.MemoryOK {
		return nil, nil, false
	}
	if state != nil {
		return state.startableValues()
	}
	if len(held) > 0 {
		return nil, nil, false
	}
	avail := *available
	start := subSaturating(avail, c.ReserveBytes)
	if start < 0 {
		start = 0
	}
	return &avail, &start, true
}

// statusGrantContext is the grant decision status reports: the
// slot limit, the capacity, the start gap and check 3, through
// the same state a grant round uses. The state is nil when check
// 3 cannot decide (no job running, or the available memory or
// total cannot be read).
func statusGrantContext(now time.Time, opts RunConfig, snap Snapshot, cap capacity, state *check3State) grantContext {
	var fit3 func(w Ticket, committedCores float64) (bool, string)
	if state != nil {
		fit3 = state.fit3
	}
	return grantContext{
		now:          now,
		limit:        opts.Slots,
		noFreeSlot:   opts.Slots > 0 && freeHolders(snap.Holders) == 0,
		cap:          &cap,
		gap:          opts.StartGap,
		pressureWait: opts.PressureWait,
		fit3:         fit3,
		check3:       state,
	}
}

// statusCheck3State builds the check-3 state for a status
// snapshot, or nil when check 3 cannot decide.
func statusCheck3State(now time.Time, snap Snapshot, cap capacity, available *int64, r resolvedOptions) *check3State {
	return newCheck3State(holdersHeld(snap.Holders), available, cap, now, r.procReader, r.liveness)
}

func buildStatus(snap Snapshot, now time.Time, opts RunConfig, machine MachineState, cap capacity, available *int64, state *check3State) statusDocument {
	holders := make([]holderOut, 0, len(snap.Holders))
	for _, h := range snap.Holders {
		out := holderOut{Slot: h.Slot, Held: h.Held}
		if h.Held && h.Ticket.PID != 0 {
			out.Priority = h.Ticket.Priority.String()
			out.Label = h.Ticket.Label
			out.Project = h.Ticket.Project
			out.PID = h.Ticket.PID
			if !h.Since.IsZero() {
				out.Since = h.Since.UTC().Format(time.RFC3339)
				age := ageSeconds(now, h.Since)
				out.AgeSeconds = &age
			}
			maxHoldSeconds := int64(h.MaxHold / time.Second)
			out.MaxHoldSeconds = &maxHoldSeconds
			over := overMaxHold(h, now)
			out.OverMaxHold = &over
			out.Locks = append([]string(nil), h.Ticket.Locks...)
			out.Alone = h.Ticket.Alone
			out.Parallel = h.Ticket.Parallel
			out.WeightMemoryBytes, out.WeightCores = ticketWeight(h.Ticket)
			if cm, cc := holderWeight(h, now); cm != out.WeightMemoryBytes || cc != out.WeightCores {
				out.CountedMemoryBytes = &cm
				out.CountedCores = &cc
			}
			if h.Ticket.UsualWallMs > 0 {
				usual := h.Ticket.UsualWallMs
				out.UsualWallMs = &usual
			}
			out.Task = h.Ticket.Task
			out.Test = h.Ticket.Test
		}
		holders = append(holders, out)
	}
	ordered := Order(snap.Waiting, now, opts.Aging, opts.PressureWait)
	_, blocked := evaluateGrant(ordered, snap.Holders, statusGrantContext(now, opts, snap, cap, state))
	waiting := make([]waitingOut, 0, len(snap.Waiting))
	for i, t := range ordered {
		blockedBy := blocked[i]
		if blockedBy == nil {
			blockedBy = []string{}
		}
		locks := append([]string{}, t.Locks...)
		mem, cores := ticketWeight(t)
		waiting = append(waiting, waitingOut{
			Position:          i + 1,
			Priority:          t.Priority.String(),
			Aged:              agedTicket(t, now, opts.Aging),
			Label:             t.Label,
			Project:           t.Project,
			PID:               t.PID,
			Arrival:           t.Arrival.UTC().Format(time.RFC3339),
			AgeSeconds:        ageSeconds(now, t.Arrival),
			Locks:             locks,
			Alone:             t.Alone,
			Parallel:          t.Parallel,
			BlockedBy:         blockedBy,
			WeightMemoryBytes: mem,
			WeightCores:       cores,
			Task:              t.Task,
			Test:              t.Test,
		})
	}
	return statusDocument{Schema: 1, Slots: opts.Slots, Holders: holders, Waiting: waiting, Machine: buildMachineOut(machine), Capacity: buildCapacityOut(cap, holdersHeld(snap.Holders), opts.ReservePercent, now, available, state)}
}

func writeStatusJSON(stdout io.Writer, snap Snapshot, now time.Time, opts RunConfig, machine MachineState, cap capacity, available *int64, state *check3State) int {
	doc := buildStatus(snap, now, opts, machine, cap, available, state)
	data, err := json.Marshal(doc)
	if err != nil {
		return 1
	}
	_, _ = stdout.Write(append(data, '\n'))
	return 0
}

func formatMachineLine(m MachineState) string {
	load := "unknown"
	if m.Load != nil {
		load = fmt.Sprintf("%.1f", *m.Load)
	}
	limit := "unknown"
	if m.LoadLimit != nil {
		limit = fmt.Sprintf("%.1f", *m.LoadLimit)
	}
	line := fmt.Sprintf("machine: load %s limit %s memory %s", load, limit, m.Memory)
	if m.Held {
		line += "; holding: " + m.Reason
	}
	return line
}

// formatCapacityLine is the one capacity line of the text status:
// the usable part of the machine, the reserve, and what is free
// after the held holders' weights, ending with check 3: the
// memory available now and what stays for a new job after the
// reserve and the growth, or that either cannot be read.
func formatCapacityLine(c capacity, held []Holder, reservePercent int, now time.Time, available *int64, state *check3State) string {
	mem := "memory unknown"
	if c.MemoryOK {
		mem = fmt.Sprintf("memory %s of %s", formatBytes(c.MemoryBytes), formatBytes(c.TotalBytes))
	}
	cores := "cores unknown"
	if c.CoresOK {
		cores = fmt.Sprintf("cores %.1f of %.1f", c.Cores, c.TotalCores)
	}
	line := fmt.Sprintf("capacity: %s, %s (reserve %d%%)", mem, cores, reservePercent)
	var frees []string
	if c.MemoryOK || c.CoresOK {
		memUsed, coresUsed := heldWeight(held, now)
		if c.MemoryOK {
			free := c.MemoryBytes - memUsed
			if free < 0 {
				free = 0
			}
			frees = append(frees, formatBytes(free))
		}
		if c.CoresOK {
			free := c.Cores - coresUsed
			if free < 0 {
				free = 0
			}
			frees = append(frees, fmt.Sprintf("%.1f cores", free))
		}
	}
	if len(frees) > 0 {
		line += "; free " + strings.Join(frees, ", ")
	}
	if avail, start, ok := startableForCapacity(c, held, available, state); ok {
		line += fmt.Sprintf("; now %s available, %s for a new job", formatBytes(*avail), formatBytes(*start))
	} else {
		line += "; available memory unknown"
	}
	return line
}

func locksCell(locks []string) string {
	if len(locks) == 0 {
		return "-"
	}
	return strings.Join(locks, ", ")
}

func weightCell(mem int64, cores float64) string {
	return fmt.Sprintf("%s, %.1f cores", formatBytes(mem), cores)
}

// taskCell is the last column of both status tables: the task
// number, with " (test)" when the command is a test, "test" when
// only the test mark is set, or "-" when neither is.
func taskCell(t Ticket) string {
	switch {
	case t.Task > 0 && t.Test:
		return fmt.Sprintf("%d (test)", t.Task)
	case t.Task > 0:
		return fmt.Sprintf("%d", t.Task)
	case t.Test:
		return "test"
	default:
		return "-"
	}
}

func writeStatusText(stdout io.Writer, snap Snapshot, now time.Time, opts RunConfig, machine MachineState, cap capacity, available *int64, state *check3State) int {
	if opts.Slots == 0 && len(snap.Holders) == 0 {
		_, _ = fmt.Fprintln(stdout, "running: none")
	} else {
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "SLOT\tSTATE\tPRIORITY\tLABEL\tPROJECT\tPID\tSINCE\tLOCKS\tWEIGHT\tUSUAL\tTASK")
		for _, h := range snap.Holders {
			state := "free"
			if h.Held {
				state = "held"
			}
			if h.Held && h.Ticket.PID != 0 && !h.Since.IsZero() {
				sinceCell := fmt.Sprintf("%s (%s)", h.Since.Local().Format("15:04:05"), formatAge(now, h.Since))
				if overMaxHold(h, now) {
					sinceCell = fmt.Sprintf("%s (%s, over %s)", h.Since.Local().Format("15:04:05"), formatAge(now, h.Since), h.MaxHold.String())
				}
				countedMem, countedCores := holderWeight(h, now)
				ticketMem, ticketCores := ticketWeight(h.Ticket)
				weight := weightCell(countedMem, countedCores)
				if countedMem != ticketMem || countedCores != ticketCores {
					weight = fmt.Sprintf("%s (guess %s)", weight, weightCell(ticketMem, ticketCores))
				}
				usual := "-"
				if h.Ticket.UsualWallMs > 0 {
					usual = formatWall(h.Ticket.UsualWallMs)
				}
				_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n",
					h.Slot, state, h.Ticket.Priority.String(), sanitizeForLine(h.Ticket.Label),
					sanitizeForLine(h.Ticket.Project), h.Ticket.PID, sinceCell, locksCell(h.Ticket.Locks), weight, usual, taskCell(h.Ticket))
			} else {
				_, _ = fmt.Fprintf(w, "%d\t%s\t-\t-\t-\t-\t-\t-\t-\t-\t-\n", h.Slot, state)
			}
		}
		_ = w.Flush()
	}
	_, _ = fmt.Fprintln(stdout)
	_, _ = fmt.Fprintln(stdout, formatMachineLine(machine))
	_, _ = fmt.Fprintln(stdout, formatCapacityLine(cap, holdersHeld(snap.Holders), opts.ReservePercent, now, available, state))
	if len(snap.Waiting) == 0 {
		_, _ = fmt.Fprintln(stdout, "waiting: none")
		return 0
	}
	ordered := Order(snap.Waiting, now, opts.Aging, opts.PressureWait)
	_, blocked := evaluateGrant(ordered, snap.Holders, statusGrantContext(now, opts, snap, cap, state))
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "POS\tPRIORITY\tLABEL\tPROJECT\tPID\tAGE\tLOCKS\tWEIGHT\tTASK")
	anyAged := false
	for i, t := range ordered {
		pri := t.Priority.String()
		if agedTicket(t, now, opts.Aging) {
			pri += "*"
			anyAged = true
		}
		mem, cores := ticketWeight(t)
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n",
			i+1, pri, sanitizeForLine(t.Label), sanitizeForLine(t.Project), t.PID, formatAge(now, t.Arrival), locksCell(t.Locks), weightCell(mem, cores), taskCell(t))
	}
	_ = w.Flush()
	if anyAged {
		_, _ = fmt.Fprintln(stdout, "* aged")
	}
	for i := range ordered {
		for _, reason := range blocked[i] {
			_, _ = fmt.Fprintf(stdout, "%d: %s\n", i+1, reason)
		}
	}
	return 0
}
