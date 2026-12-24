# Emby-Lite

轻量、纯直连 / 302 播放的 Emby API 兼容媒体服务器（`Go + Gin + GORM + SQLite/PostgreSQL + 可选 Redis + Vue 3`）。

## 当前实现状态（M1–M5 全部里程碑已完成）

- **静态单二进制（`CGO_ENABLED=0`）**：内置 Vue 3 + Naive UI 原生扁平界面（三态主题：浅色/深色/跟随系统）前端（`go:embed`），Docker 运行镜像内置 `ffmpeg` / `ffprobe` 用于冷门容器探测与无源数据影片封面提取（宿主机二进制运行未安装 `ffmpeg` 时自动降级跳过截帧）。
- **双数据库 + 可选 Redis**：支持零依赖 SQLite（WAL + FTS5 全文检索，基于无 CGO `glebarez/sqlite`）与 PostgreSQL（`pg_trgm` 模糊检索），可选 Redis 热缓存（未配置时自动降级为进程内 LRU/TTL 缓存）。
- **增量扫描 v2、自动刷新与原生探测**：零改名接管 Emby 目录、文件指纹移动识别（移目录保留条目 ID 与观看进度/收藏）；对照 Jellyfin 实现递归目录实时监控（`fsnotify` + `FileRefresher` 事件防抖合并 + `IgnorePatterns` 与 `.ignore` 过滤 + 局部增量刷新 `ScanPaths`）、全局计划任务（默认 12 小时）与按库独立定时扫描（`scan_schedule`），以及 `/Library/Media/Updated`、`/Library/Movies|Series/Added|Updated`、`/Library/PhysicalPaths`、`/ScheduledTasks/*` 全套入库通知与计划任务接口；自研纯 Go `nativeprobe` 容器头解析（MP4/MKV/HDR/音轨/字幕 + `.strm` 有界 HTTP Range），检测到 `ffprobe` 时自动兜底。
- **TMDB 刮削与人工干预**：AES-GCM 加密凭据（只写不回显 + 连接测试 + 镜像/代理支持）、`provider_cache` 持久化缓存（重刮零 API 调用）、自动打分匹配 + 低分人工匹配队列（并列对比候选海报/手工搜 TMDB）、元数据手工编辑 + 字段级锁定（扫描与重刮均不覆盖锁定字段）与可选 NFO 回写。
- **多用户权限、虚拟库、拼贴封面与片头跳过**：权限组模板与库级白名单、用户独立权限编辑、历史设备封禁/踢下线与活跃播放会话终止；虚拟库/组合库动态规则聚合（同步呈现在 Emby Views 且严守用户库隔离）；纯 Go 媒体库 16:9 拼贴封面自动生成与自定义上传；片头/片尾跳过标记（Emby 客户端 `Chapters` 原生兼容 + Web 播放器悬浮「跳过片头」按钮；后台以剧集名 + `SxxExx` 单集名展示，支持按名称搜索、按范围/来源/媒体库筛选与分页，新增标记可直接搜索剧集/单集选择而无需手填 ID）。
- **运维、迁移与文件管理**：受限 Web 文件管理器（`/api/files/*`，防路径越界与符号链接逃逸）、Emby 旧配置整库迁移向导（纯 Go 无 CGO，自动识别 `root/default` 媒体库 `options.xml`/`.mblink`、`library.db` 影视元数据（`ItemPeople2` 全部演职人员、标签、章节、媒体流/外挂字幕、BoxSet 合集，合集库可像媒体库一样浏览、筛选并查看成员）与层级、`users.db` 用户、用户设置与观看进度/收藏，支持原生完整映射 + `library.db`/`users.db` 原始库快照（`snapshot_dir`），兼容 Emby 4.8 `TypedBaseItems` 与 4.9+ `MediaItems`/`ItemLinks2` 两代库结构，支持路径前缀映射、可视化目录选择与预检报告；确认导入后投递到 DB 持久化后台任务队列执行，关闭或刷新页面不会中断，向导与「后台任务」页均可实时查看条目级进度并随时取消；写入按批事务 + 主键 upsert 合并（每批 500 条一个事务，逐条 `Save` 与存在性查询被替换为一次批量装载主键表），条目视频/图片探测在同一目录内复用 5 分钟缓存，实测 5.8 万条目库由约 2 分 30 秒降到约 35 秒）、可移植 ZIP 跨库备份恢复（支持 SQLite ↔ PostgreSQL）与 SQLite 在线快照、API Key 管理（最小权限隔离 `/api/admin/*`）与管理员操作审计日志。
- **图片管线、按库元数据/图片获取源与后台任务**：纯 Go 按需缩放（`maxWidth`/`maxHeight`）+ 本地/远程图回源内容寻址磁盘缓存 + ETag/304 + 一键清理；对照 Jellyfin 实现**按媒体库独立配置元数据下载器与图片获取程序及优先级**（`local_nfo`、`tmdb`、`local_images`、`embedded` 容器内嵌图提取、`screen_grabber` `ffmpeg` 10% 处 `bwdif`/`scale`/`thumbnail=n=24`/HDR 色调映射截帧与两段重试；默认仅启用本地 NFO/图片与 TMDB，不对常规入库文件执行截帧，按需在「编辑媒体库」中开启后才在扫描/刮削后自动异步补齐或手动触发，优先级严格低于本地伴生图与 TMDB）；DB 持久化任务队列（去重/取消/重启恢复）+ SSE 实时进度推送。
- **Emby API 兼容（对齐 Emby 4.10.2.0）**：支持 `/` 与 `/emby` 双前缀及大小写/多斜杠宽容路由、全套 Emby 鉴权头与查询参数、4.10 `HomeSections` / `Sections/:section/Items` / `MediaSegments` / `Search/Hints` / `Filters2` / `Studios` / `/embywebsocket` 保活、`NameLongIdPair` 整数 ID 与严苛 DTO 类型对齐（适配 Yamby / Infuse / VidHub / SenPlayer / Fileball / AfuseKt）、签名游标分页（`Cursor` / `NextCursor` / `X-Next-Cursor`）、Items 浏览/FTS5/pg_trgm/拼音搜索、剧集季/集/NextUp、人物列表/详情/头像、图片与外挂字幕流、PlaybackInfo、本地 HTTP Range(206) 直出、`.strm` 302 重定向、按用户可控下载开关（默认关闭）、播放进度与收藏/已看状态。

