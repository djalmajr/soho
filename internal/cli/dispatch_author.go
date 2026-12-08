package cli

import (
	"crypto/sha256"
	"fmt"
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
	"github.com/djalmajr/soho/internal/taskreport"
)

var authorDispatchName = regexp.MustCompile(`^(.+)-(\d{8}T\d{6})(?:-(\d+))?\.dispatch\.json$`)
var authorRole = regexp.MustCompile("You are running as the `([^`]+)` role")
var authorFields = []string{"author_agent", "author_kind", "author_model", "author_family", "author_type"}

type dispatchAuthorContext struct {
	stateDir string
	env      platform.Env
	cwd      string
}

func authorObject(path string) *jsonjs.Object {
	b, err := core.ReadScratchReport(path)
	if err != nil {
		return nil
	}
	v, err := jsonjs.Parse(b)
	if err != nil {
		return nil
	}
	o, _ := v.(*jsonjs.Object)
	return o
}

func authorString(o *jsonjs.Object, key string) string {
	if o == nil {
		return ""
	}
	v, _ := o.Get(key)
	s, _ := v.(string)
	return s
}

// Freeze attribution before the accepted write, then preserve it through
// arrival updates. State history authorizes scratch-routed candidate paths.
func withDispatchAuthor(path, role string, write func() error, contexts ...dispatchAuthorContext) error {
	var fields map[string]string
	if core.IsReviewRole(role) {
		fields = lookupDispatchAuthor(path, contexts...)
	}
	if err := write(); err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	o := authorObject(path)
	if o == nil {
		return nil
	}
	for k, v := range fields {
		o.Set(k, v)
	}
	return core.WriteScratchFile(path, jsonjs.Stringify(o)+"\n")
}

// Mutual containment is identity: PathWithin resolves existing symlinks,
// cleans paths and applies SamePath's Windows case/separator semantics.
func sameAuthorWorktree(left, right string) bool {
	return dispatch.PathWithin(left, right, platform.Current()) && dispatch.PathWithin(right, left, platform.Current())
}

// reviewWorktreeMessage is the advisory text for a review brief without a
// Worktree: line: it names the measurement the review would be lost from,
// never a refusal.
func reviewWorktreeMessage(briefPath string) string {
	return fmt.Sprintf("brief %s has no Worktree: line: this review cannot be tied to its author, so 'soho stats --by author-model' will not count it; add 'Worktree: <absolute path>' here and in the implementer's brief, or 'Author: orchestrator' when the orchestrator wrote the code or 'Author: external' for code from outside the team", briefPath)
}

// reviewAuthorWarning returns the once-per-dispatch advisory for a review
// dispatch that is not tied to an author: the no-line message when the
// composed brief has no Worktree: line, the no-candidate message otherwise.
// A found or preserved author, or a non-review role, returns "".
func reviewAuthorWarning(briefPath, role, sidecar string, ctx dispatchAuthorContext) string {
	if !core.IsReviewRole(role) {
		return ""
	}
	if authorString(authorObject(sidecar), "author_model") != "" {
		return ""
	}
	tree := ""
	if path := authorBriefPath(sidecar, ctx.stateDir); path != "" {
		if body, err := core.ReadScratchReport(path); err == nil {
			// The orchestrator's own code has no implementer brief.
			if dispatch.DeclaresOrchestratorAuthor(string(body)) {
				return ""
			}
			tree = dispatch.DeclaredWorktree(string(body))
		}
	}
	if tree == "" {
		return reviewWorktreeMessage(briefPath)
	}
	if dispatch.SameRepository(ctx.env, tree, platform.ProjectRoot(ctx.env, ctx.cwd)) == dispatch.RepositoryDifferent {
		return ""
	}
	return fmt.Sprintf("no author found for this review: no accepted edit-role brief declares Worktree: %s, so 'soho stats --by author-model' will not count it; add 'Author: orchestrator' when the orchestrator wrote the code or 'Author: external' for code from outside the team to the review brief", tree)
}

