package queue

import (
	"strconv"
	"strings"
)

// parseProcStat parses one /proc/<pid>/stat line (man 5 proc) into a
// procInfo. After the last ')' the fields are numbered from field 3
// (state), so field n is rest[n-3]: ppid is field 4 (rest[1]), pgrp
// is field 5 (rest[2]), starttime is field 22 (rest[19]) and rss,
// in pages, is field 24 (rest[21]). The process name between the
// first '(' and the last ')' is text of a stranger: it is skipped,
// never kept. A cut line, a non-number, a negative number, or an RSS
// that overflows int64 at pageSize reads as no process.
func parseProcStat(text string, pageSize int) (procInfo, bool) {
	if pageSize <= 0 {
		return procInfo{}, false
	}
	open, close := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if open < 0 || close < open {
		return procInfo{}, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(text[:open]))
	if err != nil || pid <= 0 {
		return procInfo{}, false
	}
	rest := strings.Fields(text[close+1:])
	if len(rest) < 22 {
		return procInfo{}, false
	}
	ppid, err1 := strconv.Atoi(rest[1])
	pgid, err2 := strconv.Atoi(rest[2])
	startTicks, err3 := strconv.ParseUint(rest[19], 10, 64)
	rssPages, err4 := strconv.ParseInt(rest[21], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return procInfo{}, false
	}
	if ppid < 0 || pgid < 0 || rssPages < 0 {
		return procInfo{}, false
	}
	if rssPages > (1<<63-1)/int64(pageSize) {
		return procInfo{}, false
	}
	return procInfo{
		PID:   pid,
		PPID:  ppid,
		PGID:  pgid,
		RSS:   rssPages * int64(pageSize),
		Start: strconv.FormatUint(startTicks, 10),
	}, true
}
