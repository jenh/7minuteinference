#!/usr/bin/env bash
set -euo pipefail

# EC2 Launch Template user-data skeleton for an ephemeral 7mi Spot GPU worker.
# Same-region S3 -> EC2 transfer is $0 egress.
# Fill in S3_BUCKET / S3_PREFIX / REGION / IDLE_STOP_MINUTES in your Launch Template.

S3_BUCKET="${S3_BUCKET:-REPLACE_WITH_MODEL_BUCKET}"
S3_PREFIX="${S3_PREFIX:-7mi/models}"
AWS_REGION="${AWS_REGION:-us-east-1}"
IDLE_STOP_MINUTES="${IDLE_STOP_MINUTES:-15}"
MODELS_DIR="/var/lib/7mi/models"

install -d -m 0750 "${MODELS_DIR}" /etc/7mi

# Sync models from same-region S3 vault ($0 egress).
aws s3 sync "s3://${S3_BUCKET}/${S3_PREFIX}" "${MODELS_DIR}" --region "${AWS_REGION}" --only-show-errors

# Start llama-swap & 7mi-gate (assumes systemd units + /etc/7mi config baked into AMI or fetched securely).
if systemctl list-unit-files | grep -q '^7mi-gate.service'; then
  systemctl enable --now llama-swap 7mi-gate
fi

# Defense-in-depth idle self-termination timer (IMDSv2):
# If no authenticated activity occurs for IDLE_STOP_MINUTES, terminate THIS tagged worker.
cat >/usr/local/bin/7mi-idle-reap.sh <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
TOKEN="$(curl -sS -X PUT "http://169.254.169.254/latest/api/token" -H "X-aws-ec2-metadata-token-ttl-seconds: 60")"
INSTANCE_ID="$(curl -sS -H "X-aws-ec2-metadata-token: ${TOKEN}" http://169.254.169.254/latest/meta-data/instance-id)"
REGION="$(curl -sS -H "X-aws-ec2-metadata-token: ${TOKEN}" http://169.254.169.254/latest/meta-data/placement/region)"
# Placeholder guard: wire last-activity check (e.g., timestamp file written by 7mi-gate) before enabling in prod.
STAMP="/run/7mi/last-activity"
IDLE_MIN="${IDLE_STOP_MINUTES:-15}"
if [[ -f "${STAMP}" ]]; then
  AGE_MIN=$(( ( $(date +%s) - $(cat "${STAMP}") ) / 60 ))
  if [[ "${AGE_MIN}" -ge "${IDLE_MIN}" ]]; then
    logger -t 7mi-idle-reap "Idle ${AGE_MIN}m >= ${IDLE_MIN}m; terminating ${INSTANCE_ID}"
    aws ec2 terminate-instances --region "${REGION}" --instance-ids "${INSTANCE_ID}"
  fi
fi
EOF
chmod 0755 /usr/local/bin/7mi-idle-reap.sh
