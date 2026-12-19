#!/usr/bin/env bash
# Runs the desktop suite against the isolated copy, then stops the herdr-core
# that only this run could have started. The home, the proof and the copy are
# derived from the repository root and nothing reads an override for them, so a
# caller cannot aim the run or the cleanup at another installation. The person's
# Herdr.app, configuration and core are never launched, stopped or written.
set -uo pipefail

# The probes that decide who may be signalled are pinned: a PATH of the caller
# could otherwise answer the proof with a program of its own.
PGREP=/usr/bin/pgrep
PS=/bin/ps
LSOF=/usr/sbin/lsof
ID=/usr/bin/id
DSCL=/usr/bin/dscl
SHASUM=/usr/bin/shasum
MKTEMP=/usr/bin/mktemp
READLINK=/usr/bin/readlink

here=$(cd "$(dirname "$0")/.." && pwd -P)
root=$(cd "$here/.." && pwd -P)
sandbox="$root/.tmp/e2e"
home_dir="$sandbox/home"
tmp="$sandbox/tmp"
# The short home the app runs under: one symlink per checkout to $home_dir.
# Keep this line equal to the one in prepare.sh - macOS refuses a socket path
# over 103 bytes, so the home is short and named after the repository root.
link=/tmp/soho-e2e-$(printf '%s' "$root" | "$SHASUM" -a 256 | cut -c1-8)
# Every wait is bounded, and a wait that runs out fails the run instead of
# stopping anything or claiming success.
proof_deadline=10
stop_deadline=10
# The window the candidate set gets: the app's cores do not all appear and exit
# at the same moment, and an early stable sample is not proof that none will
# appear later, so the set is sampled for the whole window and then re-read.
settle_deadline=15

refuse_run() {
  echo "run: $*" >&2
  exit 2
}

# Resolves a path completely: every component, the final one included, so a
# symlink at the end of it cannot hide where a write or a proof lands. It uses
# /bin/realpath when the system has it and otherwise walks the components with
# cd -P and readlink, bounded at 32 links. A path that does not exist is
# resolved as far as its deepest existing ancestor.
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
    target=$("$READLINK" "$joined") || return 1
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

# The account's home from the directory service, canonical. Never $HOME: a
# caller with another HOME must not be able to move the exclusion that protects
# the person's own state.
owner_home() {
  local user line
  user=$("$ID" -un 2>/dev/null) || return 1
  [ -n "$user" ] || return 1
  line=$("$DSCL" . -read "/Users/$user" NFSHomeDirectory 2>/dev/null | head -1)
  line=${line#NFSHomeDirectory:}
  line=$(printf '%s' "$line" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')
  [ -n "$line" ] || return 1
  canon "$line"
}

# running, proven gone, or a lookup that cannot be trusted. ps answers with a
# name for a live process and prints nothing for a missing one; when it does not
# answer, kill -0 is the second probe and only two agreeing negatives are a
# proof that the process is gone. A zombie answers with <defunct> and holds
# nothing, so it counts as gone.
pid_state() {
  local pid=$1 out status
  out=$("$PS" -p "$pid" -o comm= 2>/dev/null)
  status=$?
  if [ "$status" -eq 0 ] && [ -n "$out" ]; then
    case "$out" in
      *defunct*) printf 'gone\n' ;;
      *) printf 'running\n' ;;
    esac
    return 0
  fi
  if kill -0 "$pid" 2>/dev/null; then
    printf 'unknown\n'
  else
    printf 'gone\n'
  fi
}

# The executable's last path component, or a failure: a lookup that cannot be
# read is not a name.
core_name() {
  local out
  out=$("$PS" -p "$1" -o comm= 2>/dev/null) || return 1
  [ -n "$out" ] || return 1
  printf '%s\n' "${out##*/}"
}

# Runs lsof on one pid into $1 with a deadline. The only process this function
# ever signals is the lsof child it started itself; a timeout, a failure or a
# missing lsof is a failure, never a proof.
lsof_paths() {
  local file=$1 pid=$2 child="" waited=0 status=0
  "$LSOF" -p "$pid" -Fn > "$file" 2>/dev/null &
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
  "$PGREP" -x herdr-core 2>/dev/null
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

# One sample of the process table: the pids of this run that are running, in
# $live and $count, or a failure when a lookup cannot be trusted.
sample_candidates() {
  local pid state
  fresh=$(new_core_pids "$1")
  live=""
  count=0
  for pid in $fresh; do
    state=$(pid_state "$pid")
    case "$state" in
      running)
        live="$live $pid"
        count=$((count + 1))
        ;;
      unknown)
        echo "post: refused - the process lookup for $pid cannot be trusted; nothing stopped" >&2
        return 1
        ;;
    esac
  done
  return 0
}

