package wait

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// WarningGeneratedData is the settle-time warning of SOH-1021: a report of
// an edit role names a data file in `## Files changed` without an origin
// for it in `## Generated data`. It is a warning only: it carries no marker
// of its own in the JSON line, changes no status, exit code or verdict, and
// the once-per-report mark below silences a second wait on the same report.
const WarningGeneratedData = "generated-data"

// generatedDataExtensions always count as data files; `.json` counts only
// when Git says the file is new (see GeneratedDataWarnings).
var generatedDataExtensions = []string{".jsonl", ".ndjson", ".csv", ".tsv", ".parquet"}

// generatedDataExcludedNames never count as data files, whatever the
// extension: package and config manifests and lockfiles.
var generatedDataExcludedNames = []string{
	"package.json", "package-lock.json", "composer.json",
	"deno.json", "components.json", "npm-shrinkwrap.json",
}

// generatedDataExcludedComponents drop a path whose any component names a
// test or fixture tree: those files are inputs, not generated output.
var generatedDataExcludedComponents = []string{
	"testdata", "fixtures", "__fixtures__", "__snapshots__", "test", "tests", "__tests__", "e2e",
}

// generatedDataJSONOnlyComponents and the shrinkwrap name drop a `.json`
// file only: locale, language and schema bundles are inputs the same way
// manifests are, but a `.csv` under them is still generated output.
var generatedDataJSONOnlyComponents = []string{
	"locales", "locale", "i18n", "lang", "schemas", "schema", "config", "configs",
}

// GeneratedDataWarnings builds at most one warning (SOH-1021 decision 4):
// every data file the report's `## Files changed` names, in report order,
// that `## Generated data` does not cover with an item saying something
// after the path. `newJSON` holds the paths Git says are new against the
// brief's `Baseline:` (or `HEAD`); a `.json` file outside it — and every
// `.json` file when `jsonNewOK` is false, because Git could not answer —
// does not warn. With a root, paths are made tree-relative (an absolute
// path inside the tree becomes relative, one outside gives no warning) and
// a path that is not a file in the tree gives no warning; with no root the
// present rule applies (paths as written, no existence check). The warning
// names up to three files and the count of the rest, and says to ask for
// the origin before the report is accepted; a report with a blocked item
// for a missing input gets the longer text naming that too. A path is never
// passed to a shell: Git is only consulted by the caller, once, with argv,
// and the tree is only ever Lstat-ed.
func GeneratedDataWarnings(agent, text, root string, newJSON map[string]bool, jsonNewOK bool) []ReportWarning {
	candidates, origins := resolvedGeneratedData(text, root)
	missing := []string{}
	for _, p := range candidates {
		if root != "" && !generatedDataExists(root, p) {
			continue
		}
		if !generatedDataFile(p, newJSON, jsonNewOK) || origins[p] {
			continue
		}
		missing = append(missing, p)
	}
	if len(missing) == 0 {
		return []ReportWarning{}
	}
	preview := missing
	if len(preview) > 3 {
		preview = preview[:3]
	}
	named := strings.Join(preview, ", ")
	if len(missing) > 3 {
		named += fmt.Sprintf(" and %d more", len(missing)-3)
	}
	msg := fmt.Sprintf("report of '%s' names %d data file(s) in `## Files changed` without an origin in `## Generated data` (%s): ask for the origin before accepting the report", agent, len(missing), named)
	if reportscan.HasBlockedMissingInput(text) {
		msg += "; the report also marks a missing input BLOCKED, so the data may be invented rather than measured"
	}
	return []ReportWarning{{WarningGeneratedData, msg}}
}

