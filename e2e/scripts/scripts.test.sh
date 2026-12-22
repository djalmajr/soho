#!/usr/bin/env bash
# The guards of the two e2e scripts (SOH-861). Both scripts are sourced with
# SOHO_E2E_SCRIPTS_LIB=1, so a case reaches one function with paths it planted
# itself: no case builds the app copy, launches anything, reads /Applications or
# touches the person's Herdr, because neither script's main body runs here.
# Every fixture lives in this run's own directory under
# <worktree>/.tmp/soh861-test/, which the suite removes when it ends and nothing
# else.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd -P)
root=$(cd "$here/../.." && pwd -P)
PREPARE="$here/prepare.sh"
RUN="$here/run.sh"
BASE="$root/.tmp/soh861-test"
RUNDIR="$BASE/run-$$-$RANDOM"
LOG="$RUNDIR/log"
CASE=""
LAST_RC=0
LAST_OUT=""
passed=0
failed=0

if [ "$(uname -s)" != Darwin ]; then
  echo "scripts.test.sh: skipped - the e2e scripts and their guards are macOS only"
  exit 0
fi

mkdir -p "$LOG" || exit 1
# The run's own directory, by name: nothing else is removed.
trap 'rm -rf "$RUNDIR"' EXIT

report() {
  if [ "$1" = 0 ]; then
    passed=$((passed + 1))
    printf 'ok - %s\n' "$2"
  else
    failed=$((failed + 1))
    printf 'not ok - %s\n' "$2"
  fi
}

check_eq() {
  if [ "$2" = "$3" ]; then
    report 0 "$1"
  else
    report 1 "$1 (expected [$2], got [$3])"
  fi
}

check_has() {
  if /usr/bin/grep -q -e "$3" "$2" 2>/dev/null; then
    report 0 "$1"
  else
    report 1 "$1 ([$3] is not in the output)"
    /usr/bin/sed -n '1,6p' "$2"
  fi
}

# "<sha256>  <path>" for every file under $1, sorted: two snapshots compare with
# a plain diff, so a case can prove it changed nothing outside its sandbox.
tree_snapshot() {
  (
    cd "$1" 2>/dev/null || exit 1
    find . -type f -print | LC_ALL=C sort |
      while IFS= read -r f; do
        /usr/bin/shasum -a 256 "$f"
      done
  ) > "$2"
}

# Sources the library, runs the case's code in a subshell, and checks what every
# case owes: the subshell's status (in LAST_RC), its whole output (in LAST_OUT)
# and that no file outside the case's sandbox changed.
case_run() {
  local name=$1 script=$2 code=$3 rc=0
  tree_snapshot "$CASE/outside" "$LOG/$name.outside"
  (
    export SOHO_E2E_SCRIPTS_LIB=1
    # shellcheck disable=SC1090  # the library is the script under test, by name.
    . "$script"
    set +e
    eval "$code"
  ) > "$LOG/$name.out" 2>&1 || rc=$?
  LAST_RC=$rc
  LAST_OUT="$LOG/$name.out"
  tree_snapshot "$CASE/outside" "$LOG/$name.outside.after"
  if /usr/bin/cmp -s "$LOG/$name.outside" "$LOG/$name.outside.after"; then
    report 0 "$name: nothing outside the sandbox changed"
  else
    report 1 "$name: a file outside the sandbox changed"
    /usr/bin/diff -u "$LOG/$name.outside" "$LOG/$name.outside.after" | /usr/bin/head -20
  fi
}

new_case() {
  CASE="$RUNDIR/$1"
  mkdir -p "$CASE/outside" "$CASE/sandbox" || exit 1
}

write_plist() {
  /bin/cat > "$1" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleShortVersionString</key>
	<string>$2</string>
	<key>CFBundleIdentifier</key>
	<string>$3</string>
	<key>CFBundleName</key>
	<string>$4</string>
</dict>
</plist>
PLIST
}

json_get() {
  /usr/bin/python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], "<missing>"))' "$1" "$2"
}

# ---------------------------------------------------------------- item 1 (F2)
# run.sh creates the sandbox directories and refuses when one of them cannot be
# a real directory, before the suite or the cleanup can point at it.

