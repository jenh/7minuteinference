#!/usr/bin/env bash
set -euo pipefail

# 7 Minute Inference — Idempotent macOS Setup Script
# Clean sibling to build-inference.sh (Linux). Uses Homebrew + launchd (no root required).
#
# Options (flags or env vars):
#   --profile <name>      Hardware profile (default: auto-selects mac-24gb on >=24 GB RAM, else tiny)
#   --key-label <name>    Label for initial 7mi API key (default: owner)
#   --with-voice          Also install whisper-cpp + piper-tts venv
#   --allow-unverified    Allow pulling profile artifacts without a pinned sha256
#   --skip-models         Skip downloading models
#   --install-launchd     Generate ~/Library/LaunchAgents/com.sevenmi.*.plist (0600) and bootstrap them
#   --search-provider <p> Configure web search approval gate: searxng, brave, or none

PROFILE="${PROFILE:-}"
KEY_LABEL="${KEY_LABEL:-owner}"
WITH_VOICE="${WITH_VOICE:-0}"
ALLOW_UNVERIFIED="${ALLOW_UNVERIFIED:-0}"
SKIP_MODELS="${SKIP_MODELS:-0}"
INSTALL_LAUNCHD="${INSTALL_LAUNCHD:-0}"
SEARCH_PROVIDER="${SEARCH_PROVIDER:-}"
SEVENMI_REPO="${SEVENMI_REPO:-jenh/7minuteinference}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="$2"; shift 2 ;;
    --key-label) KEY_LABEL="$2"; shift 2 ;;
    --with-voice) WITH_VOICE="1"; shift ;;
    --allow-unverified) ALLOW_UNVERIFIED="1"; shift ;;
    --skip-models) SKIP_MODELS="1"; shift ;;
    --install-launchd) INSTALL_LAUNCHD="1"; shift ;;
    --search-provider) SEARCH_PROVIDER="$2"; shift 2 ;;
    -h|--help)
      sed -n '3,16p' "$0"
      exit 0
      ;;
    *) echo "Unknown option: $1" >&2; exit 1 ;;
  esac
done

if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "This script is for macOS. On Linux, run: sudo ./build-inference.sh" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="${SCRIPT_DIR}"
LOG_DIR="${HOME}/Library/Logs/7mi"
AGENT_DIR="${HOME}/Library/LaunchAgents"
FIRST_KEY_FILE="${LOG_DIR}/first-key.txt"

# Auto-pick profile based on RAM if not explicitly specified.
if [[ -z "${PROFILE}" ]]; then
  MEM_BYTES="$(sysctl -n hw.memsize)"
  MEM_GB=$(( MEM_BYTES / 1024 / 1024 / 1024 ))
  if [[ "${MEM_GB}" -ge 24 ]]; then
    PROFILE="mac-24gb"
  else
    PROFILE="tiny"
  fi
  echo "Detected ${MEM_GB} GB RAM — selecting profile: ${PROFILE}"
fi

# --- 1. Check Homebrew & core runtimes ---
echo "[1/6] Checking Homebrew and runtimes..."
if ! command -v brew >/dev/null 2>&1; then
  echo "Homebrew is required on macOS: https://brew.sh" >&2
  exit 1
fi

for pkg in go llama.cpp; do
  if ! brew list --versions "${pkg}" >/dev/null 2>&1; then
    echo "  Installing ${pkg} via Homebrew..."
    brew install "${pkg}"
  else
    echo "  ${pkg} already installed."
  fi
done

if ! command -v llama-swap >/dev/null 2>&1; then
  echo "  Fetching latest llama-swap macOS binary from GitHub Releases..."
  ARCH="$(uname -m)"
  case "${ARCH}" in
    arm64|aarch64) SWAP_ARCH="arm64" ;;
    x86_64|amd64) SWAP_ARCH="amd64" ;;
    *) echo "Unsupported macOS arch: ${ARCH}" >&2; exit 1 ;;
  esac
  META="$(python3 - "${SWAP_ARCH}" <<'PY'
import json, sys, urllib.request
arch = sys.argv[1]
suffix = f"_darwin_{arch}.tar.gz"
req = urllib.request.Request(
    "https://api.github.com/repos/mostlygeek/llama-swap/releases/latest",
    headers={"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-macos-installer"},
)
with urllib.request.urlopen(req, timeout=30) as resp:
    rel = json.load(resp)
for a in rel.get("assets", []):
    if a.get("name", "").endswith(suffix):
        print(a.get("browser_download_url", ""), a.get("digest") or "")
        sys.exit(0)