// amendmentOriginalBriefLimit bounds the read of the original brief. A composed
// brief longer than this is not one the amendment takes a line from.
const amendmentOriginalBriefLimit = 4 << 20

// amendmentOriginalBrief returns the raw text of the open task's composed
// brief, the pointer's current member, so an amendment that declares no
// Worktree: line keeps the original's. No open task, or a member that is
// unreadable, a link or over the limit, keeps the amendment as written.
func amendmentOriginalBrief(sd string, prior *jsonjs.Object) string {
	if prior == nil {
		return ""
	}
	cur, _ := prior.Get("current")
	s, _ := cur.(string)
	if s == "" {
		return ""
	}
	composed, ok := memberComposedPath(sd, s)
	if !ok {
		return ""
	}
	body, err := core.ReadScratchReportLimited(composed, amendmentOriginalBriefLimit)
	if err != nil {
		return ""
	}
	return string(body)
}

func authorBriefPath(sidecar, stateDir string) string {
	stem := strings.TrimSuffix(sidecar, ".dispatch.json")
	extensions := []string{".brief.md"}
	// Only legacy state briefs use .md; beside a scratch sidecar it is
	// the report body, which must never supply author metadata.
	if stateDir != "" && sameAuthorWorktree(filepath.Dir(sidecar), filepath.Join(stateDir, "briefs")) {
		extensions = append(extensions, ".md")
	}
	for _, ext := range extensions {
		if info, err := os.Stat(stem + ext); err == nil && info.Mode().IsRegular() {
			return stem + ext
		}
	}
	return ""
}

func authorCandidatePaths(sd string) map[string]string {
	candidates := map[string]string{}
	// Keep pre-pointer dispatch history readable without scanning any worker
	// worktree or an unreferenced scratch directory.
	dir := filepath.Join(sd, "briefs")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if authorDispatchName.MatchString(entry.Name()) {
			sidecar := filepath.Join(dir, entry.Name())
			candidates[sidecar] = authorBriefPath(sidecar, sd)
		}
	}
	entries, _ = os.ReadDir(sd)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "task-report-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		agent := strings.TrimSuffix(strings.TrimPrefix(name, "task-report-"), ".json")
		pointer := taskreport.ReadTaskReportPointer(sd, agent)
		if pointer == nil {
			continue
		}
		members := []string{authorString(pointer, "current")}
		if value, ok := pointer.Get("history"); ok {
			if history, ok := value.([]any); ok {
				for _, value := range history {
					if member, ok := value.(string); ok {
						members = append(members, member)
					}
				}
			}
		}
		for _, member := range members {
			if member == "" {
				continue
			}
			memberDir := filepath.Dir(member)
			if sameAuthorWorktree(memberDir, filepath.Join(sd, "reports")) {
				memberDir = dir
			}
			stem := strings.TrimSuffix(filepath.Base(member), ".md")
			sidecar := filepath.Join(memberDir, stem+".dispatch.json")
			candidates[sidecar] = authorBriefPath(sidecar, sd)
		}
	}
	return candidates
}

