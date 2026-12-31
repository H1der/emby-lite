# Emby-Lite

Emby-Lite 是兼容 Emby API 的轻量媒体服务器，内置 Web 管理界面，也可通过 Emby 客户端访问。

本地文件通过 HTTP Range 直接播放，远程 `.strm` 通过 302 重定向播放。**服务端不转码**，请确认客户端支持媒体的封装格式和音视频编码。

- **媒体库** 支持增量扫描、目录监控、文件夹浏览和电影合集自动归类。
- **元数据** 支持读取本地 NFO、从 TMDB 获取海报和简介，以及手动匹配和锁定字段。
- **多用户** 支持按用户分配媒体库权限，独立记录观看进度和收藏。
- **迁移与备份** 可从 Emby 4.8 / 4.9 导入媒体库、用户和观看记录，支持在 SQLite 与 PostgreSQL 之间备份恢复。

## 快速开始

默认使用 SQLite 和内存缓存。安装 Docker Compose 后，在项目根目录操作。

1. 编辑 [SQLite 部署文件](deploy/docker-compose.sqlite.yml)，将 `./media:/media:ro` 中的 `./media` 换成宿主机媒体目录的绝对路径，保留只读挂载。
2. 启动服务。

   ```bash
   docker compose -f deploy/docker-compose.sqlite.yml up -d
   ```

3. 打开 [http://localhost:8096](http://localhost:8096)，按向导创建管理员。添加媒体库时选择容器内的 `/media` 或其子目录。远程访问时将 `localhost` 换成服务器地址。

### 其他部署选项

如需自定义端口、运行用户或密码，可将 [.env.example](.env.example) 复制为 `deploy/.env` 并修改。各方案使用镜像 `hider188/emby-lite:latest`。

| 部署方案 | 启动前设置 | 启动命令 |
| --- | --- | --- |
| PostgreSQL | `POSTGRES_PASSWORD` | `docker compose -f deploy/docker-compose.pg.yml up -d` |
| PostgreSQL + Redis | `POSTGRES_PASSWORD` 和 `REDIS_PASSWORD` | `docker compose -f deploy/docker-compose.redis.yml up -d` |

请在所选部署文件中配置媒体目录，并为数据库和 Redis 设置独立的强密码。

## 从源码运行

需要 Go 1.27、Node.js 和 pnpm。先构建 Vue 前端，Go 编译时会将其嵌入可执行文件。

```bash
cd web
pnpm install
pnpm run build
cd ..
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/emby-lite ./cmd/emby-lite
./bin/emby-lite
```

Docker 镜像已包含 `ffmpeg` 和 `ffprobe`。从源码运行时，可按需安装它们，用于媒体探测、封面截取和片头音频指纹匹配。

## 更多文档

[文档索引](docs/README.md) · [架构设计](docs/ARCHITECTURE.md) · [客户端兼容性](docs/research/emby-410-yamby-compat.md) · [发布记录](docs/research/emby-lite-docker-release.md)