sys.exit(f"no llama-swap asset matching *{suffix}")
PY
)"
  read -r SWAP_URL SWAP_DIGEST <<< "${META}"
  TMPDIR_SW="$(mktemp -d)"
  curl -fsSL "${SWAP_URL}" -o "${TMPDIR_SW}/llama-swap.tar.gz"
  if [[ -n "${SWAP_DIGEST}" && "${SWAP_DIGEST}" == sha256:* ]]; then
    printf '%s  %s\n' "${SWAP_DIGEST#sha256:}" "${TMPDIR_SW}/llama-swap.tar.gz" | shasum -a 256 -c -
  fi
  tar -xzf "${TMPDIR_SW}/llama-swap.tar.gz" -C "${TMPDIR_SW}"
  mkdir -p "${REPO_ROOT}/bin"
  install -m 0755 "${TMPDIR_SW}/llama-swap" "${REPO_ROOT}/bin/llama-swap"
  rm -rf "${TMPDIR_SW}"
  echo "  Installed ${REPO_ROOT}/bin/llama-swap."
fi

if [[ "${WITH_VOICE}" == "1" ]]; then
  if ! brew list --versions whisper-cpp >/dev/null 2>&1; then
    echo "  Installing whisper-cpp via Homebrew..."
    brew install whisper-cpp
  fi
  if ! command -v piper >/dev/null 2>&1 && [[ ! -x "${REPO_ROOT}/.venv-piper/bin/piper" ]]; then
    echo "  Installing OHF piper-tts into ${REPO_ROOT}/.venv-piper..."
    python3 -m venv "${REPO_ROOT}/.venv-piper"
    "${REPO_ROOT}/.venv-piper/bin/pip" install --quiet --upgrade pip piper-tts
    mkdir -p "${REPO_ROOT}/bin"
    ln -sf "${REPO_ROOT}/.venv-piper/bin/piper" "${REPO_ROOT}/bin/piper"
  fi
fi

# --- 2. Build Go binaries ---
echo "[2/6] Building 7mi, 7mi-gate, and 7mi-piper-shim..."
cd "${REPO_ROOT}"
mkdir -p "${REPO_ROOT}/bin"
go build -trimpath -ldflags="-s -w" -o "${REPO_ROOT}/bin/7mi" ./cmd/7mi
go build -trimpath -ldflags="-s -w" -o "${REPO_ROOT}/bin/7mi-gate" ./cmd/7mi-gate
go build -trimpath -ldflags="-s -w" -o "${REPO_ROOT}/bin/7mi-piper-shim" ./cmd/7mi-piper-shim

# --- 3. Initialize config & optional search provider ---
echo "[3/6] Preparing 7mi.json and llama-swap.yaml (profile=${PROFILE})..."
if [[ ! -f "${REPO_ROOT}/7mi.json" ]]; then
  "${REPO_ROOT}/bin/7mi" init --driver local --profile "${PROFILE}" --config "${REPO_ROOT}/7mi.json"
fi

if [[ -n "${SEARCH_PROVIDER}" && "${SEARCH_PROVIDER}" != "none" ]]; then
  case "${SEARCH_PROVIDER}" in
    searxng|brave)
      python3 - "${REPO_ROOT}/7mi.json" "${SEARCH_PROVIDER}" <<'PY'
import json, sys
path, provider = sys.argv[1], sys.argv[2]
with open(path, "r", encoding="utf-8") as f:
    cfg = json.load(f)
tools = cfg.setdefault("tools", {})
tools.setdefault("toolApproval", "ask")
tools.setdefault("approvalTTLSeconds", 120)
tools.setdefault("maxSearchResults", 5)
tools["searchProvider"] = provider
if provider == "searxng":
    tools["searxngURL"] = "http://127.0.0.1:8888"
elif provider == "brave":
    tools["braveAPIKeyEnv"] = "SEVENMI_BRAVE_API_KEY"
with open(path, "w", encoding="utf-8") as f:
    json.dump(cfg, f, indent=2)
    f.write("\n")
PY
      echo "  Configured searchProvider=${SEARCH_PROVIDER} (toolApproval=ask)."
      ;;
    *) echo "Invalid --search-provider '${SEARCH_PROVIDER}' (valid: searxng, brave, none)" >&2; exit 1 ;;
  esac
fi

"${REPO_ROOT}/bin/7mi" validate --config "${REPO_ROOT}/7mi.json"
"${REPO_ROOT}/bin/7mi" render --config "${REPO_ROOT}/7mi.json" -o "${REPO_ROOT}/llama-swap.yaml"

# --- 4. Private log dir & initial API key ---
echo "[4/6] Preparing private log directory and key store..."
mkdir -p "${LOG_DIR}" && chmod 700 "${LOG_DIR}"
if [[ ! -f "${REPO_ROOT}/keys.json" ]]; then
  umask 077
  "${REPO_ROOT}/bin/7mi" keys add \
    --keys "${REPO_ROOT}/keys.json" \
    --label "${KEY_LABEL}" \
    --rate-per-min 60 \
    --tool-approval ask > "${FIRST_KEY_FILE}"
  chmod 600 "${REPO_ROOT}/keys.json" "${FIRST_KEY_FILE}"
  echo "  Minted initial API key (saved owner-only at ${FIRST_KEY_FILE})."
else
  chmod 600 "${REPO_ROOT}/keys.json"