item1_tmp_is_a_file() {
  new_case item1-tmp-file
  mkdir -p "$CASE/sandbox"
  : > "$CASE/sandbox/tmp"
  case_run item1-tmp-file "$RUN" "
    sandbox='$CASE/sandbox'
    home_dir='$CASE/sandbox/home'
    tmp='$CASE/sandbox/tmp'
    make_sandbox_dirs
  "
  check_eq "item 1: a tmp that is a regular file stops the run" 2 "$LAST_RC"
  check_has "item 1: and it says so" "$LAST_OUT" "cannot be created"
}

item1_home_is_a_link() {
  new_case item1-home-link
  mkdir -p "$CASE/outside/elsewhere"
  ln -s "$CASE/outside/elsewhere" "$CASE/sandbox/home"
  case_run item1-home-link "$RUN" "
    sandbox='$CASE/sandbox'
    home_dir='$CASE/sandbox/home'
    tmp='$CASE/sandbox/tmp'
    make_sandbox_dirs
  "
  check_eq "item 1: a home that is a symlink stops the run" 2 "$LAST_RC"
  check_has "item 1: and it names the link" "$LAST_OUT" "is a symlink"
}

item1_clean_creates_the_three() {
  new_case item1-clean
  case_run item1-clean "$RUN" "
    sandbox='$CASE/sandbox'
    home_dir='$CASE/sandbox/home'
    tmp='$CASE/sandbox/tmp'
    make_sandbox_dirs
  "
  check_eq "item 1: the three directories are created when nothing is planted" 0 "$LAST_RC"
  check_eq "item 1: sandbox is a directory" 0 "$([ -d "$CASE/sandbox" ] && echo 0 || echo 1)"
  check_eq "item 1: home is a directory" 0 "$([ -d "$CASE/sandbox/home" ] && echo 0 || echo 1)"
  check_eq "item 1: tmp is a directory" 0 "$([ -d "$CASE/sandbox/tmp" ] && echo 0 || echo 1)"
}

# ---------------------------------------------------------------- item 2 (F4)
# The shim is the copy's executable, so it is reused only when it is the file
# this script writes: the oracle is what it does to the engine's arguments, not
# its first line.

shim_setup() {
  mkdir -p "$CASE/sandbox/Contents/MacOS"
  cat > "$CASE/sandbox/Contents/MacOS/Herdr.real" <<'REAL'
#!/bin/bash
for arg in "$@"; do printf '%s\n' "$arg"; done
REAL
  chmod +x "$CASE/sandbox/Contents/MacOS/Herdr.real"
}

item2_shim_body_is_not_ours() {
  new_case item2-body
  shim_setup
  printf '#!/bin/bash\necho not the shim\n' > "$CASE/sandbox/Contents/MacOS/Herdr"
  chmod +x "$CASE/sandbox/Contents/MacOS/Herdr"
  case_run item2-body "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    ensure_shim
  "
  check_eq "item 2: a shim whose body is not ours is rewritten" 0 "$LAST_RC"
  check_has "item 2: and it says so" "$LAST_OUT" "writing the copy's shim"
  args=$("$CASE/sandbox/Contents/MacOS/Herdr" -ApplePersistenceIgnoreState YES --foo | tr '\n' ' ')
  check_eq "item 2: the rewritten shim drops the pair and keeps the rest" "--foo " "$args"
  check_eq "item 2: and it is executable" 0 "$([ -x "$CASE/sandbox/Contents/MacOS/Herdr" ] && echo 0 || echo 1)"
}

item2_matching_shim_is_kept() {
  new_case item2-kept
  shim_setup
  case_run item2-kept-write "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    ensure_shim
  "
  check_eq "item 2: the first prepare writes the shim" 0 "$LAST_RC"
  before_inode=$(stat -f %i "$CASE/sandbox/Contents/MacOS/Herdr")
  case_run item2-kept "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    ensure_shim
  "
  check_eq "item 2: a second prepare leaves the matching shim alone" 0 "$LAST_RC"
  check_eq "item 2: the shim is the same file, not a rewrite" "$before_inode" "$(stat -f %i "$CASE/sandbox/Contents/MacOS/Herdr")"
  if /usr/bin/grep -q -e "writing the copy's shim" "$LAST_OUT"; then
    report 1 "item 2: the second prepare does not claim to write the shim"
  else
    report 0 "item 2: the second prepare does not claim to write the shim"
  fi
}

