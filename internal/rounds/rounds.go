// Package rounds reads the round identity records the dispatch sidecars
// carry (SOH-562 stage a, decision 3): the slice key, the round number, the
// role kind, the session, the worktree and the report path of every
// dispatch of one slice. It is read-only — it lists a slice's rounds from
// the sidecars in a state dir, oldest first — and nothing here refuses or
// guards: the ledger and the dispatch guards build on this list in later
// stages. A sidecar the dispatch wrote before the record existed, one
// belonging to another slice, one that is not a JSON object and one without
// a round number carry no round and are skipped, never an error.
package rounds

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
)

// Round is one dispatch round recorded in a sidecar of the state dir: the
// round number and the slice key the dispatch recorded, whether the brief
// declared the key (false when the dispatch derived it from the task
// lineage), the role kind (author or reviewer), the session identity, the
// declared worktree, the round's report path, the task's stable report, the
// brief digest and the sidecar path the round was read from.
type Round struct {
	Round      int
	SliceKey   string
	Declared   bool
	RoleKind   string
	Session    string
	Worktree   string
	Report     string
	TaskReport string
	BriefSHA   string
	Sidecar    string

	// agent, stamp and suffix are the parsed pieces of the sidecar name,
	// the ordering the list uses; a name without a stamp keeps them empty
	// and sorts after the stamped names.
	agent  string
	stamp  string
	suffix int
}

// sidecarNameRE matches the composed dispatch sidecar name so the rounds
// order by the dispatch stamp in the name: the sidecar's own modification
// time moves with every submission and arrival rewrite of the attempt, the
// name keeps the time the dispatch composed. The pattern is the author
// lookup's (internal/cli/dispatch_author.go).
var sidecarNameRE = regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(?:-(\d+))?\.dispatch\.json$`)

// List returns the rounds of one slice recorded in the sidecars of the
// state dir, oldest first: the stamped names first, oldest dispatch stamp
// first, then the agent name and the name suffix; names without a stamp
// come last, in path order. Only regular '*.dispatch.json' files of the
// state dir's briefs and reports directories that carry the slice key and a
// round number are listed; a missing or unreadable directory lists nothing
// and never errors. The rounds keep their recorded order, so a slice whose
// round rule repeats a number (a brief without a Review: line always
// records round 1) still lists every dispatch, oldest first.
func List(stateDir, sliceKey string) []Round {
	if sliceKey == "" || stateDir == "" {
		return nil
	}
	var rounds []Round
	for _, dir := range []string{filepath.Join(stateDir, "briefs"), filepath.Join(stateDir, "reports")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dispatch.json") {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if rec, ok := readRound(path, sliceKey); ok {
				rounds = append(rounds, rec)
			}
		}
	}
	sort.SliceStable(rounds, func(i, j int) bool { return rounds[i].before(rounds[j]) })
	return rounds
}

// before orders two rounds by the dispatch time the sidecar name records:
// stamped names first by stamp, agent name and suffix, unstamped names last
// in path order.
func (r Round) before(o Round) bool {
	if r.stamp != o.stamp {
		if r.stamp == "" {
			return false
		}
		if o.stamp == "" {
			return true
		}
		return r.stamp < o.stamp
	}
	if r.agent != o.agent {
		return r.agent < o.agent
	}
	if r.suffix != o.suffix {
		return r.suffix < o.suffix
	}
	return r.Sidecar < o.Sidecar
}

// ReadScratchReport is the confined read every sidecar read in this package
// goes through (SOH-803): production keeps core.ReadScratchReport, and the
// read-count proofs swap a counting reader into it. Swapping it changes no
// behaviour — the real reader's bounds, refusals and errors are the ones
// every caller already sees — and the seam is exported because the advisory's
// count proof lives in internal/spawn, which cannot reach a package-private
// var.
var ReadScratchReport = core.ReadScratchReport

// readRound reads one sidecar and keeps it only when it carries the slice
// key and a positive round number; the ordering pieces come from the name.
func readRound(path, sliceKey string) (Round, bool) {
	raw, err := ReadScratchReport(path)
	if err != nil {
		return Round{}, false
	}
	value, err := jsonjs.Parse(raw)
	if err != nil {
		return Round{}, false
	}
	obj, ok := value.(*jsonjs.Object)
	if !ok {
		return Round{}, false
	}
	sliceValue, ok := obj.Get("slice")
	if !ok {
		return Round{}, false
	}
	slice, ok := sliceValue.(*jsonjs.Object)
	if !ok {
		return Round{}, false
	}
	keyValue, ok := slice.Get("key")
	key, isStr := keyValue.(string)
	if !ok || !isStr || key != sliceKey {
		return Round{}, false
	}
	roundValue, ok := obj.Get("round")
	if !ok {
		return Round{}, false
	}
	number, isNum := roundValue.(float64)
	if !isNum || number < 1 || number != float64(int(number)) {
		return Round{}, false
	}
	rec := Round{
		Round:      int(number),
		SliceKey:   key,
		Session:    sidecarString(obj, "session"),
		Worktree:   sidecarString(obj, "worktree"),
		Report:     sidecarString(obj, "report"),
		TaskReport: sidecarString(obj, "task_report"),
		BriefSHA:   sidecarString(obj, "brief_sha256"),
		Sidecar:    path,
	}
	if declaredValue, ok := slice.Get("declared"); ok {
		rec.Declared, _ = declaredValue.(bool)
	}
	rec.RoleKind = sidecarString(obj, "role_kind")
	if m := sidecarNameRE.FindStringSubmatch(filepath.Base(path)); m != nil {
		rec.agent = m[1]
		rec.stamp = m[2]
		if m[3] != "" {
			rec.suffix, _ = strconv.Atoi(m[3])
		}
	}
	return rec, true
}

// sidecarString reads one string field of a sidecar, empty when absent or
// not a string.
func sidecarString(obj *jsonjs.Object, key string) string {
	value, ok := obj.Get(key)
	if !ok {
		return ""
	}
	s, _ := value.(string)
	return s
}
