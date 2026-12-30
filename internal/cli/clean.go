package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/text"
	waitpkg "github.com/djalmajr/soho/internal/wait"
	"github.com/djalmajr/soho/internal/worktask"
)

var cleanDaysPattern = regexp.MustCompile(`^[0-9]+$`)

// cleanBeforeRemoveHook is a nil-by-default test interleaving seam. It runs
// after the roster snapshot and before the compare-and-remove lock.
var cleanBeforeRemoveHook func(string)

func cmdClean(argv []string, ctx *core.Config, env platform.Env, cwd string) {
	days := "7"
	for i := 0; i < len(argv); i++ {
		if argv[i] == "--older-than" {
			if i+1 >= len(argv) {
				core.DieFriction("clean: --older-than expects a value", 2, frictionLogPath, "clean")
			}
			days = argv[i+1]
			i++
		} else {
			core.DieFriction("clean: unknown option "+argv[i], 2, frictionLogPath, "clean")
		}
	}
	sd := core.StateDir(ctx, env, cwd)
	live := liveAgentsFriction(env)
	waitDir := filepath.Join(sd, "wait")
	waitEntries, err := os.ReadDir(waitDir)
	if err != nil {
		core.DieFriction(fmt.Sprintf("clean: could not read %s (%v)", waitDir, err), 4, frictionLogPath, "clean")
	}
	seen := make(map[string]bool)
	keep := ""
	refusal := ""
	refusalCode := 0
	for _, line := range strictCleanRosterRows(sd) {
		if seen[line] {
			continue
		}
		seen[line] = true
		f := strings.Split(line, "\t")
		name, pane := f[0], ""
		if len(f) > 1 {
			pane = f[1]
		}
		if name == "" {
			continue
		}
		alive := false
		for _, agent := range live {
			if strictEqual(field(agent, "name"), name) || strictEqual(field(agent, "pane_id"), pane) {
				alive = true
				break
			}
		}
		if alive {
			continue
		}
		// Retire only the exact row read above, under the roster lock: a row
		// that a concurrent spawn or accept replaced is left alone (SOH-942).
		if cleanBeforeRemoveHook != nil {
			cleanBeforeRemoveHook(line)
		}
		nameInUse := false
		removed, removeErr := core.RosterRemoveAllIf(sd, pane, line, func() (string, int) {
			// The pointer, marker and wait files are keyed by name: while
			// another row holds this name, they belong to that worker.
			nameInUse = cleanNameInUse(sd, name, line)
			if nameInUse {
				return "", 0
			}
			// The report of the open task is read before the pointer is
			// retired, by the same report-ready test soho status uses.
			cleanComplete := false
			if followed := core.FollowReportPointer(sd, name, core.LastReport(sd, name)); followed != "" {
				cleanComplete = waitpkg.ReportReady(sd, name, followed)
			}
			if err := taskreport.RetireTaskReportPointer(sd, name); err != nil {
				// Without the marker, the missing-roster fallback cannot bind
				// a stale report if the pointer write itself fails.
				keep += core.LastReport(sd, name) + "\n"
				_ = os.Remove(core.LastReportPath(sd, name))
				return "clean: could not retire task pointer: " + text.SanitizeCause(err.Error()), 4
			}
			worktask.End(env, tasks.Holder{State: sd, Agent: name}, cleanComplete, worktask.NewFriction(worktask.FrictionPath(sd), "clean"))
			return "", 0
		})
		if removeErr != nil {
			var refused *core.RosterRemoveRefusal
			if errors.As(removeErr, &refused) {
				// One worker's failure keeps its row and does not stop the
				// sweep; the command still ends with the refusal.
				if refusal == "" {
					refusal, refusalCode = refused.Msg, refused.Code
				} else {
					core.Warn(refused.Msg, frictionLogPath, "clean")
				}
				continue
			}
			var conflict *core.RosterConflictError
			if errors.As(removeErr, &conflict) {
				core.Warn(fmt.Sprintf("clean: roster row for '%s' changed or is already gone; leaving its report and wait state in place", name), frictionLogPath, "clean")
				continue
			}
			core.DieFriction(fmt.Sprintf("clean: could not remove the verified roster row of '%s': %s", name, text.SanitizeCause(removeErr.Error())), 4, frictionLogPath, "clean")
		}
		if !removed {
			core.Warn(fmt.Sprintf("clean: roster row for '%s' changed or is already gone; leaving its report and wait state in place", name), frictionLogPath, "clean")
			continue
		}
		if !nameInUse {
			_ = os.Remove(core.LastReportPath(sd, name))
			for _, entry := range waitEntries {
				if strings.HasPrefix(entry.Name(), name+".") {
					_ = os.Remove(filepath.Join(waitDir, entry.Name()))
				}
			}
		}
		fmt.Fprintf(platform.Stdout, "dropped gone agent %s\n", name)
	}
	entries, _ := os.ReadDir(sd)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "last-report-") {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(sd, entry.Name())); err == nil {
			keep += string(raw)
		}
	}
	daysValid := cleanDaysPattern.MatchString(days)
	threshold, parseErr := parseCleanDays(days)
	if parseErr != nil {
		daysValid = false
	}
	removed := 0
	expired := func(info os.FileInfo) bool {
		return daysValid && int64(platform.Now().Sub(info.ModTime())/(24*time.Hour)) > threshold
	}
	for _, dir := range []string{"briefs", "reports"} {
		root := filepath.Join(sd, dir)
		_ = filepath.WalkDir(root, func(file string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				// SOH-838: an evidence folder shares its report's lifetime, so
				// its files are never aged one by one. Without its report it
				// goes when it is old itself. A folder with such a name that
				// wait did not write is like any other: each file by its age.
				owner, evidence := core.ReportEvidenceOwner(entry.Name())
				if dir != "reports" || !evidence || !waitpkg.WroteEvidence(file) {
					return nil
				}
				if owner != "" {
					if _, err := os.Lstat(filepath.Join(filepath.Dir(file), owner)); err == nil || !os.IsNotExist(err) {
						return filepath.SkipDir
					}
				}
				if info, err := entry.Info(); err == nil && expired(info) {
					removed += core.RemoveReportEvidence(file)
				}
				return filepath.SkipDir
			}
			if !entry.Type().IsRegular() || strings.HasSuffix(entry.Name(), ".current.md") {
				return nil
			}
			for _, marker := range []string{".git-checked", ".diff-checked", ".snapshot"} {
				if strings.HasSuffix(file, ".dispatch.json"+marker) {
					if _, err := os.Lstat(strings.TrimSuffix(file, marker)); err == nil || !os.IsNotExist(err) {
						return nil // The marker shares its sidecar's lifetime.
					}
				}
			}
			info, statErr := entry.Info()
			if statErr != nil {
				return nil
			}
			if !expired(info) || strings.Contains(keep, file) {
				return nil
			}
			if os.Remove(file) == nil {
				removed++
				if folder := core.ReportEvidenceName(file); dir == "reports" && strings.HasSuffix(file, ".md") && waitpkg.WroteEvidence(folder) {
					removed += core.RemoveReportEvidence(folder)
				}
				if strings.HasSuffix(file, ".dispatch.json") {
					for _, marker := range []string{".git-checked", ".diff-checked", ".snapshot"} {
						if os.Remove(file+marker) == nil {
							removed++
						}
					}
				}
			}
			return nil
		})
	}
	fmt.Fprintf(platform.Stdout, "removed %d files older than %s days under %s\n", removed, days, sd)
	if refusal != "" {
		core.DieFriction(refusal, refusalCode, frictionLogPath, "clean")
	}
}

func parseCleanDays(value string) (int64, error) {
	if !cleanDaysPattern.MatchString(value) {
		return 0, fmt.Errorf("invalid day count")
	}
	var n int64
	for _, r := range value {
		n = n*10 + int64(r-'0')
		if n > 1<<60 {
			return 0, fmt.Errorf("day count too large")
		}
	}
	return n, nil
}

// cleanNameInUse reports whether a roster row other than gone holds name. The
// caller runs it under the roster lock, right after the removal's own strict
// read; an unreadable roster counts as in use, so nothing is retired.
func cleanNameInUse(sd, name, gone string) bool {
	lines, err := core.StrictRosterLinesDecoded(sd)
	if err != nil {
		return true
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "#") || line == gone {
			continue
		}
		if strings.Split(line, "\t")[0] == name {
			return true
		}
	}
	return false
}

func strictCleanRosterRows(sd string) []string {
	lines, err := core.StrictRosterLinesDecoded(sd)
	if err != nil {
		core.DieFriction(err.Error(), 4, "", "clean")
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}
