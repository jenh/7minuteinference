# 8 GB Apple M1 — Model Selection Guide

Reference notes for choosing local GGUF models on an **8 GB Apple M1** (~68.25 GB/s memory bandwidth, **~5.3 GB Metal GPU memory limit**).

## Recommended Unsloth Dynamic Quants

| Model | Recommended Unsloth Quant | File Size | Best Use Case on 8 GB M1 |
| :--- | :--- | :--- | :--- |
| **Qwen3.5-9B** | `UD-IQ3_XXS` or `UD-Q2_K_XL` | ~3.7–4.3 GB | Maximum reasoning/coding quality (keep context ≤ 16K) |
| **Qwen3.5-4B** | `UD-Q4_K_XL` | ~2.9 GB | Daily driver; handles coding, vision, and 32K context smoothly |
| **Gemma-4-E4B-it** | `UD-IQ3_XXS` or `UD-Q4_K_XL` | ~3.4–4.4 GB | Multimodal tasks, summarization, and natural prose |
| **Qwen3-8B** | `UD-Q3_K_XL` or `UD-IQ3_XXS` | ~3.5–4.1 GB | Strong alternative if you prefer dense 8B over Qwen3.5 |
| **Qwen3.8-27B** | `UD-IQ1_S` (Dynamic v3.0 1-bit) | ~6.5–7.2 GB | Experimental only—fits total RAM, but exceeds the 5.3 GB Metal limit and will swap heavily to SSD |

## Practical Tips for 8 GB M1

- **Prefer `UD-Q4_K_XL` on 4B models** over extreme 1-bit/2-bit quants of 27B+ models. On an M1 (68.25 GB/s memory bandwidth), a 4-bit 4B model feels **4–5× faster** and avoids Metal GPU swap stalls.
- **Enable Flash Attention + Q8_0 KV Cache** in `llama.cpp` or LM Studio so longer conversations stay under the **5.3 GB Metal GPU limit**:
  ```bash
  -fa -ctk q8_0 -ctv q8_0
  ```
  *(Source: [github.com/davide-troiani/moeshift](https://github.com/davide-troiani/moeshift))*
- Remember to keep `llama.cpp` context flags sensible (`--ctx-size 16384` or `32768` depending on model size) and double-check the exact flag syntax supported by your installed `llama-server` version (newer builds take `--flash-attn on` / `-fa on` or `-fa`).
