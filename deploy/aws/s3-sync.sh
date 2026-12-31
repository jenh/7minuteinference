#!/usr/bin/env bash
set -euo pipefail

# Sync local ./models to your same-region S3 model vault.
# Dry-run by default; pass --apply to upload.

BUCKET=""
PREFIX="7mi/models"
MODELS_DIR="./models"
APPLY="0"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --bucket) BUCKET="$2"; shift 2 ;;
    --prefix) PREFIX="$2"; shift 2 ;;
    --dir) MODELS_DIR="$2"; shift 2 ;;
    --apply) APPLY="1"; shift ;;
    *) echo "Unknown flag: $1"; exit 1 ;;
  esac
done

if [[ -z "${BUCKET}" ]]; then
  echo "Usage: $0 --bucket <s3-bucket> [--prefix 7mi/models] [--dir ./models] [--apply]"
  exit 1
fi
if ! command -v aws >/dev/null 2>&1; then
  echo "aws CLI not found. Install it first: https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html"
  exit 1
fi

ARGS=(s3 sync "${MODELS_DIR}" "s3://${BUCKET}/${PREFIX}" --exclude "*.part" --exclude "*.tmp")
if [[ "${APPLY}" != "1" ]]; then
  echo "Dry run (pass --apply to upload):"
  ARGS+=(--dryrun)
fi
aws "${ARGS[@]}"