fi

# --- 5. Pull models ---
echo "[5/6] Pulling models..."
if [[ "${SKIP_MODELS}" == "1" ]]; then
  echo "  Skipped (--skip-models)."
elif [[ "${ALLOW_UNVERIFIED}" == "1" ]]; then
  "${REPO_ROOT}/bin/7mi" models pull --config "${REPO_ROOT}/7mi.json" --allow-unverified
elif [[ "${PROFILE}" == "tiny" ]]; then
  "${REPO_ROOT}/bin/7mi" models pull --config "${REPO_ROOT}/7mi.json" --only chat-tiny
else
  echo "  NOTE: ${PROFILE} artifacts are not yet sha256-pinned."
  echo "  Run when ready: ./bin/7mi models pull --allow-unverified"
fi

# --- 6. Optional launchd auto-run installation ---
echo "[6/6] launchd setup..."
if [[ "${INSTALL_LAUNCHD}" == "1" ]]; then
  mkdir -p "${AGENT_DIR}"
  INTERNAL_KEY="$(openssl rand -base64 32)"
  IP_SALT="$(openssl rand -hex 16)"
  LLAMA_SWAP_BIN="$(command -v llama-swap || echo "${REPO_ROOT}/bin/llama-swap")"
  BREW_PREFIX="$(brew --prefix)"
  UID_NUM="$(id -u)"

  umask 077
  python3 - "${REPO_ROOT}" "${LOG_DIR}" "${AGENT_DIR}" "${LLAMA_SWAP_BIN}" "${BREW_PREFIX}" "${INTERNAL_KEY}" "${IP_SALT}" <<'PY'
import sys, pathlib
repo, log_dir, agent_dir, ls_bin, brew_prefix, key, salt = sys.argv[1:]
repo_p = pathlib.Path(repo)
agent_p = pathlib.Path(agent_dir)

ls_tpl = (repo_p / "deploy/macos/com.sevenmi.llamaswap.plist.example").read_text(encoding="utf-8")
ls_out = (
    ls_tpl
    .replace("/opt/homebrew/bin/llama-swap", ls_bin)
    .replace("/ABSOLUTE/PATH/TO/7minuteinference", repo)
    .replace("/Users/YOUR_USER/Library/Logs/7mi", log_dir)
    .replace("REPLACE_WITH_OPENSSL_RAND_SECRET", key)
    .replace("/opt/homebrew/bin:/usr/local/bin", f"{brew_prefix}/bin:/usr/local/bin")
)
(agent_p / "com.sevenmi.llamaswap.plist").write_text(ls_out, encoding="utf-8")

gate_tpl = (repo_p / "deploy/macos/com.sevenmi.gate.plist.example").read_text(encoding="utf-8")
gate_out = (
    gate_tpl
    .replace("/ABSOLUTE/PATH/TO/7minuteinference", repo)
    .replace("/Users/YOUR_USER/Library/Logs/7mi", log_dir)
    .replace("REPLACE_WITH_SAME_SECRET_AS_LLAMASWAP", key)
    .replace("REPLACE_WITH_OPENSSL_RAND_HEX_16", salt)
)
(agent_p / "com.sevenmi.gate.plist").write_text(gate_out, encoding="utf-8")
PY
  chmod 600 "${AGENT_DIR}/com.sevenmi.llamaswap.plist" "${AGENT_DIR}/com.sevenmi.gate.plist"

  # Reload cleanly if previously loaded.
  launchctl bootout "gui/${UID_NUM}/com.sevenmi.gate" >/dev/null 2>&1 || true
  launchctl bootout "gui/${UID_NUM}/com.sevenmi.llamaswap" >/dev/null 2>&1 || true
  launchctl bootstrap "gui/${UID_NUM}" "${AGENT_DIR}/com.sevenmi.llamaswap.plist"
  launchctl bootstrap "gui/${UID_NUM}" "${AGENT_DIR}/com.sevenmi.gate.plist"
  echo "  Installed and started launchd agents (logs in ${LOG_DIR})."
  echo "  Pause anytime: launchctl bootout gui/${UID_NUM}/com.sevenmi.gate && launchctl bootout gui/${UID_NUM}/com.sevenmi.llamaswap"
else
  echo "  Skipped auto-start. Run manually with: ./bin/7mi up --ui"
  echo "  Or install launchd agents with: ./build-macos.sh --install-launchd"
fi

echo ""
echo "Done! Next checks:"
echo "  ./bin/7mi doctor --config ${REPO_ROOT}/7mi.json"
if [[ -f "${FIRST_KEY_FILE}" ]]; then
  echo "  cat ${FIRST_KEY_FILE}   # save your token, then: rm -f ${FIRST_KEY_FILE}"
fi
if [[ "${SEARCH_PROVIDER}" == "searxng" ]]; then
  echo "  ./scripts/searxng-up.sh"
fi
echo "  ./bin/7mi up --ui       # interactive chat + inline approval cards (skip if launchd is running)"
