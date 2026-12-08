#!/usr/bin/env bash
# Runs the object-store integration tests against a throwaway MinIO container.
# Needs docker. Credentials are random per run, passed by environment only,
# and never printed. Override the image with MINIO_IMAGE / MC_IMAGE.
set -euo pipefail

MINIO_IMAGE="${MINIO_IMAGE:-quay.io/minio/minio:RELEASE.2025-04-22T22-12-26Z}"
MC_IMAGE="${MC_IMAGE:-quay.io/minio/mc:RELEASE.2025-04-16T18-13-26Z}"
BUCKET="noteroot-test"
NAME="noteroot-minio-test-$$"
PORT="${MINIO_TEST_PORT:-19000}"

ACCESS="ak$(head -c 9 /dev/urandom | od -An -tx1 | tr -d ' \n')"
SECRET="sk$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')"

cleanup() { docker rm -f "$NAME" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker run -d --name "$NAME" -p "127.0.0.1:${PORT}:9000" \
  -e MINIO_ROOT_USER="$ACCESS" -e MINIO_ROOT_PASSWORD="$SECRET" \
  "$MINIO_IMAGE" server /data >/dev/null

for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:${PORT}/minio/health/ready" >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -fsS "http://127.0.0.1:${PORT}/minio/health/ready" >/dev/null

docker run --rm --network host --entrypoint sh \
  -e MC_HOST_t="http://${ACCESS}:${SECRET}@127.0.0.1:${PORT}" \
  "$MC_IMAGE" -c "mc mb --ignore-existing t/${BUCKET}" >/dev/null

NOTEROOT_S3_TEST_ENDPOINT="http://127.0.0.1:${PORT}" \
NOTEROOT_S3_TEST_BUCKET="$BUCKET" \
NOTEROOT_S3_TEST_ACCESS_KEY="$ACCESS" \
NOTEROOT_S3_TEST_SECRET_KEY="$SECRET" \
  go test -count=1 -v -run 'TestMinIO' ./internal/objstore/ "$@"
