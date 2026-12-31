# syntax=docker/dockerfile:1

# Stage 1: 构建前端静态资源
FROM node:22-alpine AS frontend-builder
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# Stage 2: 编译纯 Go 静态后端二进制（无 CGO 依赖）
FROM golang:1.25-alpine AS backend-builder
WORKDIR /src/backend
RUN apk add --no-cache ca-certificates
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mediasync ./cmd/server

# Stage 3: 最小化运行镜像
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata

ENV TZ=Asia/Shanghai \
    MEDIASYNC_ADDR=:12333 \
    MEDIASYNC_DATA_DIR=/app/data \
    MEDIASYNC_WEB_DIR=/app/web_dist

WORKDIR /app
COPY --from=backend-builder /out/mediasync /app/mediasync
COPY --from=frontend-builder /src/backend/web_dist /app/web_dist

VOLUME ["/app/data"]
EXPOSE 12333 8095

ENTRYPOINT ["/app/mediasync"]
