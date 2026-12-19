#!/usr/bin/env bash
# Builds codec.go inside storage-service's module (for the generated proto
# types and its replace directives) into the binary given as $1.
set -euo pipefail
[ $# -eq 1 ] || { echo "usage: $0 <output-binary>" >&2; exit 1; }

SKILL_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "$SKILL_DIR/../../.." && pwd)"
# A dot-directory: ./... patterns, go vet and golangci-lint skip it.
TMP="$REPO/services/storage-service/.e2e-codec"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP"
cp "$SKILL_DIR/codec.go" "$TMP/main.go"
(cd "$REPO/services/storage-service" && go build -o "$1" ./.e2e-codec)
