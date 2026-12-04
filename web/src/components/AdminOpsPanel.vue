<template>
  <div class="space-y-6 mt-2 mx-auto w-full max-w-5xl">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <!-- Backups & Restore -->
      <n-card size="small" title="数据库备份与跨库可移植恢复">
        <template #header-extra>
          <div class="flex gap-1.5">
            <n-button size="tiny" type="primary" @click="createBackup('portable-zip')">+ 可移植 ZIP 备份</n-button>
            <n-button v-if="backupDialect === 'sqlite'" size="tiny" secondary @click="createBackup('sqlite-db')">
              + SQLite 快照
            </n-button>
          </div>
        </template>
        <div class="text-xs text-ink-muted mb-3">
          可移植 ZIP 归档支持 <strong>SQLite ↔ PostgreSQL</strong> 跨库迁移恢复。目录：<code>{{ backupDir }}</code>
        </div>
        <div v-if="backups.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无备份归档</div>
        <div v-else class="space-y-2 max-h-72 overflow-y-auto">
          <div
            v-for="b in backups"
            :key="b.filename"
            class="rounded-xl neu-inset p-3 flex items-center justify-between gap-2"
          >
            <div class="min-w-0">
              <div class="text-xs font-mono font-medium text-ink truncate">{{ b.filename }}</div>
              <div class="text-xs text-ink-muted">{{ b.format }} · {{ (b.size / 1024).toFixed(1) }} KB</div>
            </div>
            <div class="flex items-center gap-1 shrink-0">
              <n-button size="tiny" secondary @click="downloadBackup(b.filename)">下载</n-button>
              <n-button v-if="b.format === 'portable-zip'" size="tiny" type="warning" secondary @click="restoreBackup(b.filename)">
                恢复
              </n-button>
              <n-button size="tiny" type="error" quaternary @click="deleteBackup(b.filename)">删</n-button>
            </div>
          </div>
        </div>
      </n-card>

      <!-- Emby Full Migration Wizard -->
      <n-card size="small" title="从旧 Emby 完整迁移（媒体库 / 元数据 / 演职人员 / 用户 / 观看进度）">
        <div class="text-xs text-ink-muted mb-3">
          纯 Go 只读读取原 Emby 配置目录，自动识别 <code>root/default</code>（媒体库）、<code>data/library.db</code>（影视元数据）与 <code>data/users.db</code>（用户与观看记录）。
        </div>
        <n-form label-placement="top" size="small">
          <n-form-item label="原 Emby 配置根目录（推荐，自动识别下方所有文件）">
            <div class="flex gap-2 w-full">
              <n-input
                v-model:value="migForm.emby_config_dir"
                aria-label="原 Emby 配置根目录"
                placeholder="例如：/emby-config 或 D:\emby\programdata"
              />
              <n-button secondary @click="openPicker('config')">选择目录</n-button>
            </div>
          </n-form-item>

          <!-- Import Scope Toggles -->
          <n-form-item label="迁移内容">
            <div class="flex flex-wrap gap-x-4 gap-y-1.5">
              <n-checkbox v-model:checked="migForm.import_libraries">媒体库定义</n-checkbox>
              <n-checkbox v-model:checked="migForm.import_items">影视元数据、演职人员与源路径</n-checkbox>
              <n-checkbox v-model:checked="migForm.import_users">用户账号</n-checkbox>
              <n-checkbox v-model:checked="migForm.import_watch">观看进度与收藏</n-checkbox>
            </div>
          </n-form-item>

          <!-- Path Prefix Mappings -->
          <n-form-item label="路径前缀映射（旧 Emby 路径 → 本机/容器新路径，可选）">
            <div class="w-full space-y-2">
              <div
                v-for="(m, idx) in migForm.path_mappings"
                :key="idx"
                class="flex items-center gap-1.5"
              >
                <n-input v-model:value="m.from" size="small" aria-label="旧路径前缀" placeholder="旧路径前缀，如 /mnt/old" />
                <span class="text-ink-muted text-xs shrink-0">→</span>
                <n-input v-model:value="m.to" size="small" aria-label="新路径前缀" placeholder="新路径前缀，如 /media" />
                <n-button size="tiny" secondary :aria-label="'为第 ' + (idx + 1) + ' 条路径映射选择新路径目录'" @click="openPicker('mapping', idx)" title="选择新路径目录">选择</n-button>
                <n-button size="tiny" type="error" quaternary @click="removePathMapping(idx)">删</n-button>
              </div>
              <n-button size="tiny" dashed @click="addPathMapping">+ 添加路径映射</n-button>
            </div>
          </n-form-item>

          <n-form-item label="新导入用户的默认密码">
            <n-input
              v-model:value="migForm.default_password"
              type="password"
              show-password-on="click"
              aria-label="新导入用户的默认密码"
              placeholder="留空则默认使用 EmbyMigrate123!"
            />
          </n-form-item>

          <!-- Advanced Manual Overrides -->
          <div class="mb-3">
            <button
              type="button"
              class="text-xs text-[var(--accent)] font-medium hover:underline"
              @click="showAdvancedMig = !showAdvancedMig"
            >
              {{ showAdvancedMig ? '▾ 收起手动指定路径与高级选项' : '▸ 高级选项（手动指定 db / root 路径、覆盖策略）' }}
            </button>
            <div v-if="showAdvancedMig" class="mt-2 p-3 rounded-xl neu-inset space-y-2">
              <n-form-item label="root/default 目录（可选覆盖）" :show-feedback="false">
                <div class="flex gap-2 w-full">
                  <n-input v-model:value="migForm.root_default_dir" aria-label="root/default 目录" placeholder="例如：/emby-config/root/default" />
                  <n-button size="small" secondary aria-label="选择 root/default 目录" @click="openPicker('root')">选择</n-button>
                </div>
              </n-form-item>
              <n-form-item label="users.db 文件路径（可选覆盖）" :show-feedback="false">
                <n-input v-model:value="migForm.users_db_path" aria-label="users.db 文件路径" placeholder="例如：/emby-config/data/users.db" />
              </n-form-item>
              <n-form-item label="library.db 文件路径（可选覆盖）" :show-feedback="false">
				<n-input v-model:value="migForm.library_db_path" aria-label="library.db 文件路径" placeholder="例如：/emby-config/data/library.db" />
			</n-form-item>
			<n-form-item label="旧库原始快照目录（可选，整库克隆时保存 library.db / users.db）" :show-feedback="false">
				<div class="flex gap-2 w-full">
					<n-input v-model:value="migForm.snapshot_dir" aria-label="旧库原始快照目录" placeholder="例如：/app/data/emby-snapshots，留空则不保存原始库" />
					<n-button size="small" secondary aria-label="选择旧库原始快照保存目录" @click="openPicker('snapshot')">选择</n-button>
				</div>
			</n-form-item>
              <n-checkbox v-model:checked="migForm.overwrite" class="pt-1">
                允许覆盖已有同路径条目 / 观看记录
              </n-checkbox>
            </div>
          </div>

          <div class="flex items-center gap-2">
            <n-button secondary :loading="migLoading" @click="previewMigration">1. 预检迁移内容</n-button>
            <n-button type="primary" :loading="migLoading" @click="runMigration">2. 确认执行迁移</n-button>
          </div>
          <div class="text-xs text-ink-muted pt-1">
            迁移在服务端后台任务中执行，提交后可以关闭页面；进度可在本页或「后台任务」页随时查看。
          </div>
        </n-form>

        <!-- Background migration task progress -->
        <div v-if="migTask" class="mt-3 p-3.5 rounded-2xl neu-inset text-xs text-ink-secondary space-y-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <span class="font-semibold text-[var(--accent)]">迁移任务</span>
              <n-tag size="tiny" :type="migTaskTagType">{{ migTaskTagLabel }}</n-tag>
              <span class="text-xs text-ink-muted font-mono">{{ migTask.id.slice(0, 8) }}</span>
            </div>
            <div class="flex items-center gap-1.5">
              <n-button v-if="migTaskRunning" size="tiny" secondary @click="resumeMigrationTask(migTask.id)">
                重新载入进度
              </n-button>
              <n-button v-if="migTaskRunning" size="tiny" type="error" secondary @click="cancelMigrationTask">
                取消迁移
              </n-button>
            </div>
          </div>
          <n-progress
            v-if="migTask.total > 0"
            type="line"
            :percentage="migTaskPercent"
            :status="migTask.status === 'failed' ? 'error' : migTask.status === 'completed' ? 'success' : 'default'"
            :height="8"
          />
          <div class="text-xs">
            {{ migTask.message || '等待执行…' }}
            <span v-if="migTask.total > 0" class="text-ink-muted">（{{ migTask.progress }} / {{ migTask.total }}）</span>
          </div>
          <div v-if="migTask.error" class="text-[var(--text-secondary)] break-all">错误：{{ migTask.error }}</div>
          <div v-if="migTask.status === 'completed'" class="text-xs text-[var(--text-primary)]">
            迁移完成，可返回「后台任务」查看完整记录。
          </div>
        </div>

        <!-- Preview Report -->
        <div
          v-if="migPreview"
          class="mt-3 p-3.5 rounded-2xl neu-inset text-xs text-ink-secondary space-y-2"
        >
          <div class="font-semibold text-[var(--accent)]">预检报告</div>
          <div v-if="migPreview.resolved" class="text-xs text-ink-muted space-y-0.5 font-mono break-all">
            <div v-if="migPreview.resolved.root_default_dir">root/default: {{ migPreview.resolved.root_default_dir }}</div>
            <div v-if="migPreview.resolved.library_db_path">library.db: {{ migPreview.resolved.library_db_path }}</div>
            <div v-if="migPreview.resolved.users_db_path">users.db: {{ migPreview.resolved.users_db_path }}</div>
          </div>

          <div class="grid grid-cols-2 gap-2 pt-1">
            <div class="rounded-xl glass-card px-2.5 py-1.5">
              媒体库：<strong>{{ migPreview.libraries_found }}</strong>（新建 {{ migPreview.new_libraries_to_create }}）
            </div>
            <div class="rounded-xl glass-card px-2.5 py-1.5">
              影视条目：<strong>{{ migPreview.items_found }}</strong>
              <span class="text-xs text-ink-muted ml-1">
                (电影 {{ migPreview.movies_found }} / 剧集 {{ migPreview.series_found }} / 季 {{ migPreview.seasons_found }} / 集 {{ migPreview.episodes_found }})
              </span>
            </div>
            <div class="rounded-xl glass-card px-2.5 py-1.5">
              旧用户：<strong>{{ migPreview.users_found }}</strong>（新建 {{ migPreview.new_users_to_create }}）
            </div>
            <div class="rounded-xl glass-card px-2.5 py-1.5">
              观看记录：<strong>{{ migPreview.watch_records_found }}</strong>（预计可关联 <strong>{{ migPreview.matched_watch_records }}</strong>）
            </div>
            <div class="rounded-xl glass-card px-2.5 py-1.5 col-span-2">
              整库元数据：合集 <strong>{{ migPreview.box_sets_found || 0 }}</strong> / 标签 <strong>{{ migPreview.tags_found || 0 }}</strong> / 章节 <strong>{{ migPreview.chapters_found || 0 }}</strong> / 媒体流 <strong>{{ migPreview.streams_found || 0 }}</strong>
            </div>
          </div>

          <div v-if="migPreview.libraries && migPreview.libraries.length > 0" class="space-y-1 pt-1">
            <div class="text-xs text-ink-muted">识别到的媒体库（路径已应用前缀映射）：</div>
            <div class="max-h-36 overflow-y-auto space-y-1">
              <div
                v-for="lib in migPreview.libraries"
                :key="lib.name"
                class="rounded-xl glass-card px-2.5 py-1.5 flex flex-col gap-0.5"
              >
                <div class="flex items-center justify-between gap-2">
                  <span class="font-semibold text-ink">{{ lib.name }}</span>
                  <div class="flex items-center gap-1.5">
                    <span class="text-xs px-1.5 py-0.5 rounded bg-[var(--surface-sunken)] text-ink-secondary">{{ lib.kind }}</span>
                    <span
                      class="text-xs px-1.5 py-0.5 rounded font-medium"
                      :class="lib.exists ? 'bg-[var(--surface-sunken)] text-[var(--text-secondary)]' : 'bg-[var(--accent-soft)] text-[var(--text-primary)]'"
                    >
                      {{ lib.exists ? '已存在（合并路径）' : '将新建' }}
                    </span>
                  </div>
                </div>
                <div class="text-xs font-mono text-ink-muted break-all">
                  {{ (lib.paths || []).join(' ; ') || '（无目录路径）' }}
                </div>
              </div>
            </div>
          </div>

          <div v-if="migPreview.warnings && migPreview.warnings.length > 0" class="pt-1 space-y-0.5 text-[var(--text-secondary)]">
            <div class="font-medium">注意事项：</div>
            <div v-for="(w, i) in migPreview.warnings" :key="i">• {{ w }}</div>
          </div>
        </div>
      </n-card>
    </div>

    <!-- API Keys & Audit Logs -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="API Key 管理（供外部脚本/工具调用标准接口）">
        <div class="flex gap-2 mb-3">
          <n-input v-model:value="newKeyName" size="small" aria-label="新 API Key 备注名" placeholder="输入密钥备注名（如 MoviePilot）" />
          <n-button size="small" type="primary" @click="createKey">生成 Key</n-button>
        </div>
        <div v-if="createdPlainKey" class="mb-3 p-3 rounded-xl bg-[var(--accent-soft)] border border-[var(--border)] text-xs space-y-1">
          <div class="text-[var(--text-primary)] font-semibold">新 API Key（仅展示一次，请立即复制保存）：</div>
          <div class="font-mono text-ink break-all">{{ createdPlainKey }}</div>
        </div>
        <div v-if="apiKeys.length === 0" class="py-4 text-center text-xs text-ink-muted">暂无 API Key</div>
        <div v-else class="space-y-2">
          <div
            v-for="k in apiKeys"
            :key="k.id"
            class="rounded-xl neu-inset px-3 py-2 flex items-center justify-between"
          >
            <div>
              <div class="text-xs font-semibold text-ink">{{ k.name }}</div>
              <div class="text-xs text-ink-muted">创建于 {{ formatTime(k.created_at) }}</div>
            </div>
            <n-button size="tiny" type="error" quaternary @click="deleteKey(k.id)">吊销</n-button>
          </div>
        </div>
      </n-card>

      <n-card size="small" title="管理员操作审计日志">
        <template #header-extra>
          <n-button size="tiny" secondary @click="load">刷新</n-button>
        </template>
        <div v-if="auditLogs.length === 0" class="py-6 text-center text-xs text-ink-muted">暂无审计日志</div>
        <div v-else class="space-y-1.5 max-h-72 overflow-y-auto">
          <div
            v-for="log in auditLogs"
            :key="log.id"
            class="rounded-xl neu-inset px-3 py-2 text-xs flex items-center justify-between gap-2"
          >
            <div class="min-w-0 truncate">
              <span class="text-[var(--accent)] font-mono font-medium">{{ log.action }}</span>
              <span class="text-ink-secondary ml-1.5">{{ log.username || 'admin' }}</span>
              <span class="text-ink-muted ml-1.5">{{ log.target_id }}</span>
            </div>
            <span class="text-xs text-ink-muted shrink-0">{{ formatTime(log.created_at) }}</span>
          </div>
        </div>
      </n-card>
    </div>

    <!-- MediaInfo Persistence & Global Domain HTTP Proxy / Discovery -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="MediaInfo 持久化、预加载与蓝光探测">
        <template #header-extra>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary :loading="miExporting" @click="runMediaInfoExport">批量备份 JSON</n-button>
            <n-button size="tiny" secondary :loading="miRestoring" @click="runMediaInfoRestore">批量恢复 JSON</n-button>
            <n-button size="tiny" type="primary" :loading="miSaving" @click="saveMediaInfoCfg">保存</n-button>
          </div>
        </template>
        <n-form label-placement="top" size="small" class="space-y-1">
          <n-form-item label="MediaInfo JSON 根路径 / 模板（支持 {Path} / {Library} / {TMDB}；只读目录自动回退 DATA_DIR/mediainfo/fallback）">
            <div class="flex gap-2 w-full">
              <n-input v-model:value="miCfg.mediainfo_json_root_folder" aria-label="MediaInfo JSON 根路径 / 模板" placeholder="留空表示默认 <DATA_DIR>/mediainfo" />
              <n-button secondary aria-label="选择 MediaInfo JSON 存储根目录" @click="openPicker('mediainfo')">选择</n-button>
            </div>
          </n-form-item>
          <div class="grid grid-cols-2 gap-3">
            <n-form-item label="异步提取并发数">
              <n-input-number
                v-model:value="miCfg.max_concurrent_count"
                aria-label="异步提取并发数"
                :min="1"
                :max="20"
                class="w-full"
              />
            </n-form-item>
            <n-form-item label="失败重试次数">
              <n-input-number
                v-model:value="miCfg.extract_mediainfo_attempt_count"
                aria-label="失败重试次数"
                :min="1"
                :max="10"
                class="w-full"
              />
            </n-form-item>
          </div>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 pt-1">
            <n-checkbox v-model:checked="miCfg.enable_mediainfo_prefetch">播放时 5 秒后预加载下一集</n-checkbox>
            <n-checkbox v-model:checked="miCfg.extract_mediainfo_on_item_detail">打开详情页按需提取缺失信息</n-checkbox>
            <n-checkbox v-model:checked="miCfg.watch_strm_content_changes">.strm 内容变更时自动重提</n-checkbox>
            <n-checkbox v-model:checked="miCfg.delete_mediainfo_json_on_remove">条目移除时联动删除持久化 JSON</n-checkbox>
          </div>
        </n-form>
      </n-card>

      <n-card size="small" title="全局按域名分流代理 & UDP 7359 局域网发现">
        <template #header-extra>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary :loading="proxyTesting" @click="runProxyTest">测试代理连通性</n-button>
            <n-button size="tiny" type="primary" :loading="proxySaving" @click="saveProxyCfg">保存</n-button>
          </div>
        </template>
        <n-form label-placement="top" size="small">
          <div class="flex items-center justify-between mb-2">
            <n-checkbox v-model:checked="proxyCfg.enable_proxy_server">启用全局按域名出站代理（作用于 TMDB/豆瓣/IntroDB/Webhook）</n-checkbox>
            <n-tag v-if="proxyCfg.has_proxy_server_url" size="tiny" type="success">{{ proxyCfg.proxy_server_url_display || '已配置' }}</n-tag>
          </div>
          <n-form-item label="代理服务器地址（HTTP/HTTPS/SOCKS5，认证凭据只写不回显）">
            <n-input
              v-model:value="proxyCfg.proxy_server_url"
              type="password"
              show-password-on="click"
              aria-label="代理服务器地址"
              placeholder="http://127.0.0.1:7890 或 socks5://user:pass@host:1080（留空保持不变）"
            />
          </n-form-item>
          <n-form-item label="分流代理域名列表（逗号分隔，仅命中域名走代理）">
            <n-input v-model:value="proxyCfg.proxy_domains" type="textarea" :rows="2" aria-label="分流代理域名列表" />
          </n-form-item>
          <n-form-item label="自定义局域网发现地址（UDP 7359 与 /System/Info/Public；填 BLOCKED 可禁用）">
            <n-input v-model:value="proxyCfg.custom_local_discovery_address" aria-label="自定义局域网发现地址" placeholder="例如：http://192.168.1.10:8096 或 BLOCKED（留空自动探测 LAN IP）" />
          </n-form-item>
          <div class="flex flex-wrap items-center gap-4">
            <n-checkbox v-model:checked="proxyCfg.ignore_certificate_validation">忽略上游 HTTPS 证书校验</n-checkbox>
            <n-checkbox v-model:checked="proxyCfg.enable_gzip">启用出站 Gzip 压缩</n-checkbox>
            <n-checkbox v-if="proxyCfg.has_proxy_server_url" v-model:checked="proxyCfg.clear_proxy_server_url">清除已保存代理地址</n-checkbox>
          </div>
          <div v-if="proxyTestRes" class="mt-2 rounded-xl neu-inset px-3 py-2 text-xs">
            <n-tag size="tiny" :type="proxyTestRes.ok ? 'success' : 'error'">{{ proxyTestRes.ok ? '连通成功' : '连通失败' }}</n-tag>
            <span class="ml-2 text-ink-secondary">
              HTTP {{ proxyTestRes.status_code || '-' }} · {{ proxyTestRes.latency_ms ?? 0 }} ms
              <span v-if="proxyTestRes.error" class="text-[var(--text-secondary)] ml-1">{{ proxyTestRes.error }}</span>
            </span>
          </div>
        </n-form>
      </n-card>
    </div>

    <!-- Controlled DeepDelete + One-Click DB Maintenance & System Ring Logs -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="受控白名单深度删除 & 一键数据库维护">
        <template #header-extra>
          <n-button size="tiny" type="primary" :loading="ddSaving" @click="saveDeepDeleteCfg">保存安全策略</n-button>
        </template>
        <div class="space-y-4">
          <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
            <div class="flex items-center justify-between gap-2">
              <div>
                <div class="text-sm font-semibold text-ink">允许管理员执行深度物理删除 (DeepDelete)</div>
                <div class="text-xs text-ink-muted">
                  默认关闭。开启后仅允许删除位于「媒体库根目录 ∪ 下方额外白名单」内的媒体文件、伴生文件与空父目录，严格禁止符号链接越界与根目录删除。
                </div>
              </div>
              <n-switch v-model:value="ddCfg.enable_deep_delete" aria-label="允许管理员执行深度物理删除" />
            </div>
            <div class="space-y-1.5 pt-1 border-t border-[var(--border)]">
              <div class="flex items-center justify-between">
                <span class="text-xs font-medium text-ink-secondary">额外允许删除的白名单目录</span>
                <n-button size="tiny" dashed @click="openPicker('deepdelete')">+ 添加目录</n-button>
              </div>
              <div v-if="ddCfg.deep_delete_allowed_paths.length === 0" class="text-xs text-ink-muted">
                未添加额外白名单（默认仅覆盖各媒体库配置的物理根目录）
              </div>
              <div
                v-for="(p, idx) in ddCfg.deep_delete_allowed_paths"
                :key="p"
                class="flex items-center justify-between gap-2 rounded-xl glass-card px-2.5 py-1 text-xs font-mono"
              >
                <span class="truncate">{{ p }}</span>
                <n-button size="tiny" type="error" quaternary @click="ddCfg.deep_delete_allowed_paths.splice(idx, 1)">移除</n-button>
              </div>
            </div>
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex flex-wrap items-center justify-between gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">一键数据库维护</div>
              <div class="text-xs text-ink-muted">
                后台任务分批重算排序名/拼音、重建 SQLite FTS5 索引、清理失效本地图记录，并按 TMDB ID 合并重复演职员。
              </div>
            </div>
            <n-button size="small" type="warning" secondary @click="showMaintConfirm = true">⚡ 执行维护</n-button>
          </div>
        </div>
      </n-card>

      <n-card size="small" title="系统运行日志（内存环形缓冲 + /System/Logs）">
        <template #header-extra>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary :loading="logLoading" @click="loadLogEntries">刷新日志</n-button>
            <n-button size="tiny" type="primary" :loading="logSaving" @click="saveLogCfg">保存设置</n-button>
          </div>
        </template>
        <div class="space-y-2.5 text-xs">
          <div class="flex flex-wrap items-center gap-4">
            <n-checkbox v-model:checked="logCfg.enable_system_log_reverse">日志倒序展示（最新置顶）</n-checkbox>
            <n-checkbox v-model:checked="logCfg.enable_detailed_network_request_logging">记录详细网络请求日志</n-checkbox>
          </div>
          <n-input
            v-model:value="logCfg.system_log_name_blacklist"
            size="small"
            aria-label="日志来源黑名单"
            placeholder="日志来源黑名单（分号分隔，- 结尾按前缀过滤），例如：HttpClient;TheMovieDb;SessionsService-"
          />
          <div class="rounded-xl neu-inset p-2.5 font-mono text-xs max-h-60 overflow-y-auto space-y-1 text-ink-secondary">
            <div v-if="logEntries.length === 0" class="text-center py-6 text-ink-muted font-sans">暂无已捕获日志</div>
            <div v-for="(e, idx) in logEntries" :key="idx" class="break-all leading-snug">
              <span class="text-ink-muted">{{ e.timestamp }}</span>
              <span class="ml-1.5 font-semibold" :class="e.level === 'ERROR' ? 'text-[var(--text-secondary)]' : e.level === 'WARN' ? 'text-[var(--text-muted)]' : 'text-[var(--accent)]'">
                [{{ e.level }}]
              </span>
              <span v-if="e.source" class="ml-1 text-[var(--accent)]">{{ e.source }}:</span>
              <span class="ml-1 text-ink">{{ e.message }}</span>
            </div>
          </div>
        </div>
      </n-card>
    </div>

    <n-modal
      v-model:show="showMaintConfirm"
      preset="card"
      title="确认执行一键数据库维护？"
      class="max-w-md max-h-[85vh] overflow-y-auto"
    >
      <div class="text-xs text-ink-secondary leading-relaxed space-y-2">
        <p>即将向后台任务队列提交「一键数据库维护」任务，执行以下无损优化：</p>
        <ul class="list-disc pl-5 space-y-1">
          <li>按当前「拼音排序」配置分批重算全部条目的 SortName 与 PinyinInitials</li>
          <li>重建 SQLite FTS5 全文检索索引（PostgreSQL 自动跳过）</li>
          <li>清理磁盘文件已不存在的失效本地图片记录</li>
          <li>按相同 TMDB ID 安全合并重复演职员记录</li>
        </ul>
      </div>
      <template #footer>
        <div class="flex justify-end gap-2">
          <n-button size="small" secondary @click="showMaintConfirm = false">取消</n-button>
          <n-button size="small" type="warning" :loading="maintRunning" @click="confirmRunMaintenance">立即执行</n-button>
        </div>
      </template>
    </n-modal>

    <DirectoryPicker
      v-model:show="pickerOpen"
      :title="pickerTitle"
      :selected-paths="pickerSelected"
      @select="onPickerSelect"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useConfirm } from '../composables/useConfirm'
