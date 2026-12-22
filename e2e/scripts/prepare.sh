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
# soho renames a copy it removes to <name>.soho-gc-<pid>-<n> and deletes it
# after a last check for a live core; a run started from inside that tree
# would bind a core there in the window before the removal (SOH-865). Any
# component, in any case: the tree may sit below the discard, on a
# case-insensitive file system.
case "$(printf '%s' "$root" | /usr/bin/tr '[:upper:]' '[:lower:]')" in
  *.soho-gc-*)
    echo "prepare: $root is a copy soho is removing; run the suite from a live checkout" >&2
    exit 2
    ;;
esac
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

# Refuses a path that carries a `..` component, that is a symlink or that does
# not resolve inside the sandbox.
# A symlink here would turn one of this script's writes, its rm -rf or its exec
# into a write through, a delete of or a jump to somebody else's app or
# configuration, so the run stops before that can happen.
#
# A path that does not exist yet - the last component of a directory this
# script is about to create, or the temporary file it is about to write - is
# accepted only when its deepest existing ancestor resolves inside the sandbox:
# a link in the middle would send the create, the rm or the mv through it all
# the same, so the ancestor is resolved and checked before those run.
refuse_escape() {
  local p=$1 what=$2 resolved anchor
  # A `..` component is refused first, before the walk to the nearest existing
  # ancestor: that walk never normalizes it, so `<sandbox>/home/missing/../../../
  # escapee` resolves through its ancestor `<sandbox>/home/..` and passes as
  # inside, and the mkdir a caller makes next then creates the directory outside
  # the sandbox. A `..` inside a name (a..b, ..a) is one component and stays.
  case "$p" in
    ..|../*|*/..|*/../*) refuse "$what has a '..' component: $p" ;;
  esac
  if [ -L "$p" ]; then
    refuse "$what is a symlink: $p -> $(/usr/bin/readlink "$p")"
  fi
  if [ -e "$p" ]; then
    resolved=$(canon "$p") || refuse "$what cannot be resolved: $p"
  else
    anchor=$p
    while [ ! -e "$anchor" ] && [ ! -L "$anchor" ] && [ "$anchor" != / ]; do
      anchor=$(dirname "$anchor")
    done
    # A dangling link in the middle points at a place that does not exist
    # yet; a mkdir -p through it would create that place, so it is refused.
    if [ -L "$anchor" ] && [ ! -e "$anchor" ]; then
      refuse "$what has a dangling symlink ancestor: $anchor -> $(/usr/bin/readlink "$anchor")"
    fi
    resolved=$(canon "$anchor") || refuse "$what cannot be resolved: $anchor"
  fi
  under "$resolved" "$sandbox_canon" || refuse "$what resolves to $resolved, outside $sandbox"
}

# Creates one directory and requires it to be a real directory afterwards, so a
# mkdir that fails - a planted regular file, a read-only parent - or a path that
# is a symlink stops here instead of letting a later write go through it.
make_dir() {
  local p=$1 what=$2
  if ! mkdir -p "$p"; then
    refuse "$what cannot be created: $p"
  fi
  if [ -L "$p" ]; then
    refuse "$what is a symlink: $p -> $(/usr/bin/readlink "$p")"
  fi
  if [ ! -d "$p" ]; then
    refuse "$what is not a directory: $p"
  fi
}

# The copy's identity, repaired and checked here and only here. Every path it
# reads or writes is contained first: a planted link at the bundle, at its
# Contents or at Info.plist would turn a plutil read or a plutil -replace into
# a read of, or a write to, somebody else's bundle.
repair_copy_identity() {
  local version built id_built name_built id_now name_now
  refuse_escape "$copy" "the app copy"
  refuse_escape "$copy/Contents" "the bundle's Contents"
  refuse_escape "$macos_dir" "the bundle's MacOS directory"
  refuse_escape "$info_plist" "the bundle's Info.plist"

  version=$("$PLISTUTIL" -extract CFBundleShortVersionString raw "$source_app/Contents/Info.plist")
  built=$("$PLISTUTIL" -extract CFBundleShortVersionString raw "$info_plist" 2>/dev/null || true)
  if [ ! -d "$copy" ] || [ "$version" != "$built" ]; then
    rm -rf "$copy"
    "$DITTO" "$source_app" "$copy"
    # The rebuilt bundle is a tree this script did not contain before: contain
    # it again before the repair writes to it.
    refuse_escape "$copy/Contents" "the bundle's Contents"
    refuse_escape "$info_plist" "the bundle's Info.plist"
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
}

# The shim this script writes, byte for byte. The reuse test compares the whole
# file against it, so a shim left behind by an older version of this script, or
# one edited by hand, is rewritten instead of trusted from its shebang alone.
shim_body() {
  cat <<'SHIM'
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
}

# Writes the shim to a temporary file in the same directory and renames it, so
# the executable path is never a partially written file and never a link.
write_shim() {
  local shim
  shim=$(/usr/bin/mktemp "$macos_dir/.Herdr.shim.XXXXXX") ||
    refuse "the shim's temporary file cannot be created in $macos_dir"
  shim_body > "$shim" || refuse "the shim cannot be written: $shim"
  chmod +x "$shim" || refuse "the shim cannot be made executable: $shim"
  mv -f "$shim" "$macos_dir/Herdr" || refuse "the shim cannot be moved into place: $shim"
}

# The shim is the copy's executable and drops an argument the engine always
# sends, so it is rewritten whenever the file is missing, is not a plain file,
# or differs from what this script writes by one byte.
ensure_shim() {
  if [ -e "$macos_dir/Herdr" ] && [ ! -f "$macos_dir/Herdr" ]; then
    refuse "$macos_dir/Herdr exists and is not a file"
  fi
  if [ ! -f "$macos_dir/Herdr" ] || ! shim_body | cmp -s - "$macos_dir/Herdr"; then
    echo "prepare: writing the copy's shim at $macos_dir/Herdr"
    write_shim
  fi
  chmod +x "$macos_dir/Herdr" || refuse "the shim cannot be made executable: $macos_dir/Herdr"
}

# The shared state is the app's own file: it is read here and frame.welcomed is
# added only when it is missing. A file that does not parse, or that holds a
# JSON value other than an object, is refused with a message and left exactly
# as it is - replacing it with {} would drop whatever the app had stored.
# The write goes to a temporary file in the same directory and is renamed.
seed_shared_state() {
  local out
  refuse_escape "$config_dir" "the mod configuration directory"
  refuse_escape "$shared_json" "the shared state"
  refuse_escape "$shared_json.prepare-tmp" "the shared state's temporary file"
  make_dir "$config_dir" "the mod configuration directory"
  refuse_escape "$shared_json" "the shared state"
  refuse_escape "$shared_json.prepare-tmp" "the shared state's temporary file"

  out=$("$PYTHON3" - "$shared_json" "$shared_json.prepare-tmp" 2>&1 <<'PY'
import json, os, sys
path, tmp = sys.argv[1], sys.argv[2]
seeded = True
if os.path.lexists(path):
    try:
        with open(path) as fh:
            data = json.load(fh)
    except OSError as exc:
        sys.stderr.write('the shared state cannot be read: %s\n' % exc)
        sys.exit(2)
    except ValueError as exc:
        sys.stderr.write('the shared state does not parse as JSON: %s\n' % exc)
        sys.exit(2)
    if not isinstance(data, dict):
        sys.stderr.write('the shared state is %s, not a JSON object\n' % type(data).__name__)
        sys.exit(2)
    seeded = 'frame.welcomed' not in data
else:
    data = {}
if not seeded:
    print('kept')
    sys.exit(0)
data['frame.welcomed'] = 'skipped'
with open(tmp, 'w') as fh:
    json.dump(data, fh)
os.replace(tmp, path)
print('seeded')
PY
  ) || {
    printf '%s\n' "$out" >&2
    refuse "the shared state was left alone: $shared_json"
  }
  case "$out" in
    seeded) echo "prepare: seeded frame.welcomed=skipped in $shared_json" ;;
    kept) echo "prepare: frame.welcomed is already set in $shared_json" ;;
    *) refuse "the shared state answer is not one this script writes: $out" ;;
  esac
}

# Sourced by e2e/scripts/scripts.test.sh for the functions above and nothing
# else: the caller sets the paths, so no directory is created and no program of
# the copy is run. Executed, this variable makes the script stop instead of
# building a copy.
if [ "${SOHO_E2E_SCRIPTS_LIB:-0}" = 1 ]; then
  # Library mode exists only for a caller that sources the script. Executed
  # with the variable set (leaked into the environment of npm run test:e2e,
  # say), the script would otherwise end with success without doing its work,
  # so it refuses instead.
  # "return" works only in a sourced file, whatever $0 holds; in a subshell it
  # probes that without leaving the file.
  if ! (return 0 2>/dev/null); then
    echo "prepare.sh: SOHO_E2E_SCRIPTS_LIB=1 is for sourcing by scripts.test.sh; unset it to run" >&2
    exit 2
  fi
  return 0
fi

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

make_dir "$sandbox" "the sandbox"
sandbox_canon=$(canon "$sandbox") || refuse "the sandbox cannot be resolved: $sandbox"
[ "$sandbox_canon" = "$expected_sandbox" ] || refuse "$sandbox resolves to $sandbox_canon, not $expected_sandbox"

make_dir "$home_dir" "the home directory"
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
info_plist="$copy/Contents/Info.plist"
repair_copy_identity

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
  make_dir "$mods_dir" "the mods directory"
  rm -rf "$mod_dest"
  "$DITTO" "$mod_src" "$mod_dest"
  count=$(printf '%s\n' "$src_manifest" | /usr/bin/wc -l | /usr/bin/tr -d ' ')
  echo "prepare: installed mod soho-team ($count files) at $mod_dest"
fi

# The first-run "Welcome to Herdr" sheet opens by itself while the shared
# state carries no frame.welcomed, the key the sheet records when it is
# finished or skipped (frame/welcome/main.js, done()). Pre-seed that key with
# the value the sheet's own skip path writes, so every launch of the copy
# starts past the sheet; a home that already carries the key keeps it, and a
# state that is not a JSON object is refused instead of replaced.
shared_json="$config_dir/shared.json"
seed_shared_state

# The engine puts -ApplePersistenceIgnoreState YES first in every launch and
# Herdr exits on an unknown argument, so the copy's executable is a shim that
# drops that pair and execs the real binary, keeping the pid the engine tracks.
#
# Both are contained before the move: a link at either one would move, or
# replace, a file of somebody else's.
refuse_escape "$macos_dir/Herdr" "the shim"
refuse_escape "$macos_dir/Herdr.real" "the real binary"
if [ ! -L "$macos_dir/Herdr.real" ] && [ ! -e "$macos_dir/Herdr.real" ]; then
  mv "$macos_dir/Herdr" "$macos_dir/Herdr.real" || refuse "the real binary cannot be moved: $macos_dir/Herdr"
fi
if [ ! -x "$macos_dir/Herdr.real" ]; then
  refuse "$macos_dir/Herdr.real is missing or not executable"
fi
ensure_shim

"$CODESIGN" --force --deep --sign - "$copy"