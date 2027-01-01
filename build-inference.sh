#!/usr/bin/env bash
set -euo pipefail

# 7 Minute Inference — Idempotent Linux Server Builder
# Companion to build-vpn.sh from sevenminutevpn (https://github.com/jenh/sevenminutevpn).
#
# Supports: Debian / Ubuntu (apt) and CentOS Stream / Rocky / Alma / Amazon Linux 2023 (dnf).
# Safe to run manually over SSH (`sudo ./build-inference.sh`) or via launchscript.sh user data.
#
# Options (flags or env vars):
#   --profile <name>         Hardware profile (default: tiny)
#   --key-label <name>       Label for the initial 7mi API key (default: owner)
#   --allow-unverified       Allow pulling profile artifacts without a pinned sha256
#   --build-llama-cpp        Compile llama-server from source instead of downloading a release binary
#   --skip-models            Skip downloading models during bootstrap
#   --with-voice             Install whisper-server (STT) and piper (TTS via OHF piper-tts venv)
#   --cuda <auto|on|off>     NVIDIA CUDA mode for llama-server/whisper-server (default: auto)
#   --search-provider <name> Configure web search approval gate: searxng (default, free), brave, or none
#   --version <tag>          GitHub Release tag for pre-built 7mi binaries (default: latest)
#   --build-from-source      Force building Go binaries from source even if pre-built in /usr/local/bin
#   --swap-gb <N>            Create /swapfile of N GB on hosts <=8 GB RAM if none exists (default: 2; 0 disables)
#   --enable-firewall        Configure ufw/firewalld (keeps 8080/9090/8888 closed!)
#   --public-tls             With --enable-firewall, also open 80/tcp & 443/tcp for Caddy

PROFILE="${PROFILE:-tiny}"
KEY_LABEL="${KEY_LABEL:-owner}"
ALLOW_UNVERIFIED="${ALLOW_UNVERIFIED:-0}"
BUILD_LLAMA_CPP="${BUILD_LLAMA_CPP:-0}"
SKIP_MODELS="${SKIP_MODELS:-0}"
WITH_VOICE="${WITH_VOICE:-0}"
CUDA_MODE="${CUDA_MODE:-auto}"
SEARCH_PROVIDER="${SEARCH_PROVIDER:-searxng}"
SEVENMI_VERSION="${SEVENMI_VERSION:-latest}"
SEVENMI_REPO="${SEVENMI_REPO:-jenh/7minuteinference}"
BUILD_FROM_SOURCE="${BUILD_FROM_SOURCE:-0}"
SWAP_SIZE_GB="${SWAP_SIZE_GB:-2}"
ENABLE_FIREWALL="${ENABLE_FIREWALL:-0}"
PUBLIC_TLS="${PUBLIC_TLS:-0}"
INSTALL_DIR="${INSTALL_DIR:-/opt/7minuteinference}"
CONFIG_DIR="/etc/7mi"
MODELS_DIR="/var/lib/7mi/models"
FIRST_KEY_FILE="/root/7mi-first-key.txt"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="$2"; shift 2 ;;
    --key-label) KEY_LABEL="$2"; shift 2 ;;
    --allow-unverified) ALLOW_UNVERIFIED="1"; shift ;;
    --build-llama-cpp) BUILD_LLAMA_CPP="1"; shift ;;
    --skip-models) SKIP_MODELS="1"; shift ;;
    --with-voice) WITH_VOICE="1"; shift ;;
    --cuda) CUDA_MODE="$2"; shift 2 ;;
    --search-provider) SEARCH_PROVIDER="$2"; shift 2 ;;
    --version) SEVENMI_VERSION="$2"; shift 2 ;;
    --build-from-source) BUILD_FROM_SOURCE="1"; shift ;;
    --swap-gb) SWAP_SIZE_GB="$2"; shift 2 ;;
    --enable-firewall) ENABLE_FIREWALL="1"; shift ;;
    --public-tls) PUBLIC_TLS="1"; shift ;;
    -h|--help)
      sed -n '3,20p' "$0"
      exit 0
      ;;
    *) echo "Unknown option: $1" >&2; exit 1 ;;
  esac
done

if [[ "${EUID}" -ne 0 ]]; then
  echo "Please run as root (e.g. sudo ./build-inference.sh)." >&2
  exit 1
fi

# cloud-init / Lightsail user-data runs with HOME unset, which breaks `go build`.
export HOME="${HOME:-/root}"
export GOPATH="${GOPATH:-${HOME}/go}"
export GOCACHE="${GOCACHE:-${HOME}/.cache/go-build}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -f "${SCRIPT_DIR}/go.mod" ]]; then
  INSTALL_DIR="${SCRIPT_DIR}"
fi

# --- 1. Detect OS package manager ---
if command -v apt-get >/dev/null 2>&1; then
  PKG_MGR="apt"
  echo "[1/7] Installing base packages (Debian/Ubuntu via apt)..."
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl git tar openssl libssl-dev pkg-config python3 ufw build-essential cmake
elif command -v dnf >/dev/null 2>&1; then
  PKG_MGR="dnf"
  echo "[1/7] Installing base packages (RHEL/CentOS/AL2023 via dnf)..."
  PKGS=(ca-certificates git tar openssl openssl-devel pkgconf-pkg-config python3 firewalld gcc gcc-c++ make cmake)
  # Amazon Linux 2023 ships curl-minimal, which conflicts with the full curl package.
  if ! command -v curl >/dev/null 2>&1; then
    PKGS+=(curl)
  fi
  dnf install -y -q "${PKGS[@]}"
else
  echo "Unsupported OS: neither apt-get nor dnf found." >&2
  exit 1
fi

