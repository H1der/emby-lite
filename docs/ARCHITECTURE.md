# emby-lite 架构设计与实施规划

> 状态：**M1–M5 全部里程碑已实现并验证**  
> 日期：2026-11-24  
> 技术栈：Go + Gin + GORM（SQLite / PostgreSQL）+ Redis（可选）+ Vue 3（TypeScript / Vite / Pinia / Tailwind CSS / Naive UI）

---

## 1. 项目定位与参考取舍

`emby-lite` 是一个**轻量、纯直连/302 播放的 Emby API 兼容媒体服务器**。它面向个人 NAS、家庭共享与小规模多用户场景，核心目标是用一个 `CGO_ENABLED=0` 静态单二进制（内嵌 Vue 3 前端），同时提供**高兼容度的 Emby 协议服务**与**现代化 Web 管理/浏览后台**。

### 1.1 核心边界

- **播放定位**：仅做**本地文件 HTTP Range（206）直出**与 **`.strm` / 远程源 302 重定向**，不做服务端视频转码、转封装或 HLS 切片。主打 Infuse、VidHub、SenPlayer、Fileball、Yamby、AfuseKt、Emby 官方客户端等第三方播放器。
- **媒体源边界**：聚焦本地挂载目录与 `.strm` 文件，不做下载器/PT 订阅或网盘目录直挂；内置可配置的 **STRM 302 解析管线（`internal/strm302`）**，支持按有序规则对 `.strm` 内网/中间服务 URL 执行重写、有界 HTTP 302 跟随与 OpenList/AList API（`/api/fs/get`）直链解析。
- **运行时形态**：Go 主程序保持 `CGO_ENABLED=0` 静态单二进制（内嵌前端，无 Node 依赖）；当外部依赖能带来更好性能或能力时允许引入（Docker 镜像内置 `ffmpeg` / `ffprobe`）：媒体探测优先走纯 Go 容器头快探，冷门容器由 `ffprobe` 兜底；无本地/在线元数据的影片对照 Jellyfin 实现 `ffmpeg` 容器内嵌封面提取与视频截帧（`thumbnail=n=24` + HDR 色调映射），缩放缓存由纯 Go 图片管线完成。
- **部署弹性**：开箱即用的单容器 SQLite 起步，无缝升级到 PostgreSQL 与可选 Redis 热缓存。

### 1.2 参考项目取舍矩阵

| 参考来源 | 借鉴的核心设计 | 主动舍弃的部分 |
| --- | --- | --- |
| **go-emby（公开仓库 + 镜像分析）** | Emby 双前缀（`/` + `/emby`）与多鉴权头兼容、游标分页与客户端回归细节、自研 `nativeprobe` 探测、增量扫描 v2、权限组与设备播放租约、虚拟库/组合库、拼贴封面、片头片尾标记、Emby SQLite 迁移、受限文件管理 `/api/files`、Fast Path 扩展点 | 商业授权码 `licensesdk`、CGO 动态链接（`libvips` + `mattn/go-sqlite3`）、小雅专属同步、内置自更新器 |
| **LMBY** | 零改名接管 Emby 目录、增量移动识别（文件指纹）、本地 NFO/图片绝对优先、`provider_cache` 持久化缓存、自动打分 + 低分人工匹配队列、**手工编辑字段锁定**、DB 持久化任务队列 + SSE 实时进度、首启初始化向导、审计日志 | 仅限纯 Web 播放、ffmpeg 硬件转码与直播电视模块 |
| **MediaStationGo** | Gin + GORM + `glebarez/sqlite`（无 CGO）+ PostgreSQL 双库适配、可选 Redis 热缓存、三档 Docker Compose（SQLite / PG / PG+Redis）部署体验、双库原生备份与恢复 | qBittorrent 下载/PT 订阅、网盘直挂（115/CD2/OpenList）、OpenSearch 重组件 |

---

## 2. 技术栈与关键依赖

| 层级 | 选型 | 说明 |
| --- | --- | --- |
| 后端语言 & Web | Go 1.24+、`gin-gonic/gin` | 高性能路由、中间件清晰，支持大小写宽容与 `/emby` 双前缀分发 |
| ORM & 数据库 | `gorm.io/gorm`、`glebarez/sqlite`（纯 Go，基于 `modernc.org/sqlite`）、`gorm.io/driver/postgres`（`pgx/v5`） | 全程 `CGO_ENABLED=0`；Emby 旧库迁移也复用纯 Go SQLite 驱动 |
| 缓存层（可选） | `redis/go-redis/v9` + 进程内 LRU/TTL（降级实现） | 统一 `CacheStore` 接口，未配置 Redis 时无缝退化为内存缓存 |
| 媒体探测 | 自研 `internal/nativeprobe`（纯 Go MP4/MKV/AVI/TS + 有界 HTTP Range）+ `ffprobe` 兜底 | 纯 Go 快探覆盖主流封装，`ffprobe` 兜底冷门容器与内嵌附件流探测 |
| 图片流水线与封面提取 | 标准库 `image` + `golang.org/x/image` + 纯 Go WebP 解码 + 磁盘内容寻址缓存 + `ffmpeg` 封面提取（`internal/image/video_extractor.go` + `internal/cover`） | 支持按需缩放、ETag/304、媒体库拼贴封面；对照 Jellyfin 支持按媒体库配置元数据/图片获取源及优先级（默认关闭内嵌提取与截帧，开启后仅对无封面本地视频按顺序提取） |
| 鉴权与加密 | `golang.org/x/crypto/argon2`（口令哈希）、HMAC-SHA256（图片签名 Tag / 游标签名）、AES-GCM（敏感设置加密存库） | 密钥与 API Token 只写不回显 |
| 配置与日志 | `log/slog`（结构化日志 + 文件滚动）、YAML/TOML 配置 + 环境变量覆盖 | 优先级：内置默认 < 配置文件 < 环境变量 < 管理后台动态设置 |
| 前端 | Vue 3 + TypeScript + Vite + Pinia + Vue Router + Tailwind CSS + Naive UI 2.45 | **Naive UI 原生扁平视觉体系**（2026-12-04 重构，取代原「Glacial Glass 拟态毛玻璃」）：Naive 为颜色权威源，`GlobalThemeOverrides` 统一主色与圆角，`style.css` 只保留页面画布与少量自绘卡片的语义 CSS 变量；三态主题（浅色/深色/跟随系统，默认跟随系统）带首帧内联脚本防闪烁；统一断点阶梯 640/768/1024/1280/1536/1920/2560，媒体墙宽至 2560px 而表单内容收窄；Tailwind 仅用于布局类（颜色类由 ESLint `vue/no-restricted-syntax` 强制禁止）；完整 a11y 底线（`:focus-visible` 焦点环、`aria-label`、命令面板 `aria-modal`+焦点陷阱、`prefers-reduced-motion` 降级）；`unplugin-auto-import` + `unplugin-vue-components` 按需引入、`unplugin-icons`（lucide）统一图标；含 Ctrl+K 实时搜索、无限滚动多维筛选、`/api/web/home` 聚合与前端 SWR 缓存；产物通过 `go:embed` 内嵌二进制 |

