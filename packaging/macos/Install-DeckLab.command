#!/bin/sh
set -eu
root=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
exec "$root/decklab" install --open --confirm
