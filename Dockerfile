# syntax=docker/dockerfile:1
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
# 防止因为直接使用官方源导致下载失败
RUN go env -w GOPROXY=https://goproxy.cn,direct && \
    go env GOPROXY && \
    go mod download
COPY . .
# 只编译 server 一个二进制（唯一入口），-trimpath -s -w 剥离。
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mw2api ./cmd/server

FROM alpine:3.20
# 可选用 Alpine 镜像源（如 https://mirrors.aliyun.com），默认官方源。
ARG APK_MIRROR=https://dl-cdn.alpinelinux.org
# wget：HEALTHCHECK 用；ca-certificates：出站 HTTPS；tzdata：TZ 时区。
RUN if [ -n "$APK_MIRROR" ] && [ "$APK_MIRROR" != "https://dl-cdn.alpinelinux.org" ]; then \
      sed -i "s#https://dl-cdn.alpinelinux.org#${APK_MIRROR}#g" /etc/apk/repositories; \
    fi \
 && apk add --no-cache wget ca-certificates tzdata \
 && adduser -D -u 10001 app \
 && mkdir -p /app/auths /app/data \
 && chown -R app:app /app
WORKDIR /app
COPY --from=build /out/mw2api /app/mw2api
# 镜像不带真实配置：落 example 作为默认（生产由挂载卷 /app/config.json 覆盖）
COPY config.example.json /app/config.json
USER app
EXPOSE 7863
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:7863/healthz || exit 1
ENTRYPOINT ["/app/mw2api", "-config", "/app/config.json"]
