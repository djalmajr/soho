# Numbered tasks

A numbered task is work one agent asks for in another project, stored in the local database with a number, a project root, a title and an optional list of needs. A `dispatch` also makes a task for its worker, so the same number names the work in the queue and in `soho task`. Nothing about a task needs Herdr or a configuration file to read it.

The forms are `soho task create "<title>" [--project <dir>] [--needs <n>]...`, `soho task list [--project <dir>] [--all] [--done] [--json]`, `soho task show <n> [--json]`, `soho task take <n>`, `soho task finish <n> [--failed]`, `soho task give-back <n>` and `soho task cancel <n>`, with every option allowed before or after the arguments. What follows `--` is the title, also when it starts with dashes. `create`, `take`, `finish`, `give-back` and `cancel` need a caller: a worker, named from its roster row, or the orchestrator, whose holder is `@orchestrator` in the session state folder that `dispatch` resolves for the same terminal, including a child terminal of a registered orchestrator, which uses the parent's session. The state folder must already exist and nothing creates it; when that resolution fails for any reason the command exits 3 with one message saying what failed and to run `soho init` first. A caller with a registry hint whose name or pane is not in that roster is not the orchestrator: it exits 3 saying the roster of that session does not have it. `list` and `show` work for anybody and make no caller resolution.

`--project <dir>` is made absolute and resolved to the project root, the same way `dispatch` resolves it, and the folder must exist; without it the project is the one of the current folder. `list --all` shows every project and refuses `--project`; by default done tasks are hidden, and `--done` shows them too. Writes print one JSON line, `list` and `show` without `--json` print text, and `list` with no database prints `no tasks` and creates nothing.

The state is computed at the read and never written: `todo` waits to be taken, `waiting` has a need that is not finished, `in-queue` is held and its command waits in the heavy queue, `testing` is held and its command holds a queue slot with the test mark, `working` is held otherwise, and `done` has finished, failed or been canceled. `take` holds the task for two hours, and the caller that already holds it renews the same claim. `finish` and `give-back` use the claim the caller holds, and `cancel` is open to any agent on a task nobody holds.

Exit codes are 0 on success, 2 for wrong use, 3 for no such task or no session, 4 for a database that is locked, damaged, newer or cannot be written, and 17 when the task is held by another, waits for its needs, is done or the claim was lost. `SOHO_NOWRITE=1` admits `list` and `show` and refuses the rest, as with the other writing commands.

Asking another project for work looks like this, from project A for project B:

```sh
soho task create "review the new auth flow" --project ../B --needs 7
soho task list --project ../B
```

Handing an existing task to a worker looks like this, from the orchestrator of the project that holds it:

```sh
soho dispatch worker brief.md --task 7
```

`--task <n>` takes task `n` for the worker itself after the waits for the worker and before anything is published or sent, then hands it to the worker after the send with the brief's key, keeping the task's title and `created_by`. A task `@orchestrator` of this session holds is moved to the worker instead, on the claim number the check read; a task a worker holds, this one included, refuses with exit 17. A dispatch that sends nothing gives a task that was free back to To do and moves one `@orchestrator` held back to `@orchestrator`, with the claim number grown. A task that a worker holds goes back to To do when that worker is released without a report (`soho release <agent>`). An orchestrator that takes a task to do it itself keeps it by using soho or by `soho task take <n>` again. `soho status` and `soho wait` renew the tasks of `@orchestrator` of their state folder, at most once in five minutes for each run and with no output. `--task` with `--amend` is wrong use (exit 2).