- **首页「继续观看」合并「接下来观看」（v0.3.17+）**：`/emby/Users/:id/Items/Resume` 默认按 Emby 4.10 实测行为合并 NextUp——每部剧只出一条：仍在观看就保留该集，已播完则顺延到下一集未播剧集；`IncludeNextUp=false` 可退回仅进度条目。Web 首页单条 16:9 横版「继续观看」轨道（`web/src/components/WideCard.vue`）。

- **通知与 Webhook（兼容 Emby 4.8+ / MoviePilot）**：管理后台独立「通知与 Webhook」面板支持配置多条出站 Webhook 规则，支持 `multipart/form-data`（表单 `data` 字段）与 `application/json` 两种格式、「查看示例 Webhook 负载」与同步「发送测试通知」（`system.notificationtest`）；覆盖 6 组真实事件树（服务器启动/备份成败、媒体库新增/移除与按剧集分组、播放开始/暂停/取消暂停/停止、用户收藏/已播未播/认证与账号管理、计划任务成败、以及 `POST /Notifications/Admin` 外部通知 API），支持初次建库扫描与迁移导入防洪抑制、用户/媒体库/设备范围过滤，并纳入便携 ZIP 备份恢复。
- **媒体库文件夹浏览（v0.3.24+）**：与 Emby 一致，扫描会为库内目录生成可浏览的 `Folder` 条目（单片目录按 Emby `CollapseSingleItemFolders` 折叠为影片本身），`ParentId=<文件夹>` 返回该目录自己的子项而不是整个媒体库的影视；`IncludeItemTypes=Video` 自动展开为 `Movie,Episode`，`SortBy=IsFolder,...` 文件夹优先排序、`/Items/:id/Children`、`/Items/Filters?ParentId=<文件夹>` 均按目录作用域工作；迁移同步保留 Emby 4.8/4.9 的目录层级（`type=3` / `.folder`），Web 端文件夹卡片可直接点入浏览。v0.3.25 起 `SortBy=IsFolder` 与 Emby `IsFolderComparer` 一致（升序时真正的目录条目排在剧集之前），刮削遗留目录（`metadata` 等）不再被扫描成空文件夹，扫描还会把被旧版迁移压平到库根的剧集/影片重挂回其目录；v0.3.27 起浏览文件夹时除直接子项外还会带出「文件就在该目录、但父级挂在季/剧下」的影片与单集（对应 Emby `AncestorIds2` 的多归属语义），因此从 Emby 迁移来的目录不再出现空壳文件夹，`ChildCount` 也按同一口径统计；v0.3.28+ 起媒体库物理根目录按 Emby 语义物化为顶层 `Folder`（多路径库非递归文件夹页签始终从配置的物理根目录开始展示，无自有封面时自动继承子项海报与 `PrimaryImageItemId`/`PrimaryImageTag`，`SortBy=Filename` 按基名排序，Web 媒体库默认与客户端一致递归展示媒体并支持显式切换「文件夹」视图），同时服务启动自动清理旧版残留的 `metadata`/季目录无效 `Folder` 并为既有数据库自动补齐物理根目录且重挂现有条目。
- **MediaInfoKeeper 全链路原生集成（5 阶段已完成）**：
  - **MediaInfo 持久化与蓝光探测**：兼容 `-mediainfo.json` 无损读写（支持路径模板与 `:ro` 只读目录回退 `<DATA_DIR>/mediainfo/fallback`）、纯 Go 蓝光 ISO UDF+MPLS+HTTP Range 探测（TrueHD+AC3 去重、MPLS 语言/章节覆盖与双层 HEVC DV P7 识别）、播放下一集 5s 预加载、详情页按需提取、`.strm` 内容变更重提、移除联动删 JSON、批量导出/恢复与单条诊断；STRM 302 新增全局与规则级客户端黑名单（`client_blacklist`）；全局按域名分流 HTTP 代理（`internal/netproxy`，含 `generate_204` 延迟测试）。
  - **完整片头片尾跳过体系**：内嵌章节 OP/ED 多语言映射与普通章节（`Chapter 01/02`）过滤；IntroDB / TheIntroDB 在线查询（6h `provider_cache`）与去重定时共享；播放快进行为自动打标与同季传播（`CurrentOnly`/`FillMissing`/`Overwrite`，严格保护手动与指纹标记，联动 `introskip.update` Webhook）；基于 `ffmpeg` + 纯 Go 32-bit 频谱差分指纹的同季音频指纹片头比对引擎（`<DATA_DIR>/fingerprints/*.fp` 缓存）及收藏/入库触发扫描。
  - **TMDB 刮削增强与豆瓣中文角色名**：中文回退链（`zh-CN → zh-SG → zh-HK → zh-TW`）、占位剧集名补全、屏蔽非备选语言英文简介、优先原语言海报、TMDB 剧集组（`TmdbEg`）与本地 `episodegroup.json`、缺失剧集查询（`GET /Shows/Missing` 与 Web 详情页）、豆瓣中文角色名补全（Frodo 签名 + IMDb 映射 + 7 天缓存 + 静默降级）、「刷新最近入库元数据」后台任务与 `ProviderIds` 在线编辑。
  - **浏览展示增强、运维治理与管理控制台**：播放源名美化（`4K DV P7 - 82 Mbps`）、非播放态详情片头/片尾流卡片、单集缺图回退剧集背景图与 16:9 比例、隐藏无图/非演员演职人员、拼音 `SortName`、剧集总集数展示、强制统一主管理员库顺序、搜索排除原标题与默认范围、电影 `folder` 合并范围与查询态非破坏性跨库虚拟多版本聚合（严守用户库权限隔离）；默认关闭的受控白名单深度删除（`EvalSymlinks` 防逃逸 + 审计日志 + `deep.delete` Webhook）、一键数据库维护（重算排序/FTS5/清理失效本地图/按 TMDB ID 合并重复演职员）、收藏剧集更新通知（`favorites.update` 与接管 `library.new`）、4000 条环形日志缓冲与倒序 `/System/Logs`、Emby UDP `7359` 局域网发现（支持自定义地址与 `BLOCKED`）；管理控制台按七大一级领域（含独立「插件管理」）组织二级页面（早期分类见 [ADR 0001](docs/adr/0001-frozen-admin-taxonomy.md)），Web 详情页集成管理员增强操作菜单、片头片尾徽章与缺失剧集面板。
