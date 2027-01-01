# 24 GB MacBook Home Node (`launchd` Auto-Run)

| | |
| :--- | :--- |
| **What you'll get** | A quiet, spouse-friendly home AI server running `Qwen2.5-14B-Instruct` (Metal GPU), optional Whisper STT + Piper TTS, and SearXNG — releasing RAM back to macOS after **4 minutes idle** |
| **Time** | ~10 min (first-time ~8.4 GB model download) |
| **Rough cost** | **$0/mo** |
| **Safety** | All `mac-24gb` models and sidecar files are **SHA-256 pinned** |

---

## One-Command Setup (Recommended)

```bash
git clone https://github.com/jenh/7minuteinference.git
cd 7minuteinference

# Installs Go, llama.cpp (Homebrew), llama-swap, configures mac-24gb, pulls verified models:
./build-macos.sh --install-launchd

# Optional: add voice (Whisper STT + Piper TTS) and/or SearXNG search:
./build-macos.sh --with-voice --search-provider searxng --install-launchd
```

`build-macos.sh` auto-selects `mac-24gb` on ≥ 24 GB RAM and is safe to re-run later — it keeps your existing `7mi.json` and `keys.json`.

---

## 30-Second Test

```bash
./bin/7mi doctor
KEY="$(./bin/7mi keys add --label my-m1 --rate-per-min 60 | awk '/^[[:space:]]*7mi_/ {print $1}')"
# Restart the gate service so it loads the new key (if using launchd):
launchctl kickstart -k gui/$(id -u)/com.sevenmi.gate

./scripts/smoke-test.sh "$KEY" http://127.0.0.1:8080 chat-14b tts-piper stt-base
```

*(Need `curl` examples, Python snippets, or remote access from another laptop? Jump to **[using-your-server.md](using-your-server.md)**.)*

---

## Network Access from Your Other Devices

Pick one — **never port-forward `8080`, `9090`, or `8888` on your home router!**

- **Recommended — Tailscale / WireGuard:** set `"gateListen"` in `7mi.json` to the MacBook's private VPN IP (e.g. `"100.x.y.z:8080"`) and `"allowInsecurePublic": true`.
- **Home LAN or SSH tunnel:** keep `"gateListen": "127.0.0.1:8080"` and tunnel from your laptop:
  ```bash
  ssh -N -L 8080:127.0.0.1:8080 his-user@his-macbook.local
  ```
- Always keep `"llamaSwapListen"` strictly on `"127.0.0.1:9090"` (`7mi validate` enforces this).

---

## Pause or Resume Instantly (Zero RAM in Seconds!)

```bash
# Pause (unloads gate + llama-swap and frees all RAM immediately):
launchctl bootout gui/$(id -u)/com.sevenmi.gate
launchctl bootout gui/$(id -u)/com.sevenmi.llamaswap

# Resume:
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.gate.plist
```

Privacy-safe metadata logs (no prompts or replies):

```bash
tail -f ~/Library/Logs/7mi/7mi-gate.log
```

---

## Manual Setup (If You Prefer Doing Every Step Yourself)

### 1. Install prerequisites

- **Go:** `brew install go`
- **`llama.cpp`:** `brew install llama.cpp` (provides `llama-server`)
- **`llama-swap`:** download the macOS arm64 binary from [mostlygeek/llama-swap](https://github.com/mostlygeek/llama-swap/releases) and place it at `/opt/homebrew/bin/llama-swap`
- *Optional voice:* `whisper-server` (`whisper.cpp`) and `piper` (`OHF-Voice/piper1-gpl`)

### 2. Build `7mi`, configure `mac-24gb`, pull verified models

```bash
go build -o ./bin/7mi ./cmd/7mi
go build -o ./bin/7mi-gate ./cmd/7mi-gate
go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim

./bin/7mi init --driver local --profile mac-24gb
./bin/7mi models pull --only chat-14b   # ~8.4 GB (drop --only to also pull STT + TTS)
./bin/7mi render -o llama-swap.yaml
./bin/7mi keys add --label my-m1 --rate-per-min 60
./bin/7mi validate && ./bin/7mi doctor
```

### 3. Enable auto-run at login (`launchd`)

```bash
openssl rand -base64 32   # use for LLAMA_SWAP_API_KEY in BOTH plists
openssl rand -hex 16      # use for SEVENMI_IP_SALT in gate plist

mkdir -p ~/Library/Logs/7mi && chmod 700 ~/Library/Logs/7mi
cp deploy/macos/com.sevenmi.llamaswap.plist.example ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
cp deploy/macos/com.sevenmi.gate.plist.example ~/Library/LaunchAgents/com.sevenmi.gate.plist
chmod 600 ~/Library/LaunchAgents/com.sevenmi.*.plist
# Edit both plists to replace paths, YOUR_USER, and REPLACE_WITH_* secrets, then:
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.gate.plist
```

*(Keeping the plists `chmod 600` prevents other local accounts on the Mac from reading `LLAMA_SWAP_API_KEY`.)*
