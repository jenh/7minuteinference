# Docker Compose Deployment (Any VPS)

| | |
| :--- | :--- |
| **What you'll get** | `7mi-gate` + `llama-swap` (shared loopback network namespace) + optional Caddy automatic HTTPS |
| **Time** | ~10 min |
| **Rough cost** | $5–$12/mo on Lightsail, DigitalOcean, Mythic Beasts, Hetzner, or any Linux box |

> **Prefer bare-metal `systemd` with one command (and automatic CUDA/voice/SearXNG setup)?** Use **[deploy-linux.md](deploy-linux.md)** instead.

---

## 1. Prepare Config, Models, and First API Key

```bash
git clone https://github.com/jenh/7minuteinference.git
cd 7minuteinference

# Pick a built-in profile (tiny, mac-24gb, gpu-24gb) or a custom ./my-profile.json
go run ./cmd/7mi init --driver ssh --profile tiny

# Edit 7mi.json: set "modelsDir": "/models" before rendering for Docker!
go run ./cmd/7mi render -o llama-swap.yaml

# Pull SHA-256 verified models into ./models
go run ./cmd/7mi models pull --dir ./models

# Mint an API key for yourself (save the printed token — only its hash is stored!)
go run ./cmd/7mi keys add --label my-laptop --rate-per-min 60 --tool-approval ask
```

*(If running Caddy in front of Docker for public HTTPS, keep `gateListen` on `127.0.0.1:8080` and set `"trustedProxies"` in `7mi.json` so `7mi-gate` reads real client IPs from Caddy's `X-Forwarded-For` — usually `["127.0.0.1", "::1"]` on bare metal, or the Docker bridge subnet if Caddy runs in `network_mode: host`.)*

## 2. Create `.env`

```bash
cp deploy/compose/.env.example deploy/compose/.env
chmod 600 deploy/compose/.env
# Edit LLAMA_SWAP_API_KEY (e.g. output of: openssl rand -base64 32)
```

## 3. Start the Stack

```bash
# Loopback / VPN / SSH-tunnel only:
docker compose -f deploy/compose/docker-compose.yml up -d --build

# Public HTTPS with Caddy (requires DNS pointing at this VPS + ports 80/443 open):
docker compose -f deploy/compose/docker-compose.yml --profile tls up -d --build
```

## 4. 30-Second Test

```bash
curl -sS http://127.0.0.1:8080/healthz
curl -sS -o /dev/null -w "%{http_code}\n" http://127.0.0.1:8080/v1/models   # expect 401
./scripts/smoke-test.sh "$SEVENMI_API_KEY" http://127.0.0.1:8080 chat-tiny tts-tiny stt-tiny
```

*(Remember: after adding or revoking keys in `keys.json`, restart the `7mi-gate` container so it reloads the store: `docker compose -f deploy/compose/docker-compose.yml restart 7mi-gate`.)*

For `curl` examples, Python snippets, and connecting apps like `ats-tts-resume` or `eoat`, see **[using-your-server.md](using-your-server.md)**.

## Firewall & Ports

| Port | Service | Public HTTPS (Caddy) | Private VPN (Tailscale / WireGuard) |
| :--- | :--- | :--- | :--- |
| **`22/tcp`** | SSH | Open (restrict to your IP) | Open or VPN-only |
| **`80/tcp`, `443/tcp`** | Caddy (TLS + redirect) | **Open** | Closed |
| **`443/udp`** | Caddy (HTTP/3, optional) | Optional | Closed |
| **`8080/tcp`** | `7mi-gate` | **Closed** (loopback behind Caddy) | VPN interface only |
| **`9090/tcp`** | `llama-swap` | **Closed** (always loopback) | **Closed** (always loopback) |
| **`8888/tcp`** | SearXNG (optional) | **Closed** (always loopback) | **Closed** (always loopback) |

> **Never expose `8080`, `9090`, or `8888` directly to the public internet.**

## Stop or Clean Up

```bash
# Stop containers (keeps models & keys on disk):
docker compose -f deploy/compose/docker-compose.yml down

# Inspect privacy-safe metadata logs:
docker compose -f deploy/compose/docker-compose.yml logs -f 7mi-gate
```

## Security Checklist

- Keep `llama-swap` strictly on `127.0.0.1:9090` (enforced by `7mi validate`).
- Keep `logging.mode: "prod"` and `logging.logPrompts: false` on any shared server.
- Mint a separate `7mi keys add` token for every friend and app so any single key can be revoked cleanly.
- *Pending hardening item:* pin immutable `@sha256:...` container image digests in `deploy/compose/Dockerfile.gate` and `deploy/compose/docker-compose.yml`.
