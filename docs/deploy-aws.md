# AWS Spot Wake-on-Request (`aws-spot` — M5 Plumbing)

Ultra-cheap cloud GPU pattern: **~$1–$3/mo idle** for S3 model storage, and **~$0.45–$0.60/hr Spot** (`g6.xlarge`, 24 GB NVIDIA L4) *only while awake*, guarded by hard daily/monthly awake-hour caps.

> **Status:** Core Go plumbing (`internal/driver/aws_spot.go`, `budget.go`, `7mi aws`), `gpu-24gb` profile, and least-privilege IAM/bootstrap templates are in place and unit-tested offline. **Recommended first step:** verify a Linux host using [deploy-linux.md](deploy-linux.md) before testing Spot GPUs live.

## Tomorrow's Verification Checklist

### 1. Offline checks (no AWS spend, no AWS credentials needed)
```bash
go test -v ./internal/driver ./internal/profile
go run ./cmd/7mi models list --profile gpu-24gb
go run ./cmd/7mi aws budget --config 7mi.json
```

### 2. AWS prerequisites (one-time)
1. **S3 bucket** in the same region as your EC2 worker (e.g., `us-east-1` — same-region S3 → EC2 is **$0 egress**).
   - Enable **Block Public Access** and default SSE-S3 encryption.
2. **IAM role for the Spot worker** using [../deploy/aws/iam-worker-policy.json](../deploy/aws/iam-worker-policy.json) (read-only on your model prefix + `ec2:TerminateInstances` scoped strictly to `ec2:ResourceTag/7mi-role=worker`).
3. **IAM policy for your CLI/gatekeeper** using [../deploy/aws/iam-gatekeeper-policy.json](../deploy/aws/iam-gatekeeper-policy.json).
4. **EC2 Launch Template** using your GPU AMI + worker IAM role + security group (only `443`/`80` with Caddy, or VPN-only — **never expose `9090` or `8888`!**) + [../deploy/aws/user-data.sh](../deploy/aws/user-data.sh).
   - Note: `7mi aws` disables on-demand fallback by default (`spotFallbackOnDemand: false`) so Spot capacity crunches won't surprise your bill.

### 3. Sync models to S3 (dry-run first!)
```bash
./deploy/aws/s3-sync.sh --bucket YOUR_BUCKET --prefix 7mi/models
./deploy/aws/s3-sync.sh --bucket YOUR_BUCKET --prefix 7mi/models --apply
```

### 4. Initialize `aws-spot.json` & test lifecycle
```bash
./bin/7mi aws init --region us-east-1 --bucket YOUR_BUCKET --launch-template lt-0123456789abcdef0
./bin/7mi aws budget
./bin/7mi aws status
./bin/7mi aws up       # Checks hard daily/monthly cap BEFORE launching Spot g6.xlarge
./bin/7mi aws status   # Check instance ID, state, and IP
./bin/7mi aws down     # Terminates tagged worker & updates awake-hour budget state
```

### 5. Clean teardown check
Always confirm zero lingering workers after testing:
```bash
./bin/7mi aws status
# Should report: state=stopped (no active 7mi-role=worker)
```

## Notes & Ready Features
- **Idle self-termination (wired!):** `7mi-gate` now accepts `--activity-file /run/7mi/last-activity` (enabled in `deploy/systemd/7mi-gate.service` with `RuntimeDirectory=7mi`), and [../deploy/aws/user-data.sh](../deploy/aws/user-data.sh) initializes the stamp at boot and installs `7mi-idle-reap.timer` (runs every minute via IMDSv2) so even an unused booted worker terminates cleanly after `IDLE_STOP_MINUTES`.
- **Runtime secrets via SSM (wired!):** Set `SSM_CONFIG_PREFIX=/7mi` in `user-data.sh` (Store `env` and `keys.json` as `SecureString` parameters — never bake secrets into your AMI!). Worker IAM policy scopes `ssm:GetParameter` strictly to `parameter/7mi/*`.
- **EC2 budget reconciliation (wired!):** `7mi aws budget` syncs against live EC2 state and closes stale local sessions if a worker self-terminated or AWS reclaimed Spot.
- **Optional Lambda wake trigger:** Plugs directly in front of the same `LaunchTemplateId` + `7mi-role=worker` contract once live `aws up/down` is verified.
- **Cost estimates** (`$0.50/hr` default in `aws-spot.json`) are planning estimates only — check live AWS Spot pricing for your region/AZ.
