# Agent startup and workspace trust

Workspace trust and tool approvals are separate decisions. A CLI can accept `approvals=full` and still ask whether it may load configuration, hooks, extensions, or other resources from a new working directory. A disposable worker copy is a new directory and can therefore trigger a first-use prompt even when the original repository is trusted.

## Current behavior

Herdr starts the interactive CLI in the worker pane. If the CLI does not become ready, soho reports `blocked_at_startup` and exits with code 7 while keeping the pane available for inspection. This generic startup failure does not submit the trust dialog. With `trust_cwd=on`, soho answers agy's folder question with one Enter (see [Agy](#agy)). There is a dedicated Grok trust-dialog guard; there is no equivalent verified adapter for every supported kind.

While Cursor was an active kind, the native Go CLI also checked its startup on every operating system: a launch-only screen, failed or empty read, workspace trust dialog or clipped trust screen did not prove readiness. It kept the pane available and reported the startup evidence instead of claiming that Herdr's idle status alone proves a drawn interface; the Cursor trust dialog also announced the enabling of the MCP servers configured for the workspace, so the block covered that dialog as well. In 0.5.0 Cursor and Gemini are retired kinds and new launches are refused before a pane, so these per-kind checks no longer run for them; the generic blocking above still observes startup for the active kinds, without granting workspace trust or establishing an adapter for every kind.

The separate wait-loop setting `auto_approve` is not a workspace-trust policy. With it enabled, the loop may submit an unclassified blocked dialog using a default key. If a workspace or hook trust dialog reaches that path, the answer can grant and persist trust. Keep this setting off for fresh-directory startup until typed dialog handling is available; it must not be presented as support for trusting a newly created directory. This audit did not exercise that path for every native CLI.

Some current approval mappings also include project-resource decisions: Claude full enables all project MCP servers (the retired Cursor adapter additionally granted workspace `--trust` in its edits/full mappings). The proposed policy must address those couplings explicitly. Enabling Claude project MCP servers does not accept its separate workspace trust dialog.

## Agent matrix

This audit was performed on 2026-10-05. Installed help, source, binary strings, and sanitized configuration schemas were inspected. These observations do not establish interactive startup behavior for every agent or every release. No shared trust store was changed.