# --- 1.5. Ensure swapfile safety net on small-RAM VPSes (idempotent) ---
ensure_swap() {
  if [[ "${SWAP_SIZE_GB}" -le 0 ]]; then
    echo "  Swap creation disabled (--swap-gb 0)."
    return
  fi
  if swapon --show --noheadings 2>/dev/null | grep -q .; then
    echo "  Swap already active; skipping."
    return
  fi
  local mem_mb free_gb
  mem_mb="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)"
  if [[ "${mem_mb}" -gt 8192 ]]; then
    echo "  Host has ${mem_mb} MB RAM (> 8 GB); skipping automatic swapfile."
    return
  fi
  if [[ -e /swapfile ]]; then
    echo "  /swapfile already exists; skipping."
    return
  fi
  free_gb="$(df -BG / | awk 'NR==2 {gsub(/G/,"",$4); print $4}')"
  if [[ "${free_gb}" -lt $((SWAP_SIZE_GB + 4)) ]]; then
    echo "  Only ${free_gb} GB free on /; skipping ${SWAP_SIZE_GB} GB swapfile to avoid filling disk."
    return
  fi
  echo "  Creating ${SWAP_SIZE_GB} GB /swapfile (mode 0600)..."
  if ! fallocate -l "${SWAP_SIZE_GB}G" /swapfile 2>/dev/null; then
    dd if=/dev/zero of=/swapfile bs=1M count=$((SWAP_SIZE_GB * 1024)) status=none
  fi
  chmod 0600 /swapfile
  mkswap /swapfile >/dev/null
  swapon /swapfile
  if ! grep -q '^/swapfile ' /etc/fstab; then
    echo '/swapfile none swap sw 0 0' >> /etc/fstab
  fi
  echo "  Swap enabled (${SWAP_SIZE_GB} GB)."
}

echo "[1.5/7] Checking swap..."
ensure_swap

# --- 2. Ensure Go >= 1.24 is installed ---
ensure_go() {
  if command -v go >/dev/null 2>&1; then
    local ver
    ver="$(go version | awk '{print $3}' | sed 's/^go//')"
    if python3 -c "import sys; v=tuple(map(int, sys.argv[1].split('.')[:2])); sys.exit(0 if v >= (1,24) else 1)" "${ver}"; then
      echo "  Go ${ver} already installed."
      return
    fi
    echo "  Found Go ${ver} (< 1.24); installing current Go release..."
  else
    echo "  Go not found; installing current Go release..."
  fi

  local arch meta go_ver tarball expected url tmpdir
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
    *) echo "Unsupported CPU arch: $(uname -m)" >&2; exit 1 ;;
  esac

  # Use Go's official JSON download API (avoids flaky .sha256 sidecar redirects/HTML).
  meta="$(python3 - "${arch}" <<'PY'
import json, sys, urllib.request
arch = sys.argv[1]
with urllib.request.urlopen("https://go.dev/dl/?mode=json", timeout=30) as resp:
    releases = json.load(resp)
for rel in releases:
    if not rel.get("stable"):
        continue
    for f in rel.get("files", []):
        if f.get("os") == "linux" and f.get("arch") == arch and f.get("kind") == "archive":
            sha = (f.get("sha256") or "").strip().lower()
            fn = f.get("filename") or ""
            if len(sha) != 64 or not fn.endswith(".tar.gz"):
                continue
            print(f"{rel['version']} {fn} {sha}")
            sys.exit(0)
sys.exit("could not find latest stable linux archive for arch=" + arch)
PY
)"
  read -r go_ver tarball expected <<< "${meta}"
  if [[ -z "${tarball}" || ! "${expected}" =~ ^[0-9a-f]{64}$ ]]; then
    echo "Failed to resolve valid Go tarball metadata (got: '${meta}')." >&2
    exit 1
  fi

  url="https://go.dev/dl/${tarball}"
  tmpdir="$(mktemp -d -p /var/tmp)"
  trap 'rm -rf "${tmpdir:-}"; trap - RETURN' RETURN

  echo "  Downloading ${url}..."
  curl -fsSL "${url}" -o "${tmpdir}/${tarball}"
  printf '%s  %s\n' "${expected}" "${tmpdir}/${tarball}" | sha256sum -c -

  rm -rf /usr/local/go
  tar -C /usr/local -xzf "${tmpdir}/${tarball}"
  export PATH="/usr/local/go/bin:${PATH}"
  ln -sf /usr/local/go/bin/go /usr/local/bin/go
  echo "  Installed $(go version)."
}

ensure_7mi_release() {
  local arch api_url meta tarball_name tarball_url sums_url tmpdir expected
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
    *) return 1 ;;
  esac

  if [[ "${SEVENMI_VERSION}" == "latest" ]]; then
    api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/latest"
  else
    api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/tags/${SEVENMI_VERSION}"
  fi

  echo "  Checking GitHub Releases (${SEVENMI_REPO}, ${SEVENMI_VERSION}, linux/${arch})..."
  if ! meta="$(python3 - "${api_url}" "${arch}" <<'PY'
import json, os, sys, urllib.request
api_url, arch = sys.argv[1], sys.argv[2]
headers = {"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"}
tok = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN") or ""
if tok:
    headers["Authorization"] = f"Bearer {tok}"
req = urllib.request.Request(api_url, headers=headers)
with urllib.request.urlopen(req, timeout=20) as resp:
    rel = json.load(resp)
suffix = f"-linux-{arch}.tar.gz"
tb_name = tb_url = sums_url = ""
for a in rel.get("assets", []):
    name = a.get("name", "")
    # Use the API asset `url` (works with Accept: application/octet-stream on both public and private repos).
    url = a.get("url", "") or a.get("browser_download_url", "")
    if name.startswith("7mi-") and name.endswith(suffix):
        tb_name, tb_url = name, url
    elif name == "checksums.txt":
        sums_url = url
if not tb_url or not sums_url:
    sys.exit(1)
print(f"{tb_name} {tb_url} {sums_url}")
PY
  )"; then
    echo "  No accessible pre-built release found (private repo without GH_TOKEN/GITHUB_TOKEN or no tag yet); falling back to Go build."
    return 1
  fi

  read -r tarball_name tarball_url sums_url <<< "${meta}"
  tmpdir="$(mktemp -d -p /var/tmp)"
  trap 'rm -rf "${tmpdir:-}"; trap - RETURN' RETURN

  local curl_auth=()
  local tok="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  if [[ -n "${tok}" ]]; then
    curl_auth=(-H "Authorization: Bearer ${tok}")
  fi

  echo "  Downloading ${tarball_name} + checksums.txt..."
  curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${tarball_url}" -o "${tmpdir}/${tarball_name}"
  curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${sums_url}" -o "${tmpdir}/checksums.txt"

  expected="$(awk -v name="${tarball_name}" '$2 == name || $2 == "./" name {print $1; exit}' "${tmpdir}/checksums.txt")"
  if [[ ! "${expected}" =~ ^[0-9a-f]{64}$ ]]; then
    echo "ERROR: could not find valid sha256 for ${tarball_name} in checksums.txt" >&2
    exit 1
  fi
  printf '%s  %s\n' "${expected}" "${tmpdir}/${tarball_name}" | sha256sum -c -

  tar -xzf "${tmpdir}/${tarball_name}" -C "${tmpdir}"
  local extracted="${tmpdir}/${tarball_name%.tar.gz}"
  install -m 0755 "${extracted}/7mi" "${extracted}/7mi-gate" "${extracted}/7mi-piper-shim" /usr/local/bin/
  echo "  Installed verified pre-built 7mi binaries to /usr/local/bin/!"
  return 0
}

