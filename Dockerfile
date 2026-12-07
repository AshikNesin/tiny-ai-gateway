# Two stages: build with the Go toolchain, run from a tiny image with no
# shell. The SQLite driver is pure Go, so the binary needs no C library.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/tiny-ai-gateway ./cmd/tiny-ai-gateway

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tiny-ai-gateway /tiny-ai-gateway
# Data (SQLite, including the config) lives in a volume. TINYGW_CONFIG is
# imported once, on first start, if the file exists; provider keys can come
# from environment variables alone. Set TINY_AIGW_SECRET_KEY to allow pasting
# provider keys on the admin page (stored encrypted).
ENV TINYGW_DB=/data/gateway.db TINYGW_CONFIG=/config/gateway.yaml \
    TINYGW_ADDR=:8080 TINYGW_ADMIN_ADDR=:8081
VOLUME /data
EXPOSE 8080 8081
ENTRYPOINT ["/tiny-ai-gateway"]
CMD ["serve"]
