package queue

import (
	"fmt"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
)

// MachineState is the machine-pressure evaluation at one moment: whether
// the machine would hold the next grant, why, and which values could
// not be read. LoadLimit is the computed load limit (per-core limit
// times CPUs), nil when it cannot be computed or the load check is off.
type MachineState struct {
	Held        bool
	Reason      string
	Kind        string // "load", "memory" or "load+memory" when Held
	Load        *float64
	LoadLimit   *float64
	CPUs        *int
	Memory      string // "normal", "warn", "critical" or "unknown"
	Unknown     bool   // a value a check needs could not be read
	UnknownWhat string // "load", "memory" or "load and memory"
}

func float64Ptr(v float64) *float64 { return &v }
func intPtr(v int) *int             { return &v }

// machineEnabled reports whether any machine check can hold a grant:
// a positive maximum wait with at least one limit on.
func (r resolvedOptions) machineEnabled() bool {
	return r.pressureWait > 0 && (r.maxLoadPerCore > 0 || r.minMemoryPercent > 0)
}

func (r resolvedOptions) readMachine() hostpressure.Machine {
	if r.machineReader != nil {
		return r.machineReader()
	}
	return hostpressure.Collect(time.Now()).Machine
}

// evaluateMachine decides, from one reading, whether the machine holds
// the next grant. An unreadable value never holds: that check passes
// and Unknown is set so the caller warns once per run.
func evaluateMachine(m hostpressure.Machine, maxLoadPerCore float64, minMemoryPercent int, pressureWait time.Duration) MachineState {
	state := MachineState{Memory: m.Memory}
	if state.Memory == "" {
		state.Memory = "unknown"
	}
	state.Load = m.LoadOneMinute
	if m.CPUs != nil {
		state.CPUs = m.CPUs
		if maxLoadPerCore > 0 && pressureWait > 0 && *m.CPUs >= 1 {
			limit := maxLoadPerCore * float64(*m.CPUs)
			state.LoadLimit = &limit
		}
	}
	if pressureWait <= 0 {
		return state
	}
	var loadHeld, memHeld bool
	var loadUnknown, memUnknown bool
	var loadReason, memReason string
	if maxLoadPerCore > 0 {
		switch {
		case m.LoadOneMinute == nil || m.CPUs == nil || *m.CPUs < 1:
			loadUnknown = true
		default:
			limit := maxLoadPerCore * float64(*m.CPUs)
			if *m.LoadOneMinute > limit {
				loadHeld = true
				loadReason = fmt.Sprintf("load %.1f over %.1f", *m.LoadOneMinute, limit)
			}
		}
	}
	if minMemoryPercent > 0 {
		switch {
		case m.Memory != "" && m.Memory != "unknown":
			// A level platform (macOS): the system level decides, and
			// the number only says on or off.
			if m.Memory != "normal" {
				memHeld = true
				memReason = fmt.Sprintf("memory pressure %s", m.Memory)
			}
		case m.MemoryAvailablePercent == nil:
			memUnknown = true
		default:
			if *m.MemoryAvailablePercent < float64(minMemoryPercent) {
				memHeld = true
				memReason = fmt.Sprintf("memory available %.1f%% below %d%%", *m.MemoryAvailablePercent, minMemoryPercent)
			}
		}
	}
	state.Unknown = loadUnknown || memUnknown
	switch {
	case loadUnknown && memUnknown:
		state.UnknownWhat = "load and memory"
	case loadUnknown:
		state.UnknownWhat = "load"
	case memUnknown:
		state.UnknownWhat = "memory"
	}
	switch {
	case loadHeld && memHeld:
		state.Held, state.Kind, state.Reason = true, "load+memory", loadReason+"; "+memReason
	case loadHeld:
		state.Held, state.Kind, state.Reason = true, "load", loadReason
	case memHeld:
		state.Held, state.Kind, state.Reason = true, "memory", memReason
	}
	return state
}

// mergeFitUnknown folds the fit checks' unreadable values into a
// machine state: a memory total or available value that could not
// be read turns only check 3 (and, without a total, checks 1 and
// 2) off, and an unreadable CPU count turns check 2 off. The
// warning prints once per run, through the same path as the
// machine check's own unknown values.
func mergeFitUnknown(state *MachineState, memUnknown, cpuUnknown bool) {
	loadUnknown := state.Unknown && (state.UnknownWhat == "load" || state.UnknownWhat == "load and memory")
	memUnknownNow := state.Unknown && (state.UnknownWhat == "memory" || state.UnknownWhat == "load and memory")
	loadUnknown = loadUnknown || cpuUnknown
	memUnknownNow = memUnknownNow || memUnknown
	state.Unknown = loadUnknown || memUnknownNow
	switch {
	case loadUnknown && memUnknownNow:
		state.UnknownWhat = "load and memory"
	case loadUnknown:
		state.UnknownWhat = "load"
	case memUnknownNow:
		state.UnknownWhat = "memory"
	}
}

// runConfigMachineAndCapacity reads the machine once for a RunConfig
// (status) and returns its evaluation, the fit capacity, the
// available memory for check 3, and the resolved options (for the
// process-table reader and liveness check 3 uses). Status now
// applies check 3 too, with one reading only when a job runs.
func runConfigMachineAndCapacity(c RunConfig) (MachineState, capacity, *int64, resolvedOptions) {
	r, err := c.options().resolve()
	if err != nil {
		return MachineState{Memory: "unknown"}, capacity{}, nil, resolvedOptions{}
	}
	m := r.readMachine()
	return evaluateMachine(m, r.maxLoadPerCore, r.minMemoryPercent, r.pressureWait), capacityFromMachine(m, r.reservePercent), m.MemoryAvailableBytes, r
}