# Stops the core this run started, and only one it proves is the copy's: a pid
# that was already running, more than one candidate, a candidate holding the
# person's state, a path that is not under the canonical home, a lookup that
# cannot be trusted, or a set still changing at the deadline all stop nothing
# and fail the run. Zero candidates after the final pass is a clean no-op.
stop_copy_core() {
  local before=" $cores_before " after="" final="" fresh="" live="" count=0
  local candidate file proof ours foreign path name state waited round=0 previous="" status
  if [ -z "$sandbox_canon" ] || [ -z "$home_canon" ] || [ -z "$tmp_canon" ]; then
    echo "post: refused - the sandbox paths are not resolved; nothing stopped" >&2
    return 1
  fi

  # The whole window is sampled: a core can appear late, so early stability
  # proves nothing. A set that is still changing at the deadline is not proved.
  while [ "$round" -lt "$settle_deadline" ]; do
    after=$(core_pids)
    status=$?
    if [ "$status" -gt 1 ]; then
      echo "post: refused - pgrep failed (status $status); nothing stopped" >&2
      return 1
    fi
    if ! sample_candidates "$after"; then
      return 1
    fi
    previous=$after
    sleep 1
    round=$((round + 1))
  done

  final=$(core_pids)
  status=$?
  if [ "$status" -gt 1 ]; then
    echo "post: refused - pgrep failed (status $status); nothing stopped" >&2
    return 1
  fi
  if ! sample_candidates "$final"; then
    return 1
  fi
  # A candidate that appears late is handled by the same proof below. A set that
  # is still moving at the deadline, with no single proven core to act on, is
  # not proved and stops nothing.
  if [ "$count" -gt 1 ]; then
    echo "post: refused - $count of this run's herdr-core pids were running at the deadline:$live; nothing stopped" >&2
    return 1
  fi
  if [ "$final" != "$previous" ] && [ "$count" != 1 ]; then
    echo "post: refused - the herdr-core set was still changing at the ${settle_deadline}s deadline; nothing stopped" >&2
    return 1
  fi

  if [ "$count" = 0 ]; then
    echo "post: this run started no herdr-core; nothing to stop"
    return 0
  fi
  candidate=$(printf '%s\n' $live | head -1)

  state=$(pid_state "$candidate")
  case "$state" in
    gone)
      echo "post: core $candidate exited during the window; nothing to stop"
      return 0
      ;;
    unknown)
      echo "post: refused - the process lookup for $candidate cannot be trusted; nothing stopped" >&2
      return 1
      ;;
  esac

  file=$("$MKTEMP" "$tmp_canon/lsof.XXXXXX") || {
    echo "post: refused - the proof file cannot be created under $tmp_canon" >&2
    return 1
  }
  if ! lsof_paths "$file" "$candidate"; then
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
    # Resolved to its canonical form, final symlink included: a link planted
    # under the home cannot make a path outside it look like ours.
    if ! resolved=$(canon "$path"); then
      echo "post: refused - $path cannot be resolved; nothing stopped" >&2
      rm -f "$file"
      return 1
    fi
    if under "$resolved" "$owner_core" || under "$resolved" "$owner_config"; then
      foreign=$path
      continue
    fi
    if under "$resolved" "$home_canon"; then
      ours=1
      if [ -z "$proof" ]; then
        proof=$resolved
      fi
    fi
  done < "$file"
  rm -f "$file"
  if [ -n "$foreign" ]; then
    echo "post: refused - core $candidate holds $foreign in the person's state; nothing stopped" >&2
    return 1
  fi
  if [ "$ours" != 1 ] || [ -z "$proof" ]; then
    echo "post: refused - core $candidate holds nothing under $home_canon; nothing stopped" >&2
    return 1
  fi

  # The link and the process are re-checked after the proof and immediately
  # before the signal, so a swap in between stops nothing.
  if ! check_link; then
    return 1
  fi
  name=$(core_name "$candidate") || {
    echo "post: refused - the process name of $candidate cannot be read; nothing stopped" >&2
    return 1
  }
  if [ "$name" != "herdr-core" ]; then
    echo "post: refused - pid $candidate is $name, not herdr-core; nothing stopped" >&2
    return 1
  fi

  echo "post: core $candidate keeps its state under $proof; stopping it"
  if ! kill -TERM "$candidate" 2>/dev/null; then
    echo "post: failed - could not signal core $candidate" >&2
    return 1
  fi
  waited=0
  while :; do
    state=$(pid_state "$candidate")
    case "$state" in
      gone) break ;;
      unknown)
        echo "post: failed - the process lookup for $candidate cannot be trusted after the signal" >&2
        return 1
        ;;
    esac
    if [ "$waited" -ge "$stop_deadline" ]; then
      echo "post: failed - core $candidate survived SIGTERM" >&2
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  echo "post: stopped core $candidate"
  stopped_pid=$candidate
  return 0
}

