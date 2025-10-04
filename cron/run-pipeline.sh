#!/bin/sh
set -e

ts="$(date +%Y-%m-%d_%H%M%S)"
wd="/app/data/releases/$ts"

mkdir -p "$wd"
# Run your three steps
/app/app download --workdir "$wd"
/app/app analyze --workdir "$wd" --chunk 50
/app/app report --workdir "$wd" --publish=true
