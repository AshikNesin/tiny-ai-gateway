# Three stages: build the admin UI with Node, build the binary with the Go
# toolchain (the UI is embedded into it), run from a tiny image with no
# shell. The SQLite driver is pure Go, so the binary needs no C library.
FROM node:22-alpine AS ui
WORKDIR /src/web
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/tiny-ai-gateway ./cmd/tiny-ai-gateway
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tiny-ai-gateway /tiny-ai-gateway
# /data owned by the nonroot user (65532), so a new volume mounted there is
# writable: Docker copies a directory's owner into an empty volume.
COPY --from=build --chown=65532:65532 /out/data /data
# Data (SQLite, including the config) lives in a volume. TINY_AIGW_CONFIG is
# imported once, on first start, if the file exists; provider keys can come
# from environment variables alone. Pass two secrets with -e or the
# platform's secrets:
#   TINY_AIGW_SECRET_KEY   required: encrypts provider keys pasted on the
#                          admin page; the gateway does not start without it.
#   TINY_AIGW_ADMIN_TOKEN  the admin page password. Without it the admin page
#                          answers only localhost, which from outside the
#                          container means nobody.
#
#
# Optional: join your tailnet as its own machine (ADR-0044). The node's
# state is kept in /data/tailscale, so it stays the same machine across
# restarts; no tailscaled, TUN device or extra capability is needed.
#   TINY_AIGW_TAILSCALE=1  turn it on (or turn it on under Settings > Tailnet)
#   TS_AUTHKEY             an auth key, to join without opening a login link
#
#   docker run -p 8080:8080 -v aigw:/data \
#     -e TINY_AIGW_SECRET_KEY=... -e TINY_AIGW_ADMIN_TOKEN=... \
#     -e ANTHROPIC_API_KEY=... tiny-ai-gateway
ENV TINY_AIGW_DB=/data/gateway.db TINY_AIGW_CONFIG=/config/gateway.yaml \
    TINY_AIGW_ADDR=:8080
VOLUME /data
# One port: the LLM API, and the admin page at /backstage/ (ADR-0026). On the
# tailnet the same handler answers on :80 (and :443 with HTTPS certificates);
# those ports are on the tailnet only, not published here.
EXPOSE 8080
ENTRYPOINT ["/tiny-ai-gateway"]
CMD ["serve"]
