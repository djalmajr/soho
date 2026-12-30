# Brief — <slice name>

Role: <role> · Agent: <agent-name> · Run: <run-id> · Report language: <pt-BR|en>
Worktree: `<absolute path>` — this line feeds review author measurement (`soho stats --by author-model`): it counts in the review's and the implementer's brief alike, including when the slice has no worktree of its own (declare the project root)
<!-- A correction round names the review to answer with a `Review: <absolute path>` line outside fenced code (after Worktree:, the path between backticks when quoted, else the first field; a relative or malformed path is absent); the report then carries a `## Review responses` section with one line per finding of that review, and the wait counts what is left unanswered. Omit the line for every other brief. -->
<!-- A brief names each input with one `Input: <path>` line at column 0 outside fenced code, one path per line, relative to the `Worktree:` or absolute; `lint` warns (never refuses) when the path does not exist or names an empty folder. A worker whose input is missing stops with `BLOCKED` naming what is missing and creates no output file. -->
<!-- A review brief adds a `Baseline: <ref>` line outside fenced code naming the ref the reviewer compares against; lint warns when a Type: review brief lacks it. -->
<!-- A review brief tells the reviewer to carry one `Facts: reach=<v>; impact=<v>; baseline=<v>` line inside each finding, after the line that opens it (closed values and the level table in references/review-severity.md); `soho wait` derives the level from the facts and warns when the declared level is another one. -->
<!-- An implementation brief may add a `Test layers: <names>` line outside fenced code, naming the VALIDATION.md layers the slice touches; dispatch tells the worker to mark the others `n/a: <why>`, and wait does not warn about NOT RUN in the others (FAIL and BLOCKED still warn). -->
<!-- A review brief names the implementer's brief (its path or task pointer) under Sources; without it, the review marks every finding's origin `unknown`. -->
<!-- A brief may add `Verify: <command> → <expected>` lines outside fenced code, starting at column 0: the format of acceptance criteria that a command checks. The last ` → ` or ` -> ` separates the command from the expected result; `ok` means exit 0, `exit <0-255>` that exit code, and any other expected result is literal text (an `exit` with one field outside 0-255 is malformed); a malformed line is a lint fault (`brief_lint=warn` warns, `strict` refuses). For a module in a subdirectory of the worktree, the line runs `go -C <dir relative to the Worktree> test ...` — the `-C` dir resolves against the same `Worktree:` root the line runs in, with no new syntax. A `Hard verify: <command> → <expected>` line has the same grammar and must pass: otherwise `wait`, a blocking `dispatch` and `accept` exit 16, whatever the report says; use it only with an edit role, because a read-only role and a collaboration never run it. Heavy commands warn outside the queue: an unfiltered whole suite, a `cargo` test/nextest run/clippy/build with `--workspace` or `--all`, `playwright test` or `e2e run` with no file, `e2e explore`, `tear test`, or a prefix the project declares in `queue.heavy`. Write a heavy command as `soho queue run --label <name> -- <command>` or leave it to CI; the composed prompt then gives the shell tool a 2-hour limit, and a wait in the queue is not a failure. Omit the lines for every other brief. -->
<!-- A brief may add scope lines outside fenced code, starting at column 0: `Scope query: <command>` — one query per line, the command starting with `git grep` or `git ls-files`, carrying only the option allow-list and relative pathspecs; `Removes: <ident>[, <ident>…]` — the identifiers the slice removes, comma-separated and trimmed; `Sweep: report|fix-owned` — at most one, bounding the `sweep`: `report` (the default) only reports outside `Owned files`, `fix-owned` may fix what it finds inside them. `Changes: <ident>[, <ident>…]` — the identifiers whose semantics or contract change, comma-separated and trimmed, under the same identifier rule as `Removes:`; `Round trip: <writer> → <reader>` (also `->`) — the criterion runs the real reader on what the real writer wrote, and a backend brief that speaks of writing state without the line warns; `Oracle: <what is compared>; out: <what is left out>` (`fora:` accepted in place of `out:`) — names the compared surface when the criterion claims an equivalent result, and a brief without the line warns. The lint runs the queries in the brief's tree and faults the paths they find outside `Owned files` (`brief_lint=warn` warns, `strict` refuses); a `sweep` asked for without a `Sweep:` line warns. Example lines a real brief writes at column 0 outside fenced code: `Scope query: git grep -l <term>` and `Sweep: report` — write your own in their place. Omit the lines for every other brief. -->
<!-- A brief may add a `Variants: <the neighboring variants>` line outside fenced code: an edit brief that speaks of parsing or matching and carries no `## Class variants` section uses it to declare its variants in one line; `Variants: n/a: <reason>` waives the lint suggestion. -->
<!-- A brief may add a `Read-only proof: <what measures it>` line outside fenced code: a brief whose Goal or Expected result claims a read-only mode (--check, --dry-run, --plan, "não grava") and carries no `Verify:` line uses it to name the criterion that proves the target files are untouched; `Read-only proof: n/a: <reason>` waives the lint suggestion. -->
<!-- A brief may add a `Runner proof: <what only the runner proves>` line outside fenced code: a brief whose Owned files include a CI job file (.github/workflows/ or .gitlab-ci.yml) uses it to list what only the CI runner proves and to check the job's triggers cover the files the new step validates; `Runner proof: n/a: <reason>` waives the lint suggestion. -->

