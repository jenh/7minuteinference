# Linux Setup (Ubuntu, Debian, Amazon Linux 2023, CentOS/Rocky)

| | |
| :--- | :--- |
| **What you'll get** | `7mi-gate`, `llama-swap`, `llama-server`, optional voice (`whisper-server` + `piper`), and self-hosted SearXNG running as hardened `systemd` services |
| **Time** | ~5 min (pre-built CPU binaries) · ~10–15 min (first-time voice or CUDA build) |
| **Rough cost** | $5–$12/mo on a CPU VPS · ~$0.40–$0.80/hr on a GPU box while running |
| **Verified live on** | Amazon Linux 2023 (2 GB RAM CPU) & Ubuntu 24.04 (AWS `g6.xlarge`, NVIDIA L4 CUDA) |

---

## One-Command Setup (Recommended)

```bash
git clone https://github.com/jenh/7minuteinference.git
cd 7minuteinference

# Lean CPU server (chat + SearXNG web search + firewall, SHA-256 verified):
sudo ./build-inference.sh --profile tiny --enable-firewall

# With voice (Whisper STT + Piper TTS):
sudo ./build-inference.sh --profile tiny --with-voice --enable-firewall

# NVIDIA GPU server (auto-detects CUDA, installs companion cudart + systemd drop-in):
sudo ./build-inference.sh --profile gpu-24gb --cuda auto --with-voice --enable-firewall
```

**Good to know:**
- **`build-inference.sh` is idempotent** — safe to re-run later (for example, to add `--with-voice`). It keeps your existing `/etc/7mi/7mi.json`, secrets, and `keys.json`.
- **Automatic CUDA handling:** `--cuda auto` detects `nvidia-smi` and `/usr/local/cuda*/bin/nvcc`, pairs upstream `ubuntu-cuda` builds with their matching `cudart-` runtime archive, checks `ldd` (falling back to compiling from source if any lib is missing), and installs `/etc/systemd/system/llama-swap.service.d/cuda.conf` (`PrivateDevices=false`) so `llama-swap` can see `/dev/nvidia*`. CPU hosts keep `PrivateDevices=true`.
- **Isolated `libggml` wrappers:** `/usr/local/bin/llama-server` and `/usr/local/bin/whisper-server` run through lightweight `LD_LIBRARY_PATH` wrappers so different `libggml-*.so` versions in `/opt/llama.cpp` and `/opt/whisper.cpp` never collide.
- **Search options:** SearXNG (free, loopback `127.0.0.1:8888`) is installed by default. Pass `--search-provider brave` or `--search-provider none` to change it.
- **Cloud-init / Lightsail launch script:** use [../launchscript.sh](../launchscript.sh) (POSIX `sh`-safe for Ubuntu user-data); it logs to `/var/log/7mi-launch.log`.
- **Testing an unmerged branch?** Add `--build-from-source` so `build-inference.sh` compiles `7mi`, `7mi-gate`, and `7mi-piper-shim` from your local checkout instead of downloading the latest release binary.

---

## 30-Second Test

```bash
# 1. Check binaries, Docker, config, and SearXNG
sudo 7mi doctor --config /etc/7mi/7mi.json

# 2. Mint an API key (run as sevenmi so ownership stays right!) and reload 7mi-gate
KEY="$(sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json --label smoke-test --tool-approval ask | awk '/^[[:space:]]*7mi_/ {print $1}')"
sudo systemctl restart 7mi-gate

# 3. Run the end-to-end smoke test
./scripts/smoke-test.sh "$KEY" http://127.0.0.1:8080 chat-tiny tts-tiny stt-tiny
```

*(On `gpu-24gb`, pass `chat-14b-gpu tts-piper-gpu stt-base-gpu` as the last three arguments.)*

Want `curl` examples, Python snippets, or remote access for your apps? Jump to **[using-your-server.md](using-your-server.md)**.

---

## Firewall & Ports

`--enable-firewall` configures `ufw` (Debian/Ubuntu) or `firewalld` (AL2023/RHEL/CentOS) to allow SSH and **keep `8080`, `9090`, and `8888` closed publicly**:

| Port | Service | Public HTTPS (Caddy) | VPN / SSH tunnel |
| :--- | :--- | :--- | :--- |
| **`22/tcp`** | SSH | Open (restrict to your IP) | Open or VPN-only |
| **`80/tcp`, `443/tcp`** | Caddy (automatic TLS) | **Open** (`--public-tls`) | Closed |
| **`8080/tcp`** | `7mi-gate` | **Closed** (loopback behind Caddy) | VPN interface or SSH tunnel |
| **`9090/tcp`** | `llama-swap` | **Closed** (always loopback) | **Closed** |
| **`8888/tcp`** | SearXNG | **Closed** (always loopback) | **Closed** |

