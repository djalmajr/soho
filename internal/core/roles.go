package core

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

const EditRoles = "implementer designer tasker tester critical-implementer"
const ReviewRoles = "reviewer security-reviewer"
const ReviewRolesAll = "reviewer security-reviewer ui-reviewer inspector validator"

var repeatedSpacesRE = regexp.MustCompile(` +`)

// legacyRoleAliases maps each retired worker role name to the canonical
// role that carries its work. planner stays in the orchestrator and the
// orchestrator roles are never aliased; the retired critical work remains
// available through the explicit effort flag.
var legacyRoleAliases = map[string]string{
	"tasker":               "implementer",
	"documenter":           "implementer",
	"tester":               "implementer",
	"designer":             "implementer",
	"critical-implementer": "implementer",
	"researcher":           "scouter",
	"security-reviewer":    "reviewer",
	"ui-reviewer":          "reviewer",
	"validator":            "reviewer",
}

// LegacyRoleAlias reports the canonical role a retired worker name maps to.
func LegacyRoleAlias(role string) (string, bool) {
	canonical, ok := legacyRoleAliases[role]
	return canonical, ok
}

// LegacyRoleName is the outcome of the one shared legacy-name resolution:
// the name the command continues with, the retired name when the resolution
// replaced it (Alias), and the role.<name>.* settings that force a refusal
// before launch or send. A legacy pin must never be silently ignored in
// favor of the canonical role's provider or model, so a refused result
// keeps Role unchanged and carries the dotted setting names in LegacyKeys.
type LegacyRoleName struct {
	Role       string
	Alias      string
	LegacyKeys []string
}

// Refuses reports whether the caller must refuse before launch or send.
func (r LegacyRoleName) Refuses() bool { return len(r.LegacyKeys) > 0 }

// legacyRoleSettingAttrs are the role-scoped settings a legacy pin can hold.
var legacyRoleSettingAttrs = []string{"kind", "model", "effort", "approvals", "mcp"}

// ResolveLegacyRoleName resolves one requested role name for a launch or an
// explicit dispatch role, before defaults, kind/model/effort, prompt
// composition and admission, so an old name never reaches the resolution
// point with its retired identity. The rules, in order:
//   - lanes=off keeps the legacy behavior exactly (no aliasing, no refusal);
//   - a name that is not a retired alias is returned unchanged, including
//     planner, sub-orchestrator and job-orchestrator;
//   - a project or SOHO_ROLES role file for the requested name keeps it
//     authoritative as a custom role;
//   - a lane entry that explicitly names the old role keeps it functional;
//   - when the name belongs to no lane but role.<name>.* is configured, the
//     result Refuses and the caller stops before launch or send;
//   - otherwise the canonical role's name is returned with Alias set, so
//     the command runs the canonical role's effective settings and persists
//     the canonical name.
func ResolveLegacyRoleName(ctx *Config, env platform.Env, cwd, role string) LegacyRoleName {
	res := LegacyRoleName{Role: role}
	if _, ok := legacyRoleAliases[role]; !ok {
		return res
	}
	if ctx == nil {
		loaded := LoadConfig(env, cwd)
		ctx = &loaded
	}
	if !LanesEnabled(ctx, env) {
		return res
	}
	if legacyCustomRoleFile(role, env, cwd) != "" {
		return res
	}
	if LaneOfRole(ctx, role, env) != "" {
		return res
	}
	if keys := legacyRoleSettings(role, ctx, env); len(keys) > 0 {
		res.LegacyKeys = keys
		return res
	}
	res.Role, res.Alias = legacyRoleAliases[role], role
	return res
}