func lookupDispatchAuthor(path string, contexts ...dispatchAuthorContext) map[string]string {
	if old := authorObject(path); authorString(old, "author_model") != "" {
		fields := map[string]string{}
		for _, k := range authorFields {
			if v := authorString(old, k); v != "" {
				fields[k] = v
			}
		}
		return fields
	}
	ctx := dispatchAuthorContext{}
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	if ctx.stateDir == "" && filepath.Base(filepath.Dir(path)) == "briefs" {
		ctx.stateDir = filepath.Dir(filepath.Dir(path))
	}
	if ctx.stateDir == "" {
		return nil
	}
	if ctx.env == nil {
		ctx.env = platform.Env{}
	}
	if ctx.cwd == "" {
		ctx.cwd, _ = os.Getwd()
	}
	currentPath := authorBriefPath(path, ctx.stateDir)
	body, err := core.ReadScratchReport(currentPath)
	if err != nil {
		return nil
	}
	// A review of the orchestrator's own code has no edit-role author to
	// freeze, even when an older implementer brief declared the same tree
	// (R424 F1).
	if dispatch.DeclaresOrchestratorAuthor(string(body)) {
		return nil
	}
	tree := dispatch.DeclaredWorktree(string(body))
	if tree == "" {
		return nil
	}
	currentBrief, err := os.Stat(currentPath)
	if err != nil {
		return nil
	}
	// A review of a review snapshot carries the capture's source worktree.
	// Only verified provenance attributes it, and only to the dispatch the
	// capture recorded: a later task reusing the source worktree is not the
	// dispatch behind the snapshot, and a capture without a recorded identity
	// attributes nothing rather than guessing from timestamps.
	if capture, registered, ok := snapshotCaptureFor(ctx.stateDir, tree, ctx.env, ctx.cwd); registered {
		if !ok || currentBrief.ModTime().Before(capture.created) {
			return nil
		}
		return capturedAuthor(capture, ctx.stateDir, ctx.env, ctx.cwd)
	}
	current := authorDispatchName.FindStringSubmatch(filepath.Base(path))
	dispatches := authorDispatches(ctx.stateDir, tree, ctx.env, ctx.cwd, path, false, func(m []string, _ string, info os.FileInfo) bool {
		if len(current) > 0 && m[2] > current[2] {
			return false
		}
		return !info.ModTime().After(currentBrief.ModTime())
	})
	latest, _ := latestAuthorDispatch(dispatches)
	if latest == nil {
		return nil
	}
	return latest.fields()
}

// authorDispatch is one eligible dispatch of a worktree found by the confined
// lookup: the identity of its record and brief, and the attribution it yields.
type authorDispatch struct {
	sidecar  string
	agent    string
	stamp    string
	suffix   int
	modified time.Time
	role     string
	kind     string
	model    string
	family   string
	typ      string
	briefSHA string
}

func (a authorDispatch) fields() map[string]string {
	fields := map[string]string{"author_agent": a.agent, "author_kind": a.kind, "author_model": a.model, "author_type": a.typ}
	if a.family != "" {
		fields["author_family"] = a.family
	}
	return fields
}

// authorDispatches lists the eligible edit-role dispatches of tree among the
// confined candidates, in path order. Snapshot attribution also excludes
// accepted prompts known not to have arrived. accept bounds a candidate by
// the caller's ordering; it receives the parsed dispatch name and brief stat.
func authorDispatches(sd, tree string, env platform.Env, cwd, exclude string, requireDelivery bool, accept func(m []string, brief string, info os.FileInfo) bool) []authorDispatch {
	candidates := authorCandidatePaths(sd)
	paths := make([]string, 0, len(candidates))
	for sidecar := range candidates {
		paths = append(paths, sidecar)
	}
	sort.Strings(paths)
	var list []authorDispatch
	for _, sidecar := range paths {
		m := authorDispatchName.FindStringSubmatch(filepath.Base(sidecar))
		if m == nil || sidecar == exclude {
			continue
		}
		suffix := 1
		if m[3] != "" {
			var err error
			suffix, err = strconv.Atoi(m[3])
			if err != nil {
				continue
			}
		}
		candidate := authorObject(sidecar)
		if authorString(candidate, "submission") != "accepted" || authorString(candidate, "model") == "" || authorString(candidate, "kind") == "" {
			continue
		}
		if requireDelivery && authorString(candidate, "arrival") == "not-received" {
			continue
		}
		briefPath := candidates[sidecar]
		brief, err := core.ReadScratchReport(briefPath)
		if err != nil || !sameAuthorWorktree(dispatch.DeclaredWorktree(string(brief)), tree) {
			continue
		}
		info, err := os.Stat(briefPath)
		if err != nil {
			continue
		}
		if accept != nil && !accept(m, briefPath, info) {
			continue
		}
		role := authorString(candidate, "role")
		if role == "" {
			if match := authorRole.FindStringSubmatch(string(brief)); match != nil {
				role = match[1]
			}
		}
		if role == "" || !authorRoleIsEdit(role, env, cwd) {
			continue
		}
		list = append(list, authorDispatch{
			sidecar:  sidecar,
			agent:    m[1],
			stamp:    m[2],
			suffix:   suffix,
			modified: info.ModTime(),
			role:     role,
			kind:     authorString(candidate, "kind"),
			model:    authorString(candidate, "model"),
			family:   authorString(candidate, "family"),
			typ:      dispatch.BriefType(string(brief)),
			briefSHA: fmt.Sprintf("%x", sha256.Sum256(brief)),
		})
	}
	return list
}

