#!/bin/bash
# Build with the same pinned Ubuntu static libraries as a release.
set -euo pipefail
SECONDS=0
bash tools/ci/ubuntu.sh ca-certificates curl git python3 gcc-11 libc6-dev musl-tools \
  libdeflate-dev libusb-1.0-0 libssl-dev pkg-config openssl xz-utils zstd libarchive-tools jq

echo "CI_TIME ubuntu-tools $SECONDS s"
SECONDS=0
. tools/ci/go-sdk.sh
echo "CI_TIME go-sdk $SECONDS s"
. tools/ci/go-cache.sh
go_cache ubuntu "$sdk" tools/ci/go.sha256 "${CI_PROJECT_ID:-}"
if [[ -f frontend.sha256 ]]; then
  sha256sum -c frontend.sha256
  export DECKLAB_BUILD_FRONTEND_SHA256=$(cut -d' ' -f1 frontend.sha256)
  python3 tools/frontend_assets.py
else
  # A manual build on a branch without frontend changes has no upstream bundle.
  get_sdk https://nodejs.org/dist/v22.16.0/node-v22.16.0-linux-x64.tar.xz \
    f4cb75bb036f0d0eddf6b79d9596df1aaab9ddccd6a20bf489be5abe9467e84e
  export PATH="$sdk/node-v22.16.0-linux-x64/bin:$PATH"
fi
SECONDS=0
python3 tools/ci_internal.py development
echo "CI_TIME build-verify $SECONDS s"
