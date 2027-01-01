# Linux Host Setup (Debian & CentOS / RHEL / AL2023)

This guide covers a bare-metal Linux host using `systemd` (no Docker required unless you want SearXNG). You can either run the automated builder (**`sudo ./build-inference.sh`** or **`launchscript.sh`** user data, mirroring `sevenminutevpn`) or step through manually below. Once this works cleanly, the **AWS Spot transition** at the bottom snapshots the same setup into an AMI/Launch Template.

> **Reminder on honest verification:** Go binaries are cross-compiled for `linux/amd64` and `linux/arm64`, and the `systemd` units are syntax-reviewed, **not yet run live** on Debian/CentOS/EC2. Run through the smoke test at the end of each section.

---

## 1. Install base packages

### Debian / Ubuntu (`apt`)
```bash
sudo apt update
sudo apt install -y curl git ca-certificates tar openssl libssl-dev pkg-config build-essential cmake ufw
# Go (install official tarball from https://go.dev/dl/ if distro Go is older than 1.24+)
go version
```

### CentOS Stream / Rocky / Alma / Amazon Linux 2023 (`dnf`)
```bash
sudo dnf install -y curl git ca-certificates tar openssl openssl-devel pkgconf-pkg-config gcc gcc-c++ make cmake firewalld
# Go (install official tarball from https://go.dev/dl/ if distro Go is older than 1.24+)
go version
```
*(If `dnf` says `curl` conflicts with `curl-minimal` on AL2023, drop `curl` from the install list.)*

---

## 2. Create user, directories, and build `7mi`

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin sevenmi
sudo install -d -o sevenmi -g sevenmi -m 0750 /etc/7mi /var/lib/7mi/models

git clone <your-private-repo-url> ~/7minuteinference
cd ~/7minuteinference

go build -o ./bin/7mi ./cmd/7mi
go build -o ./bin/7mi-gate ./cmd/7mi-gate
go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim
sudo install -m 0755 ./bin/7mi ./bin/7mi-gate ./bin/7mi-piper-shim /usr/local/bin/
```

Also install upstream runtimes into `/usr/local/bin/`:
- **`llama-server`** (`llama.cpp` release binary or compile with `cmake -B build && cmake --build build --config Release -j`; add `-DGGML_CUDA=ON` on NVIDIA GPU boxes!)
- **`llama-swap`** (release binary matching `amd64`/`arm64` from `mostlygeek/llama-swap`)
- *Optional voice:* **`whisper-server`** (`whisper.cpp`) and **`piper`** (`OHF-Voice/piper1-gpl`)

---

## 3. Configure, pull models & mint keys

```bash
cd /etc/7mi
sudo -u sevenmi 7mi init --driver ssh --profile tiny --config /etc/7mi/7mi.json
# Edit /etc/7mi/7mi.json:
#   - set "modelsDir": "/var/lib/7mi/models"
#   - if using Caddy on the same host, set "trustedProxies": ["127.0.0.1", "::1"]
sudo -u sevenmi 7mi validate --config /etc/7mi/7mi.json
sudo -u sevenmi 7mi models pull --config /etc/7mi/7mi.json --only chat-tiny
# (Optional STT/TTS: add --allow-unverified)
sudo -u sevenmi 7mi render --config /etc/7mi/7mi.json -o /etc/7mi/llama-swap.yaml

# Internal upstream secret (friends never see this!)
printf 'LLAMA_SWAP_API_KEY=%s\n' "$(openssl rand -base64 32)" | sudo tee /etc/7mi/env >/dev/null
sudo chown root:sevenmi /etc/7mi/env /etc/7mi/7mi.json /etc/7mi/llama-swap.yaml
sudo chmod 0640 /etc/7mi/env /etc/7mi/7mi.json /etc/7mi/llama-swap.yaml

