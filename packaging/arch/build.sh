#!/usr/bin/bash
# Wrap a trusted complete DeckLab Linux release for pacman. The update
# worker authenticates the download before invoking this file as root.
set -euo pipefail
export LC_ALL=C PATH=/usr/bin:/bin
umask 022
die() { echo "decklab: $*" >&2; exit 1; }
(( $# == 2 || $# == 4 )) || die "usage: bash build.sh DEB OUTPUT_DIR [VERSION EDITION]"
deb=$(realpath -e -- "$1")
mkdir -p -- "$2"
out=$(realpath -e -- "$2")
work=$(mktemp -d -- "$out/.arch-XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
cd "$work"
mkdir control root
bsdtar -xOf "$deb" 'control.tar*' | bsdtar -xf - --no-same-owner -C control ./control ./postinst
field() { sed -n "s/^$1: //p" control/control; }
version=$(field Version)
edition=$(field DeckLab-Edition)
[[ $(field Package) == decklab && $(field Architecture) == amd64 &&
   $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(\+local\.g[0-9a-f]{8,40})?$ &&
   ( $edition == community || $edition == internal ) ]] || die "expected a complete DeckLab amd64 package"
if (( $# == 4 )); then
  [[ $version == "$3" && $edition == "$4" ]] || die "release version or edition mismatch"
fi
bsdtar -xOf "$deb" 'data.tar*' | bsdtar -xf - --no-same-owner -C root
cd root
app=usr/lib/decklab
recipe=usr/share/decklab/arch
[[ -f $recipe/build.sh && -f $recipe/package.sh && -f $recipe/decklab.install &&
   $(cat "$app/release-edition.txt") == "$edition" &&
   -x $app/decklab-mcp-gateway && -x $app/desktop-worker/decklab-mcp-worker &&
   -x $app/decklab-visual-runner && -x $app/platform-tools/adb && -x $app/platform-tools/fastboot &&
   -x $app/terminal-worker/decklab-terminal-worker && -x usr/libexec/decklab/decklab-flash &&
   -s $app/flash-loaders/manifest.json ]] || die "package lacks the Arch recipe or complete workstation components"
jq -e --arg v "$version" '.version == $v and .profile == "complete" and
    .flash_executor == "/usr/libexec/decklab/decklab-flash" and
    .ram_loaders == "/usr/lib/decklab/flash-loaders/manifest.json"' "$app/installation.json" >/dev/null ||
  die "invalid installation record"
if [[ $edition == community ]]; then
  for private in update-channel.json update-nexus-ca.pem station-root-ca.cer fleet-center.json station-defaults.json; do
    [[ ! -e $app/$private && ! -L $app/$private ]] || die "unexpected managed configuration in community package"
  done
  [[ ! -e usr/libexec/decklab/titanx ]] || die "unexpected private worker"
else
  [[ -s $app/update-channel.json ]] || die "missing managed update channel"
fi
# Use the incoming release's dependencies and installation actions.
bash "$recipe/package.sh" "$version" "$edition"
name=decklab
[[ $edition != internal ]] || name=decklab-internal
file=$name-$version-1-x86_64.pkg.tar.zst
mv -fT -- "../$file" "$out/$file"
printf '%s\n' "$out/$file"