// legacyCustomRoleFile is the project and SOHO_ROLES authority for a legacy
// name: only those two dirs make the requested name a live custom role (the
// shipped skill role dir is the retired name itself and never blocks the
// alias).
func legacyCustomRoleFile(role string, env platform.Env, cwd string) string {
	dirs := []string{filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles")}
	if extra := env.Get("SOHO_ROLES"); extra != "" {
		dirs = append(dirs, extra)
	}
	for _, dir := range dirs {
		file := filepath.Join(dir, role+".md")
		if isFile(file) {
			return file
		}
	}
	return ""
}

// legacyRoleSettings lists the dotted role.<name>.<attr> settings the caller
// configured for a retired name, in the attribute order the resolver checks.
func legacyRoleSettings(role string, ctx *Config, env platform.Env) []string {
	out := []string{}
	for _, attr := range legacyRoleSettingAttrs {
		key := "role_" + strings.ReplaceAll(role, "-", "_") + "_" + attr
		if Cfg(ctx, key, "", env) != "" {
			out = append(out, "role."+role+"."+attr)
		}
	}
	return out
}

// LegacyRoleMigrationHint is the shared migration advice: it names the
// replacement, the legacy settings and the lane remedy, and states that the
// settings stay on disk.
func LegacyRoleMigrationHint(role string, keys []string) string {
	canonical, _ := legacyRoleAliases[role]
	return fmt.Sprintf("move %s to role.%s.* and use '%s', or keep the retired name by adding '%s' to lane.<name>.roles; the legacy settings stay on disk", strings.Join(keys, ", "), canonical, canonical, role)
}

func RoleDirs(env platform.Env, cwd string) []string {
	dirs := make([]string, 0, 3)
	project := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles")
	if isDir(project) {
		dirs = append(dirs, project)
	}
	// One roles override: SOHO_ROLES.
	extra := env.Get("SOHO_ROLES")
	if extra != "" && isDir(extra) {
		dirs = append(dirs, extra)
	}
	dirs = append(dirs, filepath.Join(platform.SkillDir(env), "roles"))
	return dirs
}

func RoleFile(role string, env platform.Env, cwd string) string {
	if strings.HasSuffix(role, ".append") {
		return ""
	}
	for _, dir := range RoleDirs(env, cwd) {
		file := filepath.Join(dir, role+".md")
		if isFile(file) {
			return file
		}
	}
	return ""
}

func ResolveRole(role string, env platform.Env, cwd string) string {
	if file := RoleFile(role, env, cwd); file != "" {
		return file
	}
	platform.Die(fmt.Sprintf("unknown role '%s' (run: soho roles)", role)+UnknownRoleHint(role, env, cwd), 3)
	return ""
}

// UnknownRoleHint inspects only the legacy file's metadata. Role resolution
// continues to read exclusively from RoleDirs' current locations.
func UnknownRoleHint(role string, env platform.Env, cwd string) string {
	if role == "" || strings.ContainsAny(role, `/\`) || filepath.Base(role) != role {
		return ""
	}
	legacy := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "herdr-roles", role+".md")
	if _, err := os.Lstat(legacy); err == nil {
		return fmt.Sprintf("; .agents/herdr-roles/%s.md is the old location: run soho setup --roles to move it to .agents/soho-roles/", role)
	}
	return ""
}

func isDir(path string) bool { info, err := os.Stat(path); return err == nil && info.IsDir() }
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func FmGet(file, key string) string {
	if strings.HasSuffix(file, ".append.md") {
		return ""
	}
	text, err := platform.ReadTextFile(file)
	if err != nil {
		return ""
	}
	return fmGetText(text, key)
}

// fmGetText is the pure frontmatter parser behind FmGet: the key from the
// leading --- block with the current value rules (brackets, quotes, commas
// and whitespace collapsed to one space). The ordinary FmGet and the
// bounded read-only role inspection share this one parser, so no
// frontmatter grammar is copied.
func fmGetText(text, key string) string {
	lines := splitLines(text)
	if len(lines) == 0 || lines[0] != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		if line == "---" {
			break
		}
		colon := strings.IndexByte(line, ':')
		if colon < 0 || trimJSWhitespace(line[:colon]) != key {
			continue
		}
		value := trimJSWhitespace(line[colon+1:])
		if strings.HasPrefix(value, "[") {
			value = value[1:]
		}
		if strings.HasSuffix(value, "]") {
			value = value[:len(value)-1]
		}
		value = strings.ReplaceAll(value, ",", " ")
		value = strings.ReplaceAll(value, `"`, "")
		return repeatedSpacesRE.ReplaceAllString(value, " ")
	}
	return ""
}

func RoleBody(file string) string {
	text, err := platform.ReadTextFile(file)
	if err != nil {
		return ""
	}
	lines := splitLines(text)
	if len(lines) == 0 {
		return ""
	}
	if lines[0] != "---" {
		return strings.Join(lines, "\n") + "\n"
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			if i+1 == len(lines) {
				return ""
			}
			return strings.Join(lines[i+1:], "\n") + "\n"
		}
	}
	return ""
}

