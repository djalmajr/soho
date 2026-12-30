package gittree

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/text"
)

// Legacy sidecars did not record the executable bit. Preserve their content-only comparison.
func sameFingerprint(before any, now string) bool {
	old, ok := before.(string)
	if !ok {
		return false
	}
	if strings.HasPrefix(old, "file:") && !strings.HasPrefix(old, "file:true:") && !strings.HasPrefix(old, "file:false:") {
		return old == "file:"+strings.TrimPrefix(strings.TrimPrefix(now, "file:true:"), "file:false:")
	}
	return old == now
}

// DiffReport audits a recorded edit task once, at settle or successful collect.
// Its permanent marker and readable flag follow Check's scratch-mirror policy.
// Git/read/write failures leave the command's status and exit code unchanged.
func DiffReport(sidecar, agent, report string, env platform.Env, logFile, command string) *jsonjs.Object {
	o := read(sidecar)
	if o == nil || core.Nowrite(env) {
		return nil
	}
	tree, _ := stringField(o, "git_tree")
	head, _ := stringField(o, "git_head")
	role, _ := stringField(o, "role")
	if tree == "" || !diffHeadRE.MatchString(head) || role == "" || !core.RoleIsEdit(role, env, tree) {
		return nil
	}
	if checked, _ := o.Get("diff_checked"); checked == true {
		return nil
	}
	dispatched, ok := diffDispatchTime(sidecar, o)
	if !ok {
		return nil
	}
	owned, hasOwned, scopeOK := diffEffectiveOwnedRead(sidecar, agent, o, auditOwnedSeams(env))
	if !scopeOK {
		return nil
	}
	snapshot, snapshotPresent := snapshotFromSidecar(sidecar, o)
	if snapshotPresent {
		for _, name := range snapshot.Keys() {
			v, _ := snapshot.Get(name)
			if _, ok := v.(string); !ok {
				snapshotPresent = false
				break
			}
		}
	}
	markerValue, _ := o.Get("git_snapshot_file")
	incomplete := markerValue == true && !snapshotPresent
	// An unreadable optional scope cannot suppress the existing Owned audit.
	orchestrator, _, _ := diffEffectiveSectionRead(sidecar, agent, o, auditOwnedSeams(env), "orchestrator files")
	if !incomplete {
		marker, err := os.OpenFile(sidecar+".diff-checked", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil
		}
		if marker.Close() != nil {
			return nil
		}
	}
	// Only a descendant HEAD can separate intervening commits from the
	// worker's uncommitted changes without changing the historical fallback.
	base := head
	committed := []string{}
	if current, ok := gitOutput(env, tree, "rev-parse", "--verify", "HEAD"); ok {
		current = strings.TrimSpace(current)
		if diffHeadRE.MatchString(current) && current != head {
			if _, ancestor := gitOutput(env, tree, "merge-base", "--is-ancestor", head, current); ancestor {
				names, ok := gitOutput(env, tree, "diff", "--name-only", "--no-renames", "-z", head, current, "--")
				if !ok {
					return nil
				}
				for _, name := range strings.Split(names, "\x00") {
					if name != "" {
						committed = append(committed, name)
					}
				}
				sort.Strings(committed)
				base = current
			}
		}
	}
	// numstat forces content comparison even when the index's stat cache is
	// stale; name-only can otherwise report unchanged files without refresh.
	names, ok := gitOutput(env, tree, "-c", "diff.autoRefreshIndex=false", "diff", "--numstat", "--no-renames", "-z", base, "--")
	if !ok {
		return nil
	}
	newNames, ok := gitOutput(env, tree, "ls-files", "--others", "--exclude-standard", "-z")
	if !ok {
		return nil
	}
	changed := map[string]bool{}
	headChanged := map[string]bool{}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil
	}
	defer root.Close()
	changedNow := func(name string) bool {
		headChanged[name] = true
		if !snapshotPresent {
			return diffModifiedAfter(root, name, dispatched)
		}
		before, exists := snapshot.Get(name)
		if !exists {
			return true
		}
		now, ok := contentHashForGit(env, tree, root, name)
		return !ok || !sameFingerprint(before, now) || strings.HasPrefix(now, "gitlink:") && diffModifiedAfter(root, name, dispatched)
	}
	tracked, fresh := []string{}, []string{}
	for _, record := range strings.Split(names, "\x00") {
		if parts := strings.SplitN(record, "\t", 3); len(parts) == 3 {
			if changedNow(parts[2]) {
				changed[parts[2]] = true
				tracked = append(tracked, parts[2])
			}
		}
	}
	for _, name := range strings.Split(newNames, "\x00") {
		if name != "" && changedNow(name) {
			changed[name] = true
			fresh = append(fresh, name)
		}
	}
	snapshotOnly := []string{}
	committedSet := make(map[string]bool, len(committed))
	for _, name := range committed {
		committedSet[name] = true
	}
	if snapshotPresent {
		for _, name := range snapshot.Keys() {
			if headChanged[name] || committedSet[name] {
				continue
			}
			before, _ := snapshot.Get(name)
			now, ok := contentHashForGit(env, tree, root, name)
			if !ok || !sameFingerprint(before, now) || strings.HasPrefix(now, "gitlink:") && diffModifiedAfter(root, name, dispatched) {
				changed[name] = true
				snapshotOnly = append(snapshotOnly, name)
			}
		}
	}
	// Restrict Git's actual stat/list output to the same filtered inventory.
	// Literal pathspecs keep glob-shaped file names from widening that set.
	stat, untracked := "", ""
	if len(tracked) > 0 {
		args := append([]string{"--literal-pathspecs", "-c", "diff.autoRefreshIndex=false", "diff", "--stat", base, "--"}, tracked...)
		stat, ok = gitOutput(env, tree, args...)
		if !ok {
			return nil
		}
	}
	if len(fresh) > 0 {
		args := append([]string{"--literal-pathspecs", "ls-files", "--others", "--exclude-standard", "--"}, fresh...)
		untracked, ok = gitOutput(env, tree, args...)
		if !ok {
			return nil
		}
	}
	// A clean tree has no artifact and no worker-diff output (only the
	// committed_during_task list when HEAD moved), but still consumes the
	// once-only attempt so a subsequent wait/collect cannot repeat it.
	if stat == "" && untracked == "" && len(changed) == 0 {
		if !incomplete {
			o.Set("diff_checked", true)
			_ = core.WriteScratchFile(sidecar, jsonjs.Stringify(o)+"\n")
		}
		if len(committed) > 0 {
			return jsonjs.O("committed_during_task", committed)
		}
		return nil
	}
	sort.Strings(snapshotOnly)
	if len(snapshotOnly) > 0 {
		stat += "Snapshot-only changes:\n" + strings.Join(snapshotOnly, "\n") + "\n"
	}
	artifact := strings.TrimSuffix(report, filepath.Ext(report)) + ".diff-stat.txt"
	if core.WriteScratchFile(artifact, stat+untracked) != nil {
		return nil
	}
	outside := []string{}
	freshSet := make(map[string]bool, len(fresh))
	if hasOwned {
		for _, name := range fresh {
			freshSet[name] = true
		}
		for file := range changed {
			covered := false
			for _, pattern := range owned {
				if diffOwnedCover(pattern, file, freshSet) {
					covered = true
					break
				}
			}
			if !covered {
				for _, pattern := range orchestrator {
					if diffOwnedCover(pattern, file, freshSet) {
						covered = true
						break
					}
				}
			}
			if !covered {
				outside = append(outside, file)
			}
		}
	}
	// An in-progress merge is not the worker's edit: files it brought in
	// untouched (and not in conflict) are not charged below. A failed or
	// absent merge probe leaves the list unchanged.
	mergeNotCounted := 0
	if len(outside) > 0 {
		if discounted, ok := diffMergeDiscounted(env, tree, root, outside); ok && len(discounted) > 0 {
			mergeNotCounted = len(discounted)
			kept := outside[:0]
			for _, file := range outside {
				if !discounted[file] {
					kept = append(kept, file)
				}
			}
			outside = kept
		}
	}
	// SOH-711: after the merge discount, a file another live task on the
	// same worktree owns is that worker's change, not this task's outside
	// edit; it leaves outside_owned for the informative owned_by_other key.
	ownedByOther := map[string]string{}
	if len(outside) > 0 {
		ownedByOther = diffOwnedByOther(sidecar, report, agent, tree, env, dispatched, outside, freshSet)
		if len(ownedByOther) > 0 {
			kept := []string{}
			for _, file := range outside {
				if _, other := ownedByOther[file]; !other {
					kept = append(kept, file)
				}
			}
			outside = kept
		}
	}
	text, err := core.ReadScratchReport(report)
	if err != nil {
		return nil
	}
	// One scan of the report's file claims serves both checks. The
	// uncited-changed check reads the worker-attributable set first;
	// committed drift and the snapshot's whole key set join `changed`
	// below for the cited-unchanged check, which deliberately keeps its
	// behavior.
	claims, recognized := diffFileClaims(tree, string(text))
	uncited := diffUncitedClaims(tree, claims, recognized, changed)
	for _, file := range committed {
		changed[file] = true
	}
	if snapshotPresent {
		for name := range headChanged {
			changed[name] = true
		}
		for _, name := range snapshot.Keys() {
			changed[name] = true
		}
	}
	cited := diffCitedClaims(tree, claims, changed)
	sort.Strings(outside)
	if !incomplete {
		o.Set("diff_checked", true)
		if core.WriteScratchFile(sidecar, jsonjs.Stringify(o)+"\n") != nil {
			return nil
		}
	}
	out := jsonjs.O("diff_stat", artifact)
	if len(committed) > 0 {
		out.Set("committed_during_task", committed)
	}
	if len(outside) > 0 {
		out.Set("outside_owned", outside)
		warning := fmt.Sprintf("worktree files changed during the task for '%s' outside its Owned files: %s", agent, diffNames(outside))
		if mergeNotCounted > 0 {
			warning += fmt.Sprintf(" (%d files from the in-progress merge not counted)", mergeNotCounted)
		}
		core.Warn(warning, logFile, command)
	}
	if len(ownedByOther) > 0 {
		files := make([]string, 0, len(ownedByOther))
		for file := range ownedByOther {
			files = append(files, file)
		}
		sort.Strings(files)
		other := jsonjs.O()
		for _, file := range files {
			other.Set(file, ownedByOther[file])
		}
		out.Set("owned_by_other", other)
		core.Warn(fmt.Sprintf("worktree files changed during the task for '%s' belong to other workers' Owned files: %s", agent, diffOtherOwnerNames(files, ownedByOther)), logFile, command)
	}
	if len(uncited) > 0 {
		out.Set("uncited_changed", uncited)
		core.Warn(fmt.Sprintf("report of '%s' omits worktree changes it did not cite: %s", agent, diffNames(uncited)), logFile, command)
	}
	if len(cited) > 0 {
		out.Set("cited_unchanged", cited)
		core.Warn(fmt.Sprintf("report of '%s' cites files the tree shows unchanged: %s", agent, diffNames(cited)), logFile, command)
	}
	return out
}

