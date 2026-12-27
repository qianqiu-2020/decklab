#!/bin/sh
set -eu
cd "$(dirname "$0")"
exec ./decklab start --open "$@"