---

## 3. 目录结构规划

新项目独立存放在工作区子目录 `emby-lite/` 下，现有参考目录保持只读互不干扰：

```text
emby-lite/
├── cmd/
│   └── emby-lite/
│       └── main.go                 # 入口（serve / migrate / backup / restore 子命令）
├── internal/
│   ├── config/                     # 配置加载（默认 / 文件 / 环境变量 / 动态设置）
│   ├── database/                   # GORM 初始化（SQLite/PG）、迁移执行、方言能力检测
│   ├── cache/                      # CacheStore 接口（Redis 实现 + 内存 LRU 降级）
│   ├── model/                      # GORM 实体定义（全部核心表）
│   ├── repository/                 # 数据访问层 + SQLite(FTS5) / PG(pg_trgm) 方言查询
│   ├── auth/                       # 密码哈希、Emby 多形态 Token/APIKey 解析、权限范围、设备租约
│   ├── emby/                       # Emby 协议层（DTO 组装、游标编解码、路由适配器、客户端兼容）
│   ├── playback/                   # PlaybackInfo 协商、本地 Range 直出、STRM 302 收口、Fast Path 接口、下载开关
│   ├── strm302/                    # 可配置 STRM 302 解析管线（URL/路径重写、有界 HTTP 302 跟随、OpenList/AList API、CacheStore+singleflight 缓存、可选流式反代兜底）
│   ├── scanner/                    # 增量扫描 v2（指纹、移动识别、命名解析、目录依赖、NFO/外挂字幕发现）
│   ├── nativeprobe/                # 纯 Go 容器头解析（MP4/MKV/HDR/音轨/字幕/蓝光 ISO UDF+MPLS + STRM Range）+ ffprobe 兜底
│   ├── netproxy/                   # 全局按域名分流 HTTP/SOCKS5 代理、generate_204 延迟测试与自定义局域网发现地址
│   ├── mediainfo/                  # MediaInfoKeeper 兼容 -mediainfo.json 持久化、路径模板/:ro 回退、预加载/诊断与批处理
│   ├── introskip/                  # 片头片尾全链路（章节 OP/ED 映射、IntroDB/TheIntroDB、播放快进打标、FFmpeg 音频指纹引擎）
│   ├── enhance/                    # 浏览/播放展示美化、跨库非破坏性虚拟多版本、受控白名单深度删除与一键数据库维护
│   ├── logging/                    # 4000 条内存环形日志缓冲、slog 来源黑名单与倒序 /System/Logs
│   ├── discovery/                  # Emby UDP 7359 局域网发现响应器（支持自定义地址与 BLOCKED）
│   ├── scraper/                    # 元数据 Provider 接口、NFO 读写、TMDB 中文回退/剧集组/缺失集、豆瓣中文角色、最近刷新、人工匹配、字段锁定
│   ├── image/                      # 图片管线（签名校验、按需缩放、磁盘缓存、媒体库拼贴封面）
│   ├── task/                       # DB 持久化任务队列、Worker 池、SSE 事件总线
│   ├── files/                      # 受限 Web 文件管理（路径越界/符号链接防御）
│   ├── migration/                  # Emby 旧 SQLite 库导入（用户/收藏/进度/媒体映射预览与执行）
│   ├── backup/                     # SQLite/PG 原生快照与可移植 JSON/ZIP 备份恢复
│   ├── audit/                      # 管理员操作审计日志
│   └── server/                     # Gin 引擎装配、中间件（CORS/限流/恢复/前缀重写）、路由注册
│       ├── emby_routes.go          # / 与 /emby/* 兼容路由
│       ├── admin_routes.go         # /api/admin/* 管理后台接口
│       ├── web_routes.go           # /api/web/* Web 客户端补充接口（初始化向导、SSE、外部播放器等）
│       └── file_routes.go          # /api/files/* 受限文件管理接口
├── migrations/                     # 版本化 SQL 迁移（common / sqlite / postgres）
├── web/                            # Vue 3 + Vite + TS 前端源码
│   ├── src/
│   │   ├── api/                    # Axios/Fetch 封装（Emby API + Admin API + SSE）
│   │   ├── stores/                 # Pinia stores（auth / library / tasks / theme / player）
│   │   ├── layouts/                # 媒体消费端布局 / 管理后台布局
│   │   ├── views/
│   │   │   ├── media/              # 首页、海报墙、剧集详情、人物、搜索、收藏、Web 直出播放器
│   │   │   └── admin/              # 控制台、库管理、虚拟库与封面、扫描/任务、刮削与人工匹配、
│   │   │                           # 元数据编辑、片头片尾、用户/权限组/设备、文件管理、备份/迁移、设置/日志
│   │   └── components/             # 海报卡、外部播放器调起器、目录选择器、元数据字段锁组件等
│   └── embed.go                    # go:embed dist/*
├── deploy/
│   ├── Dockerfile                  # 多阶段构建（Node 构建前端 → Go 静态编译 → Alpine/Distroless 运行）
│   ├── docker-compose.sqlite.yml   # 单容器 SQLite 档（零外部依赖）
│   ├── docker-compose.pg.yml       # PostgreSQL 档
│   └── docker-compose.redis.yml    # PostgreSQL + Redis 档
├── docs/
│   └── ARCHITECTURE.md             # 本文档
├── go.mod
└── Taskfile.yml / Makefile
```

