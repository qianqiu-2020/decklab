#!/bin/bash
# Install just the pinned compiler, Cargo and standard library into the job's scratch directory.
# Hashes are from the 1.94.1 x86_64-unknown-linux-gnu distribution manifest.
set -euo pipefail
prefix=$1
[[ $2 == 1.94.1 && $prefix == /* && ! -e $prefix ]]
mkdir "$prefix"
cd "$prefix"
fetch() (
  local name="$1-$2-x86_64-unknown-linux-gnu" digest=$3
  local -a opts=(--proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 240 -fsSL)
  local url="dist/2026-03-26/$name.tar.xz"
  curl "${opts[@]}" -o "$name.tar.xz" "https://rsproxy.cn/$url" ||
    curl "${opts[@]}" --retry 2 -o "$name.tar.xz" "https://static.rust-lang.org/$url"
  printf '%s  %s\n' "$digest" "$name.tar.xz" | sha256sum -c -
  tar xf "$name.tar.xz" --no-same-owner
)
fetch rustc "$2" 0a6b16ca476461c6238f48efcb74a7aa08a3983e61adf587f208ba48504d87e1 & compiler=$!
fetch cargo "$2" 03595624775204f80ff3a67986f69c8918e4cd311877ced635108888013a1e39 & manager=$!
fetch rust-std "$2" 74109ee2c19098f1d7122087dd338a8f643203b3ce678c9d58169db733e17a03 & stdlib=$!
status=0
for pid in "$compiler" "$manager" "$stdlib"; do wait "$pid" || status=1; done
if (( status )); then exit 1; fi
for component in rustc cargo rust-std; do
  "$component-$2-x86_64-unknown-linux-gnu/install.sh" --prefix="$prefix" --disable-ldconfig
done
