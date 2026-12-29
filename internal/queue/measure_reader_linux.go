//go:build linux

package queue

import (
	"os"
	"strconv"
	"strings"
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
	text := string(data)
	open, close := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if open < 0 || close < open {
		return procInfo{}, false
	}
	rest := strings.Fields(text[close+1:])
	// rest[0] is field 3 (state); ppid is field 4, pgrp field 5,
	// starttime field 22, rss field 24.
	if len(rest) < 24 {
		return procInfo{}, false
	}
	ppid, err1 := strconv.Atoi(rest[1])
	pgid, err2 := strconv.Atoi(rest[2])
	startTicks, err3 := strconv.ParseUint(rest[19], 10, 64)
	rssPages, err4 := strconv.ParseInt(rest[23], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || rssPages < 0 {
		return procInfo{}, false
	}
	return procInfo{
		PID:   pid,
		PPID:  ppid,
		PGID:  pgid,
		RSS:   rssPages * int64(os.Getpagesize()),
		Start: strconv.FormatUint(startTicks, 10),
	}, true
}
