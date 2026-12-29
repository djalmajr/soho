# Heavy-job queue (`soho queue`)

The queue gives a heavy job — a full test suite, an end-to-end run, a long build — a turn on this machine, per OS user and across every project, so two projects' suites never run at the same time by accident. With no `queue_slots` key (the default), it starts the jobs that fit beside the running ones: each job has a weight in memory and in cores, and only what stays free for the sessions (`queue_reserve_percent`) is held back. A slot number is only the name of a file: a job takes the lowest free one, and `queue_slots` is an optional limit on how many jobs run at the same time (counted by the held slots of any number), never a fixed number of files. With no limit, a folder or a link with the name of a slot is not a running job and is skipped.

```text
soho queue run [--priority release|e2e|normal] [--label <text>] [--max-hold <duration>] [--stop] [--lock <name>]... [--alone] [--parallel] [--memory <N>M|G] [--memory-max <N>M|G] [--cores <N>] [--short] [--max-wait <duration>] [--once] -- <command> [args…]
soho queue status [--json]
soho queue weights [--json]
```

`queue run` waits for its turn, then runs the command directly (no shell) in the caller's directory with stdin, stdout and stderr inherited, and exits with the command's exit code; `queue status` shows who holds a slot and who is waiting, and never writes anything; `queue weights` shows what each repository and label has used in past runs, and never writes anything either.

## `queue run`: priority, label and order

- Priorities are `release`, `e2e` and `normal`, in that order; the default is `normal`, and any other value is a usage error (exit 2).
- Within a priority, jobs run in arrival order across projects; while waiting, the queue prints a line with the time, the position in the queue and who holds the slot.
- A `normal` job that has waited longer than `queue_aging_minutes` (default 60) competes as `e2e`, still by its own arrival time, so an aged waiter is marked `*` in `queue status` and cannot be passed forever by newer `e2e` jobs; `queue_aging_minutes=0` turns aging off.
- `--short` marks a job that takes seconds: at entry the caller writes `short` in the ticket from the record (a record with a run that ended with 0 and whose longest kept run took 60 seconds or less is short; when the record says longer, `--short` does nothing), and `--short` decides only when the record has no such run. Within the same effective priority the jobs that are short or have waited `queue_pressure_wait_minutes` since their arrival come first, by arrival among them (so a short job that arrived before an aged long job stays in front of it), then the others by arrival, and `--priority` still wins over `--short`.
- The ticket and the holder record carry `usual_wall_ms`, the median wall time of the record's runs that ended with 0 (absent with none). Every waiting line that names a job that is running adds, when it has one, `"<label>" usually takes <usual>, <elapsed> so far` (the slot, lock, repository, worktree, alone and gap lines, and a several-reasons line, once for each job that it names; an earlier waiter is not running and gets nothing; `blocked_by` in `--json` does not change), and `queue status` shows it for each holder in the text `USUAL` column and in `--json` as `usual_wall_ms`; there is no estimate of when a turn comes.
- `--max-wait <duration>` (1s to 24h, counted from arrival) gives up when the turn does not come: the ticket leaves, one line says `soho queue: gave up after <duration>; the command did not run`, and the exit code is 75; a turn in the same moment wins, and without the option there is no deadline.
- `--once` looks, before the job enters the line and again at its turn before the command starts, for a pass of this content by the rules of `soho once` (same key, age and declared variables): with a pass it prints the `soho once` line, exits 0, starts nothing, gives the slot back at its turn and measures nothing; a look-up with no pass writes nothing. With no pass the command that starts is `<this soho> once -- <command> [args…]`, by the same child path as any other command (nice value, fd 3, `--max-hold`/`--stop`, signal forwarding, turn file and measurement included), and `soho once` records the pass; under the queue the command stays in the process group of that `soho once`, so the signals of the queue, the last SIGKILL of `--stop` included, reach it (in a terminal, `--stop` signals only the process that the queue started); when the path of this program is not known, one line says so and the code is 125. A nested `--once` inside a held slot starts the same `<this soho> once -- …` directly, with no slot and no measurement. The old form `queue run -- soho once -- <command>` is measured like any other run, except that a reuse at the turn, `--check` and `--list` are not measured, and `--again` always is. `--once` with a command that is already `soho once …` is a usage error (exit 2), and `SOHO_NOWRITE=1` still refuses every `queue run`.
- `--label <text>` is only the name shown in `queue status` (and in max-hold warnings); without it, the label is the base name of the command.
- A nested call from inside a queued command runs directly without queueing again, but only when the inherited slot descriptor proves the slot is really held; the environment variable alone is not proof.
- The command starts with a `nice` value `queue_nice` (default 10, 0 to 19, 0 turns it off) above the caller's own, from its first instant, with all of its children, without running through the `nice` program, so its exit code stays its own.
- A waiter that would get a free slot waits while the machine is over its limits (`queue_max_load_per_core`, `queue_min_memory_percent`): the waiting line says `machine busy: <reason>` instead of the holder text, and the reason, not the changing number, repeats only on change or after 60 seconds. After `queue_pressure_wait_minutes` of machine-refused waiting (time behind other jobs does not count) the first in line starts anyway with one stderr line saying so, only when no job is running; while one runs, its end is what frees the machine. An unreadable machine value never holds a job and warns once per run. See "Machine configuration".