- **合集（BoxSet）管理与自动归类（v0.3.48+）**：对齐 Emby / Jellyfin 的合集模型——合集库是 `boxsets` 类型的虚拟库，**无需添加目录扫描**，首次创建合集时按需自动建立。
  - **手动管理**：`POST /emby/Collections?Name=xxx&Ids=id1,id2` 创建合集，`POST|DELETE /emby/Collections/:id/Items?Ids=...` 增删成员（管理员或 API Key；添加幂等）。
  - **自动归类**：扫描时解析 NFO 的 `<set><name>…</name></set>`（Kodi 新格式）与 `<set>…</set>`（旧格式）及 `<collectionnumber>`，TMDB 刮削时读取 `belongs_to_collection`；在电影库「编辑媒体库」中勾选「自动将同系列电影归入合集」（`metadata_options.auto_add_to_collection`）后，扫描/刮削完成会自动归类，同一系列至少 2 部才会建合集（与 Jellyfin 一致），开启选项时立即补跑一次。
  - **合集元数据**：自动建好的合集通过 TMDB `/collection/{id}`（或按名称搜索）补全简介与海报。
  - **首页折叠**：`GET /Users/:id/Items?CollapseBoxSetItems=true` 会把属于可见合集的电影折叠为合集条目。
[项目文档索引](docs/README.md) · [架构设计](docs/ARCHITECTURE.md) · [架构契约](docs/architecture-contracts.md) · [术语表](GLOSSARY.md) · [发布记录](docs/research/emby-lite-docker-release.md)

