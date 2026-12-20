//go:build !darwin && !linux && !windows

package fakecli

import (
	"errors"
	"runtime"
	"time"
)

// procStart is unavailable off the three shipped platforms: the tests that
// bound a caller's post-check work (SOH-869) refuse to run without the OS
// start instant rather than fall back to a noisy timestamp, and every other
// caller sees the zero time from ReadCallProcStarts.
func procStart() (time.Time, time.Duration, error) {
	return time.Time{}, 0, errors.New("fakecli: process start time is not available on " + runtime.GOOS)
}

// ProcStartResolution is the minimum margin of the creation instant procStart
// reports: no start instant is read off the shipped platforms (SOH-881).
const ProcStartResolution = 0