PREBUILT_READY=0
if [[ "${BUILD_FROM_SOURCE}" != "1" ]] \
  && [[ -x /usr/local/bin/7mi ]] \
  && [[ -x /usr/local/bin/7mi-gate ]] \
  && [[ -x /usr/local/bin/7mi-piper-shim ]]; then
  PREBUILT_READY=1
fi

echo "[2/7] Checking 7mi binaries / Go toolchain..."
if [[ "${PREBUILT_READY}" == "1" ]]; then
  echo "  Pre-built 7mi binaries found in /usr/local/bin; skipping Go install!"
elif [[ "${BUILD_FROM_SOURCE}" != "1" ]] && ensure_7mi_release; then
  PREBUILT_READY=1
  echo "  Skipping Go install!"
else
  ensure_go
fi

# --- 3. Create unprivileged sevenmi user & directories ---
echo "[3/7] Preparing user and directories..."
if ! id -u sevenmi >/dev/null 2>&1; then
  useradd --system --no-create-home --shell /usr/sbin/nologin sevenmi
fi
install -d -o sevenmi -g sevenmi -m 0750 "${CONFIG_DIR}" "${MODELS_DIR}"

# --- 4. Build/install 7mi, llama-swap, and llama-server ---
verify_github_digest() {
  local file="$1" digest="$2"
  if [[ -n "${digest}" && "${digest}" == sha256:* ]]; then
    local expected="${digest#sha256:}"
    printf '%s  %s\n' "${expected}" "${file}" | sha256sum -c -
  else
    echo "  (Note: GitHub release did not include a sha256 digest for $(basename "${file}").)"
  fi
}

ensure_llama_swap() {
  if command -v llama-swap >/dev/null 2>&1; then
    echo "  llama-swap already installed ($(command -v llama-swap))."
    return
  fi
  local arch meta url digest tmpdir
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    aarch64|arm64) arch="arm64" ;;
    *) echo "  Unsupported arch for pre-built llama-swap: $(uname -m)" >&2; return 1 ;;
  esac

  echo "  Fetching latest llama-swap (${arch}) from GitHub Releases..."
  meta="$(python3 - "${arch}" <<'PY'
import json, sys, urllib.request
arch = sys.argv[1]
suffix = f"_linux_{arch}.tar.gz"
req = urllib.request.Request(
    "https://api.github.com/repos/mostlygeek/llama-swap/releases/latest",
    headers={"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"},
)
with urllib.request.urlopen(req, timeout=30) as resp:
    rel = json.load(resp)
for asset in rel.get("assets", []):
    name = asset.get("name", "")
    if name.endswith(suffix):
        print(asset.get("browser_download_url", ""), asset.get("digest") or "")
        sys.exit(0)
sys.exit(f"no llama-swap asset matching *{suffix}")
PY
)"
  read -r url digest <<< "${meta}"
  tmpdir="$(mktemp -d)"
  curl -fsSL "${url}" -o "${tmpdir}/llama-swap.tar.gz"
  verify_github_digest "${tmpdir}/llama-swap.tar.gz" "${digest}"
  tar -xzf "${tmpdir}/llama-swap.tar.gz" -C "${tmpdir}"
  install -m 0755 "${tmpdir}/llama-swap" /usr/local/bin/llama-swap
  rm -rf "${tmpdir}"
  echo "  Installed /usr/local/bin/llama-swap."
}

detect_cuda() {
  USE_CUDA=0
  case "${CUDA_MODE}" in
    auto)
      if command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi -L >/dev/null 2>&1; then
        USE_CUDA=1
        echo "  Detected NVIDIA GPU ($(nvidia-smi -L | head -n1)); enabling CUDA support."
      else
        echo "  No NVIDIA GPU detected; using CPU backend."
      fi
      ;;
    on)
      USE_CUDA=1
      echo "  CUDA forced on (--cuda on)."
      ;;
    off)
      USE_CUDA=0
      echo "  CUDA disabled (--cuda off); using CPU backend."
      ;;
    *)
      echo "Invalid --cuda value '${CUDA_MODE}' (valid: auto, on, off)" >&2
      exit 1
      ;;
  esac
  if [[ "${USE_CUDA}" == "1" && -z "$(command -v nvcc || true)" ]]; then
    if [[ -x /usr/local/cuda/bin/nvcc ]]; then
      export PATH="/usr/local/cuda/bin:${PATH}"
    else
      local cuda_nvcc
      cuda_nvcc="$(ls -1 /usr/local/cuda-*/bin/nvcc 2>/dev/null | sort -V | tail -n1 || true)"
      if [[ -n "${cuda_nvcc}" ]]; then
        export PATH="$(dirname "${cuda_nvcc}"):${PATH}"
      fi
    fi
  fi
}

install_isolated_wrapper() {
  local bin_name="$1" lib_dir="$2" conf_name="$3"
  # Keep /opt/llama.cpp and /opt/whisper.cpp out of global ld.so.conf.d so their
  # different libggml-*.so versions never collide at runtime.
  if [[ -f "/etc/ld.so.conf.d/${conf_name}.conf" ]]; then
    rm -f "/etc/ld.so.conf.d/${conf_name}.conf"
    ldconfig
  fi
  rm -f "/usr/local/bin/${bin_name}"
  cat > "/usr/local/bin/${bin_name}" <<EOF
#!/bin/sh
LD_LIBRARY_PATH="${lib_dir}\${LD_LIBRARY_PATH:+:\$LD_LIBRARY_PATH}" exec "${lib_dir}/${bin_name}" "\$@"
EOF
  chmod 0755 "/usr/local/bin/${bin_name}"
}