import { NButton, NCard, NCheckbox, NForm, NFormItem, NInput, NInputNumber, NModal, NProgress, NSwitch, NTag, useMessage } from 'naive-ui'
import {
  apiFetch,
  exportMediaInfo,
  getEnhanceConfig,
  getLoggingConfig,
  getLoggingEntries,
  getMediaInfoConfig,
  getNetProxyConfig,
  getToken,
  restoreMediaInfo,
  runDatabaseMaintenance,
  testNetProxy,
  updateEnhanceConfig,
  updateLoggingConfig,
  updateMediaInfoConfig,
  updateNetProxyConfig,
} from '../api/client'
import DirectoryPicker from './DirectoryPicker.vue'

const message = useMessage()
const { confirmAction, confirmCatastrophic } = useConfirm()
const backups = ref<any[]>([])
const backupDir = ref('')
const backupDialect = ref('sqlite')
const apiKeys = ref<any[]>([])
const auditLogs = ref<any[]>([])

const newKeyName = ref('')
const createdPlainKey = ref('')

const showAdvancedMig = ref(false)
const migForm = reactive({
  emby_config_dir: '',
  users_db_path: '',
  library_db_path: '',
  snapshot_dir: '',
  root_default_dir: '',
  default_password: '',
  import_libraries: true,
  import_items: true,
  import_users: true,
  import_watch: true,
  overwrite: false,
  path_mappings: [] as { from: string; to: string }[],
})
const migPreview = ref<any>(null)
const migLoading = ref(false)

