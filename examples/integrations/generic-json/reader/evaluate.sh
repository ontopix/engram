#!/bin/sh
# Run only from a trusted source checkout with Go dependencies already cached.
set -eu
cd "$(dirname "$0")"
if [ ! -f atlas_test.go ] || [ ! -f atlas.json ]; then
  echo "Run evaluate.sh from the complete Engram source checkout." >&2
  exit 2
fi
GOPROXY=off GOTOOLCHAIN=local go test -count=1 -v .
