#!/usr/bin/env bash
set -euo pipefail

# Quick end-to-end smoke test for a running 7mi-gate instance.
# Usage:
#   ./scripts/smoke-test.sh <API_KEY> [BASE_URL] [CHAT_MODEL] [TTS_MODEL] [STT_MODEL]
#
# Example (gpu-24gb):
#   ./scripts/smoke-test.sh "$KEY" http://127.0.0.1:8080 chat-14b-gpu tts-piper-gpu stt-base-gpu

KEY="${1:-${SEVENMI_KEY:-}}"
BASE="${2:-http://127.0.0.1:8080}"
CHAT_MODEL="${3:-chat-14b-gpu}"
TTS_MODEL="${4:-tts-piper-gpu}"
STT_MODEL="${5:-stt-base-gpu}"

if [[ -z "${KEY}" ]]; then
  echo "Usage: $0 <API_KEY> [BASE_URL] [CHAT_MODEL] [TTS_MODEL] [STT_MODEL]" >&2
  exit 1
fi

echo "==> 1. GPU status"
if command -v nvidia-smi >/dev/null 2>&1; then
  nvidia-smi --query-gpu=name,memory.used,memory.total,utilization.gpu --format=csv
else
  echo "(no nvidia-smi)"
fi

echo ""
echo "==> 2. Health & auth check"
curl -sS "${BASE}/healthz"
echo ""
echo -n "No-key /v1/models HTTP status: "
curl -sS -o /dev/null -w "%{http_code}\n" "${BASE}/v1/models"

echo ""
echo "==> 3. TTS -> STT round-trip (${TTS_MODEL} -> ${STT_MODEL})"
TMP_WAV="$(mktemp /tmp/7mi-smoke-XXXXXX.wav)"
trap 'rm -f "${TMP_WAV}"' EXIT
curl -sS "${BASE}/v1/audio/speech" \
  -H "Authorization: Bearer ${KEY}" \
  -H "Content-Type: application/json" \
  -d "{\"model\":\"${TTS_MODEL}\",\"input\":\"Seven minute inference is live.\",\"response_format\":\"wav\"}" \
  --output "${TMP_WAV}"
ls -lh "${TMP_WAV}"
curl -sS "${BASE}/v1/audio/transcriptions" \
  -H "Authorization: Bearer ${KEY}" \
  -F "model=${STT_MODEL}" \
  -F "file=@${TMP_WAV}"
echo ""

echo ""
echo "==> 4. web_search approval-gate test (${CHAT_MODEL})"
REQ_JSON="$(cat <<JSON
{
  "model": "${CHAT_MODEL}",
  "messages": [
    {"role": "system", "content": "You have access to web_search. Use it to look up current facts."},
    {"role": "user", "content": "Search the web for the latest Go release version."}
  ],
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "web_search",
        "description": "Search the web",
        "parameters": {
          "type": "object",
          "properties": {"query": {"type": "string"}},
          "required": ["query"]
        }
      }
    }
  ],
  "tool_choice": "auto",
  "max_tokens": 128
}
JSON
)"
curl -sS "${BASE}/v1/chat/completions" \
  -H "Authorization: Bearer ${KEY}" \
  -H "Content-Type: application/json" \
  -d "${REQ_JSON}"
echo ""

echo ""
echo "==> 5. Privacy & activity checks (if running on the server)"
if command -v systemctl >/dev/null 2>&1; then
  sudo journalctl -u 7mi-gate -n 15 --no-pager || true
fi
if [[ -f /run/7mi/last-activity ]]; then
  echo -n "/run/7mi/last-activity: "
  sudo cat /run/7mi/last-activity || true
  echo ""
fi
