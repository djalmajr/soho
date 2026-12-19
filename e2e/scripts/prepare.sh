#!/usr/bin/env bash
# Builds the app the desktop suite drives, and the short home it runs under.
# Every path this script writes, removes or executes is resolved and required to
# stay inside .tmp/e2e/: /Applications/Herdr.app is only read and copied, never
# launched, stopped or written.
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
source_app=/Applications/Herdr.app
sandbox="$root/.tmp/e2e"
copy="$sandbox/app/HerdrE2E.app"
home_dir="$sandbox/home"
macos_dir="$copy/Contents/MacOS"
# The app serves its control socket at <home>/.config/herdr-app/herdr-app.sock
# and macOS refuses a socket path over 103 bytes, so the home is a short /tmp
# path: one link per checkout, named after the repository root, so two checkouts
# on one host never share it. run.sh derives the same path; keep the line equal.
link=/tmp/soho-e2e-$(printf '%s' "$root" | shasum -a 256 | cut -c1-8)

refuse() {
  echo "prepare: $*" >&2
  exit 2
}

# Resolves the leading components of $1 that exist, so a path written through
# the /tmp link and the same path written through the real directory compare
# equal. A path whose components do not exist yet is printed as it is.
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
  printf '%s%s\n' "$(cd "$pre" && pwd -P)" "${p#"$pre"}"
}

# Refuses a path that is a symlink or that resolves outside the sandbox. A
# symlink here would turn one of this script's writes, its rm -rf or its exec
# into a write through, a delete of or a jump to somebody else's app or
# configuration, so the run stops before that can happen.
refuse_escape() {
  local p=$1 what=$2 resolved
  if [ -L "$p" ]; then
    refuse "$what is a symlink: $p -> $(readlink "$p")"
  fi
  [ -e "$p" ] || return 0
  resolved=$(canon_path "$p")
  case "$resolved/" in
    "$sandbox_real"/*) return 0 ;;
  esac
  refuse "$what resolves to $resolved, outside $sandbox"
}

# The sandbox is reached without any symlink: one here would move every write,
# every rm and every exec of this script out of the repository.
for p in "$root/.tmp" "$sandbox"; do
  if [ -L "$p" ]; then
    refuse "$p is a symlink: $p -> $(readlink "$p")"
  fi
done

mkdir -p "$sandbox"
sandbox_real=$(cd "$sandbox" && pwd -P)
if [ "$(cd "$sandbox" && pwd)" != "$sandbox_real" ]; then
  refuse "$sandbox resolves to $sandbox_real"
fi

mkdir -p "$home_dir"
refuse_escape "$sandbox/app" "the app directory"
refuse_escape "$home_dir" "the home directory"

if [ -L "$link" ]; then
  if [ "$(readlink "$link")" != "$home_dir" ]; then
    refuse "$link links to $(readlink "$link"), not $home_dir"
  fi
  case "$(cd "$link" && pwd -P)/" in
    "$sandbox_real"/*) : ;;
    *) refuse "$link resolves to $(cd "$link" && pwd -P), outside $sandbox" ;;
  esac
elif [ -e "$link" ]; then
  refuse "$link exists and is not our link to $home_dir"
else
  ln -s "$home_dir" "$link"
fi

# A copy with its own bundle id: LaunchServices hands a dev.herdr.app launch to
# whatever copy is already running, and a person's instance usually is.
refuse_escape "$copy" "the app copy"
version=$(/usr/bin/plutil -extract CFBundleShortVersionString raw "$source_app/Contents/Info.plist")
built=$(/usr/bin/plutil -extract CFBundleShortVersionString raw "$copy/Contents/Info.plist" 2>/dev/null || true)
if [ ! -d "$copy" ] || [ "$version" != "$built" ]; then
  rm -rf "$copy"
  ditto "$source_app" "$copy"
  /usr/bin/plutil -replace CFBundleIdentifier -string dev.herdr.app.e2e "$copy/Contents/Info.plist"
  /usr/bin/plutil -replace CFBundleName -string HerdrE2E "$copy/Contents/Info.plist"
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
  shim=$(mktemp "$macos_dir/.Herdr.shim.XXXXXX")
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

codesign --force --deep --sign - "$copy"