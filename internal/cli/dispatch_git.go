package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// ownedSend is what one dispatch knows about the task it continues.
type ownedSend struct {
	amend, resend bool
	briefSHA      string
	// first is the report of the task that reopen --redispatch sends again:
	// the release before it closed the task, so the pointer names none.
	first string
}

// ownedInheritance is the list that "- inherit: previous brief" adds to one
// dispatch, and the worktree it belongs to. The lint, the overlap warning, the
// prompt block and the sidecar all take it from inheritedOwned.
type ownedInheritance struct {
	tree  string
	paths []string
	found bool
	// unread is true when a second send found no first one and could not read
	// the record of a member of the task: paths is then the list of the open
	// task, not surely the one of the first send.
	unread bool
}

func dispatchTree(body, workerCwd, cwd string) string {
	tree := dispatch.DeclaredWorktree(body)
	if st, err := os.Stat(tree); err != nil || !st.IsDir() {
		tree = workerCwd
	}
	if tree == "" {
		tree = cwd
	}
	return tree
}

// inheritedOwned resolves the inherited list: the whole list of the previous
// task for a new one, the whole list of the open task for an amendment, and
// for the second send of a brief the list that its first send recorded.
func inheritedOwned(body, workerCwd, cwd, sd, agent string, send ownedSend, prior *jsonjs.Object, headings []string, env platform.Env) ownedInheritance {
	out := ownedInheritance{tree: dispatchTree(body, workerCwd, cwd)}
	if send.first != "" {
		out.paths, out.found = gittree.RecordedOwned(gittree.Sidecar(sd, send.first), out.tree)
		return out
	}
	if prior == nil {
		return out
	}
	v, _ := prior.Get("current")
	report, _ := v.(string)
	if report == "" {
		return out
	}
	current := gittree.Sidecar(sd, report)
	if send.amend {
		// An amendment works in the worktree of its task, whatever it declares.
		if fields := gittree.Fields(current); fields != nil {
			if v, _ := fields.Get("git_tree"); v != nil {
				if tree, _ := v.(string); tree != "" {
					out.tree = tree
				}
			}
		}
	}
	// An amendment without the directive reads the section of an earlier
	// member, so it always records the list of the open task.
	if !send.amend || gittree.InheritsPrevious(body, headings...) {
		first, unread := firstSendSidecar(sd, prior, send)
		out.unread = unread
		if first != "" {
			out.paths, out.found = gittree.RecordedOwned(first, out.tree)
			return out
		}
	}
	out.paths, out.found = gittree.PreviousOwnedWithPointer(current, agent, out.tree, prior, env)
	if send.amend && !out.found {
		// The list of the task cannot be read: keep what its sidecar recorded.
		out.paths, out.found = gittree.RecordedOwned(current, out.tree)
	}
	return out
}

// firstSendSidecar finds, for --resend, the last send of this same brief in the
// same form among the members of the open task. Its record is the first send's.
// unread is true when there is none and the record of a member is missing or
// damaged: that member may be the first send.
func firstSendSidecar(sd string, prior *jsonjs.Object, send ownedSend) (first string, unread bool) {
	if !send.resend {
		return "", false
	}
	history, _ := prior.Get("history")
	members, _ := history.([]any)
	current, _ := prior.Get("current")
	members = append(append([]any{}, members...), current)
	for i := len(members) - 1; i >= 0; i-- {
		member, _ := members[i].(string)
		composed, sidecar, ok := memberTaskPaths(sd, member)
		if !ok {
			unread = true
			continue
		}
		raw, err := os.ReadFile(sidecar)
		if err != nil {
			unread = true
			continue
		}
		value, _ := jsonjs.Parse(raw)
		record, _ := value.(*jsonjs.Object)
		if record == nil || authorString(record, "brief_sha256") == "" {
			unread = true
			continue
		}
		if authorString(record, "brief_sha256") == send.briefSHA && memberIsAmendment(composed) == send.amend {
			return sidecar, false
		}
	}
	return "", unread
}