---

## 4. 核心数据模型与双库（SQLite / PostgreSQL）设计

所有表主键采用稳定字符串 ID（UUIDv7 / 规范化 32 位 hex，兼容 Emby 客户端对 `ItemId`/`UserId` 的格式预期），时间字段统一存储 UTC Unix 毫秒或 RFC3339 时间戳，避免双库时区行为分歧。

### 4.1 核心表分组总览

| 分组 | 核心表 | 关键字段与职责 |
| --- | --- | --- |
| **用户与权限** | `users` | `id`, `username`, `display_name`, `password_hash`(argon2id), `is_admin`, `is_primary_admin`, `permission_group_id`, `max_devices`, `can_download`, `can_view_hidden`, `disabled`, `expires_at` |
| | `permission_groups` | `id`, `name`, `description`, `allow_playback`, `allow_download`, `max_devices`, `max_concurrent_streams`, `can_view_hidden` |
| | `group_libraries` / `user_libraries` | 组级与用户级媒体库访问白名单（用户显式规则优先于权限组） |
| | `tokens` | `id`, `token_hash`, `user_id`, `device_id`, `device_name`, `client`, `expires_at`, `last_used_at` |
| | `api_keys` | `id`, `name`, `key_hash`, `created_by`, `created_at`（仅限工具查询与标准管理兼容，不可调用 `/api/admin/*` 与个人写状态） |
| | `user_devices` | `user_id`, `device_id`, `device_name`, `client`, `ip`, `first_seen_at`, `last_seen_at`, `blocked` |
| | `user_avatars` | `user_id`, `mime`, `data`（BLOB/BYTEA）, `revision` |
| **媒体库与虚拟库** | `libraries` | `id`, `name`, `kind`（movies/tvshows/mixed/boxsets）, `paths_json`（支持多根路径）, `hidden`, `auto_merge_versions`（多版本自动合并）, `auto_group_series`（跨目录剧集自动合并，对应 Emby `EnableAutomaticSeriesGrouping`）, `sort_order`, `scan_schedule`, `cover_revision`, `status`, `last_scanned_at` |
| | `virtual_libraries` | `id`, `name`, `rule_json`（按类型/标签/库组合/最近添加等动态规则）, `sort_order`, `enabled`, `cover_revision` |
| | `library_covers` | `library_id`, `kind`（custom/collage）, `mime`, `data`, `revision`, `source_hash` |
| **媒体条目与源** | `items` | `id`, `library_id`, `parent_id`, `series_id`, `season_id`, `type`（Movie/Series/Season/Episode/Folder）, `name`, `original_name`, `sort_name`, `pinyin_initials`, `overview`, `year`, `premiere_date`, `season_num`, `episode_num`, `community_rating`, `official_rating`, `runtime_ticks`, `provider_ids_json`, `dir_path`（`Folder` 的目录路径，也是子树前缀匹配依据）, `scan_key`（`folder:<库ID>:<目录>` 与 `movie:`/`episode:`/`series:`/`season:` 前缀区分来源）, `added_at`, `random_key`, `soft_deleted_at` |
| | `media_sources` | `id`, `item_id`, `source_type`（local/strm）, `path`, `strm_url`, `file_size`, `file_mtime`, `fingerprint`（移动识别）, `version_label`（支持同电影多版本如 4K/1080p）, `container`, `video_codec`, `hdr_type`, `probe_json`（音轨/内封字幕/码率）, `probed_at` |
| | `media_subtitles` | `id`, `media_source_id`, `item_id`, `stream_index`, `is_external`, `path`, `language`, `title`, `codec`（srt/ass/ssa/vtt）, `is_default`, `is_forced` |
| **元数据与人工干预** | `item_genres` / `item_tags` | 规范化多对多关联，支撑 Emby `/Genres`、`/Tags`、`/Items/Filters2` 高效筛选 |
| | `people` / `item_people` | 演职员档案（`tmdb_id`, `name`, `thumb_path`）与条目角色关联（Actor/Director/Writer） |
| | `item_metadata_locks` | `item_id`, `locked_fields_json`（字段级锁定，自动刮削/NFO 重扫不覆盖）, `override_json`, `revision` |
| | `scrape_match_queue` | `id`, `item_id`, `status`（pending/resolved/ignored）, `candidates_json`（候选与打分明细）, `best_score`, `updated_at` |
| | `provider_cache` | `provider`（tmdb）, `cache_key`, `payload_json`, `expires_at`（重刮零 API 调用） |
| | `item_images` | `id`, `item_id`, `kind`（Primary/Backdrop/Thumb/Logo/Banner）, `index_num`, `source_type`（local/remote/upload）, `source_ref`, `tag`（内容摘要）, `width`, `height` |
| **播放、进度与跳过** | `user_data` | `user_id`, `item_id`, `played`, `position_ticks`, `play_count`, `is_favorite`, `last_played_at`, `hide_from_resume` |
| | `playback_leases` | `play_session_id`, `user_id`, `device_id`, `item_id`, `media_source_id`, `position_ticks`, `is_paused`, `expires_at`（无 Redis 时落库，有 Redis 时主写 Redis） |
| | `intro_markers` | `id`, `series_id`, `season_num`, `item_id`, `intro_start_ticks`, `intro_end_ticks`, `credits_start_ticks`, `source`（manual/nfo/imported）, `confidence`, `updated_at` |
| **扫描、任务与运维** | `scan_files` | `library_id`, `path`, `dir_path`, `size`, `mtime`, `fingerprint`, `dep_hash`（同目录 NFO/图片/字幕变更感知）, `item_id`, `last_scan_run` |
| | `background_tasks` | `id`, `type`（scan/scrape/probe/cover/backup/migrate_emby）, `status`, `priority`, `payload_json`, `progress`, `total`, `message`, `error`, `created_at`, `started_at`, `finished_at` |
| | `settings` | `key`, `value`, `encrypted`（bool）, `updated_at` |
| | `audit_logs` | `id`, `user_id`, `action`, `target_type`, `target_id`, `detail_json`, `ip`, `created_at` |

### 4.2 SQLite 与 PostgreSQL 方言策略

