package hostpressure

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

var meminfoKeys = []string{"MemTotal", "MemAvailable", "SwapTotal", "SwapFree"}

// maxMeminfoKB is the largest kB quantity whose *1024 conversion fits in a
// signed int64. A larger value is malformed for this schema and invalidates
// only its own field.
const maxMeminfoKB = int64(math.MaxInt64 / 1024)

var meminfoLineRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*):[ \t]+([0-9]+)[ \t]+kB$`)

// parseKBFields reads only the named /proc/meminfo keys. A named key with a
// malformed or out-of-range kB line marks that field unknown; a line for
// another key never contaminates it. Values are returned in kB, bounded so
// the caller's byte conversion cannot wrap.
func parseKBFields(text string, keys ...string) map[string]int64 {
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	values := make(map[string]int64, len(keys))
	malformed := make(map[string]bool, len(keys))
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		key, _, hasKey := strings.Cut(line, ":")
		if !hasKey || !wanted[key] {
			continue
		}
		match := meminfoLineRE.FindStringSubmatch(line)
		if match == nil {
			malformed[key] = true
			delete(values, key)
			continue
		}
		value, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil || value > maxMeminfoKB {
			malformed[match[1]] = true
			delete(values, match[1])
			continue
		}
		if malformed[match[1]] {
			continue
		}
		values[match[1]] = value
	}
	return values
}

// parseCountFields reads cumulative integer counters from /proc/vmstat.
func parseCountFields(text string, keys ...string) map[string]uint64 {
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	values := make(map[string]uint64, len(keys))
	malformed := make(map[string]bool, len(keys))
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !wanted[fields[0]] {
			continue
		}
		value, err := strconv.ParseUint(fields[len(fields)-1], 10, 64)
		if len(fields) != 2 || err != nil {
			malformed[fields[0]] = true
			delete(values, fields[0])
			continue
		}
		if malformed[fields[0]] {
			continue
		}
		values[fields[0]] = value
	}
	return values
}

var psiLineRE = regexp.MustCompile(`^(some|full)[ \t]+avg10=([0-9]+(?:\.[0-9]+)?)[ \t]+avg60=([0-9]+(?:\.[0-9]+)?)[ \t]+avg300=([0-9]+(?:\.[0-9]+)?)[ \t]+total=([0-9]+)$`)

// parsePSIResource parses one /proc/pressure/<resource> text. A malformed or
// absent some/full line leaves that stall unavailable while the other line
// keeps its own values.
func parsePSIResource(text string) PSIResource {
	var resource PSIResource
	malformed := make(map[string]bool, 2)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		match := psiLineRE.FindStringSubmatch(line)
		if match == nil {
			// A line that claims a mode but cannot be parsed invalidates it.
			fields := strings.Fields(line)
			if len(fields) > 0 && (fields[0] == "some" || fields[0] == "full") {
				malformed[fields[0]] = true
			}
			continue
		}
		avg10, err10 := strconv.ParseFloat(match[2], 64)
		avg60, err60 := strconv.ParseFloat(match[3], 64)
		avg300, err300 := strconv.ParseFloat(match[4], 64)
		total, errTotal := strconv.ParseUint(match[5], 10, 64)
		if err10 != nil || err60 != nil || err300 != nil || errTotal != nil ||
			avg10 > 100 || avg60 > 100 || avg300 > 100 {
			malformed[match[1]] = true
			continue
		}
		if malformed[match[1]] {
			continue
		}
		stall := PSIStall{
			Available:     true,
			Avg10Percent:  &avg10,
			Avg60Percent:  &avg60,
			Avg300Percent: &avg300,
			TotalUSec:     &total,
		}
		if match[1] == "some" {
			resource.Some = stall
		} else {
			resource.Full = stall
		}
	}
	if malformed["some"] {
		resource.Some = PSIStall{}
	}
	if malformed["full"] {
		resource.Full = PSIStall{}
	}
	return resource
}
