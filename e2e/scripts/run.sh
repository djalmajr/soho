#!/usr/bin/env bash
# Runs the desktop suite against the isolated copy, then stops the herdr-core
# that only this run could have started. The home, the proof and the copy are
# derived from the repository root and nothing reads an override for them, so a
# caller cannot aim the run or the cleanup at another installation. The person's
# Herdr.app, configuration and core are never launched, stopped or written.
set -uo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
sandbox="$root/.tmp/e2e"
home_dir="$sandbox/home"
tmp="$sandbox/tmp"
# The short home the app runs under: one symlink per checkout to $home_dir.
# Keep this line equal to the one in prepare.sh - macOS refuses a socket path
# over 103 bytes, so the home is short and named after the repository root.
link=/tmp/soho-e2e-$(printf '%s' "$root" | shasum -a 256 | cut -c1-8)
# lsof can block on a stuck process and a signal can go unanswered. Both waits
# are bounded and a wait that runs out fails the run instead of stopping
# anything or claiming success.
proof_deadline=10
stop_deadline=10
# The app's cores do not all exit at once; the candidate set is given this long
# to settle on the one core of the copy before the run is called ambiguous.
settle_deadline=15

# Resolves the leading components of $1 that exist, so a path the core opened
# through the /tmp link and the same path under the real directory compare
# equal. Anything else is somebody else's path.
canon_path() {
  local p=$1 pre
  pre=$p
  while [ -n "$pre" ] && [ ! -d "$pre" ]; do
    pre=$(dirname "$pre")
  done
  if [ -z "$pre" ]; then
    printf '%s\n' "$p"
    return 0
  fi
  printf '%s%s\n' "$(cd "$pre" 2>/dev/null && pwd -P)" "${p#"$pre"}"
}

# The home is only this run's when the link still is our symlink to the sandbox
# home and still resolves inside the sandbox. Checked again right before the
# suite and right before the signal: a link swapped in between fails closed.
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
  resolved=$(cd "$link" 2>/dev/null && pwd -P) || resolved=""
  if [ -z "$resolved" ]; then
    echo "post: refused - $link does not resolve to a directory" >&2
    return 1
  fi
  case "$resolved/" in
    "$sandbox_real"/*) return 0 ;;
  esac
  echo "post: refused - $link resolves to $resolved, outside $sandbox" >&2
  return 1
}

# One file belongs to the copy when its resolved path is under the canonical
# sandbox home, with the separator part of the match so that a sibling named
# <home>-other is not our home.
in_home() {
  case "$(canon_path "$1")/" in
    "$home_real"/*) return 0 ;;
  esac
  return 1
}

# One file belongs to the person, not to this run: their core state or their
# application configuration. A core holding either is never ours to stop.
in_owner_state() {
  local resolved
  resolved=$(canon_path "$1")
  case "$resolved/" in
    "$user_real/.local/state/herdr-core"/*|"$user_real/.config/herdr-app"/*) return 0 ;;
  esac
  return 1
}

# Runs lsof on one pid into $2 with a deadline. The only process this function
# ever signals is the lsof child it started itself; a timeout, a failure or a
# missing lsof is a failure, never a proof.
lsof_paths() {
  local pid=$1 file=$2 child="" waited=0 status=0
  : > "$file" || return 1
  lsof -p "$pid" -Fn > "$file" 2>/dev/null &
  child=$!
  while kill -0 "$child" 2>/dev/null; do
    if [ "$waited" -ge "$proof_deadline" ]; then
      kill "$child" 2>/dev/null
      wait "$child" 2>/dev/null
      echo "post: refused - lsof on $pid did not answer in ${proof_deadline}s; nothing stopped" >&2
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  wait "$child"
  status=$?
  if [ "$status" -ne 0 ]; then
    echo "post: refused - lsof on $pid failed (status $status); nothing stopped" >&2
    return 1
  fi
  return 0
}

core_pids() {
  pgrep -x herdr-core 2>/dev/null
}

# The pids of $1 that were not running before the suite. Read by stop_copy_core,
# whose $before local it filters against.
new_core_pids() {
  local pid out=""
  for pid in $1; do
    case " $before " in
      *" $pid "*) continue ;;
    esac
    out="$out $pid"
  done
  printf '%s\n' $out
}

# True for a pid that is a running herdr-core and not a zombie left behind by a
# core that already exited: a defunct pid holds nothing, needs no stop and is
# not a candidate, so it must not make the set look ambiguous.
is_core_pid() {
  local name
  name=$(ps -p "$1" -o comm= 2>/dev/null | tr -d ' ')
  [ "${name##*/}" = "herdr-core" ]
}

