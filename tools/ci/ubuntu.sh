#!/bin/bash
# Install build dependencies in the disposable Ubuntu jobs only.
set -euo pipefail
. /etc/os-release
[[ $ID == ubuntu && $VERSION_CODENAME == jammy ]]

# Resolve the Ubuntu repository on the same Nexus as the package baseline.
if [[ ! ${DECKLAB_INTERNAL_BASE:-} =~ ^(https://([A-Za-z0-9.-]+)(:[0-9]+)?)/repository/ ]]; then
  echo 'Set DECKLAB_INTERNAL_BASE to an HTTPS Nexus repository directory.' >&2
  exit 1
fi
repo="${BASH_REMATCH[1]}/repository/ubuntu"
host=${BASH_REMATCH[2]}
dir=$(mktemp -d)
trap 'rm -rf -- "$dir"' EXIT
chmod 755 "$dir"
for suite in jammy jammy-updates jammy-security; do
  printf 'deb [signed-by=/usr/share/keyrings/ubuntu-archive-keyring.gpg] %s %s main universe\n' "$repo" "$suite"
done >"$dir/sources.list"
chmod 644 "$dir/sources.list"
opts=(-o "Dir::Etc::sourcelist=$dir/sources.list" -o Dir::Etc::sourceparts=-
      -o "Acquire::https::$host::Proxy=DIRECT"
      -o Acquire::Retries=3 -o Acquire::https::Timeout=30 -o APT::Update::Error-Mode=any)
if [[ -n ${CI_SERVER_TLS_CA_FILE:-} ]]; then
  # The _apt sandbox must be able to read the CA before ca-certificates is installed.
  install -m 0644 "$CI_SERVER_TLS_CA_FILE" "$dir/ca.crt"
  opts+=(-o "Acquire::https::$host::CAInfo=$dir/ca.crt")
fi
# Disposable build pods discard the root filesystem after every job. Keep
# normal package-manager durability on persistent machines and outside CI.
if [[ ${GITLAB_CI:-} == true && -n ${KUBERNETES_SERVICE_HOST:-} ]]; then
  opts+=(-o Dpkg::Options::=--force-unsafe-io)
fi
export DEBIAN_FRONTEND=noninteractive
apt-get "${opts[@]}" update -qq
apt-get "${opts[@]}" install -qy --no-install-recommends "$@"