// RoleBodyFor composes a resolved base and the project's body-only extension.
// ComposePrompt may supply its already-resolved base, preserving its explicit
// file contract. An absent base never turns an append into a standalone role.
func RoleBodyFor(role string, env platform.Env, cwd string, base ...string) string {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	file := ""
	if len(base) > 0 {
		file = base[0]
	} else {
		file = RoleFile(role, env, cwd)
	}
	if file == "" || !isFile(file) {
		return ""
	}
	body := RoleBody(file)
	appendFile := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles", role+".append.md")
	if !isFile(appendFile) {
		return body
	}
	extension := RoleBody(appendFile)
	if extension == "" {
		return body
	}
	return strings.TrimRight(body, "\r\n") + "\n\n" + extension
}

func roleSource(role, file string, env platform.Env, cwd string) string {
	project := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles")
	source := "skill"
	if filepath.Clean(file) == filepath.Join(project, role+".md") {
		source = "project"
	}
	if isFile(filepath.Join(project, role+".append.md")) {
		source += "+append"
	}
	return source
}

// roleFileIsDistributed reports whether the selected role file is the
// shipped skill's, told apart by source path from the operator's project
// (.agents/soho-roles) and SOHO_ROLES role files, which win over any lane
// fallback as an operator choice (SOH-507).
func roleFileIsDistributed(role, file string, env platform.Env, cwd string) bool {
	if file == "" {
		return false
	}
	clean := filepath.Clean(file)
	project := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles", role+".md")
	if clean == filepath.Clean(project) {
		return false
	}
	if extra := env.Get("SOHO_ROLES"); extra != "" && clean == filepath.Clean(filepath.Join(extra, role+".md")) {
		return false
	}
	return true
}

func RoleIsEdit(role string, env platform.Env, cwd string) bool {
	if hasWord(EditRoles, role) {
		return true
	}
	file := RoleFile(role, env, cwd)
	return file != "" && FmGet(file, "mode") == "edit"
}

// RoleIsEditReadOnly is the read-only, nonfatal twin of RoleIsEdit for the
// inspection path: it shares RoleIsEdit's built-in word rule and the
// fmGetText parser, but its skill role dir is the existing-only skill
// lookup (SkillDirSourceOrEmpty) — it never Materializes the bundle and
// never Dies. Unknown or unavailable custom role metadata returns false;
// the built-in roles and readable project/env/existing-skill roles keep
// the current rules.
//
// The selected custom role file is read bounded: the requested role
// filename is validated as a safe single component before the lookup, and
// the existing file is read through the shared readConfinedFile at
// readonlyLayerMax — no path reopen, no materialization, no global hook.
// Appended or final links, nonregular files, FIFOs, oversize and unreadable
// files refuse and return false like unavailable custom role metadata,
// preserving the report authority. The ordinary command reader
// (RoleIsEdit) is unchanged.
func RoleIsEditReadOnly(role string, env platform.Env, cwd string) bool {
	if hasWord(EditRoles, role) {
		return true
	}
	if strings.HasSuffix(role, ".append") || role == "" || !platform.ValidStateComponent(role+".md") {
		return false
	}
	for _, dir := range RoleDirsReadOnly(env, cwd) {
		data, absent, err := readConfinedFile(dir, role+".md", readonlyLayerMax, nil)
		if absent {
			continue
		}
		if err != nil {
			return false
		}
		return fmGetText(platform.DecodeText(data), "mode") == "edit"
	}
	return false
}

// RoleDirsReadOnly is RoleDirs with the skill dir restricted to an existing
// skill: the existing-only lookup returns "" when no source holds a skill,
// so the dir list simply omits the skill role dir instead of
// materializing or dying.
func RoleDirsReadOnly(env platform.Env, cwd string) []string {
	dirs := make([]string, 0, 3)
	project := filepath.Join(platform.ProjectRoot(env, cwd), ".agents", "soho-roles")
	if isDir(project) {
		dirs = append(dirs, project)
	}
	// One roles override: SOHO_ROLES.
	extra := env.Get("SOHO_ROLES")
	if extra != "" && isDir(extra) {
		dirs = append(dirs, extra)
	}
	if dir, _ := platform.SkillDirSourceOrEmpty(env); dir != "" {
		dirs = append(dirs, filepath.Join(dir, "roles"))
	}
	return dirs
}