- **SQLite 模式（单容器起步）**：
  - 连接参数默认启用 `WAL`、`busy_timeout=5000`、`foreign_keys=ON`、`synchronous=NORMAL`；写操作通过轻量读写分离连接配置（单写连接池防 `SQLITE_BUSY`）。
  - 中文与模糊搜索：创建独立虚拟表 `items_fts`（FTS5，结合中文二元组切词 + 拼音首字母列 `pinyin_initials`），配合 `LIKE` 兜底。
- **PostgreSQL 模式（多用户高并发）**：
  - 启动时检测 UTF-8 编码并尝试启用 `pg_trgm` 扩展（若无权限则自动降级为 `ILIKE` + 索引，并记录告警）。
  - 搜索结合 `pg_trgm` 相似度 + `pinyin_initials` + 多字段权重排序。
- **Repository 方言隔离**：
  - 90% 的基础 CRUD 与简单查询复用统一 GORM 代码；
  - Emby `/Items` 复杂筛选 + 签名游标分页 + 全文/中文搜索封装在 `internal/repository/browse_dialect.go`，通过 `Dialect`（`sqlite` / `postgres`）显式分发，确保两种库查询语义一致且走对索引。

---

## 5. 缓存（可选 Redis）与异步任务架构

### 5.1 统一 `CacheStore` 分层

```text
                ┌──────────────────────────────┐
                │      CacheStore Interface    │
                │  Get / Set / Del / DelPrefix │
                │  IncrWithTTL / AcquireLease  │
                └──────────────┬───────────────┘
                               │
              ┌────────────────┴────────────────┐
              ▼                                 ▼
   [未配置 REDIS_URL]                  [已配置 REDIS_URL]
   MemoryCache (分片 LRU + TTL)        RedisCache (go-redis/v9)
   单进程零依赖，自动清理过期键          多用户热缓存 + 精确租约与限流
```

**缓存覆盖场景**：
1. 认证 Token / API Key 校验结果短缓存（权限变更或登出时主动按前缀失效）。
2. Emby 热点只读接口（`/Views`、`/Items/Latest`、`/Items/Counts`、`/Genres`）按 `user_id + library_revision` 缓存，扫库或元数据变更时递增 `library_revision` 自动失效。
3. 登录失败限流计数器（按 IP + 用户名滑动窗口）。
4. 活跃播放设备租约（`playback_leases`）与 STRM Fast Path 解析结果短缓存。

### 5.2 DB 持久化任务队列 + SSE 事件流

- 所有耗时作业（全量/增量扫库、定向刷新、TMDB 批量刮削、媒体探测、封面拼贴、备份/迁移）统一写入 `background_tasks` 表，支持**任务去重、优先级、取消、重启恢复**。
- HTTP 入口只负责入队（例如 Emby 迁移返回 `202 + task_id`），长任务不在请求生命周期内执行，因此浏览器关闭、页面刷新或反向代理超时都不会打断作业；`GET /api/admin/tasks/:id`、`GET /api/admin/tasks` 与 `/api/admin/tasks/events`（SSE）三种读法都指向同一行任务记录。
- 进程内多分组 Worker 池按任务类型限制并发（例如扫描串行/按库互斥，TMDB 刮削受速率限制，探测并发可控），不因 Redis 是否开启而改变持久化语义。
- 任务进度与系统日志通过 `/api/admin/tasks/events`（SSE）实时推送到 Vue 3 前端。

---

## 6. Emby API 兼容矩阵与路由边界

### 6.1 路由前缀与鉴权规范

- **双前缀与大小写宽容**：中间件在进入 Gin 路由前将 `/emby/...` 规范化并兼容大小写路径匹配（保留原始参数值如 `ItemId`、`Cursor`、`Tag` 大小写不变）。
- **多形态凭据解析顺序**：`X-Emby-Token` → `X-MediaBrowser-Token` → `X-Emby-Authorization` / `Authorization` 中的 `Token="..."` → `Authorization: Bearer` → `X-Emby-Api-Key` → Query 参数（`api_key` / `X-Emby-Token` / `X-Emby-Authorization`）。
- **权限一致性**：所有详情、图片、字幕、播放、下载入口均强制校验当前用户的库级可见性与权限组；普通用户不能越权指定他人 `UserId`。

### 6.2 Emby 兼容端点规划

