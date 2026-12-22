#!/usr/bin/env bash
# Runs the desktop suite against the isolated copy, then stops the copy's core
# with one `hc server stop` aimed at the fake home and nothing else. The home,
# the copy and the person's identity are derived from the repository and the
# directory service, never read from the caller's environment, so a caller
# cannot aim the run or the cleanup at another installation. The person's
# Herdr.app, configuration and core are never launched, stopped or written.
set -uo pipefail

refuse_run() {
  echo "run: $*" >&2
  exit 2
}

# npx comes from the caller's PATH and is resolved before PATH is pinned, so a
# pinned PATH cannot hide the node the suite was installed with.
npx=$(command -v npx 2>/dev/null)
[ -n "$npx" ] || refuse_run "npx is not on the PATH of the caller"
case "$npx" in
  /*) ;;
  *) refuse_run "npx is not an absolute path: $npx" ;;
esac
[ -x "$npx" ] || refuse_run "npx is not executable: $npx"

# Everything after this line resolves from the system directories only.
PATH=/usr/bin:/bin:/usr/sbin:/sbin

here=$(cd "$(dirname "$0")/.." && pwd -P)
root=$(cd "$here/.." && pwd -P)
# soho renames a copy it removes to <name>.soho-gc-<pid>-<n> and deletes it
# after a last check for a live core; a run started from inside that tree
# would bind a core there in the window before the removal (SOH-865). Any
# component, in any case: the tree may sit below the discard, on a
# case-insensitive file system.
case "$(printf '%s' "$root" | /usr/bin/tr '[:upper:]' '[:lower:]')" in
  *.soho-gc-*)
    echo "run: $root is a copy soho is removing; run the suite from a live checkout" >&2
    exit 2
    ;;
esac
sandbox="$root/.tmp/e2e"
home_dir="$sandbox/home"
tmp="$sandbox/tmp"
# The short home the app runs under: one symlink per checkout to $home_dir.
# Keep this line equal to the one in prepare.sh - macOS refuses a socket path
# over 103 bytes, so the home is short and named after the repository root.
link=/tmp/soho-e2e-$(printf '%s' "$root" | /usr/bin/shasum -a 256 | /usr/bin/cut -c1-8)
# The copy's core serves its control socket here while it runs, and hc removes
# it when the core stops: it is the only thing this cleanup looks at.
socket_rel=.local/state/herdr-core/default/default.sock
# The confirmation is bounded, and a wait that runs out fails the run instead of
# claiming success.
stop_deadline=10

# Resolves a path completely: every component, the final one included, so a
# symlink at the end of it cannot hide where a write lands or which home a
# stop is aimed at. It uses /bin/realpath when the system has it and otherwise
# walks the components with cd -P and readlink, bounded at 32 links.
canon() {
  local p=$1 out pre rest cur joined target hops=0
  if [ -x /bin/realpath ] && out=$(/bin/realpath "$p" 2>/dev/null); then
    printf '%s\n' "$out"
    return 0
  fi
  # The deepest existing ancestor, resolved physically, then the rest of the
  # path with its final link followed, bounded at 32 links.
  pre=$p
  rest=""
  while [ -n "$pre" ] && [ ! -d "$pre" ]; do
    rest="/$(basename "$pre")$rest"
    pre=$(dirname "$pre")
  done
  [ -n "$pre" ] || return 1
  cur=$(cd -P "$pre" 2>/dev/null && pwd -P) || return 1
  joined="$cur$rest"
  while [ -L "$joined" ] && [ "$hops" -lt 32 ]; do
    target=$(readlink "$joined") || return 1
    case "$target" in
      /*) joined=$target ;;
      *) joined="$(dirname "$joined")/$target" ;;
    esac
    hops=$((hops + 1))
  done
  printf '%s\n' "$joined"
}

# True when $1 is $2 or a path inside it, with the separator part of the match
# so that a sibling named <dir>-other is not inside <dir>.
under() {
  case "$1/" in
    "$2"/*|"$2/") return 0 ;;
  esac
  return 1
}

# Creates the three sandbox directories and requires each one to be a real
# directory before anything uses it. A mkdir that fails - a regular file planted
# at tmp, a parent that cannot be written - or a path that is a symlink stops the
# run here, with the suite and the cleanup never pointing at it.
make_sandbox_dirs() {
  local p
  if ! mkdir -p "$sandbox" "$home_dir" "$tmp"; then
    refuse_run "the sandbox directories cannot be created: $sandbox $home_dir $tmp"
  fi
  for p in "$sandbox" "$home_dir" "$tmp"; do
    if [ -L "$p" ]; then
      refuse_run "$p is a symlink: $p -> $(readlink "$p")"
    fi
    if [ ! -d "$p" ]; then
      refuse_run "$p is not a directory"
    fi
  done
}

# The account's home from the directory service, canonical. Never $HOME: a
# caller with another HOME must not be able to move the identity that decides
# whose core the cleanup refuses to touch.
owner_home() {
  local user line
  user=$(id -un 2>/dev/null) || return 1
  [ -n "$user" ] || return 1
  line=$(dscl . -read "/Users/$user" NFSHomeDirectory 2>/dev/null | head -1)
  line=${line#NFSHomeDirectory:}
  line=$(printf '%s' "$line" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')
  [ -n "$line" ] || return 1
  canon "$line"
}

# Stops the copy's core, and only through the fake home: no socket means there
# is nothing to stop, one stop is made with the caller's environment gone, the
# answer must be one hc actually gives, and the socket must be gone afterwards.
# Anything else stops nothing further and fails the run.
stop_copy_core() {
  local socket answer rc compact stopped waited=0
  socket="$home_canon/$socket_rel"

  if [ ! -e "$socket" ]; then
    echo "post: no core socket at $socket; nothing to stop"
    return 0
  fi

  # The one hc call of this script, and the only one allowed to stop anything:
  # HOME is the fake home's link and the environment is emptied, so the core it
  # can reach is the copy's.
  answer=$(env -i HOME="$link" PATH=/usr/bin:/bin:/usr/sbin:/sbin "$HC" server stop --json 2>&1)
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "post: failed - hc server stop exited $rc for $link: $answer" >&2
    return 1
  fi
  compact=$(printf '%s' "$answer" | tr -d '[:space:]')
  case "$compact" in
    '{"stopped":true}') stopped=true ;;
    '{"stopped":false}') stopped=false ;;
    *)
      # Only these two answers exist, so an answer carrying anything else -
      # a core id included - is refused instead of guessed at.
      echo "post: failed - hc server stop answered something this script does not accept: $answer" >&2
      return 1
      ;;
  esac

  if [ "$stopped" = false ]; then
    # hc leaves a stale socket in place when nothing runs (a run that crashed
    # before its cleanup): nothing is running, so this is a clean no-op.
    echo "post: hc reports no core running at $link; the socket at $socket was stale; nothing to stop"
    return 0
  else
    echo "post: hc stopped the core of $link"
  fi

  waited=0
  while [ -e "$socket" ]; do
    if [ "$waited" -ge "$stop_deadline" ]; then
      echo "post: failed - $socket is still there ${stop_deadline}s after the stop" >&2
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  echo "post: $socket is gone"
  return 0
}

check_link() {
  local resolved
  if [ ! -L "$link" ]; then
    echo "post: refused - $link is not a symlink to $home_dir" >&2
    return 1
  fi
  if [ "$(readlink "$link")" != "$home_dir" ]; then
    echo "post: refused - $link links to $(readlink "$link"), not $home_dir" >&2
    return 1
  fi
  resolved=$(canon "$link") || {
    echo "post: refused - $link cannot be resolved" >&2
    return 1
  }
  under "$resolved" "$sandbox_canon" || {
    echo "post: refused - $link resolves to $resolved, outside $sandbox" >&2
    return 1
  }
  return 0
}

# Sourced by e2e/scripts/scripts.test.sh for the functions above and nothing
# else: the caller sets the paths, so no directory is created, no program of the
# person's is run and no core is stopped. Executed, this variable makes the
# script stop instead of running the suite.
if [ "${SOHO_E2E_SCRIPTS_LIB:-0}" = 1 ]; then
  # Library mode exists only for a caller that sources the script. Executed
  # with the variable set (leaked into the environment of npm run test:e2e,
  # say), the script would otherwise end with success without doing its work,
  # so it refuses instead.
  # "return" works only in a sourced file, whatever $0 holds; in a subshell it
  # probes that without leaving the file.
  if ! (return 0 2>/dev/null); then
    echo "run.sh: SOHO_E2E_SCRIPTS_LIB=1 is for sourcing by scripts.test.sh; unset it to run" >&2
    exit 2
  fi
  return 0
fi

# The owner's identity comes from the directory service alone, and a run with no
# answer from it does not run: the one stop below names that home's hc, so a
# caller cannot point it at another account's core.
owner_dir=$(owner_home) || refuse_run "the directory service gives no home for this account"
HC="$owner_dir/.local/bin/hc"
[ -x "$HC" ] || refuse_run "$HC is not executable"

root_canon=$(canon "$root") || refuse_run "the repository root cannot be resolved: $root"
expected_sandbox="$root_canon/.tmp/e2e"
# Before anything is created: a link anywhere on the way out would move the
# scratch state, the app copy and the home the stop is aimed at.
for p in "$root/.tmp" "$sandbox" "$tmp" "$home_dir"; do
  if [ -e "$p" ] || [ -L "$p" ]; then
    resolved=$(canon "$p") || refuse_run "$p cannot be resolved"
    # .tmp holds the sandbox, so it is bounded by the repository, the rest by
    # the sandbox itself.
    if [ "$p" = "$root/.tmp" ]; then
      under "$resolved" "$root_canon/.tmp" || refuse_run "$p resolves to $resolved, outside $root_canon/.tmp"
    else
      under "$resolved" "$expected_sandbox" || refuse_run "$p resolves to $resolved, outside $expected_sandbox"
    fi
  fi
done

make_sandbox_dirs
sandbox_canon=$(canon "$sandbox") || refuse_run "the sandbox cannot be resolved: $sandbox"
home_canon=$(canon "$home_dir") || refuse_run "the home cannot be resolved: $home_dir"
tmp_canon=$(canon "$tmp") || refuse_run "the scratch directory cannot be resolved: $tmp"
[ "$sandbox_canon" = "$expected_sandbox" ] || refuse_run "$sandbox resolves to $sandbox_canon, not $expected_sandbox"
[ "$home_canon" = "$expected_sandbox/home" ] || refuse_run "$home_dir resolves to $home_canon"
[ "$tmp_canon" = "$expected_sandbox/tmp" ] || refuse_run "$tmp resolves to $tmp_canon"

if ! check_link; then
  refuse_run "the suite would not run under the derived home"
fi

# The cleanup also runs when the run is interrupted, and a core left running is
# a failure of its own: it turns a green run red, and never hides a red one.
cleaned=0
on_exit() {
  local code=$?
  if [ "$cleaned" = 1 ]; then exit "$code"; fi
  cleaned=1
  if ! stop_copy_core; then
    if [ "$code" -eq 0 ]; then exit 1; fi
  fi
  exit "$code"
}
trap on_exit EXIT

cd "$here" || exit 1
# The copy starts its core with `hc connect`, found on PATH: the directory of
# the account's own hc goes on the suite's PATH, or the copy runs with no core.
HOME="$link" TMPDIR="$tmp_canon" PATH="$(dirname "$npx"):$(dirname "$HC"):/usr/bin:/bin" "$npx" e2e run "$@"