func dispatchGitFields(body, workerCwd, cwd, sd, role string, ceiling *dispatchWaitBudget, amend bool, prior *jsonjs.Object, inherited ownedInheritance, env platform.Env) *jsonjs.Object {
	if amend {
		if prior != nil {
			if v, ok := prior.Get("current"); ok {
				if report, ok := v.(string); ok && report != "" {
					fields := gittree.Fields(gittree.Sidecar(sd, report))
					if fields != nil && inherited.found {
						fields.Set("git_previous_owned", inherited.paths)
					}
					return fields
				}
			}
		}
		return nil
	}
	tree := dispatchTree(body, workerCwd, cwd)
	origin := dispatchOriginBegin(tree, role, cwd, ceiling, amend, env)
	fields := gittree.Snapshot(env, tree)
	if fields != nil && inherited.found {
		fields.Set("git_previous_owned", inherited.paths)
	}
	origin.bind(env, cwd, tree, fields)
	return fields
}

func dispatchLintOptions(body, workerCwd, cwd, sd, agent, role string, send ownedSend, ctx *core.Config, env platform.Env) dispatch.BriefLintOptions {
	inherited := inheritedOwned(body, workerCwd, cwd, sd, agent, send, taskreport.ReadTaskReportPointer(sd, agent), ownedHeadings(ctx, env), env)
	return dispatch.BriefLintOptions{ReadOnly: !core.RoleIsEdit(role, env, cwd), Role: role, WorkerCwd: workerCwd, OrchestratorCwd: cwd, PreviousTask: inherited.found}
}

// ownedHeadings returns the configured headings of the Owned files section.
func ownedHeadings(ctx *core.Config, env platform.Env) []string {
	aliases, _ := dispatch.ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	return aliases["Owned files"]
}

func dispatchCaptureGit(sidecar, body, workerCwd, cwd, sd, role string, ceiling *dispatchWaitBudget, amend bool, prior *jsonjs.Object, inherited ownedInheritance, env platform.Env) *jsonjs.Object {
	fields := dispatchGitFields(body, workerCwd, cwd, sd, role, ceiling, amend, prior, inherited, env)
	gittree.Preserve(sidecar, fields)
	return fields
}

// collectGitCheck shares wait's comparison while keeping collect's report body
// output and active-collaboration/read-only contracts unchanged.
func collectGitCheck(args []string, ctx *core.Config, env platform.Env, cwd, logFile string) {
	if len(args) == 0 || core.Nowrite(env) {
		return
	}
	agent := args[0]
	sd := core.StateDir(ctx, env, cwd)
	if line := core.RosterLine(sd, agent); line != "" {
		pane := ""
		if fields := strings.Split(line, "\t"); len(fields) > 1 {
			pane = fields[1]
		}
		if _, active := waitpkg.CollaborationViewForPane(sd, pane, ctx, waitpkg.DerivedWorkspaceEnv(ctx, env, cwd)); active {
			return
		}
	}
	report := core.LastReport(sd, agent)
	if report == "" {
		return
	}
	if _, err := os.Stat(report); err != nil {
		report = filepath.Join(sd, "reports", filepath.Base(report))
	}
	if st, err := os.Stat(report); err == nil && st.Size() > 0 {
		gittree.Check(gittree.Sidecar(sd, report), agent, env, logFile, "collect")
		gittree.DiffReport(gittree.Sidecar(sd, report), agent, report, env, logFile, "collect")
	}
}

// dispatchOriginBudget is the one optional capture budget: two seconds at
// most, less when the shared --no-wait ceiling has less room left. A nil
// ceiling (a waiting dispatch) leaves the full two seconds.
func dispatchOriginBudget(ceiling *dispatchWaitBudget) time.Duration {
	budget := 2 * time.Second
	if left := ceiling.remaining(); left < budget {
		budget = left
	}
	return budget
}

// dispatchOriginGitEnvSafe reports whether the inherited Git environment
// leaves the existing Snapshot call reading the same baseline the origin
// probes resolve. Snapshot keeps every inherited GIT_* variable except the
// repository selectors gittree.CleanGitEnv drops itself, so an object,
// common-directory, config or pathspec override could make it read another
// baseline. Rather than changing the snapshot environment, the optional
// origin is omitted. Ordinary author/committer identity and optional-lock
// metadata do not target a different tree.
func dispatchOriginGitEnvSafe(env platform.Env) bool {
	for k := range env {
		name := strings.ToUpper(k)
		if !strings.HasPrefix(name, "GIT_") {
			continue
		}
		switch name {
		case "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE",
			"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE",
			"GIT_OPTIONAL_LOCKS":
		default:
			return false
		}
	}
	return true
}