// RoleFileReadOnly is RoleFile over the existing-only dirs: the same .md
// lookup, the same first-dir-wins order, no materialization or Die.
func RoleFileReadOnly(role string, env platform.Env, cwd string) string {
	if strings.HasSuffix(role, ".append") {
		return ""
	}
	for _, dir := range RoleDirsReadOnly(env, cwd) {
		file := filepath.Join(dir, role+".md")
		if isFile(file) {
			return file
		}
	}
	return ""
}

func HistoryHasEdit(history string, env platform.Env, cwd string) bool {
	for _, role := range strings.Split(history, ",") {
		if RoleIsEdit(strings.TrimSpace(role), env, cwd) {
			return true
		}
	}
	return false
}

func IsReviewRole(role string) bool { return hasWord(ReviewRolesAll, role) }

func hasWord(list, needle string) bool {
	for _, word := range strings.Fields(list) {
		if word == needle {
			return true
		}
	}
	return false
}

func CmdRole(argv []string, env platform.Env, cwd string) {
	if len(argv) == 0 {
		_, _ = platform.Stderr.Write([]byte("soho: 1: role\n"))
		panic(&platform.ExitError{Code: 1})
	}
	f := ResolveRole(argv[0], env, cwd)
	alt := []string{}
	for _, value := range strings.Split(FmGet(f, "alternatives"), " ") {
		if value != "" {
			alt = append(alt, value)
		}
	}
	role := jsonjs.O("file", f, "name", FmGet(f, "name"), "kind", FmGet(f, "kind"), "alternatives", stringsToAny(alt), "mode", FmGet(f, "mode"), "timeout", FmGet(f, "timeout"), "effort", FmGet(f, "effort"), "model", FmGet(f, "model"), "approvals", FmGet(f, "approvals"), "description", FmGet(f, "description"))
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.StringifyIndent(role, 2))
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

// roleTableRow is one row of the roles table: the role's file and the
// settings the text table and the JSON output both show. The rows keep the
// text order: the role dirs in priority order, the names sorted UTF16 per
// dir, one entry per role name (the first dir wins). With lanes enabled the
// listings are lane-aware (collectRoles): a role whose resolution carries no
// effective lane is not listed at all.
type roleTableRow struct {
	Role   string
	File   string
	Res    RoleSettings
	Mode   string
	Source string
}

// collectRoles builds the rows behind every role listing: the human table,
// the legacy JSON and the panel read. With lanes enabled the listing is
// lane-aware: a role whose resolution carries no effective lane is omitted
// from all three (no listing invents an Outside lanes fallback for it; the
// later migration slice owns admission and counts). With lanes=off the flat
// listing is preserved for the legacy operating mode.
func collectRoles(ctx *Config, env platform.Env, cwd string) []roleTableRow {
	if ctx == nil {
		loaded := LoadConfig(env, cwd)
		ctx = &loaded
	}
	lanesOn := LanesEnabled(ctx, env)
	rows := []roleTableRow{}
	seen := map[string]bool{}
	for _, dir := range RoleDirs(env, cwd) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".md") && !strings.HasSuffix(entry.Name(), ".append.md") {
				names = append(names, entry.Name())
			}
		}
		textutil.SortUTF16(names)
		for _, name := range names {
			file := filepath.Join(dir, name)
			if !isFile(file) {
				continue
			}
			role := strings.TrimSuffix(name, ".md")
			if seen[role] {
				continue
			}
			seen[role] = true
			res := ResolveRoleSettings(role, ctx, env, cwd, RoleFlags{})
			if lanesOn && res.Lane == "" {
				continue
			}
			rows = append(rows, roleTableRow{Role: role, File: file, Res: res, Mode: FmGet(file, "mode"), Source: roleSource(role, file, env, cwd)})
		}
	}
	return rows
}