## Fit: who starts beside whom

Each job carries a weight: in memory and in cores, computed when it enters the line from its record (the highest run plus 50%) and its declaration (`--memory`, `--cores`), never less than the declared value, and written into the ticket and the holder record as `weight_memory_bytes` and `weight_cores`. With `--memory-max`, the memory weight is the measured weight when a kept run ended with 0, never above the limit, and otherwise `--memory` when given, or the default of 4 GB (1.5 times the highest failed peak when that is more), also never above the limit (see "Memory limit"). A ticket or a holder with no weight (an older soho, a record that cannot be read) counts as the default, 4 GB and 4 cores. With no job running, a job starts whatever its weight.

The capacity is what stays after the reserve: `queue_reserve_percent` (default 20, from 0 to 90) is the part of the memory and of the cores that stays free for the sessions, and the capacity is the total times (100 − reserve) over 100, never below 1 GB or 1 core. A job fits when all of these hold:

1. The weights in memory of the running jobs plus its own are not above the capacity.
2. The same for the cores.
3. The memory available now, minus what the running jobs may still grow, minus its own weight, is not below the reserve. What a job may still grow is its weight minus what its processes use now, never less than zero; the use comes from one reading of the process table, from the PID of each holder down, and counts only when the start of the process holding that PID is the one in its ticket, otherwise (a stranger, or a PID that is gone) it counts as zero use.

The available memory is `MemAvailable` on Linux and `kern.memorystatus_level` (a percentage) of `hw.memsize` on macOS, by sysctl and with no child process; swap never counts as available. On macOS the total comes from `hw.memsize` alone: without the level only the available memory is unknown. A value that cannot be read turns only check 3 off (and checks 1 and 2 with it, when the total is unreadable), with the present warning once. The checks run in the order sums, gap, then process table, so during the gap the table is never read. The process table is read only for the first job that passed every other check, at most once per round, and never for `status`, which leaves check 3 out and says so.

With a job running, the next one starts only `queue_start_gap_seconds` (default 30, from 0 to 600) after the start of the newest running one; a start in the future by more than the gap (the clock went back) is ignored, and with no job running there is no gap. The waiting line says `needs 6.0 GB and 4.5 cores; 3.2 GB and 2.0 cores are free` for a weight, `starts in 12s, after "<label>"` for the gap, and `waiting for earlier job "<label>"` for a job kept behind a big one. A waiting line prints again only when the kind of the reason or the job it names changes, and at most once in 60 seconds: the numbers (seconds left, amounts free) move at each round without reprinting. A held machine is the reason only of the first job that could start; a job behind a lock, a repository, the limit or a big job names its own reason.

