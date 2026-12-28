# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
# Cross-compile target arch comes from buildkit via $TARGETARCH (set when the
# build runs with `--platform linux/arm64` or `linux/amd64`). Hardcoding
# GOARCH=amd64 here used to silently produce amd64 binaries even for the
# arm64 CI matrix cell, breaking arm64 deployments.
ARG TARGETARCH
ENV CGO_ENABLED=0 GOOS=linux

COPY go.mod go.sum* ./
RUN go mod download

COPY . .
RUN GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /out/foldex ./cmd/server
RUN GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /out/rustfs-bootstrap ./cmd/rustfs-bootstrap
RUN GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /out/foldex-mailer ./cmd/mailer
RUN GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /out/foldex-backup-agent ./cmd/backup-agent

# One-shot init image: create app IAM user + bucket-scoped policy on RustFS.
# Used by docker-compose.services.yml `rustfs-init` (target: rustfs-bootstrap).
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS rustfs-bootstrap
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates \
    && addgroup -S bootstrap && adduser -S -G bootstrap -H bootstrap
COPY --from=build /out/rustfs-bootstrap /rustfs-bootstrap
USER bootstrap:bootstrap
ENTRYPOINT ["/rustfs-bootstrap"]

# Operational backup agent (ADR-43). Derives from postgres:18.7-alpine, NOT
# from the backend image: the drill needs initdb/pg_ctl/postgres — a whole
# ephemeral server — and postgresql*-client packages ship only the clients.
# The base also keeps pg_dump version-matched with foldex-db; bump this pin in
# the same change as docker-compose.db.yml/services.yml and internal/testdb
# (docs/STACK.md tracks all four). Published as an extra tag of the SAME
# repository (justoeu/foldex-backend:<ver>-backup-agent) — same reasoning as
# the mailer: a third Docker Hub repository is worse than a second tag.
FROM postgres:18.7-alpine@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5 AS backup-agent
# The agent runs directly as postgres. The upstream privilege dropper is
# unused and embeds a separate Go runtime outside our toolchain.
RUN apk upgrade --no-cache && rm /usr/local/bin/gosu
# Accepted wart: the postgres base declares VOLUME for its data dir, so each
# recreate of this container leaves an unused anonymous volume behind (the
# agent never runs the bundled server outside the drill's /tmp cluster).
# `docker volume prune` clears them; re-basing to strip the VOLUME is not
# worth diverging from the version-matched official image.
COPY --from=build /out/foldex-backup-agent /foldex-backup-agent
# The postgres base image already ships a non-root `postgres` user (uid 70 on
# alpine); the agent neither needs nor wants the entrypoint machinery of the
# base image — it execs pg_dump/pg_restore itself.
USER postgres
ENTRYPOINT ["/foldex-backup-agent"]

# Use alpine as the final image so we can install chromium for go-rod.
# distroless/static does not include the necessary system libs.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# `apk upgrade` before `apk add` closes HIGH/CRITICAL CVEs that ship with the
# base alpine packages (musl, libssl, etc.) between alpine minor releases.
# Same pattern as web/Dockerfile.
RUN apk upgrade --no-cache && apk add --no-cache \
    chromium \
    ca-certificates \
    tzdata
ENV CHROME_PATH=/usr/bin/chromium-browser
COPY --from=build /out/foldex /foldex
# Ship bootstrap alongside the server so operators can re-run it from the
# backend image without a separate pull (`docker compose run …`).
COPY --from=build /out/rustfs-bootstrap /rustfs-bootstrap
# The AMQP mail worker (MAIL_TRANSPORT=amqp) rides in this image too, started by
# overriding the entrypoint — docker-compose.yml's `mailer` service does exactly
# that. A separate, slimmer image would suit it better (it needs neither
# Chromium nor the migrations), but publishing a third image means a third
# Docker Hub repository and a third arm on the release matrix, and a compose
# service pointing at a tag the release workflow never pushes is worse than a
# fat image. The isolation that actually matters is preserved regardless: the
# mailer container gets no DB_URL, and cmd/mailer cannot ask for one.
COPY --from=build /out/foldex-mailer /foldex-mailer
COPY db/migrations /migrations
EXPOSE 9089
# Run as non-root so Chromium can keep its process sandbox enabled.
# /data holds operator-persisted state: the autogen VAPID keypair lands at
# /data/vapid.json (config.VAPID_STATE_PATH default). Docker named volumes
# inherit ownership of the underlying directory on first mount, so creating
# it pre-owned by foldex:foldex is what keeps the LoadOrGenerate write path
# working without a privileged init container. The /data directory ships
# 0o700 so even if a future mount widens read access on the volume, the
# private key file (0o600) plus the parent's narrow mode keeps it locked.
# 0700 is intentional — the only resident is the VAPID private key
# (push.LoadOrGenerate writes 0600 vapid.json here). If a future feature
# adds a world-readable file, widen the dir then.
# User creation and /data ownership stay in one RUN so the image does not
# keep an intermediate layer that still has the directory as root.
#
# UID/GID are pinned. The foldex-data volume outlives the image, and its files
# keep the numeric owner. With `adduser -S` alone the IDs came from whatever
# system accounts the base packages had created first: in 3.4.8 `apk upgrade`
# brought a busybox that creates klogd (100:101), foldex moved from 100:101 to
# 101:102, and the production backend crash-looped on "permission denied" for
# /data/folder_unlock.key until the volume was re-owned. 101:102 is what
# production holds now. Changing it requires a chown of the volume in the same
# deploy.
ARG FOLDEX_UID=101
ARG FOLDEX_GID=102
RUN addgroup -S -g "${FOLDEX_GID}" foldex \
 && adduser -S -u "${FOLDEX_UID}" -G foldex foldex \
 && test "$(id -u foldex):$(id -g foldex)" = "${FOLDEX_UID}:${FOLDEX_GID}" \
 && mkdir -p /data && chown foldex:foldex /data && chmod 0700 /data
USER foldex:foldex
ENTRYPOINT ["/foldex"]