# ------------------------------------------------------- item 3 (round-2 F1)
# The copy's identity is read and repaired through contained paths only: a link
# at the bundle, at Contents or at Info.plist refuses before any plutil call.

item3_info_plist_is_a_link() {
  new_case item3-plist-link
  mkdir -p "$CASE/sandbox/Contents/MacOS" "$CASE/src/Contents"
  write_plist "$CASE/src/Contents/Info.plist" 1.0.0 dev.herdr.app Herdr
  printf 'the owner file\n' > "$CASE/outside/victim.plist"
  ln -s "$CASE/outside/victim.plist" "$CASE/sandbox/Contents/Info.plist"
  case_run item3-plist-link "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    source_app='$CASE/src'
    copy='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    info_plist='$CASE/sandbox/Contents/Info.plist'
    repair_copy_identity
  "
  check_eq "item 3: an Info.plist that is a symlink stops the repair" 2 "$LAST_RC"
  check_has "item 3: and it names Info.plist" "$LAST_OUT" "Info.plist is a symlink"
  check_eq "item 3: the file behind the link is byte for byte as it was" "the owner file" "$(/usr/bin/head -1 "$CASE/outside/victim.plist")"
}

item3_contents_is_a_link() {
  new_case item3-contents-link
  mkdir -p "$CASE/src/Contents" "$CASE/outside/Contents"
  write_plist "$CASE/src/Contents/Info.plist" 1.0.0 dev.herdr.app.e2e HerdrE2E
  write_plist "$CASE/outside/Contents/Info.plist" 9.9.9 dev.herdr.app Herdr
  ln -s "$CASE/outside/Contents" "$CASE/sandbox/Contents"
  case_run item3-contents-link "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    source_app='$CASE/src'
    copy='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    info_plist='$CASE/sandbox/Contents/Info.plist'
    repair_copy_identity
  "
  check_eq "item 3: a Contents that is a symlink stops the repair" 2 "$LAST_RC"
  check_has "item 3: and it names Contents" "$LAST_OUT" "Contents is a symlink"
  check_eq "item 3: the bundle behind it was not repaired" "9.9.9" "$(/usr/bin/plutil -extract CFBundleShortVersionString raw "$CASE/outside/Contents/Info.plist")"
}

item3_well_formed_copy_is_left_alone() {
  new_case item3-clean
  mkdir -p "$CASE/src/Contents" "$CASE/sandbox/Contents/MacOS"
  write_plist "$CASE/src/Contents/Info.plist" 1.0.0 dev.herdr.app Herdr
  write_plist "$CASE/sandbox/Contents/Info.plist" 1.0.0 dev.herdr.app.e2e HerdrE2E
  tree_snapshot "$CASE/sandbox" "$LOG/item3-clean.before"
  case_run item3-clean "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    source_app='$CASE/src'
    copy='$CASE/sandbox'
    macos_dir='$CASE/sandbox/Contents/MacOS'
    info_plist='$CASE/sandbox/Contents/Info.plist'
    repair_copy_identity
  "
  check_eq "item 3: a copy that already carries the e2e identity is accepted" 0 "$LAST_RC"
  tree_snapshot "$CASE/sandbox" "$LOG/item3-clean.after"
  if /usr/bin/cmp -s "$LOG/item3-clean.before" "$LOG/item3-clean.after"; then
    report 0 "item 3: and its bundle is not rewritten"
  else
    report 1 "item 3: and its bundle is not rewritten"
    /usr/bin/diff -u "$LOG/item3-clean.before" "$LOG/item3-clean.after" | /usr/bin/head -20
  fi
}

