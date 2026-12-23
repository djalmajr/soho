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

## Behavior changes

Omit this section when the task removed no condition, behavior guard or assertion and disabled or removed no test. Otherwise, one dash bullet per change, with the exact repository-relative path, the line number before the change (for a removed test, the line of its name; for a disabled test, the line of the skip itself after the change), and a nonempty visible description:

- `path/to/file.go:42`: the retry path no longer repeats a write after a timeout
- `path/to/file_test.go:18`: test skipped on Windows, which has no such signal
- `path/to/old_test.go:7`: test removed with the command it covered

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
