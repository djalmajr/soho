package dispatch

import (
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

// OwnedReadingPrompt adds the block "Owned files as soho reads them:" to a
// composed prompt when the brief's Owned files section needs it
// (gittree.OwnedReading); otherwise the prompt comes back unchanged. tree and
// previous are the worktree and the inherited list that this dispatch records
// in its sidecar, so the block and the settled audit give the same list.
func OwnedReadingPrompt(prompt, body, tree string, previous []string, ctx *core.Config, env platform.Env) string {
	aliases, _ := ParseBriefLintAliases(core.Cfg(ctx, "brief_lint_aliases", "", env))
	paths, needed := gittree.OwnedReading(body, tree, aliases["Owned files"], previous, env)
	if !needed {
		return prompt
	}
	return gittree.AddOwnedReading(prompt, paths)
}
