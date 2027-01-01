#!/bin/bash
set -euo pipefail
command -v python3 || (apt-get update && apt-get install -y --no-install-recommends python3)
if [[ $1 == build ]]; then
  SECONDS=0
  python3 tools/frontend_assets.py --check-fixtures
  sha256sum frontend/.build-state.json > frontend.sha256
  echo "CI_TIME frontend $SECONDS s"
  exit
fi

[[ $1 == check ]]
sha256sum -c frontend.sha256
export DECKLAB_BUILD_FRONTEND_SHA256=$(cut -d' ' -f1 frontend.sha256)
python3 tools/frontend_assets.py
npm --prefix frontend ci --include=dev --ignore-scripts --no-audit --no-fund --prefer-offline
status=0
SECONDS=0
# These fixtures create hundreds of short-lived VM contexts. Optimizing the same
# code in each one costs more than it saves. Keep normal flags on builds and browsers.
node --no-opt tests/frontend.test.js --parallel-flashing || status=1
echo "CI_TIME frontend-tests $SECONDS s"
node tests/share.test.js || status=1
exit "$status"