func diffModifiedAfter(root *os.Root, file string, dispatched time.Time) bool {
	info, err := root.Lstat(filepath.FromSlash(file))
	return err == nil && info.ModTime().After(dispatched)
}

// task_report's stable stem identifies the original task, including when
// this sidecar/report belongs to an amendment or a mirrored scratch member.
func diffDispatchTime(sidecar string, o *jsonjs.Object) (time.Time, bool) {
	for _, original := range diffOriginalStems(sidecar, o) {
		for _, candidate := range []string{original + ".brief.md", original + ".md"} {
			if info, err := core.StatScratchReport(candidate); err == nil {
				return info.ModTime(), true
			}
		}
	}
	return time.Time{}, false
}

func diffOriginalStems(sidecar string, o *jsonjs.Object) []string {
	stem := strings.TrimSuffix(sidecar, ".dispatch.json")
	stems := []string{stem}
	if task, _ := stringField(o, "task_report"); strings.HasSuffix(task, ".current.md") {
		base := strings.TrimSuffix(filepath.Base(task), ".current.md")
		stems = []string{filepath.Join(filepath.Dir(sidecar), base), filepath.Join(filepath.Dir(task), "..", "briefs", base)}
	}
	return stems
}

// Scope follows the latest explicit member at or before this attempt. The
// stable task_report identity also determines the independent time cutoff.
func diffEffectiveOwned(sidecar, agent string, o *jsonjs.Object) ([]string, bool, bool) {
	return diffEffectiveOwnedRead(sidecar, agent, o, commandOwnedSeams())
}

// diffEffectiveOwnedRead is the shared owned-scope walk: the composed
// brief read, the task-report pointer read and the historical sidecar
// reads come from the supplied seams, so the command, the read-only
// and the inspection-with-source callers decide only on the reads
// (ordinary, capped, or confined and capped) — the locate, the pointer
// identity, the history order and the owned-files decision are one
// algorithm.
func diffEffectiveOwnedRead(sidecar, agent string, o *jsonjs.Object, seams ownedReadSeams) ([]string, bool, bool) {
	owned, found, ok := diffEffectiveSectionRead(sidecar, agent, o, seams, "owned files")
	if !ok || !found {
		return owned, found, ok
	}
	filtered := owned[:0]
	inherit := false
	for _, item := range owned {
		if item == diffOwnedInherit {
			inherit = true
		} else {
			filtered = append(filtered, item)
		}
	}
	owned = filtered
	if inherit {
		if value, present := o.Get("git_previous_owned"); present {
			if items, valid := value.([]any); valid {
				for _, item := range items {
					if s, valid := item.(string); valid {
						owned = append(owned, s)
					}
				}
			}
		}
	}
	return seams.resolveBareOwnedAtHead(o, owned), found, ok
}

// EffectiveOwned resolves the recorded task scope, including inherited entries.
func EffectiveOwned(sidecar, agent string) ([]string, bool) {
	o := read(sidecar)
	if o == nil {
		return nil, false
	}
	owned, found, ok := diffEffectiveOwned(sidecar, agent, o)
	return owned, found && ok
}

// PreviousOwned is PreviousOwnedWithPointer with the pointer on disk.
func PreviousOwned(sidecar, agent, tree string) ([]string, bool) {
	return PreviousOwnedWithPointer(sidecar, agent, tree, nil, platform.EnvFromOS())
}

// PreviousOwnedWithPointer returns the whole list that was valid for the task
// of sidecar: its own items and what it had inherited, as the settled audit
// reads them, no item twice. Dispatch records it as git_previous_owned, so a
// reader of the next task needs only that task's sidecar. ok is false for a
// task of another worktree. prior is a previously saved pointer that resolves
// the history; nil reads the one on disk.
func PreviousOwnedWithPointer(sidecar, agent, tree string, prior *jsonjs.Object, env platform.Env) ([]string, bool) {
	o := read(sidecar)
	if !recordedForTree(o, tree) {
		return nil, false
	}
	seams := auditOwnedSeams(env)
	if prior != nil {
		seams.pointer = func(string, string) (*jsonjs.Object, bool) { return prior, false }
	}
	owned, _, ok := diffEffectiveOwnedRead(sidecar, agent, o, seams)
	return ownedOnce(owned), ok
}

// RecordedOwned returns the inherited list that the dispatch of sidecar
// recorded, as it is. ok is false without one, or for another worktree.
func RecordedOwned(sidecar, tree string) ([]string, bool) {
	o := read(sidecar)
	if !recordedForTree(o, tree) {
		return nil, false
	}
	value, _ := o.Get("git_previous_owned")
	items, ok := value.([]any)
	owned := []string{}
	for _, item := range items {
		if s, valid := item.(string); valid {
			owned = append(owned, s)
		}
	}
	return owned, ok
}

func recordedForTree(o *jsonjs.Object, tree string) bool {
	if o == nil {
		return false
	}
	recorded, _ := stringField(o, "git_tree")
	return recorded != "" && platform.CanonPath(recorded, platform.Current()) == platform.CanonPath(tree, platform.Current())
}