> **Never expose plaintext HTTP port `8080` to the public internet.** Use an SSH tunnel for quick testing, Tailscale/WireGuard for private sharing, or Caddy (`--public-tls`) for public HTTPS.

---

## How to Pause, Update, or Uninstall

```bash
# Pause (stops inference immediately, keeps models & keys):
sudo systemctl stop llama-swap 7mi-gate

# View privacy-safe metadata logs:
sudo journalctl -u 7mi-gate -n 50 --no-pager

# Remove services and binaries cleanly (double-check before deleting /var/lib/7mi/models!):
sudo systemctl disable --now llama-swap 7mi-gate
sudo rm -f /etc/systemd/system/llama-swap.service /etc/systemd/system/7mi-gate.service
sudo rm -rf /etc/systemd/system/llama-swap.service.d
sudo systemctl daemon-reload
```

---

## Manual Setup (If You Prefer Doing Every Step Yourself)

### 1. Install base packages

- **Debian / Ubuntu (`apt`):**
  ```bash
  sudo apt update && sudo apt install -y curl git ca-certificates tar openssl libssl-dev pkg-config build-essential cmake ufw
  ```
- **AL2023 / CentOS / Rocky (`dnf`):**
  ```bash
  sudo dnf install -y git ca-certificates tar openssl openssl-devel pkgconf-pkg-config gcc gcc-c++ make cmake firewalld
  ```
  *(AL2023 ships `curl-minimal`, which conflicts with the `curl` package — omit `curl` from the `dnf` list.)*

### 2. Create user, directories, and binaries

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin sevenmi
sudo install -d -o sevenmi -g sevenmi -m 0750 /etc/7mi /var/lib/7mi/models

go build -o ./bin/7mi ./cmd/7mi
go build -o ./bin/7mi-gate ./cmd/7mi-gate
go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim
sudo install -m 0755 ./bin/7mi ./bin/7mi-gate ./bin/7mi-piper-shim /usr/local/bin/
```

Install `llama-server`, `llama-swap`, and (if using voice) `whisper-server` + `piper`. Keep `llama.cpp` and `whisper.cpp` libraries isolated (do **not** add both to `/etc/ld.so.conf.d/`).

### 3. Configure, pull verified models, mint key

```bash
sudo -u sevenmi 7mi init --driver ssh --profile tiny --config /etc/7mi/7mi.json
sudo -u sevenmi 7mi validate --config /etc/7mi/7mi.json
sudo -u sevenmi 7mi models pull --config /etc/7mi/7mi.json
sudo -u sevenmi 7mi render --config /etc/7mi/7mi.json -o /etc/7mi/llama-swap.yaml

printf 'LLAMA_SWAP_API_KEY=%s\n' "$(openssl rand -base64 32)" | sudo tee /etc/7mi/env >/dev/null
sudo chown root:sevenmi /etc/7mi/env /etc/7mi/7mi.json /etc/7mi/llama-swap.yaml
sudo chmod 0640 /etc/7mi/env /etc/7mi/7mi.json /etc/7mi/llama-swap.yaml

sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json --label my-laptop --rate-per-min 60 --tool-approval ask
sudo chmod 0600 /etc/7mi/keys.json
```

### 4. Install `systemd` units (plus SELinux / CUDA notes)

```bash
sudo cp deploy/systemd/llama-swap.service deploy/systemd/7mi-gate.service /etc/systemd/system/
# On NVIDIA CUDA hosts only:
sudo mkdir -p /etc/systemd/system/llama-swap.service.d
printf '[Service]\nPrivateDevices=false\n' | sudo tee /etc/systemd/system/llama-swap.service.d/cuda.conf >/dev/null
# On SELinux-enforcing distros (RHEL/Rocky/CentOS):
sudo restorecon -v /usr/local/bin/7mi /usr/local/bin/7mi-gate /usr/local/bin/7mi-piper-shim /usr/local/bin/llama-swap /usr/local/bin/llama-server

sudo systemctl daemon-reload
sudo systemctl enable --now llama-swap 7mi-gate
```

Ready to turn a temporary GPU box into a ~$1–$3/mo wake-on-request AWS setup? Continue to **[deploy-aws.md](deploy-aws.md)**.
