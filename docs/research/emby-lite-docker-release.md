# Emby-Lite Docker 双架构发布规范与记录

## 当前发布约定（默认双架构 + 先验后发）

自 `v0.3.57` 起，Emby-Lite 正式 Docker 镜像（`hider188/emby-lite`）默认通过仓库内可重复执行的 Docker Buildx 流程构建、验证并发布 **`linux/amd64` 与 `linux/arm64` 双架构清单**：

1. **同一源码提交构建双架构**：
   - 前端（Vue 3）与 Go 静态二进制（`CGO_ENABLED=0`）均在 `$BUILDPLATFORM` 上原生构建/交叉编译；
   - `deploy/Dockerfile` 中的 `ARG TARGETOS` 与 `ARG TARGETARCH` **禁止设置静态默认值**（如 `=amd64`），确保 BuildKit 按目标平台自动注入；
   - 运行层基于对应目标架构的 `alpine:3.21`，内置 `ffmpeg` / `ffprobe`、`su-exec`、`ca-certificates`、`tzdata`。
2. **先按摘要推送候选镜像，严禁未验证直推正式标签**：
   - `linux/amd64` 与 `linux/arm64` 各自使用 `push-by-digest=true,name-canonical=true,push=true`（关闭 `provenance` / `sbom` 以保持 NAS 兼容的纯净双架构清单）推送匿名候选摘要；
   - 在触碰 `:<version>` 和 `:latest` 之前，必须对两个平台候选镜像分别完成冒烟验证：
     - 按摘要拉取并核对镜像元数据平台（`linux/amd64` / `linux/arm64`）；
     - 以默认入口和全新 SQLite `/data` 目录启动容器；
     - `GET /health` 返回 HTTP 200 且 `status == "ok"`；
     - `GET /api/web/bootstrap` 返回 HTTP 200 且 `version` 与 `web/package.json` 及后端一致；
     - 容器内 `uname -m` 与目标架构一致（`x86_64` / `aarch64`），且 `ffmpeg -version`、`ffprobe -version` 均可正常执行；
     - 记录验证环境（宿主机架构、原生或 QEMU 模拟状态）。
3. **按已验证摘要合并清单并执行远端核对**：
   - 仅当两个平台全部通过验证后，才通过 `docker buildx imagetools create` 将两份已验证摘要合并发布到 `:<version>` 和 `:latest`；
   - 发布后立即执行远端审计（`verify-remote`），确认 `:<version>` 与 `:latest` 指向完全一致的清单摘要、同时包含 `linux/amd64` 和 `linux/arm64`，且各平台子摘要与已验证产物严格一致；
   - 任一阶段失败立即中止，并输出失败平台、阶段、当前远端标签状态与安全重试命令。

> **历史决策归档**：`v0.3.54` 及更早版本曾仅构建 `linux/amd64` 单架构镜像；`v0.3.55` 曾通过手工补发方式首次提供 `linux/amd64` + `linux/arm64` 双架构镜像（ARM64 通过 QEMU 验证）。以上仅构建 AMD64 及手工补发均为历史决策，现已被本文档所述的默认双架构自动化验证发布流程替代。不覆盖 32 位 ARM、历史单架构版本补发或硬件转码变体。

---

## 如何复现发布

### 1. GitHub Actions 自动/手动发布（推荐）

- 推送到 `main` 分支（且变更不在 `docs/**`、`*.md`、`LICENSE`）时，自动触发 [`.github/workflows/docker-publish.yml`](../../.github/workflows/docker-publish.yml)。
- 支持在 Actions 页面手动触发 `workflow_dispatch`：
  - `extra_tag`：附加镜像标签；
  - `tags_override`：仅发布到隔离测试标签（逗号分隔），不触碰正式 `latest` / `:<version>`；
  - `retry_amd64_digest` + `retry_arm64_digest`：若推送正式标签时遇远端瞬时故障导致部分更新，可传入已验证的双架构摘要安全重试合并与远端审计，无需重新构建。

### 2. 本地 Docker Buildx 一键复现

前置条件：已登录 Docker Hub（`docker login`）、已启用 `docker buildx` 与 QEMU（Linux/ARM64 交叉验证）、已安装 `python3`。

```bash
# 1. 运行发布门禁与远端审计单元测试（含缺失 ARM64、启动失败、标签摘要不一致模拟）
python3 deploy/test_docker_release.py

# 2. 执行完整双架构构建 → 双平台冒烟验证 → 清单发布 → 远端核对
python3 deploy/docker-release.py release --image docker.io/hider188/emby-lite

# 可选：在隔离标签上验证完整流程（不修改正式 latest 与版本号标签）
python3 deploy/docker-release.py release \
  --image docker.io/hider188/emby-lite \
  --tags rc-multiarch-test
```

### 3. 单独执行各阶段命令

```bash
# 校验前后端版本号一致
python3 deploy/docker-release.py check-version --repo-root .

# 单独验证候选摘要
python3 deploy/docker-release.py verify-candidate \
  --image docker.io/hider188/emby-lite \
  --digest sha256:<candidate-digest> \
  --platform linux/arm64 \
  --expected-version 0.3.57

# 使用已验证摘要重试发布与远端核对
python3 deploy/docker-release.py publish-manifest \
  --image docker.io/hider188/emby-lite \
  --version 0.3.57 \
  --amd64-digest sha256:<amd64-digest> \
  --arm64-digest sha256:<arm64-digest>
```

---

## 变更与事故复盘

- **2026-12-30（v0.3.55，关联 #1）**：首次补发 `linux/amd64` + `linux/arm64` 双架构清单，ARM64 通过 QEMU 冒烟验证。
- **2026-12-31（v0.3.56，关联 #3）**：`deploy/Dockerfile` 在 `go-builder` 阶段为内置平台参数写了默认值 `ARG TARGETOS=linux` / `ARG TARGETARCH=amd64`，导致 BuildKit 在构建 `linux/arm64` 镜像时仍沿用 `GOARCH=amd64`，将 x86_64 二进制打进了 ARM64 镜像；同时原 CI 未在发布前执行容器启动验证，导致异常镜像直接推至 `latest` 和 `0.3.56`。
- **2026-12-31（v0.3.57，关联 #2、#3）**：
  - 移除 `deploy/Dockerfile` 中 `ARG TARGETOS` / `ARG TARGETARCH` 的静态默认值；
  - 引入 `deploy/docker-release.py` 及单元测试 `deploy/test_docker_release.py`；
  - 升级 `.github/workflows/docker-publish.yml` 为「按摘要构建 → 双平台原生/QEMU 实跑验证（`/health`、`/api/web/bootstrap`、`uname -m`、`ffmpeg`、`ffprobe`）→ 按摘要合并双架构清单 → 远端核对」全门禁流程，并关闭冗余 attestation manifest 提升 NAS 兼容性。