A job that does not fit lets later jobs that fit go in front of it until it has waited `queue_pressure_wait_minutes` since its arrival (0: nobody goes in front). From then on nobody behind it starts, except that a job waiting for a lock, a repository or a worktree holds back only who asks for the same, so a big job always gets its turn. With the limit reached, the waiting line names the slot and the lock, repository or worktree that also holds the job back.

## Locks, alone and parallel

With more than one slot, a job can still say what it cannot share. `--lock <name>` (up to 8 times; a name has 1 to 64 characters matching `[a-z0-9][a-z0-9._:-]*`, and any other form is a usage error, exit 2) means two jobs carrying one name in common never run at the same time; names belong to the machine, not to a project. `--alone` means no other job of the queue runs with it: it waits for all the slots, and nothing starts while it runs. By default the same repository never runs twice at the same time, and the same worktree never does either; `--parallel` on both jobs lifts the repository rule for two different worktrees, never the worktree rule. The repository is the common Git folder found from the call's folder by reading `.git` (no child process); a mutation copy belongs to the repository of its `.soho-origin` marker and is a worktree of its own, and so is a folder right below `.worktrees/` with no `.git` (an rsync copy, for example), in the repository around it; a folder with no Git is a repository of its own. Both are told by the device and inode of the folder (`<dev>:<ino>`, after `os.Stat`, which follows links), not by the text of the path, so upper and lower case, links and Unicode forms give one answer; when the folder cannot be read, the resolved path is the identity as a last resort (on Windows the path stays). Tickets of an older version keep their text identity and never match by accident. Lowering `queue_slots` does not hide a holder: every existing slot lock file is scanned, a held retired slot (number at or above `queue_slots`) still counts as busy with all its names and toward the limit, and is never granted again, and `queue status` shows it while it is held. Changing the key with jobs running is safe in both directions: the running jobs are not stopped, and new grants stay inside the new limit.

Waiting jobs are read in the present order. A job held back by a name, a repository or a worktree does not hold back the ones after it, but what it asks for is taken: no later job that needs the same thing passes it. A waiting `--alone` job at the head holds back all the ones after it, so that its turn comes; behind the head, it holds back nobody. The wait for the machine (load, memory) stays as before: only the first job that could start now counts that time.

For example, two suites that both bind a fixed port:

```text
soho queue run --label "web: e2e" --lock port-9423 -- npm run e2e
soho queue run --label "api: e2e" --lock port-9423 -- npm run e2e
```

and two jobs that both drive the same test device:

```text
soho queue run --label "device: install" --lock device -- ./install.sh
soho queue run --label "device: tests" --lock device -- ./device-tests.sh
```

While a job with `screen` runs, `soho queue run --label "web: e2e" --lock port-9423 --lock screen -- npm run e2e` waits with a line naming the lock and its holder, `soho queue: waiting: position 1 of 1; lock screen held by "app: ui tests" since 14:02`, and `queue status` shows the same reason for a waiting job. A lock name counts only while its slot is held: the names are kept in the slot's lock file itself, so a slot held by a descendant after its supervisor exits keeps its names until the last holder dies. `gate.queue=on` enqueues with the repository and worktree of its folder and no names. On Windows every `soho queue` call is refused before its options are read.

## Memory limit

`--memory-max <N>M|G` (the same values as `--memory`: a whole number, from 1M to 1024G) caps one job. With it, the job's weight in memory is the measured weight, never above the limit, when a kept run ended with 0, and otherwise `--memory` or, without it, the 4 GB default (more after a failure that used more; never above the limit); `--memory` above `--memory-max` is a usage error (exit 2). On Linux the command starts with exactly `systemd-run --user --scope --quiet --expand-environment=no --unit=<unit> -p MemoryMax=<bytes> -p MemorySwapMax=0 -- <command> [args…]`, where `<unit>` is `soho-queue-<pid of soho>-<start in nanoseconds>.scope` (new for each run, never from the label or the command path). The command is found at its start, when the limit applies, and its absolute path goes to `systemd-run`; a command that does not exist still ends with 125 and the same message as with no limit. When the limit does not apply, the command starts as today, with the name as written. `systemd-run --scope` becomes the command, so the PID, the process group, the open descriptors (the slot is fd 3), the nice value, the environment and the terminal stay, and `$` and `%` in arguments are not expanded.