# Mint a friend/app key (save the printed token once!)
sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json --label my-laptop --rate-per-min 60 --tool-approval ask
sudo chmod 0600 /etc/7mi/keys.json
```

---

## 4. Install & start `systemd` services

```bash
sudo cp ~/7minuteinference/deploy/systemd/llama-swap.service /etc/systemd/system/
sudo cp ~/7minuteinference/deploy/systemd/7mi-gate.service /etc/systemd/system/
```

**CentOS / RHEL / Rocky SELinux note:**
If SELinux is enforcing, relabel the installed binaries so `systemd` can execute them cleanly:
```bash
sudo restorecon -v /usr/local/bin/7mi /usr/local/bin/7mi-gate /usr/local/bin/7mi-piper-shim /usr/local/bin/llama-swap /usr/local/bin/llama-server
```

Enable & start:
```bash
sudo systemctl daemon-reload
sudo systemctl enable --now llama-swap 7mi-gate
sudo systemctl status llama-swap 7mi-gate
sudo journalctl -u 7mi-gate -n 50 --no-pager
```

---

## 5. Firewall (open **only** what you need!)

### Debian / Ubuntu (`ufw`)
```bash
# Always keep 8080, 9090, 8888 CLOSED publicly!
sudo ufw allow OpenSSH
# Public HTTPS with Caddy only:
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw enable
```

### CentOS / Rocky / AL2023 (`firewalld`)
```bash
sudo systemctl enable --now firewalld
sudo firewall-cmd --permanent --add-service=ssh
# Public HTTPS with Caddy only:
sudo firewall-cmd --permanent --add-service=http
sudo firewall-cmd --permanent --add-service=https
sudo firewall-cmd --reload
sudo firewall-cmd --list-all
```
*(If using Tailscale/WireGuard instead of public HTTPS, skip ports 80/443 completely and bind `gateListen` to your VPN IP!)*

---

## 6. Smoke test before moving to AWS Spot

```bash
curl -sS http://127.0.0.1:8080/healthz                      # -> {"status":"ok"}
curl -i  http://127.0.0.1:8080/v1/models                    # -> 401 Unauthorized
curl -sS http://127.0.0.1:8080/v1/models \
  -H "Authorization: Bearer YOUR_7MI_KEY"                   # -> 200 + chat-tiny
```
Check `journalctl -u 7mi-gate` — confirm **zero** prompt text, reply text, or raw bearer tokens appear!

---

## Optional: Enabling Voice (STT + TTS) & Search

Voice (`whisper-server` + `piper-tts`) is **opt-in by default** so the default install stays lean (~400–600 MB smaller, no Python venv) and **100% SHA-256 verified** (`chat-tiny` is pinned; voice artifacts are not pinned yet).

### On initial deploy
```bash
sudo ./build-inference.sh --profile tiny --with-voice --allow-unverified --enable-firewall
```
*(SearXNG web search is enabled by default with `toolApproval=ask`. Pass `--search-provider brave` or `--search-provider none` to change it. NVIDIA GPUs are auto-detected via `--cuda auto` — pass `--cuda on` to require CUDA or `--cuda off` for CPU-only. For AMD/Vulkan/Intel GPUs, install your own `llama-server` into `/usr/local/bin/` first and the installer will keep it untouched.)*

### After the fact (safe on an already-running server!)
`build-inference.sh` is idempotent—it keeps your existing `/etc/7mi/7mi.json`, secrets, and `keys.json`:
```bash
cd /opt/7minuteinference
sudo ./build-inference.sh --profile tiny --with-voice --allow-unverified
sudo systemctl restart llama-swap 7mi-gate
sudo 7mi doctor --config /etc/7mi/7mi.json
```

---

## 7. Graduating to AWS Spot (`g6.xlarge`) after Linux verification passes

Once steps 1–6 pass cleanly on a plain box, moving to ephemeral Spot GPUs in [deploy-aws.md](deploy-aws.md) is super predictable:

1. **Spin up one temporary `g6.xlarge`** (NVIDIA GPU AMI, Ubuntu or AL2023) and repeat steps 1–6 using `--profile gpu-24gb` (with CUDA-enabled `llama-server`).
2. **Test GPU inference** (`nvidia-smi` confirms CUDA layers offloaded, `curl` returns fast replies).
3. **Upload `/var/lib/7mi/models` to same-region S3** using `deploy/aws/s3-sync.sh --apply` ($0 S3→EC2 egress!).
4. **Snapshot the instance as a private AMI** *(without `/etc/7mi/keys.json` or live secrets baked in—fetch/inject them at boot!)* so Spot cold starts take seconds instead of compiling `llama.cpp` every boot.
5. **Create the EC2 Launch Template** with that AMI, the worker IAM role ([../deploy/aws/iam-worker-policy.json](../deploy/aws/iam-worker-policy.json)), strict Security Group (only `22` from your IP + `80`/`443` or VPN), and [../deploy/aws/user-data.sh](../deploy/aws/user-data.sh).
6. **Terminate the temporary setup box** and drive everything with:
   ```bash
   7mi aws init --region us-east-1 --bucket YOUR_BUCKET --launch-template lt-XXXX
   7mi aws up      # checks daily/monthly budget cap first, launches Spot g6.xlarge
   7mi aws status
   7mi aws down    # terminates tagged worker & logs awake hours
   ```
