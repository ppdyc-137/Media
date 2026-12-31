# MediaSync

轻量、现代的 **115 网盘 STRM 同步与 Emby 联动系统**。

## 核心能力

- **115 网盘接入**：PKCE 二维码扫码授权、令牌导入、旋转 Refresh Token 自动续期、目录浏览。
- **STRM 同步生成**：递归扫描网盘目录、文件名清洗、增量比对与失效 `.strm` 自动清理、Cron 定时调度。
- **Emby 入库与媒体流提取**：同步变更后防抖触发 Emby 媒体库刷新，刷新后主动轮询新入库条目调用 `PlaybackInfo` 提取编码信息（同时支持可选 Webhook 与全库巡检）。
- **Emby 302 直链代理**：独立端口热启停，WebSocket 透传，播放流 `307` 直跳 115 CDN（按 `User-Agent` 隔离缓存，遵守 `t - 5m` 安全期限）。

## Docker 部署

### Docker Compose（推荐）

```bash
docker compose up -d --build
```

- 管理界面与 STRM 直链服务：`http://localhost:12333`
- Emby 302 代理端口：`http://localhost:8095`（在设置页启用后生效）
- 持久化数据目录：`./data`
- STRM 输出挂载目录：`./strm`（容器内路径 `/strm`，请确保与 Emby 容器看到的挂载路径对应）

### Docker CLI

```bash
docker build -t mediasync:latest .

docker run -d \
  --name mediasync \
  --restart unless-stopped \
  -e TZ=Asia/Shanghai \
  -p 12333:12333 \
  -p 8095:8095 \
  -v $(pwd)/data:/app/data \
  -v $(pwd)/strm:/strm \
  mediasync:latest
```

## 本地开发运行

### 1. 构建前端

```powershell
cd frontend
npm install
npm run build
```

### 2. 启动后端

```powershell
cd backend
go run ./cmd/server
```