One probe decides, before the job enters the line, whether the limit can be applied: `systemd-run --user --scope --quiet --expand-environment=no -p MemoryMax=64M -p MemorySwapMax=0 -- <absolute path of true>`, bounded by 2 seconds. Where it cannot — not Linux, no `systemd-run`, no user systemd manager (neither `XDG_RUNTIME_DIR` nor `DBUS_SESSION_BUS_ADDRESS`; one alone is enough), a version older than 254, no `memory` in the user manager's own `cgroup.controllers`, or a failed probe — the job runs with no limit and one line on stderr says `soho queue: memory limit not applied: <reason>`; the weight follows the same rule. The probe runs only with `--memory-max`. A nested `queue run` that already holds a slot gets no scope and no probe: one line on stderr says `soho queue: memory limit not applied: inside another job`.

Past the limit, the kernel kills the process that asked for memory and systemd ends the others of the scope, and the command ends with 137 or 143. After a non-zero end, soho asks `systemctl --user show <unit> -p Result --value` (bounded by 2 seconds), after the slot is free: when it says `oom-kill`, one line on stderr says `soho queue: <label> went past its memory limit of <N>`, with `<N>` as written on the command line; the exit code does not change. Soho then runs `systemctl --user reset-failed <unit>`, so no failed unit stays. An error in either call changes nothing. The signal soho ends itself with comes after that line.

## Exit codes and signals

- The payload's own exit code is preserved.
- `125` when the command cannot start.
- `128 + signal` when the command is killed by a signal.
- While waiting (before the slot is acquired), SIGINT, SIGTERM or SIGHUP removes the ticket and exits `130`, `143` or `129` respectively, without touching anyone else's turn.
- In the foreground (soho is the foreground job of its controlling terminal), terminal Ctrl-C and Ctrl-\ reach the command directly, Ctrl-Z stops soho and the command together like any foreground job (`fg` resumes them), SIGTERM and SIGHUP sent to soho alone are forwarded to the command's pid only, and when the command dies of SIGINT or SIGQUIT soho ends by the same signal, so a calling script stops instead of looping into the next queue run.
- In the background (no controlling terminal, or soho is a background job), the command gets its own process group and SIGINT, SIGTERM and SIGHUP sent to soho are forwarded to that group; soho then exits normally with `128 + signal`.
- `124` when `--stop` ends the command past the max hold (below), `75` when `--max-wait` expires before the turn (above), and `2` on usage errors or an invalid machine value; `1` when the queue state itself cannot be read or taken.

## The slot and its descendants

The slot is a lock descriptor the command inherits (fd 3), so the slot stays held while `queue run` or any descendant of the command that inherited the descriptor is alive — even if the `queue run` supervisor is killed — and frees when the last holder dies; a descendant that detaches and keeps running in the background therefore keeps holding the slot. `queue status` then shows the slot `held` without a holder: when the command exits normally the supervisor removes the holder record (text `-` cells, JSON `{"slot":n,"held":true}`), and when the supervisor itself was killed the surviving record names the supervisor's pid, not the descendant's.

## Max hold