// authorLater orders dispatches the way the lookup always has: the brief's
// mtime, then the dispatch stamp, then its suffix.
func authorLater(left, right authorDispatch) bool {
	if !left.modified.Equal(right.modified) {
		return left.modified.After(right.modified)
	}
	if left.stamp != right.stamp {
		return left.stamp > right.stamp
	}
	return left.suffix > right.suffix
}

// latestAuthorDispatch picks the latest eligible dispatch. ambiguous reports
// that two distinct records tie at the latest position: their author is not
// defensible, so nothing is attributed.
func latestAuthorDispatch(list []authorDispatch) (best *authorDispatch, ambiguous bool) {
	for i := range list {
		candidate := list[i]
		if best == nil || authorLater(candidate, *best) {
			best = &list[i]
			ambiguous = false
			continue
		}
		if !authorLater(*best, candidate) && best.sidecar != candidate.sidecar {
			ambiguous = true
		}
	}
	return best, ambiguous
}

// selectSnapshotAuthor records the accepted edit-role dispatch of src at the
// moment the capture is taken, through the same confined lookup a review uses.
// A tie at the latest position is ambiguous and records nothing: a review then
// attributes no author rather than guessing.
func selectSnapshotAuthor(sd, src string, env platform.Env, cwd string) *snapshotAuthor {
	if sd == "" {
		return nil
	}
	latest, ambiguous := latestAuthorDispatch(authorDispatches(sd, src, env, cwd, "", true, nil))
	if latest == nil || ambiguous {
		return nil
	}
	return &snapshotAuthor{
		Agent:       latest.agent,
		Stamp:       latest.stamp,
		Suffix:      latest.suffix,
		Kind:        latest.kind,
		Model:       latest.model,
		Family:      latest.family,
		Role:        latest.role,
		Type:        latest.typ,
		BriefSHA256: latest.briefSHA,
	}
}

// capturedAuthor resolves the dispatch a snapshot's provenance recorded before
// the capture. The record is used only while the confined lookup still finds
// exactly that dispatch, its brief is byte-identical and it still names the
// captured source as an accepted edit-role author: an amended brief, a
// rewritten record, a later accepted dispatch or a lost delivery attributes
// nothing. It never re-selects the latest dispatch at review time.
func capturedAuthor(capture snapshotCapture, sd string, env platform.Env, cwd string) map[string]string {
	record := capture.author
	if record == nil || record.Agent == "" || record.Stamp == "" || record.Suffix < 1 || record.Model == "" || record.Kind == "" {
		return nil
	}
	name := record.Agent + "-" + record.Stamp
	if record.Suffix > 1 {
		name += "-" + strconv.Itoa(record.Suffix)
	}
	sidecarName := name + ".dispatch.json"
	var matches []authorDispatch
	for _, candidate := range authorDispatches(sd, capture.source, env, cwd, "", true, nil) {
		if filepath.Base(candidate.sidecar) == sidecarName {
			matches = append(matches, candidate)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	found := matches[0]
	if found.briefSHA != record.BriefSHA256 || found.role != record.Role || found.kind != record.Kind || found.model != record.Model || found.family != record.Family || found.typ != record.Type {
		return nil
	}
	return found.fields()
}

// Attribution is optional: unavailable role/skill context must not prevent
// writing the sidecar. Built-in edit roles remain classifiable without it.
func authorRoleIsEdit(role string, env platform.Env, cwd string) (edit bool) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
			edit = false
		}
	}()
	return core.RoleIsEdit(role, env, cwd)
}
