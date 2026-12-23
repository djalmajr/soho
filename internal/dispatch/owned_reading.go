package dispatch

import (
	"os"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// OwnedReadingPrompt adds the block "Owned files as soho reads them:" to a
// composed prompt when the brief's Owned files section needs it
// (gittree.OwnedReading); otherwise the prompt comes back unchanged. The tree
// and the inherited scope are the ones the settled audit will use: the
// declared worktree, else the worker's directory, and the previous task's
// scope — for an amendment, what the current task's sidecar recorded.
func OwnedReadingPrompt(prompt, body, sd, agent, workerCwd, cwd string, amend bool, prior *jsonjs.Object, ctx *core.Config, env platform.Env) string {
	tree := DeclaredWorktree(body)
	if st, err := os.Stat(tree); err != nil || !st.IsDir() {
		tree = workerCwd
	}
	if tree == "" {
		tree = cwd
	}
	var previous []string
	if prior != nil {
		current, _ := prior.Get("current")
		if report, _ := current.(string); report != "" {
			sidecar := gittree.Sidecar(sd, report)
			if !amend {
				previous, _ = gittree.PreviousOwnedWithPointer(sidecar, agent, tree, prior)
			} else if fields := gittree.Fields(sidecar); fields != nil {
				if recorded, _ := fields.Get("git_tree"); recorded != nil {
					if s, ok := recorded.(string); ok && s != "" {
						tree = s
					}
				}
				value, _ := fields.Get("git_previous_owned")
				items, _ := value.([]any)
				for _, item := range items {
					if s, ok := item.(string); ok {
						previous = append(previous, s)
					}
				}
			}
		}
	}
	aliases, _ := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	paths, needed := gittree.OwnedReading(body, tree, ownedBriefSectionLines(body, aliases), previous, env)
	if !needed {
		return prompt
	}
	return gittree.AddOwnedReading(prompt, paths)
}
