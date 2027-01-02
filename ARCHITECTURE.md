# 7 Minute Inference — Architecture Blueprint

> **Goal:** A self-controlled, cloud-agnostic inference server you can deploy in minutes, switch models effortlessly (LLM, embeddings, STT, TTS), and share safely with friends—for as cheaply as possible.

Companion CLI: **`7mi`** (Go) · Companion book/EPUB: *planned after the core repo is rock-solid.*

---

## 1. Guiding Principles

1. **Tiny-first, big-papa later:** Every feature must be provable on an 8 GB laptop (or a tiny CPU-only VPS) using sub-1 GB models, then scale seamlessly to a 24 GB GPU box by swapping a single hardware profile.
2. **Cloud-agnostic core, pluggable drivers:** The inference stack and OpenAI-compatible API know nothing about AWS, DigitalOcean, Mythic Beasts, or your closet server. Cloud specifics live solely inside deployment/lifecycle drivers.
3. **Spouse-approved cost hygiene:** Idle should cost pennies (~$1–$3/mo for S3 model storage in Phase 2), and every wake-on-request deployment enforces hard idle shutdown + daily/monthly runtime caps.
4. **Seven Minute Server security ethos:** TLS by default (or private WireGuard/Tailscale mode), hashed per-friend API keys, easy revocation, least privilege, and zero secret sprawl.
5. **Boring, portable binaries:** Go for the CLI and gatekeeper; `llama-swap` as the multi-backend router; standard Docker Compose / systemd packaging.

---

## 2. Two-Layer System Design

```text
Clients (your laptop, apps, friends' apps, Open WebUI, curl)
        │  OpenAI-compatible HTTPS (/v1/chat/completions,
        │  /v1/embeddings, /v1/audio/transcriptions, /v1/audio/speech)
        ▼
┌──────────────────────────────────────────────────────────┐
│  Layer 1b: 7mi-gate (Go Gatekeeper Proxy)                │
│  - Per-friend API keys (hashed, revocable, scoped)       │
│  - Rate limits + daily/monthly usage & runtime caps      │
│  - Idle activity tracker -> triggers sleep/auto-stop     │
│  - Calls Driver.EnsureAwake() when backend is sleeping   │
└──────────────────────────────────────────────────────────┘
        │  loopback / private network
        ▼
┌──────────────────────────────────────────────────────────┐
│  Layer 1a: Portable Inference Core (llama-swap)          │
│  - Dynamic model loading & TTL idle unloading            │
│  - Groups/exclusivity rules to stay inside RAM/VRAM      │
│  - Built-in web UI & streaming logs                      │
│    ├── llama-server   (LLMs, vision, embeddings — GGUF)  │
│    ├── whisper-server (STT via whisper.cpp)              │
│    └── TTS server     (Piper on CPU / Kokoro on GPU)     │
└──────────────────────────────────────────────────────────┘
        ▲
        │  managed by
┌──────────────────────────────────────────────────────────┐
│  Layer 2: Lifecycle Drivers (pluggable Go interface)     │
│  - Phase 1: local     (laptop / Docker / native macOS)   │
│  - Phase 1: ssh       (Lightsail, DO, Mythic Beasts, LAN)│
│  - Phase 2: aws-spot  (S3 vault + 7mi-gate + g6 Spot)    │
│  - Future:  gcp-spot, azure-spot, runpod, etc.           │
└──────────────────────────────────────────────────────────┘
```

### Why `llama-swap` over raw `llama-server` router mode?
Both support dynamic LLM swapping, and `llama-server` router mode has zero extra hops. However, we want **voice/STT and TTS** behind the same `/v1` endpoint, and `llama-swap`:
- Wraps **any** OpenAI-compatible HTTP server (`llama-server`, `whisper-server`, Piper/Kokoro wrappers, or even vLLM later).
- Enforces idle `ttl` unloading and `groups` exclusivity so small RAM/VRAM boxes never OOM.
- Ships official unified container images bundling `llama-server` + `whisper.cpp`.
- Exposes a clean YAML config that `7mi` can generate deterministically from a small profile manifest.

### Logging, Privacy & Security Alerts
*Core rule: if we don't store prompt or response content, it can't be stolen or misused.*

- **Configurable log levels/modes** in `7mi.yaml`:
  - `prod` *(default)*: **strictly no prompt, response, or audio content.** Logs structured JSON metadata only.
  - `debug` *(local dev opt-in)*: allows verbose request diagnostics for troubleshooting (emits a loud warning if enabled on a public/non-loopback bind).
- **What `prod` always logs (in `7mi-gate`):**
  - Every connection attempt: timestamp, request ID, endpoint, requested model, HTTP status, latency, source IP (configurable full / masked / salted-hash).
  - Auth & key events: valid key **ID** (never raw bearer token), rejected attempts (missing, invalid, revoked, rate-limited, quota-exceeded).
  - Usage counters only: prompt tokens, completion tokens, audio seconds/bytes—aggregated per key for quota enforcement and spend tracking.
