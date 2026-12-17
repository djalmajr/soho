package spawn

// SOH-793: the worker's own codex app-server refuses --profile ("--profile
// only applies to runtime commands"), so a codex spawn or reopen on the
// native transport whose effective native args carry a profile flag would
// only fail after the terminal opens. The flag is refused before any
// terminal opens, any roster row or state write; the legacy transport keeps
// passing -p through to the codex runtime command unchanged.

import (
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// codexProfileRefusal is the fixed one-line refusal text of SOH-793.
const codexProfileRefusal = "spawn: codex -p/--profile is not supported on transport=hc: the worker's own app-server cannot load a profile; pass the provider as -c model_provider=... and -c model_providers.<id>={...}, or use --config-dir with a CODEX_HOME whose config.toml defines it"

// refuseCodexProfileOnHC refuses, with exit 2, a codex spawn or reopen on
// transport=hc whose effective native args (the configured args.<kind>,
// role.<role>.args, lane.<name>.args and the args after --) carry a codex
// profile flag before the "--" prompt delimiter. Other kinds and the legacy
// transport return without effect. The check runs from the single call site
// in cmdSpawnPrepared, next to the codex exemption of the -c/--continue
// guard, so spawn, reopen and the reopen preflight all refuse there before
// resolveSpawnName, the caller gate, any transport call and any state write.
func refuseCodexProfileOnHC(kind, lane, role string, tail []string, ctx *core.Config, env platform.Env, cwd string) {
	if kind != "codex" || env.Get("SOHO_TRANSPORT") != "hc" {
		return
	}
	tokens := append(strings.Fields(ConfigNativeArgs(kind, lane, role, ctx, env, cwd, nil)), tail...)
	if message := codexProfileArgError(tokens); message != "" {
		platform.Die(message, 2)
	}
}

// codexProfileArgError returns the SOH-793 refusal when tokens carry a codex
// profile flag, and "" otherwise. Only tokens before a "--" prompt delimiter
// count: everything after it is prompt data. The flag forms are "-p <name>",
// "--profile <name>", "--profile=<name>" and the attached "-p<name>". A "-p"
// or "--profile" token that is another flag's value (the token after -c,
// --config, --enable, --disable or --model) is that flag's value, never a
// profile flag; a plain value token such as the "p=1" of "-c p=1" is not a
// flag at all and never matches.
func codexProfileArgError(tokens []string) string {
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if token == "--" {
			return ""
		}
		if !strings.HasPrefix(token, "-") || token == "-" {
			continue
		}
		switch token {
		case "-c", "--config", "--enable", "--disable", "--model":
			// The next token is this flag's value, never a flag of its own.
			i++
			continue
		}
		if token == "-p" || token == "--profile" || strings.HasPrefix(token, "--profile=") ||
			(len(token) > 2 && strings.HasPrefix(token, "-p")) {
			return codexProfileRefusal
		}
	}
	return ""
}
