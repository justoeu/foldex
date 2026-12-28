# syntax=docker/dockerfile:1
#
# Multi-stage build: the bundle is produced INSIDE the container so prod and
# dev stay in sync. Avoids the recurring "I forgot to run bun run build" class
# of bug where the old dist/ shipped silently.
#
# Stage 1 — install + build with bun.
# Stage 2 — nginx serving the built static files. TLS material is NOT baked
#           into the image (security: see entrypoint-certs.sh) — mount your
#           own pair at /etc/nginx/certs/{cert,key}.pem or let the entrypoint
#           generate an ephemeral one per container.

FROM oven/bun:1.5-alpine@sha256:7e147893b5d516a55e86dddb9e2613c9ff255533f43d88ae870f5fc86e897645 AS builder
WORKDIR /app
# Lockfile + package.json first so the install layer caches across edits.
COPY package.json bun.lock ./
RUN bun install --frozen-lockfile
COPY . .
RUN bun run build

# nginx:alpine still tracks Alpine 3.24. Use Alpine's stable nginx package
# so the proxy and API receive the same musl and BusyBox fixes.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS proxy
RUN apk upgrade --no-cache && apk add --no-cache nginx openssl curl \
 && ln -sf /dev/stdout /var/log/nginx/access.log \
 && ln -sf /dev/stderr /var/log/nginx/error.log
STOPSIGNAL SIGQUIT
COPY --chmod=755 entrypoint-client-ip.sh /docker-entrypoint.d/35-foldex-client-ip.sh
# Bake the default so nginx -t also works when startup scripts are bypassed.
RUN /docker-entrypoint.d/35-foldex-client-ip.sh \
 && mkdir -p /etc/nginx/conf.d /etc/nginx/certs /var/lib/nginx/tmp \
 && chown -R nginx:nginx /etc/nginx/certs /var/lib/nginx/tmp /etc/nginx/conf.d /etc/nginx/foldex
USER nginx
CMD ["/bin/sh", "-ec", "/docker-entrypoint.d/35-foldex-client-ip.sh && exec nginx -g 'daemon off;'"]

FROM proxy
COPY --from=builder /app/dist /usr/share/nginx/html
COPY nginx.main.conf /etc/nginx/nginx.conf
COPY --chown=nginx:nginx nginx.conf /etc/nginx/conf.d/default.conf

COPY --chmod=755 entrypoint-certs.sh /docker-entrypoint.d/40-foldex-certs.sh
USER nginx
CMD ["/bin/sh", "-ec", "/docker-entrypoint.d/35-foldex-client-ip.sh && /docker-entrypoint.d/40-foldex-certs.sh && exec nginx -g 'daemon off;'"]

EXPOSE 8080 8443
