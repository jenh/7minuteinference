# AWS GPU on Demand (`g6.xlarge`, 24 GB NVIDIA L4)

| | |
| :--- | :--- |
| **What you'll get** | `Qwen2.5-14B-Instruct` on a 24 GB **NVIDIA L4** + CUDA Whisper STT + Piper TTS + SearXNG, guarded by hard daily/monthly awake-hour caps |
| **Measured live speed** | **`1,205 tok/s` prompt** · **`27.2 tok/s` generation** · Piper TTS → CUDA Whisper STT round-trip verified! |
| **Rough cost** | **~$1–$3/mo idle** (S3 model storage only) · **~$0.62–$0.68/hr Spot** or **~$0.80/hr On-Demand** while awake *(check live pricing in your region)* |
| **Verified live on** | AWS `g6.xlarge` (`us-east-1`, Ubuntu 24.04 Deep Learning OSS Nvidia Driver GPU AMI, `80 GB gp3` root volume) |

> **Current status:** Full inference stack (`chat-14b-gpu`, `tts-piper-gpu`, `stt-base-gpu`, SearXNG, approval gate, privacy logs, `/run/7mi/last-activity`) is **verified live on an L4**, all `gpu-24gb` models are **SHA-256 pinned**, **8 Spot vCPUs are approved**, and the **cloud-agnostic wake/idle orchestrator** is built & unit-tested inside `7mi-gate`. Next step: private S3 vault + golden Spot AMI + live `7mi aws up|down` test!

---

## 1. Check Your AWS GPU Quota First (Free!)

AWS accounts often start with **0 vCPUs** for G/VT Spot even if On-Demand is high:

```bash
# Spot G and VT (need >= 4 vCPUs for g6.xlarge; request 8 for headroom)
aws service-quotas get-service-quota --service-code ec2 --quota-code L-3819A6DF --region us-east-1

# On-Demand G and VT
aws service-quotas get-service-quota --service-code ec2 --quota-code L-DB2E81BA --region us-east-1

# Check live g6.xlarge Spot prices
aws ec2 describe-spot-price-history --region us-east-1 \
  --instance-types g6.xlarge --product-descriptions "Linux/UNIX" --max-items 6 \
  --query 'SpotPriceHistory[*].[AvailabilityZone,SpotPrice]' --output table
```

> **Good to know:** `7mi aws` defaults to `spotFallbackOnDemand: false`, so Spot capacity crunches won't silently bump your bill to On-Demand.

---

## 2. Quick One-Off Test Box (Verify Before Snapshotting an AMI)

1. Launch an Ubuntu 24.04 **Deep Learning Base OSS Nvidia Driver GPU AMI** (`g6.xlarge`) with an **`80 GB gp3`** root volume (`DeleteOnTermination=true` — recent Deep Learning AMIs require ≥ 75 GB!). Lock SSH port `22` to your IP only; keep `8080`, `9090`, and `8888` closed.
2. Run the one-command installer on the box:
   ```bash
   git clone https://github.com/jenh/7minuteinference.git
   cd 7minuteinference
   sudo ./build-inference.sh --profile gpu-24gb --cuda auto --with-voice --enable-firewall
   ```
   `build-inference.sh` automatically detects `/usr/local/cuda*/bin/nvcc`, pairs upstream `ubuntu-cuda` binaries with their companion `cudart-` archive, isolates `llama.cpp` and `whisper.cpp` `libggml-*.so` wrappers, and installs the `PrivateDevices=false` drop-in for `llama-swap.service`.
3. Verify everything in 30 seconds:
   ```bash
   sudo 7mi doctor --config /etc/7mi/7mi.json
   KEY="$(sudo -u sevenmi 7mi keys add --keys /etc/7mi/keys.json --label l4-test --tool-approval ask | awk '/^[[:space:]]*7mi_/ {print $1}')"
   sudo systemctl restart 7mi-gate
   ./scripts/smoke-test.sh "$KEY" http://127.0.0.1:8080 chat-14b-gpu tts-piper-gpu stt-base-gpu
   ```
4. Connect from your Mac over an SSH tunnel (see **[using-your-server.md](using-your-server.md)**) — zero extra firewall ports!

---

## 3. Turning It Into a Wake-on-Request Spot Setup (`7mi aws`)