// dispatchOrigin is one worktree instance marker held open across a dispatch
// snapshot. begin opens and verifies the worktree's administrative root and
// ensures its marker before the snapshot; bind reopens the same worktree
// afterwards and attaches the marker to the snapshot fields only when every
// observation still agrees. Both phases share one budget, so an expired
// capture admits no origin. Close releases the root and the budget.
type dispatchOrigin struct {
	ctx    context.Context
	cancel context.CancelFunc
	first  *snapshotOrigin
	marker string
}

// dispatchOriginBeforeRecheck is a test seam fired once the snapshot is taken
// and before the origin is reopened for its post-snapshot proof. Production
// leaves it nil.
var dispatchOriginBeforeRecheck func()

// dispatchOriginBegin starts an optional origin capture for one fresh
// edit-role dispatch in writable mode with positive budget. An ineligible
// dispatch, an unverifiable worktree or a missing/expired budget returns nil,
// and the ordinary snapshot proceeds without an origin.
func dispatchOriginBegin(tree, role, cwd string, ceiling *dispatchWaitBudget, amend bool, env platform.Env) *dispatchOrigin {
	if amend || !core.RoleIsEdit(role, env, cwd) || core.Nowrite(env) || !dispatchOriginGitEnvSafe(env) {
		return nil
	}
	budget := dispatchOriginBudget(ceiling)
	if budget <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	first := snapshotOriginOpenContext(ctx, env, cwd, tree)
	if first == nil {
		cancel()
		return nil
	}
	origin := &dispatchOrigin{ctx: ctx, cancel: cancel, first: first}
	marker, ok := first.ensure()
	if !ok || ctx.Err() != nil {
		origin.Close()
		return nil
	}
	origin.marker = marker
	return origin
}

// Close releases the held root and the capture budget. It is safe to call
// more than once.
func (o *dispatchOrigin) Close() {
	if o == nil {
		return
	}
	if o.first != nil {
		_ = o.first.Close()
		o.first = nil
	}
	if o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
}

// bind proves the snapshot against the origin opened before it and records the
// instance marker on the fields. The worktree is reopened under the same
// context and must be the same administrative directory (os.SameFile) with
// the same valid marker; the snapshot's tree must be the observed worktree by
// the existing comparison and its head must still be the worktree's HEAD. The
// marker is read once more after that last Git probe, and the context is
// checked again after binding, so a proof whose marker changed mid-probe or
// whose deadline expired during the digest work is not admitted. Every
// disagreement omits the proof and leaves the snapshot fields, the marker and
// the dispatch result as they were.
func (o *dispatchOrigin) bind(env platform.Env, cwd, tree string, fields *jsonjs.Object) {
	if o == nil {
		return
	}
	defer o.Close()
	if fields == nil || o.ctx.Err() != nil {
		return
	}
	if dispatchOriginBeforeRecheck != nil {
		dispatchOriginBeforeRecheck()
	}
	if o.ctx.Err() != nil {
		return
	}
	again := snapshotOriginOpenContext(o.ctx, env, cwd, tree)
	if again == nil {
		return
	}
	defer again.Close()
	opened, err := o.first.root.Stat(".")
	if err != nil {
		return
	}
	reopened, err := again.root.Stat(".")
	if err != nil || !os.SameFile(opened, reopened) {
		return
	}
	if marker, ok := again.read(); !ok || marker != o.marker {
		return
	}
	value, ok := fields.Get("git_tree")
	snapshotTree, typed := value.(string)
	if !ok || !typed || !sameAuthorWorktree(snapshotTree, o.first.source) {
		return
	}
	value, ok = fields.Get("git_head")
	capturedHead, typed := value.(string)
	if !ok || !typed {
		return
	}
	current, err := snapshotGitContext(o.ctx, env, tree, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(current) != capturedHead {
		return
	}
	// The last Git probe can outlive the marker it was checked against: read
	// the marker once more through the held verified root, after that probe,
	// before admitting the proof. A marker removed or replaced meanwhile is
	// rejected, and is never recreated or rewritten here.
	if marker, ok := again.read(); !ok || marker != o.marker {
		return
	}
	o.admit(fields)
}

// admit attaches the origin to the final validated fields only while the
// capture context still admits it. Binding serializes the snapshot and hashes
// it, so the deadline can expire during that work: the binding is then
// removed again, and the ordinary snapshot and every other field stay as
// they were.
func (o *dispatchOrigin) admit(fields *jsonjs.Object) {
	if o.ctx.Err() != nil {
		return
	}
	gittree.BindGuardSnapshotOrigin(fields, o.marker)
	if o.ctx.Err() != nil {
		gittree.ClearGuardSnapshotOrigin(fields)
	}
}
