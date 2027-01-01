# Using Your Server (Local & Remote Apps)

Once `7mi` is running, it speaks the **standard OpenAI API**. That means almost any app that can talk to OpenAI—`curl`, Python scripts, Open WebUI, **`ats-tts-resume`**, **`epub-ocr-and-translate` (`eoat`)**, or your friends' side projects—can plug right in by changing just **three values**.

---

## The Only 3 Things an App Needs

| Setting | Example | Notes |
| :--- | :--- | :--- |
| **Base URL** | `http://127.0.0.1:8080/v1` | Always ends in `/v1` for OpenAI SDKs (see remote options below!) |
| **API Key** | `7mi_a1b2c3d4_...` | Give **every app and friend their own key** so you can revoke one without breaking the others |
| **Model ID** | `chat-14b-gpu` | Check which models your key can use via `GET /v1/models` |

> **Golden rule for keys:** Never share `LLAMA_SWAP_API_KEY` (that's the private internal password between `7mi-gate` and `llama-swap`). Always hand out `7mi_...` keys created with `7mi keys add`.

---

## Minting a Key for Each App (Least Privilege!)

You can restrict each key to only the models and rate limits that app actually needs:

```bash
# Example: key for epub-ocr-and-translate (eoat) — chat only, no web search tools
sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json \
  --label eoat \
  --rate-per-min 30 \
  --tokens-per-hour 200000 \
  --models chat-14b-gpu \
  --tool-approval deny

# Example: key for ats-tts-resume — chat + text-to-speech, no web search tools
sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json \
  --label ats-tts-resume \
  --rate-per-min 30 \
  --models chat-14b-gpu,tts-piper-gpu \
  --tool-approval deny
```

*(Save the printed token immediately—only its SHA-256 hash is stored on disk!)*

To list or revoke keys anytime:
```bash
sudo -u sevenmi 7mi keys list --keys /etc/7mi/keys.json
sudo -u sevenmi 7mi keys revoke KEY_ID --keys /etc/7mi/keys.json
```

---

## Copy-Paste `curl` Examples

Set your server URL and key once in your terminal so you don't repeat them:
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

> **Note on streaming:** For safety, keys with `toolApproval: "ask"` or `"deny"` reject `"stream": true` so a streamed tool call can never sneak past approval. If a trusted app *needs* streaming and doesn't use tools, issue it a dedicated key with `--tool-approval auto` (and restrict its `--models`!).

### 4. Text-to-Speech (TTS — Piper)
Saves a real WAV audio file straight to `reply.wav`:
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
*(Use `tts-tiny` on `tiny`, `tts-piper` on `mac-24gb`, or `tts-piper-gpu` on `gpu-24gb`.)*

### 5. Speech-to-Text (STT — Whisper)
Transcribes an audio file (`.wav`, `.mp3`, etc.):
```bash
curl -sS "$SEVENMI_URL/v1/audio/transcriptions" \
  -H "Authorization: Bearer $SEVENMI_API_KEY" \
  -F "model=stt-base-gpu" \
  -F "file=@reply.wav"
```
*(Use `stt-tiny` on `tiny`, `stt-base` on `mac-24gb`, or `stt-base-gpu` on `gpu-24gb`.)*

### 6. Web Search with Approval Gate (Never Sends Silently!)
```bash
# Ask the model to search (nothing leaves your server yet!)
curl -sS "$SEVENMI_URL/v1/chat/completions" \
  -H "Authorization: Bearer $SEVENMI_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "chat-14b-gpu",
    "stream": false,
    "tools": [{
      "type": "function",
      "function": {
        "name": "web_search",
        "description": "Search the web for current information",
        "parameters": {
          "type": "object",
          "properties": {"query": {"type": "string"}},
          "required": ["query"]
        }
      }
    }],
    "messages": [
      {"role": "system", "content": "You have access to web_search. Use it when asked to search the web."},
      {"role": "user", "content": "Search the web for the latest Go release notes."}
    ]
  }'
```
Then inspect the exact outgoing destination and query before approving or denying:
```bash
7mi tools pending --url "$SEVENMI_URL"
7mi tools approve apr_PASTE_ID --url "$SEVENMI_URL"   # runs search once & prints References
# or:
7mi tools deny apr_PASTE_ID --url "$SEVENMI_URL"      # sends zero outbound bytes
```

---

## Plugging In Python Apps (`ats-tts-resume`, `eoat`, etc.)

Because `7mi` matches OpenAI's API, Python apps just point the standard `openai` client at your server:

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

Set those two env vars in your app (never commit keys!):
```bash
export SEVENMI_URL="https://ai.yourdomain.example"   # or your Tailscale/tunnel URL
export SEVENMI_API_KEY="7mi_APP_KEY_HERE"
```

---

## 3 Ways to Connect Remotely (Pick What Fits You)

### Option 1: SSH Tunnel (Easiest for testing — zero extra ports!)
Keep `7mi-gate` on `127.0.0.1:8080` and run this from your laptop:
```bash
ssh -N -L 8080:127.0.0.1:8080 ubuntu@YOUR_SERVER_IP
```
Now your laptop apps just talk to **`http://127.0.0.1:8080/v1`** securely over SSH!

### Option 2: Private VPN — Tailscale or WireGuard (Best for you, family & close friends!)
- Open **zero** public web ports on your server.
- Set `"gateListen": "100.x.y.z:8080"` (your server's Tailscale/WireGuard IP) and `"allowInsecurePublic": true` in `7mi.json` (traffic is already encrypted inside the VPN tunnel!).
- Apps on any device in your VPN talk to **`http://100.x.y.z:8080/v1`**.

### Option 3: Public HTTPS with Caddy (Best for hosted web apps or friends without VPN!)
- Point a domain (e.g. `ai.yourdomain.example`) at your server's public IP.
- Open only **`80/tcp`** and **`443/tcp`** in your firewall (keep `8080`, `9090`, and `8888` **closed**!).
- Keep `7mi-gate` on `127.0.0.1:8080`, set `"trustedProxies": ["127.0.0.1", "::1"]` in `7mi.json`, and run Caddy with [../deploy/caddy/Caddyfile](../deploy/caddy/Caddyfile) for automatic Let's Encrypt HTTPS.
- Apps talk to **`https://ai.yourdomain.example/v1`**!
