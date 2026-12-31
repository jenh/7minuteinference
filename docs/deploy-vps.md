# Portable VPS Deployment (M4)

Works identically on **Amazon Lightsail, DigitalOcean, Mythic Beasts, Hetzner**, or any spare Linux box.

*(Prefer a step-by-step **Debian/Ubuntu vs. CentOS/Rocky/AL2023** bare-metal guide + automated `build-inference.sh` + AWS Spot path? See [deploy-linux.md](deploy-linux.md).)*

## Option A — Docker Compose (Fastest)

1. **Prepare config and models** (run on the VPS):
   ```bash
   # Pick a built-in profile (`tiny`, `mac-24gb`) or your own `./my-profile.json`.
   # See profiles.md for exact models, RAM requirements, and custom GGUFs.
   go run ./cmd/7mi init --driver ssh --profile tiny
   # Edit 7mi.json: set "modelsDir": "/models" before rendering for Docker!
   go run ./cmd/7mi render -o llama-swap.yaml
   # chat-tiny has a pinned sha256; pass --allow-unverified only for artifacts without a pinned hash yet:
   go run ./cmd/7mi models pull --dir ./models --allow-unverified
   go run ./cmd/7mi keys add --label my-laptop --rate-per-min 60
   ```
   *(For private-network-only access via Tailscale/WireGuard, leave `gateListen` on `127.0.0.1:8080` or bind your VPN interface IP. For public HTTPS with Caddy, keep `gateListen` on `127.0.0.1:8080` and set `"trustedProxies"` in `7mi.json` so `7mi-gate` reads real client IPs from Caddy's `X-Forwarded-For`: use `["127.0.0.1", "::1"]` for bare-metal `systemd`, or include the Docker bridge gateway IP/subnet—check with `docker network inspect <net>`—when Caddy runs in `network_mode: host` in front of a bridged `llama-swap` container.)*

2. **Create `.env`:**
   ```bash
   cp deploy/compose/.env.example deploy/compose/.env
   chmod 600 deploy/compose/.env
   # Edit LLAMA_SWAP_API_KEY (e.g. output of `openssl rand -base64 32`)
   ```

3. **Start the stack:**
   ```bash
   # Loopback / VPN-only:
   docker compose -f deploy/compose/docker-compose.yml up -d --build

   # With automatic HTTPS via Caddy (requires DNS pointing at this VPS + ports 80/443 open):
   docker compose -f deploy/compose/docker-compose.yml --profile tls up -d --build
   ```

4. **Check logs & health:**
   ```bash
   curl -sS http://127.0.0.1:8080/healthz
   docker compose -f deploy/compose/docker-compose.yml logs -f 7mi-gate
   ```

## Option B — Bare-Metal `systemd` (Lowest Overhead)

1. Create a dedicated unprivileged user & directories:
   ```bash
   sudo useradd --system --no-create-home --shell /usr/sbin/nologin sevenmi
   sudo install -d -o sevenmi -g sevenmi -m 0750 /etc/7mi /var/lib/7mi/models
   ```
2. Build and install binaries:
   ```bash
   go build -o ./bin/7mi ./cmd/7mi
   go build -o ./bin/7mi-gate ./cmd/7mi-gate
   go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim
   sudo install -m 0755 ./bin/7mi ./bin/7mi-gate ./bin/7mi-piper-shim /usr/local/bin/
   ```
   Also place `llama-swap`, `llama-server`, and (if using voice) `whisper-server` + `piper` in `/usr/local/bin/`.
3. Place `7mi.json` (with `"modelsDir": "/var/lib/7mi/models"`), rendered `llama-swap.yaml`, `keys.json`, and `env` (`LLAMA_SWAP_API_KEY=...`) in `/etc/7mi/` owned by `root:sevenmi` with mode `0640`.
4. Install and start the units:
   ```bash
   sudo cp deploy/systemd/llama-swap.service deploy/systemd/7mi-gate.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now llama-swap 7mi-gate
   sudo systemctl status llama-swap 7mi-gate
   ```
5. Optionally install Caddy and copy `deploy/caddy/Caddyfile` to `/etc/caddy/Caddyfile` for automatic TLS.

## Firewall & Ports (Hosted Systems)

| Port | Service | Public HTTPS (Caddy) | Private VPN (Tailscale / WireGuard) |
| :--- | :--- | :--- | :--- |
| **`22/tcp`** | SSH | Open (restrict to your IP) | Open or VPN-only |
| **`80/tcp`** | Caddy (ACME TLS + redirect) | **Open** | Closed |
| **`443/tcp`** | Caddy (HTTPS API) | **Open** | Closed |
| **`443/udp`** | Caddy (HTTP/3, optional) | Optional | Closed |
| **`8080/tcp`** | `7mi-gate` | **Closed** (loopback behind Caddy) | VPN interface only |
| **`9090/tcp`** | `llama-swap` / `llama-server` | **Closed** (always loopback) | **Closed** (always loopback) |
| **`8888/tcp`** | SearXNG (optional) | **Closed** (always loopback) | **Closed** (always loopback) |

> **Never expose `8080`, `9090`, or `8888` directly to the public internet.** In public HTTPS mode, only Caddy (`80`/`443`) faces the internet; in VPN mode, nothing for `7mi` faces the internet at all.

## Security Checklist

- Keep `llama-swap` strictly on `127.0.0.1:9090` (enforced by `7mi validate`).
- Firewall port `9090` (and port `8080` if terminating TLS with Caddy).
- Use `7mi keys add` for every friend/app so a leaked key can be revoked individually without touching anyone else.
- Keep `logging.mode: "prod"` and `logging.logPrompts: false` on any shared server.