// resolvedGeneratedData returns the `## Files changed` candidates and the
// `## Generated data` origins of a report, each made tree-relative against
// root when root is set (outside-tree paths drop out of both), in report
// order without repeats. With no root the paths are only slash-normalized.
func resolvedGeneratedData(text, root string) ([]string, map[string]bool) {
	origins := map[string]bool{}
	for p := range reportscan.GeneratedDataOrigins(text) {
		if rel, ok := resolveGeneratedDataPath(p, root); ok {
			origins[rel] = true
		}
	}
	candidates := []string{}
	seen := map[string]bool{}
	for _, name := range generatedDataChangedPaths(text) {
		if rel, ok := resolveGeneratedDataPath(name, root); ok && !seen[rel] {
			seen[rel] = true
			candidates = append(candidates, rel)
		}
	}
	return candidates, origins
}

// generatedDataChangedPaths reads the `## Files changed` section the way
// the generated-data warning alone needs it: only list items count, and
// only the first path of an item — the first backticked token, plus each
// further token of a leading comma-separated list of paths — or, for an
// item with no backticks, its first field and the list of paths that commas
// join to it, only the ones that carry a data extension. A path named later in the item (after an em dash or
// other prose) is a reference, not a changed file, and a prose item that
// names no file contributes nothing. Lines inside fenced code and HTML
// comments never reach the scan (reportscan.VisibleLines). The citation
// check keeps its own backticked-only reader.
func generatedDataChangedPaths(text string) []string {
	out := []string{}
	inSection, sectionLevel := false, 0
	for _, raw := range reportscan.VisibleLines(text) {
		trim := strings.TrimSpace(raw)
		if level, ok := filesChangedHeading(trim); ok {
			inSection, sectionLevel = true, level
			continue
		}
		if level, _ := anyATXHeading(trim); level > 0 {
			if inSection && level <= sectionLevel {
				inSection = false
			}
			continue
		}
		if !inSection || trim == "" {
			continue
		}
		body, isItem := listItemBody(trim)
		if !isItem {
			continue
		}
		if strings.Contains(body, "`") {
			out = append(out, leadingBacktickedList(body)...)
			continue
		}
		// A list of paths goes on while a field ends with a comma.
		for _, field := range strings.Fields(body) {
			if !strings.ContainsAny(field, "./") {
				// A word opens a sentence, not a list of files.
				break
			}
			for _, name := range strings.Split(strings.TrimSuffix(field, ","), ",") {
				if token := stripCitedLineTail(name); hasGeneratedDataExtension(token) {
					out = append(out, token)
				}
			}
			if !strings.HasSuffix(field, ",") {
				break
			}
		}
	}
	return out
}

// leadingBacktickedList returns the backticked tokens that open a list
// item: the first span, plus each further span whose separator from the
// previous span is only commas and whitespace (a list of paths). A span
// after any other separator is a reference, not a changed file.
func leadingBacktickedList(body string) []string {
	var out []string
	pos := 0
	for {
		open := strings.IndexByte(body[pos:], '`')
		if open < 0 {
			return out
		}
		open += pos
		run := 0
		for open+run < len(body) && body[open+run] == '`' {
			run++
		}
		end := strings.Index(body[open+run:], strings.Repeat("`", run))
		if end < 0 {
			return out
		}
		span := body[open+run : open+run+end]
		if len(out) > 0 {
			sep := body[pos:open]
			for _, r := range sep {
				if r != ',' && r != ' ' && r != '\t' {
					return out
				}
			}
		}
		out = append(out, stripCitedLineTail(span))
		pos = open + run + end + run
	}
}

func hasGeneratedDataExtension(token string) bool {
	for _, ext := range append(append([]string{}, generatedDataExtensions...), ".json") {
		if strings.HasSuffix(token, ext) {
			return true
		}
	}
	return false
}

// anyATXHeading returns the level of an ATX heading (one to six `#`, then a
// space), or 0 when trim is not one.
func anyATXHeading(trim string) (int, bool) {
	level := 0
	for level < len(trim) && level < 7 && trim[level] == '#' {
		level++
	}
	if level < 1 || level >= len(trim) || trim[level] != ' ' {
		return 0, false
	}
	return level, true
}