func CmdRoles(env platform.Env, cwd string) {
	lines := []string{padUTF16("ROLE", 20) + " " + padUTF16("KIND", 8) + " " + padUTF16("MODEL", 24) + " " + padUTF16("EFFORT", 8) + " " + padUTF16("MODE", 10) + " FROM"}
	cell := func(value string) string {
		if value == "" {
			return "-"
		}
		return value
	}
	for _, row := range collectRoles(nil, env, cwd) {
		res := row.Res
		from := fmt.Sprintf("source: %s; kind: %s; model: %s; effort: %s; file: %s", row.Source, res.KindFrom, res.ModelFrom, res.EffortFrom, row.File)
		lines = append(lines, padUTF16(row.Role, 20)+" "+padUTF16(cell(res.Kind), 8)+" "+padUTF16(cell(res.ModelSpec), 24)+" "+padUTF16(cell(res.Effort), 8)+" "+padUTF16(cell(row.Mode), 10)+" "+from)
	}
	_, _ = fmt.Fprintln(platform.Stdout, strings.Join(lines, "\n"))
}

// roleJSONSource marks the selected key's scope. Fallbacks retain their
// existing labels, including role file, kind-specific defaults and default.
func roleJSONSource(from string) string {
	switch {
	case strings.HasPrefix(from, "lane "):
		return "group"
	case strings.HasPrefix(from, "role config ("):
		return "role"
	default:
		return from
	}
}

// roleJSONLayer is the configuration layer inside the trailing parentheses
// of a raw origin ("role config (session)" -> "session", "lane build
// (project)" -> "project", "role config (env)" -> "env" for a SOHO_*
// variable), or "" when the origin names no configuration layer: a role
// file, or a fallback such as "model.grok.worker (defaults)" or
// "(builtin)", which nothing the user set decided.
func roleJSONLayer(from string) string {
	if !strings.HasSuffix(from, ")") {
		return ""
	}
	open := strings.LastIndex(from, " (")
	if open < 0 {
		return ""
	}
	switch layer := from[open+2 : len(from)-1]; layer {
	case "project", "user", "session", "env":
		return layer
	}
	return ""
}

// rolesJSONArray is the single projection behind the legacy roles JSON and
// the panel's extended read: same rows, order, key order and empty values.
func rolesJSONArray(rows []roleTableRow) []any {
	roles := make([]any, 0, len(rows))
	for _, row := range rows {
		res := row.Res
		roles = append(roles, jsonjs.O(
			"role", row.Role,
			"kind", res.Kind,
			"model", res.ModelSpec,
			"effort", res.Effort,
			"mode", row.Mode,
			"lane", res.Lane,
			"kind_from", roleJSONSource(res.KindFrom),
			"model_from", roleJSONSource(res.ModelFrom),
			"effort_from", roleJSONSource(res.EffortFrom),
			"file", row.File,
			"source", row.Source,
			"approvals", res.Approvals,
			"approvals_from", roleJSONSource(res.ApprovalsFrom),
			"kind_layer", roleJSONLayer(res.KindFrom),
			"model_layer", roleJSONLayer(res.ModelFrom),
			"effort_layer", roleJSONLayer(res.EffortFrom),
		))
	}
	return roles
}

// CmdRolesJSON prints the roles table as one compact JSON object on one
// line (the plugin's read): the same roles, order and values as the text
// table, with the empty values as "" (the "-" cells are text-only). The
// additive SOH-780 config_overrides field follows the roles field: one
// object per project-layer key of the override families that hides a
// user-layer value, and an empty list when none is hidden. The roles field,
// its values and its key order stay exactly as they are.
func CmdRolesJSON(env platform.Env, cwd string) {
	loaded := LoadConfig(env, cwd)
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(jsonjs.O(
		"roles", rolesJSONArray(collectRoles(&loaded, env, cwd)),
		"config_overrides", configOverridesJSON(&loaded),
	)))
}

// RoleDeclaredReadOnly reports an explicit mode: read-only while preserving
// the edit role precedence used by dispatch. An unspecified mode is not read-only.
func RoleDeclaredReadOnly(role string, env platform.Env, cwd string) bool {
	if hasWord(EditRoles, role) {
		return false
	}
	file := RoleFile(role, env, cwd)
	return file != "" && FmGet(file, "mode") == "read-only"
}
