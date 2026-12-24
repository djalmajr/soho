package herdr

import (
	"context"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// accountLegacy looks for the session files of an assistant in the account of
// a worker (SOH-997). The herdr CLI still runs with the caller's environment:
// a worker with another HOME runs in the same herdr.
type accountLegacy struct {
	transport.LegacyTransport
	env, account platform.Env
}

// WithAccount is base with the Claude and Copilot session files resolved in
// the folders that account names. The pi path comes whole from herdr and needs
// no folder. Native Core resolves none of these files: base stays as it is.
func WithAccount(base transport.LegacyTransport, env, account platform.Env) transport.LegacyTransport {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return base
	}
	return accountLegacy{LegacyTransport: base, env: env, account: account}
}

func (l accountLegacy) ClaudeTranscriptPath(ctx context.Context, target transport.Target) transport.Reply[string] {
	return transport.Reply[string]{Value: claudeTranscriptPathOf(target.ID, l.env, l.account, ctxArgs(ctx)...), Valid: true}
}

func (l accountLegacy) CopilotSessionPath(ctx context.Context, target transport.Target) transport.Reply[string] {
	return transport.Reply[string]{Value: copilotSessionPathOf(target.ID, l.env, l.account, ctxArgs(ctx)...), Valid: true}
}

func (l accountLegacy) CopilotReceiptProbe(ctx context.Context, target transport.Target, marker, secondMarker, token string) transport.Reply[int] {
	return transport.Reply[int]{Value: copilotReceiptProbeOf(target.ID, l.env, l.account, marker, secondMarker, token, ctxArgs(ctx)...), Valid: true}
}
