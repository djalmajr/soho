package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/wait"
)

// Refusal is the record a pre-send dispatch refusal leaves in the state
// dir (`<sd>/refused/<agent>.json`) so a following `soho wait` can name the
// refusal instead of settling on the worker's previous report. PriorCurrent
// is the task report pointer's `current` at refusal time: the record is
// live only while the pointer still names that same current report.
type Refusal struct {
	Version      int    `json:"version"`
	At           string `json:"at"`
	Brief        string `json:"brief"`
	Message      string `json:"message"`
	PriorCurrent string `json:"prior_current"`
}

// refusedPath is the record path for one agent. The agent name is validated
// by every caller through wait.ValidAgentName before any join happens, so
// an argv-supplied name can never escape the refused directory.
func refusedPath(sd, agent string) string {
	return filepath.Join(sd, "refused", agent+".json")
}

// RecordRefusal atomically writes one agent's refusal record (temp file in
// the same directory plus rename, via platform.AtomicWrite), mode 0600 in
// a 0700 directory. An invalid agent name is refused without writing.
func RecordRefusal(sd, agent, brief, message, priorCurrent string, at time.Time) error {
	if !wait.ValidAgentName(agent) {
		return fmt.Errorf("dispatch: invalid agent name %q", agent)
	}
	dir := filepath.Join(sd, "refused")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	record := Refusal{
		Version:      1,
		At:           at.UTC().Format(time.RFC3339),
		Brief:        brief,
		Message:      message,
		PriorCurrent: priorCurrent,
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return platform.AtomicWrite(refusedPath(sd, agent), string(data)+"\n")
}

// ClearRefusal removes one agent's refusal record; a missing record or an
// invalid agent name is a no-op. Only that agent's own file is removed.
func ClearRefusal(sd, agent string) {
	if !wait.ValidAgentName(agent) {
		return
	}
	if err := os.Remove(refusedPath(sd, agent)); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Best effort: a later accepted dispatch has published its pointer,
		// which supersedes any record that could not be removed.
		return
	}
}

// LiveRefusal returns the agent's refusal record while the task report
// pointer's `current` still equals the record's prior_current. A pointer
// that moved (a later accepted dispatch superseded the refusal), a missing
// or malformed record, and an invalid agent name all return nil.
func LiveRefusal(sd, agent string) *Refusal {
	if !wait.ValidAgentName(agent) {
		return nil
	}
	data, err := os.ReadFile(refusedPath(sd, agent))
	if err != nil {
		return nil
	}
	var record Refusal
	if err := json.Unmarshal(data, &record); err != nil || record.Version != 1 {
		return nil
	}
	current := ""
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		if value, ok := pointer.Get("current"); ok {
			if text, ok := value.(string); ok {
				current = text
			}
		}
	}
	if current != record.PriorCurrent {
		return nil
	}
	return &record
}