// listItemBody returns the text after a list marker (`-`, `*`, `+` or a
// numbered `1.`/`1)`) at the start of trim.
func listItemBody(trim string) (string, bool) {
	if len(trim) >= 2 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && (trim[1] == ' ' || trim[1] == '\t') {
		return strings.TrimSpace(trim[1:]), true
	}
	i := 0
	for i < len(trim) && trim[i] >= '0' && trim[i] <= '9' {
		i++
	}
	if i > 0 && i < len(trim) && (trim[i] == '.' || trim[i] == ')') && i+1 < len(trim) && (trim[i+1] == ' ' || trim[i+1] == '\t') {
		return strings.TrimSpace(trim[i+1:]), true
	}
	return "", false
}

// resolveGeneratedDataPath makes p tree-relative against root. An absolute
// path inside the tree becomes relative (symlinks resolved on both sides,
// so a tree behind `/var` and a file behind `/private/var` still match);
// one outside the tree, and a relative path whose cleaned form leaves the
// tree, give no path. With no root the path is only slash-normalized.
func resolveGeneratedDataPath(p, root string) (string, bool) {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	if root == "" {
		return p, p != ""
	}
	if isAbsoluteGeneratedDataPath(p) {
		base := filepath.Clean(root)
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			base = filepath.Clean(resolved)
		}
		target := filepath.FromSlash(p)
		if resolved, err := filepath.EvalSymlinks(target); err == nil {
			target = resolved
		}
		rel, err := filepath.Rel(base, filepath.Clean(target))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
		return filepath.ToSlash(rel), true
	}
	rel := path.Clean(p)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

func isAbsoluteGeneratedDataPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	return len(p) > 2 && p[1] == ':' && (p[2] == '/')
}

// generatedDataExists reports whether rel is a non-directory entry of root,
// by Lstat only: nothing is opened, and a path that left the tree never
// reaches here (resolveGeneratedDataPath already rejected it).
func generatedDataExists(root, rel string) bool {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && !info.IsDir()
}