| 模块 | 核心路由（均支持 `/` 与 `/emby` 前缀） | 关键语义 |
| --- | --- | --- |
| **系统与认证** | `GET /health`、`GET /System/Ping`、`GET /System/Info/Public`、`GET /System/Info`、`GET /System/Endpoint`、`GET /Users/Public`、`POST /Users/AuthenticateByName`、`GET /Users/Me`、`GET /Users/:userId`、`POST /Sessions/Logout` | 兼容 JSON 与 Form 登录；`/Users/Public` 返回空数组防枚举；返回稳定 `ServerId` 与协议版本 `4.8.x` |
| **库与浏览** | `GET /Users/:userId/Views`、`GET /Library/MediaFolders`、`GET /Library/VirtualFolders[/Query]`、`GET /Library/SelectableMediaFolders`、`GET /Users/:userId/Items/Root`、`GET [/Users/:userId]/Items`、`GET /Items/:itemId/Children`、`GET [/Users/:userId]/Items/:itemId`、`GET [/Users/:userId]/Items/Latest`、`GET [/Users/:userId]/Items/Resume` | 支持 `ParentId`、`Recursive`、`Ids`、`SearchTerm`、`NameStartsWith`、`IncludeItemTypes`、`SortBy/SortOrder`、`Filters`、`Genres/Tags/Years/PersonIds`、`StartIndex/Limit`、签名 `Cursor` 分页与 `Fields` 按需裁剪；`ParentId` 指向 `Folder` 时按目录作用域返回其直接子项（`Recursive`/`SearchTerm` 走 `dir_path` 前缀覆盖整棵子树），`IncludeItemTypes=Video` 展开为 `Movie,Episode`，`/Items/Filters?ParentId=<文件夹>` 的筛选项也按该目录作用域统计；`SortBy=IsFolder` 遵循 Emby `IsFolderComparer` 的排序意图（真正的目录条目为 0、其它容器为 1、普通媒体为 2），升序时文件夹排在最前；浏览文件夹时若某项的 `dir_path` 就是该目录（Emby `AncestorIds2` 允许多归属）则一并返回，`ChildCount` 按同一口径统计 |
| **剧集与发现** | `GET /Shows/:seriesId/Seasons`、`GET /Shows/:seriesId/Episodes`、`GET /Shows/NextUp`、`GET /Items/:itemId/Similar`、`GET /Movies/Recommendations`、`GET /Items/Counts`、`GET /Persons[/:id]`、`GET /Genres[/:id]`、`GET /Tags[/:id]`、`GET /Items/Filters[2]`、`GET /DisplayPreferences/:id` | 正确按季/集号排序；单集标题遵循 NFO → TMDB zh-CN → 已有名称优先级 |
| **图片与字幕** | `GET/HEAD /Items/:itemId/Images/:type[/:index]`、`GET/HEAD /Persons/:id/Images/:type`、`GET/HEAD /Genres/:id/Images/:type`、`GET/HEAD /Users/:userId/Images/Primary`、`GET/HEAD /Videos/:itemId/:sourceId/Subtitles/:index/Stream.:ext` | 服务端签名 `tag` 作为受限图片凭据（仍校验当前权限）；支持 `maxWidth`/`maxHeight` 与 `ETag/304`；外挂字幕原样输出 `srt/ass/ssa/vtt` |
| **播放与下载** | `GET/POST /Items/:itemId/PlaybackInfo`、`GET/HEAD /Videos/:itemId/stream[.:ext]`、`GET/HEAD /Videos/:itemId/original[.:ext]`、`GET/HEAD /Items/:itemId/Download` | `SupportsDirectPlay=true`、`SupportsDirectStream=true`、`SupportsTranscoding=false`；本地文件走 `http.ServeContent` Range/206；STRM 走 302（支持 Fast Path Hook）；`/Download` 默认关闭，按用户/权限组 `can_download` 放行；所有转码/HLS 路径返回 400 |
| **进度与状态** | `POST /Sessions/Playing`、`POST /Sessions/Playing/Progress`、`POST /Sessions/Playing/Stopped`、`POST /Sessions/Capabilities[/Full]`、`GET/POST /Users/:userId/Items/:itemId/UserData`、`POST/DELETE /Users/:userId/PlayedItems/:itemId`、`POST/DELETE /Users/:userId/FavoriteItems/:itemId`、`POST /Users/:userId/Items/:itemId/HideFromResume`、`DELETE /Items[/:itemId]/Resume` | Emby ticks（`1s = 10,000,000 ticks`）；旧会话/延迟停止保护；进度心跳维持设备租约；支持片头片尾标记（通过 `Chapters` / 兼容字段向客户端暴露） |
| **标准管理兼容** | `GET /Users[/Query]`、`POST /Users/New`、`POST /Users/:id/Policy`、`GET/POST /Users/:id/Configuration`、`POST /Users/:id/Password`、`DELETE /Users/:id`、`GET /Sessions`、`GET /ScheduledTasks`、`POST /Library/Refresh`、`POST /Items/:id/Refresh`、`DELETE /Items/:id` | 允许常用第三方工具/客户端调用刷新与会话查询；保护首位主管理员不被误删或降权 |
| **合集（BoxSet）** | `POST /Collections?Name=&Ids=`、`POST /Collections/:collectionId/Items?Ids=`、`DELETE /Collections/:collectionId/Items?Ids=`、`GET [/Users/:userId]/Items?CollapseBoxSetItems=true` | 仅管理员/API Key 可写；合集库（`kind=boxsets`）为虚拟库，首次创建合集时按需建立，无物理目录；成员添加幂等，未知条目/合集返回 404，缺少 `Name` 返回 400；`CollapseBoxSetItems` 把属于可见合集的电影/剧集替换为合集条目（搜索、`Ids`、继续观看、收藏/已看筛选与以合集为 `ParentId` 的浏览不折叠） |

### 6.3 扩展接口边界

- `/api/web/*`：面向 Vue 3 消费端的轻量增强接口（初始化状态/向导、任务 SSE、片头片尾读取、外部播放器直链生成）。
- `/api/admin/*`：仅限管理员 Session（拒绝普通用户与 API Key），覆盖媒体库、虚拟库、封面、扫描/任务、TMDB 刮削与人工匹配、元数据编辑与字段锁、片头片尾、用户/权限组/设备、Emby 迁移、备份恢复、系统监控与审计日志。
  - 片头片尾标记管理（`/api/admin/intro-markers*`）按「可读身份」设计：列表把 `series_id`/`item_id` 解析成剧集名与 `SxxExx` 单集名，返回 `title`/`scope`（season/episode/movie）/`series_name`/`episode_name`/`library_name` 等派生字段，并支持 `q` 名称搜索、`scope`/`source`/`library_id` 过滤与 `offset`/`limit` 分页；`GET /intro-markers/targets` 提供按名称检索的可选目标（剧集/电影/单集），`GET /intro-markers/sources` 只回传库中实际存在的来源值。新增标记时服务端校验目标存在且类型合法，并回填 `series_id`/`season_num`，避免产生永不生效的孤儿标记。
- `/api/files/*`：仅限管理员 Session 的受限文件管理（`GET /api/files`、`rename`、`mkdir`、`move`、`upload`、`download`），严格校验配置白名单根目录与 `filepath.EvalSymlinks` 防穿越。

---

## 7. 关键子系统设计要点

