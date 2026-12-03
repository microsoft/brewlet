#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

if ! command -v brewlet >/dev/null 2>&1; then
  echo "brewlet CLI not found on PATH" >&2
  exit 1
fi

case "$(docker info --format '{{.Architecture}}')" in
  arm64|aarch64) arch=arm64 ;;
  amd64|x86_64) arch=amd64 ;;
  *) echo "Unsupported Docker architecture" >&2; exit 1 ;;
esac

mkdir -p build
brewlet build example.local/julia:1 \
  --platform "linux/$arch" \
  --launch launch.json \
  --layer src:/app/src \
  --store build/image \
  --result build/build.json
brewlet inspect example.local/julia:1 \
  --store build/image -o json > build/inspect.json
