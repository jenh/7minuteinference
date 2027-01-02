# Credits & Attributions

Tracking all third-party tools, runtimes, models, and assets used or referenced by **7 Minute Inference**.

## Inference & Routing Stack

- **[llama.cpp](https://github.com/ggml-org/llama.cpp)** — Fast, portable C/C++ LLM inference engine, `llama-server` OpenAI-compatible runtime, and companion `cudart-` CUDA runtime archives for Linux GPU builds.
- **[llama-swap](https://github.com/mostlygeek/llama-swap)** — Lightweight Go proxy for dynamic model loading, TTL unloading, and multi-backend OpenAI-compatible routing.
- **[whisper.cpp](https://github.com/ggml-org/whisper.cpp)** — Portable C/C++ port of OpenAI's Whisper for local Speech-to-Text (`whisper-server`).
- **[Piper](https://github.com/OHF-Voice/piper1-gpl)** *(originally rhasspy/piper)* — Fast, lightweight local neural TTS engine well suited for CPU-only systems.
- **[Kokoro / Kokoro-FastAPI](https://github.com/remsky/Kokoro-FastAPI)** — High-quality open-weight TTS model and OpenAI-compatible FastAPI wrapper for GPU-backed profiles.
- **[Caddy](https://github.com/caddyserver/caddy)** — Automatic-HTTPS reverse proxy used in the optional VPS TLS deployment profile (`deploy/caddy/Caddyfile`).
- **[Distroless (`gcr.io/distroless/static-debian12`)](https://github.com/GoogleContainerTools/distroless)** — Minimal non-root runtime image with CA certificates for `deploy/compose/Dockerfile.gate`.
- **[moeshift](https://github.com/davide-troiani/moeshift)** — Reference notes on Flash Attention + Q8_0 KV cache settings for staying under the 5.3 GB Metal GPU limit on 8 GB M1 Macs (`docs/m1-8gb-models.md`).
- **[Unsloth Dynamic GGUF Quants](https://unsloth.ai/)** — Referenced in `docs/m1-8gb-models.md` for `UD-*` quantization recommendations.
- **[SearXNG](https://github.com/searxng/searxng)** — Self-hosted metasearch engine supported via `internal/tools` (`searchProvider: "searxng"`).
- **[Docker Engine & Docker Compose](https://github.com/docker/compose)** — Optional container runtime and Compose v2 CLI plugin installed by `build-inference.sh` to run the loopback-only SearXNG sidecar.
- **[Brave Search API](https://brave.com/search/api/)** — Optional web search backend supported via `internal/tools` (`searchProvider: "brave"`).

## Inspiration & Lineage

- **[sevenminutevpn / The Seven Minute Server](https://github.com/jenh/sevenminutevpn)** — Original rapid, hardened, self-hosted server concept by Jen Harvey Hugg (`jenh`).

## Build & Engineering Collaborators

- **[Google Antigravity](https://antigravity.google/)** & **Gemini Helium** — Pair-programming partner for architecture, Go implementation, security/privacy hardening, live AWS/AL2023/Ubuntu/L4 debugging, CI workflows, and documentation.

## Security & Privacy Audit

- **Pi coding agent** (`deepseek/deepseek-v4.1-flash` via OpenRouter) — Independent security & privacy audit of the Go CLI/gate, tool-approval flow, key store, model downloader, and deployment bundle ([`SECURITY_AUDIT.md`](SECURITY_AUDIT.md)); follow-up review of the remediation changes ([`SECURITY_FIX_REVIEW.md`](SECURITY_FIX_REVIEW.md)).

## Models & Assets

### `tiny` PoC Profile
- **[Qwen2.5-1.5B-Instruct-GGUF](https://huggingface.co/Qwen/Qwen2.5-1.5B-Instruct-GGUF)** (`qwen2.5-1.5b-instruct-q4_k_m.gguf`, ~986 MB) — Qwen / Alibaba Cloud, quantized GGUF chat & coding smoke-test model.
- **[whisper.cpp `ggml-base.en.bin`](https://huggingface.co/ggerganov/whisper.cpp)** (~142 MB) — OpenAI Whisper base English model converted to GGML format by Georgi Gerganov / `ggml-org`.
- **[Piper `en_US-lessac-medium`](https://huggingface.co/rhasspy/piper-voices)** (`en_US-lessac-medium.onnx` + `.onnx.json`, ~64 MB) — Fast CPU-friendly English voice from `rhasspy/piper-voices`.

### `mac-24gb` & `gpu-24gb` Profiles
- **[Qwen2.5-14B-Instruct-GGUF](https://huggingface.co/bartowski/Qwen2.5-14B-Instruct-GGUF)** (`Qwen2.5-14B-Instruct-Q4_K_M.gguf`, ~8.4 GiB) — Single-file Q4_K_M quantization by `bartowski` (base model by Qwen / Alibaba Cloud). Pairs with `whisper.cpp` `ggml-base.en.bin` and Piper `en_US-lessac-medium` credited above. All model and sidecar files are SHA-256 pinned.

*(Additional `cpu-small` and future upgraded `gpu-24gb` model weights and licenses will be added here as each manifest is pinned.)*