// Background migration task state. The import runs server-side in the task queue, so the
// wizard keeps only the task id here and polls it: a page reload or a closed tab never
// interrupts the migration.
const migTask = ref<any>(null)
const migTaskId = ref('')
let migPollTimer: ReturnType<typeof setInterval> | null = null
const MIG_TASK_STORAGE_KEY = 'emby-lite:migrate-task-id'

const migTaskRunning = computed(() => {
  const st = migTask.value?.status
  return st === 'pending' || st === 'running'
})
const migTaskPercent = computed(() => {
  const t = migTask.value
  if (!t || !t.total) return 0
  return Math.min(100, Math.round((t.progress / t.total) * 100))
})
const migTaskTagLabel = computed(() => {
  switch (migTask.value?.status) {
    case 'pending': return '排队中'
    case 'running': return '迁移中'
    case 'completed': return '已完成'
    case 'failed': return '失败'
    case 'cancelled': return '已取消'
    default: return '未知'
  }
})
const migTaskTagType = computed<'default' | 'info' | 'success' | 'warning' | 'error'>(() => {
  switch (migTask.value?.status) {
    case 'pending': return 'default'
    case 'running': return 'info'
    case 'completed': return 'success'
    case 'failed': return 'error'
    case 'cancelled': return 'warning'
    default: return 'default'
  }
})