1. **增量扫描 v2（零改名接管 Emby 目录）**：
   - 借鉴 `LMBY` 与 `go-emby` 的 `scan_v2`：按 `(path, size, mtime)` 快速跳过未变更文件；目录内 NFO/海报/字幕变更通过 `dep_hash` 精确触发单目录增量刷新；支持通过文件指纹识别「文件移动/重命名」而不丢失观看进度、收藏和人工锁定字段。
   - 命名解析器兼容常见 Emby/TMM/MoviePilot 目录结构（电影目录、多版本命名、剧集 `Season XX` / `第X季` / `第一季` / `S01E01` / 特别篇 `Season 00` / 特别篇 / 合集），并在扫描、刮削与旧库迁移后通过统一合并引擎 `ConsolidateLibrary` 自动合并跨文件夹同剧集（含跨目录分季聚合）及同片/同集多版本源，同时兼容 Emby `POST /Videos/MergeVersions` 与 `DELETE /Videos/:id/AlternateSources` 手动合并/拆分。
   - 目录条目（`Folder`）：扫描在写影视条目之前先把库内目录（含媒体库配置的物理根目录，物理根目录永不因单片折叠）物化为可浏览的 `Folder`（`internal/scanner/folders.go`），使 `ParentId=<文件夹>` 返回该目录自己的子项而不是整个库的影视列表；单片目录按 Emby `CollapseSingleItemFolders` 语义折叠为影片本身（已有 Folder 行不会被收回），剧集/季容器目录由 `Series`/`Season` 条目代表因此不建 Folder（含对既有误建季目录 `Folder` 行的回收），刮削器遗留目录（`metadata`、`ps3_update`、`ps3_vprm`、`subs`、`.wd_tv`、`.snapshots`、`TempRec` 等，见 `IsIgnoredDirName` 与 Emby `IgnorePatterns`）不参与扫描与迁移，服务启动时会先通过 `CleanupInvalidFolders` 自动软删旧版残留的无效 `Folder` 行，再通过 `EnsureLibraryRootFolders` 为既有数据库补齐各媒体库物理根目录 `Folder`（`parent_id=''`）并批量把仍直挂库根的 `Folder`/`Series`/`Movie` 重挂到对应目录树并递增库 revision；扫描末尾也会通过 `reparentExistingItems` 修复压平层级，`scan_key` 固定为 `folder:<库ID>:<目录>` 以便增量扫描与迁移共用；目录被删除时按 `dir_path` 在扫描作用域内软删对应 Folder（局部扫描不误删作用域外的行）。Emby 浏览接口对多路径库非递归查询返回配置的物理根目录，单路径库透明展开其根下直接子项；无自有封面的 `Folder` 自动继承子/后代条目的 `PrimaryImageItemId`/`PrimaryImageTag`（`/Items/:id/Images/Primary` 亦回退到后代海报）；浏览时除 `parent_id` 命中的直接子项外，还会返回 `dir_path` 等于该目录的 `Movie`/`Episode`（对应 Emby `AncestorIds2` 多归属语义）。
2. **原生媒体探测（`internal/nativeprobe`）**：
   - 纯 Go 解析 MKV/WebM（EBML）与 MP4/MOV（ISO BMFF）容器头，提取时长、分辨率、视频编码、HDR（HDR10/DV/HLG）、音轨语言/声道、内封字幕流。
   - 对 `.strm` 远程链接采用**有界 HTTP Range 请求**（例如仅读头部 + 尾部小块字节）探测，绝不下载整片，且可通过开关关闭或延迟到首次 `PlaybackInfo` 后台异步探测。
   - 若系统环境检测到可用 `ffprobe` 且设置允许兜底，对原生解析器不支持的冷门容器（如 AVI/MPEG-TS/ISO）自动调用 `ffprobe`。
3. **刮削与人工干预流水线**：
   - 严格优先级：**手工锁定字段 > 本地 NFO / 本地图 > TMDB 刮削缓存 > 文件名解析**。
   - TMDB 原始 JSON 响应持久化写入 `provider_cache`，重刮不重复消耗配额；支持配置自定义 TMDB API Mirror / HTTP 代理。
   - 自动匹配打分器综合标题相似度（繁简折叠 + 中英文别名）、年份、集数/时长；高于阈值自动入库，低于阈值进入 `scrape_match_queue` 供管理员在后台并列对比海报与候选详情一键选定。
4. **直连播放与可配置 STRM 302 解析管线（`internal/strm302`）**：
   - 仅当 `.strm` 命中已启用规则时由服务端发起上游解析（防任意内网 SSRF），未命中规则的 `.strm` 维持 `DirectResolver` 原 URL 302。
   - **客户端收口**：命中规则的 `.strm` 在 `PlaybackInfo` 与 `ItemDTO` 轻源路径中隐藏上游内网地址（以 `Protocol="File"` + 本地 `.strm` 路径输出），强制 Infuse/VidHub/SenPlayer/Yamby 等客户端统一经 `/Videos/:id/stream`（及 `/original`、`/Download`）触发 302。
   - **解析链路**：按序匹配前缀/正则规则，支持 URL 规范化（防中文未编码与双重编码）、URL 重写、有界 HTTP 302 跟随（`Range: bytes=0-0` + 跳出上游/私网到达公网 CDN 即停）与 OpenList/AList `POST /api/fs/get`（Token/密码 AES-GCM 加密存库只写不回显）；默认透传客户端 `User-Agent` 与 `X-Forwarded-For`；上游直接返回 `200/206` 时默认不中转，仅规则显式开启 `allow_proxy_fallback` 时流式反代兜底。
   - **防风控缓存与探测联动**：复用 `CacheStore`（Redis/内存）+ `singleflight` 合并突发 Range 并发请求，Key 绑定 `rule_id + url + UA`（开启透传 UA 时），TTL 结合 URL 过期参数自动截断；异步 `ProbeLibrarySources(includeSTRM=true)` 按独立并发上限复用解析管线并传递一致 UA；播放期默认读库 `strm_url`，支持可选 `read_disk_on_play` 实时读盘回退；管理后台提供规则配置、清空缓存与在线逐跳测试解析（`/api/admin/strm302/*`）。
   - 实际取流前执行三层校验：库级可见性 → 账号/组播放权限 → 同时播放设备租约上限。
5. **媒体库拼贴封面与图片管线**：
   - 纯 Go 按需缩放（Lanczos/CatmullRom）并落盘内容寻址缓存目录（可随时安全清空重建）。
   - 支持为物理库与虚拟库自动选取代表海报合成拼贴封面，或管理员上传自定义封面，带版本 `revision` 避免客户端旧图缓存不刷新。
