FROM node:24-trixie-slim AS web-builder
WORKDIR /src/web
RUN npm install -g pnpm@12.18.0
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.24-bookworm AS go-builder
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=web-builder /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=0.2.0" -o /out/kaxcam ./cmd/kaxcam

FROM debian:trixie-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --shell /usr/sbin/nologin kaxcam
COPY --from=go-builder /out/kaxcam /usr/local/bin/kaxcam
USER kaxcam
ENV KAXCAM_HTTP_HOST=0.0.0.0
EXPOSE 8787
ENTRYPOINT ["kaxcam", "--device", "none", "--no-lan", "--no-cloud"]