// Visual directory picker state
const pickerOpen = ref(false)
const pickerTarget = ref<'config' | 'root' | 'mapping' | 'snapshot' | 'mediainfo' | 'deepdelete'>('config')
const pickerMappingIdx = ref(-1)

const pickerTitle = computed(() => {
  if (pickerTarget.value === 'config') return '选择原 Emby 配置根目录'
  if (pickerTarget.value === 'root') return '选择 Emby root/default 目录'
  if (pickerTarget.value === 'snapshot') return '选择旧库原始快照保存目录'
  if (pickerTarget.value === 'mediainfo') return '选择 MediaInfo JSON 存储根目录'
  if (pickerTarget.value === 'deepdelete') return '选择允许深度删除的白名单目录'
  return '选择映射后的本机目录'
})

const pickerSelected = computed(() => {
  if (pickerTarget.value === 'config' && migForm.emby_config_dir) return [migForm.emby_config_dir]
  if (pickerTarget.value === 'root' && migForm.root_default_dir) return [migForm.root_default_dir]
  if (pickerTarget.value === 'snapshot' && migForm.snapshot_dir) return [migForm.snapshot_dir]
  if (pickerTarget.value === 'mediainfo' && miCfg.mediainfo_json_root_folder) return [miCfg.mediainfo_json_root_folder]
  if (pickerTarget.value === 'deepdelete') return [...ddCfg.deep_delete_allowed_paths]
  if (pickerTarget.value === 'mapping' && pickerMappingIdx.value >= 0) {
    const val = migForm.path_mappings[pickerMappingIdx.value]?.to
    return val ? [val] : []
  }
  return []
})

