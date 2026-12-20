//go:build windows

package fakecli

import (
	"fmt"
	"syscall"
	"time"
)

// procStart returns the wall-clock instant the OS created this process: the
// creation time of GetProcessTimes, stamped when the parent starts the child,
// before the re-executed image loads and the Go runtime initializes, so it
// carries none of the exec noise a Main timestamp does (SOH-869).
func procStart() (time.Time, time.Duration, error) {
	handle, err := syscall.GetCurrentProcess()
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("fakecli: GetCurrentProcess: %w", err)
	}
	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return time.Time{}, 0, fmt.Errorf("fakecli: GetProcessTimes: %w", err)
	}
	// Nanoseconds is already measured from the Unix epoch.
	wall := time.Unix(0, creation.Nanoseconds())
	now := time.Now()
	if !procStartPlausible(wall, now) {
		return time.Time{}, 0, fmt.Errorf("fakecli: process creation %s is not a plausible start instant", wall)
	}
	return wall, ProcStartResolution, nil
}

// ProcStartResolution is the minimum margin of the creation instant procStart
// reports: GetProcessTimes counts 100 ns intervals (SOH-881).
const ProcStartResolution = 100 * time.Nanosecond
