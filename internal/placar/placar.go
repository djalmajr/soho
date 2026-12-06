// Package placar implements the placar command (SOH-584): one mechanical
// row per slice of the current workspace, read only from the state dir
// files — the dispatch sidecars, the composed briefs and the reports. It
// never reads metrics.jsonl, which exists only with metrics=on.
package placar

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/stats"
	textutil "github.com/djalmajr/soho/internal/text"
)

// CommandContext carries what the CLI hands the command.
type CommandContext struct {
	Config      *core.Config
	Env         platform.Env
	Cwd         string
	FrictionLog string
}

var fromDateRE = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})$`)

// CmdPlacar prints the scoreboard: one Markdown table row per slice (or one
// JSON object with --json), ordered by the Data column and then by the
// slice. --since takes what stats.ParseSinceFlag accepts; --from takes only
// AAAA-MM-DD and is exclusive with --since; a conflict or an invalid value
// exits 2 with the usage message. Both filter on the slice Data. The Fiel,
// Nota and Comentário columns are always empty in this fatia.
func CmdPlacar(args []string, c CommandContext) int {
	var sinceRaw, fromRaw string
	hasSince, hasFrom, asJSON := false, false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--since":
			if i+1 == len(args) {
				die("placar: --since expects a date", c.FrictionLog)
			}
			i++
			sinceRaw, hasSince = args[i], true
		case "--from":
			if i+1 == len(args) {
				die("placar: --from expects a date", c.FrictionLog)
			}
			i++
			fromRaw, hasFrom = args[i], true
		case "--json":
			asJSON = true
		default:
			die("placar: unknown option "+args[i], c.FrictionLog)
		}
	}
	if hasSince && hasFrom {
		die("placar: --since and --from are exclusive", c.FrictionLog)
	}
	// The filter is by the slice Data (AAAA-MM-DD): a bound reduces to its
	// own local date and a row survives when its date is on or after it.
	bound := ""
	if hasSince {
		at, ok := stats.ParseSinceFlag(sinceRaw, platform.Now())
		if !ok {
			die("placar: --since expects "+stats.SinceUsage+" (got '"+sinceRaw+"')", c.FrictionLog)
		}
		bound = at.Format("2006-01-02")
	}
	if hasFrom {
		at, ok := parseFromDate(fromRaw)
		if !ok {
			die("placar: --from expects AAAA-MM-DD (got '"+fromRaw+"')", c.FrictionLog)
		}
		bound = at.Format("2006-01-02")
	}
	sd := core.StateDir(c.Config, c.Env, c.Cwd)
	project := projectName(sd)
	rows := collectSlices(sd, c.Env, c.Cwd)
	for i := range rows {
		rows[i].Project = project
	}
	if bound != "" {
		kept := rows[:0]
		for _, r := range rows {
			if r.Date >= bound {
				kept = append(kept, r)
			}
		}
		rows = kept
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Date != rows[j].Date {
			return rows[i].Date < rows[j].Date
		}
		return textutil.CompareUTF16(rows[i].Slice, rows[j].Slice) < 0
	})
	if asJSON {
		arr := make([]any, 0, len(rows))
		for _, r := range rows {
			arr = append(arr, r.json())
		}
		output(jsonjs.Stringify(arr) + "\n")
		return 0
	}
	output(tableHeader + "\n")
	for _, r := range rows {
		output(r.text() + "\n")
	}
	return 0
}

// parseFromDate reads the only form --from accepts: AAAA-MM-DD, a real
// calendar date in the local zone.
func parseFromDate(value string) (time.Time, bool) {
	m := fromDateRE.FindStringSubmatch(value)
	if m == nil {
		return time.Time{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	at := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.Local)
	if at.Year() != y || int(at.Month()) != mo || at.Day() != d {
		return time.Time{}, false
	}
	return at, true
}

// projectName is the name of the folder of the project root that owns the
// state dir: the directory above the state root, the same derivation the
// metrics export project label uses for its input (internal/metrics/export.go
// defaultProjectLabel), kept here as the readable folder name.
func projectName(sd string) string {
	return filepath.Base(filepath.Dir(filepath.Dir(sd)))
}

func die(msg, logFile string) {
	core.DieFriction(msg, 2, logFile, "placar")
}

func output(s string) {
	_, _ = platform.Stdout.Write([]byte(s))
}
