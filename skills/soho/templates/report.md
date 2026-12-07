# Report — <slice name>

Role: <role> · Agent: <agent-name> · Kind: <kind> · Run: <run-id>

## Items

| # | Item from brief | State | Notes |
|---|---|---|---|
| 1 | … | [done] | … |
| 2 | … | [partial] | what is missing and why |
| 3 | … | [env] | named environment limit; exact host command |
| 4 | … | [skipped] | no capability / data / API — not stubbed |

## Files changed

- `path` — one line

## Tests and checks

- `<command>` → pass/fail (paste the relevant tail)

<!-- Optional evidence references, checked by `wait` against the worktree of the accepted dispatch; keep only the lines you claim, outside this comment:
- Test reference: `relative/path:line` → `test name`

## Mutations

- Mutation reference: `relative/path:line`
-->

## Decisions taken

- …

## Open questions for the orchestrator

- …

Use [env] only for a named sandbox/platform limit with the exact host command; an empty reason is partial. Gaps, failing checks and unverified behavior claims remain [partial].
