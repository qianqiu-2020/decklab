#!/bin/bash
# Bootstrap immutable build inputs for ephemeral runners. No installation or release credentials.
set -euo pipefail
[[ $CI_COMMIT_REF_PROTECTED == true && $CI_COMMIT_BRANCH == "$CI_DEFAULT_BRANCH" ]]
[[ $CI_PIPELINE_SOURCE == push || $CI_PIPELINE_SOURCE == web ]]
[[ $CI_API_V4_URL == https://* && $CI_PROJECT_ID =~ ^[0-9]+$ ]]
export GOTOOLCHAIN=local GOWORK=off GOTELEMETRY=off GOMAXPROCS=3
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
export GOCACHE="$root/objects" GOMODCACHE="$root/modules"
role=$1
if [[ $role == sdk ]]; then
  . tools/ci/go-sdk.sh
  trap 'rm -rf -- "$root" "$sdk"' EXIT
elif [[ $role == ubuntu || $role == runtime ]]; then
  bash tools/ci/ubuntu.sh ca-certificates curl git python3 gcc-11 libc6-dev musl-tools libdeflate-dev
  . tools/ci/go-sdk.sh
  trap 'rm -rf -- "$root" "$sdk"' EXIT
fi
version=$(go env GOVERSION)
[[ $version == go1.26.12 ]]
echo "Compiling $role with $version for $CI_COMMIT_SHA"
mkdir "$root/compile-only"
case $role in
  sdk) ;;
  checks)
    for project in mcp-gateway desktop-worker fleet-center macusb; do
      go -C "native/$project" test -trimpath -c -o "$root/compile-only/" -p=3 ./...
    done
    go -C native/mcp-gateway build -trimpath -tags decklab_registry_slice -modfile=registry-slice.mod -o "$root/gateway" .
    ;;
  runtime)
    go -C native/mcp-gateway test -trimpath -c -o "$root/compile-only/" -p=3 -tags decklab_registry_slice \
      -modfile=registry-slice.mod ./internal/stationcore ./internal/stationweb
    ;;
  ubuntu)
    python3 -B -c "from tools.build_native_gateway import build; import sys; build('linux-amd64', sys.argv[1], ubuntu=True, station_registry=True)" "$root/gateway"
    CGO_ENABLED=0 go -C native/fleet-center build -trimpath -buildvcs=false -o "$root/center" ./cmd/decklab-center
    for driver in modbus-driver esphome-board-driver; do
      python3 -B tools/build_modbus_driver.py --driver "$driver" --output "$root/drivers"
    done
    ;;
  windows|darwin)
    target=windows-amd64
    if [[ $role == darwin ]]; then target=darwin-arm64; fi
    python3 -B tools/build_native_gateway.py --platform "$target" --station-registry --output "$root/gateway"
    ;;
  *) exit 2 ;;
esac

store() {
  local kind=$1 file=$2 hash url
  hash=$(sha256sum "$file" | cut -d' ' -f1)
  url="$CI_API_V4_URL/projects/$CI_PROJECT_ID/packages/generic/decklab-go-$kind/$version/$hash.tar.gz"
  # A lost response can mean that a write succeeded. Read the exact object before retrying.
  local -a options=(--proto '=https' --silent --show-error --fail --connect-timeout 10 --max-time 180)
  if [[ -n ${CI_SERVER_TLS_CA_FILE:-} ]]; then options+=(--cacert "$CI_SERVER_TLS_CA_FILE"); fi
  auth() { printf 'JOB-TOKEN: %s\n' "$CI_JOB_TOKEN"; }
  if ! auth | curl -H @- "${options[@]}" --head -o /dev/null "$url"; then
    auth | curl -H @- "${options[@]}" -o /dev/null -T "$file" "$url" || echo "Checking upload outcome for $kind"
  fi
  auth | curl -H @- "${options[@]}" "$url" | sha256sum -c <(printf '%s  -\n' "$hash")
  printf 'GO_SEED %s %s %s %s\n' "$kind" "$hash" "$(stat -c %s "$file")" "$CI_COMMIT_SHA"
}
if [[ $role == sdk ]]; then
  [[ $version == "$go_sdk_version" ]]
  store sdk "$sdk/$version.linux-amd64.tar.gz"
  exit
fi
if [[ $role == checks ]]; then
  # Only downloaded, versioned public modules. No extracted source, credentials or VCS checkouts.
  tar -C "$root" --exclude='*.lock' --exclude='*/sumdb/*' -cf - modules/cache/download | gzip -1 > "$root/modules.tgz"
  store modules "$root/modules.tgz"
fi
tar -C "$root" -cf - objects | gzip -1 > "$root/objects.tgz"
store "$role" "$root/objects.tgz"
