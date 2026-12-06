// Package placar implements the placar command (SOH-584): one mechanical
// row per slice of the current workspace, read only from the state dir
// files — the dispatch sidecars, the composed briefs and the reports. It
// never reads metrics.jsonl, which exists only with metrics=on.
package placar

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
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
//
// --jsonl upserts one record per collected slice in <state
// root>/placar.jsonl (keeping each record's outcome and outcome_ref), prints
// the table on stdout and the written-record count on stderr (SOH-584 fatia
// 2). The outcome subcommand records the post-merge result of one slice:
// placar outcome <slice> merged|reverted|ci-broken|retrabalho [--ref <text>].
func CmdPlacar(args []string, c CommandContext) int {
	if len(args) > 0 && args[0] == "outcome" {
		return cmdOutcome(args[1:], c)
	}
	var sinceRaw, fromRaw string
	hasSince, hasFrom, asJSON, asJSONL := false, false, false, false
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
		case "--jsonl":
			asJSONL = true
		default:
			die("placar: unknown option "+args[i], c.FrictionLog)
		}
	}
	if hasSince && hasFrom {
		die("placar: --since and --from are exclusive", c.FrictionLog)
	}
	if asJSON && asJSONL {
		die("placar: --json and --jsonl are exclusive", c.FrictionLog)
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
	// The state dir resolves read-only, the way friction's log lookup
	// (internal/cli/cli.go) and report (internal/cli/report.go) resolve it:
	// a NOWRITE clone of the environment through core.StateDirPath, which
	// skips the .gitignore append (StateRoot) and never initializes the
	// directory — a missing state dir stays missing and the table prints
	// empty (SOH-584 review F2).
	readEnv := c.Env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	sd := core.StateDirPath(c.Config, readEnv, c.Cwd)
	// The scoreboard file resolves under the same read-only state root; its
	// whole transaction — lock, read, change and rename — runs under the
	// scoreboard lock before any output: a symlink or an over-bound file is
	// an exit-4 refusal without writing (SOH-584 fatia 2 decision 5, review
	// F2).
	jsonlPath := ""
	if asJSONL {
		jsonlPath = filepath.Join(core.StateRootPath(c.Config, readEnv, c.Cwd), jsonlFileName)
	}
	rows := placarRows(c, sd, bound)
	if asJSONL {
		loaded, err := scoreboardTransaction(jsonlPath, func(l *jsonlLoad) error {
			upsertRows(l, rows, platform.Now())
			return nil
		})
		if err != nil {
			dieScoreboardWrite(jsonlPath, err, c.FrictionLog)
		}
		warnInvalidLines(loaded)
		output(tableHeader + "\n")
		for _, r := range rows {
			output(r.text() + "\n")
		}
		_, _ = fmt.Fprintf(platform.Stderr, "placar: wrote %d record(s) to %s\n", len(rows), jsonlPath)
		return 0
	}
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

// placarRows collects the scoreboard rows of the workspace, fills the project
// column, applies the date bound and orders them by Data and then slice.
func placarRows(c CommandContext, sd, bound string) []row {
	rows := collectSlices(sd, c.Env, c.Cwd)
	project := projectName(c.Env, c.Cwd)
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
	return rows
}

// outcomeUsage is the usage line of the outcome subcommand.
const outcomeUsage = "usage: soho placar outcome <slice> merged|reverted|ci-broken|retrabalho [--ref <text>]"

// cmdOutcome records the post-merge outcome of one slice (SOH-584 fatia 2
// decision 4). A record that does not exist yet is created from the current
// collection; a slice the collection does not have exits 3. The vocabulary
// and the --ref bound exit 2. Success is silent.
func cmdOutcome(args []string, c CommandContext) int {
	if len(args) < 2 {
		die(outcomeUsage, c.FrictionLog)
	}
	fatia, outcome := args[0], args[1]
	if !validOutcome(outcome) {
		die("placar outcome: unknown outcome '"+outcome+"' (want merged, reverted, ci-broken or retrabalho)", c.FrictionLog)
	}
	ref := ""
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--ref":
			if i+1 == len(args) {
				die("placar outcome: --ref expects a value", c.FrictionLog)
			}
			i++
			ref = args[i]
		default:
			die(outcomeUsage, c.FrictionLog)
		}
	}
	if len(ref) > maxRefBytes {
		die("placar outcome: --ref is over 200 bytes", c.FrictionLog)
	}
	if strings.ContainsAny(ref, "\n\r") {
		die("placar outcome: --ref must not contain a line break", c.FrictionLog)
	}
	readEnv := c.Env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	path := filepath.Join(core.StateRootPath(c.Config, readEnv, c.Cwd), jsonlFileName)
	now := platform.Now()
	id := recordID{project: projectName(c.Env, c.Cwd), slice: fatia}
	// The whole transaction runs under the scoreboard lock (review F2). The
	// no-slice refusal panics out of fn: the transaction unwinds without
	// writing and the exit stays 3.
	loaded, err := scoreboardTransaction(path, func(l *jsonlLoad) error {
		if !setOutcome(l, id, outcome, ref, now) {
			found := false
			for _, r := range collectSlices(core.StateDirPath(c.Config, readEnv, c.Cwd), c.Env, c.Cwd) {
				if r.Slice == fatia && r.Project == id.project {
					appendRecord(l, r, outcome, ref, now)
					found = true
					break
				}
			}
			if !found {
				dieCode("placar outcome: no slice "+fatia+" in this workspace", 3, c.FrictionLog)
			}
		}
		return nil
	})
	if err != nil {
		dieScoreboardWrite(path, err, c.FrictionLog)
	}
	warnInvalidLines(loaded)
	_, _ = fmt.Fprintf(platform.Stderr, "placar: recorded %s for %s in %s\n", outcome, fatia, path)
	return 0
}

// validOutcome reports whether the outcome is in the closed vocabulary.
func validOutcome(outcome string) bool {
	for _, v := range outcomeVocabulary {
		if outcome == v {
			return true
		}
	}
	return false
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

// projectName is the name of the folder of the Git repository root of the
// command's directory: the project's shared root lookup,
// platform.ProjectRoot (git rev-parse --show-toplevel), which falls back to
// the directory itself outside a repository (SOH-584 review F3). The state
// dir never decides it.
func projectName(env platform.Env, cwd string) string {
	return filepath.Base(platform.ProjectRoot(env, cwd))
}

func die(msg, logFile string) {
	dieCode(msg, 2, logFile)
}

// dieScoreboardWrite turns a scoreboard transaction error into the exit-4
// refusal: the held lock and the over-limit content keep their fixed
// messages, a load refusal its own, and every other failure the
// cannot-write shape (SOH-584 fatia 2 decision 5; review F2, F3).
func dieScoreboardWrite(path string, err error, logFile string) {
	var refusal *scoreboardRefusal
	var over *jsonlOverLimitError
	switch {
	case errors.Is(err, core.ErrWorkerLifecycleBusy):
		dieCode("placar: another placar write holds "+scoreboardLockPath(path)+"; try again", 4, logFile)
	case errors.As(err, &refusal):
		dieCode(refusal.msg, 4, logFile)
	case errors.As(err, &over):
		dieCode(over.Error(), 4, logFile)
	default:
		dieCode("placar: cannot write "+path+": "+err.Error(), 4, logFile)
	}
}

func dieCode(msg string, code int, logFile string) {
	core.DieFriction(msg, code, logFile, "placar")
}

func output(s string) {
	_, _ = platform.Stdout.Write([]byte(s))
}
