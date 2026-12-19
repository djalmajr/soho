#!/usr/bin/env bash
# Builds the app the desktop suite drives, and the short home it runs under.
# Every path this script writes, removes or executes is resolved to its
# canonical form and required to stay inside .tmp/e2e/: /Applications/Herdr.app
# is only read and copied, never launched, stopped or written.
set -euo pipefail

# Everything this script runs resolves from the system directories only.
PATH=/usr/bin:/bin:/usr/sbin:/sbin

SHASUM=/usr/bin/shasum
PLISTUTIL=/usr/bin/plutil
DITTO=/usr/bin/ditto
CODESIGN=/usr/bin/codesign

here=$(cd "$(dirname "$0")/.." && pwd -P)
root=$(cd "$here/.." && pwd -P)
source_app=/Applications/Herdr.app
sandbox="$root/.tmp/e2e"
home_dir="$sandbox/home"
app_dir="$sandbox/app"
copy="$app_dir/HerdrE2E.app"
macos_dir="$copy/Contents/MacOS"
# The app serves its control socket at <home>/.config/herdr-app/herdr-app.sock
# and macOS refuses a socket path over 103 bytes, so the home is a short /tmp
# path: one link per checkout, named after the repository root, so two checkouts
# on one host never share it. run.sh derives the same path; keep the line equal.
link=/tmp/soho-e2e-$(printf '%s' "$root" | "$SHASUM" -a 256 | cut -c1-8)

refuse() {
  echo "prepare: $*" >&2
  exit 2
}

# Resolves a path completely: every component, the final one included, so a
# symlink at the end of it cannot hide where a write or an exec lands. It uses
# /bin/realpath when the system has it and otherwise walks the components with
# cd -P and readlink, bounded at 32 links. A path that does not exist yet is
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
    target=$(/usr/bin/readlink "$joined") || return 1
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

# Refuses a path that is a symlink or that does not resolve inside the sandbox.
# A symlink here would turn one of this script's writes, its rm -rf or its exec
# into a write through, a delete of or a jump to somebody else's app or
# configuration, so the run stops before that can happen.
refuse_escape() {
  local p=$1 what=$2 resolved
  if [ -L "$p" ]; then
    refuse "$what is a symlink: $p -> $(/usr/bin/readlink "$p")"
  fi
  [ -e "$p" ] || return 0
  resolved=$(canon "$p") || refuse "$what cannot be resolved: $p"
  under "$resolved" "$sandbox_canon" || refuse "$what resolves to $resolved, outside $sandbox"
}

for tool in "$SHASUM" "$PLISTUTIL" "$DITTO" "$CODESIGN"; do
  [ -x "$tool" ] || refuse "$tool is missing"
done

root_canon=$(canon "$root") || refuse "the repository root cannot be resolved: $root"
expected_sandbox="$root_canon/.tmp/e2e"
# Before anything is created: a link anywhere on the way out would move every
# write of this script outside the repository.
for p in "$root/.tmp" "$sandbox" "$app_dir" "$home_dir"; do
  if [ -e "$p" ] || [ -L "$p" ]; then
    resolved=$(canon "$p") || refuse "$p cannot be resolved"
    # .tmp holds the sandbox, so it is bounded by the repository, the rest by
    # the sandbox itself.
    if [ "$p" = "$root/.tmp" ]; then
      under "$resolved" "$root_canon/.tmp" || refuse "$p resolves to $resolved, outside $root_canon/.tmp"
    else
      under "$resolved" "$expected_sandbox" || refuse "$p resolves to $resolved, outside $expected_sandbox"
    fi
  fi
done

mkdir -p "$sandbox"
sandbox_canon=$(canon "$sandbox") || refuse "the sandbox cannot be resolved: $sandbox"
[ "$sandbox_canon" = "$expected_sandbox" ] || refuse "$sandbox resolves to $sandbox_canon, not $expected_sandbox"

mkdir -p "$home_dir"
refuse_escape "$app_dir" "the app directory"
refuse_escape "$home_dir" "the home directory"

if [ -L "$link" ]; then
  if [ "$(/usr/bin/readlink "$link")" != "$home_dir" ]; then
    refuse "$link links to $(/usr/bin/readlink "$link"), not $home_dir"
  fi
  resolved=$(cd "$link" 2>/dev/null && pwd -P) || refuse "$link does not resolve"
  under "$resolved" "$expected_sandbox" || refuse "$link resolves to $resolved, outside $expected_sandbox"
