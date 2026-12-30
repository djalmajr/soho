//go:build linux

package queue

import (
	"os"
	"strconv"
)

// defaultProcReader reads the process table on Linux from /proc, one
// /proc/<pid>/stat per process: pid, parent, group, start time (field
// 22, in clock ticks since boot) and resident pages (field 24). A
// command line or environment is never read.
func defaultProcReader() procReader {
	return func() ([]procInfo, error) {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		var out []procInfo
		for _, e := range entries {
			if e.IsDir() {
				pid, err := strconv.Atoi(e.Name())
				if err != nil || pid <= 0 {
					continue
				}
				if info, ok := readProcStat(pid); ok {
					out = append(out, info)
				}
			}
		}
		return out, nil
	}
}

func readProcStat(pid int) (procInfo, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procInfo{}, false
	}
	return parseProcStat(string(data), os.Getpagesize())
}
