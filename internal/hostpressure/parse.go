package hostpressure

import (
	"encoding/binary"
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

var loadAvgFieldRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// parseLoadAvgText parses the first field of a /proc/loadavg line
// ("load1 load5 load15 runn/total lastpid"). Kernel text is data: the
// first field must be a plain non-negative decimal and the line must
// carry the remaining fields; empty, short, textual, NaN, infinite or
// negative input is unknown.
func parseLoadAvgText(text string) (float64, bool) {
	fields := strings.Fields(text)
	if len(fields) < 4 || !loadAvgFieldRE.MatchString(fields[0]) {
		return 0, false
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value, true
}

// parseLoadAvgRaw parses the raw vm.loadavg sysctl buffer: three int32
// load averages followed by an unused int32, then the fixed-point scale
// at offset 16. A buffer cut short than 20 bytes, or with a zero scale,
// is unknown; the scale is never assumed.
func parseLoadAvgRaw(raw []byte) (float64, bool) {
	if len(raw) < 20 {
		return 0, false
	}
	scale := int32(binary.LittleEndian.Uint32(raw[16:20]))
	if scale == 0 {
		return 0, false
	}
	load := int32(binary.LittleEndian.Uint32(raw[0:4]))
	if load < 0 {
		return 0, false
	}
	return float64(load) / float64(scale), true
}

// parseMemoryPressureRaw parses the raw
// kern.memorystatus_vm_pressure_level sysctl buffer as a little-endian
// integer: 1 is normal, 2 is warn and 4 is critical. Empty or any other
// value is unknown.
func parseMemoryPressureRaw(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var value int64
	for i, b := range raw {
		if i >= 4 {
			break
		}
		value |= int64(b) << (8 * i)
	}
	switch value {
	case 1:
		return "normal", true
	case 2:
		return "warn", true
	case 4:
		return "critical", true
	}
	return "", false
}

// parseMemSizeRaw parses the raw hw.memsize sysctl buffer as a
// little-endian signed integer: the total physical memory in
// bytes. The kernel's buffer is variable length (the trailing
// zero bytes are not always present), so any length from 1 to 8
// bytes is accepted. An empty buffer or a non-positive size is
// unknown.
func parseMemSizeRaw(raw []byte) (int64, bool) {
	if len(raw) == 0 || len(raw) > 8 {
		return 0, false
	}
	var value int64
	for i := 0; i < len(raw); i++ {
		value |= int64(raw[i]) << (8 * i)
	}
	if value <= 0 {
		return 0, false
	}
	return value, true
}

// parseMemoryLevelRaw parses the raw kern.memorystatus_level sysctl
// buffer as a little-endian signed integer: the percentage of the
// total physical memory that is available, from 0 to 100. An empty
// buffer is unknown; the range is checked by the caller.
func parseMemoryLevelRaw(raw []byte) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var value int64
	for i, b := range raw {
		if i >= 8 {
			break
		}
		value |= int64(b) << (8 * i)
	}
	return int(value), true
}