function openPicker(target: 'config' | 'root' | 'mapping' | 'snapshot' | 'mediainfo' | 'deepdelete', idx = -1) {
  pickerTarget.value = target
  pickerMappingIdx.value = idx
  pickerOpen.value = true
}

function onPickerSelect(path: string) {
  if (pickerTarget.value === 'config') {
    migForm.emby_config_dir = path
  } else if (pickerTarget.value === 'root') {
    migForm.root_default_dir = path
  } else if (pickerTarget.value === 'snapshot') {
    migForm.snapshot_dir = path
  } else if (pickerTarget.value === 'mediainfo') {
    miCfg.mediainfo_json_root_folder = path
  } else if (pickerTarget.value === 'deepdelete') {
    if (path && !ddCfg.deep_delete_allowed_paths.includes(path)) {
      ddCfg.deep_delete_allowed_paths.push(path)
    }
  } else if (pickerTarget.value === 'mapping' && pickerMappingIdx.value >= 0) {
    migForm.path_mappings[pickerMappingIdx.value].to = path
  }
  pickerOpen.value = false
}

// Phase 1 & 4 Ops States (MediaInfo, NetProxy, DeepDelete, Maintenance, Logging)
const miSaving = ref(false)
const miExporting = ref(false)
const miRestoring = ref(false)
const miCfg = reactive<any>({
  enable_mediainfo_prefetch: true,
  extract_mediainfo_on_item_detail: false,
  delete_mediainfo_json_on_remove: false,
  watch_strm_content_changes: true,
  mediainfo_json_root_folder: '',
  extract_mediainfo_attempt_count: 3,
  max_concurrent_count: 1,
})

