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

## Generated data

Omit this section when the report creates or changes no data file. A fixture needs no item in this section. Otherwise, one item per data file, naming its origin or marking it synthetic as the brief asked:

- `out/data.jsonl`: from `data/raw.csv`, with `go run ./cmd/convert`
- `out/synthetic.csv`: synthetic, asked by the brief

## Behavior changes

Omit this section when the task removed no condition, behavior guard or assertion and disabled or removed no test. Otherwise, one dash bullet per change, with the exact repository-relative path, the line number before the change (for a removed test, the line of its name; for a disabled test, the line of the skip itself after the change), and a nonempty visible description:

- `path/to/file.go:42`: the retry path no longer repeats a write after a timeout
- `path/to/file_test.go:18`: test skipped on Windows, which has no such signal
- `path/to/old_test.go:7`: test removed with the command it covered

## Changed values

Omit this section when the task changed no value that other files can repeat. Otherwise, one bullet per old value, numbers included. `wait` never prints these values, but this report does: name a secret by its place, not by its text. After the old value, or on a line of `## Sweep`, name each use that stays with its reason:

- `116` → `117`
- removed `old-id`: `docs/history.md:12` describes the old release

## Tests and checks

- `<command>` → pass/fail (paste the relevant tail)

<!-- Optional evidence references, checked by `wait` against the worktree of the accepted dispatch; keep only the lines you claim, outside this comment:
- Test reference: `relative/path:line` → `test name`

## Mutations

- Mutation reference: `relative/path:line`
-->

## Test layers

Omit this section when the project has no `VALIDATION.md`. Otherwise, one top-level bullet per layer in the form `- <layer>: PASS|FAIL|NOT RUN|BLOCKED|n/a|CI-only`, with `: <reason>` after FAIL, NOT RUN, BLOCKED and CI-only. Evidence of a layer (commands, logs) goes in bullets indented under its line by two columns or more; `wait` skips them.

## Obligation mutants

Omit this section when your role changes no code or tests. Otherwise, one bullet per suppression mutant in the form ``- <behavior>: <mutation> → killed by `<test>` (<log path>)``. Name every killing test in backticks. One line that names the log of the whole section replaces the log of each item.

## Decisions taken

- …

## Open questions for the orchestrator

- …

Use [env] only for a named sandbox/platform limit with the exact host command; an empty reason is partial. Gaps, failing checks and unverified behavior claims remain [partial].