compile_llama_server() {
  echo "  Building llama-server from source (skipping built-in UI assets)..."
  local tmp_llama jobs mem_mb cmake_flags
  jobs="$(nproc)"
  mem_mb="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 4096)"
  # Cap parallelism on <= 4 GB RAM boxes to avoid OOM-killing cc1plus / dropping SSH.
  if [[ "${mem_mb}" -le 4096 ]]; then
    jobs=1
    echo "  Host has ${mem_mb} MB RAM; using -j 1 to avoid OOM during C++ compilation."
  fi
  cmake_flags=(-DCMAKE_BUILD_TYPE=Release -DLLAMA_OPENSSL=ON -DLLAMA_BUILD_UI=OFF)
  if [[ "${USE_CUDA}" == "1" ]]; then
    if ! command -v nvcc >/dev/null 2>&1; then
      echo "ERROR: CUDA enabled but nvcc (CUDA Toolkit) not found in PATH or /usr/local/cuda/bin." >&2
      echo "  Install the NVIDIA CUDA Toolkit (https://developer.nvidia.com/cuda-downloads) or pass --cuda off." >&2
      exit 1
    fi
    echo "  Compiling llama-server with -DGGML_CUDA=ON..."
    cmake_flags+=(-DGGML_CUDA=ON)
  fi
  # Use /var/tmp (disk-backed), NOT /tmp (often a tiny RAM-backed tmpfs on AL2023/RHEL!).
  tmp_llama="$(mktemp -d -p /var/tmp)"
  trap 'rm -rf "${tmp_llama:-}"; trap - RETURN' RETURN
  git clone --depth 1 https://github.com/ggml-org/llama.cpp.git "${tmp_llama}/llama.cpp"
  cmake -S "${tmp_llama}/llama.cpp" -B "${tmp_llama}/build" "${cmake_flags[@]}"
  cmake --build "${tmp_llama}/build" --config Release --target llama-server -j "${jobs}"
  rm -rf /opt/llama.cpp
  mkdir -p /opt/llama.cpp
  cp -a "${tmp_llama}/build/bin/." /opt/llama.cpp/
  install_isolated_wrapper llama-server /opt/llama.cpp llama-cpp
  echo "  Built and installed /usr/local/bin/llama-server."
}

ensure_llama_server_from_7mi_release() {
  local arch flavor api_url meta tb_name tb_url sums_url tmpdir expected
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    *) return 1 ;;
  esac
  if [[ "${PKG_MGR}" == "dnf" ]]; then
    flavor="al2023"
  elif [[ "${PKG_MGR}" == "apt" ]]; then
    flavor="ubuntu"
  else
    return 1
  fi

  if [[ "${SEVENMI_VERSION}" == "latest" ]]; then
    api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/latest"
  else
    api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/tags/${SEVENMI_VERSION}"
  fi

  echo "  Checking ${SEVENMI_REPO} Releases for pre-built ${flavor} llama-server (${arch})..."
  if ! meta="$(python3 - "${api_url}" "${flavor}" "${arch}" <<'PY'
import json, os, sys, urllib.request
api_url, flavor, arch = sys.argv[1], sys.argv[2], sys.argv[3]
headers = {"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"}
tok = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN") or ""
if tok:
    headers["Authorization"] = f"Bearer {tok}"
req = urllib.request.Request(api_url, headers=headers)
with urllib.request.urlopen(req, timeout=20) as resp:
    rel = json.load(resp)
suffix = f"-{flavor}-{arch}.tar.gz"
tb_name = tb_url = sums_url = ""
for a in rel.get("assets", []):
    name = a.get("name", "")
    url = a.get("url", "") or a.get("browser_download_url", "")
    if name.startswith("llama-server-") and name.endswith(suffix):
        tb_name, tb_url = name, url
    elif name == "checksums.txt":
        sums_url = url
if not tb_url or not sums_url:
    sys.exit(1)
print(f"{tb_name} {tb_url} {sums_url}")
PY
  )"; then
    return 1
  fi

  read -r tb_name tb_url sums_url <<< "${meta}"
  tmpdir="$(mktemp -d -p /var/tmp)"
  trap 'rm -rf "${tmpdir:-}"; trap - RETURN' RETURN

  local curl_auth=()
  local tok="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
  if [[ -n "${tok}" ]]; then
    curl_auth=(-H "Authorization: Bearer ${tok}")
  fi
  curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${tb_url}" -o "${tmpdir}/${tb_name}"
  curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${sums_url}" -o "${tmpdir}/checksums.txt"

  expected="$(awk -v name="${tb_name}" '$2 == name || $2 == "./" name {print $1; exit}' "${tmpdir}/checksums.txt")"
  if [[ ! "${expected}" =~ ^[0-9a-f]{64}$ ]]; then
    echo "  WARNING: missing valid sha256 for ${tb_name} in checksums.txt; skipping."
    return 1
  fi
  printf '%s  %s\n' "${expected}" "${tmpdir}/${tb_name}" | sha256sum -c -

  rm -rf /opt/llama.cpp
  mkdir -p /opt/llama.cpp
  tar -xzf "${tmpdir}/${tb_name}" -C /opt/llama.cpp --strip-components=1
  chmod -R a+rX /opt/llama.cpp
  install_isolated_wrapper llama-server /opt/llama.cpp llama-cpp

  if /usr/local/bin/llama-server --version >/dev/null 2>&1; then
    echo "  Installed pre-built ${flavor} /usr/local/bin/llama-server!"
    return 0
  fi
  rm -f /usr/local/bin/llama-server
  rm -rf /opt/llama.cpp
  return 1
}

extract_llama_archive() {
  local src="$1" dst="$2"
  if [[ "${src}" == *.zip ]]; then
    python3 - "${src}" "${dst}" <<'PY'
import os, pathlib, sys, zipfile
src, dst = sys.argv[1], pathlib.Path(sys.argv[2])
with zipfile.ZipFile(src) as zf:
    members = zf.namelist()
    top = members[0].split("/", 1)[0] + "/" if members and "/" in members[0] else ""
    strip = top if top and all(m.startswith(top) for m in members) else ""
    for info in zf.infolist():
        rel = info.filename[len(strip):] if strip else info.filename
        if not rel or rel.endswith("/"):
            continue
        out = (dst / rel).resolve()
        if not str(out).startswith(str(dst.resolve()) + os.sep):
            raise RuntimeError(f"unsafe zip path: {info.filename}")
        out.parent.mkdir(parents=True, exist_ok=True)
        with zf.open(info) as r, open(out, "wb") as w:
            w.write(r.read())
        mode = (info.external_attr >> 16) & 0o777
        if mode:
            os.chmod(out, mode)
PY
  else
    tar -xzf "${src}" -C "${dst}" --strip-components=1
  fi
}

