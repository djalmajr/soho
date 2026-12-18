package cli

// SOH-490: an edit brief sent while a long run of the caller is live in the
// worker's worktree changes what that run tests. Dispatch only warns: the
// advisory runs before the delivery flow decides whether to send the brief.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// dispatchLiveRunTransportTimeout is the advisory lookup's own bound. It is not
// part of the send's delivery window and cannot shorten a dispatch budget.
const dispatchLiveRunTransportTimeout = 2 * time.Second

const dispatchLiveRunNameLimit = 120

// dispatchLiveRunPrintable keeps a terminal name or address as data on one
// line: control characters become spaces, every other rune (including Unicode
// and repeated spaces) survives, and a value over 120 runes is cut there with
// an ellipsis.
func dispatchLiveRunPrintable(value string) string {
	runes := []rune(value)
	if len(runes) > dispatchLiveRunNameLimit {
		runes = append(runes[:dispatchLiveRunNameLimit:dispatchLiveRunNameLimit], '…')
	}
	for i, r := range runes {
		if unicode.IsControl(r) {
			runes[i] = ' '
		}
	}
	return string(runes)
}

// dispatchLiveRunPreflight reads its own advisory inputs before dispatch
// starts its delivery budgets or takes the worker lifecycle lock.
func dispatchLiveRunPreflight(agent, briefFile string, cfg *core.Config, env platform.Env, cwd string) {
	caller := env.Get("HC_TERMINAL_ID")
	if env.Get("SOHO_TRANSPORT") != "hc" || caller == "" {
		return
	}
	svc := newDispatchServices(env)
	call := transport.Call{Timeout: dispatchLiveRunTransportTimeout}
	reply := svc.Runtime.Get(context.Background(), transport.Target{ID: caller}, call)
	if reply.Err != nil || !reply.Valid || reply.Value.WorkspaceID == "" {
		return
	}
	source, err := core.OpenSessionSource(core.StateRootPath(cfg, env, cwd), reply.Value.WorkspaceID, "")
	if err != nil {
		return
	}
	roster := source.Roster()
	if err := source.Close(); err != nil {
		return
	}
	row, ok := roster.Row(agent)
	if !ok || !row.Valid || !core.RoleIsEdit(row.Fields[3], env, cwd) {
		return
	}
	var workerCwd string
	if len(row.Fields) > 6 {
		workerCwd = row.Fields[6]
	}
	briefBody, _ := platform.ReadRegularTextFile(briefFile)
	warnDispatchLiveRun(svc, briefBody, roster.Rows, workerCwd, caller)
}

// warnDispatchLiveRun lists native terminals once and warns per live child
// of this caller working in the tree an edit brief changes. The tree is the
// brief's declared Worktree when it declares one; otherwise it is the target
// worker's roster cwd. A child inside a nested worktree of that tree
// (<tree>/.worktrees/<other>) is working in another tree and does not warn.
// Identity comes from Core's parent field, never from a terminal name;
// roster terminals and the caller's wake observers are not runs of the
// caller's own that an edit could invalidate. A failed, invalid or timed-out
// listing produces no warning.
func warnDispatchLiveRun(svc transport.Services, briefBody string, rows []core.RosterRow, workerCwd, caller string) {
	roster := make(map[string]bool)
	for _, row := range rows {
		fields := row.Fields
		if len(fields) > 1 && fields[1] != "" {
			roster[fields[1]] = true
		}
	}
	trees := make([]string, 0, 1)
	if declared := dispatch.DeclaredWorktree(briefBody); declared != "" {
		trees = append(trees, declared)
	} else if workerCwd != "" {
		trees = append(trees, workerCwd)
	}
	if len(trees) == 0 {
		return
	}
	reply := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: dispatchLiveRunTransportTimeout})
	if reply.Err != nil || !reply.Valid {
		return
	}
	for _, terminal := range reply.Value {
		if terminal.NativeState != "live" || !terminal.ParentKnown || terminal.Parent != caller {
			continue
		}
		if roster[terminal.Target.ID] || strings.HasPrefix(terminal.Name, "wake-") {
			continue
		}
		cwd := terminal.CurrentCwd
		if cwd == "" {
			cwd = terminal.Cwd
		}
		if cwd == "" {
			continue
		}
		inTree := false
		for _, tree := range trees {
			if liveRunInComparedTree(cwd, tree, platform.Current()) {
				inTree = true
				break
			}
		}
		if !inTree {
			continue
		}
		core.Warn(fmt.Sprintf("dispatch: a run of yours is live in this worktree (%s, %s); edits now change what it tests — wait for its exit note, or run long checks in a worktree pinned to the commit under test", dispatchLiveRunPrintable(terminal.Name), dispatchLiveRunPrintable(terminal.Target.ID)), frictionLogPath, "dispatch")
	}
}

// liveRunInComparedTree reports whether cwd sits inside tree and not inside
// a nested worktree of it, spelled <tree>/.worktrees/<name>. The tree itself
// and <tree>/.worktrees with no worktree name behind it are still inside it.
// Both sides carry one canonical spelling — liveRunCanon — through the
// containment check and the nested check alike, so a child that does not
// exist yet still compares against the tree's resolved form.
func liveRunInComparedTree(cwd, tree, goos string) bool {
	child, parent := liveRunCanon(cwd, goos), liveRunCanon(tree, goos)
	if !dispatch.PathWithin(child, parent, goos) {
		return false
	}
	nested := parent + "/" + dispatchWorktreesDir + "/"
	if !strings.HasPrefix(child, nested) {
		return true
	}
	return len(child) <= len(nested)
}

const dispatchWorktreesDir = ".worktrees"

// liveRunCanon spells one side the way the PathWithin comparison spells it:
// symlinks resolved on the path as given — a dot-dot component after a
// symlink resolves through it, like the baseline — then the platform's
// canonical form, so the containment and nested-worktree checks read the
// same spelling. A path that does not exist makes EvalSymlinks fail on the
// whole path, so it is cleaned, its nearest existing ancestor resolved and
// the missing tail rejoined in its
// original order — however many components are missing; the walk stops at
// the filesystem root and keeps the cleaned form when nothing along the
// path resolves.
func liveRunCanon(p, goos string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	} else {
		p = filepath.Clean(p)
		var tail []string
		for {
			parent := filepath.Dir(p)
			if parent == p {
				break // the filesystem root: nothing exists above it
			}
			if resolved, err := filepath.EvalSymlinks(parent); err == nil {
				// tail holds the walked-up components in their original
				// order, so the current p's base joins between the resolved
				// ancestor and the tail.
				p = filepath.Join(append([]string{resolved, filepath.Base(p)}, tail...)...)
				break
			}
			tail = append([]string{filepath.Base(p)}, tail...)
			p = parent
		}
	}
	return platform.CanonPath(p, goos)
}

// Tests can script advisory and delivery launches on the same clock.
var newDispatchServices = backend.New