| Kind | Inspected version | Workspace trust mechanism | Current soho support and limits |
| --- | --- | --- | --- |
| Claude | 2.1.289 | A workspace trust dialog is separate from `--permission-mode`. The inspected client records acceptance under `projects.<directory>.hasTrustDialogAccepted` in `~/.claude.json`. | Tool approval mapping is present. A new disposable copy can still stop at the trust dialog. Do not use print mode as a replacement for the interactive worker. |
| Codex | 0.160.0 | `projects.<path>.trust_level` accepts `trusted` or `untrusted` in user configuration. Project configuration, hooks, and rules are gated by trust. Hook approval can also be a separate prompt. | Tool approval mapping is present. Workspace trust and hook trust are not equivalent to the sandbox or approval policy. The exact native prompts were not exercised in this audit. |
| Grok | 1.0.46 | A directory trust question and `~/.grok/trusted_folders.toml` were identified locally. | A dedicated startup guard recognizes the trust question and protects it from an ordinary task prompt. Do not infer a native trust flag from binary strings. |
| agy | 1.2.15 | A project trust dialog was identified in the installed binary. | The persistent store, inheritance rules, and a safe noninteractive grant remain unverified. `trust_cwd=on` answers the question on the screen; see [Agy](#agy). |
| Gemini (retired in 0.5.0) | Not installed | Official documentation describes trusted folders and a session-specific `--skip-trust` option. | Local help and interactive behavior were not verified; the adapter audit stopped here and no trust setting was ever asserted. New launches are refused after the retirement. |
| Cursor (retired in 0.5.0) | 2026.09.28-64d2043 | The inspected CLI exposes `--trust`; workspace trust metadata was identified at `.cursor/.workspace-trusted`. | The then-current edits/full approval mapping included `--trust`, and ask mode could still require a workspace decision. New launches are refused after the retirement. |
| Pi | Standalone 1.0.3 | Project resources can require trust. `--approve` grants trust for one run; `--no-approve` ignores those resources. `~/.pi/agent/trust.json` uses canonical paths and the nearest ancestor entry. | Decision inheritance and resource discovery are separate: once trusted, Pi collects ancestor `.agents/skills` up to the Git root, or the filesystem root when no Git boundary exists. A grant for an exact cwd alone does not confine that resource search. |
| OpenCode | 1.18.30 | No folder-trust dialog was identified in this inspection; the observed approval mechanism concerns tools and `--auto`. | This is not proof that every version or installation has no startup dialog. Unknown prompts remain unsupported rather than receiving an invented answer. |

The Codex configuration key is documented in the [official configuration reference](https://developers.openai.com/codex/config-reference/). Pi documents project-resource trust in its [security guide](https://pi.dev/docs/latest/security) and flags in its [CLI reference](https://pi.dev/docs/latest/cli). Gemini describes session grants in its [trusted-folders documentation](https://geminicli.com/docs/cli/trusted-folders/). Installed behavior takes precedence when a published reference describes a different release.

## Agy

Agy 1.6 asks "Do you trust the contents of this project?" in each folder that it has not seen, so each new worktree asks. `spawn` handles the question for a fresh start and for the reuse of a worker that still shows it, on native Core and on the legacy transport.

With `trust_cwd=on` (the default), `spawn` sends one Enter when all of these are true:

- the complete question is at the bottom of the screen, with both options and the key hint, and with no text over it; in a pane that this spawn opened on the legacy transport, the shell line that ran agy may be over it;
- "Yes, I trust this folder" is the selected option;
- the folder on the screen is the worker's folder (as given or with its symlinks resolved) or the main root of its repository;
- that root passes the same checks as for Codex and Claude: a repository of the current user, and not the home folder or one above it;
- a second reading, taken right before the key, is equal to the first.

The screen can still change between that second reading and the key; soho does not lock the terminal. After the Enter, `spawn` waits for a ready screen inside the same start time, and never sends another key. If the question is still there at the end, the start is blocked.

What makes a start ready depends on what the transport said first:

- When Herdr or the Core said that the worker is not ready, only agy's composer makes it ready: the line that starts with `>` between two horizontal rules at the bottom of the screen. Any other screen that soho does not know, such as an update prompt, ends with exit 7, and `spawn` prints it.
- When it said ready, the composer after the Enter or after "Signing in..." is enough. Without a composer, the same text must stay on the screen for one second.

On the legacy transport, `herdr agent start` can hold a start that waits on the question until its own time ends. For agy it gets only a part of `--timeout`: `spawn` keeps a quarter, at least 5 seconds and at most half, for the question. The total does not change.

In every other case, and with `trust_cwd=off`, `spawn` sends nothing. It exits 7 with `blocked_at_startup`, keeps the terminal, and prints one line with the worker, the reason, what was sent, and the command that accepts the question: `hc keys <terminal> enter`, or `herdr agent send-keys <name> enter` on the legacy transport.

"Signing in..." is not a block: `spawn` goes on reading until the start time ends, and only then exits 7 with that reason. The login selector ("Select login method:") blocks at once.

A new spawn that would open a worker beside an agy worker of the same role, folder and session that is blocked at its start opens nothing: it exits 7 and names that worker and the next step. `--fresh` opens another one.

No one has verified that `--dangerously-skip-permissions` skips the folder question, so soho does not rely on it.

## Standalone executable resolution

After replacing a global package with a standalone installation, an existing shell can retain an old executable path or command cache. Check `command -v pi` and `pi --version` inside the pane that will launch the next worker. A check in the orchestrator's shell does not verify another pane.

Herdr 0.9.1 starts the canonical `pi` executable for kind `pi`; its installed `agent start` help does not offer an executable-path override. Prepare a pane that you own before starting the agent: put the standalone executable directory first in that pane's PATH and clear its shell command cache (`rehash` in zsh). `herdr pane split --env PATH=<prepared-path>` can prepare a new pane without editing global shell configuration. Existing workers should finish before their CLI is replaced. Do not rerun an installer merely to fix stale resolution.

## Proposed support

This section is a design proposal, not a configuration interface that has shipped.

1. Classify startup blocks as workspace trust, hook trust, authentication, update, or unknown, and expose the classification in structured CLI results. Keep the existing exit codes and the available pane for inspection.
2. Define workspace trust separately from tool approval. The default remains interactive. An optional allowlist matches only an explicitly named canonical launch directory, with no wildcard or automatic parent grant. Matching the cwd is not a resource-loading sandbox: each adapter must also verify the native project-resource search boundary.
3. Add an adapter only after validating the installed agent's native mechanism and effective resource scope. For Pi, require a verified Git resource boundary at the granted directory, or leave the adapter unsupported; a copy without that boundary must not receive a session grant that loads ancestor skills. Prefer a verified session grant only when its effective resource scope satisfies the policy. Do not seed vendor trust stores or submit an assumed default choice. (Agy is the exception that shipped: the choice is read from the screen, not assumed.)
4. Keep unknown, authentication, update, and hook-trust dialogs outside generic auto-approval. Verify both the native working directory and any directory displayed in the dialog immediately before a trust action.
5. Keep Claude's project MCP-server approval classified separately from workspace and hook trust. (The Cursor workspace `--trust` coupling this item named is gone with the kind's 0.5.0 retirement.) Implement policy and classification once in the shared native Go CLI rules; plugin entrypoints must delegate to them. Test fresh copies, symlinks, inherited native decisions, ancestor skill loading with and without a Git boundary, unrelated prompts, stale panes, and unsupported versions in disposable fixtures.
