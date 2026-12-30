#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
SEARX_DIR="${REPO_ROOT}/deploy/searxng"
ENV_FILE="${SEARX_DIR}/.env"

if ! command -v docker >/dev/null 2>&1; then
  echo "Docker is not installed."
  if [[ "$(uname -s)" == "Darwin" ]]; then
    echo "Install it on macOS with: brew install --cask docker"
  else
    echo "Install Docker Engine: https://docs.docker.com/engine/install/"
  fi
  exit 1
fi

if ! docker info >/dev/null 2>&1; then
  if [[ "$(uname -s)" == "Darwin" ]]; then
    echo "Docker daemon is not running — starting Docker Desktop..."
    open -a Docker
    for i in $(seq 1 30); do
      if docker info >/dev/null 2>&1; then
        echo "Docker Desktop is ready."
        break
      fi
      sleep 2
      if [[ "$i" -eq 30 ]]; then
        echo "Timed out waiting for Docker Desktop to start. Launch it manually and re-run."
        exit 1
      fi
    done
  else
    echo "Docker daemon is not running."
    echo "Start it with: sudo systemctl enable --now docker"
    exit 1
  fi
fi

# Reuse or create a local 0600 .env for SEARXNG_SECRET (gitignored).
if [[ -z "${SEARXNG_SECRET:-}" ]]; then
  if [[ -f "${ENV_FILE}" ]]; then
    # shellcheck disable=SC1090
    source "${ENV_FILE}"
  else
    SEARXNG_SECRET="$(openssl rand -hex 32)"
    umask 077
    printf 'SEARXNG_SECRET=%s\n' "${SEARXNG_SECRET}" > "${ENV_FILE}"
    echo "Created ${ENV_FILE} with a generated SEARXNG_SECRET (mode 0600)."
  fi
fi
export SEARXNG_SECRET

cd "${SEARX_DIR}"
docker compose up -d
echo "SearXNG started on http://127.0.0.1:8888 (loopback-only)."
echo "Test JSON API: curl -sS 'http://127.0.0.1:8888/search?q=golang&format=json' | head -c 300"
