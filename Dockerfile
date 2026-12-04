# syntax=docker/dockerfile:1
# wx-component-pro-server 镜像：多阶段构建，运行阶段只有两个静态二进制。
FROM golang:1.25.7-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
ARG GOPROXY
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X gitee.com/qiuxsgit/wx-component-pro-server/internal/version.Version=${VERSION}" \
      -o /out/server ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/admin-cli ./cmd/admin-cli

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -S app && adduser -S -G app app \
 && mkdir -p /app/bin /app/data /app/sqls && chown -R app:app /app
COPY --from=build /out/ /app/bin/
COPY --chmod=0644 sqls/develop/develop.sql /app/sqls/develop.sql
USER app
WORKDIR /app
# LOG_FILE 留空 = 日志写 stdout，交给 docker logs。
ENV PORT=8080 \
    LOG_FILE= \
    MC_TYPE=redis \
    SETUP_TOKEN_FILE=/app/data/initial-setup-token
VOLUME ["/app/data"]
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=3 \
  CMD wget -q -O /dev/null "http://127.0.0.1:${PORT}/health" || exit 1
ENTRYPOINT ["/app/bin/server"]
