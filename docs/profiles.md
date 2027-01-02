# Model Profiles & Choosing Your Models

`7mi` ships hardware-sized profiles baked directly into the binary via `//go:embed`. Pass any built-in name (`tiny`, `mac-24gb`, `gpu-24gb`) **or** a path to your own `./custom-profile.json` to `7mi init --profile <name-or-path>`.

---

## Built-In Profiles

Every model and sidecar file across all three built-in profiles has a **pinned SHA-256 checksum** verified on download and by `7mi models check`.

| Profile | Target Hardware | Model ID | Kind | File | Size | Context / TTL | SHA-256 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **`tiny`** | 8 GB laptop or 1–2 GB CPU VPS *(exclusive swap)* | `chat-tiny` | `llm` | `qwen2.5-1.5b-instruct-q4_k_m.gguf` | ~1.0 GB | `4096` / 5 min | `6a1a2eb6…` *(pinned)* |
| | | `stt-tiny` | `stt` | `ggml-base.en.bin` | ~142 MB | — / 3 min | `a03779c8…` *(pinned)* |
| | | `tts-tiny` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~61 MB | — / 3 min | `5efe09e6…` / `efe19c41…` *(pinned)* |
| **`mac-24gb`** | 24 GB Apple Silicon MacBook *(exclusive swap, Metal)* | `chat-14b` | `llm` | `Qwen2.5-14B-Instruct-Q4_K_M.gguf` | ~8.4 GB | `8192` / 4 min | `e47ad95d…` *(pinned)* |
| | | `stt-base` | `stt` | `ggml-base.en.bin` | ~142 MB | — / 3 min | `a03779c8…` *(pinned)* |
| | | `tts-piper` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~61 MB | — / 3 min | `5efe09e6…` / `efe19c41…` *(pinned)* |
| **`gpu-24gb`** | AWS `g6.xlarge` (24 GB L4) or home 24 GB GPU *(CUDA `--n-gpu-layers 99`)* | `chat-14b-gpu` | `llm` | `Qwen2.5-14B-Instruct-Q4_K_M.gguf` | ~8.4 GB | `16384` / 5 min | `e47ad95d…` *(pinned)* |
| | | `stt-base-gpu` | `stt` | `ggml-base.en.bin` | ~142 MB | — / 3 min | `a03779c8…` *(pinned)* |
| | | `tts-piper-gpu` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~61 MB | — / 3 min | `5efe09e6…` / `efe19c41…` *(pinned)* |

> **Full 64-hex checksums** live right inside [`internal/profile/profiles/`](../internal/profile/profiles/) (`tiny.json`, `mac-24gb.json`, `gpu-24gb.json`).
> **Live L4 benchmark (`gpu-24gb` on AWS `g6.xlarge`):** `1,205 tok/s` prompt processing, `27.2 tok/s` generation, Piper TTS → CUDA Whisper STT round-trip verified.

Inspect or verify any profile from the CLI:

```bash
7mi models list --profile tiny
7mi models list --profile mac-24gb
7mi models list --profile gpu-24gb
7mi models check --config /etc/7mi/7mi.json
```

> **Which model ID should my app use?** Check `GET /v1/models` with your key — it returns the exact IDs your key is allowed to call (for example `chat-tiny`, `chat-14b`, or `chat-14b-gpu`).

## Choosing Models for an 8 GB Mac

See **[m1-8gb-models.md](m1-8gb-models.md)** for Unsloth dynamic quant recommendations (`Qwen3.5-4B` `UD-Q4_K_XL`, `Qwen3.5-9B`, `Gemma-4-E4B-it`, `Qwen3-8B`) and tips for staying comfortably under the 5.3 GB Metal GPU memory limit.

## Planned Profiles

- **`cpu-small`** — tuned 1.5B–3B Q4 LLM + `whisper-small` + Piper for 4–8 GB Linux VPSes.
- **`gpu-24gb` upgrades** — optional Kokoro TTS and `whisper-large-v3-turbo` entries once checksum-pinned.

---

## Bring Your Own Model (Custom Profile JSON)

GGUF makes it easy to swap in coding specialists, multimodal models, or Unsloth `UD-*` quants with **zero code changes**:

1. Create `my-profile.json`:
   ```json
   {
     "name": "my-custom",
     "description": "Custom GGUF profile",
     "minRAMGB": 8,
     "requiresGPU": false,
     "healthCheckTimeoutSeconds": 180,
     "exclusiveSwap": true,
     "models": [
       {
         "id": "my-llm",
         "kind": "llm",
         "description": "Custom model description",
         "filename": "my-model.gguf",
         "sourceURL": "https://huggingface.co/ORG/REPO/resolve/main/my-model.gguf",
         "sha256": "",
         "approxSizeMB": 2900,
         "ttlSeconds": 300,
         "checkEndpoint": "/health",
         "cmdTemplate": "llama-server --port ${PORT} --model {{MODEL_PATH}} --ctx-size 8192 --jinja --log-disable"
       }
     ]
   }
   ```
2. Point `7mi` at it:
   ```bash
   7mi init --driver local --profile ./my-profile.json --force
   7mi models pull --allow-unverified
   ```
3. Copy the printed `sha256` into `my-profile.json` so every future `7mi models pull` and `7mi models check` verifies the file strictly.

### Quick Tips

- **Only use trusted profile JSON files:** `cmdTemplate` defines the command `llama-swap` executes (validated against an executable allowlist with shell metacharacters blocked).
- **Keep `exclusiveSwap: true`** on laptops and single-GPU boxes so switching between chat, STT, and TTS never runs you out of RAM/VRAM.
- **Keep `ttlSeconds` short (180–300s)** on shared machines (like a family MacBook) so idle models release memory quickly.
- **Keep `--log-disable`** on LLM `cmdTemplate`s (`7mi render` enforces it automatically in `prod` mode).
- Credit any new model weights you ship or publish in [../credits.md](../credits.md).
