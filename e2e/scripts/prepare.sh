#!/usr/bin/env bash
# Builds the app the desktop suite drives, and the short home it runs under.
# Nothing here touches /Applications/Herdr.app or the home a person uses.
set -euo pipefail

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
source_app=/Applications/Herdr.app
copy="$root/.tmp/e2e/app/HerdrE2E.app"
fake_home="$root/.tmp/e2e/home"

# The app serves its control socket at <home>/.config/herdr-app/herdr-app.sock
# and macOS refuses a socket path over 103 bytes, so the home is a short /tmp
# path: one link per checkout, named after the repository root, so two checkouts
# on one host never share it. run.sh derives the same path; keep the line equal.
link=/tmp/soho-e2e-$(printf '%s' "$root" | shasum -a 256 | cut -c1-8)

mkdir -p "$fake_home"
if [ -L "$link" ]; then
  if [ "$(readlink "$link")" != "$fake_home" ]; then
    echo "prepare: refusing to use $link: it links to $(readlink "$link"), not $fake_home" >&2
    exit 2
  fi
elif [ -e "$link" ]; then
  echo "prepare: refusing to use $link: it exists and is not our link to $fake_home" >&2
  exit 2
else
  ln -s "$fake_home" "$link"
fi

# A copy with its own bundle id: LaunchServices hands a dev.herdr.app launch to
# whatever copy is already running, and a person's instance usually is.
version=$(/usr/bin/plutil -extract CFBundleShortVersionString raw "$source_app/Contents/Info.plist")
built=$(/usr/bin/plutil -extract CFBundleShortVersionString raw "$copy/Contents/Info.plist" 2>/dev/null || true)
if [ ! -d "$copy" ] || [ "$version" != "$built" ]; then
  rm -rf "$copy"
  ditto "$source_app" "$copy"
  /usr/bin/plutil -replace CFBundleIdentifier -string dev.herdr.app.e2e "$copy/Contents/Info.plist"
  /usr/bin/plutil -replace CFBundleName -string HerdrE2E "$copy/Contents/Info.plist"
fi

# The engine puts -ApplePersistenceIgnoreState YES first in every launch and
# Herdr exits on an unknown argument, so the copy's executable is a shim that
# drops that pair and execs the real binary, keeping the pid the engine tracks.
if [ ! -x "$copy/Contents/MacOS/Herdr.real" ]; then
  mv "$copy/Contents/MacOS/Herdr" "$copy/Contents/MacOS/Herdr.real"
fi
if [ ! -x "$copy/Contents/MacOS/Herdr.real" ]; then
  echo "prepare: $copy/Contents/MacOS/Herdr.real is missing" >&2
  exit 2
fi
# Rewritten whenever the shim is missing or is not the one this script writes.
if [ ! -f "$copy/Contents/MacOS/Herdr" ] || ! head -1 "$copy/Contents/MacOS/Herdr" | grep -qx '#!/bin/bash'; then
  cat > "$copy/Contents/MacOS/Herdr" <<'SHIM'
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
fi
chmod +x "$copy/Contents/MacOS/Herdr"

codesign --force --deep --sign - "$copy"
