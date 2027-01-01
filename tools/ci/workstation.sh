#!/bin/bash
set -euo pipefail
. tools/ci/go-cache.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
go_cache checks "$work" tools/ci/go.sha256 "$CI_PROJECT_ID"

timed() (
  local name=$1
  shift
  SECONDS=0
  "$@" || exit $?
  echo "CI_TIME $name $SECONDS s"
)
# Always execute tests. The cache is only for dependencies and compiled objects.
(
  for project in desktop-worker fleet-center macusb; do
    timed "$project" go -C "native/$project" test -count=1 -p=2 -trimpath ./...
  done
) & others=$!
timed registry go -C native/mcp-gateway build -trimpath -tags decklab_registry_slice \
    -modfile=registry-slice.mod -o "$work/decklab" . & gateway=$!
status=0
timed gateway-tests go -C native/mcp-gateway test -count=1 -p=3 -trimpath ./... || status=1
wait "$others" || status=1
wait "$gateway" || status=1
exit "$status"
