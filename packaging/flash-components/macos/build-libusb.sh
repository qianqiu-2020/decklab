#!/bin/bash
# Build the Apple silicon USB library from the adjacent patch and the original
# release archive. No dependency downloads or USB device access.
set -euo pipefail
umask 077
if [[ $# != 2 || $(uname -sm) != "Darwin arm64" ]]; then
  echo "Usage on Apple silicon: $0 libusb-1.0.30.tar.bz2 NEW-OUTPUT-DIRECTORY" >&2
  exit 2
fi
here=$(cd "$(dirname "$0")" && pwd -P)
archive=$(cd "$(dirname "$1")" && pwd -P)/$(basename "$1")
source_sha=fea36f34f9156400209595e300840767ab1a385ede1dc7ee893015aea9c6dbaf
[[ $(shasum -a 256 "$archive" | cut -d' ' -f1) == "$source_sha" ]] || { echo "Unexpected libusb source" >&2; exit 1; }
mkdir "$2"
out=$(cd "$2" && pwd -P)
work=$(mktemp -d "$out/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
export LC_ALL=C LANG=C PATH=/usr/bin:/bin:/usr/sbin:/sbin MACOSX_DEPLOYMENT_TARGET=14.0
export SOURCE_DATE_EPOCH=1767225600 ZERO_AR_DATE=1
cd "$work"
tar -xjf "$archive"
cd libusb-1.0.30
patch -p1 < "$here/darwin-hotplug.patch"
# A recent SDK can link pipe2 weakly even when the deployment target lacks
# it. Select libusb's pipe + fcntl implementation on every supported Mac.
ac_cv_func_pipe2=no ./configure --prefix=/usr/local CFLAGS="-arch arm64 -O2 -g0 -fno-ident" \
  LDFLAGS="-arch arm64 -Wl,-headerpad_max_install_names" --disable-dependency-tracking
make -C libusb -j3
lib=libusb/.libs/libusb-1.0.0.dylib
# A build on a newer host must also stay usable on older systems.
nm -uj "$lib" > "$work/imports"
if grep -Fxq _pipe2 "$work/imports"; then
  echo "Unexpected pipe2 dependency in the macOS USB library" >&2
  exit 1
fi
# Exercise the event channel and shutdown with a private loop. No IOKit devices.
xcrun clang -arch arm64 -std=gnu11 -O2 -Wall -I. -Ilibusb "$here/darwin_hotplug.c" \
  libusb/.libs/libusb-1.0.a -framework CoreFoundation -framework IOKit -framework Security -lobjc -o "$work/check"
"$work/check"
install_name_tool -id @rpath/libusb-1.0.dylib "$lib"
codesign --force --sign - -i org.libusb.libusb-1.0 --timestamp=none "$lib"
codesign --verify --strict "$lib"
install -m 644 "$lib" "$out/libusb-1.0.dylib"
shasum -a 256 "$out/libusb-1.0.dylib"
