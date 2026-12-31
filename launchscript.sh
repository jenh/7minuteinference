#!/usr/bin/env bash
set -euo pipefail

# 7 Minute Inference — Cloud-init / Lightsail Launch Script
# Mirrors launchscript.sh from sevenminutevpn (https://github.com/jenh/sevenminutevpn).
#
# Paste this into your VPS / Lightsail "Launch script" or EC2 "User data" box.
# Note: While the repository is private, clone with a deploy key/PAT or use SSH manually.

REPO_URL="${REPO_URL:-https://github.com/jenh/7minuteinference.git}"
REPO_REF="${REPO_REF:-main}"
INSTALL_DIR="/opt/7minuteinference"
PROFILE="${PROFILE:-tiny}"
ENABLE_FIREWALL="${ENABLE_FIREWALL:-1}"
PUBLIC_TLS="${PUBLIC_TLS:-0}"

exec > >(tee -a /var/log/7mi-launch.log) 2>&1

if command -v apt-get >/dev/null 2>&1; then
  apt-get update -qq && apt-get install -y -qq git ca-certificates
elif command -v dnf >/dev/null 2>&1; then
  dnf install -y -q git ca-certificates
fi

if [[ ! -d "${INSTALL_DIR}/.git" ]]; then
  git clone --branch "${REPO_REF}" "${REPO_URL}" "${INSTALL_DIR}"
fi

cd "${INSTALL_DIR}"
chmod +x ./build-inference.sh
FLAGS=(--profile "${PROFILE}")
if [[ "${ENABLE_FIREWALL}" == "1" ]]; then
  FLAGS+=(--enable-firewall)
fi
if [[ "${PUBLIC_TLS}" == "1" ]]; then
  FLAGS+=(--public-tls)
fi
./build-inference.sh "${FLAGS[@]}"
