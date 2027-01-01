#!/usr/bin/env bash
set -euo pipefail

# EC2 Launch Template user-data for an ephemeral 7mi Spot GPU worker.
# Same-region S3 -> EC2 transfer is $0 egress.
#
# Optional Launch Template variables:
#   S3_BUCKET          Model vault bucket (required)
#   S3_PREFIX          Model key prefix (default: 7mi/models)
#   AWS_REGION         Region of S3 bucket & worker (default: us-east-1)
#   IDLE_STOP_MINUTES  Auto-terminate after N idle minutes (default: 15)
#   SSM_CONFIG_PREFIX  Optional SSM Parameter Store prefix containing:
#                        <prefix>/env        (SecureString: LLAMA_SWAP_API_KEY, SEVENMI_IP_SALT, etc.)
#                        <prefix>/keys.json  (SecureString: hashed friend keys)

S3_BUCKET="${S3_BUCKET:-REPLACE_WITH_MODEL_BUCKET}"
S3_PREFIX="${S3_PREFIX:-7mi/models}"
AWS_REGION="${AWS_REGION:-us-east-1}"
IDLE_STOP_MINUTES="${IDLE_STOP_MINUTES:-15}"
SSM_CONFIG_PREFIX="${SSM_CONFIG_PREFIX:-}"
MODELS_DIR="/var/lib/7mi/models"
CONFIG_DIR="/etc/7mi"
RUN_DIR="/run/7mi"

exec > >(tee -a /var/log/7mi-worker-boot.log) 2>&1

install -d -o sevenmi -g sevenmi -m 0750 "${MODELS_DIR}" "${CONFIG_DIR}" "${RUN_DIR}"

# Initialize activity stamp immediately so even an unused booted worker self-terminates cleanly.
date +%s > "${RUN_DIR}/last-activity"
chown sevenmi:sevenmi "${RUN_DIR}/last-activity"
chmod 0644 "${RUN_DIR}/last-activity"

# Optional: fetch runtime secrets & hashed key store from SSM Parameter Store (never bake into AMI).
if [[ -n "${SSM_CONFIG_PREFIX}" ]]; then
  echo "Fetching runtime config from SSM prefix ${SSM_CONFIG_PREFIX}..."
  aws ssm get-parameter --region "${AWS_REGION}" --with-decryption \
    --name "${SSM_CONFIG_PREFIX}/env" --query 'Parameter.Value' --output text > "${CONFIG_DIR}/env"
  chown root:sevenmi "${CONFIG_DIR}/env"
  chmod 0640 "${CONFIG_DIR}/env"

  aws ssm get-parameter --region "${AWS_REGION}" --with-decryption \
    --name "${SSM_CONFIG_PREFIX}/keys.json" --query 'Parameter.Value' --output text > "${CONFIG_DIR}/keys.json"
  chown sevenmi:sevenmi "${CONFIG_DIR}/keys.json"
  chmod 0600 "${CONFIG_DIR}/keys.json"
fi

# Sync models from same-region S3 vault ($0 egress).
aws s3 sync "s3://${S3_BUCKET}/${S3_PREFIX}" "${MODELS_DIR}" --region "${AWS_REGION}" --only-show-errors
chown -R sevenmi:sevenmi "${MODELS_DIR}"

# Start llama-swap & 7mi-gate (baked into your private AMI via build-inference.sh --cuda auto).
if systemctl list-unit-files | grep -q '^7mi-gate.service'; then
  systemctl enable --now llama-swap 7mi-gate
fi

# Install IMDSv2 idle self-terminator script + 1-minute systemd timer.
cat >/usr/local/bin/7mi-idle-reap.sh <<EOF
#!/usr/bin/env bash
set -euo pipefail
STAMP="${RUN_DIR}/last-activity"
IDLE_MIN="${IDLE_STOP_MINUTES}"
if [[ ! -f "\${STAMP}" ]]; then
  exit 0
fi
LAST_TS="\$(cat "\${STAMP}")"
NOW_TS="\$(date +%s)"
AGE_MIN=\$(( (NOW_TS - LAST_TS) / 60 ))
if [[ "\${AGE_MIN}" -ge "\${IDLE_MIN}" ]]; then
  TOKEN="\$(curl -fsS -X PUT 'http://169.254.169.254/latest/api/token' -H 'X-aws-ec2-metadata-token-ttl-seconds: 60')"
  INSTANCE_ID="\$(curl -fsS -H "X-aws-ec2-metadata-token: \${TOKEN}" http://169.254.169.254/latest/meta-data/instance-id)"
  REGION="\$(curl -fsS -H "X-aws-ec2-metadata-token: \${TOKEN}" http://169.254.169.254/latest/meta-data/placement/region)"
  logger -t 7mi-idle-reap "Idle \${AGE_MIN}m >= \${IDLE_MIN}m; terminating \${INSTANCE_ID}"
  aws ec2 terminate-instances --region "\${REGION}" --instance-ids "\${INSTANCE_ID}"
fi
EOF
chmod 0755 /usr/local/bin/7mi-idle-reap.sh

cat >/etc/systemd/system/7mi-idle-reap.service <<'EOF'
[Unit]
Description=7 Minute Inference — idle EC2 worker self-termination check
After=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/7mi-idle-reap.sh
EOF

cat >/etc/systemd/system/7mi-idle-reap.timer <<'EOF'
[Unit]
Description=Run 7mi idle self-termination check every minute

[Timer]
OnBootSec=2min
OnUnitActiveSec=1min
Unit=7mi-idle-reap.service

[Install]
WantedBy=timers.target
EOF

systemctl daemon-reload
systemctl enable --now 7mi-idle-reap.timer
echo "7mi Spot worker boot complete (idle auto-stop: ${IDLE_STOP_MINUTES}m)."
