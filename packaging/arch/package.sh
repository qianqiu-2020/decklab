#!/usr/bin/bash
# Run by build.sh in a private staging directory, never in the live root.
set -euo pipefail
version=$1
name=decklab
app=usr/lib/decklab
recipe=usr/share/decklab/arch
# Ask pacman for the ABIs used by the bundled binaries. A rolling system
# may supply these in a compatibility package instead of the default one.
deps=(bash systemd coreutils findutils sed grep gawk util-linux libarchive jq zstd gzip xz bzip2
      'glibc>=2.35' 'libstdc++.so=6-64' 'libgcc_s.so=1-64' zlib libusb openssh sshpass sudo
      e2fsprogs dtc ca-certificates openssl 'libssl.so=3-64' 'libcrypto.so=3-64')
if [[ ! -x $app/ramboot-tools/lz4 || ! -x $app/ramboot-tools/lz4cat ]]; then
  deps+=(lz4)
fi
if [[ $2 == internal ]]; then
  name=decklab-internal
  # Arch's ca-certificates-utils hook imports and removes package-owned anchors.
  pin=$(sed -n "s/^ *pin='\([0-9a-f]\{64\}\)'$/\1/p" ../control/postinst)
  [[ $pin =~ ^[0-9a-f]{64}$ && -f $app/station-root-ca.cer && ! -L $app/station-root-ca.cer ]] ||
    { echo "Missing pinned root CA" >&2; exit 1; }
  echo "$pin  $app/station-root-ca.cer" | sha256sum -c --status
  anchor=usr/share/ca-certificates/trust-source/anchors/decklab-station-$pin.crt
  mkdir -p "$(dirname "$anchor")"
  openssl x509 -inform DER -in "$app/station-root-ca.cer" -out "$anchor"
  openssl verify -trusted "$anchor" -check_ss_sig "$anchor" >/dev/null
  deps+=(ca-certificates-utils)
fi
# /lib is a symlink on Arch. Keep the firmware interface match and permissions.
mv lib/systemd lib/udev usr/lib/
rmdir lib
# Arch's sudo package owns this directory. systemd reads the environment
# before dropping privileges, so its contents can stay root-only.
chmod 0750 etc/sudoers.d
chmod 0600 etc/decklab/decklab.env
unit=usr/lib/systemd/system/decklab-collector.service
rule=usr/lib/udev/rules.d/70-decklab-fastboot.rules
grep -qx 'SupplementaryGroups=dialout' "$unit"
grep -q 'GROUP="dialout"' "$rule"
sed -i 's/^SupplementaryGroups=dialout$/SupplementaryGroups=uucp/' "$unit"
sed -i 's/GROUP="dialout"/GROUP="uucp"/' "$rule"
jq '.package_format = "pacman"' "$app/installation.json" >../installation.json
mv ../installation.json "$app/"
mkdir -p usr/lib/sysusers.d usr/share/libalpm/hooks
echo 'u decklab - "DeckLab station" /data/decklab-data /usr/bin/nologin' >usr/lib/sysusers.d/decklab.conf
if [[ -f usr/lib/systemd/system/decklab-agent-runner.service.d/60-docker.conf ]]; then
  echo 'g docker -' >>usr/lib/sysusers.d/decklab.conf
fi
cat >usr/share/libalpm/hooks/90-decklab-idle.hook <<EOF
[Trigger]
Type = Package
Operation = Upgrade
Operation = Remove
Target = $name

[Action]
Description = Checking DeckLab sessions before replacing the workstation...
When = PreTransaction
Exec = /usr/lib/decklab/decklab-mcp-gateway update --pacman-guard
AbortOnFail
EOF
cp "$recipe/decklab.install" .INSTALL
cat >.PKGINFO <<EOF
pkgname = $name
pkgver = $version-1
pkgdesc = DeckLab serial, ESP32 and USB flashing workstation
url = https://github.com/qianqiu-2020/decklab
license = Apache-2.0
license = LicenseRef-DeckLab-Components
builddate = 0
packager = DeckLab contributors
size = $(du --apparent-size -sb usr etc | awk '{s += $1} END {print s}')
arch = x86_64
backup = etc/decklab/decklab.env
backup = etc/sudoers.d/decklab-rescue
backup = etc/xdg/autostart/decklab-tray.desktop
optdepend = gjs: graphical tray
optdepend = gtk3: graphical tray
optdepend = libdbusmenu-glib: graphical tray
optdepend = xdg-utils: open the workstation in a browser
optdepend = pigz: faster RAM boot preparation
EOF
[[ ! -e etc/decklab/visual-cases.json ]] || echo 'backup = etc/decklab/visual-cases.json' >>.PKGINFO
printf 'depend = %s\n' "${deps[@]}" >>.PKGINFO
# Normalize ownership, order and mtimes even for builds by a regular user.
find . -exec touch -h -d '@0' -- {} +
printf '%s\0' .PKGINFO .INSTALL >../files
find etc usr -print0 | sort -z >>../files
tarcmd=(bsdtar --uid 0 --gid 0 --uname root --gname root --no-recursion -cf -)
"${tarcmd[@]}" --format mtree --options '!all,use-set,type,uid,gid,mode,time,size,sha256,link' \
  --null -T ../files | gzip -n >.MTREE
touch -d '@0' .MTREE
printf '%s\0' .MTREE >../archive
cat ../files >>../archive
"${tarcmd[@]}" --format gnutar --null -T ../archive |
  zstd -q -T2 -5 -o "../$name-$version-1-x86_64.pkg.tar.zst"
