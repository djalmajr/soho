package reviewctx

import (
	"errors"
	"regexp"
	"strings"
)

// Ancestry answers whether a base commit is outside the history of a head
// commit. The zero value means "no" and also "not proven": a caller warns
// only on NotAncestor.
type Ancestry struct {
	NotAncestor bool
	// MergeBase is a full commit id, empty when the two commits share no
	// history.
	MergeBase string
	// Others counts the further merge bases of a criss-cross history.
	Others int
}

// AncestryGit runs one read-only Git command for ProbeAncestry. status is the
// exit code of a command that ran to its end, and -1 for one that did not
// start, was cut off or has no exit code.
type AncestryGit func(args ...string) (stdout string, status int)

var ancestryCommitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// ProbeAncestry compares two resolved commit ids. Only exit 1 of
// `merge-base --is-ancestor` in a repository with its whole history proves
// that base is not an ancestor: a shallow clone can lack the commits that
// link the two, so it stays unproven, like every Git failure.
func ProbeAncestry(git AncestryGit, base, head string) Ancestry {
	if _, status := git("merge-base", "--is-ancestor", base, head); status != 1 {
		return Ancestry{}
	}
	if shallow, status := git("rev-parse", "--is-shallow-repository"); status != 0 || strings.TrimSpace(shallow) != "false" {
		return Ancestry{}
	}
	out, status := git("merge-base", "--all", base, head)
	if status == 1 && strings.TrimSpace(out) == "" {
		return Ancestry{NotAncestor: true}
	}
	bases := strings.Fields(out)
	if status != 0 || len(bases) == 0 {
		return Ancestry{}
	}
	for _, id := range bases {
		if !ancestryCommitID.MatchString(id) {
			return Ancestry{}
		}
	}
	return Ancestry{NotAncestor: true, MergeBase: bases[0], Others: len(bases) - 1}
}

// runnerAncestry is ProbeAncestry over the pack's own Git runner, so the
// answer reads the same repository and objects as the pack.
func runnerAncestry(git GitRunner, base, head string) Ancestry {
	return ProbeAncestry(func(args ...string) (string, int) {
		out, err := git.Run(args...)
		if err == nil {
			return out, 0
		}
		var failed *CommandError
		if errors.As(err, &failed) {
			return "", failed.Status
		}
		return "", -1
	}, base, head)
}
