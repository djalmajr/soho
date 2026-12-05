package doctor

import (
	"fmt"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
)

// doctorBackgroundBinding warns, without removing anything, about the
// bindings `soho bind` recorded under the state root (a terminal that is
// gone or was reused, or a file that does not read) and, in a Claude Code
// background job under transport=hc that has no valid binding, repeats the
// instruction the refusal gives. Nothing runs outside transport=hc, and a
// process without CLAUDE_JOB_DIR — a foreground session — makes no external
// call for a binding and gets no binding warning: the terminal reads and
// the expiry warnings run only inside the job they diagnose.
func doctorBackgroundBinding(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if core.TransportMode(ctx, env) != "hc" {
		return
	}
	if !core.BackgroundJob(env) {
		return
	}
	root := core.StateRootPath(ctx, env, cwd)
	for _, entry := range core.ListBinds(root) {
		session := textutil.SanitizeCause(entry.Session)
		if entry.Err != nil {
			s.Warning(fmt.Sprintf("bind %s: %s; run soho bind again", session, textutil.SanitizeCause(entry.Err.Error())))
			continue
		}
		if !core.BindLive(env, entry.Record) {
			s.Warning(fmt.Sprintf("bind %s: terminal %s is gone; run soho bind again", session, textutil.SanitizeCause(entry.Record.Terminal)))
		}
	}
	inherited := env.Get("HC_TERMINAL_ID")
	if inherited == "" || core.CallerCheckMode(ctx, env) == "off" {
		return
	}
	if _, ok := core.BoundTerminal(root, env); ok {
		return
	}
	s.Warning("bind: " + core.BackgroundJobInstruction(inherited))
}