# Stops the core this run started, and only one it proves is the copy's: a pid
# that was already running, more than one candidate, a candidate holding the
# person's state, a path that is not under the home, or a proof that cannot be
# read all stop nothing and fail the run. Zero candidates is a clean no-op.
stop_copy_core() {
  local before=" $cores_before " after="" fresh="" candidate count=0 pid file proof ours foreign path
  local status=0 name waited previous stable round live
  if [ -z "$sandbox_real" ] || [ -z "$home_real" ]; then
    echo "post: refused - $home_dir is not a real directory inside $sandbox; nothing stopped" >&2
    return 1
  fi

  # The app starts cores while it runs and they do not all exit at the same
  # moment, so the set is sampled until it holds at most one new pid and stops
  # changing. A pid that already exited needs no stop; a set that stays
  # ambiguous for settle_deadline seconds is not proved and stops nothing.
  after=""
  fresh=""
  count=0
  previous=""
  stable=0
  round=0
  while [ "$round" -lt "$settle_deadline" ]; do
    after=$(core_pids)
    status=$?
    if [ "$status" -gt 1 ]; then
      echo "post: refused - pgrep failed (status $status); nothing stopped" >&2
      return 1
    fi
    fresh=$(new_core_pids "$after")
    live=""
    count=0
    for pid in $fresh; do
      if is_core_pid "$pid"; then
        live="$live $pid"
        count=$((count + 1))
      fi
    done
    if [ "$count" -le 1 ] && [ "$after" = "$previous" ]; then
      stable=$((stable + 1))
    else
      stable=0
    fi
    previous=$after
    if [ "$stable" -ge 2 ]; then
      break
    fi
    sleep 1
    round=$((round + 1))
  done
  if [ "$stable" -lt 2 ]; then
    if [ "$count" -gt 1 ]; then
      echo "post: refused - $count of this run's herdr-core pids were still running after ${round}s:$live; nothing stopped" >&2
    else
      echo "post: refused - the herdr-core set kept changing for ${round}s; nothing stopped" >&2
    fi
    return 1
  fi
  if [ "$count" = 0 ]; then
    echo "post: this run started no herdr-core; nothing to stop"
    return 0
  fi
  candidate=$(printf '%s\n' $live | head -1)

  if ! ps -p "$candidate" -o comm= > /dev/null 2>&1; then
    echo "post: core $candidate already exited; nothing to stop"
    return 0
  fi

  file="$tmp/lsof-$candidate.$$"
  if ! lsof_paths "$candidate" "$file"; then
    rm -f "$file"
    return 1
  fi
  proof=""
  ours=0
  foreign=""
  while IFS= read -r line; do
    case "$line" in
      n*) path=${line#n} ;;
      *) continue ;;
    esac
    # lsof also prints mappings and sockets as `->0x...`; only an absolute path
    # can be under the home, and anything else is skipped instead of parsed.
    case "$path" in
      /*) ;;
      *) continue ;;
    esac
    if in_owner_state "$path"; then
      foreign=$path
      continue
    fi
    if in_home "$path"; then
      ours=1
      if [ -z "$proof" ]; then
        proof=$path
      fi
    fi
  done < "$file"
  rm -f "$file"
  if [ -n "$foreign" ]; then
    echo "post: refused - core $candidate holds $(canon_path "$foreign") in the person's state; nothing stopped" >&2
    return 1
  fi
  if [ "$ours" != 1 ] || [ -z "$proof" ]; then
    echo "post: refused - core $candidate holds nothing under $home_real; nothing stopped" >&2
    return 1
  fi

  # The link and the process are re-checked after the proof and immediately
  # before the signal, so a swap in between stops nothing.
  if ! check_link; then
    return 1
  fi
  name=$(ps -p "$candidate" -o comm= 2>/dev/null | tr -d ' ')
  name=${name##*/}
  if [ "$name" != "herdr-core" ]; then
    echo "post: refused - pid $candidate is $name, not herdr-core; nothing stopped" >&2
    return 1
  fi

  echo "post: core $candidate keeps its state under $(canon_path "$proof"); stopping it"
  if ! kill -TERM "$candidate" 2>/dev/null; then
    echo "post: failed - could not signal core $candidate" >&2
    return 1
  fi
  waited=0
  while kill -0 "$candidate" 2>/dev/null; do
    if [ "$waited" -ge "$stop_deadline" ]; then
      echo "post: failed - core $candidate survived SIGTERM" >&2
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  echo "post: stopped core $candidate"
  return 0
}

# The sandbox is reached without any symlink, so the home the suite runs under
# and the home the proof compares against are the same directory.
for p in "$root/.tmp" "$sandbox"; do
  if [ -L "$p" ]; then
    echo "run: refused - $p is a symlink: $p -> $(readlink "$p")" >&2
    exit 2
  fi
done
mkdir -p "$sandbox" "$home_dir" "$tmp"
sandbox_real=$(cd "$sandbox" 2>/dev/null && pwd -P) || sandbox_real=""
home_real=$(cd "$home_dir" 2>/dev/null && pwd -P) || home_real=""
user_real=$(cd "$HOME" 2>/dev/null && pwd -P) || user_real="$HOME"
if [ -z "$sandbox_real" ] || [ -z "$home_real" ] || [ "$(cd "$sandbox" && pwd)" != "$sandbox_real" ]; then
  echo "run: refused - $home_dir is not a real directory inside $sandbox" >&2
  exit 2
fi
if ! check_link; then
  echo "run: refused - the suite would not run under the derived home" >&2
  exit 2
fi

# The pids that exist before the suite start: the copy's core is the one that
# appears after this line and is not in this set. Recorded here, not in the
# cleanup, because the suite has already started its own core by then.
cores_before=$(core_pids | tr '\n' ' ')
status=$?
if [ "$status" -gt 1 ]; then
  echo "run: refused - pgrep failed (status $status)" >&2
  exit 2
fi

# The cleanup also runs when the run is interrupted, and a leaked core is a
# failure of its own: it turns a green run red, and never hides a red one.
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
HOME="$link" TMPDIR="$tmp" npx e2e run "$@"