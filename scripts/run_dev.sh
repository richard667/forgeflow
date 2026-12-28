#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"

export FORGEFLOW_ENV="${FORGEFLOW_ENV:-dev}"
export FORGEFLOW_JWT_SECRET="${FORGEFLOW_JWT_SECRET:-dev-only-change-me-secret}"

exec go run ./cmd/server -config ./config.yaml