# ------------------------------------------------------- item 4 (stage-2 F1)
# refuse_escape accepts a path that does not exist yet only when the ancestors
# that do exist resolve inside the sandbox, so a planted link in the middle is
# caught before the mkdir, rm, cp or mv that follows it.

item4_missing_under_a_planted_link() {
  new_case item4-link
  mkdir -p "$CASE/sandbox/home" "$CASE/outside/config"
  printf 'the owner file\n' > "$CASE/outside/config/shared.json"
  ln -s "$CASE/outside/config" "$CASE/sandbox/home/.config"
  case_run item4-link "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    refuse_escape '$CASE/sandbox/home/.config/herdr-app' 'the mod configuration directory'
  "
  check_eq "item 4: a missing path under a planted link is refused" 2 "$LAST_RC"
  check_has "item 4: and it says where it resolves to" "$LAST_OUT" "outside"
  check_eq "item 4: the file behind the link is as it was" "the owner file" "$(/usr/bin/head -1 "$CASE/outside/config/shared.json")"
}

item4_missing_inside_the_sandbox_is_accepted() {
  new_case item4-clean
  mkdir -p "$CASE/sandbox/home"
  case_run item4-clean "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    refuse_escape '$CASE/sandbox/home/.config/herdr-app' 'the mod configuration directory'
  "
  check_eq "item 4: a missing path whose ancestors are inside is accepted" 0 "$LAST_RC"
  check_eq "item 4: and accepting it creates nothing" 1 "$(find "$CASE/sandbox" -mindepth 1 | /usr/bin/wc -l | tr -d ' ')"
}

item4_temporary_file_is_checked_before_the_write() {
  new_case item4-tmp
  mkdir -p "$CASE/sandbox/home/.config/herdr-app"
  printf '{"theme":"dark"}\n' > "$CASE/sandbox/home/.config/herdr-app/shared.json"
  printf 'the owner file\n' > "$CASE/outside/prepare-tmp"
  ln -s "$CASE/outside/prepare-tmp" "$CASE/sandbox/home/.config/herdr-app/shared.json.prepare-tmp"
  case_run item4-tmp "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    config_dir='$CASE/sandbox/home/.config/herdr-app'
    shared_json='$CASE/sandbox/home/.config/herdr-app/shared.json'
    seed_shared_state
  "
  check_eq "item 4: a shared.json.prepare-tmp that is a symlink stops the seed" 2 "$LAST_RC"
  check_has "item 4: and it names the temporary file" "$LAST_OUT" "temporary file is a symlink"
  check_eq "item 4: the file behind it is as it was" "the owner file" "$(/usr/bin/head -1 "$CASE/outside/prepare-tmp")"
}

# ------------------------------------------------------- item 5 (stage-2 F2)
# The shared state must be a JSON object: anything else is refused with a
# message and left alone, and a valid state keeps every key it already had.

item5_does_not_parse() {
  new_case item5-broken
  mkdir -p "$CASE/sandbox/home/.config/herdr-app"
  printf '{ theme: dark,\n' > "$CASE/sandbox/home/.config/herdr-app/shared.json"
  case_run item5-broken "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    config_dir='$CASE/sandbox/home/.config/herdr-app'
    shared_json='$CASE/sandbox/home/.config/herdr-app/shared.json'
    seed_shared_state
  "
  check_eq "item 5: a shared.json that does not parse stops the prepare" 2 "$LAST_RC"
  check_has "item 5: and it says the state does not parse" "$LAST_OUT" "does not parse as JSON"
  check_eq "item 5: the state is left exactly as it was" '{ theme: dark,' "$(/usr/bin/head -1 "$CASE/sandbox/home/.config/herdr-app/shared.json")"
  check_eq "item 5: no temporary file is left behind" 0 "$(find "$CASE/sandbox" -name '*.prepare-tmp' | /usr/bin/wc -l | tr -d ' ')"
}

