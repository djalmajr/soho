package placar

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// pairRE matches the dispatch pair base: <agent>-<stamp>[-N], the same
// grammar the stats scan uses (internal/stats/stats.go pairRE).
var pairRE = regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(-\d+)?$`)

// stampLayout is the local-time stamp of a dispatch pair file name.
const stampLayout = "20060102T150405"

// roleTokens are the role tokens SliceKey strips from a sidecar agent name.
var roleTokens = map[string]bool{
	"impl": true, "fix": true, "fix2": true, "rev": true, "rev2": true,
	"cirev": true, "scout": true, "chk": true, "point": true, "pt": true,
	"verify": true, "e2e": true, "docs": true, "amend": true,
}

// roundSuffixRE matches the final round-suffix token, -<digits>[letter],
// such as -2 or -2b, that SliceKey strips before the role token.
var roundSuffixRE = regexp.MustCompile(`^\d+[a-zA-Z]?$`)

// fenceOpenRE and fenceCloseRE are the fenced-block grammar the Slice: line
// scan uses, the same one wait.BriefType follows.
var fenceOpenRE = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
var fenceCloseRE = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[ \t\r]*$")

// reviewRoles is the closed review-role list of the scoreboard: a dispatch
// whose sidecar role is one of these feeds the 1ª revisão column.
var reviewRoles = []string{"reviewer", "security-reviewer", "validator"}

// maxFileBytes is the per-file read bound of every placar input (SOH-584
// review F1): a larger file is ignored and the columns that depend on it
// print the placeholder.
const maxFileBytes = 1 << 20

// readFileContained reads one placar input under the review F1 rules: a
// regular file only — os.Lstat, so a symlink at the file is ignored without
// following it — contained in the state dir through the dispatch's own
// containment rule (dispatch.PathWithin, which canonicalizes both sides),
// and at most maxFileBytes. Anything else reads as absent.
func readFileContained(path, sd string) ([]byte, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	if info.Size() > maxFileBytes {
		return nil, false
	}
	if !dispatch.PathWithin(path, sd, platform.Current()) {
		return nil, false
	}
	b, err := os.ReadFile(path)
	if err != nil || int64(len(b)) > maxFileBytes {
		return nil, false
	}
	return b, true
}

// statContained is the stat twin of readFileContained for the report mtime
// scan: the same regular-file and containment rules, no size rule.
func statContained(path, sd string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	if !dispatch.PathWithin(path, sd, platform.Current()) {
		return nil, false
	}
	return info, true
}

// dispatchReportPath is where the dispatch published the report of one
// dispatch: <sd>/reports/<agent>/<base>.md for an ai-jail worker, whose
// report lives in its private report directory (internal/cli/dispatch_jail.go),
// else the flat <sd>/reports/<base>.md. The private path wins only when it
// is a regular file the review F1 rules admit (second review F1).
func dispatchReportPath(sd, agent, base string) string {
	private := filepath.Join(sd, "reports", agent, base+".md")
	if _, ok := statContained(private, sd); ok {
		return private
	}
	return filepath.Join(sd, "reports", base+".md")
}

// realDir reports whether dir is a real directory: never a symlink (os.Lstat
// on the entry itself), which could point the scan outside the state dir.
func realDir(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir()
}

// SliceKey is the slice key of one dispatch (SOH-584 decision 1): when the
// composed brief has a `Slice: <id>` line at column 0, outside a fenced
// block, the key is <id>; otherwise it is the sidecar agent name without the
// final round suffix (-<digits>[letter], such as -2 or -2b) and without the
// last role token (impl, fix, fix2, rev, rev2, cirev, scout, chk, point, pt,
// verify, e2e, docs, amend). An agent name that would empty out keeps itself.
func SliceKey(agent, briefRaw string) string {
	if id := briefSliceID(briefRaw); id != "" {
		return id
	}
	tokens := strings.Split(agent, "-")
	if len(tokens) > 1 && roundSuffixRE.MatchString(tokens[len(tokens)-1]) {
		tokens = tokens[:len(tokens)-1]
	}
	if len(tokens) > 0 && roleTokens[tokens[len(tokens)-1]] {
		tokens = tokens[:len(tokens)-1]
	}
	if len(tokens) == 0 {
		return agent
	}
	return strings.Join(tokens, "-")
}

// briefSliceID returns the value of the first `Slice: <id>` line at column 0
// outside a fenced block; "" when there is none or every such line is empty.
func briefSliceID(brief string) string {
	fence := ""
	for _, raw := range strings.Split(brief, "\n") {
		if fence != "" {
			if close := fenceCloseRE.FindStringSubmatch(raw); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := fenceOpenRE.FindStringSubmatch(raw); open != nil {
			fence = open[1]
			continue
		}
		line := strings.TrimSuffix(raw, "\r")
		if !strings.HasPrefix(line, "Slice:") {
			continue
		}
		if id := strings.TrimSpace(strings.TrimPrefix(line, "Slice:")); id != "" {
			return id
		}
	}
	return ""
}

// dispatchPair is one composed brief and the sidecar and report it names.
type dispatchPair struct {
	agent, ts   string
	suffix      int
	briefPath   string
	reportPath  string
	sidecarPath string
}

// sliceDispatch is one accepted dispatch inside its slice group, with the
// fields the scoreboard columns read.
type sliceDispatch struct {
	agent      string
	ts         string
	suffix     int
	role       string
	kind       string
	model      string
	effort     string
	isEdit     bool
	isReview   bool
	briefBody  string
	reportPath string
}

// sidecarInfo are the sidecar fields the placar reads. A sidecar without
// them stays valid and contributes the empty value; only submission decides
// whether the dispatch counts at all.
type sidecarInfo struct {
	submission, kind, model, effort, role string
}

// collectPairs scans <sd>/briefs the way the stats scan does (state-dir mode
// only): every <agent>-<stamp>[-N].md is a pair whose sidecar is
// <base>.dispatch.json beside it and whose report is <sd>/reports/<base>.md.
func collectPairs(sd string) []dispatchPair {
	dir := filepath.Join(sd, "briefs")
	// The briefs dir itself must be a real directory: a symlink there could
	// point the scan at files outside the state dir (SOH-584 review F1).
	if !realDir(dir) {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := []dispatchPair{}
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		base := strings.TrimSuffix(name, ".md")
		m := pairRE.FindStringSubmatch(base)
		if m == nil {
			continue
		}
		key := m[1] + "\t" + m[2] + "\t" + m[3]
		if seen[key] {
			continue
		}
		seen[key] = true
		n := 1
		if m[3] != "" {
			n, _ = strconv.Atoi(m[3][1:])
		}
		out = append(out, dispatchPair{
			agent:       m[1],
			ts:          m[2],
			suffix:      n,
			briefPath:   filepath.Join(dir, name),
			reportPath:  dispatchReportPath(sd, m[1], base),
			sidecarPath: filepath.Join(dir, base+".dispatch.json"),
		})
	}
	return out
}

// readSidecarFile reads one dispatch sidecar through the review F1 rules
// (regular file, contained, bounded). It is a lenient read otherwise: the
// file must parse as a JSON object, and only submission=="accepted" makes
// the dispatch count; a missing or wrong-typed field stays the empty value.
func readSidecarFile(path, sd string) (sidecarInfo, bool) {
	b, ok := readFileContained(path, sd)
	if !ok {
		return sidecarInfo{}, false
	}
	v, err := jsonjs.Parse(b)
	if err != nil {
		return sidecarInfo{}, false
	}
	o, ok := v.(*jsonjs.Object)
	if !ok {
		return sidecarInfo{}, false
	}
	get := func(k string) string {
		x, _ := o.Get(k)
		s, _ := x.(string)
		return s
	}
	return sidecarInfo{
		submission: get("submission"),
		kind:       get("kind"),
		model:      get("model"),
		effort:     get("effort"),
		role:       get("role"),
	}, true
}

// collectSlices groups the accepted dispatches of the state dir by slice key
// and builds one row per slice that has at least one edit-role dispatch: the
// scoreboard is of implementers, so a scout-only slice stays out. Edit roles
// come from the sidecar role through core.RoleIsEditReadOnly, the read-only,
// nonfatal twin of RoleIsEdit the inspection path uses: it shares the
// built-in word rule and the project/env/existing-skill role files, and
// never materializes a skill bundle or dies on an unavailable custom role.
func collectSlices(sd string, env platform.Env, cwd string) []row {
	groups, order := groupDispatches(sd, env, cwd)
	project := projectName(env, cwd)
	rows := []row{}
	for _, key := range order {
		if r, ok := buildRow(key, groups[key], sd); ok {
			r.Project = project
			rows = append(rows, r)
		}
	}
	return rows
}

// groupDispatches groups the accepted dispatches of the state dir by slice
// key — the one scan shared by the scoreboard command and the release
// reminder (SOH-584 fatia 3), so no other entry point duplicates it. Each
// group comes sorted by (ts, suffix).
func groupDispatches(sd string, env platform.Env, cwd string) (map[string][]sliceDispatch, []string) {
	groups := map[string][]sliceDispatch{}
	order := []string{}
	for _, p := range collectPairs(sd) {
		sc, ok := readSidecarFile(p.sidecarPath, sd)
		if !ok || sc.submission != "accepted" {
			continue
		}
		raw, ok := readFileContained(p.briefPath, sd)
		if !ok {
			continue
		}
		key := SliceKey(p.agent, string(raw))
		d := sliceDispatch{
			agent:      p.agent,
			ts:         p.ts,
			suffix:     p.suffix,
			role:       sc.role,
			kind:       sc.kind,
			model:      sc.model,
			effort:     sc.effort,
			briefBody:  string(raw),
			reportPath: p.reportPath,
		}
		d.isEdit = d.role != "" && core.RoleIsEditReadOnly(d.role, env, cwd)
		d.isReview = roleIs(d.role, reviewRoles)
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], d)
	}
	for _, key := range order {
		dispatches := groups[key]
		sort.SliceStable(dispatches, func(i, j int) bool {
			a, b := dispatches[i], dispatches[j]
			if a.ts != b.ts {
				return a.ts < b.ts
			}
			return a.suffix < b.suffix
		})
	}
	return groups, order
}

// buildRow builds the scoreboard row of one slice group: the row of the
// slice when it has at least one edit-role dispatch, and false when it has
// none (a scout-only slice stays out of the scoreboard).
func buildRow(key string, dispatches []sliceDispatch, sd string) (row, bool) {
	edits := []sliceDispatch{}
	for _, d := range dispatches {
		if d.isEdit {
			edits = append(edits, d)
		}
	}
	if len(edits) == 0 {
		return row{}, false
	}
	r := row{Slice: key, Date: dateOf(dispatches[0].ts), Rounds: len(edits)}
	first := edits[0]
	r.Type = dispatch.BriefType(first.briefBody)
	r.Model = first.model
	r.Harness = harness(first.kind, first.effort)
	if editAt, ok := parseStamp(first.ts); ok {
		if reportM, ok2 := lastReportMtime(edits, sd); ok2 {
			minutes := int((reportM - float64(editAt.UnixNano())/1e6) / 60000)
			r.Minutes = &minutes
		}
	}
	r.Review = firstReviewCounts(dispatches, sd)
	return r, true
}

// SliceLineFor returns the scoreboard text line of the slice the agent's
// last accepted dispatch belongs to (SOH-584 fatia 3), or false when the
// agent has no accepted dispatch or its slice has no edit-role dispatch: the
// release reminder is of implementers. The key comes from the last accepted
// sidecar through SliceKey and its brief; the row comes from the same single
// grouping scan as the scoreboard command. There is no date filter.
func SliceLineFor(sd string, env platform.Env, cwd string, agent string) (string, bool) {
	groups, _ := groupDispatches(sd, env, cwd)
	bestKey := ""
	best := sliceDispatch{}
	found := false
	for key, dispatches := range groups {
		for _, d := range dispatches {
			if d.agent != agent {
				continue
			}
			if !found || d.ts > best.ts || (d.ts == best.ts && d.suffix > best.suffix) {
				bestKey, best, found = key, d, true
			}
		}
	}
	if !found {
		return "", false
	}
	r, ok := buildRow(bestKey, groups[bestKey], sd)
	if !ok {
		return "", false
	}
	r.Project = projectName(env, cwd)
	return r.text(), true
}

func roleIs(role string, roles []string) bool {
	for _, r := range roles {
		if role == r {
			return true
		}
	}
	return false
}

// firstReviewCounts reads the report of the first review-role dispatch by ts:
// its ReviewHeader severity counters, or nil when that report is missing,
// unreadable under the review F1 rules, or carries no review header. Later
// reviews never substitute for it.
func firstReviewCounts(dispatches []sliceDispatch, sd string) *reviewCounts {
	for _, d := range dispatches {
		if !d.isReview {
			continue
		}
		raw, ok := readFileContained(d.reportPath, sd)
		if !ok {
			return nil
		}
		h := reportscan.ReviewHeader(platform.DecodeText(raw))
		if h == nil {
			return nil
		}
		return &reviewCounts{
			P0: int(h.Severity["P0"]),
			P1: int(h.Severity["P1"]),
			P2: int(h.Severity["P2"]),
			P3: int(h.Severity["P3"]),
		}
	}
	return nil
}

// lastReportMtime returns the mtime (in milliseconds) of the newest
// non-empty report among the given dispatches; only reports the review F1
// rules admit (regular file, contained, through statContained) count.
func lastReportMtime(dispatches []sliceDispatch, sd string) (float64, bool) {
	best, found := float64(0), false
	for _, d := range dispatches {
		st, ok := statContained(d.reportPath, sd)
		if !ok || st.Size() == 0 || st.Size() > maxFileBytes {
			continue
		}
		m := float64(st.ModTime().UnixNano()) / 1e6
		if !found || m > best {
			best, found = m, true
		}
	}
	return best, found
}

func parseStamp(ts string) (time.Time, bool) {
	at, err := time.ParseInLocation(stampLayout, ts, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// dateOf projects a pair stamp to its AAAA-MM-DD day; pairRE guarantees the
// stamp shape.
func dateOf(ts string) string {
	return ts[0:4] + "-" + ts[4:6] + "-" + ts[6:8]
}

// harness is the kind with its effort in parentheses when the sidecar
// carries one; an empty kind has no value to print.
func harness(kind, effort string) string {
	if kind == "" {
		return ""
	}
	if effort == "" {
		return kind
	}
	return kind + " (" + effort + ")"
}
