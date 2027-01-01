#!/bin/bash
# Build with the same pinned Ubuntu static libraries as a release.
set -euo pipefail
bash tools/ci/ubuntu.sh ca-certificates curl git python3 gcc-11 libc6-dev musl-tools \
  libdeflate-dev libusb-1.0-0 openssl xz-utils zstd

. tools/ci/go-sdk.sh
get_sdk https://nodejs.org/dist/v22.16.0/node-v22.16.0-linux-x64.tar.xz \
  f4cb75bb036f0d0eddf6b79d9596df1aaab9ddccd6a20bf489be5abe9467e84e
export PATH="$sdk/node-v22.16.0-linux-x64/bin:$PATH"
python3 tools/ci_internal.py development
