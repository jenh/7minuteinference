# Self-Hosted SearXNG (Option A — Private Web Search)

Bound strictly to **`127.0.0.1:8888`** so only `7mi-gate` (after your explicit approval!) can query it.

## Start SearXNG (checks & starts Docker automatically on macOS!)

```bash
cd /Users/j3n/Projects/7minuteinference
./scripts/searxng-up.sh
```
*(Creates a local `0600` `deploy/searxng/.env` with a generated `SEARXNG_SECRET` if one doesn't exist yet. On macOS it also runs `open -a Docker` and waits for the daemon if Docker Desktop is stopped.)*

Or manually:
```bash
cd /Users/j3n/Projects/7minuteinference/deploy/searxng
export SEARXNG_SECRET="$(openssl rand -hex 32)"
docker compose up -d
```

## Quick JSON smoke test

```bash
curl -sS "http://127.0.0.1:8888/search?q=golang+release+notes&format=json" | head -c 400
```
You should see JSON with a `"results"` array.

## Restart `7mi up --ui`

```bash
cd /Users/j3n/Projects/7minuteinference
go run ./cmd/7mi up --ui
```
Open **`http://127.0.0.1:8080/ui`**, ask something needing web search, inspect the exact outgoing query on the Approval Card, and hit **Approve & Send**!

## Stop SearXNG

```bash
cd /Users/j3n/Projects/7minuteinference/deploy/searxng
docker compose down
```