ensure_llama_server() {
  if command -v llama-server >/dev/null 2>&1; then
    echo "  llama-server already installed ($(command -v llama-server))."
    return
  fi
  if [[ "${BUILD_LLAMA_CPP}" == "1" ]]; then
    compile_llama_server
    return
  fi
  # Skip CPU-only release tarballs when CUDA is enabled.
  if [[ "${USE_CUDA}" != "1" ]] && ensure_llama_server_from_7mi_release; then
    return
  fi

  local arch meta url digest asset_name tmpdir
  case "$(uname -m)" in
    x86_64|amd64) arch="x64" ;;
    aarch64|arm64) arch="arm64" ;;
    *) compile_llama_server; return ;;
  esac

  if [[ "${USE_CUDA}" == "1" ]]; then
    echo "  Fetching latest llama.cpp CUDA release (${arch}) from GitHub Releases..."
  else
    echo "  Fetching latest llama.cpp CPU release (${arch}) from GitHub Releases..."
  fi
  if meta="$(python3 - "${arch}" "${USE_CUDA}" <<'PY'
import json, re, sys, urllib.request
arch, use_cuda = sys.argv[1], sys.argv[2] == "1"
req = urllib.request.Request(
    "https://api.github.com/repos/ggml-org/llama.cpp/releases?per_page=10",
    headers={"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"},
)
with urllib.request.urlopen(req, timeout=30) as resp:
    releases = json.load(resp)
# Scan the newest 10 releases because releases/latest can briefly lack pre-built binary assets.
for rel in releases:
    assets = rel.get("assets", [])
    if use_cuda:
        for ext in (".tar.gz", ".zip"):
            for asset in assets:
                name = asset.get("name", "")
                low = name.lower()
                if name.startswith("llama-") and "ubuntu-cuda" in low and f"-{arch}{ext}" in low and not low.startswith("cudart-"):
                    # Pair with companion cudart- archive if upstream ships one in the same release.
                    cudart_url = cudart_digest = cudart_name = ""
                    m = re.search(r"cuda-(\d+)", low)
                    cuda_tag = f"cuda-{m.group(1)}" if m else "cuda"
                    for ca in assets:
                        cn = ca.get("name", "")
                        cl = cn.lower()
                        if cl.startswith("cudart-") and f"ubuntu-{cuda_tag}" in cl and f"-{arch}{ext}" in cl:
                            cudart_url = ca.get("browser_download_url", "")
                            cudart_digest = ca.get("digest") or ""
                            cudart_name = cn
                            break
                    print(asset.get("browser_download_url", ""), asset.get("digest") or "-", name, cudart_url or "-", cudart_digest or "-", cudart_name or "-")
                    sys.exit(0)
    else:
        skip_tags = ("vulkan", "cuda", "rocm", "openvino", "sycl", "kompute", "musa", "hip")
        for ext in (".tar.gz", ".zip"):
            target = f"-bin-ubuntu-{arch}{ext}"
            for asset in assets:
                name = asset.get("name", "")
                if name.startswith("llama-") and name.endswith(target) and not any(tag in name.lower() for tag in skip_tags):
                    print(asset.get("browser_download_url", ""), asset.get("digest") or "-", name, "-", "-", "-")
                    sys.exit(0)
latest = releases[0] if releases else {}
cands = [a.get("name", "") for a in latest.get("assets", []) if "ubuntu" in a.get("name", "").lower()][:10]
print(f"  Candidate ubuntu assets in {latest.get('tag_name', '?')}: {cands}", file=sys.stderr)
sys.exit(1)
PY
)"; then
    local cudart_url cudart_digest cudart_name
    read -r url digest asset_name cudart_url cudart_digest cudart_name <<< "${meta}"
    [[ "${digest}" == "-" ]] && digest=""
    [[ "${cudart_url}" == "-" ]] && cudart_url=""
    [[ "${cudart_digest}" == "-" ]] && cudart_digest=""
    [[ "${cudart_name}" == "-" ]] && cudart_name=""
    tmpdir="$(mktemp -d -p /var/tmp)"
    trap 'rm -rf "${tmpdir:-}"; trap - RETURN' RETURN
    local archive="${tmpdir}/${asset_name}"
    echo "  Downloading ${asset_name}..."
    curl -fsSL "${url}" -o "${archive}"
    verify_github_digest "${archive}" "${digest}"
    rm -rf /opt/llama.cpp
    mkdir -p /opt/llama.cpp
    extract_llama_archive "${archive}" /opt/llama.cpp
    if [[ -n "${cudart_url}" && -n "${cudart_name}" ]]; then
      local cudart_archive="${tmpdir}/${cudart_name}"
      echo "  Downloading companion CUDA runtime ${cudart_name}..."
      curl -fsSL "${cudart_url}" -o "${cudart_archive}"
      verify_github_digest "${cudart_archive}" "${cudart_digest}"
      extract_llama_archive "${cudart_archive}" /opt/llama.cpp
    fi
    chmod -R a+rX /opt/llama.cpp
    chmod +x /opt/llama.cpp/llama-server 2>/dev/null || true
    install_isolated_wrapper llama-server /opt/llama.cpp llama-cpp

    local cuda_ok=1
    if [[ "${USE_CUDA}" == "1" ]]; then
      if [[ ! -f /opt/llama.cpp/libggml-cuda.so ]]; then
        echo "  WARNING: Pre-built CUDA archive is missing libggml-cuda.so; falling back to source build..."
        cuda_ok=0
      elif LD_LIBRARY_PATH="/opt/llama.cpp${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}" ldd /opt/llama.cpp/libggml-cuda.so 2>&1 | grep -q "not found"; then
        echo "  WARNING: libggml-cuda.so has unresolved shared libraries (likely CUDA version mismatch):"
        LD_LIBRARY_PATH="/opt/llama.cpp${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}" ldd /opt/llama.cpp/libggml-cuda.so 2>&1 | grep "not found" | sed 's/^/    /'
        echo "  Falling back to compiling llama-server against local CUDA..."
        cuda_ok=0
      elif command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi -L >/dev/null 2>&1 \
        && ! /usr/local/bin/llama-server --list-devices 2>&1 | grep -qi "CUDA"; then
        echo "  WARNING: NVIDIA GPU is present, but pre-built llama-server did not detect any CUDA device (likely driver older than pre-built CUDA runtime)."
        echo "  Falling back to compiling llama-server against local CUDA..."
        cuda_ok=0
      fi
    fi

    if [[ "${cuda_ok}" == "1" ]] && /usr/local/bin/llama-server --version >/dev/null 2>&1; then
      echo "  Installed pre-built /usr/local/bin/llama-server (${asset_name})."
      return
    fi
    if [[ "${cuda_ok}" == "1" ]]; then
      echo "  Pre-built binary did not run on this distro (likely glibc mismatch); falling back to source build..."
    fi
    rm -f /usr/local/bin/llama-server
    rm -rf /opt/llama.cpp
  else
    echo "  No matching pre-built archive found for ${arch}; falling back to source build..."
  fi
  compile_llama_server
}

