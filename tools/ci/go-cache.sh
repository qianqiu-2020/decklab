#!/bin/bash
# Source this script in a disposable Linux job. Objects are never shared by writable volume.
# $1 target, $2 empty scratch directory, $3 reviewed pins, $4 package registry project ID.
restore_go_seed() (
  set -euo pipefail
  role=$1
  member=$2
  dir=$3
  pin=$4
  project=$5
  hash=$(awk -v role="$role" '$1 == role { print $2 }' "$pin")
  if [[ ! $hash =~ ^[a-f0-9]{64}$ ]]; then
    echo "CI_TIME Go $role cold (no pin)"
    exit 0
  fi
  url="$CI_API_V4_URL/projects/$project/packages/generic/decklab-go-$role/$version/$hash.tar.gz"
  opts=(--proto '=https' -fsS --max-time 40 --connect-timeout 5)
  if [[ -n ${CI_SERVER_TLS_CA_FILE:-} ]]; then opts+=(--cacert "$CI_SERVER_TLS_CA_FILE"); fi
  tmp=$(mktemp -d "$dir/restore-XXXXXXXX")
  trap 'rm -rf -- "$tmp"' EXIT
  # Do not follow redirects or unpack a byte until the reviewed SHA-256 matches.
  SECONDS=0
  if printf 'JOB-TOKEN: %s\n' "$CI_JOB_TOKEN" | curl -H @- "${opts[@]}" -o "$tmp/archive" "$url" &&
     printf '%s  %s\n' "$hash" "$tmp/archive" | sha256sum -c --status - &&
     tar xzf "$tmp/archive" --no-same-owner --no-same-permissions -C "$tmp" "$member" &&
     [[ -d "$tmp/$member" && ! -L "$tmp/$member" ]]; then
    mv "$tmp/$member" "$dir/$member"
    echo "CI_TIME Go $role restored $SECONDS s ($hash)"
  else
    echo "CI_TIME Go $role cold after $SECONDS s (transfer or checksum failed)"
  fi
)

go_cache() {
  local role=$1 dir=$2 pin=$3 project=$4 version first second
  export GOWORK=off GOTOOLCHAIN=local GOTELEMETRY=off
  version=$(go env GOVERSION)
  [[ -d $dir && ! -e $dir/modules && ! -e $dir/objects ]] || return 1
  export GOCACHE="$dir/objects" GOMODCACHE="$dir/modules"
  if [[ ! -s $pin || ! ${CI_API_V4_URL:-} =~ ^https://[^/]+/api/v4$ ||
        ! $project =~ ^[0-9]+$ || -z ${CI_JOB_TOKEN:-} || $version != go1.26.12 ]]; then
    echo "CI_TIME Go $role cold (no matching registry or toolchain)"
    return
  fi
  restore_go_seed modules modules "$dir" "$pin" "$project" & first=$!
  restore_go_seed "$role" objects "$dir" "$pin" "$project" & second=$!
  wait "$first"
  wait "$second"
}
