# Mutation copies

## Safely enter a mutation copy

`mutation-copy` also supports native `transport=hc`: use the actual `HC_TERMINAL_ID` and the configured HC transport without legacy pane variables. The same central copier runs its isolation guard before registration; registration resolves the native session and roster owner and remains best effort, including the existing permission-error queue and warning behavior. This support does not admit other unsupported HC commands. The copy includes tracked and nonignored new files; ignored files remain excluded, and `--exclude` and `mutation_copy_exclude` retain their existing filtering policy. Explicitly exclude any nonignored local evidence directories that should not enter a copy.

Set `copies_dir` to an absolute path or `~/` path to place automatic copies there instead of TMPDIR; missing directories are created with mode 0700, and `gc` scans both locations. A project whose tests refuse untrusted paths fails inside a copy under a shared world-writable directory (`/tmp`, mode 1777): `doctor` warns when TMPDIR is set to one, and an unset TMPDIR (the system default) stays quiet.

`soho mutation-copy` defaults to one JSON line with `copy`, `source`, `files`, `excluded` and `links`. The additive boolean `--print-path` prints exactly the final resolved absolute native copy path followed by one newline, the same path as the JSON `copy` field. Capture this mode when entering a copy; the default JSON is not a directory path. Warnings and registration messages stay on stderr, registration remains best effort after the same guards, and either mode has empty stdout on failure (exit 1 for a failed guard, 2 for usage/refusal, 4 for a copy I/O error). A duplicate `--print-path`, a value or an equals-form exits 2. Path mode refuses resolved paths containing CR or LF before copying contents, writing an origin marker or registering; destination preparation may already have created a directory, which is removed only when the command created it. An existing caller-owned empty destination is retained. JSON mode retains its existing path support.

For a build that reads a sibling directory, use `soho mutation-copy --link ../shared=<absolute target> --print-path` with the absolute target substituted and quoted as needed. Automatic placement accepts up to three leading `../` segments followed by a relative path with no `.` or `..` components. The largest number of leading segments determines how many trailing source path components the copy keeps below the automatic root. For `../shared`, the worktree is at `<root>/<worktree name>` and the dependency link is at `<root>/shared`. Path mode prints the nested worktree and JSON mode adds `root` alongside `copy`. Use the root for copy registration or removal and the nested worktree for `mutation-guard` and directory entry. During creation, Soho checks the link target and confines link creation to the root. The standalone guard scans from the worktree and checks its normal build inputs, including ancestor Cargo configuration when applicable. Its symlink scan does not walk sibling links. Omit `--dest` when requesting this layout.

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