echo "[4/7] Installing 7mi, llama-swap, and llama-server..."
cd "${INSTALL_DIR}"
if [[ "${PREBUILT_READY}" == "1" ]]; then
  echo "  Using existing pre-built 7mi binaries in /usr/local/bin (pass --build-from-source to rebuild)."
else
  mkdir -p "${INSTALL_DIR}/bin"
  go build -trimpath -ldflags="-s -w" -o "${INSTALL_DIR}/bin/7mi" ./cmd/7mi
  go build -trimpath -ldflags="-s -w" -o "${INSTALL_DIR}/bin/7mi-gate" ./cmd/7mi-gate
  go build -trimpath -ldflags="-s -w" -o "${INSTALL_DIR}/bin/7mi-piper-shim" ./cmd/7mi-piper-shim
  install -m 0755 "${INSTALL_DIR}/bin/7mi" "${INSTALL_DIR}/bin/7mi-gate" "${INSTALL_DIR}/bin/7mi-piper-shim" /usr/local/bin/
fi

ensure_whisper_server() {
  if command -v whisper-server >/dev/null 2>&1; then
    echo "  whisper-server already installed ($(command -v whisper-server))."
    return
  fi

  local arch flavor api_url meta tb_name tb_url sums_url tmpdir expected
  case "$(uname -m)" in
    x86_64|amd64) arch="amd64" ;;
    *) arch="" ;;
  esac
  if [[ "${PKG_MGR}" == "dnf" ]]; then
    flavor="al2023"
  elif [[ "${PKG_MGR}" == "apt" ]]; then
    flavor="ubuntu"
  else
    flavor=""
  fi

  if [[ -n "${flavor}" && -n "${arch}" && "${USE_CUDA}" != "1" ]]; then
    if [[ "${SEVENMI_VERSION}" == "latest" ]]; then
      api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/latest"
    else
      api_url="https://api.github.com/repos/${SEVENMI_REPO}/releases/tags/${SEVENMI_VERSION}"
    fi
    echo "  Checking ${SEVENMI_REPO} Releases for pre-built ${flavor} whisper-server (${arch})..."
    if meta="$(python3 - "${api_url}" "${flavor}" "${arch}" <<'PY'
import json, os, sys, urllib.request
api_url, flavor, arch = sys.argv[1], sys.argv[2], sys.argv[3]
headers = {"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"}
tok = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN") or ""
if tok:
    headers["Authorization"] = f"Bearer {tok}"
req = urllib.request.Request(api_url, headers=headers)
with urllib.request.urlopen(req, timeout=20) as resp:
    rel = json.load(resp)
suffix = f"-{flavor}-{arch}.tar.gz"
tb_name = tb_url = sums_url = ""
for a in rel.get("assets", []):
    name = a.get("name", "")
    url = a.get("url", "") or a.get("browser_download_url", "")
    if name.startswith("whisper-server-") and name.endswith(suffix):
        tb_name, tb_url = name, url
    elif name == "checksums.txt":
        sums_url = url
if not tb_url or not sums_url:
    sys.exit(1)
print(f"{tb_name} {tb_url} {sums_url}")
PY
    )"; then
      read -r tb_name tb_url sums_url <<< "${meta}"
      tmpdir="$(mktemp -d -p /var/tmp)"
      trap 'rm -rf "${tmpdir:-}"; trap - RETURN' RETURN
      local curl_auth=()
      local tok="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
      if [[ -n "${tok}" ]]; then
        curl_auth=(-H "Authorization: Bearer ${tok}")
      fi
      curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${tb_url}" -o "${tmpdir}/${tb_name}"
      curl -fsSL "${curl_auth[@]}" -H "Accept: application/octet-stream" "${sums_url}" -o "${tmpdir}/checksums.txt"
      expected="$(awk -v name="${tb_name}" '$2 == name || $2 == "./" name {print $1; exit}' "${tmpdir}/checksums.txt")"
      if [[ "${expected}" =~ ^[0-9a-f]{64}$ ]]; then
        printf '%s  %s\n' "${expected}" "${tmpdir}/${tb_name}" | sha256sum -c -
        rm -rf /opt/whisper.cpp
        mkdir -p /opt/whisper.cpp
        tar -xzf "${tmpdir}/${tb_name}" -C /opt/whisper.cpp --strip-components=1
        chmod -R a+rX /opt/whisper.cpp
        install_isolated_wrapper whisper-server /opt/whisper.cpp whisper-cpp
        if /usr/local/bin/whisper-server --help >/dev/null 2>&1; then
          echo "  Installed pre-built ${flavor} /usr/local/bin/whisper-server!"
          return
        fi
        rm -f /usr/local/bin/whisper-server
        rm -rf /opt/whisper.cpp
      fi
    fi
  fi

  # Fallback: compile whisper-server from source in /var/tmp (disk-backed).
  echo "  Building whisper-server from source..."
  local tmp_w jobs mem_mb
  jobs="$(nproc)"
  mem_mb="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 4096)"
  if [[ "${mem_mb}" -le 4096 ]]; then
    jobs=1
    echo "  Host has ${mem_mb} MB RAM; using -j 1 to avoid OOM."
  fi
  tmp_w="$(mktemp -d -p /var/tmp)"
  trap 'rm -rf "${tmp_w:-}"; trap - RETURN' RETURN
  git clone --depth 1 https://github.com/ggml-org/whisper.cpp.git "${tmp_w}/whisper.cpp"
  local w_flags=(-DCMAKE_BUILD_TYPE=Release -DWHISPER_BUILD_SERVER=ON)
  if [[ "${USE_CUDA}" == "1" ]] && command -v nvcc >/dev/null 2>&1; then
    echo "  Compiling whisper-server with -DGGML_CUDA=ON..."
    w_flags+=(-DGGML_CUDA=ON)
  fi
  cmake -S "${tmp_w}/whisper.cpp" -B "${tmp_w}/build" "${w_flags[@]}"
  cmake --build "${tmp_w}/build" --config Release --target whisper-server -j "${jobs}"
  rm -rf /opt/whisper.cpp
  mkdir -p /opt/whisper.cpp
  cp -a "${tmp_w}/build/bin/." /opt/whisper.cpp/
  install_isolated_wrapper whisper-server /opt/whisper.cpp whisper-cpp
  echo "  Built and installed /usr/local/bin/whisper-server."
}