const proxySaving = ref(false)
const proxyTesting = ref(false)
const proxyTestRes = ref<any>(null)
const proxyCfg = reactive<any>({
  enable_proxy_server: false,
  has_proxy_server_url: false,
  proxy_server_url_display: '',
  proxy_server_url: '',
  clear_proxy_server_url: false,
  proxy_domains: '',
  ignore_certificate_validation: false,
  enable_gzip: true,
  custom_local_discovery_address: '',
})

const ddSaving = ref(false)
const ddCfg = reactive({
  enable_deep_delete: false,
  deep_delete_allowed_paths: [] as string[],
})
const showMaintConfirm = ref(false)
const maintRunning = ref(false)

const logSaving = ref(false)
const logLoading = ref(false)
const logEntries = ref<any[]>([])
const logCfg = reactive({
  system_log_name_blacklist: '',
  enable_detailed_network_request_logging: true,
  enable_system_log_reverse: false,
})

async function loadOpsExtras() {
  const [mi, np, enh, lc] = await Promise.all([
    getMediaInfoConfig().catch(() => null),
    getNetProxyConfig().catch(() => null),
    getEnhanceConfig().catch(() => null),
    getLoggingConfig().catch(() => null),
  ])
  if (mi) Object.assign(miCfg, mi)
  if (np) Object.assign(proxyCfg, np, { proxy_server_url: '', clear_proxy_server_url: false })
  if (enh) {
    ddCfg.enable_deep_delete = Boolean(enh.enable_deep_delete)
    ddCfg.deep_delete_allowed_paths = Array.isArray(enh.deep_delete_allowed_paths) ? [...enh.deep_delete_allowed_paths] : []
  }
  if (lc) Object.assign(logCfg, lc)
  await loadLogEntries()
}