- **Anomaly & budget alerts** via pluggable webhook/notifier (log + generic webhook / `ntfy` / Slack / Discord):
  - Repeated invalid-key / brute-force spikes.
  - Excessive token or request velocity per key (catches leaked keys and runaway loops early).
  - Budget/runtime threshold alerts (e.g., 50% / 80% / 100% hard cap).
  - Optional: new-IP-for-key notice to help spot key sharing or theft.
### Upstream log hygiene
`llama-server` and `whisper-server` run with prompt/verbose logging disabled in `prod`, bound to loopback so only `7mi-gate` reaches them.

### Tool Calling, Explicit Approval Gate & Web Search References
*Core rule: in `ask` mode, the model can **never** execute a tool or send data off-device without your explicit approval—and for web searches, you see the exact outgoing query first.*

- **Per-key / global tool policy (`toolApproval`):**
  - `ask` *(default for personal/interactive mode)*: intercepts every proposed tool call before execution, holds it pending explicit human approval (`approve` / `deny` / timeout).
  - `deny`: strips/blocks tool execution entirely (handy default for untrusted/minimal friend keys).
  - `auto`: explicit opt-in for trusted automated app keys with an allowlisted tool set.
- **Outbound transparency (especially for `web_search`):**
  - Approval payload shows:
    - `approvalId` and `toolName`
    - `destination` (exact search backend/endpoint that would receive the request)
    - `exactPayload` (literal query string, max results, filters—*exactly* what leaves your machine)
    - `expiresAt` (short TTL; defaults to **deny** if ignored)
  - On `approve`, the tool executes and returns structured results + **`references`** (`[{title, url, snippet, fetchedAt}]`) appended transparently for the user and model.
  - On `deny` or timeout, **zero outbound bytes** are sent and the model receives a clean `tool_declined` result.
- **Privacy in `prod` logs:** logs only `toolName`, `approvalId`, `decision` (`approved`/`denied`/`expired`), `refCount`, `durationMs`, and `keyId`—**never** the search query text, fetched page content, or prompt text.
- **Pluggable search backends (for our next build):** `searxng` (self-hosted!), `brave`, or custom HTTP endpoint—same approval & `references` contract regardless of backend.

---

## 3. Hardware Profiles (Same Stack, Different Presets)

| Profile | Target Hardware | Example LLM | STT (`whisper.cpp`) | TTS | Typical Idle / Run Cost |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`tiny`** *(PoC)* | 8 GB laptop (M1, etc.) or 1–2 GB CPU VPS | Small 0.5B–1.5B Q4 GGUF | `tiny` / `base` | Piper (CPU) | $0 local / ~$5–$12/mo VPS |
| **`mac-24gb`** | 24 GB Apple Silicon MacBook over LAN / VPN (exclusive swap + 4 min idle TTL) | `Qwen2.5-14B-Instruct-Q4_K_M` (~9 GB) | `base.en` | Piper (CPU) | $0/mo (idle TTL frees RAM) |
| **`cpu-small`** | 4–8 GB VPS (Lightsail, DO, Mythic Beasts) | 1.5B–3B Q4 GGUF | `small` | Piper (CPU) | ~$12–$40/mo flat |
| **`gpu-24gb`** | AWS `g6.xlarge` (L4 24 GB) or home GPU | `Qwen2.5-14B-Instruct-Q4_K_M` (~8.4 GB, `--n-gpu-layers 99`) | `base.en` (CUDA) | Piper (CPU) | ~$1–$3/mo S3 idle + ~$0.62–$0.68/hr Spot while awake |

*(Exact pinned model IDs, checksums, and download URLs live in embedded manifests under `internal/profile/profiles/` and are credited in `credits.md`. Optional future idea: an explicit opt-in external API route in `7mi-gate` for rare frontier-size requests—never a silent fallback—so private prompts never leave your box unintentionally.)*

### Configuration Format Note (M1)
`7mi` uses standard-library JSON (`7mi.json`) for operator config so the Go CLI has **zero third-party dependencies**, while emitting clean, human-readable `llama-swap.yaml` via `7mi render`.

---

## 4. Phase 2: Cloud-Agnostic Wake-on-Request (`aws-spot` & Future Clouds)

Designed for **simplest ops, fewest extra accounts, and max cloud portability** (no Lambda, DynamoDB, API Gateway, or third-party VPN SaaS required):

