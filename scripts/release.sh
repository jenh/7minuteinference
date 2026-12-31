#!/usr/bin/env bash
set -euo pipefail

# Build static, zero-dependency release tarballs + SHA-256 checksums for 7 Minute Inference.
# Usage: ./scripts/release.sh [version]   (defaults to "dev" or git tag)

VERSION="${1:-${RELEASE_VERSION:-}}"
if [[ -z "${VERSION}" ]]; then
  if command -v git >/dev/null 2>&1 && git describe --tags --exact-match >/dev/null 2>&1; then
    VERSION="$(git describe --tags --exact-match)"
  else
    VERSION="dev"
  fi
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${REPO_ROOT}/dist"

TARGETS=(
  "linux/amd64"
  "linux/arm64"
  "darwin/amd64"
  "darwin/arm64"
)

rm -rf "${DIST_DIR}"
mkdir -p "${DIST_DIR}"

cd "${REPO_ROOT}"
for target in "${TARGETS[@]}"; do
  GOOS="${target%/*}"
  GOARCH="${target#*/}"
  STAGE="${DIST_DIR}/7mi-${VERSION}-${GOOS}-${GOARCH}"
  mkdir -p "${STAGE}"

  echo "Building ${VERSION} for ${GOOS}/${GOARCH}..."
  for bin in 7mi 7mi-gate 7mi-piper-shim; do
    GOOS="${GOOS}" GOARCH="${GOARCH}" CGO_ENABLED=0 \
      go build -trimpath -ldflags="-s -w" -o "${STAGE}/${bin}" "./cmd/${bin}"
  done
  cp README.md credits.md "${STAGE}/"
  # Strip macOS extended-attribute headers (e.g. com.apple.provenance) so Linux GNU tar extracts silently.
  COPYFILE_DISABLE=1 tar --no-xattrs -C "${DIST_DIR}" -czf "${STAGE}.tar.gz" "$(basename "${STAGE}")" 2>/dev/null \
    || COPYFILE_DISABLE=1 tar -C "${DIST_DIR}" -czf "${STAGE}.tar.gz" "$(basename "${STAGE}")"
  rm -rf "${STAGE}"
done

cd "${DIST_DIR}"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum ./*.tar.gz > checksums.txt
else
  shasum -a 256 ./*.tar.gz > checksums.txt
fi

echo ""
echo "Built release artifacts in ${DIST_DIR}:"
ls -lh "${DIST_DIR}"
cat "${DIST_DIR}/checksums.txt"
