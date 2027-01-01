# Auto-Run on a 24 GB MacBook (Spouse-Friendly Home Node)

This turns a 24 GB Apple Silicon MacBook into a **$0/mo** inference node for your 8 GB M1 (and optionally trusted friends over Tailscale/WireGuard), while returning all RAM to macOS after **4 minutes idle**.

> **Quickest path:** run **`./build-macos.sh`** (auto-selects `mac-24gb` on ≥ 24 GB RAM; add `--install-launchd` to enable auto-run at login, `--with-voice --allow-unverified` for Whisper + Piper, `--search-provider searxng|brave` for web search). Voice is opt-in by default so the base install stays smaller and strictly SHA-256 verified on `tiny`. You can safely re-run `./build-macos.sh --with-voice --allow-unverified` later—it keeps your existing `7mi.json` and `keys.json` intact. The manual steps below walk through everything it does.

## 1. Install prerequisites (one-time)

- **Go** (`brew install go`)
- **`llama.cpp`** (`brew install llama.cpp` — provides `llama-server`)
- **`llama-swap`** (download the macOS arm64 release binary from [mostlygeek/llama-swap](https://github.com/mostlygeek/llama-swap/releases) and place it at `/opt/homebrew/bin/llama-swap`, or install via your preferred method)
- Optional voice tools: `whisper-server` (`whisper.cpp`) and `piper` (`OHF-Voice/piper1-gpl`)

## 2. Clone/copy this repo & build the Go binaries

```bash
cd /path/to/7minuteinference
go build -o ./bin/7mi ./cmd/7mi
go build -o ./bin/7mi-gate ./cmd/7mi-gate
go build -o ./bin/7mi-piper-shim ./cmd/7mi-piper-shim
```

## 3. Configure `mac-24gb` & pull models

*(Want a different model or custom GGUF? See [profiles.md](profiles.md).)*

```bash
./bin/7mi init --driver local --profile mac-24gb
# mac-24gb artifacts do not have pinned sha256 values yet; record printed hashes to pin them:
./bin/7mi models pull --only chat-14b --allow-unverified   # ~9 GB (add full pull later if you want STT + TTS)
./bin/7mi render -o llama-swap.yaml
./bin/7mi keys add --label my-m1 --rate-per-min 60
```

**Network access from your M1 (choose one):**
- **Recommended — Tailscale / WireGuard:** set `"gateListen"` in `7mi.json` to his MacBook's private VPN IP (e.g. `"100.x.y.z:8080"`)—never expose it directly to the public internet!
- **Home LAN only:** set `"gateListen"` in `7mi.json` to his MacBook's LAN IP (e.g. `"192.168.1.42:8080"`) or keep `"127.0.0.1:8080"` and connect over an SSH tunnel:
  ```bash
  ssh -N -L 8080:127.0.0.1:8080 his-user@his-macbook.local
  ```
- **Never port-forward `8080`, `9090`, or `8888` on your home router.** Keep `9090` (`llama-swap`) and `8888` (SearXNG) strictly on `127.0.0.1` always; only reach `8080` (`7mi-gate`) over Tailscale/WireGuard, an SSH tunnel, or trusted home LAN.

*(Keep `"llamaSwapListen"` strictly on `"127.0.0.1:9090"` — `7mi validate` enforces this!)*

## 4. Check everything before turning on auto-start

```bash
./bin/7mi validate
./bin/7mi doctor
```

## 5. Enable auto-run at login (`launchd`)

1. Generate one shared internal secret and one IP hash salt:
   ```bash
   openssl rand -base64 32   # use for LLAMA_SWAP_API_KEY in BOTH plists
   openssl rand -hex 16      # use for SEVENMI_IP_SALT in gate plist
   ```
2. Create a private log directory and copy the example plists into `~/Library/LaunchAgents/`:
   ```bash
   mkdir -p ~/Library/Logs/7mi && chmod 700 ~/Library/Logs/7mi
   cp deploy/macos/com.sevenmi.llamaswap.plist.example ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
   cp deploy/macos/com.sevenmi.gate.plist.example ~/Library/LaunchAgents/com.sevenmi.gate.plist
   chmod 600 ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist ~/Library/LaunchAgents/com.sevenmi.gate.plist
   ```
3. Edit both files to replace `/ABSOLUTE/PATH/TO/7minuteinference`, `YOUR_USER`, and the `REPLACE_WITH_*` values.
   *(If `llama-swap` lives somewhere other than `/opt/homebrew/bin/llama-swap`, update that path too.)*
4. Load and start both services:
   ```bash
   launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
   launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.gate.plist
   ```
5. Verify from your M1:
   ```bash
   curl -sS http://HIS-HOST:8080/healthz
   curl -sS http://HIS-HOST:8080/v1/models -H "Authorization: Bearer YOUR_7MI_KEY"
   ```

## Courtesy Pause / Resume (give him 100% of his MacBook instantly!)

```bash
# Pause (unloads gate + llama-swap and frees all RAM immediately):
launchctl bootout gui/$(id -u)/com.sevenmi.gate
launchctl bootout gui/$(id -u)/com.sevenmi.llamaswap

# Resume:
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.llamaswap.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.sevenmi.gate.plist
```

## Logs (privacy-safe metadata only)

```bash
tail -f ~/Library/Logs/7mi/7mi-gate.log
```
Only structured JSON metadata (key IDs, masked/hashed IPs, token counts, latencies, rejections, and alerts) is written—no prompts or replies.

> **Tip:** Run `chmod 600 ~/Library/LaunchAgents/com.sevenmi.*.plist` so other local accounts on the Mac can't read `LLAMA_SWAP_API_KEY`.
