package core

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

var shellNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var laneNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
var decimalLaneRE = regexp.MustCompile(`^[0-9]+$`)
var positiveLaneRE = regexp.MustCompile(`^[1-9][0-9]*$`)

var LegacyPresets = map[string]map[string]string{
	"3": {"build": "implementer,designer,tasker", "read": "scouter,researcher,reviewer,security-reviewer,ui-reviewer,inspector"},
	"4": {"build": "implementer,designer,tasker", "explore": "scouter,researcher", "review": "reviewer,security-reviewer,ui-reviewer,inspector"},
}

func ConfigExplicit(ctx *Config, key string, env platform.Env) bool {
	s := CfgSource(ctx, key, env)
	return s == "user" || s == "project" || s == "env" || s == "session"
}
func LanesEnabled(ctx *Config, env platform.Env) bool { return CfgDefault(ctx, "lanes", env) != "off" }
func PanesValue(ctx *Config, env platform.Env) string {
	p := CfgDefault(ctx, "panes", env)
	if p == "2" || p == "3" || p == "4" {
		return p
	}
	return "4"
}
func PaneMode(ctx *Config, env platform.Env) string {
	if Cfg(ctx, "pane_mode", "strict", env) == "flex" {
		return "flex"
	}
	return "strict"
}
func FlexExtra(ctx *Config, env platform.Env) int {
	v := Cfg(ctx, "flex_extra", "1", env)
	if !decimalLaneRE.MatchString(v) {
		return 1
	}
	n, e := strconv.Atoi(v)
	if e != nil {
		return 1
	}
	return n
}
func LaneKey(name, attr string) string {
	return "lane_" + strings.ReplaceAll(name, "-", "_") + "_" + attr
}

func laneRolesName(key, prefix, suffix string) (string, bool) {
	if len(key) < len(prefix)+len(suffix) || !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) {
		return "", false
	}
	return key[len(prefix) : len(key)-len(suffix)], true
}

// laneEnvName extracts the lane name from a SOHO_LANE_<n>_ROLES
// environment variable name; "" when k is not one.
func laneEnvName(k string) string {
	if name, ok := laneRolesName(k, "SOHO_LANE_", "_ROLES"); ok {
		return name
	}
	return ""
}

func PresetLaneNamesFor(p, mode string) []string {
	return []string{"build", "review"}
}
func PresetLaneNames(ctx *Config, env platform.Env) []string {
	return PresetLaneNamesFor(PanesValue(ctx, env), PaneMode(ctx, env))
}
func PresetLaneCount(p, mode string) int { return len(PresetLaneNamesFor(p, mode)) }
func PresetLaneRoles(lane, p, mode string) string {
	switch lane {
	case "build":
		return "implementer,scouter"
	case "review":
		return "reviewer,inspector"
	}
	return ""
}

// PresetLaneCapacity gives the two shipped lanes panes-1 builder slots and one
// reviewer slot at every supported pane count and mode, so the smallest
// preset still admits a reviewer. The planner is the calling orchestrator:
// it has no lane and no capacity.
func PresetLaneCapacity(lane, p, mode string) int {
	switch lane {
	case "build":
		switch p {
		case "4":
			return 3
		case "3":
			return 2
		default:
			return 1
		}
	case "review":
		return 1
	}
	return 0
}
func PresetRolesFlat(p, mode string) string {
	vals := []string{}
	for _, lane := range PresetLaneNamesFor(p, mode) {
		if roles := PresetLaneRoles(lane, p, mode); roles != "" {
			vals = append(vals, roles)
		}
	}
	return strings.Join(vals, ",")
}
func LegacyPresetSignature(p string) string {
	m := LegacyPresets[p]
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	textutil.SortUTF16(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+m[k])
	}
	return strings.Join(lines, "\n")
}

// legacyPresetShapes are the lane role lists that earlier soho versions wrote
// as the panes preset. Older shapes retain their mode restriction. The last
// two entries match the immediate predecessor: its full three-lane preset (any
// pane count and mode, including panes=2 flex) and its panes=2 strict shape,
// which had no reviewer lane. The predecessor shipped its groups under the
// plural names builders/reviewers/planners; the repair moves their group keys
// onto the shipped build/review lanes.
type legacyPresetShape struct {
	mode  string // Empty permits either destination mode.
	lanes map[string]string
}

