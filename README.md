# 7 Minute Inference

Run your own private AI server—chat, speech-to-text, text-to-speech, and approval-gated web search—behind **one standard OpenAI-compatible API**, with zero prompt logging and friend-safe API keys.

Inspired by [sevenminuteserver](https://github.com/jenh/sevenminutevpn). Companion CLI: **`7mi`** (pure Go standard library, zero third-party dependencies).

## Pick Your Setup

| You have… | Guide | Rough time | Typical idle cost |
| :--- | :--- | :--- | :--- |
| **A 24 GB MacBook** (home node) | [docs/deploy-macos.md](docs/deploy-macos.md) | ~10 min | **$0/mo** |
| **Any Linux server or VPS** (CPU or NVIDIA GPU) | [docs/deploy-linux.md](docs/deploy-linux.md) | ~5–10 min | $5–$12/mo (VPS) |
| **Docker on a VPS** (Compose + optional Caddy HTTPS) | [docs/deploy-vps.md](docs/deploy-vps.md) | ~10 min | $5–$12/mo (VPS) |
| **AWS GPU on demand** (`g6.xlarge`, 24 GB NVIDIA L4) | [docs/deploy-aws.md](docs/deploy-aws.md) | ~15 min | **~$1–$3/mo** (S3 only when off) |
| **Just want to try it locally on your laptop** | [Try it locally](#try-it-locally) below | ~3 min | **$0/mo** |

Once your server is running, jump straight to **[docs/using-your-server.md](docs/using-your-server.md)** for copy-paste `curl` examples, Python snippets, and connecting apps like `ats-tts-resume` and `eoat`.

## What You Get

- **One OpenAI-compatible endpoint (`/v1`)** powered by `llama-swap`, so chat (`llama-server`), speech-to-text (`whisper-server`), and text-to-speech (`piper` via `7mi-piper-shim`) share memory safely and unload when idle.
- **Privacy by default (`prod` mode):** zero prompt, response, audio, search query, or raw API key logging. Only structured metadata (key ID, masked/hashed IP, token counts, latency) is recorded.
- **Friend-safe API keys:** every person or app gets its own `7mi_...` token with optional model allowlists, rate limits, hourly token caps, and one-command revocation.
- **Approval-gated web search:** with `toolApproval: "ask"` (default), nothing leaves your server until you inspect the exact destination and outgoing query and approve it. Ships with self-hosted **SearXNG** (free) and optional **Brave Search**.
- **SHA-256 verified models:** every model and extra file across all three built-in profiles (`tiny`, `mac-24gb`, `gpu-24gb`) is checksum-pinned.

## Try It Locally

```bash
# 1. Create a local config and inspect the tiny profile (~1.2 GB total)
go run ./cmd/7mi init
go run ./cmd/7mi models list --profile tiny

# 2. Download the verified chat model (add --with-voice flows or pull all for STT/TTS)
go run ./cmd/7mi models pull --only chat-tiny

# 3. Mint an API key for yourself (save the printed token!)
go run ./cmd/7mi keys add --label my-laptop --rate-per-min 60 --tokens-per-hour 100000

# 4. Start everything with the opt-in loopback-only chat UI
go run ./cmd/7mi up --ui
```

Open **`http://127.0.0.1:8080/ui`** in your browser. It includes inline **Approve / Deny** cards for `web_search` and clickable **References**. Press `Ctrl-C` to stop everything cleanly.

## All Guides (`/docs`)

- **[Using your server](docs/using-your-server.md)** — `curl`, Python, remote access (SSH tunnel / Tailscale / Caddy), connecting apps
- **[Linux setup (one command or manual)](docs/deploy-linux.md)** — Ubuntu, Debian, Amazon Linux 2023, CentOS/Rocky (CPU & NVIDIA CUDA)
- **[Docker Compose & Caddy HTTPS](docs/deploy-vps.md)** — portable VPS deployment + firewall port table
- **[24 GB MacBook home node](docs/deploy-macos.md)** — `build-macos.sh` + `launchd` auto-start & pause/resume
- **[AWS Spot GPU (`g6.xlarge`)](docs/deploy-aws.md)** — wake-on-request L4 GPU, S3 model storage, budget guard
- **[Private web search (SearXNG)](docs/deploy-searxng.md)** — loopback search sidecar
- **[Model profiles & custom GGUFs](docs/profiles.md)** — built-in profiles + bringing your own models
- **[8 GB Apple Silicon notes](docs/m1-8gb-models.md)** — compact model picks for smaller Macs

> Machine-applied configs and templates live under `deploy/`; human-facing guides live under `docs/`.

## Hardware & Verification Status

| Platform | Status | Verified live |
| :--- | :--- | :--- |
| **Apple Silicon (Metal)** | Supported (`./build-macos.sh`) | 8 GB M1 (`tiny`, `7mi up --ui`, approval UI) |
| **Linux x86_64 CPU** | Supported (`./build-inference.sh`) | Amazon Linux 2023 (2 GB RAM: full 8/8 stack + SearXNG) |
| **Linux x86_64 NVIDIA CUDA** | Supported (`--cuda auto`) | AWS `g6.xlarge` Ubuntu 24.04 (24 GB L4: chat, TTS, CUDA STT, SearXNG, privacy logs) |
| **Linux arm64 CPU** | Source fallback | Go binaries cross-compiled; C++ runtimes build from source |
| **AMD ROCm / Vulkan / Intel GPU** | Bring-your-own `llama-server` | Pre-install on `PATH`; installer leaves it untouched |

## Developer Quick Check & Roadmap

```bash
go test ./...
./scripts/smoke-test.sh "$SEVENMI_API_KEY"
```

- [x] Config schema, privacy guardrails, `llama-swap.yaml` renderer, SHA-256 model downloader
- [x] `7mi-gate` auth proxy, hashed per-key limits, `7mi-piper-shim`, privacy-first logs & alerts
- [x] Approval-gated `web_search` (`searxng` / `brave`), loopback web UI, `7mi tools` CLI
- [x] Portable Docker Compose, hardened `systemd` units, Caddy TLS, macOS `launchd`
- [x] AWS `g6.xlarge` L4 live verification, `aws-spot` driver & budget guard plumbing
- [x] Cloud-agnostic wake-on-request & in-flight-safe idle auto-stop orchestrator in `7mi-gate` (zero Lambda/SaaS)
- [ ] Live AWS Spot launch-template + golden AMI + idle self-reap run (8 Spot vCPUs approved!)
- [ ] Companion book / EPUB

Deep technical architecture lives in [ARCHITECTURE.md](ARCHITECTURE.md). All upstream projects, runtimes, and models are credited in [credits.md](credits.md).