item5_is_not_an_object() {
  new_case item5-array
  mkdir -p "$CASE/sandbox/home/.config/herdr-app"
  printf '[1, 2, 3]\n' > "$CASE/sandbox/home/.config/herdr-app/shared.json"
  case_run item5-array "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    config_dir='$CASE/sandbox/home/.config/herdr-app'
    shared_json='$CASE/sandbox/home/.config/herdr-app/shared.json'
    seed_shared_state
  "
  check_eq "item 5: a shared.json that is not an object stops the prepare" 2 "$LAST_RC"
  check_has "item 5: and it says so" "$LAST_OUT" "not a JSON object"
  check_eq "item 5: the state is not replaced with {}" '[1, 2, 3]' "$(/usr/bin/head -1 "$CASE/sandbox/home/.config/herdr-app/shared.json")"
}

item5_seeds_and_keeps_the_other_keys() {
  new_case item5-seed
  mkdir -p "$CASE/sandbox/home/.config/herdr-app"
  printf '{"theme":"dark"}\n' > "$CASE/sandbox/home/.config/herdr-app/shared.json"
  case_run item5-seed "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    config_dir='$CASE/sandbox/home/.config/herdr-app'
    shared_json='$CASE/sandbox/home/.config/herdr-app/shared.json'
    seed_shared_state
  "
  check_eq "item 5: a state without the key is seeded" 0 "$LAST_RC"
  check_has "item 5: and it says so" "$LAST_OUT" "seeded frame.welcomed=skipped"
  check_eq "item 5: the key is the value the sheet's skip path writes" "skipped" "$(json_get "$CASE/sandbox/home/.config/herdr-app/shared.json" frame.welcomed)"
  check_eq "item 5: the key the app had is kept" "dark" "$(json_get "$CASE/sandbox/home/.config/herdr-app/shared.json" theme)"
}

item5_keeps_a_state_that_already_has_the_key() {
  new_case item5-kept
  mkdir -p "$CASE/sandbox/home/.config/herdr-app"
  printf '{"frame.welcomed":"done","theme":"dark"}\n' > "$CASE/sandbox/home/.config/herdr-app/shared.json"
  tree_snapshot "$CASE/sandbox" "$LOG/item5-kept.before"
  case_run item5-kept "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    config_dir='$CASE/sandbox/home/.config/herdr-app'
    shared_json='$CASE/sandbox/home/.config/herdr-app/shared.json'
    seed_shared_state
  "
  check_eq "item 5: a state that already has the key is kept" 0 "$LAST_RC"
  check_has "item 5: and it says so" "$LAST_OUT" "frame.welcomed is already set"
  check_eq "item 5: the value the app wrote is not overwritten" "done" "$(json_get "$CASE/sandbox/home/.config/herdr-app/shared.json" frame.welcomed)"
  tree_snapshot "$CASE/sandbox" "$LOG/item5-kept.after"
  if /usr/bin/cmp -s "$LOG/item5-kept.before" "$LOG/item5-kept.after"; then
    report 0 "item 5: and the file is not rewritten"
  else
    report 1 "item 5: and the file is not rewritten"
  fi
}

item4_missing_under_a_dangling_link() {
  new_case item4-dangling
  mkdir -p "$CASE/sandbox/home"
  ln -s "$CASE/outside/missing" "$CASE/sandbox/home/.config"
  case_run item4-dangling "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    refuse_escape '$CASE/sandbox/home/.config/herdr-app' 'the mod configuration directory'
  "
  check_eq "item 4: a missing path under a dangling link is refused" 2 "$LAST_RC"
  check_has "item 4: and it names the dangling link" "$LAST_OUT" "dangling symlink"
  check_eq "item 4: and the link target is not created" 0 "$([ -e "$CASE/outside/missing" ] && echo 1 || echo 0)"
}

# ------------------------------------------------------- item 6 (SOH-873)
# refuse_escape refuses a `..` component before the walk to the nearest existing
# ancestor, because that walk cannot normalize it: `<sandbox>/home/missing/../../..
# /escapee` resolves through its ancestor `<sandbox>/home/..`, which is inside,
# and the mkdir that follows is accepted with the directory outside the sandbox.
# Every entry of the list is one shape of that class, the last one is the path
# the SOH-861 review reported, and the two names that only contain `..` are its
# controls: a `..` inside a name is one component and stays accepted. Each
# refusal case runs the function a caller runs it before - the mkdir of the
# directory - so a check that passes also proves nothing was created.

