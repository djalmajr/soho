#!/usr/bin/env bash
# Runs the desktop suite against the isolated copy, then stops that copy's
# herdr-core. The app a person is using is never launched, quit or addressed:
# every hc call below runs with HOME pointed at the fake home prepare.sh sets up.
set -uo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
tmp="$root/.tmp/e2e/tmp"

# The short home prepare.sh links, one per checkout. Keep this line equal to the
# one in prepare.sh: macOS refuses a socket path over 103 bytes, so the home is
# short and derived from the repository root.
fake_home=${SOHO_E2E_HOME:-/tmp/soho-e2e-$(printf '%s' "$root" | shasum -a 256 | cut -c1-8)}
expect=${SOHO_E2E_EXPECT:-$fake_home}
mkdir -p "$tmp"

# Stops the core that keeps its state under the fake home and refuses any other:
# hc server status names a pid, not a path, so the path proof comes from that
# process's open files. HC_SOCKET is not passed because the CLI documents none.
stop_copy_core() {
  local out pid
  if ! out=$(env -i HOME="$fake_home" PATH="$PATH" hc server status --json 2>&1); then
    echo "post: refused - hc server status failed under $fake_home: $out" >&2
    return 1
  fi
  pid=$(echo "$out" | sed -e "s/.*pid[^0-9]*\([0-9][0-9]*\).*/\1/")
  case "$pid" in ""|*[!0-9]*) pid=0 ;; esac
  if [ "$pid" = 0 ]; then
    echo "post: no core for $fake_home; nothing to stop"
    return 0
  fi
  if ! lsof -p "$pid" -Fn 2>/dev/null | grep -q "^n$expect"; then
    echo "post: refused - the core hc reports ($pid) is not under $expect; nothing stopped" >&2
    return 1
  fi
  echo "post: core $pid keeps its state under $expect; stopping it"
  if env -i HOME="$fake_home" PATH="$PATH" hc server stop --json > /dev/null 2>&1; then
    echo "post: stopped core $pid"
    return 0
  fi
  echo "post: failed - hc server stop left core $pid running" >&2
  return 1
}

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

cd "$here"
HOME="$fake_home" TMPDIR="$tmp" npx e2e run "$@"
