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

// ProcStartResolution is how far the creation instant procStart reports can
// sit from the true one on linux: the start time and the uptime are both read
// in clock ticks (10 ms at USER_HZ 100) and the uptime read is paired with
// the wall clock within uptimeBracket, so a bound against it allows this
// much (SOH-881).
const ProcStartResolution = 2*(time.Second/userHz) + uptimeBracket

// procStart returns the wall-clock instant the OS created this process:
// /proc/self/stat field 22 (starttime, USER_HZ ticks since boot on the boot
// clock), placed on the wall clock through /proc/uptime (the same boot clock,
// read with time.Now right after). The kernel stamps the start at fork,
// before the re-executed image loads and the Go runtime initializes, so it
// carries none of the exec noise a Main timestamp does (SOH-869). The btime
// of /proc/stat is not used: it is whole seconds, which would place the
// instant up to one second early and loosen every bound read from it
// (SOH-881).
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
	uptime, now, err := procUptime()
	if err != nil {
		return time.Time{}, err
	}
	sinceStart := uptime - time.Duration(ticks)*(time.Second/userHz)
	wall := now.Add(-sinceStart)
	if sinceStart < -ProcStartResolution || !procStartPlausible(wall, now) {
		return time.Time{}, fmt.Errorf("fakecli: starttime %d ticks against uptime %s gives %s, no plausible start instant", ticks, uptime, wall)
	}
	return wall, nil
}

// procUptimeTries bounds how many paired samples procUptime takes looking
// for one whose wall-clock bracket fits uptimeBracket.
const procUptimeTries = 64

// uptimeBracket is the wall-clock interval around one /proc/uptime read that
// procUptime takes as a tight pairing: a descheduled read between the two
// clocks would place the creation late by the gap (SOH-881 review F1).
const uptimeBracket = 2 * time.Millisecond

// procUptime reads the boot-clock uptime from /proc/uptime (seconds with two
// decimals) bracketed by two wall-clock readings, and returns the bracket's
// midpoint as the wall instant of the read, so a pairing carries at most
// half its bracket on top of the clock ticks. It stops at the first bracket
// within uptimeBracket; when none of procUptimeTries fits (a starved host)
// it keeps the narrowest one rather than failing, because a missing creation
// instant fails the bounds read from it outright, while the narrowest pairing
// only widens the error by half its bracket (SOH-881 point check F1).
func procUptime() (time.Duration, time.Time, error) {
	var best []byte
	var bestBefore time.Time
	bestBracket := time.Duration(-1)
	for range procUptimeTries {
		before := time.Now()
		b, err := os.ReadFile("/proc/uptime")
		after := time.Now()
		if err != nil {
			return 0, time.Time{}, fmt.Errorf("fakecli: read /proc/uptime: %w", err)
		}
		bracket := after.Sub(before)
		if bestBracket < 0 || bracket < bestBracket {
			best, bestBefore, bestBracket = b, before, bracket
		}
		if bracket <= uptimeBracket {
			break
		}
	}
	fields := strings.Fields(string(best))
	if len(fields) == 0 {
		return 0, time.Time{}, errors.New("fakecli: /proc/uptime is empty")
	}
	return parseUptime(fields[0], bestBefore.Add(bestBracket/2))
}

// parseUptime parses the first /proc/uptime field ("12345.67") without a
// float: whole seconds and up to two decimal digits.
func parseUptime(field string, now time.Time) (time.Duration, time.Time, error) {
	whole, frac, _ := strings.Cut(field, ".")
	sec, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || sec < 0 {
		return 0, time.Time{}, fmt.Errorf("fakecli: parse uptime %q", field)
	}
	d := time.Duration(sec) * time.Second
	if frac != "" {
		if len(frac) > 9 {
			frac = frac[:9]
		}
		n, err := strconv.ParseInt(frac, 10, 64)
		if err != nil || n < 0 {
			return 0, time.Time{}, fmt.Errorf("fakecli: parse uptime %q", field)
		}
		for i := len(frac); i < 9; i++ {
			n *= 10
		}
		d += time.Duration(n)
	}
	return d, now, nil
}
