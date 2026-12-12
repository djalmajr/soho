package gittree

import (
	"os"
	"strings"

	"github.com/djalmajr/soho/internal/platform"
)

// diffMergeDiscounted reports which of candidates an in-progress merge
// brought in and the worker left unchanged, so the outside-Owned audit
// does not charge the worker for them. It recomputes the merge with
// `git merge-tree -z --write-tree HEAD MERGE_HEAD` (Git 2.38 or newer): a
// candidate is discounted only when it is not in conflict in that merge
// (nor still unmerged in the index), its tree entry exists in the merge
// result (or the merge deleted it and the worker did not recreate it),
// and the working tree still matches the merge result. A candidate in
// conflict — still unmerged, or resolved by the worker — and one the
// worker edited beyond the merge result stay charged.
//
// ok is false when no merge is in progress or any Git probe fails; the
// caller then keeps today's behavior and charges every candidate.
func diffMergeDiscounted(env platform.Env, tree string, root *os.Root, candidates []string) (map[string]bool, bool) {
	if _, ok := gitOutput(env, tree, "rev-parse", "-q", "--verify", "MERGE_HEAD"); !ok {
		return nil, false
	}
	// merge-tree exits 1 when the recomputed merge has conflicts, so the
	// shared gitOutput (success only) cannot judge this probe: accept
	// 0 and 1 and read the tree OID and conflict list from stdout.
	r := platform.RunCli("git", append([]string{"-C", tree}, "merge-tree", "-z", "--write-tree", "HEAD", "MERGE_HEAD"), platform.RunOptions{Env: CleanGitEnv(env), TimeoutMs: 5000})
	if r.NotFound || r.TimedOut || r.Error != "" || r.Status == nil || (*r.Status != 0 && *r.Status != 1) {
		return nil, false
	}
	mergeTree, conflicted := diffParseMergeTree(r.Stdout)
	if mergeTree == "" {
		return nil, false
	}
	unmerged, ok := gitOutput(env, tree, "diff", "--name-only", "--diff-filter=U", "-z", "--")
	if !ok {
		return nil, false
	}
	for _, name := range strings.Split(unmerged, "\x00") {
		if name != "" {
			conflicted[name] = true
		}
	}
	listing, ok := gitOutput(env, tree, "ls-tree", "-r", "-z", mergeTree)
	if !ok {
		return nil, false
	}
	inMerge := map[string]bool{}
	for _, record := range strings.Split(listing, "\x00") {
		if _, path, found := strings.Cut(record, "\t"); found && path != "" {
			inMerge[path] = true
		}
	}
	differing := map[string]bool{}
	if len(candidates) > 0 {
		args := append([]string{"--literal-pathspecs", "-c", "diff.autoRefreshIndex=false", "diff", "--name-only", "--no-renames", "-z", mergeTree, "--"}, candidates...)
		names, ok := gitOutput(env, tree, args...)
		if !ok {
			return nil, false
		}
		for _, name := range strings.Split(names, "\x00") {
			if name != "" {
				differing[name] = true
			}
		}
	}
	discounted := map[string]bool{}
	for _, file := range candidates {
		if conflicted[file] || differing[file] {
			continue
		}
		if inMerge[file] {
			discounted[file] = true
			continue
		}
		// Absent from the merge result: the merge deleted the file and
		// the worker left it deleted. A recreated or new file is charged.
		if hash, ok := contentHash(root, file); ok && hash == "missing" {
			discounted[file] = true
		}
	}
	return discounted, true
}

// diffParseMergeTree reads `git merge-tree -z --write-tree` stdout:
// NUL-separated records whose first is the result tree OID, then one
// "<mode> <oid> <stage>\t<path>" record per conflicted entry (the path
// raw, never C-quoted), ended by an empty record before the
// informational messages, which it does not parse. It returns "" when
// the first record is not a tree OID.
func diffParseMergeTree(out string) (string, map[string]bool) {
	conflicted := map[string]bool{}
	records := strings.Split(out, "\x00")
	if len(records) == 0 {
		return "", conflicted
	}
	oid := strings.TrimSpace(records[0])
	if !diffHeadRE.MatchString(oid) {
		return "", conflicted
	}
	for _, line := range records[1:] {
		if line == "" {
			break
		}
		head, path, found := strings.Cut(line, "\t")
		if !found || path == "" || len(strings.Fields(head)) != 3 {
			continue
		}
		conflicted[path] = true
	}
	return oid, conflicted
}
