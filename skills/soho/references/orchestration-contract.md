# Orchestration contract

Tool-agnostic rules for delegating work to other agents. This skill's scripts and role prompts encode them; the orchestrator is responsible for the rest.

## Before delegating

1. **Ask direction before proposing.** An ambiguous product decision is a one-line question to the human, never a long document.
2. **Decompose yourself.** The orchestrator that owns the context defines slices, interfaces, and order. Never outsource the top-level plan to an agent that starts without context.
3. **One slice = disjoint files.** Each agent gets the list it owns and the list it must not touch. Two agents in one file is deferred conflict.
4. **Shared resources arrive ready.** Translation catalogs, small stores, global constants: the orchestrator delivers keys/values in the brief, or a single agent owns them for the batch.

## The contract of each task

5. **Contract, not description.** Goal, owned files, forbidden files, local sources by path, applicable project rules, checks the worker may run, and the report format.
6. **Per-item report with five states:** `[done]` / `[partial]` / `[env]` / `[skipped]` / `[decision]` + reason. The brackets are what `wait` counts: a report with `[partial]` items is flagged. "Skipped because the capability/data/API does not exist" is a correct answer; pretending is the only wrong one.
7. **No dead triggers.** A button, tab, command, or shortcut without real capability behind it is skipped and reported, never stubbed.
8. **No global validation mid-flight.** Parallel agents run only checks on their own files; the full suite, the formatter, and global gates run once at integration.

## Brief checklist (lessons from real failures)

A worker that has to guess will guess — and a simpler model guesses more. Every item below was a real gap in an orchestrator's brief that cost a review round or a rewrite. Reread the brief as the worker before dispatching: any place where you would have to choose is a gap.