elif [ -e "$link" ]; then
  refuse "$link exists and is not our link to $home_dir"
else
  ln -s "$home_dir" "$link"
fi

# A copy with its own bundle id: LaunchServices hands a dev.herdr.app launch to
# whatever copy is already running, and a person's instance usually is. The
# engine also refuses to launch a bundle whose id is not the one it was told to
# launch, so the identity is repaired and checked on every prepare: a copy left
# behind by an interrupted run can carry the source's id at the same version.
refuse_escape "$copy" "the app copy"
info_plist="$copy/Contents/Info.plist"
version=$("$PLISTUTIL" -extract CFBundleShortVersionString raw "$source_app/Contents/Info.plist")
built=$("$PLISTUTIL" -extract CFBundleShortVersionString raw "$info_plist" 2>/dev/null || true)
if [ ! -d "$copy" ] || [ "$version" != "$built" ]; then
  rm -rf "$copy"
  "$DITTO" "$source_app" "$copy"
fi
id_built=$("$PLISTUTIL" -extract CFBundleIdentifier raw "$info_plist" 2>/dev/null || true)
name_built=$("$PLISTUTIL" -extract CFBundleName raw "$info_plist" 2>/dev/null || true)
if [ "$id_built" != dev.herdr.app.e2e ] || [ "$name_built" != HerdrE2E ]; then
  echo "prepare: repairing the copy's identity, $id_built/$name_built -> dev.herdr.app.e2e/HerdrE2E"
  "$PLISTUTIL" -replace CFBundleIdentifier -string dev.herdr.app.e2e "$info_plist"
  "$PLISTUTIL" -replace CFBundleName -string HerdrE2E "$info_plist"
fi
id_now=$("$PLISTUTIL" -extract CFBundleIdentifier raw "$info_plist" 2>/dev/null || true)
name_now=$("$PLISTUTIL" -extract CFBundleName raw "$info_plist" 2>/dev/null || true)
if [ "$id_now" != dev.herdr.app.e2e ] || [ "$name_now" != HerdrE2E ]; then
  refuse "the copy's identity is $id_now/$name_now, not dev.herdr.app.e2e/HerdrE2E"
fi

refuse_escape "$copy/Contents" "the bundle's Contents"
refuse_escape "$macos_dir" "the bundle's MacOS directory"

# The engine puts -ApplePersistenceIgnoreState YES first in every launch and
# Herdr exits on an unknown argument, so the copy's executable is a shim that
# drops that pair and execs the real binary, keeping the pid the engine tracks.
if [ ! -L "$macos_dir/Herdr.real" ] && [ ! -e "$macos_dir/Herdr.real" ]; then
  mv "$macos_dir/Herdr" "$macos_dir/Herdr.real"
fi
if [ ! -x "$macos_dir/Herdr.real" ]; then
  refuse "$macos_dir/Herdr.real is missing or not executable"
fi
refuse_escape "$macos_dir/Herdr" "the shim"
refuse_escape "$macos_dir/Herdr.real" "the real binary"

# Rewritten whenever the shim is missing or is not the one this script writes.
# It is written to a temporary file in the same directory and renamed, so the
# executable path is never a partially written file and never a link.
if [ ! -f "$macos_dir/Herdr" ] || ! head -1 "$macos_dir/Herdr" | grep -qx '#!/bin/bash'; then
  shim=$(/usr/bin/mktemp "$macos_dir/.Herdr.shim.XXXXXX")
  cat > "$shim" <<'SHIM'
#!/bin/bash
# Test copy only: drop the engine's -ApplePersistenceIgnoreState pair and
# forward every other argument unchanged. exec keeps the pid.
here=$(dirname "$0")
out=()
skip=0
for arg in "$@"; do
  if [ "$skip" = 1 ]; then skip=0; continue; fi
  if [ "$arg" = "-ApplePersistenceIgnoreState" ]; then skip=1; continue; fi
  out+=("$arg")
done
exec "$here/Herdr.real" "${out[@]}"
SHIM
  chmod +x "$shim"
  mv -f "$shim" "$macos_dir/Herdr"
fi
chmod +x "$macos_dir/Herdr"

"$CODESIGN" --force --deep --sign - "$copy"