# Model Profiles & Choosing Your Models

`7mi` ships hardware-sized profiles baked directly into the binary via `//go:embed`. Pass any built-in name (`tiny`, `mac-24gb`) **or** a path to your own `./custom-profile.json` to `7mi init --profile <name-or-path>`.

---

## Built-In Profiles (Available Now)

| Profile | Target Hardware | Model ID | Kind | File | Size | SHA-256 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **`tiny`** | 8 GB laptop or 1–2 GB CPU VPS *(smoke test)* | `chat-tiny` | `llm` | `qwen2.5-1.5b-instruct-q4_k_m.gguf` | ~986 MB | **Pinned** |
| | | `stt-tiny` | `stt` | `ggml-base.en.bin` | ~142 MB | Unpinned* |
| | | `tts-tiny` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~64 MB | Unpinned* |
| **`mac-24gb`** | 24 GB Apple Silicon MacBook *(exclusive swap, 4-min TTL)* | `chat-14b` | `llm` | `Qwen2.5-14B-Instruct-Q4_K_M.gguf` | ~8.99 GB | Unpinned* |
| | | `stt-base` | `stt` | `ggml-base.en.bin` | ~142 MB | Unpinned* |
| | | `tts-piper` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~64 MB | Unpinned* |
| **`gpu-24gb`** | AWS `g6.xlarge` (24 GB L4) or home 24 GB GPU *(CUDA `--n-gpu-layers 99`)* | `chat-14b-gpu` | `llm` | `Qwen2.5-14B-Instruct-Q4_K_M.gguf` | ~8.99 GB | Unpinned* |
| | | `stt-base-gpu` | `stt` | `ggml-base.en.bin` | ~142 MB | Unpinned* |
| | | `tts-piper-gpu` | `tts` | `en_US-lessac-medium.onnx` (+ `.onnx.json`) | ~64 MB | Unpinned* |

\* *Artifacts without a pinned `sha256` require `--allow-unverified` on first `7mi models pull`, which prints the real SHA-256 so you can verify and pin it in your profile.*

Inspect any profile from the CLI:
```bash
./bin/7mi models list --profile tiny
./bin/7mi models list --profile mac-24gb
./bin/7mi models check
```

## Choosing Bigger / Better Models on 8 GB Apple Silicon

See **[m1-8gb-models.md](m1-8gb-models.md)** for Unsloth dynamic quant recommendations (`Qwen3.5-4B` `UD-Q4_K_XL`, `Qwen3.5-9B`, `Gemma-4-E4B-it`, `Qwen3-8B`, experimental `Qwen3.8-27B`) and the `-fa -ctk q8_0 -ctv q8_0` tips for staying under the 5.3 GB Metal GPU limit.

## Planned Profiles (Upcoming)

- **`cpu-small`** — Tuned 1.5B–3B Q4 LLM + `whisper-small` + Piper for 4–8 GB Linux VPSes.
- **`gpu-24gb` upgrades** — Optional Kokoro TTS + `whisper-large-v3-turbo` entries once pinned.

---

## Bring Your Own Model (Custom Profile JSON)

GGUF makes it easy to swap in coding specialists, multimodal models, Unsloth `UD-*` quants, or community abliterated models with **zero code changes**:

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
   ./bin/7mi init --driver local --profile ./my-profile.json --force
   ./bin/7mi models pull --allow-unverified
   ```
3. Copy the printed `sha256` into `my-profile.json` so all future `7mi models pull` and `7mi models check` runs verify integrity strictly.

### Quick Tips
- **Only render trusted profile JSON files:** `cmdTemplate` executes commands via `llama-swap`.
- **Keep `exclusiveSwap: true`** on laptops and single-GPU boxes so switching between LLM, STT, and TTS never runs you out of RAM/VRAM.
- **Keep `ttlSeconds` short (180–300s)** on shared machines (like a spouse's MacBook) so idle models release memory promptly.
- **Remember `--log-disable`** on LLM `cmdTemplate`s (and `7mi render` enforces it automatically in `prod` mode).
- Credit any new model weights you ship or publish in [../credits.md](../credits.md).
