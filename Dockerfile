FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X noteroot/internal/version.V=${VERSION}" -o /out/noteroot ./cmd/noteroot \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X noteroot/internal/version.V=${VERSION}" -o /out/noteroot-ai ./cmd/noteroot-ai

FROM alpine:3.22

# Same string the binary reports: X.Y.Z+N (empty = VERSION file).
ARG VERSION=
LABEL org.opencontainers.image.version="${VERSION}"

# git        - vault autocommits and backup bundles shell out to it.
# ffmpeg     - ffprobe/ffmpeg for image, video and audio transforms.
# ca-certs   - S3 over TLS.
# tzdata     - daily notes and log timestamps.
# shadow     - usermod/groupmod used by the entrypoint to remap uid/gid.
# su-exec    - lightweight privilege-drop (replaces gosu, no setuid shell).
# Versions stay unpinned on purpose: alpine only keeps current releases,
# so =rX pins would rot into a broken build.
# hadolint ignore=DL3018
RUN apk add --no-cache git ca-certificates tzdata ffmpeg shadow su-exec \
    && adduser -D -u 1000 noteroot \
    && mkdir -p /data \
    && chown noteroot:noteroot /data

COPY --from=build /out/noteroot /usr/local/bin/noteroot
# The optional AI sidecar (#240) ships in the same image and never runs unless
# started: docker run --entrypoint /usr/local/bin/docker-entrypoint.sh IMAGE /usr/local/bin/noteroot-ai -config ... (#378)
COPY --from=build /out/noteroot-ai /usr/local/bin/noteroot-ai
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh

# The entrypoint runs as root so it can remap uid/gid when PUID/PGID are
# set, then drops to the noteroot user before exec-ing the server.
# hadolint ignore=DL3002
USER root

# Every variable noteroot reads, with its documented default (README,
# "Configuration"). Override any of them at run time; empty means
# "use the built-in default / disabled". Secrets (S3 keys) stay unset
# here and are injected by the orchestrator. The NOTEROOT_TLS_* variables
# are file paths, not raw PEM content — bind-mount a cert volume and
# point these at it.
# hadolint ignore=DL3064
ENV PUID=1000 \
    PGID=1000 \
    NOTEROOT_DATA_DIR=/data \
    NOTEROOT_LISTEN=:8080 \
    NOTEROOT_LOG_LEVEL=info \
    NOTEROOT_AUTH_MODE=forward \
    NOTEROOT_PUBLIC_ORIGIN= \
    NOTEROOT_LOGIN_USER= \
    NOTEROOT_LOGIN_PASSWORD_HASH= \
    NOTEROOT_LOGIN_PASSWORD_HASH_FILE= \
    NOTEROOT_SESSION_IDLE= \
    NOTEROOT_SESSION_MAX= \
    NOTEROOT_S3_ENDPOINT= \
    NOTEROOT_S3_BUCKET= \
    NOTEROOT_S3_REGION= \
    NOTEROOT_S3_ACCESS_KEY= \
    NOTEROOT_S3_SECRET_KEY= \
    NOTEROOT_S3_PATH_STYLE=false \
    NOTEROOT_S3_PRESIGN_TTL= \
    NOTEROOT_S3_NOTES=false \
    NOTEROOT_BACKUP_SCHEDULE= \
    NOTEROOT_DRILL_SCHEDULE= \
    NOTEROOT_BACKUP_SIGNING_KEY= \
    NOTEROOT_BACKUP_SIGNING_KEY_FILE= \
    NOTEROOT_QUOTA_BYTES=0 \
    NOTEROOT_GC_INTERVAL=24h \
    NOTEROOT_READ_TIMEOUT=10s \
    NOTEROOT_WRITE_TIMEOUT=10s \
    NOTEROOT_IDLE_TIMEOUT=60s \
    NOTEROOT_MAX_HEADER_BYTES=65536 \
    NOTEROOT_TLS_CA_FILE= \
    NOTEROOT_TLS_CLIENT_CERT_FILE= \
    NOTEROOT_TLS_CLIENT_KEY_FILE= \
    GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0=safe.directory \
    GIT_CONFIG_VALUE_0=*

LABEL org.opencontainers.image.title="noteroot" \
      org.opencontainers.image.description="Markdown notes as plain files: notebooks, full-text search, vim mode, resources and Lua plugins." \
      org.opencontainers.image.source="https://github.com/cforqol/noteroot"

EXPOSE 8080

# The port is derived from NOTEROOT_LISTEN (:8080, 0.0.0.0:8080, [::]:9090 …)
# and /healthz is unauthenticated in both auth modes, so this holds whatever
# the container is configured to listen on. Shell form: the command is a
# port-derivation assignment followed by wget, so /bin/sh has to run it.
# hadolint ignore=DL3025
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD p="${NOTEROOT_LISTEN##*:}"; wget -q -O /dev/null "http://127.0.0.1:${p:-8080}/healthz" || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh", "/usr/local/bin/noteroot"]
