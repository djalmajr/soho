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
PYTHON3=/usr/bin/python3

here=$(cd "$(dirname "$0")/.." && pwd -P)
root=$(cd "$here/.." && pwd -P)
source_app=/Applications/Herdr.app
sandbox="$root/.tmp/e2e"
home_dir="$sandbox/home"
app_dir="$sandbox/app"
# The mod the suite drives, installed the way its own README says: the whole
# folder under <fake home>/.config/herdr-app/mods/soho-team/.
mod_src="$root/plugin/herdr-app/soho-team"
config_dir="$home_dir/.config/herdr-app"
mods_dir="$config_dir/mods"
mod_dest="$mods_dir/soho-team"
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

for tool in "$SHASUM" "$PLISTUTIL" "$DITTO" "$CODESIGN" "$PYTHON3"; do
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

# One line per file, "<sha256>  <path relative to the folder>", sorted, so two
# folders can be compared for identity. A symlink anywhere in the tree is
# refused: ditto would copy it as a link and Herdr would read through it.
mod_manifest() {
  local base=$1 rel line
  if [ -L "$base" ]; then
    refuse "$base is a symlink: $(/usr/bin/readlink "$base")"
  fi
  [ -d "$base" ] || refuse "$base is missing"
  line=$(find "$base" -type l -print -quit)
  [ -z "$line" ] || refuse "$base holds a symlink: $line"
  (
    cd "$base" || exit 1
    find . -type f -print | sed 's|^\./||' | LC_ALL=C sort |
      while IFS= read -r rel; do
        "$SHASUM" -a 256 "$rel" || exit 1
      done
  ) || refuse "$base cannot be manifest-ed"
}

refuse_escape "$config_dir" "the mod configuration directory"
refuse_escape "$mods_dir" "the mods directory"

[ -d "$mod_src" ] || refuse "the mod source is missing: $mod_src"
for f in main.js model.js ui.js views.js mod.json icon.svg README.md; do
  [ -f "$mod_src/$f" ] || refuse "the mod source lacks $f: $mod_src/$f"
done

src_manifest=$(mod_manifest "$mod_src")
if [ -d "$mod_dest" ] && [ "$(mod_manifest "$mod_dest")" = "$src_manifest" ]; then
  echo "prepare: mod soho-team is already installed at $mod_dest"
else
  refuse_escape "$mod_dest" "the installed mod"
  mkdir -p "$mods_dir"
  rm -rf "$mod_dest"
  "$DITTO" "$mod_src" "$mod_dest"
  count=$(printf '%s\n' "$src_manifest" | /usr/bin/wc -l | /usr/bin/tr -d ' ')
  echo "prepare: installed mod soho-team ($count files) at $mod_dest"
fi

# The first-run "Welcome to Herdr" sheet opens by itself while the shared
# state carries no frame.welcomed, the key the sheet records when it is
# finished or skipped (frame/welcome/main.js, done()). Pre-seed that key with
# the value the sheet's own skip path writes, so every launch of the copy
# starts past the sheet; a home that already carries the key keeps it.
shared_json="$config_dir/shared.json"
mkdir -p "$config_dir"
if [ -f "$shared_json" ] && "$PYTHON3" -c 'import json, sys; sys.exit(0 if "frame.welcomed" in json.load(open(sys.argv[1])) else 1)' "$shared_json" 2>/dev/null; then
  echo "prepare: frame.welcomed is already set in $shared_json"
else
  "$PYTHON3" - "$shared_json" <<'PY'
import json, os, sys
path = sys.argv[1]
try:
    with open(path) as fh:
        data = json.load(fh)
    if not isinstance(data, dict):
        data = {}
except (OSError, ValueError):
    data = {}
data.setdefault('frame.welcomed', 'skipped')
tmp = path + '.prepare-tmp'
with open(tmp, 'w') as fh:
    json.dump(data, fh)
os.replace(tmp, path)
PY
  echo "prepare: seeded frame.welcomed=skipped in $shared_json"
fi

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