var legacyPresetShapes = []legacyPresetShape{
	{"strict", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,documenter", "review": "reviewer,security-reviewer,ui-reviewer,inspector"}},
	{"strict", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,documenter"}},
	{"flex", map[string]string{"build": "implementer,designer,tasker,scouter,researcher", "review": "reviewer,security-reviewer,ui-reviewer,inspector", "docs": "documenter"}},
	{"strict", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,documenter,tester", "review": "reviewer,security-reviewer,ui-reviewer,inspector,validator"}},
	{"flex", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,tester", "review": "reviewer,security-reviewer,ui-reviewer,inspector,validator", "docs": "documenter"}},
	{"", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,documenter,tester"}},
	{"", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,documenter,tester", "critical": "critical-implementer", "review": "reviewer,security-reviewer,ui-reviewer,inspector,validator"}},
	{"", map[string]string{"build": "implementer,designer,tasker,scouter,researcher,tester", "critical": "critical-implementer", "review": "reviewer,security-reviewer,ui-reviewer,inspector,validator", "docs": "documenter"}},
	{"", map[string]string{"builders": "implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter", "reviewers": "reviewer,security-reviewer,ui-reviewer,inspector,validator", "planners": "planner,sub-orchestrator,job-orchestrator"}},
	{"", map[string]string{"builders": "implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter", "planners": "planner,sub-orchestrator,job-orchestrator"}},
}

func legacyPresetSignature(s legacyPresetShape) string {
	lines := make([]string, 0, len(s.lanes))
	for k, v := range s.lanes {
		lines = append(lines, k+"="+v)
	}
	textutil.SortUTF16(lines)
	return strings.Join(lines, "\n")
}

// IsLegacyPresetSignature reports whether sig — in the FileLaneSignature
// format — is a preset an earlier soho version wrote.
func IsLegacyPresetSignature(sig, mode string) bool {
	if sig == "" {
		return false
	}
	for _, s := range legacyPresetShapes {
		if (s.mode == "" || s.mode == mode) && legacyPresetSignature(s) == sig {
			return true
		}
	}
	return false
}

// LaneUsable reports whether a worker can open in the lane: the team has the
// lane, with room for at least one. Capacity alone does not say it: a custom
// lane defaults to 1, and an explicit lane.<name>.panes answers for a lane the
// team does not have.
func LaneUsable(ctx *Config, lane string, env platform.Env) bool {
	for _, name := range LaneNames(ctx, env) {
		if name == lane {
			return LaneCapacity(ctx, lane, env) > 0
		}
	}
	return false
}

func CustomLanesPresent(ctx *Config, env platform.Env) bool {
	for _, k := range ctx.Order {
		if _, ok := laneRolesName(k, "lane_", "_roles"); ok && Cfg(ctx, k, "", env) != "" {
			return true
		}
	}
	for k, v := range env {
		if shellNameRE.MatchString(k) && v != "" {
			if laneEnvName(k) != "" {
				return true
			}
		}
	}
	return false
}
func LaneNames(ctx *Config, env platform.Env) []string {
	if !CustomLanesPresent(ctx, env) {
		return PresetLaneNames(ctx, env)
	}
	names := map[string]bool{}
	for _, k := range ctx.Order {
		n, ok := laneRolesName(k, "lane_", "_roles")
		if !ok {
			continue
		}
		if n != "" && Cfg(ctx, LaneKey(n, "roles"), "", env) != "" {
			names[n] = true
		}
	}
	for k, v := range env {
		if !shellNameRE.MatchString(k) || v == "" {
			continue
		}
		n := strings.ToLower(laneEnvName(k))
		if n != "" && Cfg(ctx, LaneKey(n, "roles"), "", env) != "" {
			names[n] = true
		}
	}
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	textutil.SortUTF16(out)
	return out
}
func LaneCount(ctx *Config, env platform.Env) int { return len(LaneNames(ctx, env)) }
func LaneRolesCSV(ctx *Config, lane string, env platform.Env) string {
	if CustomLanesPresent(ctx, env) {
		return Cfg(ctx, LaneKey(lane, "roles"), "", env)
	}
	return PresetLaneRoles(lane, PanesValue(ctx, env), PaneMode(ctx, env))
}
func LaneCapacity(ctx *Config, lane string, env platform.Env) int {
	v := Cfg(ctx, LaneKey(lane, "panes"), "", env)
	if positiveLaneRE.MatchString(v) {
		if n, e := strconv.Atoi(v); e == nil {
			return n
		}
	}
	if !CustomLanesPresent(ctx, env) {
		return PresetLaneCapacity(lane, PanesValue(ctx, env), PaneMode(ctx, env))
	}
	return 1
}

// LaneOnDemand identifies a nonempty lane reserved for orchestration roles.
func LaneOnDemand(ctx *Config, lane string, env platform.Env) bool {
	roles := SplitRoles(LaneRolesCSV(ctx, lane, env))
	for _, role := range roles {
		switch role {
		case "planner", "sub-orchestrator", "job-orchestrator":
		default:
			return false
		}
	}
	return len(roles) != 0
}

func AlwaysOpenLaneCapacitySum(ctx *Config, env platform.Env) int {
	n := 0
	for _, lane := range LaneNames(ctx, env) {
		if !LaneOnDemand(ctx, lane, env) {
			n += LaneCapacity(ctx, lane, env)
		}
	}
	return n
}

func LaneCapacitySum(ctx *Config, env platform.Env) int {
	n := 0
	for _, lane := range LaneNames(ctx, env) {
		n += LaneCapacity(ctx, lane, env)
	}
	return n
}
func EffectiveLaneSignature(ctx *Config, env platform.Env) string {
	vals := map[string]string{}
	for _, k := range ctx.Order {
		if !strings.HasPrefix(k, "lane_") || !strings.HasSuffix(k, "_roles") {
			continue
		}
		n := strings.TrimSuffix(strings.TrimPrefix(k, "lane_"), "_roles")
		if n != "" {
			if v := Cfg(ctx, k, "", env); v != "" {
				vals[n] = v
			}
		}
	}
	for k, v := range env {
		if !shellNameRE.MatchString(k) || v == "" {
			continue
		}
		n := strings.ToLower(laneEnvName(k))
		if n != "" {
			if x := Cfg(ctx, LaneKey(n, "roles"), "", env); x != "" {
				vals[n] = x
			}
		}
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	textutil.SortUTF16(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals[k])
	}
	return strings.Join(lines, "\n")
}

func CfgLayerRank(ctx *Config, key string, env platform.Env) int {
	switch CfgSource(ctx, key, env) {
	case "env":
		return 4
	case "session":
		return 3
	case "project":
		return 2
	case "user":
		return 1
	}
	return 0
}
func LaneKindLayer(ctx *Config, lane string, env platform.Env) int {
	key := LaneKey(lane, "kind")
	if Cfg(ctx, key, "", env) == "" {
		return -1
	}
	return CfgLayerRank(ctx, key, env)
}

// LaneAttr returns a configured value. Migration may supply a rank to
// retain its historical rule when deciding what to copy into a lane.
func LaneAttr(ctx *Config, lane, attr string, kindLayer *int, env platform.Env) string {
	key := LaneKey(lane, attr)
	if kindLayer != nil && (attr == "model" || attr == "effort") && CfgLayerRank(ctx, key, env) < *kindLayer {
		return ""
	}
	return Cfg(ctx, key, "", env)
}

func SpawnKindLayer(ctx *Config, role, lane string, kindFlagSet bool, env platform.Env) int {
	if kindFlagSet {
		return 5
	}
	if lane != "" && Cfg(ctx, LaneKey(lane, "kind"), "", env) != "" {
		return CfgLayerRank(ctx, LaneKey(lane, "kind"), env)
	}
	key := "role_" + strings.ReplaceAll(role, "-", "_") + "_kind"
	if Cfg(ctx, key, "", env) != "" {
		return CfgLayerRank(ctx, key, env)
	}
	return 0
}
func SplitRoles(csv string) []string {
	return strings.FieldsFunc(csv, func(r rune) bool { return r == ',' || isJSWhitespace(r) })
}
func LaneOfRole(ctx *Config, role string, env platform.Env) string {
	for _, lane := range LaneNames(ctx, env) {
		for _, r := range SplitRoles(LaneRolesCSV(ctx, lane, env)) {
			if r == role {
				return lane
			}
		}
	}
	return ""
}

// RoleAdmitted reports whether the current effective lanes admit role: the
// role is listed by at least one lane the team has, reading the current
// config layers so project and session overrides decide. With lanes=off
// every role is admitted: this compatibility slice keeps the installed
// behavior there. A roster row whose role is admitted by no lane stays in
// the roster for deliberate cleanup and migration, but status and
// lane-capacity accounting neither show it nor charge it against a lane
// (SOH-559); the row's recorded lane column cannot keep it visible on its
// own. RosterRoleAdmitted is this check for a roster row's recorded role:
// it resolves a retired alias through the launch precedence first.
func RoleAdmitted(ctx *Config, role string, env platform.Env) bool {
	if !LanesEnabled(ctx, env) {
		return true
	}
	return role != "" && LaneOfRole(ctx, role, env) != ""
}

// RosterRoleAdmitted reports whether a roster row's recorded role sits in the
// active lanes. A retired alias resolves first under the launch precedence
// (ResolveLegacyRoleName), so an eligible historic alias counts as its active
// canonical lane without rewriting the row, while an explicit legacy role or
// a user role file keeps the recorded name, and a retired name pinned by a
// role.<name>.* setting stays unresolved and admitted by no lane. With
// lanes=off every role is admitted, exactly as RoleAdmitted.
func RosterRoleAdmitted(ctx *Config, env platform.Env, cwd, role string) bool {
	if !LanesEnabled(ctx, env) {
		return true
	}
	return role != "" && RosterRoleLane(ctx, env, cwd, role) != ""
}

// RosterRoleLane is the effective lane a roster row's role sits in under the
// RosterRoleAdmitted rules, "" when it sits in no lane.
func RosterRoleLane(ctx *Config, env platform.Env, cwd, role string) string {
	return LaneOfRole(ctx, ResolveLegacyRoleName(ctx, env, cwd, role).Role, env)
}

// RosterRowLane is the one lane-membership decision over a roster row: status
// listings, lane-capacity accounting and reuse selection all read the row's
// lane through it, so a row cannot show up in one group and be charged to
// another. With lanes on the row's lane follows its role: the recorded lane
// column, stale, missing or in a former spelling, can neither add membership
// nor deny it. With lanes off the recorded column decides as installed (the
// legacy preset spellings re-read through RosterLaneName, with the
// worker-name fallback for a row without the column). fields are the row's
// fields split on tabs.
func RosterRowLane(ctx *Config, env platform.Env, cwd string, fields []string) string {
	name, role, recorded := "", "", ""
	if len(fields) > 0 {
		name = fields[0]
	}
	if len(fields) > 3 {
		role = fields[3]
	}
	if len(fields) > 11 {
		recorded = fields[11]
	}
	if !LanesEnabled(ctx, env) {
		if lane := RosterLaneName(recorded, !CustomLanesPresent(ctx, env)); lane != "" {
			return lane
		}
		return name
	}
	return RosterRoleLane(ctx, env, cwd, role)
}

// StatusLane is the lane annotation of a roster row for the status and wait
// lines: the row's effective lane with lanes on ("" when its role sits in no
// lane), and with lanes off exactly the recorded column the line always
// printed, falling back to the role's lane only when the row has no column.
func StatusLane(ctx *Config, env platform.Env, cwd, role, recorded string) string {
	if !LanesEnabled(ctx, env) {
		if recorded != "" {
			return recorded
		}
		return LaneOfRole(ctx, role, env)
	}
	return RosterRoleLane(ctx, env, cwd, role)
}

// RosterLaneName interprets an existing roster column in the current layout.
// Under the preset, rows recorded under earlier group names project onto the
// shipped lanes: critical and the predecessor's builders name the build lane,
// and the predecessor's reviewers names the review lane. Custom groups retain
// their configured names and stored membership.
func RosterLaneName(recorded string, preset bool) string {
	if preset {
		switch recorded {
		case "critical", "builders":
			return "build"
		case "reviewers":
			return "review"
		}
	}
	return recorded
}

// LaneWorkers lists the roster rows whose lane, as RosterRowLane decides it,
// is the given one: with lanes on a row sits in its role's effective lane
// whatever its recorded column says, and a role admitted by no lane sits in
// none (SOH-559); with lanes off the recorded column decides as installed.
// cwd resolves a recorded retired alias through the launch precedence.
func LaneWorkers(sd, lane string, ctx *Config, env platform.Env, cwd string) []string {
	out := []string{}
	for _, line := range RosterRows(sd) {
		if line == "" {
			continue
		}
		if RosterRowLane(ctx, env, cwd, strings.Split(line, "\t")) == lane {
			out = append(out, line)
		}
	}
	return out
}

type LaneDecision struct {
	Decision, Name, State, Cause string
	Gone                         []string
	GoneRows                     []string
	Capacity, N                  int
	Occupants                    []string
	Candidate                    string
}

func LaneDecide(ctx *Config, lane, role string, env platform.Env, cwd string, reuseOn bool) LaneDecision {
	return LaneDecideAt(ctx, lane, role, env, StateDir(ctx, env, cwd), cwd, reuseOn)
}

// LaneDecideAt observes the supplied state directory without initializing it.
func LaneDecideAt(ctx *Config, lane, role string, env platform.Env, sd, cwd string, reuseOn bool) LaneDecision {
	cap := LaneCapacity(ctx, lane, env)
	var rows []string
	if sd != "" {
		rows = LaneWorkers(sd, lane, ctx, env, cwd)
	}
	d := LaneDecision{Capacity: cap, Gone: []string{}, Occupants: []string{}}
	unavailableName, unavailableCause := "", ""
	firstLocked := ""
	locked := 0
	svc := backend.New(env)
	for _, line := range rows {
		f := strings.Split(line, "\t")
		nm := ""
		if len(f) > 0 {
			nm = f[0]
		}
		st := svc.Runtime.Get(nil, transport.Target{ID: nm}, transport.Call{})
		state := st.Value.State
		if state == "gone" {
			d.Gone = append(d.Gone, nm)
			d.GoneRows = append(d.GoneRows, line)
			continue
		}
		d.Occupants = append(d.Occupants, nm)
		if state == "unavailable" {
			if unavailableName == "" {
				unavailableName, unavailableCause = nm, st.Err.Message
			}
			continue
		}
		if state == "idle" || state == "done" {
			rep := LastReport(sd, nm)
			if rep != "" {
				info, e := os.Stat(rep)
				if e != nil || info.Size() == 0 {
					if d.Name == "" {
						d.Name = nm
						d.State = "pending-report"
					}
					continue
				}
			}
			cur, hist := "", ""
			if len(f) > 3 {
				cur = f[3]
			}
			if len(f) >= 11 {
				hist = f[10]
			}
			if IsReviewRole(role) && (RoleIsEdit(cur, env, cwd) || HistoryHasEdit(hist, env, cwd)) {
				if firstLocked == "" {
					firstLocked = nm
				}
				locked++
				continue
			}
			if d.Candidate == "" {
				d.Candidate = nm
			}
			continue
		}
		if d.Name == "" {
			d.Name = nm
			d.State = state
			if d.State == "" {
				d.State = "unknown"
			}
		}
	}
	d.N = len(d.Occupants)
	if len(rows) == 0 {
		d.Decision = "absent"
		d.Name = ""
		d.State = ""
		return d
	}
	if d.Candidate != "" && reuseOn {
		d.Decision = "reuse"
		d.Name = d.Candidate
		d.State = ""
		return d
	}
	if unavailableName != "" {
		d.Decision = "unavailable"
		d.Name = unavailableName
		d.Cause = unavailableCause
		d.State = ""
		return d
	}
	if d.N < cap {
		d.Decision = "open"
		d.Name = ""
		d.State = ""
		return d
	}
	if locked > 0 && locked == d.N {
		d.Decision = "locked"
		d.Name = firstLocked
		d.State = ""
		return d
	}
	d.Decision = "busy"
	return d
}

type LaneSpec struct{ Name, Kind, Model, Effort string }

func SetupLaneSpec(spec string) (LaneSpec, error) {
	return setupAssignmentSpec(spec, "lane")
}

func SetupRoleSpec(spec string) (LaneSpec, error) {
	return setupAssignmentSpec(spec, "role")
}

func setupAssignmentSpec(spec, scope string) (LaneSpec, error) {
	i := strings.IndexByte(spec, '=')
	if i < 0 {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: "setup: --" + scope + " expects name=kind[:model[:effort]]"}
	}
	name := spec[:i]
	if !laneNameRE.MatchString(name) {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: invalid %s name '%s'", scope, textutil.QuoteControls(name))}
	}
	rest := strings.SplitN(spec[i+1:], "\n", 2)[0]
	parts := strings.Split(rest, ":")
	kind, model, effort := "", "", ""
	if len(parts) > 0 {
		kind = parts[0]
	}
	if len(parts) > 1 {
		model = parts[1]
	}
	if len(parts) > 2 {
		effort = parts[2]
	}
	extra := ""
	if len(parts) > 3 {
		extra = strings.TrimRight(strings.Join(parts[3:], ":"), ":")
	}
	if extra != "" {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: --%s '%s' has too many ':' fields", scope, textutil.QuoteControls(spec))}
	}
	if kind == "" {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: --%s '%s' needs a kind", scope, textutil.QuoteControls(spec))}
	}
	if retired := agentexec.RetiredKind(kind); retired != "" {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: --%s '%s': %s", scope, textutil.QuoteControls(spec), agentexec.RetiredMessage(retired))}
	}
	if !contains(KnownKinds, kind) {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: unknown kind '%s'", textutil.QuoteControls(kind))}
	}
	if effort != "" && !contains(EffortLadder, effort) {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: fmt.Sprintf("setup: invalid effort '%s'", textutil.QuoteControls(effort))}
	}
	if strings.Contains(kind+model+effort, "#") {
		return LaneSpec{}, &platform.ExitError{Code: 2, Msg: "setup: --" + scope + " value cannot contain #"}
	}
	return LaneSpec{name, kind, model, effort}, nil
}

func MaxWorkers(ctx *Config, env platform.Env) string {
	if LanesEnabled(ctx, env) && !ConfigExplicit(ctx, "max_workers", env) {
		n := LaneCapacitySum(ctx, env)
		if PaneMode(ctx, env) == "flex" {
			n += FlexExtra(ctx, env)
		}
		return strconv.Itoa(n)
	}
	v := Cfg(ctx, "max_workers", "3", env)
	if !decimalLaneRE.MatchString(v) {
		return "3"
	}
	return v
}
func liveAgentsByName(env platform.Env) []any {
	svc := backend.New(env)
	// LiveWorkerNames and the burst scan still read the list as field
	// objects: rebuild them from the transport terminals with the field
	// names those reads take.
	live := svc.Runtime.List(nil, transport.Scope{}, transport.Call{}).Value
	rows := make([]any, 0, len(live))
	for _, a := range live {
		rows = append(rows, jsonjs.O("name", a.Name, "pane_id", a.PaneID, "agent_status", a.State))
	}
	return rows
}
func agentField(a any, key string) string {
	if o, ok := a.(*jsonjs.Object); ok {
		v, _ := o.Get(key)
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// LiveWorkerNames lists the roster rows whose name is live in its recorded
// pane. A row whose role sits outside every active lane takes no workspace
// worker slot (SOH-559): it is not listed, and the workspace capacity check
// that reads this never charges it.
func LiveWorkerNames(sd string, ctx *Config, env platform.Env, cwd string) []string {
	agents := liveAgentsByName(env)
	out := []string{}
	seen := map[string]bool{}
	for _, line := range RosterRows(sd) {
		f := strings.Split(line, "\t")
		name := ""
		pane := ""
		role := ""
		if len(f) > 0 {
			name = f[0]
		}
		if len(f) > 1 {
			pane = f[1]
		}
		if len(f) > 3 {
			role = f[3]
		}
		if name == "" || seen[name] || !RosterRoleAdmitted(ctx, env, cwd, role) {
			continue
		}
		for _, a := range agents {
			if agentField(a, "name") == name && (pane == "" || agentField(a, "pane_id") == pane) {
				seen[name] = true
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// LiveBurstWorkers lists the live burst rows; like LiveWorkerNames a row whose
// role sits outside every active lane holds no slot (SOH-559).
func LiveBurstWorkers(sd string, ctx *Config, env platform.Env, cwd string) []string {
	agents := liveAgentsByName(env)
	out := []string{}
	seen := map[string]bool{}
	for _, line := range RosterRows(sd) {
		f := strings.Split(line, "\t")
		name, pane, marker, role := "", "", "", ""
		if len(f) > 0 {
			name = f[0]
		}
		if len(f) > 1 {
			pane = f[1]
		}
		if len(f) > 3 {
			role = f[3]
		}
		if len(f) > 12 {
			marker = f[12]
		}
		if name == "" || marker != "burst" || seen[name] || !RosterRoleAdmitted(ctx, env, cwd, role) {
			continue
		}
		for _, a := range agents {
			if agentField(a, "name") == name && (pane == "" || agentField(a, "pane_id") == pane) {
				seen[name] = true
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// WorkerCapacity uses the enforcement path's caller-adjusted count. Unlimited
// capacity returns before listing; caller resolution is needed only at the cap.
// Native list failure policy is unchanged, including HC's zero-count limitation.
type WorkerCapacity struct {
	Limit string
	Count int
	Full  bool
	Names []string
}

func CurrentWorkerCapacity(ctx *Config, env platform.Env, cwd string) WorkerCapacity {
	limit := MaxWorkers(ctx, env)
	cap, _ := strconv.Atoi(limit)
	if cap <= 0 {
		return WorkerCapacity{Limit: limit}
	}
	return workerCapacity(limit, cap, ctx, env, cwd, StateDir(ctx, env, cwd))
}

// WorkerCapacityAt observes the caller-adjusted cap using a resolved state
// directory; cwd resolves a recorded retired alias for the membership check.
func WorkerCapacityAt(ctx *Config, env platform.Env, cwd, sd string, gone ...string) WorkerCapacity {
	limit := MaxWorkers(ctx, env)
	cap, _ := strconv.Atoi(limit)
	return workerCapacity(limit, cap, ctx, env, cwd, sd, gone...)
}

func workerCapacity(limit string, cap int, ctx *Config, env platform.Env, cwd, sd string, gone ...string) WorkerCapacity {
	result := WorkerCapacity{Limit: limit}
	if cap <= 0 || sd == "" {
		return result
	}
	names := LiveWorkerNames(sd, ctx, env, cwd)
	names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(gone, name) })
	result.Count, result.Names = len(names), names
	if len(names) < cap {
		return result
	}
	// The calling agent does not count against its own cap: a promoted
	// sub-orchestrator keeps its roster row until it is demoted, and a worker
	// that calls spawn from its own pane is itself. The other live workers —
	// including other genuine sub-orchestrators — still count.
	svc := backend.New(env)
	caller := ""
	if svc.Runtime.Caller().PaneID != "" {
		caller = svc.Terminal.CallerAgentName(nil, transport.Call{}).Value
	}
	if caller != "" {
		kept := make([]string, 0, len(names))
		for _, n := range names {
			if n != caller {
				kept = append(kept, n)
			}
		}
		names = kept
	}
	result.Count, result.Names, result.Full = len(names), names, len(names) >= cap
	return result
}

func EnforceWorkerCap(ctx *Config, env platform.Env, cwd string) {
	CurrentWorkerCapacity(ctx, env, cwd).Enforce()
}

func (capacity WorkerCapacity) Enforce() {
	if !capacity.Full {
		return
	}
	platform.DieFriction(fmt.Sprintf("max_workers=%s reached (%d live: %s). Release a finished worker (release <name> --close), let spawn reuse a compatible idle worker (reuse_workers=on / --reuse), or raise max_workers.", capacity.Limit, capacity.Count, strings.Join(capacity.Names, " ")), 8)
}

func FileLaneSignature(file string) string {
	pairs, _ := ReadConfigFilePairs(file)
	lines := []string{}
	for _, pair := range pairs {
		if lane, ok := laneRolesName(pair.Key, "lane_", "_roles"); ok && lane != "" {
			lines = append(lines, lane+"="+pair.Value)
		}
	}
	textutil.SortUTF16(lines)
	return strings.Join(lines, "\n")
}
func PresetSignature(p, mode string) string {
	vals := []string{}
	for _, lane := range PresetLaneNamesFor(p, mode) {
		vals = append(vals, lane+"="+PresetLaneRoles(lane, p, mode))
	}
	textutil.SortUTF16(vals)
	return strings.Join(vals, "\n")
}
func FileLanedRoles(file string) string {
	sig := FileLaneSignature(file)
	if sig == "" {
		return ""
	}
	out := []string{}
	for _, line := range strings.Split(sig, "\n") {
		i := strings.IndexByte(line, '=')
		if i >= 0 {
			out = append(out, line[i+1:])
		}
	}
	return strings.Join(out, ",")
}
func FileLaneCount(file string) int {
	sig := FileLaneSignature(file)
	if sig == "" {
		return 0
	}
	return len(strings.Split(sig, "\n"))
}

type DropLegacyOptions struct {
	DropKind, DropModel []string
	DropLanes           bool
}

func ConfigDropLegacy(file string, opts DropLegacyOptions) error {
	raw, err := platform.ReadTextFile(file)
	if err != nil {
		return &platform.ExitError{Code: 4, Msg: fmt.Sprintf("could not rewrite %s (file left untouched)", file)}
	}
	if err := platform.AtomicWrite(file, configDropLegacyText(raw, opts)); err != nil {
		return &platform.ExitError{Code: 4, Msg: fmt.Sprintf("could not rewrite %s (file left untouched)", file)}
	}
	return nil
}

func configDropLegacyText(raw string, opts DropLegacyOptions) string {
	kinds, models := map[string]bool{}, map[string]bool{}
	for _, v := range opts.DropKind {
		kinds[v] = true
	}
	for _, v := range opts.DropModel {
		models[v] = true
	}
	out := []string{}
	for _, line := range splitLines(raw) {
		body, _ := splitTrailingComment(line)
		s := trimJSWhitespace(body)
		if s == "" || strings.HasPrefix(s, "#") {
			out = append(out, line)
			continue
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			out = append(out, line)
			continue
		}
		key := trimJSWhitespace(s[:eq])
		drop := strings.HasPrefix(key, "role.planner.")
		if strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".kind") {
			drop = drop || kinds[strings.TrimSuffix(strings.TrimPrefix(key, "role."), ".kind")]
		} else if strings.HasPrefix(key, "role.") && strings.HasSuffix(key, ".model") {
			drop = drop || models[strings.TrimSuffix(strings.TrimPrefix(key, "role."), ".model")]
		}
		if opts.DropLanes && laneRolesRE.MatchString(key) {
			drop = true
		}
		if !drop {
			out = append(out, line)
		}
	}
	if len(out) > 0 {
		return strings.Join(out, "\n") + "\n"
	}
	return ""
}
func FileRoleResolved(file, role, attr string, env platform.Env, cwd string) string {
	v := FileKeyValue(file, "role."+role+"."+attr)
	if v == "" {
		if f := RoleFile(role, env, cwd); f != "" {
			v = FmGet(f, attr)
		}
	}
	return v
}

type laneMigration struct{ DropKind, DropModel, Lines []string }

func MigrateLaneAttr(file, lane, rolesCSV, attr string, acc *laneMigration, env platform.Env, cwd, through string, decided, explicitKind, preserveBuilders bool) {
	ctx := LoadConfigThrough(env, cwd, through)
	key := "lane." + lane + "." + attr
	kindLayer := LaneKindLayer(&ctx, lane, env)
	destinationRank := 2
	switch through {
	case "user":
		destinationRank = 1
	case "session":
		destinationRank = 3
	}
	localValue := func(key string) string {
		pairs, _ := ReadConfigFilePairs(file)
		for _, pair := range pairs {
			if pair.Key == NormalizeKey(key) {
				return pair.Value
			}
		}
		return ""
	}
	if (explicitKind || localValue("lane."+lane+".kind") != "") && kindLayer < destinationRank {
		kindLayer = destinationRank
	}
	// A decided lane wins over roles; preserve the role keys without migrating them.
	if decided || (preserveBuilders && attr == "model" && explicitKind) || LaneAttr(&ctx, lane, attr, &kindLayer, env) != "" || (localValue(key) != "" && (attr != "model" || kindLayer <= destinationRank)) {
		return
	}
	laneKind := FileKeyValue(file, "lane."+lane+".kind")
	first, have, agree := "", false, true
	vals := []string{}
	roles := SplitRoles(rolesCSV)
	for _, role := range roles {
		if role == "planner" || role == "documenter" || role == "critical-implementer" {
			continue
		}
		value := ""
		if attr == "model" {
			if laneKind == "" {
				return
			}
			value = FileKeyValue(file, "role."+role+".model")
			if value == "" {
				if rf := RoleFile(role, env, cwd); rf != "" && FmGet(rf, "kind") == laneKind {
					value = FmGet(rf, "model")
				}
			}
			if value == "" {
				continue
			}
		} else {
			value = FileRoleResolved(file, role, attr, env, cwd)
		}
		vals = append(vals, role+"="+value)
		if !have {
			first = value
			have = true
		} else if first != value {
			agree = false
		}
	}
	if !have {
		return
	}
	if agree && first != "" {
		drop := DropLegacyOptions{DropKind: slices.Clone(acc.DropKind), DropModel: slices.Clone(acc.DropModel)}
		for _, role := range roles {
			if role == "planner" || role == "documenter" || role == "critical-implementer" {
				continue
			}
			if attr == "kind" {
				drop.DropKind = append(drop.DropKind, role)
			} else {
				drop.DropModel = append(drop.DropModel, role)
			}
		}
		if preserveBuilders {
			pending := DropLegacyOptions{DropKind: acc.DropKind, DropModel: acc.DropModel}
			if !builderPromotionPreservesSettings(file, lane, roles, attr, first, pending, drop, &ctx, env, cwd, through) {
				return
			}
		}
		ConfigWritePair(file, key, first, env, cwd)
		acc.Lines = append(acc.Lines, "set "+key+"="+first)
		acc.DropKind, acc.DropModel = drop.DropKind, drop.DropModel
		return
	}
	if !agree {
		msg := fmt.Sprintf("lane '%s' %ss differ (%s). Left the role.*.%s keys in place. Orchestrator: ask the user which %s this lane should use, then run 'setup --lane %s=<kind>[:<model>[:<effort>]]'.", lane, attr, strings.Join(vals, " "), attr, attr, lane)
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: %s\n", msg)
	}
}

var laneRolesRE = regexp.MustCompile(`^lane\.[A-Za-z0-9_-]+\.roles$`)

func fileKeyPresent(file, key string) bool {
	pairs, err := ReadConfigFilePairs(file)
	if err != nil {
		return false
	}
	for _, pair := range pairs {
		if pair.Key == NormalizeKey(key) {
			return true
		}
	}
	return false
}

func ApplyLaneFile(file, panes string, env platform.Env, cwd string, lanes ...LaneSpec) []string {
	return ApplyLaneFileThrough(file, panes, env, cwd, "project", lanes...)
}

// LocalUnlimitedWorkers identifies the destination's own decoded zero cap.
func LocalUnlimitedWorkers(file string) bool {
	pairs, err := ReadConfigFilePairs(file)
	if err != nil {
		return false
	}
	// The loader keeps the last assignment and decodes double quotes only;
	// '0' is not a number to it, so it is not unlimited here either.
	unlimited := false
	for _, pair := range pairs {
		if pair.Key == "max_workers" {
			unlimited = pair.Value == "0"
		}
	}
	return unlimited
}

func ApplyLaneFileThrough(file, panes string, env platform.Env, cwd, through string, lanes ...LaneSpec) []string {
	if _, e := os.Stat(file); os.IsNotExist(e) {
		if e = os.MkdirAll(filepath.Dir(file), 0o755); e != nil {
			platform.Die(fmt.Sprintf("config set: could not rewrite %s (file left untouched)", file), 4)
		}
		f, openErr := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
		if openErr == nil {
			openErr = f.Close()
		}
		if openErr != nil {
			platform.Die(fmt.Sprintf("config set: could not rewrite %s (file left untouched)", file), 4)
		}
	}
	sig := FileLaneSignature(file)
	ctx := LoadConfigThrough(env, cwd, through)
	keepZero := LocalUnlimitedWorkers(file)
	mode := PaneMode(&ctx, env)
	isPreset := IsPresetLaneSignature(sig, mode)
	lines := []string{}
	if !isPreset {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: lane roles in %s are custom; left in place. Remove them to restore the panes=%s preset.\n", file, panes)
	} else {
		dropPresetFileExtras(file, panes, &lines, mode, keepZero)
	}
	acc := laneMigration{Lines: lines}
	pairs := [][2]string{}
	if isPreset {
		for _, lane := range PresetLaneNamesFor(panes, mode) {
			pairs = append(pairs, [2]string{lane, PresetLaneRoles(lane, panes, mode)})
		}
	} else {
		for _, line := range strings.Split(sig, "\n") {
			if line == "" {
				continue
			}
			i := strings.IndexByte(line, '=')
			if i >= 0 {
				pairs = append(pairs, [2]string{line[:i], line[i+1:]})
			}
		}
	}
	for _, pair := range pairs {
		kindDecided, modelDecided := false, false
		for _, lane := range lanes {
			if lane.Name == pair[0] {
				kindDecided = lane.Kind != ""
				modelDecided = lane.Model != ""
			}
		}
		preserveBuilders := isPreset && pair[0] == "build"
		MigrateLaneAttr(file, pair[0], pair[1], "kind", &acc, env, cwd, through, kindDecided, kindDecided, preserveBuilders)
		MigrateLaneAttr(file, pair[0], pair[1], "model", &acc, env, cwd, through, modelDecided, kindDecided, preserveBuilders)
	}
	if err := ConfigDropLegacy(file, DropLegacyOptions{acc.DropKind, acc.DropModel, isPreset}); err != nil {
		panic(err)
	}
	ConfigWritePair(file, "panes", panes, env, cwd)
	lines = append(acc.Lines, "set panes="+panes)
	if !isPreset {
		sum := LaneCapacitySum(&ctx, env)
		if mode == "flex" {
			sum += FlexExtra(&ctx, env)
		}
		if !keepZero {
			ConfigWritePair(file, "max_workers", strconv.Itoa(sum), env, cwd)
			lines = append(lines, "set max_workers="+strconv.Itoa(sum))
		}
		// The caller plus the whole team, as layout.SplitCap and the doctor
		// measure it; with no team cap, panes (plus flex_extra).
		splitCap := 1 + sum
		if sum == 0 || keepZero {
			splitCap, _ = strconv.Atoi(panes)
			if mode == "flex" {
				splitCap += FlexExtra(&ctx, env)
			}
		}
		ConfigWritePair(file, "split_max_panes", strconv.Itoa(splitCap), env, cwd)
		lines = append(lines, "set split_max_panes="+strconv.Itoa(splitCap))
	}
	ConfigWritePair(file, "reuse_workers", "on", env, cwd)
	lines = append(lines, "set reuse_workers=on", "removed role.planner.* and the role kind/model keys of lanes that agreed; divergent lanes kept theirs")
	return lines
}

// ModelCapValueOk and ModelListValueOk are the value grammars of the two
// rotation keys. model_cap is either the word off or a positive decimal; a
// list needs at least one non-empty comma item. Empty items are dropped by
// LaneModels rather than rejected, so a trailing comma is harmless.
func ModelCapValueOk(value string) bool {
	if !positiveLaneRE.MatchString(value) {
		return false
	}
	n, err := strconv.Atoi(value)
	return err == nil && n > 0
}

func ModelListValueOk(value string) bool {
	for _, item := range strings.Split(value, ",") {
		if strings.TrimSpace(item) != "" {
			return true
		}
	}
	return false
}

// ModelCap returns the configured live-workers-per-model limit and whether the
// cap is on. An invalid value (a file that predates config set validation)
// falls back to off instead of refusing a spawn.
func ModelCap(ctx *Config, env platform.Env) (int, bool) {
	value := Cfg(ctx, "model_cap", "off", env)
	if value == "off" || !ModelCapValueOk(value) {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// LaneModels is the configured model list in order: whitespace around an item
// is ignored and empty items are dropped, while duplicates keep their places.
func LaneModels(ctx *Config, lane string, env platform.Env) []string {
	return splitLaneModels(Cfg(ctx, LaneKey(lane, "models"), "", env))
}

func splitLaneModels(value string) []string {
	if value == "" {
		return nil
	}
	out := []string{}
	for _, item := range strings.Split(value, ",") {
		if model := strings.TrimSpace(item); model != "" {
			out = append(out, model)
		}
	}
	return out
}

// LaneModelSpec returns the lane's configured model spec. The first entry
// of models represents the list; spawn can rotate that list.
func LaneModelSpec(ctx *Config, lane string, env platform.Env) string {
	value, _, _ := LaneModelConfig(ctx, lane, env)
	return value
}

// LaneModelConfig selects the list ahead of the scalar and returns its key.
func LaneModelConfig(ctx *Config, lane string, env platform.Env) (value, key string, models []string) {
	if models = LaneModels(ctx, lane, env); len(models) > 0 {
		return models[0], LaneKey(lane, "models"), models
	}
	key = LaneKey(lane, "model")
	return Cfg(ctx, key, "", env), key, nil
}

// ModelShadowWarnings names every lane whose model key is overridden by its
// models list. Config surfaces these once per lane; the spawn that picks from
// the list never reads the shadowed key.
func ModelShadowWarnings(ctx *Config, env platform.Env) []string {
	out := []string{}
	for _, lane := range LaneNames(ctx, env) {
		models := Cfg(ctx, LaneKey(lane, "models"), "", env)
		model := Cfg(ctx, LaneKey(lane, "model"), "", env)
		if models == "" || model == "" {
			continue
		}
		out = append(out, fmt.Sprintf("config: lane.%s.model=%s is ignored: lane.%s.models=%s wins", lane, model, lane, models))
	}
	return out
}

type liveModelRow struct {
	name, model string
	released    bool
}

// LiveModelCounts counts live workers by the model recorded in roster column
// 8, over every workspace of this state root. Each workspace's rows and
// released-panes registry are read under that workspace's own roster lock —
// the same <workspace>/agents.lock its writers take — and the liveness probes
// run after that lock is released, never while it is held. This is a best-effort
// snapshot, not a reservation: the window between a spawn choosing a model and
// appending its row is not serialized, so two spawns at the same moment can
// both see a free slot and exceed model_cap. A row whose runtime state is gone
// or released, or whose name is in its workspace's released-panes registry, is
// not live. SOH-559 applies the shared membership check to this project's own
// rows: a live row of this project whose role sits outside every active lane
// loads its model's host but occupies no lane, so it holds no model-cap slot.
// A row belongs to this project when its recorded absolute working directory
// canonicalizes to the caller's project root — subdirectories and linked
// worktrees of the same repository are this project. Membership decides under
// the effective config of the workspace that owns the directory holding the
// row: the caller's workspace and the legacy root layout keep the caller's
// session layer, and any other workspace directory is re-read through the
// read-only loader, trusted only when it verifies as that session's state dir.
// A row whose identity does not verify (a relative or foreign recorded cwd, or
// a directory the loader cannot verify) keeps the legacy count — an unverified
// config must not decide a row it cannot place — and lanes=off counts every
// row. Identity and membership are path and config reads: no liveness probe
// runs inside a roster lock.
func LiveModelCounts(ctx *Config, env platform.Env, cwd string) map[string]int {
	counts := map[string]int{}
	root := StateRootPath(ctx, env, cwd)
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return counts
	}
	dirs := []string{root}
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				dirs = append(dirs, filepath.Join(root, entry.Name()))
			}
		}
	}
	projectRoot := platform.StateProjectRoot(env, cwd)
	svc := backend.New(env)
	callerDir := filepath.Join(root, svc.Runtime.Caller().WorkspaceID)
	snapshot := []liveModelRow{}
	for _, dir := range dirs {
		var rows []string
		released := map[string]bool{}
		WithRosterLock(dir, func() {
			rows = RosterRows(dir)
			for _, row := range readReleasedPanes(dir) {
				released[row.Name] = true
			}
		})
		if len(rows) == 0 {
			continue
		}
		// Membership decides under the owning workspace's effective config:
		// the caller's workspace and the legacy root layout keep ctx, and a
		// sibling directory is re-read through the read-only loader only
		// when it verifies as that session's state dir. Pure file reads,
		// made after the roster lock was released.
		workspaceConfig := ctx
		if dir != root && dir != callerDir {
			workspaceConfig = nil
			if local, err := LoadReadOnlyConfig(env, projectRoot, filepath.Base(dir), ctx.User); err == nil && local.StateDir == dir {
				workspaceConfig = &local.Config
			}
		}
		for _, line := range rows {
			fields := strings.Split(line, "\t")
			if len(fields) <= 8 {
				continue
			}
			model := strings.TrimSpace(fields[8])
			name := fields[0]
			if model == "" {
				continue
			}
			rowCwd := ""
			if len(fields) > 6 {
				rowCwd = fields[6]
			}
			// Same canonical project root: absolute recorded cwds inside a
			// subdirectory or a linked worktree of this repository decide
			// under this config; anything the identity check cannot place
			// keeps the legacy count.
			if workspaceConfig != nil && filepath.IsAbs(rowCwd) && platform.StateProjectRoot(env, rowCwd) == projectRoot && !RosterRoleAdmitted(workspaceConfig, env, projectRoot, fields[3]) {
				continue
			}
			snapshot = append(snapshot, liveModelRow{name: name, model: model, released: released[name]})
		}
	}
	for _, row := range snapshot {
		if row.released {
			continue
		}
		state := svc.Runtime.Get(nil, transport.Target{ID: row.name}, transport.Call{}).Value.State
		if state == "gone" || state == "released" {
			continue
		}
		counts[row.model]++
	}
	return counts
}

func LiveModelCount(ctx *Config, env platform.Env, cwd, model string) int {
	return LiveModelCounts(ctx, env, cwd)[model]
}