// ownedOnce drops repeated items and keeps the order.
func ownedOnce(owned []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, item := range owned {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// InheritsPrevious recognizes the explicit bullet only inside an Owned files
// section, after the same label and emphasis normalization the lint and the
// overlap reader apply. An inherit under a negative label is not a directive.
// headings are the configured headings of the section.
func InheritsPrevious(text string, headings ...string) bool {
	lines, _ := OwnedLines(text, headings)
	for _, line := range lines {
		if strings.TrimSpace(line) == "- inherit: previous brief" {
			return true
		}
	}
	return false
}

func diffEffectiveSectionRead(sidecar, agent string, o *jsonjs.Object, seams ownedReadSeams, section string) ([]string, bool, bool) {
	tree, _ := stringField(o, "git_tree")
	goos := platform.Current()
	text, err := diffComposedBriefRead(sidecar, seams.brief)
	if err != nil {
		return nil, false, false
	}
	recordedRoots := seams.recordedRootNames(sidecar, o, tree)
	readSection := func(text string) ([]string, bool) {
		owned, found := diffSectionNames(text, tree, recordedRoots, goos, section)
		if !found && section == "owned files" && seams.headings != nil {
			// The headings the user configured cost a configuration read, so
			// they are tried only when no known heading is there.
			if headings := seams.headings(seams.env); len(headings) > 0 {
				return diffSectionNamesAlias(text, tree, recordedRoots, goos, section, headings)
			}
		}
		return owned, found
	}
	if owned, found := readSection(text); found {
		return owned, true, true
	}
	task, _ := stringField(o, "task_report")
	if strings.HasSuffix(task, ".current.md") {
		sd := filepath.Clean(filepath.Join(filepath.Dir(task), ".."))
		pointer, pointerInvalid := seams.pointer(sd, agent)
		// Only an absent pointer permits the original single-task fallback.
		// An existing invalid or unreadable pointer leaves the audit
		// retryable.
		if pointer == nil && pointerInvalid {
			return nil, false, false
		}
		if pointer != nil {
			identity, _ := stringField(pointer, "task_report")
			if identity == task {
				history, _ := pointer.Get("history")
				items, _ := history.([]any)
				if seams.historyMembersMax > 0 && len(items) > seams.historyMembersMax {
					return nil, false, false
				}
				current, _ := stringField(pointer, "current")
				ordered := append(append([]any{}, items...), current)
				at := -1
				for i, item := range ordered {
					member, _ := item.(string)
					if strings.TrimSuffix(filepath.Base(member), ".md")+".dispatch.json" == filepath.Base(sidecar) {
						at = i
					}
				}
				// The single aggregate per-walk budget (auxHistoryBytesMax)
				// covers all historical content the loop consumes: the
				// locate-candidate sidecar reads (parseMember), the
				// selected sidecar entry reads (readHistEntry) and the
				// composed historical briefs (histBrief). It counts actual
				// successful bytes, including repeated physical reads; the
				// initial current composed brief keeps its separate
				// per-file cap, and the ordinary command and read-only
				// seams (historyBytesMax 0) keep their behavior.
				var histBytes int64
				budgetExceeded := false
				account := func(n int) {
					histBytes += int64(n)
					if seams.historyBytesMax > 0 && histBytes > seams.historyBytesMax {
						budgetExceeded = true
					}
				}
				parseMember := func(p string) *jsonjs.Object {
					raw, rerr := seams.rawLocate(p)
					if rerr == nil {
						account(len(raw))
					}
					return parseObjectBytes(raw, rerr)
				}
				readHistEntry := func(p string) ([]byte, error) {
					raw, err := seams.rawEntry(p)
					if err == nil {
						account(len(raw))
					}
					return raw, err
				}
				histBrief := func(candidate string) ([]byte, error) {
					raw, err := seams.brief(candidate)
					if err == nil {
						account(len(raw))
					}
					return raw, err
				}
				for i := at - 1; i >= 0; i-- {
					if budgetExceeded {
						return nil, false, false
					}
					member, _ := ordered[i].(string)
					sc := sidecarLocate(sd, member, parseMember)
					if budgetExceeded {
						return nil, false, false
					}
					raw, rerr := readHistEntry(sc)
					if budgetExceeded {
						return nil, false, false
					}
					entry := parseObjectBytes(raw, rerr)
					if entry == nil {
						return nil, false, false
					}
					identity, _ := stringField(entry, "task_report")
					if identity == task {
						text, err := diffComposedBriefRead(sc, histBrief)
						if err != nil {
							return nil, false, false
						}
						if budgetExceeded {
							return nil, false, false
						}
						if owned, found := readSection(text); found {
							return owned, true, true
						}
					}
				}
			}
		}
	}
	for _, original := range diffOriginalStems(sidecar, o) {
		member := original + ".dispatch.json"
		text, err := diffComposedBriefRead(member, seams.brief)
		if err != nil {
			// State and scratch can provide alternative original locations.
			if os.IsNotExist(err) && member != sidecar {
				continue
			}
			return nil, false, false
		}
		if owned, found := readSection(text); found {
			return owned, true, true
		}
	}
	return nil, false, true
}

// auxBriefLimit, auxPointerLimit, auxHistoryMembersMax and
// auxHistoryBytesMax are the D7 inspection caps of the owned-scope walk
// with a session source: the composed brief bytes, the task-report
// pointer bytes, the historical members and the aggregate per-walk
// historical content bytes (the locate-candidate sidecar reads, the
// selected sidecar reads and the composed historical briefs). The
// sidecar candidates keep the inspection's existing per-sidecar cap
// (sidecarInspectLimit, task.go).
const (
	auxBriefLimit        = 4 << 20
	auxPointerLimit      = 64 << 10
	auxHistoryMembersMax = 4096
	auxHistoryBytesMax   = 4 << 20
)

// parseObjectBytes is the shared sidecar/pointer parse over supplied
// bytes: a valid JSON object, or nil for unreadable or non-object
// bytes (the ordinary readers' refusal).
func parseObjectBytes(raw []byte, err error) *jsonjs.Object {
	if err != nil {
		return nil
	}
	value, perr := jsonjs.Parse(raw)
	if perr != nil {
		return nil
	}
	o, _ := value.(*jsonjs.Object)
	return o
}

// ownedReadSeams are the owned-scope walk's read decisions: the command
// caller's ordinary scratch readers (unbounded), the read-only caller's
// capped sidecar readers, and the inspection-with-source caller's
// confined capped readers; the walk itself is one shared algorithm.
type ownedReadSeams struct {
	rawLocate         func(string) ([]byte, error) // the historical member's sidecar candidate read
	rawEntry          func(string) ([]byte, error) // the historical member's sidecar entry read
	brief             func(candidate string) ([]byte, error)
	pointer           func(sd, agent string) (*jsonjs.Object, bool)
	historyMembersMax int
	historyBytesMax   int64
	// auditRoots marks the settle/collect audit: its root-entry exception
	// also accepts the exact root names the dispatch recorded (the snapshot
	// keys and the Git baseline at git_head), read with env. The lint and the
	// dispatch overlap reader keep the live-tree lookup.
	auditRoots bool
	env        platform.Env
	// headings returns the configured headings of the Owned files section
	// (brief_lint_aliases). The read-only walks leave it nil: they read no
	// configuration and know the built-in headings only.
	headings func(platform.Env) []string
}

// commandOwnedSeams is the command's walk over the ordinary scratch
// readers: unbounded, no history limits — the exact pre-inspection
// behavior.
func commandOwnedSeams() ownedReadSeams {
	return ownedReadSeams{rawLocate: core.ReadScratchReport, rawEntry: core.ReadScratchReport, brief: core.ReadScratchReport, pointer: commandTaskPointer, headings: configuredOwnedHeadings}
}

// auditOwnedSeams is the settle/collect audit's walk: the command's ordinary
// reads plus the recorded dispatch root names, so a declared root entry the
// task deleted still counts as owned scope.
func auditOwnedSeams(env platform.Env) ownedReadSeams {
	seams := commandOwnedSeams()
	seams.auditRoots = true
	seams.env = env
	return seams
}

// recordedRootNames is the exact root-entry source the audit adds to the live
// tree: the root names of the recorded dispatch snapshot and of the Git
// baseline at the recorded head. A reader without auditRoots checks nothing
// extra; a missing snapshot or a failed Git read leaves the other source.
func (s ownedReadSeams) recordedRootNames(sidecar string, o *jsonjs.Object, tree string) map[string]bool {
	if !s.auditRoots || tree == "" {
		return nil
	}
	names := map[string]bool{}
	if snapshot, ok := snapshotFromSidecar(sidecar, o); ok {
		for _, name := range snapshot.Keys() {
			if diffRootEntryName(name) {
				names[name] = true
			}
		}
	}
	if head, _ := stringField(o, "git_head"); diffHeadRE.MatchString(head) {
		if out, ok := gitOutput(s.env, tree, "ls-tree", "--name-only", "-z", head); ok {
			for _, raw := range strings.Split(out, "\x00") {
				if name := strings.TrimSuffix(raw, "/"); diffRootEntryName(name) {
					names[name] = true
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// diffRootEntryName reports whether a recorded path is an entry at the tree
// root: one name with no separator.
func diffRootEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// readOnlyOwnedSeams is the read-only (no source) walk: the capped
// sidecar entry reads and the ordinary unbounded brief and locate
// reads, the shared command task-report pointer.
func readOnlyOwnedSeams() ownedReadSeams {
	return ownedReadSeams{rawLocate: core.ReadScratchReport, rawEntry: func(p string) ([]byte, error) { return core.ReadScratchReportLimited(p, sidecarInspectLimit) }, brief: core.ReadScratchReport, pointer: commandTaskPointer}
}

// sourceOwnedSeams is the read-only walk with a session source: every
// read confined to the source's retained roots at the D7 caps.
func sourceOwnedSeams(src *core.SessionSource) ownedReadSeams {
	aux := func(max int64) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) { raw, err := src.ReadAuxFile(p, max); return []byte(raw), err }
	}
	return ownedReadSeams{rawLocate: aux(sidecarInspectLimit), rawEntry: aux(sidecarInspectLimit), brief: aux(auxBriefLimit), pointer: sourceTaskPointer(src), historyMembersMax: auxHistoryMembersMax, historyBytesMax: auxHistoryBytesMax}
}

// commandTaskPointer is the command's task-report pointer read: the
// ordinary pointer read with the existing invalid-versus-absent
// discrimination the audit already relies on.
func commandTaskPointer(sd, agent string) (*jsonjs.Object, bool) {
	_, pointerErr := os.Lstat(taskreport.TaskReportPointerPath(sd, agent))
	pointer := taskreport.ReadTaskReportPointer(sd, agent)
	return pointer, pointer == nil && !os.IsNotExist(pointerErr)
}

// sourceTaskPointer is the inspection's task-report pointer read over
// the source's retained roots: the pointer is read only at the session
// directory the pointer location names (the state or the approved
// scratch session dir, in every base alias), bounded and confined; an
// existing pointer the cap or the confinement refuses, or a location
// outside the approved roots, is invalid (the audit stays retryable)
// while a truly absent pointer at an approved location is absent.
func sourceTaskPointer(src *core.SessionSource) func(sd, agent string) (*jsonjs.Object, bool) {
	return func(sd, agent string) (*jsonjs.Object, bool) {
		raw, err := src.ReadAuxFile(taskreport.TaskReportPointerPath(sd, agent), auxPointerLimit)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, false
			}
			return nil, true
		}
		pointer := taskreport.ParseTaskReportPointer([]byte(raw))
		return pointer, pointer == nil
	}
}

func diffNames(names []string) string {
	if len(names) <= 10 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:10], ", ") + fmt.Sprintf(", … (+%d more)", len(names)-10)
}

// diffComposedBriefRead is the composed-brief read the audit and the
// changed-paths walk share: the sidecar's own brief first, then the
// task-report stem's brief. The supplied reader is the only read
// decision: the command and read-only callers pass the ordinary
// scratch read, the inspection with a source passes its capped
// confined read.
func diffComposedBriefRead(sidecar string, briefRead func(candidate string) ([]byte, error)) (string, error) {
	stem := strings.TrimSuffix(sidecar, ".dispatch.json")
	var missing error
	for _, candidate := range []string{stem + ".brief.md", stem + ".md"} {
		b, err := briefRead(candidate)
		if err == nil {
			return string(b), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		missing = err
	}
	return "", missing
}

// diffComposedBrief is the command's composed-brief read over the
// ordinary scratch reader: the shared walk with the ordinary read
// decision.
func diffComposedBrief(sidecar string) (string, error) {
	return diffComposedBriefRead(sidecar, core.ReadScratchReport)
}

var diffHeadingRE = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.+?)\s*#*\s*$`)
var diffHeadRE = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)
var diffFenceRE = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
var diffTokenRE = regexp.MustCompile("`([^`\r\n]+)`")
var diffBulletRE = regexp.MustCompile(`^\s*(?:[-+*]|[0-9]+[.)])\s+`)

// diffNewTestsItemRE matches the prose Owned item that covers new test
// files: "new tests" or "new test files", case-insensitive, with an
// optional trailing period.
var diffNewTestsItemRE = regexp.MustCompile(`(?i)^new (?:tests|test files)\.?$`)

// diffMarkdown blanks fenced lines, including longer/tilde fences, before
// headings or inline path tokens are interpreted.
func diffMarkdown(text string) []string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	fence := ""
	for i, line := range lines {
		if m := diffFenceRE.FindStringSubmatch(line); m != nil {
			if fence == "" {
				fence = m[1]
			} else if m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
			}
			lines[i] = ""
			continue
		}
		if fence != "" {
			lines[i] = ""
		}
	}
	return lines
}

func diffHeading(line string) (string, int) {
	if m := diffHeadingRE.FindStringSubmatch(line); m != nil {
		return strings.ToLower(strings.Trim(strings.TrimSpace(m[2]), "*` ")), len(m[1])
	}
	return "", 0
}

func diffRelative(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || filepath.IsAbs(raw) || strings.HasPrefix(raw, "\\") || strings.Contains(raw, "://") {
		return ""
	}
	clean := path.Clean(filepath.ToSlash(raw))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}

// PathEntryAbsolute reports whether the audit path entry is spelled
// absolute under goos: a leading slash (every goos), a leading backslash
// (treated as absolute the way diffRelative has always refused it), or a
// Windows drive prefix (win32 only). Relative entries keep their spelling.
func PathEntryAbsolute(entry, goos string) bool {
	if strings.HasPrefix(entry, "\\") || strings.HasPrefix(entry, "/") {
		return true
	}
	if goos == "win32" {
		return len(entry) >= 3 && entry[1] == ':' && (entry[2] == '/' || entry[2] == '\\')
	}
	return false
}

