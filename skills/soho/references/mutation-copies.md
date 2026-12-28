# Mutation copies

## Safely enter a mutation copy

`mutation-copy` also supports native `transport=hc`: use the actual `HC_TERMINAL_ID` and the configured HC transport without legacy pane variables. The same central copier runs its isolation guard before registration; registration resolves the native session and roster owner and remains best effort, including the existing permission-error queue and warning behavior. This support does not admit other unsupported HC commands. The copy includes tracked and nonignored new files; ignored files remain excluded, and `--exclude` and `mutation_copy_exclude` retain their existing filtering policy. Explicitly exclude any nonignored local evidence directories that should not enter a copy.

Set `copies_dir` to an absolute path or `~/` path to place automatic copies there instead of TMPDIR; missing directories are created with mode 0700, and `gc` scans both locations. A project whose tests refuse untrusted paths fails inside a copy under a shared world-writable directory (`/tmp`, mode 1777): `doctor` warns when TMPDIR is set to one, and an unset TMPDIR (the system default) stays quiet.

A copy that you made without a worker (owner `-`) is released from the terminal that made it with `soho copies release <path>`; `gc` keeps it while that terminal lives and prints the command (when a newer terminal got the address, `gc` says so instead, and the copy is yours to delete by hand after checking). When a report settles, `wait` warns about each copy of the worker over `copy_warn_mb`. A large copy of another project shows its worker and terminal in `gc --verbose`, and in `gc` and `doctor` when the disk is low: ask that owner, because soho never removes it.

`soho mutation-copy` defaults to one JSON line with `copy`, `source`, `files`, `excluded` and `links`. The additive boolean `--print-path` prints exactly the final resolved absolute native copy path followed by one newline, the same path as the JSON `copy` field. Capture this mode when entering a copy; the default JSON is not a directory path. Warnings and registration messages stay on stderr, registration remains best effort after the same guards, and either mode has empty stdout on failure (exit 1 for a failed guard, 2 for usage/refusal, 4 for a copy I/O error). A duplicate `--print-path`, a value or an equals-form exits 2. Path mode refuses resolved paths containing CR or LF before copying contents, writing an origin marker or registering; destination preparation may already have created a directory, which is removed only when the command created it. An existing caller-owned empty destination is retained. JSON mode retains its existing path support.

For a build that reads a sibling directory, use `soho mutation-copy --link ../shared=<absolute target> --print-path` with the absolute target substituted and quoted as needed. Automatic placement accepts up to three leading `../` segments followed by a relative path with no `.` or `..` components. The largest number of leading segments determines how many trailing source path components the copy keeps below the automatic root. For `../shared`, the worktree is at `<root>/<worktree name>` and the dependency link is at `<root>/shared`. Path mode prints the nested worktree and JSON mode adds `root` alongside `copy`. Use the root for copy registration or removal and the nested worktree for `mutation-guard` and directory entry. During creation, Soho checks the link target and confines link creation to the root. The standalone guard scans from the worktree and checks its normal build inputs, including ancestor Cargo configuration when applicable. Its symlink scan does not walk sibling links. Omit `--dest` when requesting this layout.

## Prepare a mutation copy with copy.setup

Declare `copy.setup` when a project's checks need installed dependencies: a mutation copy carries tracked and nonignored new files, so ignored installed dependencies (such as an install tree) do not enter it, and a check that imports them fails in the copy unless they are linked in with `--link` or installed there.

- Set the key in the project file (`.agents/soho.conf`) only, as one line of shell, for example `copy.setup=bun install --frozen-lockfile`; the environment never supplies the command, and neither do the user or session layers.
- Create the copy with `soho mutation-copy --print-path --prepare` (with `--link` or `--exclude` as needed); `--prepare` runs the declared command as `sh -c <command>` in the copy — the nested copy when a sibling `--link` layout placed it — as an owned process tree, never on stdout, so `--print-path` still prints only the copy path.
- `--prepare` without a declared `copy.setup`, or without `sh` on `PATH`, exits 2 before any copy is created; `--prepare-timeout <seconds>` bounds the run (1 to 3600 seconds, default 600 seconds / 10 minutes) and is a usage error without `--prepare`; without `--prepare` a declared `copy.setup` runs nothing and soho prints one stderr line saying to add `--prepare`.
- The command's merged output goes to a log file with mode 0600 at `<state dir>/prepare/<copy root base>-<short hash of the copy path>.log`; its path is printed on stderr and, in the default JSON mode, reported as `prepare_log` with `prepare_exit` (0 after a successful run; both fields are omitted without `--prepare`).
- A signal delivered to soho itself cancels the run, ends the setup's whole process tree, and takes the failure path below; a non-zero exit, a signal that ends the setup, the timeout, or a process tree that cannot be proved ended exits 6 with `mutation-copy: prepare failed (<reason>); log: <path>` on stderr, keeps the log, and removes a copy the command itself created (a caller-owned `--dest` is kept), so fix the command and rerun.
- After a successful prepare run the isolation guard runs again before the path is printed, because the command could have written anything into the copy; a guard failure there exits 1 as on an unprepared copy.
- `--prepare` does not provide Git in the copy: the copy still carries no `.git`, so a check that needs repository history does not gain it from the prepare run.

Run the following sequence as a POSIX shell script from the source worktree. Every failure explicitly stops the script; it does not rely on `set -e`. Keep the variables quoted so spaces, Unicode and literal shell metacharacters survive. If the project requires a build-output setting, point it inside the captured copy before running the guard. Make edits only after the final directory change, using paths relative to the copy or rooted at `copy_dir`, never the saved source.

