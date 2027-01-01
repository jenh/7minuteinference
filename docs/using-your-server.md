# Using Your Server (Local & Remote Apps)

Once `7mi` is running, it speaks the **standard OpenAI API**. Almost any app that works with OpenAI—`curl`, Python scripts, Open WebUI, **`ats-tts-resume`**, **`epub-ocr-and-translate` (`eoat`)**, or a friend's side project—can plug in by changing just **three values**.

---

## The Only 3 Things an App Needs

| Setting | Example | Notes |
| :--- | :--- | :--- |
| **Base URL** | `http://127.0.0.1:8080/v1` | Always ends in `/v1` for OpenAI SDKs (see [remote options](#3-ways-to-connect-remotely) below) |
| **API Key** | `7mi_a1b2c3d4_...` | Give **every app and friend their own key** so you can revoke one without breaking the others |
| **Model ID** | `chat-14b-gpu` | Confirm what your key can use with `GET /v1/models` |

> **Golden rule for keys:** Never share `LLAMA_SWAP_API_KEY` (that's the private password between `7mi-gate` and `llama-swap`). Always hand out `7mi_...` keys created with `7mi keys add`.

---

## Creating a Key for Each App (and Applying It!)

On Linux (`systemd`), run `keys add` **as the `sevenmi` user** so `keys.json` keeps the right ownership (`0600`), then **restart `7mi-gate`** so it loads the new key:

```bash
# Example: epub-ocr-and-translate (eoat) — chat only, no web search
sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json \
  --label eoat \
  --rate-per-min 30 \
  --tokens-per-hour 200000 \
  --models chat-14b-gpu \
  --tool-approval deny

# Example: ats-tts-resume — chat + text-to-speech, no web search
sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json \
  --label ats-tts-resume \
  --rate-per-min 30 \
  --models chat-14b-gpu,tts-piper-gpu \
  --tool-approval deny

# Required on Linux/systemd so 7mi-gate reloads keys.json:
sudo systemctl restart 7mi-gate
```

*(Save the printed token right away — only its SHA-256 hash is stored on disk, so it cannot be shown again. On macOS or local `7mi up`, just omit `sudo -u sevenmi` and restart `7mi up` / `launchd`.)*

To list or revoke keys anytime:

```bash
sudo -u sevenmi 7mi keys list --keys /etc/7mi/keys.json
sudo -u sevenmi 7mi keys revoke KEY_ID --keys /etc/7mi/keys.json
sudo systemctl restart 7mi-gate
```

---

## 30-Second All-in-One Smoke Test

Instead of pasting six `curl` commands by hand, run [../scripts/smoke-test.sh](../scripts/smoke-test.sh):

```bash
./scripts/smoke-test.sh "$SEVENMI_API_KEY" http://127.0.0.1:8080 chat-14b-gpu tts-piper-gpu stt-base-gpu
```

It checks GPU status (if present), `/healthz`, `401` without a key, TTS → STT round-trip, approval-gated `web_search`, privacy logs, and `/run/7mi/last-activity`.

---

## Copy-Paste `curl` Examples

Set your URL and key once:

```bash
export SEVENMI_URL="http://127.0.0.1:8080"
export SEVENMI_API_KEY="7mi_YOUR_KEY_HERE"
```

### 1. Check if the server is awake (no key needed)

```bash
curl -sS "$SEVENMI_URL/healthz"
# -> {"status":"ok"}
```

### 2. List models your key can access

```bash
curl -sS "$SEVENMI_URL/v1/models" \
  -H "Authorization: Bearer $SEVENMI_API_KEY"
```

### 3. Chat completion (`stream: false`)

```bash
curl -sS "$SEVENMI_URL/v1/chat/completions" \
  -H "Authorization: Bearer $SEVENMI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "chat-14b-gpu",
    "stream": false,
    "messages": [
      {"role": "user", "content": "Explain how HTTPS works in two plain sentences."}
    ]
  }'
```

*(Swap `chat-14b-gpu` for `chat-tiny` on tiny/VPS installs or `chat-14b` on a 24 GB MacBook.)*

> **Note on streaming:** Keys with `toolApproval: "ask"` or `"deny"` reject `"stream": true` so a streamed tool call can never sneak past approval. If a trusted app *needs* streaming and doesn't use tools, give it its own key with `--tool-approval auto` and lock it down with `--models`.

### 4. Text-to-Speech (TTS — Piper)

Saves a WAV file straight to `reply.wav`:

```bash
curl -sS "$SEVENMI_URL/v1/audio/speech" \
  -H "Authorization: Bearer $SEVENMI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "tts-piper-gpu",
    "input": "Hello from my very own private inference server!",
    "response_format": "wav"
  }' \
  --output reply.wav
```

*(Model IDs: `tts-tiny` on `tiny`, `tts-piper` on `mac-24gb`, `tts-piper-gpu` on `gpu-24gb`.)*

### 5. Speech-to-Text (STT — Whisper)

Transcribes an audio file:

```bash
curl -sS "$SEVENMI_URL/v1/audio/transcriptions" \
  -H "Authorization: Bearer $SEVENMI_API_KEY" \
  -F "model=stt-base-gpu" \
  -F "file=@reply.wav"
```

*(Model IDs: `stt-tiny` on `tiny`, `stt-base` on `mac-24gb`, `stt-base-gpu` on `gpu-24gb`.)*

### 6. Web Search with Approval Gate

When `toolApproval` is `"ask"` (the default), a search request **never leaves your server silently**. The response includes an `x_7mi_approvals` item showing the exact destination and outgoing query.

Approve or deny it from your terminal:

```bash
7mi tools pending --url "$SEVENMI_URL"
7mi tools approve apr_PASTE_ID --url "$SEVENMI_URL"   # runs search once & prints References
# or:
7mi tools deny apr_PASTE_ID --url "$SEVENMI_URL"      # sends zero outbound bytes
```

*(Both read your API key from `SEVENMI_API_KEY` automatically, or pass `--token-env MY_VAR`.)*

---

## Plugging In Python Apps (`ats-tts-resume`, `eoat`, etc.)

Because `7mi` matches OpenAI's API, point the standard `openai` Python client at your server:

```python
import os
from openai import OpenAI

client = OpenAI(
    base_url=os.environ["SEVENMI_URL"].rstrip("/") + "/v1",
    api_key=os.environ["SEVENMI_API_KEY"],
)

# Chat / translation / resume tailoring
reply = client.chat.completions.create(
    model="chat-14b-gpu",
    stream=False,
    messages=[{"role": "user", "content": "Translate to Spanish: Good morning!"}],
)
print(reply.choices[0].message.content)

# Text-to-Speech (e.g., ats-tts-resume audio output)
audio = client.audio.speech.create(
    model="tts-piper-gpu",
    input="Your resume summary is ready.",
    response_format="wav",
)
audio.write_to_file("summary.wav")
```

Set those two environment variables in your app (never commit API keys to git!):

```bash
export SEVENMI_URL="https://ai.yourdomain.example"   # or http://127.0.0.1:8080 via SSH tunnel
export SEVENMI_API_KEY="7mi_APP_KEY_HERE"
```

---

## 3 Ways to Connect Remotely

### Option 1: SSH Tunnel (Easiest for testing — zero extra ports!)

Keep `7mi-gate` on `127.0.0.1:8080` and run this from your laptop:

```bash
ssh -N -L 8080:127.0.0.1:8080 ubuntu@YOUR_SERVER_IP
```

Your laptop apps talk to **`http://127.0.0.1:8080/v1`**, encrypted end-to-end over SSH.

### Option 2: Private VPN — Tailscale or WireGuard (Best for you & close friends!)

- Open **zero** public web ports on your server.
- Set `"gateListen": "100.x.y.z:8080"` (your server's Tailscale/WireGuard IP) and `"allowInsecurePublic": true` in `7mi.json` (traffic is already encrypted inside the VPN tunnel).
- Apps on any device in your VPN talk to **`http://100.x.y.z:8080/v1`**.

### Option 3: Public HTTPS with Caddy (Best for hosted apps or friends without VPN!)

- Point a domain (e.g. `ai.yourdomain.example`) at your server's public IP.
- Open only **`80/tcp`** and **`443/tcp`** in your firewall (keep `8080`, `9090`, and `8888` **closed**!).
- Keep `7mi-gate` on `127.0.0.1:8080`, set `"trustedProxies": ["127.0.0.1", "::1"]` in `7mi.json`, and run Caddy with [../deploy/caddy/Caddyfile](../deploy/caddy/Caddyfile) for automatic Let's Encrypt HTTPS.
- Apps talk to **`https://ai.yourdomain.example/v1`**.