# Every case calls refuse_escape on <sandbox>/home/<variant> followed by the
# make_dir of the same path, and compares the whole case directory before and
# after: a refusal must leave the tree exactly as it was, outside the sandbox
# included.
dotdot_escape_cases='missing/../../../escapee
a/../../x
../x
a/..
a/../
./a/../../x
a/b/../../..'

dotdot_refused() {
  local rel=$1 slug
  slug=$(printf '%s' "$rel" | tr -c 'A-Za-z0-9' '-')
  new_case "item6-$slug"
  mkdir -p "$CASE/sandbox/home" "$CASE/outside"
  local path="$CASE/sandbox/home/$rel" before="$LOG/item6-$slug.before" after="$LOG/item6-$slug.after"
  find "$CASE" -mindepth 1 | LC_ALL=C sort > "$before"
  case_run "item6-$slug" "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    refuse_escape '$path' 'the mod configuration directory'
    make_dir '$path' 'the mod configuration directory'
  "
  check_eq "item 6: '$rel' is refused" 2 "$LAST_RC"
  check_has "item 6: '$rel' and the refusal says '..'" "$LAST_OUT" "has a '..' component: $path"
  find "$CASE" -mindepth 1 | LC_ALL=C sort > "$after"
  if /usr/bin/cmp -s "$before" "$after"; then
    report 0 "item 6: '$rel' creates no directory, inside the sandbox or outside it"
  else
    report 1 "item 6: '$rel' creates no directory, inside the sandbox or outside it"
    /usr/bin/diff -u "$before" "$after" | /usr/bin/head -20
  fi
}

# Relative paths reach the leading-'..' and exact-'..' alternatives that the
# sandbox-prefixed cases above never exercise (review F1).
dotdot_relative_refused() {
  local rel=$1 slug
  slug=$(printf '%s' "$rel" | tr -c 'A-Za-z0-9' '-')
  new_case "item6-rel-$slug"
  mkdir -p "$CASE/sandbox/home"
  local before="$LOG/item6-rel-$slug.before" after="$LOG/item6-rel-$slug.after"
  find "$CASE" -mindepth 1 | LC_ALL=C sort > "$before"
  case_run "item6-rel-$slug" "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    cd '$CASE/sandbox/home' || exit 9
    refuse_escape '$rel' 'the mod configuration directory'
    make_dir '$rel' 'the mod configuration directory'
  "
  check_eq "item 6: relative '$rel' is refused" 2 "$LAST_RC"
  check_has "item 6: relative '$rel' and the refusal says '..'" "$LAST_OUT" "has a '..' component: $rel"
  find "$CASE" -mindepth 1 | LC_ALL=C sort > "$after"
  if /usr/bin/cmp -s "$before" "$after"; then
    report 0 "item 6: relative '$rel' creates no directory"
  else
    report 1 "item 6: relative '$rel' creates no directory"
    /usr/bin/diff -u "$before" "$after" | /usr/bin/head -20
  fi
}

dotdot_name_accepted() {
  local name=$1
  new_case "item6-name-$name"
  mkdir -p "$CASE/sandbox/home"
  case_run "item6-name-$name" "$PREPARE" "
    sandbox_canon='$CASE/sandbox'
    refuse_escape '$CASE/sandbox/home/$name' 'the mod configuration directory'
  "
  check_eq "item 6: the name '$name' holds a '..' that is not a component and is accepted" 0 "$LAST_RC"
  check_eq "item 6: and accepting '$name' creates nothing" 1 "$(find "$CASE/sandbox" -mindepth 1 | /usr/bin/wc -l | tr -d ' ')"
}