ensure_piper() {
  if command -v piper >/dev/null 2>&1; then
    echo "  piper already installed ($(command -v piper))."
    return
  fi
  echo "  Installing OHF piper-tts into /opt/piper virtualenv..."
  python3 -m venv /opt/piper
  /opt/piper/bin/pip install --quiet --upgrade pip piper-tts
  ln -sf /opt/piper/bin/piper /usr/local/bin/piper
  echo "  Installed /usr/local/bin/piper."
}

detect_cuda
ensure_llama_swap
ensure_llama_server
if [[ "${WITH_VOICE}" == "1" ]]; then
  ensure_whisper_server
  ensure_piper
fi

# Relabel binaries on SELinux-enforcing systems (CentOS/RHEL/Rocky).
if command -v restorecon >/dev/null 2>&1; then
  restorecon -FR /opt/llama.cpp 2>/dev/null || true
  restorecon -FR /opt/whisper.cpp 2>/dev/null || true
  restorecon -F /usr/local/bin/7mi /usr/local/bin/7mi-gate /usr/local/bin/7mi-piper-shim || true
  for b in llama-server llama-swap whisper-server piper; do
    if [[ -f "/usr/local/bin/${b}" ]]; then
      restorecon -F "/usr/local/bin/${b}" || true
    fi
  done
fi

# --- 5. Config, internal secrets, and initial API key (idempotent) ---
echo "[5/7] Configuring ${CONFIG_DIR} (profile=${PROFILE})..."
if [[ ! -f "${CONFIG_DIR}/7mi.json" ]]; then
  sudo -u sevenmi /usr/local/bin/7mi init --driver ssh --profile "${PROFILE}" --config "${CONFIG_DIR}/7mi.json"
  python3 - "${CONFIG_DIR}/7mi.json" "${MODELS_DIR}" <<'PY'
import json, sys
path, models_dir = sys.argv[1], sys.argv[2]
with open(path, "r", encoding="utf-8") as f:
    cfg = json.load(f)
cfg["modelsDir"] = models_dir
with open(path, "w", encoding="utf-8") as f:
    json.dump(cfg, f, indent=2)
    f.write("\n")
PY
fi
ensure_docker() {
  if ! command -v docker >/dev/null 2>&1; then
    echo "  Installing Docker from distro packages (${PKG_MGR})..."
    if [[ "${PKG_MGR}" == "apt" ]]; then
      apt-get install -y -qq docker.io docker-compose-v2
    else
      dnf install -y -q docker
    fi
  fi
  if command -v systemctl >/dev/null 2>&1; then
    systemctl enable --now docker
  fi
  if ! docker compose version >/dev/null 2>&1; then
    echo "  Docker Compose v2 plugin missing; installing from GitHub Releases..."
    local arch meta url digest plugin_dir="/usr/local/lib/docker/cli-plugins"
    case "$(uname -m)" in
      x86_64|amd64) arch="x86_64" ;;
      aarch64|arm64) arch="aarch64" ;;
      *) echo "  Unsupported arch for docker-compose plugin: $(uname -m)" >&2; return 1 ;;
    esac
    meta="$(python3 - "${arch}" <<'PY'
import json, sys, urllib.request
arch = sys.argv[1]
target = f"docker-compose-linux-{arch}"
req = urllib.request.Request(
    "https://api.github.com/repos/docker/compose/releases/latest",
    headers={"Accept": "application/vnd.github+json", "User-Agent": "7minuteinference-installer"},
)
with urllib.request.urlopen(req, timeout=30) as resp:
    rel = json.load(resp)
for a in rel.get("assets", []):
    if a.get("name") == target:
        print(a.get("browser_download_url", ""), a.get("digest") or "")
        sys.exit(0)
sys.exit(f"missing asset {target}")
PY
)"
    read -r url digest <<< "${meta}"
    mkdir -p "${plugin_dir}"
    curl -fsSL "${url}" -o "${plugin_dir}/docker-compose"
    verify_github_digest "${plugin_dir}/docker-compose" "${digest}"
    chmod 0755 "${plugin_dir}/docker-compose"
    echo "  Installed Docker Compose v2 plugin."
  fi
}

if [[ -n "${SEARCH_PROVIDER}" && "${SEARCH_PROVIDER}" != "none" ]]; then
  case "${SEARCH_PROVIDER}" in
    searxng|brave)
      python3 - "${CONFIG_DIR}/7mi.json" "${SEARCH_PROVIDER}" <<'PY'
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
      echo "  Enabled tool-approval search provider: ${SEARCH_PROVIDER} (toolApproval=ask)"
      ;;
    *)
      echo "Invalid --search-provider '${SEARCH_PROVIDER}' (valid: searxng, brave, none)" >&2
      exit 1
      ;;
  esac
fi
chown root:sevenmi "${CONFIG_DIR}/7mi.json"
chmod 0640 "${CONFIG_DIR}/7mi.json"