6. **Emby 旧库迁移与双库备份**：
   - 迁移模块用纯 Go SQLite 驱动只读打开旧 Emby `users.db` / `library.db`（或兼容数据库），提供「预检报告（匹配到的用户/媒体/观看记录数量）→ 确认导入」两步流程，不修改源文件。
   - 确认导入不会在 HTTP 请求里执行：`POST /api/admin/migration/emby/import` 只做入队并返回 `202 + task_id`，真正的导入由 `internal/task` 的 `migrate_emby` worker 执行（与大库扫描同一条 DB 持久化队列），因此关闭或刷新浏览器不会中断迁移，服务重启后未完成的任务也会被恢复。进度按「已读取 → 媒体库 → 影视条目 → 用户 → 观看进度」阶段回调（限流 400ms 落库一次，避免数万条 UPDATE），前端用 `GET /api/admin/tasks/:id` 轮询或经 SSE 显示条目级进度，`POST /api/admin/tasks/:id/cancel` 在当前阶段结束时（条目/用户/观看记录的循环内）响应取消。
   - 写入策略按批事务 + upsert：条目在内存里攒满 500 条后在一个事务里完成「items 批量 upsert（`ON CONFLICT(scan_key) DO UPDATE`）→ 只为命中已有行时清理 `items_fts` 再批量插入 → 分类整体删除后 `CreateInBatches` → 媒体源/图片 upsert」；存在性判断由一次性装载 `items(id, scan_key)` 建 map 取代逐条 `First`，写入失败时整批回退成逐行重试并计入 `items_failed`/`watch_failed`（完成消息会提示，不再静默丢行）。视频与图片探测走 `mediaProbeCache`：同一目录的 `ReadDir` 结果与文件 `Stat` 结果在 5 分钟 TTL 内复用，避免几百集同目录剧集重复列目录。实测 58313 条目库由 2 分 30 秒降至约 35 秒，逐行比对迁移产物的 items/媒体源/分类/观看记录/FTS 内容与旧实现完全一致。
   - 同时兼容两代库结构：Emby 4.8 及更早的 `TypedBaseItems`（文本类型名 + `TopParentId`/`SeriesId`/`SeasonId` 列），与 Emby 4.9+ 的 `MediaItems`（数字 `type` 枚举，媒体库是 `type=4` 的 CollectionFolder、目录与分类/工作室全部走 `ItemLinks2`，无父级/剧集列）。后者按 `ItemLinks2` Type 8 还原库路径、Type 2/3 还原分类与工作室，父级链推导剧集/季层级并按最长库路径前缀（缺失路径的季继承上级）归属媒体库，`LocalUsersv2.data` JSON 读取用户名、`UserDataKeys2` 关联 `UserDatas` 还原观看进度；Emby 密码为加密存储无法迁移，导入后统一使用默认密码并在预检报告中提示。
   - 目录层级（Emby `type=3` / 文本 `.folder`）也按 `Folder` 条目迁移：Folder 先于影视条目写入（按 `dir_path` 深度排序）以便父级可解析，路径等于某个媒体库根的 Folder 以 `parent_id=''` 保留为物理根目录（其直接子项挂在该根 Folder 下），`scan_key` 复用扫描器的 `folder:<库ID>:<目录>` 命名，因此迁移后的库再次扫描会接管这些条目而不是重复创建；`Series`/`Movie` 的 `parent_id` 指向映射后的 Folder，保证迁移后点开文件夹看到的是该目录自己的内容。
   - 备份支持 SQLite 在线备份（`.db`）、PostgreSQL `pg_dump`（有客户端时）或**通用可移植 JSON/ZIP 归档**（支持 SQLite ↔ PostgreSQL 跨库迁移）。
7. **合集（BoxSet）与自动归类（`internal/collections`）**：
   - **数据来源**：`items` 新增 `collection_name` / `collection_tmdb_id` 两列；扫描时由 NFO `<set>`（Kodi `<set><name>` 与旧版纯文本两种形态）填充，TMDB 刮削命中 `belongs_to_collection` 时覆盖；重扫时若本次未解析到合集名则保留已有值，避免丢失。
   - **归类规则**：`AutoCollect` 仅处理开启 `auto_add_to_collection` 的电影库，按合集名分组，同组电影数 ≥ 2 才创建 BoxSet（对齐 Jellyfin `CollectionPostScanTask`），已有同名合集则只补成员，重复执行为空操作；合集库不存在时自动创建。
   - **触发时机**：扫描完成、刮削完成、以及库选项由关闭改为开启时（异步补跑）；新建/补充的合集通过 `Service.RefreshBoxSets` 向 TMDB `/collection/{id}`（缺 ID 时 `/search/collection`）拉取简介与海报。
   - **客户端折叠**：`CollapseBoxSetItems=true` 时列表查询对成员条目做 `NOT EXISTS box_set_items` 过滤并并入对应合集条目，仅作用于用户可见库。

---

## 8. Vue 3 前端信息架构与路由规划

前端分为 **媒体消费端**（暗色影视风，类似 Emby/Infuse 体验）和 **管理控制台**（基于 Naive UI 的侧栏上下文切换二级导航后台，一级菜单永久冻结为 6 大领域，见 `docs/adr/0001-frozen-admin-taxonomy.md`），通过 `go:embed` 静态嵌入后端。

### 8.1 路由结构

| 分区 | 路由 | 页面功能 |
| --- | --- | --- |
| **引导与认证** | `/setup`、`/login` | 首启管理员初始化向导（仅空库可见）、登录页 |
| **媒体消费端** | `/` | 首页（继续观看＝合并「接下来观看」的横版卡片、我的媒体库/虚拟库、最近添加） |
| | `/library/:id` | 海报墙（多维筛选：类型/年份/标签/已看状态、排序、字母索引、虚拟滚动/分页）；`id` 为媒体库时默认递归展示对应媒体条目（与 Emby 客户端主视图一致，并支持切换到「文件夹」浏览），为 `Folder` 时展示该目录子项并提供返回上一级 |
| | `/item/:id` | 电影/剧集详情（海报/背景、演职员、多版本源信息、季/集切换、收藏/已看、播放与外部播放器调起） |
| | `/play/:id` | Web 原生 `<video>` 直出播放器（支持浏览器原生格式 + VTT/ASS 字幕、进度心跳、片头跳过按钮、不兼容时引导调起外部播放器或复制直链） |
| | `/search`、`/favorites`、`/person/:id`、`/profile` | 全局搜索、我的收藏、人物作品页、个人资料/密码/我的设备 |
| **管理控制台** | `/admin/overview` | **概览**（冻结一级直达）：系统 KPI、运行环境引擎能力、图片与热缓存统计清理 |
| | `/admin/media/{libraries,virtual,metadata,files}` | **媒体管理**：物理媒体库 CRUD 与封面拼贴、虚拟库、TMDB 刮削/人工匹配/豆瓣/MediaInfo 持久化、受限 Web 文件管理与深度删除策略 |
| | `/admin/playback/{strm302,intro,display,danmaku}` | **播放与体验**：STRM 302 解析管线与在线测试、片头片尾跳过标记（IntroMarker）与自动检测引擎、播放/详情展示与搜索/跨库多版本、Web 播放器弹幕 |
| | `/admin/access/{users,groups,sessions,api-keys}` | **用户与访问**：用户管理与主屏幕设置、权限组模板、历史设备封禁与活跃播放会话监控、API Key 管理 |
| | `/admin/ops/{tasks,logs,backup,migration}` | **运维监控**：SSE 实时后台任务队列、系统环形运行日志与管理员审计日志、数据库备份恢复与一键维护、Emby 旧库预检与整库迁移 |
| | `/admin/settings/{general,network,notifications}` | **系统设置**：基础配置（服务器名/Emby 元数据目录/监控与定时扫描）、按域名分流代理与 UDP 7359 局域网发现、通知策略与 Webhook（旧 `/admin?tab=*` 路由自动重定向兼容） |