- The configured limit is `queue_max_hold_minutes` (default 60; `0` disables it), and `--max-hold <duration>` overrides it for one call (`1s` to `24h`, or `0` to disable for that call).
- Past the limit, the default is warning only: a line goes to stderr naming the label, how long the slot has been held and the limit, and it repeats every 15 minutes while the command keeps holding the slot; `queue status` likewise shows the hold as over the limit.
- `--stop` (only with a non-zero effective limit, from `--max-hold` or the configuration) makes the limit end the run instead: at the limit soho prints why it is stopping, sends SIGTERM (to the command's pid in the foreground, to its process group in the background), waits a 10-second grace, then sends SIGKILL, and exits `124` even if the command exits during the grace — except that in the background the grace ends as soon as the process group is empty, and a SIGTERM to soho during the grace (or a SIGINT, in the background; a foreground Ctrl-C reaches the command itself) kills the group (the pid, in the foreground) at once and exits `128` plus the signal number instead of `124`.

## `queue status`

Text output is a `SLOT STATE PRIORITY LABEL PROJECT PID SINCE LOCKS WEIGHT USUAL` table (a free slot shows `-` cells), a blank line, a `machine:` line with the 1-minute load, its limit and the memory state (with `holding: <reason>` when the machine would hold the next job now), then a `capacity:` line with the capacity, the reserve and what is free after the held holders' weights (ending with `check 3 not applied`, which status leaves out), then either `waiting: none` or a `POS PRIORITY LABEL PROJECT PID AGE LOCKS WEIGHT` table in effective order, with an aged waiter's priority marked `*` and a `* aged` footnote when any waiter is aged, followed by one line per waiting job naming what holds it back (for example `waiting for lock screen, held by "web: e2e"`). With no limit and nobody running, there is no slot row and the text says `running: none`.

With `--json`, the output is one object: `schema` (1), `slots` (0 is no limit), `holders` (one per slot: `slot`, `held`, and when held also `priority`, `label`, `project`, `pid`, `since` as RFC 3339, `age_seconds`, `max_hold_seconds`, `over_max_hold`, `locks`, `alone`, `parallel`, `weight_memory_bytes`, `weight_cores` and, when the holder has one, `usual_wall_ms`), `waiting` (in effective order: `position`, `priority`, `aged`, `label`, `project`, `pid`, `arrival` as RFC 3339, `age_seconds`, `locks`, `alone`, `parallel`, `blocked_by`, `weight_memory_bytes` and `weight_cores`), `machine` (`load_one_minute`, `load_limit`, `cpus`, `memory`, `holding` and `reason`; unreadable values are `null`, never zero, and `memory` is `"unknown"` when unreadable), and `capacity` (`memory_bytes`, `cores`, `reserve_percent`, `free_memory_bytes` and `free_cores`; unreadable values are `null`, never zero).

`queue status` is read-only in both forms — it creates and removes nothing, runs under `SOHO_NOWRITE=1`, on either transport and outside Herdr — and exits 0, or 2 on usage errors, or 1 when the snapshot cannot be read; `queue run` refuses `SOHO_NOWRITE=1` because it writes tickets and slot records, and both commands run before the transport guard, so both work on the legacy TUI and on native Core (`hc`) alike, and `capabilities` reports `"queue":1`.

## Usage measurement and weights

A `queue run` that takes a slot of its own measures the command, and keeps the result: the wall time, the processor time (`UserTime` + `SystemTime` of the `ProcessState`, which carries the descendants that were waited for), and the peak of the memory. A nested call that runs directly is not measured. The peak is the highest sum of the resident memory of the command and its descendants, read every 2 seconds and once right after the start; descendants are found by parent PID, and in background mode every process of the command's group counts too. A PID that is a descendant now, or a member of the group in background mode, counts even when its start is another than the one seen before; the start and the group of a seen PID decide only for a PID in neither of those. The peak is never less than `ru_maxrss` of the `ProcessState` (bytes on macOS, kilobytes on Linux). Shared pages count more than once: the error is to the safe side. The cores used are the processor time over the wall time, with the wall time never less than 1 second.

The process table is read with `/bin/ps -axo pid=,ppid=,pgid=,rss=,lstart=` on macOS (2-second limit, fixed locale) and from `/proc/<pid>/stat` on Linux; never the command line or the environment of a process. The measure never costs the command anything: an error of any kind in the measure or in the record changes no output, no exit code and no signal, and prints nothing; the end waits for the measure for 200 ms at most, after the slot is free and with no more signals sent to the command.

The record is written only after the slot is released, so a locked record never holds the next job back. The record's key is the repository and the label. The repository is the resolved path of the common Git folder — the folder itself with no Git, the `project=` of the marker for a mutation copy — not a device or inode number, so two worktrees of one repository share a record. The record is `<queue dir>/weights/<sha256 of repository, NUL, label>.json`, with `schema` 1, `repo`, `label` and `runs` (newest last: `ended` in UTC RFC 3339, `wall_ms`, `cpu_ms`, `peak_bytes`, `exit`). The folder is 0700 and the file 0600, written whole through a temporary file and a rename, only regular files of the user, no links; a lock keeps two writers of one record apart, and when it is not free in 1 second the measure is dropped. Only the 10 newest runs stay; a run that did not end with 0 is kept only when its peak or its cores are above all the others, so ten quick failures do not make a heavy job look light. At a write, records not changed for 90 days leave, and above 500 records the oldest leave.

`--memory <N>M|G` (a whole number, from 1M to 1024G) and `--cores <N>` (from 0.1 to 1024, at most one decimal) say what the caller declares; any other form is a usage error, exit 2. Both go into the ticket and the holder record as `memory_bytes` and `cores`, which an older reader ignores. The weight of a job is the highest value of the kept runs plus 50%, and never less than what was declared; a record with only failures makes the weight never less than the default (4 GB and 4 cores); with no record it is what was declared, and with neither it is 4 GB and 4 cores. A measure never replaces a declared value that is higher, because a Docker container runs outside the tree of the command and the measure does not see it. At enqueue the caller computes the weight from the record and the declaration and writes it into the ticket and the holder record as `weight_memory_bytes` and `weight_cores`; the fit checks decide who starts beside whom from those numbers (see "Fit: who starts beside whom").

`soho queue weights [--json]` lists the records: repository, label, number of runs, highest peak, highest cores, longest and last wall time, and the weight. Text is a table, newest first; JSON is `schema` 1 and `weights`, with the number of skipped records in `skipped` (and one line in the text). It only reads, works with `SOHO_NOWRITE=1`, and skips a record it cannot read; text from a record goes to the terminal cleaned, as in `queue status`.

## Machine configuration

The ten keys are read from the user configuration file only — never the project file, the session layer or the environment. So `soho config set <key> <value>` and `soho config unset <key>` work on the user file for them, and `config set --project` refuses one (exit 2). And `soho config get <key>` prints exactly what the queue reads, including the defaults; an invalid value exits 2 naming the key.

| Key | Default | Meaning |
|---|---|---|
| `queue_dir` | empty | Queue state directory; empty selects `$XDG_STATE_HOME/soho/queue` when `XDG_STATE_HOME` is absolute, else `~/.local/state/soho/queue`; a leading `~` expands from the user's home, and a relative path is invalid. |
| `queue_slots` | `0` | Optional limit on how many heavy jobs run at the same time for this user, counted by the held slots of any number; `0` is no limit. |
| `queue_aging_minutes` | `60` | Minutes a `normal` waiter waits before competing as `e2e`; `0` disables aging. |
| `queue_max_hold_minutes` | `60` | Minutes a slot may be held before the max-hold warning (or `--stop`); `0` disables it, otherwise 1 to 1440. |
| `queue_max_load_per_core` | `1.5` | 1-minute load average limit per logical CPU: over the limit means load greater than this times the CPU count; `0` disables the load check, otherwise a decimal from 0 to 100. |
| `queue_min_memory_percent` | `10` | Minimum `MemAvailable` percent of `MemTotal` on Linux; `0` disables the memory check, otherwise a whole number from 0 to 90. On macOS the system memory-pressure level decides instead (over the limit when it is not normal) and the number only says on or off. |
| `queue_pressure_wait_minutes` | `5` | Maximum minutes one ticket waits for the machine (only machine-refused time counts); `0` turns the whole machine check off, otherwise a whole number from 0 to 1440. |
| `queue_nice` | `10` | Nice delta over the caller's own value when the command starts; `0` turns the priority change off, otherwise a whole number from 0 to 19. |
| `queue_reserve_percent` | `20` | Part of the memory and of the cores that stays free for the sessions: the capacity is the total times (100 − reserve) over 100, never below 1 GB or 1 core; a whole number from 0 to 90. |
| `queue_start_gap_seconds` | `30` | Minimum seconds between two starts while a job runs, measured from the newest running start; a whole number from 0 to 600. |

The machine values are read with no child process: Linux reads `/proc/loadavg` and `/proc/meminfo`, macOS reads `vm.loadavg`, `kern.memorystatus_vm_pressure_level`, `hw.memsize` and `kern.memorystatus_level` through sysctl. `soho pressure --json` reports the same inputs in its `machine` object (`load_one_minute`, `cpus`, `memory`, `memory_available_percent`, `memory_total_bytes`, `memory_available_bytes`).

Because the default directory lives under the user's own home, each OS user on the machine has a separate queue and separate slots by default.

## The turn file: waiting does not eat the check's limit

`soho gate <prefix> <duration> -- <command>` gives its child `SOHO_TURN_FILE=<prefix>.turn`. A program that has to wait for a turn writes there `waiting <RFC 3339 time>` and, at its turn, `running <RFC 3339 time>`, each time through a temporary file in the same folder and a rename, so a reader sees the old line or the new one, never a part. A program that does not wait writes nothing. While the file says `waiting`, the gate's limit stops; at `running` it starts from zero, once, and a later `waiting` changes nothing. A file that is not one of the two lines, a link, or over 1 KiB counts as no file, and the gate removes an old turn file of the same prefix before it starts. The wait itself has its own limit of 2 hours: past it the gate ends the child as in a normal limit (exit 124), as `not-run` with the reason `no turn in the queue after 2h0m0s`. The gate's `<prefix>.result.json` carries `queue_wait_ms` (0 when there was no wait).

`soho queue run` writes the file when the variable is set: `waiting` only when it does not get the slot in the first try and `running` once it has the slot, before it starts the command. A nested call that already holds the slot writes nothing, and a file that cannot be written gives one warning while the job goes on. The command never sees `SOHO_TURN_FILE` (it is taken out of its environment, like `SOHO_QUEUE_HELD`). With `gate.queue=on` the gate writes the same file while it waits for its slot. `soho wait` and `soho accept` move the deadline of a child terminal's result poll while the file says `waiting` and restart it at `running`.

## Worker discipline

Run `soho queue run …` in the foreground: the queue blocks until the slot frees, and the call returns when the command ends. Never background it and sleep a fixed long time instead; if a background run is unavoidable, read its log every minute so a finished or failed run is noticed promptly.

## Migrating a project queue script

Soho ships no shell script, so a project that has its own `heavy-run.sh` (or similar) keeps the script and replaces its body with the one line that delegates to the queue, keeping whatever label and argument conventions the script already has:

```sh
exec soho queue run --priority normal --label "${label:-heavy}" -- "$@"
```

Use `--priority release` or `--priority e2e` where the script runs release or end-to-end suites, and set `label` from the script's own arguments.

Prefer calling `soho queue run` directly in briefs instead of through a wrapper. `--priority` is optional and `normal` is the default. A project-local queue and `soho queue` do not see or exclude each other, so migrate every caller to the new queue together rather than mixing both on the same machine.

## Platforms

The queue is supported on macOS and Linux; on Windows all three subcommands print `soho queue: not supported on Windows yet` and exit 2, with Windows support tracked separately.
