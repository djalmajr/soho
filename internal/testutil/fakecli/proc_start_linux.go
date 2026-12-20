//go:build linux

package fakecli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// userHz is the clock-tick unit proc(5) reports process start times in.
const userHz = 100

// procStart returns the wall-clock instant the OS created this process:
// /proc/self/stat field 22 (starttime, USER_HZ ticks since boot) against the
// btime of /proc/stat. The kernel stamps it at fork, before the re-executed
// image loads and the Go runtime initializes, so it carries none of the exec
// noise a Main timestamp does (SOH-869).
func procStart() (time.Time, error) {
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return time.Time{}, fmt.Errorf("fakecli: read /proc/self/stat: %w", err)
	}
	// Field 2 (comm) is parenthesized and may hold spaces and ')'; the
	// fields after the last ')' begin at field 3, so field 22 is index 19.
	text := string(stat)
	cut := strings.LastIndexByte(text, ')')
	if cut < 0 {
		return time.Time{}, errors.New("fakecli: /proc/self/stat has no comm field")
	}
	fields := strings.Fields(text[cut+1:])
	if len(fields) < 20 {
		return time.Time{}, fmt.Errorf("fakecli: /proc/self/stat has %d fields after comm, want at least 20", len(fields))
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("fakecli: parse starttime %q: %w", fields[19], err)
	}
	if ticks < 0 {
		return time.Time{}, fmt.Errorf("fakecli: starttime %d is negative", ticks)
	}
	btime, err := procBootTime()
	if err != nil {
		return time.Time{}, err
	}
	wall := btime.Add(time.Duration(ticks) * (time.Second / userHz))
	now := time.Now()
	if !procStartPlausible(wall, now) {
		return time.Time{}, fmt.Errorf("fakecli: starttime %d ticks after the boot %s gives %s, no plausible start instant", ticks, btime, wall)
	}
	return wall, nil
}

// procBootTime reads the boot instant (wall seconds) from /proc/stat.
func procBootTime() (time.Time, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, fmt.Errorf("fakecli: read /proc/stat: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "btime ")
		if !ok {
			continue
		}
		sec, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("fakecli: parse btime %q: %w", rest, err)
		}
		return time.Unix(sec, 0), nil
	}
	return time.Time{}, errors.New("fakecli: /proc/stat has no btime line")
}