---

## 9. 部署档位与配置优先级

配置加载顺序：**内置默认值 < 配置文件（`config.yaml`）< 环境变量（`DB_TYPE` / `DSN` / `PORT` / `DATA_DIR` 等无前缀命名，兼容旧 `EMBY_LITE_*` 回退）< 后台动态设置（数据库 `settings` 表）**。

| 档位 | Compose 文件 | 组件 | 适用场景 |
| --- | --- | --- | --- |
| **零依赖单二进制** | 直接运行 `./emby-lite serve` | 单文件 + 本地 SQLite | Windows / Linux / macOS 裸机部署 |
| **单容器档（默认推荐入门）** | `deploy/docker-compose.sqlite.yml` | `emby-lite`（内置 SQLite） | 个人 NAS、极低内存占用、一键启动 |
| **标准多用户档** | `deploy/docker-compose.pg.yml` | `emby-lite` + PostgreSQL 17 | 家庭/小圈子共享、大媒体库检索（`pg_trgm`） |
| **高并发缓存档** | `deploy/docker-compose.redis.yml` | `emby-lite` + PostgreSQL 17 + Redis 7 | 多客户端高频刷新、并发播放租约加速 |

---

## 10. 分阶段 Milestone 落地计划

| 阶段 | 目标 | 核心交付物与验收标准 |
| --- | --- | --- |
| **M1：工程骨架与 Emby 最小播放闭环（已完成）** | 跑通「建库 → 扫描本地/STRM → 客户端登录 → 浏览海报 → 直连/302 播放 → 进度保存」 | `emby-lite/` 工程脚手架、Gin + GORM（SQLite/PG 双库迁移）、`CacheStore`（内存 + Redis）、认证与权限基础、基础扫描器（本地视频 + `.strm` + 本地 NFO/图片）、Emby 核心 API（登录/Views/Items/详情/图片/PlaybackInfo/Range 直出 & 302/进度）、Vue 3 初始化向导 + 登录 + 简易海报墙与库管理；**已验收**：端到端测试与单元测试全部通过，`CGO_ENABLED=0` Windows（20.78MB）/ Linux amd64（20.22MB）内嵌前端单二进制编译通过 |
| **M2：增量扫描 v2、原生探测与图片管线（已完成）** | 补齐生产级扫描体验与媒体元信息 | `scan_v2` 增量与移动识别（保留 ItemID 与观看进度）、`internal/nativeprobe`（MP4/MKV + STRM 有界 HTTP Range + 可选 `ffprobe` 兜底）、纯 Go 图片按需缩放 + 内容寻址磁盘缓存 + 清理接口、DB 持久化任务队列 + SSE 实时进度推送、SQLite FTS5 / PG `pg_trgm` 搜索与 HMAC 签名游标分页、可视化目录选择器与 Vue 3 任务/缓存面板；**已验收**：6 个测试包全通过，`CGO_ENABLED=0` 静态单二进制编译通过 |
| **M3：TMDB 刮削、人工干预与元数据体系（已完成）** | 完善的刮削与人工修图/纠偏体验 | TMDB v3/v4 客户端（AES-GCM 加密凭据、镜像/代理支持、`provider_cache` 持久化缓存）、双语二元组匹配打分器 + 低分人工匹配队列（候选海报对比 + 手工搜索 TMDB）、元数据手工编辑 + 字段级锁定（扫描与重刮均严格遵守）+ 可选 NFO 回写、远程图片按需回源缓存、Emby `/Persons` 列表/详情/头像、Vue 3 刮削管理与元数据编辑弹窗；**已验收**：7 个测试包全通过，`CGO_ENABLED=0` 静态单二进制编译通过 |
| **M4：多用户权限、虚拟库、封面与片头跳过（已完成）** | 完整的多用户共享与客户端增强体验 | 权限组 CRUD 与库级白名单、用户权限编辑、设备历史封禁/踢下线与活跃会话终止、虚拟库/组合库（同步接入 Emby Views/Items 并遵守库隔离）、纯 Go 媒体库 16:9 拼贴封面自动生成与自定义封面上传、片头/片尾跳过标记（Emby `Chapters` 兼容 + Web 播放器悬浮跳过按钮）；**已验收**：7 个测试包全通过，`CGO_ENABLED=0` 静态单二进制编译通过 |
| **M5：文件管理、迁移、备份与发布打磨（已完成）** | 完整运维闭环与生产可交付物 | 受限 Web 文件管理（`/api/files/*`，防路径越界/符号链接逃逸）、纯 Go Emby 旧 SQLite 只读迁移向导（预检 + 后台任务异步导入：`202 + task_id` 入队，关闭页面不中断，条目级进度与取消）、SQLite 在线快照 + 跨库可移植 ZIP 备份恢复（SQLite ↔ PostgreSQL）、API Key 最小权限管理与管理员操作审计日志、多架构 `Dockerfile` + 三档 `docker-compose` 与 Vue 3 文件/运维界面；**已验收**：10 个测试包全通过，`CGO_ENABLED=0` 静态单二进制编译通过 |