# After the cleanup, one more bounded look: a core of this run that started
# after the final pass (review round 3, F7) is never signalled, only reported,
# and it fails the run. The pids from before the suite and the one just stopped
# are not this run's leftovers.
# Whether a pid holds a file under this run's canonical home: 0 yes, 1 no,
# 2 when its files cannot be read.
holds_home() {
  local pid=$1 file line path resolved found=1
  file=$("$MKTEMP" "$tmp_canon/lsof.XXXXXX") || return 2
  if ! lsof_paths "$file" "$pid" 2>/dev/null; then
    rm -f "$file"
    return 2
  fi
  while IFS= read -r line; do
    case "$line" in n/*) path=${line#n} ;; *) continue ;; esac
    resolved=$(canon "$path") || continue
    if under "$resolved" "$home_canon"; then found=0; break; fi
  done < "$file"
  rm -f "$file"
  return $found
}

recheck_deadline=5
recheck_no_new_core() {
  local before=" $cores_before " now pid state round=0 status
  while [ "$round" -le "$recheck_deadline" ]; do
    now=$(core_pids)
    status=$?
    if [ "$status" -gt 1 ]; then
      echo "post: failed - pgrep failed on the final recheck (status $status)" >&2
      return 1
    fi
    for pid in $now; do
      case "$before" in *" $pid "*) continue ;; esac
      [ "$pid" = "$stopped_pid" ] && continue
      state=$(pid_state "$pid")
      [ "$state" = gone ] && continue
      # Every hc command line of any agent on the host is a herdr-core process
      # too: only one that holds state under this run's home is a leftover.
      holds_home "$pid"
      case $? in
        1) continue ;;
        2)
          [ "$(pid_state "$pid")" = gone ] && continue
          echo "post: failed - the files of herdr-core $pid cannot be read on the final recheck" >&2
          return 1
          ;;
      esac
      echo "post: failed - herdr-core $pid of this run started after the cleanup and is still running; nothing stopped" >&2
      return 1
    done
    sleep 1
    round=$((round + 1))
  done
  return 0
}

check_link() {
  local resolved
  if [ ! -L "$link" ]; then
    echo "post: refused - $link is not a symlink to $home_dir" >&2
    return 1
  fi
  if [ "$("$READLINK" "$link")" != "$home_dir" ]; then
    echo "post: refused - $link links to $("$READLINK" "$link"), not $home_dir" >&2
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

for tool in "$PGREP" "$PS" "$LSOF" "$ID" "$DSCL" "$SHASUM" "$MKTEMP" "$READLINK"; do
  [ -x "$tool" ] || refuse_run "$tool is missing"
done

# The owner's identity comes from the directory service alone, and a run with no
# answer from it does not run: the exclusion that protects the person's state is
# the reason this suite may stop a core at all.
owner_dir=$(owner_home) || refuse_run "the directory service gives no home for this account"
owner_config="$owner_dir/.config/herdr-app"
owner_core="$owner_dir/.local/state/herdr-core"

root_canon=$(canon "$root") || refuse_run "the repository root cannot be resolved: $root"
expected_sandbox="$root_canon/.tmp/e2e"
# Before anything is created: a link anywhere on the way out would move the
# scratch state, the proof file and the app copy outside the repository.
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

mkdir -p "$sandbox" "$home_dir" "$tmp"
sandbox_canon=$(canon "$sandbox") || refuse_run "the sandbox cannot be resolved: $sandbox"
home_canon=$(canon "$home_dir") || refuse_run "the home cannot be resolved: $home_dir"
tmp_canon=$(canon "$tmp") || refuse_run "the scratch directory cannot be resolved: $tmp"
[ "$sandbox_canon" = "$expected_sandbox" ] || refuse_run "$sandbox resolves to $sandbox_canon, not $expected_sandbox"
[ "$home_canon" = "$expected_sandbox/home" ] || refuse_run "$home_dir resolves to $home_canon"
[ "$tmp_canon" = "$expected_sandbox/tmp" ] || refuse_run "$tmp resolves to $tmp_canon"

if ! check_link; then
  refuse_run "the suite would not run under the derived home"
fi

# The pids that exist before the suite start: the copy's core is the one that
# appears after this line and is not in this set. Recorded here, not in the
# cleanup, because the suite has already started its own core by then.
cores_before=$(core_pids | tr '\n' ' ')
status=$?
if [ "$status" -gt 1 ]; then
  refuse_run "pgrep failed (status $status)"
fi

# The cleanup also runs when the run is interrupted, and a leaked core is a
# failure of its own: it turns a green run red, and never hides a red one.
cleaned=0
stopped_pid=""
on_exit() {
  local code=$?
  if [ "$cleaned" = 1 ]; then exit "$code"; fi
  cleaned=1
  if ! stop_copy_core || ! recheck_no_new_core; then
    if [ "$code" -eq 0 ]; then exit 1; fi
  fi
  exit "$code"
}
trap on_exit EXIT

cd "$here" || exit 1
HOME="$link" TMPDIR="$tmp_canon" npx e2e run "$@"