- **Model Vault:** Private object storage in the same region (Amazon S3 Standard, `~$0.023/GB-mo`). 50–100 GB of models costs **~$1.15–$2.30/mo** sitting idle, with **$0 S3 → EC2 egress** in the same region.
- **Gatekeeper (`7mi-gate` + `Orchestrator`):** One tiny always-on box (e.g., $3.50–$5/mo Lightsail/VPS or free-tier `e2-micro`) running Caddy (static IP + HTTPS once) + `7mi-gate --aws-spot-config ... --worker-endpoint ...` + plain WireGuard. Owns `keys.json`, `budget.json`, privacy logs, and search approvals locally.
  - Unauthenticated/invalid requests can **never** wake a worker.
  - Authorized requests while stopped trigger a **single-flight `driver.Up()`** and return `503` + `Retry-After: 30` (`worker_waking`).
  - Once `idleStopMinutes` passes with **zero in-flight requests**, `StartIdleLoop` calls `driver.Down()`.
- **Compute:** Ephemeral **`g6.xlarge` Spot** (`spotFallbackOnDemand: false` by default). Pulls models from S3, joins WireGuard outbound (zero public ports needed on the worker!), serves `llama-swap`, and keeps `7mi-idle-reap.timer` (IMDSv2) as a dead-man's switch in case the gatekeeper goes down.
- **Safety Net:** Hard daily/monthly max awake-hours cap enforced before any wake call (`429 budget_exceeded` when capped), so a runaway script can never blow the budget.
- **Portability:** Moving AWS → GCP → Azure means implementing one new Go file for the 3-method `internal/driver.Driver` interface (`Status`, `Up`, `Down`).

*(Solo / batch users who don't need an always-on endpoint can skip the gatekeeper box completely and just run `7mi aws up` → SSH tunnel → `7mi aws down`.)*

---

## 5. Planned Go CLI (`7mi`)

```text
7mi init                          # Generate 7mi.json (driver, profile, privacy & budget defaults)
7mi validate                      # Validate 7mi.json + profile (enforces privacy invariants)
7mi render [-o llama-swap.yaml]   # Compile 7mi.json -> deterministic llama-swap.yaml
7mi doctor                        # Check local runtime binaries (llama-server, whisper-server, llama-swap, piper)
7mi models [list|check|pull]      # Inspect, verify disk state & download profile models with SHA-256
7mi keys add|revoke|list          # Manage hashed per-friend API keys & quotas (M3)
7mi up | down | status            # Start, stop, and inspect active model/state (M2/M4/M5)
7mi test                          # Smoke-test /v1/models, chat, STT, and TTS endpoints (M2)
```

---

## 6. Repository Layout

```text
7minuteinference/
├── cmd/
│   ├── 7mi/              # Operator CLI
│   ├── 7mi-piper-shim/   # Tiny OpenAI /v1/audio/speech wrapper around Piper CLI (no text logged)
│   └── 7mi-gate/         # Lightweight auth, rate-limit & wake/sleep proxy (M3)
├── internal/
│   ├── config/           # 7mi.json schema, validation, privacy invariants, defaults
│   ├── profile/          # Embedded SHA-256-pinned manifests (tiny, mac-24gb, gpu-24gb)
│   ├── models/           # Streaming HTTPS model downloader with atomic rename & SHA-256 verification
│   ├── llamaswap/        # Deterministic llama-swap.yaml generator
│   ├── keys/             # Hashed API key store, scopes, revocation
│   ├── tools/            # Approval-gated web_search (searxng / brave) & references
│   ├── gate/             # Auth proxy, privacy logging, alerts, activity stamp & cloud-agnostic Orchestrator
│   └── driver/           # Lifecycle driver interface + local / ssh / aws-spot + budget guard
├── deploy/
│   ├── compose/          # Portable Docker Compose templates (cpu & gpu)
│   └── systemd/          # Bare-metal / VPS systemd units
├── ARCHITECTURE.md
├── README.md
└── credits.md
```

---

## 7. Build Milestones

1. **M1 — Go Scaffold & Config Compiler:** `go.mod`, `7mi.yaml` schema, `profiles/tiny.yaml`, `internal/llamaswap` generator, `7mi init` and `7mi render`, unit tests.
2. **M2 — Tiny Local PoC:** Pull tiny LLM + `whisper-base` + Piper TTS, bring up `llama-swap` locally on 8 GB M1 (or Docker/native), verify chat + STT + TTS with `7mi test`.
3. **M3 — `7mi-gate` & Friend Keys:** Add hashed per-friend key management (`7mi keys`), rate limiting, request logging (no prompt content by default for privacy!), and idle activity tracking.
4. **M4 — Portable VPS Driver (`ssh`):** Deploy the exact same stack cleanly to a tiny Linux VPS (Lightsail / DO / Mythic Beasts) with Caddy TLS and systemd/Docker Compose.
5. **M5 — `aws-spot` Wake-on-Request Driver:** S3 model sync, cloud-agnostic `7mi-gate` wake/idle `Orchestrator` (single-flight `Up()`, `503 Retry-After: 30`, in-flight-safe `Down()`), Spot `g6.xlarge` worker, idle self-termination fallback, and hard budget caps.
6. **M6 — The Book (EPUB):** Write the companion guide once the repo and CLI are battle-tested.
