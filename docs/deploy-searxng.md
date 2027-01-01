# Self-Hosted SearXNG (Private Web Search)

Bound strictly to **`127.0.0.1:8888`** so only `7mi-gate` (after your explicit approval in `ask` mode!) can query it. Free, zero API keys required.

> On Linux, `build-inference.sh` installs Docker + Compose v2 and starts SearXNG automatically by default. Pass `--search-provider brave` or `--search-provider none` if you want a different backend.

## Start SearXNG Manually (macOS or Linux)

```bash
cd /path/to/7minuteinference
./scripts/searxng-up.sh
```

`searxng-up.sh` creates a local `0600` `deploy/searxng/.env` with a random `SEARXNG_SECRET` if one doesn't exist yet. On macOS it also opens Docker Desktop and waits for the daemon if it isn't running.

Or start it directly with Docker Compose:

```bash
cd deploy/searxng
export SEARXNG_SECRET="$(openssl rand -hex 32)"
docker compose up -d
```

## Quick Test

```bash
curl -sS "http://127.0.0.1:8888/search?q=golang+release+notes&format=json" | head -c 400 && echo
```

You should see JSON containing a `"results"` array.

## Use It in the Local Web UI

```bash
go run ./cmd/7mi up --ui
```

Open **`http://127.0.0.1:8080/ui`**, ask something needing web search, inspect the exact outgoing destination and query on the Approval Card, and click **Approve & Send**.

## Stop SearXNG

```bash
cd deploy/searxng
docker compose down
```
