# 7 Minute Inference

A self-controlled, cloud-agnostic inference server with easy model switching, voice support (STT + TTS), and friend-safe API key management—built to test on tiny hardware and run for pennies when idle.

Companion CLI: **`7mi`** (written in Go, zero third-party dependencies).
Inspired by [sevenminuteserver](https://github.com/jenh/sevenminutevpn).

## Status

Early build phase—M1 through M4 are in place. See [ARCHITECTURE.md](ARCHITECTURE.md) for the blueprint, hardware profile ladder (including `mac-24gb` and `gpu-24gb`), and privacy/alerting design.

## Roadmap

- [x] **M1:** Go repo scaffold, `7mi.json` config schema (zero-dep stdlib), privacy invariants, `tiny` profile, `llama-swap.yaml` generator, and unit tests
- [x] **M2:** Tiny-hardware PoC tooling — `7mi models pull|check`, `7mi doctor`, and `7mi-piper-shim` (OpenAI `/v1/audio/speech` wrapper with zero prompt/text logging)
- [x] **M3:** `7mi-gate` auth proxy with hashed per-friend API keys (`7mi keys add|list|revoke`), model allowlists, rate/token limits, privacy-first `log/slog` JSON telemetry (masked/hashed IP), and debounced anomaly webhook alerts
- [x] **M4:** Portable deployment bundle — Docker Compose (`Dockerfile.gate`, shared loopback namespace), hardened `systemd` units, privacy-clean Caddy TLS config, `internal/driver` interface, embedded `mac-24gb` profile, and macOS `launchd` auto-run guide
- [x] **M4.5:** Approval-gated tool calling (`ask` / `deny` / `auto`) with exact outbound query preview, pluggable `searxng` + `brave` search backends, structured `references`, `/v1/tools/approvals` API, and `7mi tools pending | approve | deny`
- [x] **M5 (plumbing):** `aws-spot` driver (`internal/driver/aws_spot.go`, `budget.go`), `7mi aws init|status|up|down|budget`, embedded `gpu-24gb` profile, least-privilege IAM policies, `s3-sync.sh`, and `user-data.sh` (live AWS verification pending)
- [ ] **M6:** Companion book / EPUB

## Guides & Documentation (`/docs`)

- **Using your server (`curl`, Python, remote apps like `ats-tts-resume` & `eoat`):** [docs/using-your-server.md](docs/using-your-server.md)
- **24 GB MacBook (auto-run via `launchd`, $0/mo):** [docs/deploy-macos.md](docs/deploy-macos.md)
- **Any Linux VPS (Lightsail / DigitalOcean / Mythic Beasts / Hetzner):** [docs/deploy-vps.md](docs/deploy-vps.md) · [docs/deploy-linux.md](docs/deploy-linux.md)
- **Private web search (SearXNG sidecar):** [docs/deploy-searxng.md](docs/deploy-searxng.md)
- **AWS Spot GPU (`g6.xlarge` + S3 vault, ~$1–$3/mo idle):** [docs/deploy-aws.md](docs/deploy-aws.md)
- **Model profiles & custom GGUFs:** [docs/profiles.md](docs/profiles.md)
- **8 GB M1 model selection notes:** [docs/m1-8gb-models.md](docs/m1-8gb-models.md)

> Machine-applied configs and templates live under `deploy/`; human-facing guides live under `docs/`.

## Hardware & Platform Support

| Platform / Accelerator | Status | Notes |
| :--- | :--- | :--- |
| **Apple Silicon (Metal)** | Supported | Automatic via Homebrew `llama.cpp`; use `./build-macos.sh` |
| **Linux x86_64 (CPU)** | Supported | Pre-built AL2023 & Ubuntu binaries in GitHub Releases (`build-inference.sh`) |
| **Linux x86_64 (NVIDIA CUDA)** | Supported (`--cuda auto`) | Auto-detects `nvidia-smi`; fetches CUDA `llama.cpp` release or compiles `-DGGML_CUDA=ON` (`nvcc` required for source build). Docker users can use `llama-swap:unified-cuda`. |
| **Linux arm64 (CPU)** | Source fallback | Go binaries pre-built; `llama-server`/`whisper-server` compile from source in `/var/tmp` |
| **AMD ROCm / Vulkan / Intel GPU** | Bring-your-own binary | Pre-install `llama-server` on `PATH` (or use `llama-swap:unified-vulkan` container); installer skips overwriting it |

## Walkthrough (Test M1 + M2 Locally)

1. **Run all unit tests:**
   ```bash
   go test -v ./...
   ```
2. **Inspect the embedded `tiny` profile (~1.2 GB total):**
   ```bash
   go run ./cmd/7mi models --profile tiny
   ```
3. **Create and validate a local config (gitignored):**
   ```bash
   go run ./cmd/7mi init
   go run ./cmd/7mi validate
   ```
4. **Preview the generated `llama-swap.yaml`:**
   ```bash
   go run ./cmd/7mi render -o -
   ```
5. **Try breaking the privacy guardrail:** temporarily set `"logPrompts": true` in `7mi.json` and run `go run ./cmd/7mi validate`—`prod` mode refuses to pass. Flip it back to `false` when done.
6. **Check your local runtime binaries & preview model downloads (no files written):**
   ```bash
   go run ./cmd/7mi doctor
   go run ./cmd/7mi models pull --dry-run
   go run ./cmd/7mi models check
   ```
7. **When ready to run live TTS:** build the Piper shim binary:
   ```bash
   go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim
   ```
8. **Run the whole stack with one command (`7mi up`):**
   ```bash
   go run ./cmd/7mi keys add --label my-laptop --rate-per-min 60 --tokens-per-hour 100000
   go run ./cmd/7mi up --ui
   ```
   Open **`http://127.0.0.1:8080/ui`** for the opt-in, loopback-only chat UI with inline `web_search` **Approve / Deny** cards (showing the exact destination and outgoing query) and clickable **References**.

   `7mi up` automatically uses `llama-swap` when installed (or falls back cleanly to `llama-server` with `LLAMA_API_KEY` passed via env and `--log-disable`), runs `7mi-gate` in-process with privacy-first logging, generates an ephemeral internal upstream secret if `LLAMA_SWAP_API_KEY` isn't set, and stops both cleanly on `Ctrl-C`.

   To revoke a key immediately:
   ```bash
   go run ./cmd/7mi keys revoke <key-id>
   ```

## Privacy Rule

In `prod` mode (the default), **no prompt, response, or audio content is ever logged**. Only structured metadata (connection attempts, key IDs, rejection reasons, token/byte counts, latency) is recorded. See [ARCHITECTURE.md](ARCHITECTURE.md#logging-privacy--security-alerts).

## Credits

All upstream projects, runtimes, models, and assets are tracked in [credits.md](credits.md).