### One-time AWS resources
1. **Private S3 bucket** in the same region as your worker (same-region S3 → EC2 is **$0 egress**). Enable Block Public Access + default SSE-S3 encryption.
2. **Worker IAM role** using [../deploy/aws/iam-worker-policy.json](../deploy/aws/iam-worker-policy.json) (read-only on your model prefix, `ssm:GetParameter` scoped to `parameter/7mi/*`, and `ec2:TerminateInstances` scoped strictly to `ec2:ResourceTag/7mi-role=worker`).
3. **Gatekeeper / CLI IAM policy** using [../deploy/aws/iam-gatekeeper-policy.json](../deploy/aws/iam-gatekeeper-policy.json).
4. **Golden private AMI** *(recommended!)* — clean out `/etc/7mi/keys.json` and `/etc/7mi/env` first (store secrets in SSM Parameter Store as `SecureString` under `/7mi/*`, never baked into an AMI!), then snapshot the working instance so Spot cold starts boot in ~45 seconds instead of compiling.
5. **EC2 Launch Template** using that AMI, the worker IAM role, your tight Security Group, and [../deploy/aws/user-data.sh](../deploy/aws/user-data.sh).

### Sync models to S3 (dry-run first!)

```bash
./deploy/aws/s3-sync.sh --bucket YOUR_BUCKET --prefix 7mi/models
./deploy/aws/s3-sync.sh --bucket YOUR_BUCKET --prefix 7mi/models --apply
```

### Drive the lifecycle

```bash
7mi aws init --region us-east-1 --bucket YOUR_BUCKET --launch-template lt-0123456789abcdef0
7mi aws budget   # syncs against live EC2 state & enforces daily/monthly hour caps
7mi aws up       # refuses to launch if over budget; starts Spot g6.xlarge
7mi aws status   # instance ID, state, IP
7mi aws down     # terminates tagged worker & logs awake hours
```

---

## 4. Clean Teardown (Don't Forget!)

For any temporary test box:

```bash
aws ec2 terminate-instances --region us-east-1 --instance-ids "$INSTANCE_ID"
aws ec2 wait instance-terminated --region us-east-1 --instance-ids "$INSTANCE_ID"
aws ec2 delete-security-group --region us-east-1 --group-id "$SG_ID"
```

And for `7mi aws` workers, confirm:

```bash
7mi aws status
# -> state=stopped (no active 7mi-role=worker)
```

---

## Built-In Wake/Idle Orchestration (No Lambda, No Extra Accounts!)

`7mi-gate` now includes a pure-Go, **cloud-agnostic** wake-on-request and idle auto-stop orchestrator (`internal/gate/orchestrator.go`) so you don't need Lambda, API Gateway, DynamoDB, or Tailscale:

- **Mode A — Always-on tiny gatekeeper + WireGuard *(best for apps & friends)*:**
  Run `7mi-gate` + Caddy on one tiny VPS ($3.50–$5/mo Lightsail or free-tier GCP `e2-micro`) with a static IP and domain. Have ephemeral GPU workers dial out over plain WireGuard, and start `7mi-gate` with:
  ```bash
  7mi-gate --config /etc/7mi/7mi.json \
    --keys /etc/7mi/keys.json \
    --aws-spot-config /etc/7mi/aws-spot.json \
    --worker-endpoint http://10.8.0.2:9090
  ```
  - **Auth-gated wake:** bad/missing keys can **never** wake a GPU.
  - **Single-flight `Up()`:** concurrent requests trigger only one launch and get **`503` + `Retry-After: 30`** (`worker_waking`) while booting.
  - **Hard budget cap:** returns **`429 budget_exceeded`** with cooldown when daily/monthly awake hours hit their cap.
  - **Safe idle stop:** stops the worker after `idleStopMinutes` with **zero in-flight requests** (`inFlight == 0`).
  - **Cloud portability:** moving AWS → GCP → Azure only swaps the `internal/driver.Driver` implementation (`Status`, `Up`, `Down`).

- **Mode B — Solo / batch *(zero always-on box, ~$1–$3/mo idle)*:**
  Run `7mi aws up` → SSH tunnel → work → `7mi aws down`. The worker's `7mi-idle-reap.timer` acts as a dead-man's switch automatically if you forget!

## Built-In Guardrails

- **Idle self-termination (safety belt):** `7mi-gate` writes `/run/7mi/last-activity` at boot and every 30s (`deploy/systemd/7mi-gate.service`), and [../deploy/aws/user-data.sh](../deploy/aws/user-data.sh) installs `7mi-idle-reap.timer` (IMDSv2) to terminate the worker automatically after `IDLE_STOP_MINUTES`.
- **Budget reconciliation:** `7mi aws budget` checks live EC2 state and closes stale local sessions if AWS reclaimed Spot or the instance self-terminated.
- **No baked secrets:** set `SSM_CONFIG_PREFIX=/7mi` in `user-data.sh` to load `env` and `keys.json` at boot.
- **Offline tests:** `go test -v ./internal/driver ./internal/gate ./internal/profile` runs without AWS credentials or spend.