// resolvedPrefix is one side of a recorded-tree comparison after symlink
// resolution: the whole path when it exists, otherwise the largest existing
// prefix resolved with the unresolvable tail re-attached — the entry file
// may not exist yet (the worker has not created it), so the whole entry
// often cannot be EvalSymlinks'd. A path with no existing prefix keeps its
// cleaned lexical form, cleaned with the requested system's separator rules
// (path.Clean outside win32: slash semantics, case preserved, a backslash a
// name character; the host's filepath.Clean otherwise — win32 canonical
// cleaning re-normalizes separators anyway), so a table comparison on
// another platform stays purely lexical through platform.PathInside on
// every host. A drive-prefixed path is absolute by its own prefix and is
// never joined with the working directory, so a win32-style table on
// another platform stays clean. A path from the foreign family (a win32
// spelling on a POSIX host, or a POSIX spelling on a Windows host) skips
// the host resolution entirely — on a Windows host the native walk would
// resolve a Unix-rooted spelling against the host's drive (the drive root
// is an existing prefix, so /work/repo would become D:\work\repo) or join
// it to the host's cwd, and on a POSIX host a drive-prefixed spelling
// carries no slash to anchor the walk — and the shared selected-system
// canonicalization (platform.CanonPath) stands in for it.
func resolvedPrefix(p, goos string) string {
	// Foreign path family: no host EvalSymlinks, cwd join or prefix walk —
	// only the shared selected-system lexical canonicalization, so a
	// foreign spelling never acquires a native cwd or filesystem prefix
	// (DJA-661, native Windows). Darwin and linux share the POSIX family
	// and keep the native prefix/symlink resolution below; native win32
	// resolution is unchanged. The comparison forms stay lexical only;
	// spellingTail still recovers the entry's original relative case.
	if (goos == "win32") != (platform.Current() == "win32") {
		return platform.CanonPath(p, goos)
	}
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return eval
	}
	cleaned := filepath.Clean(p)
	if goos != "win32" {
		cleaned = path.Clean(p)
	}
	abs := cleaned
	if !filepath.IsAbs(cleaned) && !driveAbsolute(cleaned) {
		wd, err := os.Getwd()
		if err != nil {
			return cleaned
		}
		abs = filepath.Join(wd, cleaned)
	}
	var tail []string
	for dir := abs; ; {
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		tail = append([]string{filepath.Base(dir)}, tail...)
		dir = parent
		if eval, err := filepath.EvalSymlinks(dir); err == nil {
			for _, comp := range tail {
				eval = filepath.Join(eval, comp)
			}
			return eval
		}
	}
	return cleaned
}

// auditPathCanon normalizes one side of a recorded-tree comparison the way
// the shared comparator does (platform.CanonPath, the normalization
// dispatch.SamePath applies): on a native path family the largest existing
// prefix is resolved first (resolvedPrefix, where a plain EvalSymlinks
// gives up); on a foreign family the selected-system canonicalization
// stands in for the resolution outright. win32 then folds case, drive and
// separators and the other platforms clean. The containment itself is the
// shared platform.PathInside rule (auditWithin); this helper only produces
// the two spellings it compares, so the tree-relative form can be read off
// the same prefix.
func auditPathCanon(p, goos string) string {
	return platform.CanonPath(resolvedPrefix(p, goos), goos)
}

// auditWithin is the shared platform.PathInside containment decision for
// two auditPathCanon spellings: equal, or the child carries the parent's
// spelling plus the separator (a root parent already ends with it).
func auditWithin(child, parent, goos string) bool {
	return platform.PathInside(child, parent, goos)
}

// TreeRelative rewrites one audit path entry to the tree-relative spelling
// the owned coverage and citation checks compare, or "" when the entry
// covers nothing inside the recorded tree. A relative entry keeps today's
// diffRelative decision (cleaned slash form; ".", ".." and "../x" cover
// nothing). An absolute entry inside the tree — a file, a folder, a glob
// or the root — is the same entry as its relative spelling, and the
// comparison follows the shared platform rules (CanonPath/PathInside, the
// SamePath/PathWithin normalization): a symlink on either side, backslash
// and case under win32, and the largest existing prefix resolved (the
// entry file may not exist yet). The canonical forms decide the comparison
// only; the returned relative keeps the entry's own spelling: the entry,
// cleaned with its separators normalized to slashes, contributes its last
// n parts (n = the canonical relative's part count) when they canonicalize
// to the canonical relative, which a `..`/`.` spelling or a different-depth
// symlink prefix cannot break; only a symlink inside the suffix that
// renames a part returns the canonical relative (DJA-661 round 3). An
// absolute entry outside the tree covers nothing inside it; an entry that
// resolves to the tree root itself is ".".
func TreeRelative(entry, tree, goos string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" || strings.HasPrefix(entry, "\\") || strings.Contains(entry, "://") {
		return ""
	}
	if !PathEntryAbsolute(entry, goos) {
		return diffRelative(entry)
	}
	if tree == "" {
		return ""
	}
	ec, rc := auditPathCanon(entry, goos), auditPathCanon(tree, goos)
	if ec == "" || rc == "" || !auditWithin(ec, rc, goos) {
		return ""
	}
	if ec == rc {
		return "."
	}
	if !strings.HasPrefix(ec, rc+"/") {
		return ""
	}
	rel := ec[len(rc)+1:]
	if tail := spellingTail(entry, rel, goos); tail != "" {
		rel = tail
	}
	return rel
}

