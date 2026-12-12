package queue

import (
	"encoding/json"
	"fmt"
	"io"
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
	aging := opts.Aging
	if jsonOut {
		return writeStatusJSON(stdout, snap, now, aging)
	}
	return writeStatusText(stdout, snap, now, aging)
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
	Slot           int    `json:"slot"`
	Held           bool   `json:"held"`
	Priority       string `json:"priority,omitempty"`
	Label          string `json:"label,omitempty"`
	Project        string `json:"project,omitempty"`
	PID            int    `json:"pid,omitempty"`
	Since          string `json:"since,omitempty"`
	AgeSeconds     *int64 `json:"age_seconds,omitempty"`
	MaxHoldSeconds *int64 `json:"max_hold_seconds,omitempty"`
	OverMaxHold    *bool  `json:"over_max_hold,omitempty"`
}

func overMaxHold(h Holder, now time.Time) bool {
	return h.MaxHold > 0 && !h.Since.IsZero() && now.Sub(h.Since) > h.MaxHold
}

type waitingOut struct {
	Position   int    `json:"position"`
	Priority   string `json:"priority"`
	Aged       bool   `json:"aged"`
	Label      string `json:"label"`
	Project    string `json:"project"`
	PID        int    `json:"pid"`
	Arrival    string `json:"arrival"`
	AgeSeconds int64  `json:"age_seconds"`
}

type statusDocument struct {
	Schema  int          `json:"schema"`
	Slots   int          `json:"slots"`
	Holders []holderOut  `json:"holders"`
	Waiting []waitingOut `json:"waiting"`
}

func buildStatus(snap Snapshot, now time.Time, aging time.Duration) statusDocument {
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
		}
		holders = append(holders, out)
	}
	waiting := make([]waitingOut, 0, len(snap.Waiting))
	for i, t := range snap.Waiting {
		waiting = append(waiting, waitingOut{
			Position:   i + 1,
			Priority:   t.Priority.String(),
			Aged:       agedTicket(t, now, aging),
			Label:      t.Label,
			Project:    t.Project,
			PID:        t.PID,
			Arrival:    t.Arrival.UTC().Format(time.RFC3339),
			AgeSeconds: ageSeconds(now, t.Arrival),
		})
	}
	return statusDocument{Schema: 1, Slots: len(snap.Holders), Holders: holders, Waiting: waiting}
}

func writeStatusJSON(stdout io.Writer, snap Snapshot, now time.Time, aging time.Duration) int {
	doc := buildStatus(snap, now, aging)
	data, err := json.Marshal(doc)
	if err != nil {
		return 1
	}
	_, _ = stdout.Write(append(data, '\n'))
	return 0
}

func writeStatusText(stdout io.Writer, snap Snapshot, now time.Time, aging time.Duration) int {
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SLOT\tSTATE\tPRIORITY\tLABEL\tPROJECT\tPID\tSINCE")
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
			_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%d\t%s\n",
				h.Slot, state, h.Ticket.Priority.String(), sanitizeForLine(h.Ticket.Label),
				sanitizeForLine(h.Ticket.Project), h.Ticket.PID, sinceCell)
		} else {
			_, _ = fmt.Fprintf(w, "%d\t%s\t-\t-\t-\t-\t-\n", h.Slot, state)
		}
	}
	_ = w.Flush()
	_, _ = fmt.Fprintln(stdout)
	if len(snap.Waiting) == 0 {
		_, _ = fmt.Fprintln(stdout, "waiting: none")
		return 0
	}
	w = tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "POS\tPRIORITY\tLABEL\tPROJECT\tPID\tAGE")
	anyAged := false
	for i, t := range snap.Waiting {
		pri := t.Priority.String()
		if agedTicket(t, now, aging) {
			pri += "*"
			anyAged = true
		}
		_, _ = fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%s\n",
			i+1, pri, sanitizeForLine(t.Label), sanitizeForLine(t.Project), t.PID, formatAge(now, t.Arrival))
	}
	_ = w.Flush()
	if anyAged {
		_, _ = fmt.Fprintln(stdout, "* aged")
	}
	return 0
}
