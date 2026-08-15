#!/usr/bin/env bash
set -euo pipefail

IMAGE_NAME="${1:-coupon-service:local}"
PLATFORM="${2:-linux/amd64}"
BUILDER="${BUILDER:-default}"

case "$PLATFORM" in
  linux/amd64|linux/arm64) ;;
  *) echo "不支持的平台: $PLATFORM" >&2; exit 2 ;;
esac

docker buildx inspect "$BUILDER" >/dev/null
docker image inspect golang@sha256:53eeac89074db483fdf0ab3be1df32bf6e47562263d2d0d6baa7f26acb4957dd >/dev/null

docker buildx build \
  --builder "$BUILDER" \
  --platform "$PLATFORM" \
  --network none \
  --load \
  --tag "$IMAGE_NAME" \
  .