- **Expected result, acceptance criteria, decisions made.** State what exists at the end, how each criterion is proved (the command and the expected output), and every name, format, text and value the worker must not choose.
- For flows that publish, retain, prune or delete state, include the optional `Failure matrix` section; state which cases have local fixtures and which need operational proof.
- Include the checkpoint-after-gates rule: once every listed check passes, stop proving; report external limits as `[partial]` with evidence and leave scope-widening tests as open questions.
- **Rules as exact predicates, each with a counterexample.** "A segment that *is* a family name decides the family (`my-router/anthropic/x` → anthropic; `anthropic-proxy/x` → unknown)" — not "a segment that is a family prefix", which a worker reads as *starts with*.
- **A grep used as a criterion anchors what it looks for.** "`grep -n slice` finds nothing" was meant for a process label in comments; the worker also rewrote every `.slice()` call (one into a mutating `.splice()`) to satisfy it. Write the pattern that matches only the target (`// .*\bslice\b`, a word in a test name) and say what must not change.
- **Every option the user can pick has its exact semantics.** An option label ("2 panels") without the configuration it maps to gets invented, and the invention can silently drop the user's other choices.
- **Non-functional invariants, not only output.** For a rewritten file: its mode is kept (new private files 0600), the temp file sits next to the target (a temp dir on another filesystem breaks the rename), and nothing is deleted before the replacing rename. For anything interruptible: what happens on Ctrl-C / TERM, including children and grandchildren, and in sandboxes where `ps`/`pgrep` are denied (signal process groups instead of listing processes). Platform paths (Windows `.cmd` shims, `%APPDATA%`, `path.join`). Secrets never copied into output.
- **Input validation for every flag:** missing value, another flag in the value's place, incomplete combinations (`--model` without `--kind`), zero or negative numbers.
- **Contracts cover metadata too.** Assert file modes, temporary-file cleanup and exit codes as well as content.
- **One slice covers one mechanism.** The size alone does not decide; the practical context limit still does — a six-item brief pushed a worker to 90% of its context window and later turns got slower and sloppier, eight decisions inside one mechanism ran well, and eleven across queue and credential did not.
- **Reports with the same cause become one slice.** Write the cause in the brief, not the list of symptoms: the failures that share a mechanism are one brief, and the symptoms are its acceptance criteria.
- **A named mutation in the brief is an obligation like a gate.** The report lists each one with the test that failed for it; the mutation that did not run is `[skipped]`, never silence.
- **Which checks, when.** A slice runs only its own tests, once per runner, while iterating and before the report; the full matrix runs once, at the end of a multi-slice effort, not per slice and not again in each review. Repeated full runs (three rounds per slice, plus the reviewer's) were most of a slice's wall time.
- **A resume brief says "you implement".** Handing over another worker's unfinished files as "a draft to check yourself" made a worker delegate a read-only audit and edit nothing. Say it plainly: edit the files, finish the criteria, run the slice's tests.
- **Never reproduce a defect to pass a test.** When an expectation requires a known bug, document the intended contract and prove the corrected behavior with a focused test; say so in the brief before the worker meets it.
- **Tests never hang.** Bound every subprocess with a context deadline and WaitDelay where inherited pipes can keep it open. Use native Go executable fixtures, own their entire process trees and clean only registered children. A timeout or leaked child is a failed gate, not evidence of completion.
- **A UI slice is done after a browser smoke.** A builder in a sandbox usually cannot open a browser: a routing mistake in a web app passed its tests and only broke in the orchestrator's smoke. Before a UI slice counts as done, the orchestrator or an `inspector` opens the touched screens.
- **Small writes with XML-tool-call models.** Ask for one file per call and a few hundred lines at most per call. A `settled-no-report` whose screen shows raw tool-call text is a malformed call, not a finished worker: tell it nothing was written and to continue in smaller writes.
- **First-run dialogs in new directories.** A fresh worktree or temp folder can trigger a CLI's folder-trust prompt; tell the user or use a folder already trusted. A CLI that crashes at start shows it in its pane — read the pane before blaming the transport.
- **One obligation per line.** `Expected result` lists each obligation on its own line (the role, the gate, the claim, the limit); a single running paragraph makes the worker decode which numbers are facts to prove and which are context.
- **Work still in flight is named with its state.** A slice that reads or reports on work not yet finished (an active amendment, another worker's slice) names it on its own line with its state, such as "amendment T100525 active: do not call it finished", instead of leaving the worker to infer the state from missing reports.
- **Facts verified when the brief is written.** Flags, versions and endpoints come from `--help` or the source at that moment; CLIs update themselves between sessions.
- **When the brief does not decide,** the worker marks the item `partial`, lists the gap and the options, and continues. The orchestrator answers the gap as a decision in the next brief — never by leaving it to the worker again.
- **An in-flight brief changes through an amendment, not a new prompt.** A worker that is busy, or already reported, does not get a rewritten brief or a hand-rolled `herdr agent prompt`: the amendment goes in its own file and is sent with `dispatch <agent> amend.md --amend`, which gives it a new report that the wait watches while the pane keeps the current task. SoHo refuses `mechanical`, `backend`, and `docs` briefs for read-only roles before dispatch (exit 2). A `Type: ui` brief with no owned paths can go to a read-only review role such as `reviewer` or `inspector`. Other read-only roles refuse `Type: ui`, and any declared owned path makes a brief an edit request. Use an edit `--role` for a non-OMP worker, spawn an edit-role OMP worker for a managed OMP worker, or remove the edit request. An explicit `--role` whose managed policy differs from a managed OMP worker's verified opening policy is refused before any send, task or roster change (exit 2); spawn a new worker with that role or release the old one. `--amend --role <role>` replaces the task's role instructions without changing the roster; `--amend` alone inherits the open task's recorded role, with a roster fallback for legacy dispatches, and active collaborations still refuse role changes.

- **Dispatch requires lane membership when lanes are enabled.** A worker's roster role and the effective role of the brief must each belong to a lane. An unassigned role exits 3 before any prompt or task write. With `--no-wait`, the refusal is a single JSON line with `wait_status: "error"`, `cause: "role-without-lane"`, and the refused `role`. Add that role to an effective lane with `lane.<name>.roles`.

## Fragile resources

9. **Export per slice, to local files.** Prototypes, slow MCPs, remote APIs: never in one big batch, never in a long loop inside a REPL.
10. **One browser profile per agent**; serialize visual verification when there are many agents.

## Integration

11. **Fixed order after N parallel deliveries:** repo formatter → workspace typecheck → project gates → full suite → end-to-end smoke on touched surfaces. Only then commit.
12. **Review before any push.** An implementer's self-report is not a review. It pays: across one multi-slice port every review found a real defect the implementer's own tests had passed (a session reused with the wrong model, a cleanup that would drop the whole roster on a malformed answer, a parser that read a field wrong). **Fix checks go to the same reviewer.** After fixing its findings, send the fix list to the reviewer that found them, with a report path of its own: it still has the context, so the check is short. **Parallel workers in one checkout** get disjoint files. When a shared file is unavoidable (an entry point both slices extend), give each worker its own worktree, or separate the slices at commit time: rebuild the shared file from `HEAD` plus only this slice's lines, stage that blob (`git hash-object -w` + `git update-index --cacheinfo`) without touching the other worker's working copy, and run the slice's tests on an exact copy of the index (`git checkout-index -a --prefix=<tmp>/`) before the commit.
13. **Say what was proved, not more.** "No regression observed in <tests + smokes>", never "zero regressions". What was skipped is not covered.
14. **Each delegated slice produces its own report file** in the initiative's directory when one exists.

## Orchestrator edits

15. **Re-read before each surgical edit** in a file that may have changed.
16. **Bulk mechanical edits go to a cheap agent with an exact contract**; the main model keeps decisions and integration.
17. **Small tasks stay with the orchestrator.** One or two files, no product decision, a few dozen lines, docs, config, a question, a quick verification: doing it beats briefing it. If writing the brief takes longer than the change, make the change. Product code the orchestrator writes still gets a reviewer before push.
18. **Surveys go to a scouter.** Reading many files, another repo, or several tools' conventions to inform a decision is research, not orchestration; the orchestrator briefs a `scouter`, reads the report and decides. Doing the survey itself spends the context that integration needs later.

## Roles (model-independent)

| Role | Responsibility | Must not be |
|---|---|---|
| Orchestrator | decompose, contract, integrate, decide | the one implementing slices |
| Implementer | one slice, per-item report | the one validating the whole repo |
| Reviewer | concrete findings anchored to file:line, before push | an implementer's self-report treated as review |
| Visual QA | screenshots in both themes, findings | the one fixing |
| Tasker | rename, move, insert keys — exact contract | a decision maker |