```sh
source_dir="$PWD"
copy_dir="$(soho mutation-copy --source "$source_dir" --print-path)" || {
    printf '%s\n' 'mutation-copy failed' >&2
    exit 1
}
if [ -z "$copy_dir" ] || [ ! -d "$copy_dir" ]; then
    printf '%s\n' 'captured copy is not a nonempty directory path' >&2
    exit 1
fi
soho mutation-guard "$copy_dir" --source "$source_dir" || {
    printf '%s\n' 'mutation-guard failed' >&2
    exit 1
}
cd -- "$copy_dir" || {
    printf '%s\n' 'entering the copy failed' >&2
    exit 1
}
# Only now edit files in the copy.
```

Use the equivalent PowerShell script on Windows. Capture stdout alone, check each native command's exit code immediately, and use literal-path operations with terminating errors so brackets and other metacharacters are preserved. Set any required build-output setting inside the captured copy before the guard. Make edits only after `Set-Location` succeeds, using absolute literal paths rooted at `$copyDir` and terminating edit errors; do not rely on relative paths for subsequent file operations.

```powershell
$sourceDir = $PWD.Path
$copyDir = & soho mutation-copy --source $sourceDir --print-path
if ($LASTEXITCODE -ne 0) { throw 'mutation-copy failed' }
if ([string]::IsNullOrEmpty($copyDir) -or -not (Test-Path -LiteralPath $copyDir -PathType Container -ErrorAction Stop)) {
    throw 'captured copy is not a nonempty directory path'
}
& soho mutation-guard $copyDir --source $sourceDir
if ($LASTEXITCODE -ne 0) { throw 'mutation-guard failed' }
Set-Location -LiteralPath $copyDir -ErrorAction Stop
# Only now edit files in the copy.
```

Run `soho mutation-copy` in the worker's own shell environment, as started by `soho spawn`: that environment carries what registration needs (`SOHO_REGISTRY_DIR`, `SOHO_AGENT`, and on native Core `HC_TERMINAL_ID`), so `soho release <worker>` removes the copy. Isolate the environment only for the commands you run inside the copy (tests with a temporary `HOME`, for example), never for `mutation-copy` itself. Even when stderr says `mutation-copy: copy not registered (…); remove it yourself when done` — a dropped `SOHO_*` environment leaves the row unable to reach the state dir — the copy's `.soho-origin` marker still attributes it to you, and `soho release <worker>` (or `--force`) removes it with the release; say in your report that the copy went unregistered.

The guard checks isolation when invoked; it does not reserve paths against later filesystem changes. These sequences require successful capture, directory validation, the explicit-source guard and directory entry before edits, and neither shell continues on a failed step.

## Run commands in a mutation copy

Run every command inside a mutation copy through `soho mutation-run <copy> -- <command> [args...]`. It runs the command directly, with no shell, inherits stdin, stdout and stderr, and keeps the command's exit code (128 plus the signal when the command is killed, 125 when it cannot start). The current folder is the same relative folder when the caller is already inside the copy, and the copy root otherwise. It runs only in a copy that `soho mutation-copy` made, and applies the checks of `mutation-guard` first: a refused copy refuses here with the same text and exit code 1. Nothing is printed when all is well, and the command prints only its own output.

For Go, it sets the two layers whenever `go` is on `PATH` and `go env`, run in the folder of the command, gives a Go of 1.24 or newer, so a module in a subfolder, a `go.work` and a script that calls `go` are all covered. It asks `go env -json GOVERSION GOCACHE GOCACHEPROG` there, so a value written by `go env -w` counts, then sets `GOCACHE=<copy>/.soho-gocache` and `GOCACHEPROG` to the running soho binary with the private and shared folders as arguments, quoted as Go expects. The private folder is made by the cache program or by Go, not before: a copy where nothing calls Go gets no folder. The cache program reads the copy's own folder first, then the shared cache read only, and writes only in the copy's folder, which goes away with the copy. A `GOCACHE` already inside the copy prints no line. A `GOCACHEPROG` of the user runs with the environment unchanged and one line on stderr says `keeping your GOCACHEPROG; the build output goes where it writes`. In the other cases without the two layers (Go older than 1.24, `GOCACHE=off`), one line on stderr says the shared cache will grow and why, and only when the copy has a Go module. The private folder is never a link: `mutation-run` and the cache program refuse a link in its place. When `mutation-run` is signalled (INT, TERM or HUP), the signal goes to the child's process group (or to the child alone when it shares the terminal's foreground group) and the exit code is 128 plus the child's signal; a child that ignores the signal keeps running until it ends. For Rust (a `Cargo.toml` in the copy) it sets `CARGO_TARGET_DIR=<copy>/target` when the variable is not set; a value pointing outside the copy is refused by the guard. Everything else in the environment stays. The internal `soho gocacheprog --private <dir> --shared <dir>` subcommand is the cache program go starts; it is not for direct use.

`.soho-gocache` inside the copy is build output, not content of the copy: it does not count as a change of the worker, `release`, `gc` and `copies release` remove it with the copy, and the size report of copies counts it. `mutation-guard <copy>` warns (once, on stderr, never a refusal) for a copy with a Go module to use `soho mutation-run`; it does not warn when `GOCACHE` already points inside the copy. A Go module means a `go.mod` or `go.work` at the root or up to 4 folders deep, without `node_modules`, `vendor`, `target` and folders that start with a dot, and at most 5000 folders.