// spellingTail reads the tree-relative tail off the entry's own spelling:
// the entry, with its separators normalized to slashes and path.Clean'd,
// keeps its case; the last n parts (n = the canonical relative's part
// count) are the spelling when they canonicalize to the canonical relative.
// A mismatch — a symlink inside the suffix renaming a part, or a cleaned
// entry with fewer parts than the relative — returns the canonical
// relative instead (DJA-661 round 3).
func spellingTail(entry, rel, goos string) string {
	n := strings.Count(rel, "/") + 1
	raw := entry
	if goos == "win32" {
		raw = strings.ReplaceAll(raw, `\`, "/")
	}
	parts := splitSpellingComponents(path.Clean(raw))
	if len(parts) < n {
		return ""
	}
	tail := strings.Join(parts[len(parts)-n:], "/")
	folded := tail
	if goos == "win32" {
		folded = strings.ToLower(tail)
	}
	if folded != rel {
		return ""
	}
	return tail
}

// driveAbsolute reports the win32 drive-prefix absolute form (x:/ or x:\
// after any case folding): such a path is absolute by its own prefix,
// whatever the host's notion of a leading slash is.
func driveAbsolute(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// splitSpellingComponents splits an uncleaned path on both separators and
// drops the empty pieces a leading or doubled separator leaves behind.
func splitSpellingComponents(p string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		out = append(out, part)
	}
	return out
}

// OwnedEntryIsFolder reports whether a recorded Owned entry carries the
// folder marker: a trailing slash on every system, and a trailing backslash
// on win32, where the backslash is the separator. Outside win32 the
// backslash is a name character and the entry keeps its file spelling.
// The marker makes the entry cover its children the way the
// trailing-slash form always has (DJA-661 F3).
func OwnedEntryIsFolder(entry, goos string) bool {
	if strings.HasSuffix(entry, "/") {
		return true
	}
	return goos == "win32" && strings.HasSuffix(entry, `\`)
}

// diffOwnedRootPattern is the converted form of an absolute Owned entry
// that points at the recorded tree itself: it covers the whole tree.
const diffOwnedRootPattern = "."

func diffOwned(text, tree, goos string) ([]string, bool) {
	return diffSection(text, tree, goos, "owned files")
}

// diffOwnedExtension is the final extension a backticked token may end
// with: 1 to 10 lowercase letters and digits. A capital makes the token
// prose, such as the identifier ai.openChat or the name NOTES.MD.
var diffOwnedExtension = regexp.MustCompile(`\.[a-z0-9]{1,10}$`)

// diffOwnedPlainExtension is the same extension matched case-insensitively:
// a plain (unquoted) token keeps the grammar it had before the backticked
// rule, so a plain NOTES.MD names a path while a backticked one is prose.
var diffOwnedPlainExtension = regexp.MustCompile(`(?i)\.[a-z0-9]{1,10}$`)

// diffOwnedGlobCharacters are the glob characters a token may carry: a
// pattern such as src/*.go, tool? or src/[ab].ts names a path.
const diffOwnedGlobCharacters = "/*\\[]?"

// diffOwnedItemLabelRE matches the positive section label a brief may put in
// front of an item's value, such as "Owned:" or "May edit:" with or without
// emphasis: a colon-terminated label word, then the value.
var diffOwnedItemLabelRE = regexp.MustCompile(`^[*_]{0,2}[\p{L}][\p{L}\p{N} ]{0,40}:[*_]{0,2}[ \t]+`)

// diffOwnedLabelMarkerRE strips a list marker before a section label is read.
var diffOwnedLabelMarkerRE = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])[ \t]+`)

// diffOwnedNegativeLabels and diffOwnedPositiveLabels are the section label
// vocabulary the Owned readers recognize. They are the same words the
// dispatch lint and the dispatch overlap reader apply (ownedLabel,
// internal/dispatch): a negative label excludes its line and the lines after
// it until a positive label, a positive label opens the items that follow.
var diffOwnedNegativeLabels = []string{"proibido", "proibidos", "forbidden", "nao tocar", "do not touch", "fora do escopo", "out of scope"}
var diffOwnedPositiveLabels = []string{"pode tocar", "owned", "may edit", "arquivos proprios", "arquivos de posse"}

// OwnedLabel identifies a fixed label at the start of an Owned files line;
// remainder is the value after a positive label's colon, without the label's
// own closing emphasis ("**Owned:** x"), without a list marker of its own
// ("Owned: - x") and without a symmetric emphasis pair around it
// ("Owned: **x**"), so neither can become part of a path. A glob such as
// src/** or **/x.go has no matching pair and is kept whole. This is the one
// label reader the lint, the overlap reader and the audit all use. Names are
// compared folded and without marks, so Nao tocar and Não tocar are the same.
func OwnedLabel(line string) (negative, positive bool, remainder string) {
	line = strings.TrimSpace(line)
	line = diffOwnedLabelMarkerRE.ReplaceAllString(line, "")
	trimmed := strings.TrimLeft(line, " \t*_")
	labelEmphasis := line[:len(line)-len(trimmed)]
	line = trimmed
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return false, false, ""
	}
	name := text.JSLower(text.StripMarksNFD(strings.TrimSpace(strings.TrimRight(line[:colon], "*_ \t"))))
	for _, label := range diffOwnedNegativeLabels {
		if name == label {
			return true, false, ""
		}
	}
	for _, label := range diffOwnedPositiveLabels {
		if name == label {
			return false, true, OwnedLabelValue(line[colon+1:], strings.TrimSpace(labelEmphasis))
		}
	}
	return false, false, ""
}

// OwnedLabelValue cleans the text after a positive label's colon; see OwnedLabel.
func OwnedLabelValue(value, labelEmphasis string) string {
	if labelEmphasis != "" {
		value = strings.TrimPrefix(value, labelEmphasis)
	}
	value = strings.TrimSpace(value)
	value = strings.TrimSpace(diffOwnedLabelMarkerRE.ReplaceAllString(value, ""))
	for _, pair := range []string{"**", "__", "*", "_"} {
		if len(value) > 2*len(pair) && strings.HasPrefix(value, pair) && strings.HasSuffix(value, pair) {
			value = strings.TrimSpace(value[len(pair) : len(value)-len(pair)])
			break
		}
	}
	return value
}

// diffFenceMask reports fenced lines with the audit's fence grammar, the same
// one diffMarkdown blanks before headings and tokens are interpreted.
func diffFenceMask(lines []string) []bool {
	mask := make([]bool, len(lines))
	fence := ""
	for i, line := range lines {
		if m := diffFenceRE.FindStringSubmatch(line); m != nil {
			if fence == "" {
				fence = m[1]
			} else if m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "" {
				fence = ""
			}
			mask[i] = true
			continue
		}
		mask[i] = fence != ""
	}
	return mask
}

// OwnedSectionLines filters one Owned section with the audit's fence mask,
// keeping line positions. OwnedSectionLinesWithMask applies the same shared
// normalizer with a caller supplied mask, so the dispatch readers keep their
// own fence grammar without a second label parser.
func OwnedSectionLines(lines []string) ([]string, []bool) {
	mask := diffFenceMask(lines)
	return OwnedSectionLinesWithMask(lines, mask), mask
}

// OwnedSectionLinesWithMask strips each positive label and its emphasis,
// drops negative lines until the next positive label, and leaves fenced lines
// out. The rest keeps a list marker, so a bare path after the label
// ("- Owned: src/ui/app.go") is still read as an owned item.
func OwnedSectionLinesWithMask(lines []string, fenced []bool) []string {
	out := make([]string, len(lines))
	excluded := false
	for i, line := range lines {
		if fenced[i] {
			continue
		}
		negative, positive, rest := OwnedLabel(line)
		if negative {
			excluded = true
			continue
		}
		if positive {
			excluded = false
			if strings.TrimSpace(rest) != "" {
				out[i] = "- " + rest
			}
			continue
		}
		if !excluded {
			out[i] = line
		}
	}
	return out
}

// OwnedItemLabel classifies the section label at the start of an Owned files
// or Orchestrator files line, so the audit keeps the same positive and
// negative labels out of (or into) the owned set as the lint and the
// dispatch overlap reader.
func OwnedItemLabel(line string) (negative, positive bool) {
	negative, positive, _ = OwnedLabel(line)
	return negative, positive
}

// diffOwnedPlainToken trims the prose punctuation around a plain path token.
// A parenthesis at either end is only prose when the token's parentheses are
// unbalanced, so a path such as src/(setup) keeps its spelling.
func diffOwnedPlainToken(token string) string {
	name := strings.TrimRight(token, ".,;:")
	if strings.Count(name, "(") == strings.Count(name, ")") {
		return name
	}
	return strings.Trim(name, "()")
}

// ownedTokenIsPath is the one path-shape rule for a backticked Owned token: a
// path separator, a glob character, or a final extension of 1 to 10 lowercase
// letters and digits. Prose punctuation around the token is not part of the
// name, so a dotfile (.env) and a name with digits in the extension (.mp4)
// qualify while an identifier (ai.openChat, attachSelectionToChat) and an
// uppercase extension (.MD) do not.
func ownedTokenIsPath(token string) bool {
	name := diffOwnedPlainToken(token)
	return name != "" && (strings.ContainsAny(name, diffOwnedGlobCharacters) || diffOwnedExtension.MatchString(name))
}

// ownedPlainTokenIsPath is the one path-shape rule for a plain (unquoted)
// Owned token, the grammar plain tokens kept before the backticked rule: a
// separator or a final extension of 1 to 10 letters and digits, matched
// case-insensitively. Prose words never qualify, "n/a" included.
func ownedPlainTokenIsPath(token string) bool {
	name := diffOwnedPlainToken(token)
	return name != "" && !strings.EqualFold(name, "n/a") && (strings.ContainsAny(name, `/*\`) || diffOwnedPlainExtension.MatchString(name))
}

// OwnedPlainPaths reports the plain (unquoted) path tokens of one Owned item
// in item order, each trimmed of prose punctuation, up to the note that an em
// dash opens. The audit, the lint and the dispatch overlap warning all go
// through this rule.
func OwnedPlainPaths(item string) []string {
	var out []string
	item, _ = ownedCutNote(item)
	for _, token := range strings.Fields(item) {
		if ownedPlainTokenIsPath(token) {
			out = append(out, diffOwnedPlainToken(token))
		}
	}
	return out
}

// OwnedQuotedPaths filters the backticked tokens of one Owned item: a token
// counts when it is path-shaped, and an item that is only one backticked token
// keeps it even without a shape when that token holds no whitespace, because a
// bare name such as Makefile or README means the file at the worktree root
// while a phrase ("ask the owner") is prose (SOH-815). A token that is not
// path-shaped still counts when root carries an entry of exactly that name, or
// when the recorded root names carry it (the settled audit's dispatch snapshot
// and Git baseline); root "" and nil names apply the shape rule and the live
// root only. Every Owned reader (audit, lint, overlap warning) reads this rule.
func OwnedQuotedPaths(item string, tokens []string, root string, recordedRoots map[string]bool) []string {
	out := make([]string, 0, len(tokens))
	only := len(tokens) == 1 && ownedQuotedAlone(item) && ownedQuotedAloneName(tokens[0])
	for _, token := range tokens {
		if only || ownedTokenIsPath(token) || ownedRootEntryExists(root, recordedRoots, token) {
			out = append(out, token)
		}
	}
	return out
}

// OwnedItemPaths is the shared path reader for a labeled Owned item that
// carries a backticked note: backticked paths when any name one, otherwise
// the item's first whitespace-separated token when that token is path-shaped.
// Nothing after that first token adds scope. An item with no backticked
// token to read (no span, or an assignment value the caller withheld) is left
// to its caller's plain-token rule and contributes nothing here.
//
// This is the wide historical reader: any path-shaped backticked token
// counts. The bullet-item readers (the audit's labeled branch, the
// dispatch scope reader) go through OwnedItemPathsAnchored, which first
// applies the lint's anchored rule, so every bullet item reads the same
// in the lint, the audit, the slice-size counter and the scope check.
// Plain (non-bullet) section lines keep this wide reader in the scope
// and audit readers, as the historical assignment cases pin.
func OwnedItemPaths(item string, quoted []string, root string, recordedRoots map[string]bool) []string {
	if len(quoted) == 0 {
		return nil
	}
	if paths := OwnedQuotedPaths(item, quoted, root, recordedRoots); len(paths) > 0 {
		return paths
	}
	return ownedItemFirstTokenPath(item)
}

// ownedItemFirstTokenPath is the fallback of OwnedItemPaths: the item's
// first whitespace-separated token when that token is path-shaped and does
// not open an aside. OwnedItemPathsAnchored reuses it when the anchored
// rule admits no backticked span ("src/a.go (see `x`)").
func ownedItemFirstTokenPath(item string) []string {
	fields := strings.Fields(item)
	if len(fields) == 0 {
		return nil
	}
	first := fields[0]
	// A first token that opens an aside (a parenthesis, bracket or quote)
	// starts prose, not a declaration, even when a path follows the mark.
	if open, _ := utf8.DecodeRuneInString(first); strings.ContainsRune("([{\"'“‘«", open) || !ownedPlainTokenIsPath(first) {
		return nil
	}
	return []string{diffOwnedPlainToken(first)}
}

// ownedRootEntryExists reports whether the reader's root carries an entry of
// exactly this name: the live tree it resolved, plus the exact root names it
// recorded at dispatch (recordedRoots). root is the declared worktree a reader
// already resolved, never the caller's own directory; a token with a glob
// character or a separator is a pattern and not a root name, so recordedRoots
// never answers for a nested path.
func ownedRootEntryExists(root string, recordedRoots map[string]bool, name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, diffOwnedGlobCharacters) {
		return false
	}
	if recordedRoots[name] {
		return true
	}
	if root == "" {
		return false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer r.Close()
	if _, err := r.Lstat(name); err != nil {
		return false
	}
	return true
}

// ownedQuotedAlone reports whether the item text outside its backticked spans
// is empty or only sentence punctuation, once a positive section label
// ("Owned:") is stripped: the item names nothing but one token.
func ownedQuotedAlone(item string) bool {
	item = diffOwnedItemLabelRE.ReplaceAllString(strings.TrimSpace(item), "")
	return strings.Trim(diffTokenRE.ReplaceAllString(item, ""), " \t.,;:") == ""
}

// ownedQuotedAloneName reports whether one backticked token can stand alone as
// the name of a path (SOH-815): it holds no whitespace at all — a space, a tab
// or a non-breaking space included — because a token that carries whitespace
// is a phrase ("ask the owner") and not the name of one file.
func ownedQuotedAloneName(token string) bool {
	return !strings.ContainsFunc(token, unicode.IsSpace)
}

// diffOwnedNoFilesWords are the empty-scope words the dispatch lint already
// recognizes for an explicit empty Owned declaration. The lint must not warn
// about one of those items.
var diffOwnedNoFilesWords = []string{"none", "nenhum", "nenhuma", "nada", "nothing", "n/a"}

func diffOwnedDeclaresNoFiles(item string) bool {
	item = strings.TrimSpace(item)
	if item != "" && strings.ContainsRune("-*+", rune(item[0])) {
		item = strings.TrimSpace(item[1:])
	}
	if item == "—" || item == "-" {
		return true
	}
	lower := strings.ToLower(item)
	for _, word := range diffOwnedNoFilesWords {
		if !strings.HasPrefix(lower, word) {
			continue
		}
		rest := lower[len(word):]
		if rest == "" {
			return true
		}
		if first := strings.Fields(item)[0]; ownedPlainTokenIsPath(first) && !strings.ContainsAny(rest[:len(first)-len(word)], "—–:,;()") {
			// "nada/x.go" and "none_test.go" are paths, not the empty scope.
			return false
		}
		if r, _ := utf8.DecodeRuneInString(rest); !unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// ownedItemLintTokens returns the path tokens of one Owned item with the
// same rules the audit parser uses, root being the worktree whose root the
// reader checks ("" applies the shape rule only). An exempt item (empty
// scope, inherit, new tests, or a continuation line) contributes no tokens
// and no warning.
func ownedItemLintTokens(line, root string) ([]string, bool) {
	if strings.TrimSpace(line) == "- inherit: previous brief" || !diffBulletRE.MatchString(line) {
		return nil, true
	}
	item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
	if item == "" || diffNewTestsItemRE.MatchString(item) || diffOwnedDeclaresNoFiles(item) {
		return nil, true
	}
	item, _ = ownedCutNote(item)
	if matches := diffTokenRE.FindAllStringSubmatch(item, -1); len(matches) > 0 {
		// Backticked tokens count exactly as written when they name a path.
		tokens := make([]string, 0, len(matches))
		for _, m := range matches {
			tokens = append(tokens, m[1])
		}
		return OwnedItemPaths(item, tokens, root, nil), false
	}
	return OwnedPlainPaths(item), false
}

// OwnedSectionDeclaresScope reports whether a normalized Owned section
// declares any scope at all: a path, a path pattern, the new-tests pattern,
// an explicit no-files declaration, or an inherit directive. Prose lines name
// paths the same way the audit reads them; a section with nothing but prose
// and no path declares none.
func OwnedSectionDeclaresScope(lines []string, root string) bool {
	for _, line := range lines {
		item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
		if item == "" {
			continue
		}
		if diffOwnedDeclaresNoFiles(item) || diffNewTestsItemRE.MatchString(item) || strings.TrimSpace(line) == "- inherit: previous brief" {
			return true
		}
		if matches := diffTokenRE.FindAllStringSubmatch(line, -1); len(matches) > 0 {
			tokens := make([]string, 0, len(matches))
			for _, m := range matches {
				tokens = append(tokens, m[1])
			}
			if len(OwnedItemPaths(item, tokens, root, nil)) > 0 {
				return true
			}
			continue
		}
		if len(OwnedPlainPaths(item)) > 0 {
			return true
		}
	}
	return false
}

// OwnedItemLintMessages returns the short warning for an Owned section line
// that names no path. The caller prefixes the brief path and item label.
func OwnedItemLintMessages(lines []string, root string) []string {
	var out []string
	for _, line := range lines {
		tokens, skip := ownedItemLintTokens(line, root)
		if skip {
			continue
		}
		if len(tokens) == 0 {
			item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
			out = append(out, fmt.Sprintf("'%s' names no path", diffOwnedCut(item, 60)))
		}
	}
	return out
}

// OwnedBareNames returns the distinct bare names in the Owned items. A bare
// name has no path separator and no glob character: it means the file at the
// worktree root. The caller checks the root and decides whether to warn.
func OwnedBareNames(lines []string, root string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines {
		tokens, skip := ownedItemLintTokens(line, root)
		if skip {
			continue
		}
		for _, token := range tokens {
			if token == "" || strings.ContainsAny(token, `/\\*?[]`) || seen[token] {
				continue
			}
			seen[token] = true
			out = append(out, token)
		}
	}
	return out
}

// IsBareOwnedName reports whether a recorded Owned pattern is a bare file
// name: no path separator and no glob character, so it names a file by its
// base name alone. Folder markers (a trailing separator), the root pattern
// and the in-memory new-tests pattern are not bare names.
func IsBareOwnedName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "\x00") && !strings.ContainsAny(name, `/\\*?[]`)
}

// BareNameCandidates returns, in input order, the files whose base name
// equals name. A file at the root counts: its path is the name itself.
func BareNameCandidates(files []string, name string) []string {
	var out []string
	for _, file := range files {
		if file != "" && path.Base(file) == name {
			out = append(out, file)
		}
	}
	return out
}

// TrackedFiles lists the tracked files of the tree with `git ls-files`.
// The name is never passed to a shell: git runs with argv, a timeout and
// the cleaned Git environment gitOutput already uses.
func TrackedFiles(env platform.Env, tree string) ([]string, bool) {
	out, ok := gitOutput(env, tree, "ls-files", "-z")
	if !ok {
		return nil, false
	}
	return splitNulNames(out), true
}

// NewFiles lists the files that are new against ref: added in the working
// tree (staged or committed) plus untracked, in `git diff` then
// `git ls-files` order without repeats. A file that already existed at ref
// and was only modified is not new. `git diff` runs with `--relative`, so
// the names come out relative to tree even when tree is a folder inside a
// repository (where a bare `git diff` would name them from the repository
// top level; `git ls-files` already lists only paths under tree, relative
// to it), and any name that still escapes tree is left out. ref is an
// argv argument only, never a shell word; a ref starting with `-` or
// carrying whitespace or a control character is refused. ok is false when
// Git cannot answer, so the caller abstains instead of guessing.
func NewFiles(env platform.Env, tree, ref string) ([]string, bool) {
	if tree == "" || ref == "" || strings.HasPrefix(ref, "-") || strings.IndexFunc(ref, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r < ' ' || r == 0x7f
	}) >= 0 {
		return nil, false
	}
	added, ok := gitOutput(env, tree, "diff", "--relative", "--name-only", "--diff-filter=A", "-z", ref, "--")
	if !ok {
		return nil, false
	}
	untracked, ok := gitOutput(env, tree, "ls-files", "--others", "--exclude-standard", "-z")
	if !ok {
		return nil, false
	}
	seen := map[string]bool{}
	out := []string{}
	for _, name := range append(splitNulNames(added), splitNulNames(untracked)...) {
		if name == ".." || strings.HasPrefix(name, "../") || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, true
}

// FilesAtHead lists the files recorded at head with
// `git ls-tree -r --name-only`, so a tree that moved on after dispatch does
// not change the answer. head must be a full object id (diffHeadRE).
func FilesAtHead(env platform.Env, tree, head string) ([]string, bool) {
	if tree == "" || !diffHeadRE.MatchString(head) {
		return nil, false
	}
	out, ok := gitOutput(env, tree, "ls-tree", "-r", "--name-only", "-z", head)
	if !ok {
		return nil, false
	}
	return splitNulNames(out), true
}

func splitNulNames(out string) []string {
	var names []string
	for _, name := range strings.Split(out, "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// OwnedBareCandidates resolves a bare Owned name against the tracked files
// of the live tree: the candidates whose base name equals it, in
// `git ls-files` order. ok is false when git cannot list the tree.
func OwnedBareCandidates(env platform.Env, tree, name string) ([]string, bool) {
	files, ok := TrackedFiles(env, tree)
	if !ok {
		return nil, false
	}
	return BareNameCandidates(files, name), true
}

// OwnedBareCandidatesAtHead resolves a bare Owned name against the files
// recorded at head: the settle-time form of OwnedBareCandidates, pinned to
// the dispatch's recorded git_head (SOH-634).
func OwnedBareCandidatesAtHead(env platform.Env, tree, head, name string) ([]string, bool) {
	files, ok := FilesAtHead(env, tree, head)
	if !ok {
		return nil, false
	}
	return BareNameCandidates(files, name), true
}

// resolveBareOwnedAtHead rewrites each bare Owned pattern of the settled
// audit to its single candidate at the recorded git_head. Zero or several
// candidates leave the pattern as recorded (today's root-file behavior), so
// nothing gets silently wider. Only the audit seams (auditRoots) resolve:
// the lint and dispatch overlap readers keep the live-tree lookup.
func (s ownedReadSeams) resolveBareOwnedAtHead(o *jsonjs.Object, owned []string) []string {
	if !s.auditRoots || o == nil {
		return owned
	}
	tree, _ := stringField(o, "git_tree")
	head, _ := stringField(o, "git_head")
	if tree == "" || !diffHeadRE.MatchString(head) {
		return owned
	}
	var files []string
	loaded := false
	for i, pattern := range owned {
		if !IsBareOwnedName(pattern) {
			continue
		}
		if !loaded {
			var ok bool
			files, ok = FilesAtHead(s.env, tree, head)
			if !ok {
				return owned
			}
			loaded = true
		}
		if candidates := BareNameCandidates(files, pattern); len(candidates) == 1 {
			owned[i] = candidates[0]
		}
	}
	return owned
}

func diffOwnedCut(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

func diffSection(text, tree, goos, section string) ([]string, bool) {
	return diffSectionNames(text, tree, nil, goos, section)
}

// diffSectionNames is diffSection with the exact root names a reader recorded
// at dispatch (nil keeps the live-tree lookup only). The settled audit passes
// the snapshot and Git-baseline names, so a tracked root entry the task
// deleted still counts as declared scope.
func diffSectionNames(text, tree string, recordedRoots map[string]bool, goos, section string) ([]string, bool) {
	return diffSectionNamesAlias(text, tree, recordedRoots, goos, section, nil)
}

// diffSectionNamesAlias is diffSectionNames with the headings that the user
// configured for the Owned files section (brief_lint_aliases).
func diffSectionNamesAlias(text, tree string, recordedRoots map[string]bool, goos, section string, headings []string) ([]string, bool) {
	sections := diffSectionBodies(text, section, headings)
	items := []string{}
	for _, lines := range sections {
		if ownedItemRules(section) {
			lines, _ = ownedItemLines(lines)
		}
		for _, line := range lines {
			if section == "owned files" && strings.TrimSpace(line) == "- inherit: previous brief" {
				items = append(items, diffOwnedInherit)
				continue
			}
			items = append(items, diffSectionLinePaths(line, tree, recordedRoots, goos, ownedItemRules(section))...)
		}
	}
	return items, len(sections) > 0
}

// diffSectionBodies returns the lines of each section with this title in the
// brief part of text, fenced lines blanked (diffSectionSpans).
func diffSectionBodies(text, section string, headings []string) [][]string {
	lines := diffMarkdown(text)
	var out [][]string
	for _, span := range diffSectionSpans(lines, section, headings) {
		out = append(out, lines[span[0]:span[1]])
	}
	return out
}

// OwnedSectionSpans returns the first line and the line after the last one of
// each Owned files section of a brief, for a reader that rewrites its lines.
// It is the same choice of sections every other reader makes.
func OwnedSectionSpans(brief string, headings []string) [][2]int {
	return diffSectionSpans(diffMarkdown(brief), "owned files", headings)
}

// diffBriefBounds returns the first line and the line after the last one of
// the brief inside a composed prompt; without the prompt's headings, all the
// lines. A composed role may itself contain headings: only its brief is scope.
func diffBriefBounds(lines []string) (from, to int) {
	for i, line := range lines {
		if title, level := diffHeading(line); title == "brief" && level == 1 {
			from = i + 1
			break
		}
	}
	for i := from; i < len(lines); i++ {
		if title, level := diffHeading(lines[i]); title == "report contract" && level == 1 {
			return from, i
		}
	}
	return from, len(lines)
}

// diffSectionSpans finds the sections with this title. For the Owned files
// section the other headings the brief lint accepts count too, but only when
// no section has the exact title: then the first of them is the section.
func diffSectionSpans(lines []string, section string, headings []string) [][2]int {
	first, end := diffBriefBounds(lines)
	body := func(from, level int) [2]int {
		to := from
		for to < end {
			if _, next := diffHeading(lines[to]); next != 0 && next <= level {
				break
			}
			to++
		}
		return [2]int{from, to}
	}
	var out [][2]int
	for i := first; i < end; i++ {
		if title, level := diffHeading(lines[i]); level != 0 && title == section {
			span := body(i+1, level)
			out = append(out, span)
			i = span[1] - 1
		}
	}
	if len(out) != 0 || section != "owned files" {
		return out
	}
	for i := first; i < end; i++ {
		if title, level := diffHeading(lines[i]); level >= 1 && level <= 3 && OwnedHeadingMatches(title, headings) {
			return [][2]int{body(i+1, level)}
		}
	}
	return nil
}

// diffSectionLinePaths reads the patterns one section line declares, each
// relative to the tree. Lines of a labeled section come from ownedItemLines.
func diffSectionLinePaths(line, tree string, recordedRoots map[string]bool, goos string, labeled bool) []string {
	var items []string
	push := func(raw string) {
		value := TreeRelative(raw, tree, goos)
		if value == "" {
			return
		}
		if value != diffOwnedRootPattern && OwnedEntryIsFolder(raw, goos) {
			value += "/"
		}
		items = append(items, value)
	}
	item := strings.TrimSpace(diffBulletRE.ReplaceAllString(line, ""))
	if _, level := diffHeading(line); item == "" || level != 0 || labeled && diffOwnedDeclaresNoFiles(item) {
		// "- n/a" is the empty scope in every reader, never a path "n/a".
		return nil
	}
	if labeled {
		item, _ = ownedCutNote(item)
	}
	if matches := diffTokenRE.FindAllStringSubmatch(item, -1); len(matches) > 0 {
		tokens := make([]string, 0, len(matches))
		for _, m := range matches {
			tokens = append(tokens, m[1])
		}
		if labeled {
			tokens = OwnedItemPathsAnchored(item, tokens, tree, recordedRoots)
		}
		for _, token := range tokens {
			push(token)
		}
		return items
	}
	switch {
	case diffNewTestsItemRE.MatchString(item):
		// The prose item names a kind of file, not a path: it maps to the
		// new-tests pattern, not the first-word pattern a path item yields.
		items = append(items, diffOwnedNewTests)
	case !labeled:
		push(strings.Fields(item)[0])
	default:
		// Both Owned files and Orchestrator files count every path-shaped
		// plain token; prose words alone own nothing.
		for _, token := range OwnedPlainPaths(item) {
			push(token)
		}
	}
	return items
}

// ownedItemRules reports whether a section shares the Owned item rules: Owned
// files and Orchestrator files do, every other section keeps its own.
func ownedItemRules(section string) bool {
	return section == "owned files" || section == "orchestrator files"
}

// diffOwnedInherit marks an "- inherit: previous brief" line in a section read.
const diffOwnedInherit = "\x00inherit previous brief"

// diffOwnedNewTests is the Owned pattern the prose items "new tests" and
// "new test files" map to. It is in-memory only: the NUL byte is not a
// path character, so it never collides with a listed file.
const diffOwnedNewTests = "\x00new tests"

// diffNewTestFile reports whether the file's name (its last slash
// segment) is a test file: *_test.go, *.test.*, *.spec.*, test_*.py or
// *_test.py.
func diffNewTestFile(file string) bool {
	base := path.Base(file)
	for _, pattern := range []string{"*_test.go", "*.test.*", "*.spec.*", "test_*.py", "*_test.py"} {
		if matched, err := filepath.Match(pattern, base); err == nil && matched {
			return true
		}
	}
	return false
}

// diffOwnedCover is diffOwnedMatch with the new-tests rule of the audit:
// the pattern the prose Owned items "new tests" / "new test files" map
// to covers a changed file only when the file is new and untracked and
// its name is a test file; a modified tracked test file still counts as
// outside.
func diffOwnedCover(pattern, file string, fresh map[string]bool) bool {
	if pattern == diffOwnedNewTests {
		return fresh[file] && diffNewTestFile(file)
	}
	return diffOwnedMatch(pattern, file)
}

func diffOwnedMatch(pattern, file string) bool {
	if pattern == diffOwnedNewTests {
		// Without the fresh-file context (the ChangedPaths delta) the
		// pattern covers by test-file name alone.
		return diffNewTestFile(file)
	}
	if pattern == diffOwnedRootPattern {
		// An absolute Owned entry that points at the recorded tree itself:
		// it covers the whole tree.
		return file != ""
	}
	directory := strings.HasSuffix(pattern, "/")
	literal := strings.TrimSuffix(pattern, "/")
	if file == literal && !directory || strings.HasPrefix(file, literal+"/") {
		// The path as written: a name with brackets ("[id].ts") is no glob
		// that matches itself, and a folder without its slash still holds
		// its files.
		return true
	}
	parts, names := strings.Split(literal, "/"), strings.Split(file, "/")
	type state struct{ part, name int }
	memo := map[state]bool{}
	visited := map[state]bool{}
	var match func(int, int) bool
	match = func(i, j int) bool {
		key := state{i, j}
		if visited[key] {
			return memo[key]
		}
		visited[key] = true
		result := false
		switch {
		case i == len(parts):
			result = j == len(names) && !directory || j < len(names) && directory
		case parts[i] == "**":
			result = match(i+1, j) || j < len(names) && match(i, j+1)
		case j < len(names):
			matched, err := filepath.Match(parts[i], names[j])
			result = (parts[i] == names[j] || err == nil && matched) && match(i+1, j+1)
		}
		memo[key] = result
		return result
	}
	return match(0, 0)
}

// diffFilesChangedTitles are the report section titles that list the files
// the worker claims to have changed, case-insensitive at any heading level
// (DJA-666): the cited check reads only inside them, so a file the report
// merely reads or cites elsewhere is never "cited unchanged". A section
// ends at the next heading of the same or a lower level.
var diffFilesChangedTitles = map[string]bool{
	"files changed":        true,
	"arquivos alterados":   true,
	"arquivos modificados": true,
	"arquivos mudados":     true,
}

// diffCitedClaims is the cited-unchanged check over the report's already
// scanned Files changed claims: a claim that names an existing file the tree
// shows unchanged. Its comparison deliberately stays the literal one.
func diffCitedClaims(tree string, claims []diffFileClaim, changed map[string]bool) []string {
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil
	}
	defer root.Close()
	seen := map[string]bool{}
	for _, claim := range claims {
		file := claim.rel
		if (!strings.Contains(file, "/") && path.Ext(file) == "") || changed[file] {
			continue
		}
		if info, err := root.Stat(filepath.FromSlash(file)); err == nil && !info.IsDir() {
			seen[file] = true
		}
	}
	out := []string{}
	for file := range seen {
		out = append(out, file)
	}
	sort.Strings(out)
	return out
}

// diffFileClaim is one entry of a Files changed section after the
// audit's path normalization: the tree-relative spelling and whether the
// entry carried the folder marker (a trailing separator). The marker stays
// apart because the cited-unchanged check compares exact files only, while
// the uncited-changed check lets an existing directory entry cover its files.
type diffFileClaim struct {
	rel    string
	folder bool
}

// diffBareItemRE matches a list item line: "- ", "* " or "1. " after
// optional indentation, capturing the rest of the line.
var diffBareItemRE = regexp.MustCompile(`^\s*(?:[-*]|[0-9]+\.)\s+(.*)$`)

// diffBareClaimToken returns the bare first token of a list item when it
// looks like a path (SOH-684): the token ends at the first space, a `: `
// or `:` at the end, or an em/en dash; one trailing `:` or `,` is stripped.
// It counts only when it contains `/` or `.` (or, on win32, a backslash
// separator), carries no spaces or backticks, and is not a URL. The caller
// runs it through the same TreeRelative normalization as a backticked
// path, so hostile spellings (escaping, absolute) are refused identically.
// A backticked first token is left to the backtick scan, which finds it
// anywhere in the item.
func diffBareClaimToken(line, goos string) string {
	m := diffBareItemRE.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	rest := m[1]
	if rest == "" || strings.HasPrefix(rest, "`") {
		return ""
	}
	end := len(rest)
	for i := 0; i < len(rest); i++ {
		switch {
		case rest[i] == ' ' || rest[i] == '\t':
			end = i
		case rest[i] == ':' && (i+1 == len(rest) || rest[i+1] == ' ' || rest[i+1] == '\t'):
			end = i
		case strings.HasPrefix(rest[i:], "—") || strings.HasPrefix(rest[i:], "–"):
			end = i
		}
		if end < len(rest) {
			break
		}
	}
	token := strings.TrimSuffix(rest[:end], ",")
	if token == "" || strings.Contains(token, "`") || strings.Contains(token, "://") {
		return ""
	}
	if !strings.Contains(token, "/") && !strings.Contains(token, ".") && !(goos == "win32" && strings.Contains(token, `\`)) {
		return ""
	}
	return token
}

// diffFileClaims scans the report's Files changed sections with the audit's
// heading, fence and forbidden rules and returns the normalized entries in
// report order — backticked paths anywhere in an item, plus a bare path as
// a list item's first token (SOH-684) — plus whether a section was
// recognized at all. Entries that normalize to nothing (outside the
// recorded tree, or an unreadable spelling) are dropped: report text never
// redirects the walk.
func diffFileClaims(tree, report string) ([]diffFileClaim, bool) {
	goos := platform.Current()
	claims := []diffFileClaim{}
	recognized := false
	inChanged, changedLevel := false, 0
	forbiddenLevel := 0
	for _, line := range diffMarkdown(report) {
		title, level := diffHeading(line)
		if level != 0 {
			// The section closes on any heading of the same or a lower
			// level (the Files changed title re-opens it right after). The
			// close never touches the forbidden state: forbidden has its
			// own scope (DJA-661 round 3).
			if inChanged && level <= changedLevel {
				inChanged = false
			}
			// Forbidden ends only on a heading of the same or a lower level
			// than the one that opened it — like any other heading, a Files
			// changed title at that level ends it; a deeper one never does,
			// and no section opening or closing ever does.
			if forbiddenLevel > 0 && level <= forbiddenLevel {
				forbiddenLevel = 0
			}
			if diffFilesChangedTitles[title] {
				// Nested examples still set the legacy citation boundary;
				// only an actionable heading enables omission checks.
				inChanged, changedLevel = true, level
				recognized = recognized || forbiddenLevel == 0
			} else if forbiddenLevel == 0 && (title == "forbidden" || title == "forbidden files") {
				forbiddenLevel = level
			}
			continue
		}
		if !inChanged || forbiddenLevel > 0 {
			continue
		}
		if token := diffBareClaimToken(line, goos); token != "" {
			if file := TreeRelative(token, tree, goos); file != "" {
				claims = append(claims, diffFileClaim{rel: file, folder: OwnedEntryIsFolder(token, goos)})
			}
		}
		for _, m := range diffTokenRE.FindAllStringSubmatch(line, -1) {
			file := TreeRelative(m[1], tree, goos)
			if file == "" {
				continue
			}
			claims = append(claims, diffFileClaim{rel: file, folder: OwnedEntryIsFolder(m[1], goos)})
		}
	}
	return claims, recognized
}

// ClaimCovers reports whether the Files changed claims cover file under goos.
// claims maps each claim, canonicalized with platform.CanonPath, to whether it
// carried the folder marker and exists in the recorded tree; file is
// canonicalized the same way, so win32 folds separators, drive and case while
// POSIX keeps case and treats a backslash as a name character. An exact claim
// covers its file whatever its marker; a folder claim covers the files under
// it through a full ancestor component, never a name prefix (src does not
// cover src2/a.go). The ancestor walk keeps the check linear in the file's
// depth instead of scanning every claim for every file.
func ClaimCovers(claims map[string]bool, file, goos string) bool {
	canonical := platform.CanonPath(file, goos)
	if _, ok := claims[canonical]; ok {
		return true
	}
	for dir := path.Dir(canonical); ; dir = path.Dir(dir) {
		if folder, ok := claims[dir]; ok && folder {
			return true
		}
		if dir == "." || dir == "/" {
			return false
		}
	}
}

// diffUncitedClaims reports the worker-attributable changed files the
// report's Files changed claims do not cite: an exact claim cites its file,
// and an existing in-tree directory claim cites every file under it. A report
// without a recognized section makes no file claims, so nothing is reported;
// a recognized section with no valid citation leaves every changed file
// uncited. The recorded tree is the only tree read, through the confined
// root, and the changed map keeps the original Git spelling of the output.
func diffUncitedClaims(tree string, claims []diffFileClaim, recognized bool, changed map[string]bool) []string {
	if !recognized {
		return nil
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return nil
	}
	defer root.Close()
	goos := platform.Current()
	index := map[string]bool{}
	for _, claim := range claims {
		canonical := platform.CanonPath(claim.rel, goos)
		folder := false
		if claim.folder {
			if info, err := root.Stat(filepath.FromSlash(claim.rel)); err == nil && info.IsDir() {
				folder = true
			}
		}
		index[canonical] = index[canonical] || folder
	}
	out := []string{}
	for file := range changed {
		if ClaimCovers(index, file, goos) {
			continue
		}
		out = append(out, file)
	}
	sort.Strings(out)
	return out
}

// diffAgentNameRE reads the agent name dispatch composes into a brief:
// "agent name `<agent>`".
var diffAgentNameRE = regexp.MustCompile("agent name `([^`]+)`")

// diffOwnedByOther maps each outside file another task owns to that
// task's agent (SOH-711). An owner must be another task of the same
// session state dir whose sidecar records the same git_tree, whose
// dispatch time is not later than this report's settle time (its mtime,
// or now when unreadable), whose agent is still in the roster and is not
// this task's own agent, and which was open during this task
// (diffOtherTaskOpen).
// Owned files come from the same diffEffectiveOwnedRead this task uses
// and coverage from the same diffOwnedCover. When several tasks cover a
// file the first owner by agent name wins. An unreadable or malformed
// sidecar of another task is skipped, never fatal: it owns nothing here.
func diffOwnedByOther(sidecar, report, agent, tree string, env platform.Env, dispatched time.Time, outside []string, freshSet map[string]bool) map[string]string {
	owners := map[string]string{}
	settle := time.Now()
	if info, err := core.StatScratchReport(report); err == nil {
		settle = info.ModTime()
	}
	sd := diffStateDir(sidecar, report)
	if sd == "" {
		return owners
	}
	roster := map[string]bool{}
	rosterNames := []string{}
	for _, row := range core.RosterRows(sd) {
		if name := strings.Split(row, "\t")[0]; name != "" && !roster[name] {
			roster[name] = true
			rosterNames = append(rosterNames, name)
		}
	}
	if len(rosterNames) == 0 {
		return owners
	}
	type candidate struct {
		agent string
		owned []string
	}
	candidates := []candidate{}
	dirs := []string{filepath.Dir(sidecar)}
	if briefs := filepath.Join(sd, "briefs"); briefs != filepath.Dir(sidecar) {
		dirs = append(dirs, briefs)
	}
	seen := map[string]bool{diffCleanPath(sidecar): true}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".dispatch.json") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if key := diffCleanPath(path); seen[key] {
				continue
			} else {
				seen[key] = true
			}
			o := read(path)
			if o == nil {
				continue
			}
			otherTree, _ := stringField(o, "git_tree")
			if otherTree == "" || platform.CanonPath(otherTree, platform.Current()) != platform.CanonPath(tree, platform.Current()) {
				continue
			}
			otherDispatched, ok := diffDispatchTime(path, o)
			if !ok || otherDispatched.After(settle) {
				continue
			}
			if !diffOtherTaskOpen(path, o, sd, dispatched) {
				continue
			}
			otherAgent := diffSidecarAgent(path, o, rosterNames)
			if otherAgent == "" || !roster[otherAgent] || otherAgent == agent {
				continue
			}
			owned, found, ok := diffEffectiveOwnedRead(path, otherAgent, o, auditOwnedSeams(env))
			if !ok || !found {
				continue
			}
			candidates = append(candidates, candidate{otherAgent, owned})
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].agent < candidates[j].agent })
	for _, c := range candidates {
		for _, file := range outside {
			if _, taken := owners[file]; taken {
				continue
			}
			for _, pattern := range c.owned {
				if diffOwnedCover(pattern, file, freshSet) {
					owners[file] = c.agent
					break
				}
			}
		}
	}
	return owners
}

// diffSidecarAgent names the agent a sidecar's task ran as: the recorded
// agent field when present, else the composed brief's agent name, else
// the longest roster name the sidecar stem starts with.
func diffSidecarAgent(sidecar string, o *jsonjs.Object, rosterNames []string) string {
	if name, ok := stringField(o, "agent"); ok && strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if text, err := diffComposedBriefRead(sidecar, core.ReadScratchReport); err == nil {
		if m := diffAgentNameRE.FindStringSubmatch(text); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	stem := strings.TrimSuffix(filepath.Base(sidecar), ".dispatch.json")
	best := ""
	for _, name := range rosterNames {
		if (stem == name || strings.HasPrefix(stem, name+"-")) && len(name) > len(best) {
			best = name
		}
	}
	return best
}

// diffStateDir resolves the session state dir of a sidecar/report pair:
// the parent of the briefs (or reports) folder, when it carries the
// roster; "" when neither location does.
func diffStateDir(sidecar, report string) string {
	candidates := []string{}
	if filepath.Base(filepath.Dir(sidecar)) == "briefs" {
		candidates = append(candidates, filepath.Dir(filepath.Dir(sidecar)))
	}
	if filepath.Base(filepath.Dir(report)) == "reports" {
		candidates = append(candidates, filepath.Dir(filepath.Dir(report)))
	}
	for _, sd := range candidates {
		if sd != "" {
			if _, err := os.Lstat(filepath.Join(sd, "agents.tsv")); err == nil {
				return sd
			}
		}
	}
	return ""
}

func diffCleanPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

// diffOtherOwnerNames is the warning form of the owned_by_other list:
// each file with its owner, truncated like diffNames past ten entries.
// diffOtherTaskOpen reports whether another task was still open during
// this task (SOH-711 round 1, F2): its report file is absent, or its
// mtime is not earlier than this task's dispatch time (equal counts as
// open). The report path follows the sidecar's own task_report
// recording where it names one outside the stable `.current.md`
// pointer, else the reports/<stem>.md of the state dir (or beside a
// scratch sidecar). An existing path whose stat fails for another
// reason counts as closed (skip), never fatal.
func diffOtherTaskOpen(sidecar string, o *jsonjs.Object, sd string, dispatched time.Time) bool {
	stem := strings.TrimSuffix(filepath.Base(sidecar), ".dispatch.json")
	candidates := []string{}
	if task, _ := stringField(o, "task_report"); task != "" {
		if strings.HasSuffix(task, ".current.md") {
			candidates = append(candidates, filepath.Join(filepath.Dir(task), stem+".md"))
		} else {
			candidates = append(candidates, task)
		}
	}
	candidates = append(candidates, filepath.Join(sd, "reports", stem+".md"))
	if filepath.Base(filepath.Dir(sidecar)) != "briefs" {
		candidates = append(candidates, filepath.Join(filepath.Dir(sidecar), stem+".md"))
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if seen[p] {
			continue
		}
		seen[p] = true
		info, err := core.StatScratchReport(p)
		if err == nil {
			return !info.ModTime().Before(dispatched)
		}
		if !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

func diffOtherOwnerNames(files []string, owners map[string]string) string {
	parts := make([]string, len(files))
	for i, file := range files {
		parts[i] = file + " (" + owners[file] + ")"
	}
	if len(parts) <= 10 {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts[:10], ", ") + fmt.Sprintf(", \u2026 (+%d more)", len(parts)-10)
}
