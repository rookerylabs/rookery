#!/bin/sh
set -eu
DIR="$(cd "$(dirname "$0")/.." && pwd)"
TMPDIR="$(mktemp -d)"
export ROOKERY_DATA_DIR="$TMPDIR"
# Seed an onboarded admin so E2E only needs a single login (no onboarding flow).
(cd "$DIR" && go run ./scripts/e2e-seed.go) >/dev/null 2>&1 || true
make -C "$DIR" build >/dev/null
exec "$DIR/rookery" -listen 127.0.0.1:7789