// generatedDataFile reports whether p is a data file under decision 4: an
// always-data extension, or a `.json` file Git says is new. Never a path
// under a test or fixture component, a dot-path, or a manifest/config name;
// locale, language and schema components and the shrinkwrap name drop a
// `.json` file only.
func generatedDataFile(p string, newJSON map[string]bool, jsonNewOK bool) bool {
	if strings.HasPrefix(p, ".") {
		return false
	}
	components := strings.Split(p, "/")
	for _, component := range components {
		for _, excluded := range generatedDataExcludedComponents {
			if component == excluded {
				return false
			}
		}
	}
	base := p[strings.LastIndex(p, "/")+1:]
	for _, excluded := range generatedDataExcludedNames {
		if base == excluded {
			return false
		}
	}
	if strings.HasSuffix(base, ".config.json") || strings.HasPrefix(base, "tsconfig") && strings.HasSuffix(base, ".json") {
		return false
	}
	if strings.HasSuffix(p, ".json") {
		for _, component := range components {
			for _, excluded := range generatedDataJSONOnlyComponents {
				if component == excluded {
					return false
				}
			}
		}
	}
	for _, ext := range generatedDataExtensions {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	if strings.HasSuffix(p, ".json") {
		return jsonNewOK && newJSON[p]
	}
	return false
}

// SettledGeneratedDataWarnings reads the settled task at settlement: the
// composed brief's `Baseline:` and the worktree Git resolves the tree
// against (the dispatch sidecar's git_tree, else the roster cwd). A role
// that does not edit abstains (core.RoleIsEditReadOnly, documenter included):
// the settle never ends because no skill directory is there. Git
// is asked only when a `.json` candidate without an origin could be data;
// with no root the present rule applies (no Git, no existence check). The
// `.json` newness is one `git diff` plus one `git ls-files`, both bounded
// by gittree's Git helper; a Git failure abstains for `.json` only, never
// for the other extensions.
func SettledGeneratedDataWarnings(agent, role, sd, report, text string, ctx *core.Config, env platform.Env, cwd string) []ReportWarning {
	if role != "documenter" && !core.RoleIsEditReadOnly(role, env, cwd) {
		return []ReportWarning{}
	}
	root := gittree.GitTree(sd, report)
	if root == "" {
		root = rosterField(sd, agent, 6)
	}
	if root == "" {
		return GeneratedDataWarnings(agent, text, "", nil, false)
	}
	candidates, origins := resolvedGeneratedData(text, root)
	if !generatedDataNeedsGit(candidates, origins) {
		return GeneratedDataWarnings(agent, text, root, nil, false)
	}
	ref := declaredBaselineValue(composedBriefBody(sd, report))
	if ref == "" {
		ref = "HEAD"
	}
	newJSON := map[string]bool{}
	jsonNewOK := false
	if files, ok := gittree.NewFiles(env, root, ref); ok {
		jsonNewOK = true
		for _, f := range files {
			newJSON[normalizeGeneratedDataPath(f)] = true
		}
	}
	return GeneratedDataWarnings(agent, text, root, newJSON, jsonNewOK)
}

// generatedDataNeedsGit reports whether any resolved candidate is a `.json`
// file that would count as data if Git said it is new and that `## Generated
// data` does not already cover.
func generatedDataNeedsGit(candidates []string, origins map[string]bool) bool {
	for _, p := range candidates {
		if strings.HasSuffix(p, ".json") && !origins[p] && generatedDataFile(p, map[string]bool{p: true}, true) {
			return true
		}
	}
	return false
}

func rosterField(sd, agent string, index int) string {
	fields := strings.Split(core.RosterLine(sd, agent), "\t")
	if index >= 0 && index < len(fields) {
		return fields[index]
	}
	return ""
}

// normalizeGeneratedDataPath mirrors reportscan's normalization so a path
// Git reports with backslashes or a leading `./` matches the same file in
// `## Generated data`.
func normalizeGeneratedDataPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	return strings.TrimPrefix(p, "./")
}

// declaredBaselineValue returns the value of the first Baseline: line of a
// composed brief outside fenced code blocks, read the way dispatch reads
// it: the ref between backticks when the value starts with one (an unclosed
// quote has no value), else the first field. "" when there is no usable
// declaration; the caller then falls back to HEAD.
func declaredBaselineValue(body string) string {
	fence := ""
	for _, raw := range strings.Split(body, "\n") {
		if fence != "" {
			if close := metricsFenceClose.FindStringSubmatch(raw); close != nil && close[1][0] == fence[0] && len(close[1]) >= len(fence) {
				fence = ""
			}
			continue
		}
		if open := metricsFenceOpen.FindStringSubmatch(raw); open != nil {
			fence = open[1]
			continue
		}
		if !strings.HasPrefix(raw, "Baseline:") {
			continue
		}
		rawValue := strings.TrimSpace(strings.TrimPrefix(raw, "Baseline:"))
		if rawValue == "" {
			return ""
		}
		if rest, quoted := strings.CutPrefix(rawValue, "`"); quoted {
			ref, _, closed := strings.Cut(rest, "`")
			if !closed {
				return ""
			}
			return ref
		}
		if fields := strings.Fields(rawValue); len(fields) > 0 {
			return fields[0]
		}
		return ""
	}
	return ""
}

// generatedDataWarningsOnce applies the once-per-report mark of the other
// settle warnings: the first settlement that builds a warning writes the
// marker and returns it; a second wait on the same report returns nothing.
// A new report path warns again.
func generatedDataWarningsOnce(sd, agent, report string, warnings []ReportWarning) []ReportWarning {
	if len(warnings) == 0 {
		return nil
	}
	if prev, _ := readWaitFile(sd, agent, "generated-data-warned"); prev == report {
		return nil
	}
	writeWaitFile(sd, agent, "generated-data-warned", report+"\n")
	return warnings
}