<!-- Before dispatching, reread this brief as the worker and run the checklist in references/orchestration-contract.md § Brief checklist: any place where the worker would have to choose is a gap. One slice covers one mechanism; the size alone does not decide. A change to a brief already in flight is its own file, sent with `dispatch <agent> amend.md --amend` — never a hand-rolled prompt. -->

<!-- The risk tables in references/risk-tables.md list the cases to test for each kind of slice (protected routes, parsers, messages, locks, processes, state on disk and others). Copy the rows that apply, then delete this comment. -->

## Goal

One paragraph. What must be true when you are done.

## Decisions already made

What the worker must not choose: names, interfaces, formats, user-facing texts, values, exit codes. Each rule as an exact predicate with one example that matches and one that does not. Invariants that are not visible in the output (file mode, atomic replace, behavior on interrupt, platform paths).

## Expected result

What exists and is observable at the end: files, commands, output, behavior.

## Acceptance criteria

1. <criterion> — proved by `<command>` → `<expected output>`
2. …

<!-- Example Verify lines for this section — uncomment the pattern and write your own (the grammar is in the comment at the top of this template): -->
<!-- Verify: <command filtered to the touched package> → ok -->
<!-- Verify: <command expected to fail, filtered to the touched package> → exit 1 -->
<!-- Verify: soho queue run --label <name> -- cargo clippy --workspace → ok -->

## Failure matrix (only when the slice publishes, retains, prunes or deletes state)

<!-- Delete this section for any other slice. -->
One executable fixture per step boundary of publish → prune/delete → retry:

- [crash] a crash between publish and prune/delete: what must survive
- [retry] the same step repeated or retried after a failure: the result converges
- [clock] the clock goes backwards between runs: nothing still needed is pruned

Say which items have local proof (fixtures) and which need operational proof.

## Risk markers (Type: backend)

<!-- Delete this section for every Type but backend. -->
One line per marker; say `n/a: <reason>` for a marker the slice truly does not carry.

- [boundary] limits, empty input, sizes, encodings at the edge of the slice
- [lifetime] what the slice opens or starts, who closes it, and what happens on timeout
- [shared] state other processes or callers touch, and how it stays consistent
- [identity] who owns each thing, how the caller is checked, and what a reused id does
- [hostile] input built to break it: links, paths outside the tree, control characters

## Input and response (Type: security)

<!-- Delete this section for every Type but security. -->
List the inputs, built hostile where it matters, and the expected response.

| Input | Expected response |
|---|---|
| <the input, hostile where it matters> | <what the slice does about it> |

Order of checks: <which check runs first, and what a caller who cannot see the resource gets; or `n/a: <reason>` when the slice refuses nobody>. A test pins this order.

## Process lifecycle (only when the slice starts processes)

<!-- Delete this section for any other slice. -->
- Processes: which ones the slice starts
- Whole tree: how the children and grandchildren are stopped too (a process group, a job object)
- TERM to KILL: when KILL follows TERM, and the bound
- Readiness: how it is proved after the port is bound, and what happens when the process exits after it

## UI lifecycle (Type: ui)

<!-- Delete this section for every Type but ui. -->
One line per marker; say `n/a: <reason>` for a marker the slice truly does not carry.

- [async] loading, late, failed and repeated states
- [test-env] what the test environment does not reproduce

## Mutations (Type: backend or security)

<!-- Delete this section for every Type but backend and security. -->
One row per rule the slice adds or changes: the mutation (what the rule stops doing) and the case that must fail when it does. Say `n/a: <reason>` on the first line when the slice adds no rule worth mutating.

| Mutation | The case that must fail |
|---|---|
| <what the rule stops doing> | <the test or check that must fail, named> |