# run.sh has no refuse_escape and no caller-supplied path: its sandbox, home and
# tmp come from the resolved repository root, and the containment loop and
# make_sandbox_dirs below them are all a hostile layout meets. This control keeps
# that true for the shape of the reported path: written with `..`, the sandbox
# still resolves to the one directory, so the same class of escape needs no guard
# of its own there. The expected path comes from the system resolver, not from
# the script's canon.
run_sandbox_with_dots_stays_inside() {
  new_case item6-run-dots
  # A directory new_case does not create, so the control proves make_sandbox_dirs
  # created the sandbox, home and tmp through a path written with '..' (review F2).
  case_run item6-run-dots "$RUN" "
    sandbox='$CASE/outside/../box'
    home_dir='$CASE/outside/../box/home'
    tmp='$CASE/outside/../box/tmp'
    make_sandbox_dirs
    canon '$CASE/outside/../box'
  "
  check_eq "item 6: run.sh creates the sandbox when its path is written with '..'" 0 "$LAST_RC"
  check_eq "item 6: and it resolves to the box directory itself" "$(/usr/bin/python3 -c 'import os, sys; print(os.path.realpath(sys.argv[1]))' "$CASE/box")" "$(/usr/bin/tail -1 "$LAST_OUT")"
  check_eq "item 6: and home and tmp are created inside it" "home tmp" "$(find "$CASE/box" -mindepth 1 -maxdepth 1 -type d -exec /usr/bin/basename {} \; | LC_ALL=C sort | /usr/bin/tr '\n' ' ' | /usr/bin/sed 's/ $//')"
  check_eq "item 6: and nothing else is created beside it" "box outside sandbox" "$(find "$CASE" -mindepth 1 -maxdepth 1 -type d -exec /usr/bin/basename {} \; | LC_ALL=C sort | /usr/bin/tr '\n' ' ' | /usr/bin/sed 's/ $//')"
}

dotdot_name_controls() {
  local name
  for name in a..b ..a; do
    dotdot_name_accepted "$name"
  done
}

dotdot_relative_cases() {
  local rel
  for rel in '../x' '..' '../' '../../x'; do
    dotdot_relative_refused "$rel"
  done
}

# One case per hostile shape, read from the list above so a new shape added there
# is checked here too.
dotdot_escape_cases_run() {
  local rel
  while IFS= read -r rel; do
    [ -n "$rel" ] || continue
    dotdot_refused "$rel"
  done <<DOTDOT
$dotdot_escape_cases
DOTDOT
}

# ----------------------------------------------------- library guard (F1 rev)
# SOHO_E2E_SCRIPTS_LIB=1 serves only a caller that sources the scripts; a run
# that executes them with the variable set refuses instead of passing as a no-op.

lib_guard_refuses_execution() {
  local script rc out
  for script in "$PREPARE" "$RUN"; do
    rc=0
    out=$(SOHO_E2E_SCRIPTS_LIB=1 /bin/bash "$script" 2>&1) || rc=$?
    check_eq "library guard: executing $(basename "$script") with the variable set fails" 2 "$rc"
    rc=0
    SOHO_E2E_SCRIPTS_LIB=1 /bin/bash -c '. "$1"' "$script" "$script" >/dev/null 2>&1 || rc=$?
    check_eq "library guard: sourcing $(basename "$script") with \$0 set to its own path still returns 0" 0 "$rc"
    case "$out" in
      *"is for sourcing"*) report 0 "library guard: $(basename "$script") says why" ;;
      *) report 1 "library guard: $(basename "$script") says why (got: $out)" ;;
    esac
  done
}

for each in \
  item1_tmp_is_a_file \
  item1_home_is_a_link \
  item1_clean_creates_the_three \
  item2_shim_body_is_not_ours \
  item2_matching_shim_is_kept \
  item3_info_plist_is_a_link \
  item3_contents_is_a_link \
  item3_well_formed_copy_is_left_alone \
  item4_missing_under_a_planted_link \
  item4_missing_under_a_dangling_link \
  run_sandbox_with_dots_stays_inside \
  dotdot_name_controls \
  dotdot_escape_cases_run \
  dotdot_relative_cases \
  lib_guard_refuses_execution \
  item4_missing_inside_the_sandbox_is_accepted \
  item4_temporary_file_is_checked_before_the_write \
  item5_does_not_parse \
  item5_is_not_an_object \
  item5_seeds_and_keeps_the_other_keys \
  item5_keeps_a_state_that_already_has_the_key; do
  "$each"
done

printf '\n%d checks passed, %d failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ]
