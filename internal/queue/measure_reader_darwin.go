//go:build darwin

package queue

import (
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// psReadTimeout bounds one `ps` reading.
const psReadTimeout = 2 * time.Second

// buildPsCmd builds the process-table read: /bin/ps in a fixed locale,
// with only its standard streams. The queue slot descriptor (fd 3 in
// the parent) never goes to ps: ExtraFiles stays nil and stdin is the
// child's /dev/null, so a hanging ps keeps no slot alive.
func buildPsCmd(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,pgid=,rss=,lstart=")
	cmd.Env = []string{"LC_ALL=C", "LANG=C"}
	return cmd
}

// defaultProcReader reads the process table on macOS with /bin/ps.
// One broken line invalidates the whole reading: parent links cannot
// be trusted past it. A command line or environment is never read.
func defaultProcReader() procReader {
	return func() ([]procInfo, error) {
		ctx, cancel := context.WithTimeout(context.Background(), psReadTimeout)
		defer cancel()
		cmd := buildPsCmd(ctx)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return nil, err
		}
		return parsePsTable(out.String())
	}
}

func parsePsTable(text string) ([]procInfo, error) {
	var entries []procInfo
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return nil, errBrokenPsLine
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, errBrokenPsLine
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, errBrokenPsLine
		}
		pgid, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, errBrokenPsLine
		}
		rssKiB, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || rssKiB < 0 {
			return nil, errBrokenPsLine
		}
		entries = append(entries, procInfo{
			PID: pid, PPID: ppid, PGID: pgid,
			RSS:   rssKiB * 1024,
			Start: strings.Join(fields[4:], " "),
		})
	}
	return entries, nil
}

var errBrokenPsLine = errorString("queue: broken ps line")

type errorString string

func (e errorString) Error() string { return string(e) }