## 快速开始

### 本地开发

```bash
# 1. 构建前端（产物自动嵌入 Go 二进制）
cd web
pnpm install
pnpm run build        # vue-tsc 类型检查 + vite 构建
pnpm run lint         # ESLint（含 Tailwind 颜色类禁用规则）
# MOCK=1 pnpm dev     # 无后端时用内置夹具预览界面

# 2. 编译静态单二进制
cd ..
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/emby-lite ./cmd/emby-lite

# 3. 启动服务（默认 SQLite + 内存缓存，监听 :8096）
./bin/emby-lite
```

### Docker 部署（镜像 `hider188/emby-lite:latest`）

- 单容器 SQLite：`docker compose -f deploy/docker-compose.sqlite.yml up -d`
- PostgreSQL 档：`docker compose -f deploy/docker-compose.pg.yml up -d`
- PostgreSQL + Redis 档：`docker compose -f deploy/docker-compose.redis.yml up -d`
  - Redis 默认启用 `requirepass` 认证，启动前先 `export REDIS_PASSWORD=你的密码`（未设置时回退到 `embylite_change_me`，仅供本地试用，务必替换）

## 常用环境变量

> 所有核心变量均使用简洁无前缀命名（兼容旧版 `EMBY_LITE_*` 回退）。

| 变量 | 说明 | 默认值 |
| --- | --- | --- |
| `PORT` / `LISTEN` | 监听端口或地址（如 `8096` 或 `:8096`） | `8096` |
| `SERVER_NAME` | 服务器显示名称 | `Emby-Lite` |
| `DB_TYPE` | 数据库类型（`sqlite` / `postgres`） | `sqlite` |
| `DSN` | PostgreSQL DSN，或 SQLite 文件路径（相对文件名自动落于 `DATA_DIR` 下） | 空（`/data/emby-lite.db`） |
| `SQLITE_PATH` | 显式指定 SQLite 数据库文件路径 | `./data/emby-lite.db` |
| `DATA_DIR` / `CACHE_DIR` / `BACKUP_DIR` | 数据、图片缓存、备份归档目录 | `./data` / `./cache` / `./backups`（容器内 `/data` 等） |
| `REDIS_URL` | 可选 Redis 地址（如 `redis://redis:6379/0`） | 空（内存缓存） |
| `REDIS_PASSWORD` | 可选 Redis 密码（`REDIS_URL` 中已含密码时以 URL 为准） | 空 |
| `REDIS_DB` / `REDIS_PREFIX` | 可选 Redis 库号与 key 前缀（多实例共用同一 Redis 时靠前缀隔离） | `0` / `embylite:` |
| `EMBY_METADATA_DIR` | 可选：挂载原 Emby 的 `metadata` 或 `metadata/people` 目录以零拷贝共享演员头像 | 空 |
| `EMBY_METADATA_WRITEBACK` | 目录可写时是否将 TMDB 新获取的演员头像按 Emby 规范补写落盘（只补缺、不覆盖） | `true` |
| `LIBRARY_MONITOR_DELAY` | 实时监控防抖延迟（秒，写入静默后触发局部增量刷新，对照 Jellyfin） | `60` |
| `PUID` / `PGID` | Docker 容器运行用户 UID/GID（设 `0` 则以 root 运行） | `65532` / `65532` |
| `ADMIN_USER` / `ADMIN_PASSWORD` | 空库首启自动创建管理员（可选，否则走 Web 向导） | `admin` / 空 |
