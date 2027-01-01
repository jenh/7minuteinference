#!/bin/sh
set -eu

# 7 Minute Inference — Cloud-init / Lightsail Launch Script
# Mirrors launchscript.sh from sevenminutevpn (https://github.com/jenh/sevenminutevpn).
#
# Written strictly in POSIX /bin/sh (no bashisms like `pipefail` or arrays) because
# AWS Lightsail on Ubuntu/Debian invokes launch scripts with `dash` (/bin/sh).
#
# Paste this into your VPS / Lightsail "Launch script" or EC2 "User data" box.

REPO_URL="${REPO_URL:-https://github.com/jenh/7minuteinference.git}"
REPO_REF="${REPO_REF:-main}"
INSTALL_DIR="/opt/7minuteinference"
PROFILE="${PROFILE:-tiny}"
ENABLE_FIREWALL="${ENABLE_FIREWALL:-1}"
PUBLIC_TLS="${PUBLIC_TLS:-0}"
LOG_FILE="/var/log/7mi-launch.log"

{
  if command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq && apt-get install -y -qq bash git ca-certificates
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y -q bash git ca-certificates
  fi

  if [ ! -d "${INSTALL_DIR}/.git" ]; then
    git clone --branch "${REPO_REF}" "${REPO_URL}" "${INSTALL_DIR}"
  fi

  cd "${INSTALL_DIR}"
  chmod +x ./build-inference.sh

  set -- --profile "${PROFILE}"
  if [ "${ENABLE_FIREWALL}" = "1" ]; then
    set -- "$@" --enable-firewall
  fi
  if [ "${PUBLIC_TLS}" = "1" ]; then
    set -- "$@" --public-tls
  fi

  # Explicitly invoke bash so build-inference.sh works even when cloud-init uses dash.
  bash ./build-inference.sh "$@"
} >> "${LOG_FILE}" 2>&1
