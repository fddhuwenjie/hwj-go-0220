#!/usr/bin/env bash
set -euo pipefail

IMAGE=${1:?usage: ./build_benzhi_docker.sh IMAGE PLATFORM}
PLATFORM=${2:?usage: ./build_benzhi_docker.sh IMAGE PLATFORM}

docker build --platform "$PLATFORM" -f benzhi.Dockerfile -t "$IMAGE" .