Give each mutant run and its control a per-run timeout (five minutes, or about twice the control's time; the stack's equivalent elsewhere); a run that reaches it fails as `killed by timeout` with the mutant named, and its processes are stopped before the next run.

## Runner proof (only when the slice creates or edits a CI job)

<!-- Delete this section for any other slice. -->
The report lists under `## Runner proof` what only the runner proves: system libraries, sandbox limits, shell expansion on the runner.

## Model test rounds (only when the slice tests against an engine, e2e or a model)

<!-- Delete this section for any other slice. -->
Same build and conditions as the app; a model step only where the app has an `await` or a task boundary, citing `file:line`; no interleaving the app does not produce; liveness beyond terminal states; PASS only after two rounds — a fresh volume, then a second round without re-seed. The report carries `## Model test rounds` with one line per round.

## When the brief does not decide

Do not choose. Mark the item `partial`, list the gap and the options you see under open questions, and continue with the other items. Never invent names, endpoints, flags, credentials, URLs or requirements. Never invent data, measurements, records or results: a missing input is `BLOCKED` with the name of what is missing, and the output file is not created; synthetic data only in a test fixture, or when the brief asks for it; outside a fixture the file and the report say that it is synthetic.

<!-- Scope lines declare the queries the lint runs against `Owned files` before dispatch; the worker runs them again as its first step before editing (the grammar and the example lines are in the comment at the top of this template). -->

## Owned files

<!-- read-only roles (the reviewers, the inspector) may omit this section; the dispatch lint skips it for them -->
<!-- A list, one path or glob per item; a note only after an em dash, and a note owns nothing. Only list items own files: a sentence here owns nothing. `src/ (tests)` owns the whole folder: write `src/*_test.go`. No comma list and no brace expansion: `src/lib/{a,b}.ts` is two lines. A path with a space goes in backticks. -->
<!-- `- inherit: <absolute path to a brief>` copies that brief's Owned files entries at dispatch (backtick the path when it contains spaces); a nested inherit there is dropped with a warning. -->
- `path/to/file.ts` — what changes here
- `path/to/new-file.test.ts` — new

## Forbidden

- Write files only inside the declared worktree and this job's report directory. Redirect test scratch directories and tool caches into the worktree's `.tmp/<task>/` if they would otherwise write elsewhere. Resolve symlinks before writing and check that the resolved destination is inside one of those directories.
- Do not create or modify interpreter or executable wrappers or symlinks to work around a check. If the environment blocks a check, report it as `[env]` with the exact command and output so the orchestrator can handle it.
- `src/lib/i18n/messages/*` — keys are delivered below, do not edit
- Anything under `src/server/auth/` — owned by another slice
- No commit, push, tag, or PR. The orchestrator owns git.

## Sources (local paths, read before editing)

- `docs/adr/0002-….md` — decision that constrains this slice
- `src/feature/existing-thing.ts:40-120` — pattern to follow
- `planning/<initiative>/business/<rule>.md#RULE-ID` — rule to satisfy

## Project rules that apply

- Code in English; user-facing copy via i18n keys only.
- Failing test before implementation for behavior changes.
- <any repo-specific rule copied verbatim here>

## Shared resources delivered ready

```ts
// i18n keys to reference (already added by the orchestrator)
issues.detail.linkProject = "…"
```

## Checks you may run

- <the exact focused check commands for this project and slice>
- Run only this slice's focused tests while iterating and before the report. Run the project's full gates once at the end of the effort, not for every slice.
- After a late edit, run only the tests of the package that changed. Run the complete gate of this brief once, on the final tree.
- Do NOT run the formatter or e2e.
- Give every test subprocess a bounded timeout; every branch of a fake CLI must handle its arguments explicitly.
- UI slices: say who runs the browser smoke (you, when you can open a browser; otherwise the orchestrator or an `inspector` after your report).
- Tests that open a local port (a fake server, a local database, a workers runtime) do not run inside the Codex sandbox (`listen EPERM`): mark them `partial`; the orchestrator runs them.
- A check that needs a live service (a cluster, a database, containers): say whether the worker may start one. By default it may not — it marks the item `[partial]` and the orchestrator runs the check. Name the exact check: a client-side dry run misses what the server validates (for Kubernetes, `kubectl apply --dry-run=server --validate=strict`).
- Write one file per tool call, a few hundred lines at most per call; grow a larger file with follow-up edits.

## Non-goals

- <explicit thing that looks adjacent but is out of scope>

## Report

Write Markdown to `<report-path>` using the format in `templates/report.md` (per item: `[done]` / `[partial]` / `[skipped]` + reason). An unfinished item is [skipped], never silence. When finished, reply with only that path.
