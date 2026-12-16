#!/usr/bin/env bash
set -euo pipefail

usage() {
    echo "Usage: $0 <tag> <namespace>" >&2
    echo "  <tag>        image tag to deploy, e.g. v00.000.00-62-dev" >&2
    echo "  <namespace>  memelo-<env>, e.g. memelo-test; <env> selects" >&2
    echo "               values-<env>.yaml and secrets/<env>.enc.yaml" >&2
    exit 1
}

[ $# -eq 2 ] || usage

TAG="$1"
NAMESPACE="$2"
ENV="${NAMESPACE#memelo-}"

CHART_DIR="$(cd "$(dirname "$0")/.." && pwd)/deploy/helm/memelo"
VALUES_ENV="$CHART_DIR/values-$ENV.yaml"
SECRETS_ENC="$CHART_DIR/secrets/$ENV.enc.yaml"

if [ "$ENV" = "$NAMESPACE" ] || [ ! -f "$VALUES_ENV" ] || [ ! -f "$SECRETS_ENC" ]; then
    echo "Error: namespace must be memelo-<env> with values-<env>.yaml and secrets/<env>.enc.yaml, got: $NAMESPACE" >&2
    exit 1
fi

# Same rule as the CD workflow: dev tags only go to test.
if [ "$ENV" = "production" ] && [[ "$TAG" == *-dev ]]; then
    echo "Error: dev tag $TAG can't be deployed to production" >&2
    exit 1
fi

for cmd in helm sops; do
    command -v "$cmd" >/dev/null || { echo "Error: $cmd is not installed" >&2; exit 1; }
done

# Images are built by CI from pushed tags only.
if ! git ls-remote --exit-code --tags origin "refs/tags/$TAG" >/dev/null; then
    echo "Error: tag $TAG is not pushed to origin, so it has no images" >&2
    exit 1
fi

# Decrypt to a private temp file rather than -f <(sops -d ...), so a failed
# decryption stops the script instead of deploying without secrets.
SECRETS_FILE="$(mktemp)"
trap 'rm -f "$SECRETS_FILE"' EXIT
sops -d "$SECRETS_ENC" > "$SECRETS_FILE"

CONTEXT="$(kubectl config current-context 2>/dev/null || echo unknown)"
echo "Deploying $TAG to namespace $NAMESPACE (kube context: $CONTEXT)"

helm upgrade --install memelo "$CHART_DIR" \
    --namespace "$NAMESPACE" --create-namespace \
    -f "$CHART_DIR/values.yaml" \
    -f "$VALUES_ENV" \
    -f "$SECRETS_FILE" \
    --set image.tag="$TAG" \
    --wait --timeout 5m