async function saveMediaInfoCfg() {
  miSaving.value = true
  try {
    const saved = await updateMediaInfoConfig(miCfg)
    Object.assign(miCfg, saved)
    message.success('MediaInfo 持久化配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    miSaving.value = false
  }
}

async function runMediaInfoExport() {
  miExporting.value = true
  try {
    await exportMediaInfo({})
    message.success('MediaInfo 批量备份任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '启动备份失败')
  } finally {
    miExporting.value = false
  }
}

async function runMediaInfoRestore() {
  miRestoring.value = true
  try {
    await restoreMediaInfo({})
    message.success('MediaInfo 批量恢复任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '启动恢复失败')
  } finally {
    miRestoring.value = false
  }
}

async function saveProxyCfg() {
  proxySaving.value = true
  try {
    const saved = await updateNetProxyConfig(proxyCfg)
    Object.assign(proxyCfg, saved, { proxy_server_url: '', clear_proxy_server_url: false })
    message.success('全局代理与局域网发现配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存代理配置失败')
  } finally {
    proxySaving.value = false
  }
}

async function runProxyTest() {
  proxyTesting.value = true
  proxyTestRes.value = null
  try {
    proxyTestRes.value = await testNetProxy(
      proxyCfg.proxy_server_url ? { proxy_server_url: proxyCfg.proxy_server_url } : {},
    )
  } catch (e: any) {
    proxyTestRes.value = { ok: false, error: e.message || '测试失败' }
  } finally {
    proxyTesting.value = false
  }
}

async function saveDeepDeleteCfg() {
  ddSaving.value = true
  try {
    const latest = await getEnhanceConfig()
    const saved = await updateEnhanceConfig({
      ...latest,
      enable_deep_delete: ddCfg.enable_deep_delete,
      deep_delete_allowed_paths: ddCfg.deep_delete_allowed_paths,
    })
    ddCfg.enable_deep_delete = Boolean(saved.enable_deep_delete)
    ddCfg.deep_delete_allowed_paths = Array.isArray(saved.deep_delete_allowed_paths) ? [...saved.deep_delete_allowed_paths] : []
    message.success('深度删除安全策略已保存')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    ddSaving.value = false
  }
}

async function confirmRunMaintenance() {
  maintRunning.value = true
  try {
    await runDatabaseMaintenance()
    showMaintConfirm.value = false
    message.success('一键数据库维护任务已提交，请在「后台任务」页查看进度')
  } catch (e: any) {
    message.error(e.message || '提交维护任务失败')
  } finally {
    maintRunning.value = false
  }
}

async function saveLogCfg() {
  logSaving.value = true
  try {
    const saved = await updateLoggingConfig(logCfg)
    Object.assign(logCfg, saved)
    message.success('日志配置已保存')
    await loadLogEntries()
  } catch (e: any) {
    message.error(e.message || '保存日志配置失败')
  } finally {
    logSaving.value = false
  }
}

async function loadLogEntries() {
  logLoading.value = true
  try {
    const res = await getLoggingEntries(200)
    logEntries.value = res.entries || []
  } catch {
    // ignore
  } finally {
    logLoading.value = false
  }
}

function addPathMapping() {
  migForm.path_mappings.push({ from: '', to: '' })
}

function removePathMapping(idx: number) {
  migForm.path_mappings.splice(idx, 1)
}

function buildMigrationPayload() {
  return {
    emby_config_dir: migForm.emby_config_dir.trim(),
    users_db_path: migForm.users_db_path.trim(),
    library_db_path: migForm.library_db_path.trim(),
    snapshot_dir: migForm.snapshot_dir.trim(),
    root_default_dir: migForm.root_default_dir.trim(),
    default_password: migForm.default_password,
    import_libraries: migForm.import_libraries,
    import_items: migForm.import_items,
    import_users: migForm.import_users,
    import_watch: migForm.import_watch,
    overwrite: migForm.overwrite,
    path_mappings: migForm.path_mappings
      .map((m) => ({ from: m.from.trim(), to: m.to.trim() }))
      .filter((m) => m.from && m.to),
  }
}

function formatTime(iso: string) {
  return iso ? new Date(iso).toLocaleString() : ''
}

async function load() {
  const [b, k, a] = await Promise.all([
    apiFetch('/api/admin/backups'),
    apiFetch('/api/admin/keys'),
    apiFetch('/api/admin/audit-logs'),
  ])
  backups.value = b.items || []
  backupDir.value = b.backup_dir || ''
  backupDialect.value = b.dialect || 'sqlite'
  apiKeys.value = k.items || []
  auditLogs.value = a.items || []
}

async function createBackup(format: string) {
  try {
    await apiFetch('/api/admin/backups', { method: 'POST', body: JSON.stringify({ format }) })
    message.success('备份已创建')
    await load()
  } catch (e: any) {
    message.error(e.message || '备份失败')
  }
}

function downloadBackup(filename: string) {
  window.open(`/api/admin/backups/${encodeURIComponent(filename)}/download?api_key=${encodeURIComponent(getToken())}`, '_blank')
}

async function restoreBackup(filename: string) {
  const ok = await confirmCatastrophic({
    title: '从备份恢复数据库',
    content: `将用备份「${filename}」覆盖当前数据库中的用户、条目、观看进度与设置。当前数据会被替换且无法找回，建议先创建一份新备份。`,
    positiveText: '确认覆盖数据库',
  })
  if (!ok) return
  try {
    const res = await apiFetch(`/api/admin/backups/${encodeURIComponent(filename)}/restore`, {
      method: 'POST',
      body: JSON.stringify({ confirm: true }),
    })
    message.success(`恢复完成（用户 ${res.counts?.users ?? 0}，条目 ${res.counts?.items ?? 0}）`)
    await load()
  } catch (e: any) {
    message.error(e.message || '恢复失败')
  }
}

async function deleteBackup(filename: string) {
  const ok = await confirmAction({
    title: '删除备份',
    content: `将永久删除备份文件「${filename}」。`,
    positiveText: '删除',
  })
  if (!ok) return
  await apiFetch(`/api/admin/backups/${encodeURIComponent(filename)}`, { method: 'DELETE' })
  message.success('备份已删除')
  await load()
}

async function previewMigration() {
  migLoading.value = true
  try {
    migPreview.value = await apiFetch('/api/admin/migration/emby/preview', {
      method: 'POST',
      body: JSON.stringify(buildMigrationPayload()),
    })
    message.success('预检完成')
  } catch (e: any) {
    message.error(e.message || '预检失败')
  } finally {
    migLoading.value = false
  }
}

async function runMigration() {
  migLoading.value = true
  try {
    // The endpoint only enqueues the job and returns 202 with a task id.
    const res = await apiFetch('/api/admin/migration/emby/import', {
      method: 'POST',
      body: JSON.stringify(buildMigrationPayload()),
    })
    migPreview.value = null
    await resumeMigrationTask(res.task_id)
    message.success(res.queued ? '迁移任务已提交后台执行' : '已有相同的迁移任务在执行中')
  } catch (e: any) {
    message.error(e.message || '迁移提交失败')
  } finally {
    migLoading.value = false
  }
}

async function fetchMigrationTask(taskId: string) {
  return await apiFetch(`/api/admin/tasks/${taskId}`)
}

// clearStoredMigrationTask forgets the tracked job so a reload starts a clean wizard.
function clearStoredMigrationTask() {
  migTaskId.value = ''
  try {
    localStorage.removeItem(MIG_TASK_STORAGE_KEY)
  } catch {
    // storage may be unavailable; the in-memory state above is enough
  }
}

function stopMigrationPolling() {
  if (migPollTimer) {
    clearInterval(migPollTimer)
    migPollTimer = null
  }
}

// resumeMigrationTask reattaches the wizard to a running job, e.g. after a page reload.
async function resumeMigrationTask(taskId: string) {
  migTaskId.value = taskId
  try {
    localStorage.setItem(MIG_TASK_STORAGE_KEY, taskId)
  } catch {
    // storage can be unavailable in private mode; polling still works this session
  }
  stopMigrationPolling()
  try {
    migTask.value = await fetchMigrationTask(taskId)
  } catch {
    // The task row is gone (fresh database or pruned history): drop the stale handle
    // instead of retrying it on every page load.
    migTask.value = null
    clearStoredMigrationTask()
    return
  }
  if (migTaskRunning.value) {
    migPollTimer = setInterval(pollMigrationTask, 2000)
  } else {
    await settleMigrationTask()
  }
}

async function pollMigrationTask() {
  if (!migTaskId.value) return
  try {
    migTask.value = await fetchMigrationTask(migTaskId.value)
  } catch {
    return
  }
  if (!migTaskRunning.value) {
    stopMigrationPolling()
    await settleMigrationTask()
  }
}

// settleMigrationTask reports the final outcome once the task leaves pending/running.
async function settleMigrationTask() {
  const t = migTask.value
  if (!t) return
  // The task reached a terminal state, so a later page load should not reattach to it.
  clearStoredMigrationTask()
  if (t.status === 'completed') {
    message.success(t.message || '迁移完成')
    await load()
  } else if (t.status === 'failed') {
    message.error(`迁移失败：${t.error || t.message || '未知错误'}`)
  } else if (t.status === 'cancelled') {
    message.warning('迁移已取消')
  }
}

async function cancelMigrationTask() {
  if (!migTask.value?.id) return
  try {
    await apiFetch(`/api/admin/tasks/${migTask.value.id}/cancel`, { method: 'POST' })
    message.success('已请求取消迁移')
    stopMigrationPolling()
    await resumeMigrationTask(migTask.value.id)
  } catch (e: any) {
    message.error(e.message || '取消失败')
  }
}

async function createKey() {
  if (!newKeyName.value.trim()) return
  const res = await apiFetch('/api/admin/keys', {
    method: 'POST',
    body: JSON.stringify({ name: newKeyName.value.trim() }),
  })
  createdPlainKey.value = res.key
  newKeyName.value = ''
  message.success('API Key 已生成')
  await load()
}

async function deleteKey(id: string) {
  const ok = await confirmAction({
    title: '吊销 API Key',
    content: '吊销后使用该 Key 的客户端会立即失去访问权限，且无法恢复。',
    positiveText: '吊销',
  })
  if (!ok) return
  await apiFetch(`/api/admin/keys/${id}`, { method: 'DELETE' })
  message.success('API Key 已吊销')
  await load()
}

onMounted(async () => {
  await Promise.all([load(), loadOpsExtras()])
  // Reattach to a migration started before this page load, so a refresh never hides progress.
  const saved = (() => {
    try {
      return localStorage.getItem(MIG_TASK_STORAGE_KEY) || ''
    } catch {
      // storage can be unavailable; treat it as "nothing to resume"
      return ''
    }
  })()
  if (saved) await resumeMigrationTask(saved)
})

onBeforeUnmount(stopMigrationPolling)
</script>
