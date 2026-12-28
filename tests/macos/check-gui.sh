#!/bin/bash
# Run on an Apple silicon desktop with the two built images mounted.
# The tests only use a temporary home and never start or stop launchd jobs.
set -euo pipefail
cd "$(dirname "$0")/../.."
test "$#" = 3 || { echo "usage: $0 <community mount> <internal mount> <output directory>" >&2; exit 2; }
umask 077
work=$(mktemp -d "${TMPDIR:-/tmp}/decklab-gui.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$3"
app="$work/Tests.app/Contents"
mkdir -p "$app/MacOS" "$app/Resources/zh-Hans.lproj" "$app/Resources/en.lproj"
cat > "$app/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>CFBundleIdentifier</key><string>example.test.decklab-gui</string>
  <key>CFBundleExecutable</key><string>check</string>
  <key>CFBundleDevelopmentRegion</key><string>en</string>
  <key>LSUIElement</key><true/>
</dict></plist>
PLIST
xcrun swiftc -target arm64-apple-macos14.0 -warnings-as-errors -parse-as-library -DDECKLAB_UI_TESTS \
    packaging/macos/gui/*.swift tests/macos/*.swift -o "$app/MacOS/check"
for language in zh-Hans en; do
    "$app/MacOS/check" "$1" "$2" "$3" "$work/$language" -AppleLanguages "($language)"
done