/usr/local/bin/7mi validate --config "${CONFIG_DIR}/7mi.json"
/usr/local/bin/7mi render --config "${CONFIG_DIR}/7mi.json" -o "${CONFIG_DIR}/llama-swap.yaml"
chown root:sevenmi "${CONFIG_DIR}/llama-swap.yaml"
chmod 0640 "${CONFIG_DIR}/llama-swap.yaml"

if [[ ! -f "${CONFIG_DIR}/env" ]]; then
  umask 077
  {
    printf 'LLAMA_SWAP_API_KEY=%s\n' "$(openssl rand -base64 32)"
    printf 'SEVENMI_IP_SALT=%s\n' "$(openssl rand -hex 16)"
  } > "${CONFIG_DIR}/env"
  chown root:sevenmi "${CONFIG_DIR}/env"
  chmod 0640 "${CONFIG_DIR}/env"
  echo "  Created ${CONFIG_DIR}/env with generated internal secrets."
fi

if [[ ! -f "${CONFIG_DIR}/keys.json" ]]; then
  umask 077
  sudo -u sevenmi /usr/local/bin/7mi keys add \
    --keys "${CONFIG_DIR}/keys.json" \
    --label "${KEY_LABEL}" \
    --rate-per-min 60 \
    --tool-approval ask > "${FIRST_KEY_FILE}"
  chown sevenmi:sevenmi "${CONFIG_DIR}/keys.json"
  chmod 0600 "${CONFIG_DIR}/keys.json"
  chmod 0600 "${FIRST_KEY_FILE}"
  echo "  Minted initial API key (saved root-only at ${FIRST_KEY_FILE} — copy and delete after saving!)."
else
  # Keep keys.json strictly 0600 (7mi-gate runs as sevenmi and warns on looser modes).
  chown sevenmi:sevenmi "${CONFIG_DIR}/keys.json"
  chmod 0600 "${CONFIG_DIR}/keys.json"
fi

if [[ "${SEARCH_PROVIDER}" == "brave" ]] && ! grep -q '^SEVENMI_BRAVE_API_KEY=' "${CONFIG_DIR}/env"; then
  echo '# SEVENMI_BRAVE_API_KEY=REPLACE_WITH_YOUR_BRAVE_KEY' >> "${CONFIG_DIR}/env"
  echo "  Added commented SEVENMI_BRAVE_API_KEY placeholder to ${CONFIG_DIR}/env."
fi
if [[ "${SEARCH_PROVIDER}" == "searxng" ]]; then
  ensure_docker
  "${INSTALL_DIR}/scripts/searxng-up.sh" || echo "  WARNING: SearXNG failed to start; run sudo ${INSTALL_DIR}/scripts/searxng-up.sh manually."
fi

# --- 6. Pull models ---
echo "[6/7] Pulling models..."
if [[ "${SKIP_MODELS}" == "1" ]]; then
  echo "  Skipped (--skip-models)."
elif [[ "${ALLOW_UNVERIFIED}" == "1" ]]; then
  sudo -u sevenmi /usr/local/bin/7mi models pull --config "${CONFIG_DIR}/7mi.json" --allow-unverified
else
  sudo -u sevenmi /usr/local/bin/7mi models pull --config "${CONFIG_DIR}/7mi.json"
fi

# --- 7. Install systemd units & optional firewall ---
echo "[7/7] Installing systemd units..."
install -m 0644 "${INSTALL_DIR}/deploy/systemd/llama-swap.service" /etc/systemd/system/llama-swap.service
install -m 0644 "${INSTALL_DIR}/deploy/systemd/7mi-gate.service" /etc/systemd/system/7mi-gate.service
if [[ "${USE_CUDA}" == "1" ]]; then
  # PrivateDevices=true hides /dev/nvidia* from llama-swap and its llama-server/whisper-server children.
  mkdir -p /etc/systemd/system/llama-swap.service.d
  printf '[Service]\nPrivateDevices=false\n' > /etc/systemd/system/llama-swap.service.d/cuda.conf
  echo "  Installed systemd drop-in /etc/systemd/system/llama-swap.service.d/cuda.conf (exposes /dev/nvidia*)."
else
  rm -f /etc/systemd/system/llama-swap.service.d/cuda.conf
fi
systemctl daemon-reload

if [[ "${ENABLE_FIREWALL}" == "1" ]]; then
  echo "  Configuring firewall (${PKG_MGR}) — keeping 8080, 9090, 8888 closed publicly..."
  if [[ "${PKG_MGR}" == "apt" ]]; then
    ufw allow OpenSSH
    if [[ "${PUBLIC_TLS}" == "1" ]]; then
      ufw allow 80/tcp
      ufw allow 443/tcp
    fi
    ufw --force enable
  else
    systemctl enable --now firewalld
    firewall-cmd --permanent --add-service=ssh
    if [[ "${PUBLIC_TLS}" == "1" ]]; then
      firewall-cmd --permanent --add-service=http
      firewall-cmd --permanent --add-service=https
    fi
    firewall-cmd --reload
  fi
fi

if command -v llama-swap >/dev/null 2>&1 && command -v llama-server >/dev/null 2>&1; then
  systemctl enable --now llama-swap 7mi-gate
  echo "  Started llama-swap and 7mi-gate!"
else
  echo "  systemd units installed, waiting for runtime binaries in /usr/local/bin:"
  command -v llama-server >/dev/null 2>&1 || echo "    - missing llama-server (re-run with --build-llama-cpp or install release binary)"
  command -v llama-swap >/dev/null 2>&1 || echo "    - missing llama-swap (install from https://github.com/mostlygeek/llama-swap/releases)"
  echo "  Once installed, run: sudo systemctl enable --now llama-swap 7mi-gate"
fi

echo ""
echo "Done! Next checks:"
echo "  sudo 7mi doctor --config ${CONFIG_DIR}/7mi.json"
if [[ -f "${FIRST_KEY_FILE}" ]]; then
  echo "  sudo cat ${FIRST_KEY_FILE}   # save your token, then: sudo rm -f ${FIRST_KEY_FILE}"
fi
echo "  curl -sS http://127.0.0.1:8080/healthz"
echo "  curl -i  http://127.0.0.1:8080/v1/models   # expect 401 without key"
