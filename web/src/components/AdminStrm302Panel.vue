<template>
  <div>
    <!-- Global Settings Card -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">STRM 302 解析管线</h2>
          <p class="admin-section-desc">
            对命中的 <code class="font-mono">.strm</code> 内网/中间服务地址隐藏上游地址并统一收口到
            <code class="font-mono">/Videos/:id/stream</code>，由服务端透传客户端 UA 解析最终公网直链后返回 302。
          </p>
        </div>
        <div class="admin-section-actions">
          <n-button size="small" secondary :loading="clearingCache" @click="clearCache">
            清空 302 缓存
          </n-button>
          <n-button size="small" secondary :loading="loading" @click="loadConfig">刷新</n-button>
          <n-button size="small" type="primary" :loading="saving" :disabled="!loaded" @click="saveConfig">
            保存配置
          </n-button>
        </div>
      </div>

      <div class="space-y-4">
        <div
          v-if="loadError"
          class="admin-well px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
        >
          <span>{{ loadError }}</span>
          <n-button size="tiny" secondary @click="loadConfig">重试</n-button>
        </div>
        <div class="text-xs text-ink-muted leading-relaxed">
          对命中的 <code class="font-mono">.strm</code> 内网/中间服务地址（如 OpenList / AList / CloudDrive2 / Symedia），
          在 <code class="font-mono">PlaybackInfo</code> 隐藏上游地址并统一收口到
          <code class="font-mono">/Videos/:id/stream</code>，由服务端透传客户端 UA 解析最终公网直链后返回 302。
          未命中规则的 <code class="font-mono">.strm</code> 保持原样直出 302，不主动发起服务端请求。
        </div>

        <div class="admin-list">
          <div v-if="!embedded" class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">启用 STRM 302</div>
              <div class="text-xs text-ink-muted">总开关（按规则顺序匹配）</div>
            </div>
            <n-switch v-model:value="cfg.enabled" aria-label="启用 STRM 302" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">播放时实时读盘</div>
              <div class="text-xs text-ink-muted">回读 .strm 防外部静默改写</div>
            </div>
            <n-switch v-model:value="cfg.read_disk_on_play" aria-label="播放时实时读盘" />
          </div>

          <div class="py-3 border-b border-[var(--border)] space-y-1">
            <div class="text-xs font-medium text-ink-secondary">默认缓存 TTL（秒）</div>
            <n-input-number
              v-model:value="cfg.default_ttl_seconds"
              aria-label="默认缓存 TTL（秒）"
              size="small"
              :min="0"
              :max="86400"
              :step="60"
              class="w-full"
            />
          </div>

          <div class="py-3 border-b border-[var(--border)] last:border-b-0 space-y-1">
            <div class="text-xs font-medium text-ink-secondary">STRM 异步探测并发上限</div>
            <n-input-number
              v-model:value="cfg.probe_concurrency"
              aria-label="STRM 异步探测并发上限"
              size="small"
              :min="1"
              :max="8"
              class="w-full"
            />
          </div>
        </div>

        <div class="pt-3 border-t border-[var(--border)] space-y-1.5">
          <div class="text-xs font-medium text-ink-secondary">全局 302 客户端黑名单（命中时绕过 302 规则改走原样直出）</div>
          <n-input
            v-model:value="globalBlacklistText"
            size="small"
            aria-label="全局 302 客户端黑名单"
            placeholder="逗号分隔客户端或 UA 关键词，例如：Infuse, Fileball, SenPlayer"
          />
        </div>
      </div>
    </section>

    <!-- Ordered Rules Card -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">解析规则</h2>
          <p class="admin-section-desc">按顺序匹配第一条启用的规则</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="small" secondary @click="openTemplate('openlist_follow')">
            + OpenList /d/ 跟随
          </n-button>
          <n-button size="small" secondary @click="openTemplate('openlist_api')">
            + OpenList API
          </n-button>
          <n-button size="small" type="primary" @click="openCreate">+ 新增规则</n-button>
        </div>
      </div>

      <div v-if="loading && cfg.rules.length === 0" class="py-10 text-center text-sm text-ink-muted">
        加载中...
      </div>

      <div v-else-if="cfg.rules.length === 0" class="py-10 text-center space-y-2">
        <div class="text-sm text-ink-muted">
          尚未配置任何 STRM 302 规则。点击上方模板按钮或「新增规则」快速创建。
        </div>
        <div class="text-xs text-ink-muted">
          支持前缀 / 正则匹配、URL 重写、上游 HTTP 302 跟随与 OpenList / AList API 直链获取。
        </div>
      </div>

      <div v-else class="admin-list">
        <div
          v-for="(rule, idx) in cfg.rules"
          :key="rule.id || idx"
          class="admin-row flex-wrap"
        >
          <div class="space-y-1.5 min-w-0 flex-1 basis-full sm:basis-auto">
            <div class="flex items-center flex-wrap gap-2">
              <span class="text-xs font-mono text-ink-muted">#{{ idx + 1 }}</span>
              <span class="font-semibold text-ink">{{ rule.name || '未命名规则' }}</span>
              <n-tag size="tiny" :type="rule.enabled ? 'success' : 'default'">
                {{ rule.enabled ? '已启用' : '已停用' }}
              </n-tag>
              <n-tag size="tiny" type="info">{{ modeLabel(rule.mode) }}</n-tag>
              <n-tag size="tiny">{{ rule.match_type === 'regex' ? '正则' : '前缀' }}</n-tag>
              <n-tag v-if="rule.forward_user_agent" size="tiny" type="success">透传 UA</n-tag>
              <n-tag v-if="rule.allow_proxy_fallback" size="tiny" type="warning">允许反代兜底</n-tag>
              <n-tag v-if="rule.mode === 'openlist_api' && rule.has_openlist_token" size="tiny" type="info">
                Token 已配置
              </n-tag>
            </div>

            <div class="text-xs text-ink-secondary font-mono break-all">
              匹配：{{ rule.match_pattern }}
            </div>

            <div v-if="rule.rewrite_from" class="text-xs text-ink-muted font-mono break-all">
              重写：{{ rule.rewrite_from }} → {{ rule.rewrite_to || '(空)' }}
            </div>

            <div class="text-xs text-ink-muted flex flex-wrap gap-x-3 gap-y-1">
              <span v-if="rule.mode === 'http_follow'">最大跳数：{{ rule.max_hops || 3 }}</span>
              <span v-if="rule.mode === 'openlist_api'">OpenList：{{ rule.openlist_base_url }}</span>
              <span v-if="rule.mode === 'openlist_api' && rule.openlist_path_prefix">
                路径前缀：{{ rule.openlist_path_prefix }}
              </span>
              <span>
                缓存 TTL：{{
                  rule.cache_ttl_seconds < 0
                    ? '禁用'
                    : rule.cache_ttl_seconds === 0
                      ? `继承默认 (${cfg.default_ttl_seconds}s)`
                      : `${rule.cache_ttl_seconds}s`
                }}
              </span>
              <span>超时：{{ rule.timeout_seconds || 10 }}s</span>
            </div>
          </div>

          <div class="flex flex-wrap items-center gap-1.5 max-w-full">
            <n-switch
              :value="rule.enabled"
              size="small"
              :aria-label="'启用规则 ' + (rule.name || idx + 1)"
              @update:value="(v: boolean) => toggleRule(idx, v)"
            />
            <n-button
              size="tiny"
              secondary
              :disabled="idx === 0"
              aria-label="上移该规则"
              @click="moveRule(idx, -1)"
            >
              ↑
            </n-button>
            <n-button
              size="tiny"
              secondary
              :disabled="idx === cfg.rules.length - 1"
              aria-label="下移该规则"
              @click="moveRule(idx, 1)"
            >
              ↓
            </n-button>
            <n-button size="small" secondary @click="openEdit(idx)">编辑</n-button>
            <n-button size="small" type="error" quaternary @click="removeRule(idx)">删除</n-button>
          </div>
        </div>
      </div>
    </section>

    <!-- Online Diagnostic Tester Card -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">在线测试解析</h2>
          <p class="admin-section-desc">实时查看规则命中、每跳跳转与耗时</p>
        </div>
      </div>
      <div class="space-y-3">
        <div class="grid grid-cols-1 lg:grid-cols-12 gap-3">
          <div class="lg:col-span-6">
            <div class="text-xs text-ink-muted mb-1">STRM 目标 URL</div>
            <n-input
              v-model:value="testForm.url"
              size="small"
              aria-label="STRM 目标 URL"
              placeholder="例如：http://127.0.0.1:5244/d/115/电影/沙丘 (2021).mkv"
            />
          </div>
          <div class="lg:col-span-4">
            <div class="text-xs text-ink-muted mb-1">模拟播放器 User-Agent</div>
            <n-input
              v-model:value="testForm.user_agent"
              size="small"
              aria-label="模拟播放器 User-Agent"
              placeholder="留空则使用当前浏览器 UA"
            />
          </div>
          <div class="lg:col-span-2 flex items-end gap-2">
            <n-button
              size="small"
              type="primary"
              class="w-full"
              :loading="testing"
              @click="runTest"
            >
              测试解析
            </n-button>
          </div>
        </div>

        <div class="flex items-center flex-wrap gap-2 text-xs">
          <span class="text-ink-muted">快捷 UA：</span>
          <button
            v-for="preset in uaPresets"
            :key="preset.label"
            type="button"
            class="px-2 py-0.5 text-ink-secondary hover:text-[var(--accent)] transition"
            :aria-label="'使用 ' + preset.label + ' 作为测试 User-Agent'"
            @click="testForm.user_agent = preset.value"
          >
            {{ preset.label }}
          </button>
          <span class="ml-auto flex items-center gap-1.5 text-ink-muted">
            <n-checkbox v-model:checked="testForm.bypass_cache" size="small">
              绕过缓存强制实测
            </n-checkbox>
          </span>
        </div>

        <div v-if="testResult" class="admin-well p-4 space-y-2.5 text-xs">
          <div class="flex items-center flex-wrap gap-2">
            <n-tag size="small" :type="testResult.ok ? 'success' : 'error'">
              {{ testResult.ok ? '解析成功' : '解析失败' }}
            </n-tag>
            <n-tag v-if="testResult.resolution?.action" size="small" type="info">
              动作：{{ actionLabel(testResult.resolution.action) }}
            </n-tag>
            <n-tag v-if="testResult.resolution?.rule_name" size="small">
              命中规则：{{ testResult.resolution.rule_name }}
            </n-tag>
            <n-tag v-if="testResult.resolution?.cached" size="small" type="warning">命中缓存</n-tag>
            <span v-if="testResult.resolution?.ttl_seconds" class="text-ink-muted">
              建议缓存：{{ testResult.resolution.ttl_seconds }}s
            </span>
            <span class="text-ink-muted ml-auto">
              耗时：{{ testResult.resolution?.duration_ms ?? 0 }} ms
            </span>
          </div>

          <div v-if="testResult.error" class="text-[var(--text-secondary)] font-mono break-all">
            错误：{{ testResult.error }}
          </div>

          <div v-if="testResult.resolution?.target_url" class="space-y-1">
            <div class="text-ink-muted">最终目标 URL：</div>
            <div class="font-mono text-[var(--text-primary)] break-all">
              {{ testResult.resolution.target_url }}
            </div>
          </div>

          <div v-if="(testResult.resolution?.hops || []).length > 0" class="space-y-1.5 pt-1">
            <div class="text-ink-muted font-semibold">跳转追踪明细：</div>
            <div
              v-for="hop in testResult.resolution.hops"
              :key="hop.hop"
              class="border-l-2 border-[var(--border-strong)] pl-3 font-mono space-y-1"
            >
              <div class="flex items-center justify-between gap-2">
                <span>
                  #{{ hop.hop }} [{{ hop.method }}]
                  <strong v-if="hop.status_code">HTTP {{ hop.status_code }}</strong>
                </span>
                <span class="text-ink-muted">{{ hop.duration_ms }} ms</span>
              </div>
              <div class="text-ink-secondary break-all">Req: {{ hop.request_url }}</div>
              <div v-if="hop.location" class="text-[var(--accent)] break-all">
                Loc: {{ hop.location }}
              </div>
              <div v-if="hop.note" class="text-ink-muted font-sans">{{ hop.note }}</div>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- Rule Create / Edit Modal -->
    <n-modal
      v-model:show="showEditor"
      preset="card"
      :title="editingIndex >= 0 ? '编辑 STRM 302 规则' : '新增 STRM 302 规则'"
      class="max-w-2xl max-h-[85vh] overflow-y-auto"
      :segmented="{ content: 'soft', footer: 'soft' }"
    >
      <div class="max-h-[72vh] overflow-y-auto pr-1">
        <n-form label-placement="top" size="small">
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <n-form-item label="规则名称" class="sm:col-span-2">
              <n-input v-model:value="form.name" aria-label="规则名称" placeholder="例如：OpenList 115 直链跟随" />
            </n-form-item>
            <n-form-item label="状态">
              <div class="flex items-center gap-2 h-7">
                <n-switch v-model:value="form.enabled" aria-label="规则状态" />
                <span class="text-xs text-ink-secondary">{{ form.enabled ? '启用' : '停用' }}</span>
              </div>
            </n-form-item>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <n-form-item label="匹配方式">
              <n-select v-model:value="form.match_type" aria-label="匹配方式" :options="matchTypeOptions" />
            </n-form-item>
            <n-form-item label="匹配模式（命中此规则的 STRM URL）" class="sm:col-span-2">
              <n-input
                v-model:value="form.match_pattern"
                aria-label="匹配模式"
                placeholder="例如：http://127.0.0.1:5244/d/ 或 ^http://openlist:5244/"
              />
            </n-form-item>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <n-form-item label="URL 重写：源前缀/正则（可选）">
              <n-input
                v-model:value="form.rewrite_from"
                aria-label="URL 重写源前缀 / 正则"
                placeholder="例如：http://192.168.1.10:5244"
              />
            </n-form-item>
            <n-form-item label="URL 重写：替换为（可选）">
              <n-input
                v-model:value="form.rewrite_to"
                aria-label="URL 重写替换为"
                placeholder="例如：http://127.0.0.1:5244"
              />
            </n-form-item>
          </div>

          <n-form-item label="解析模式">
            <n-select v-model:value="form.mode" aria-label="解析模式" :options="modeOptions" />
          </n-form-item>

          <!-- HTTP Follow Options -->
          <div v-if="form.mode === 'http_follow'" class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <n-form-item label="最大跟随跳数 (1-10)">
              <n-input-number v-model:value="form.max_hops" aria-label="最大跟随跳数" :min="1" :max="10" class="w-full" />
            </n-form-item>
            <n-form-item label="单跳超时（秒）">
              <n-input-number
                v-model:value="form.timeout_seconds"
                aria-label="单跳超时（秒）"
                :min="2"
                :max="60"
                class="w-full"
              />
            </n-form-item>
          </div>

          <!-- OpenList / AList API Options -->
          <div v-if="form.mode === 'openlist_api'" class="space-y-2 admin-well p-3.5 mb-3">
            <div class="text-xs font-semibold text-ink">OpenList / AList API 参数</div>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <n-form-item label="OpenList 服务地址">
                <n-input
                  v-model:value="form.openlist_base_url"
                  aria-label="OpenList 服务地址"
                  placeholder="例如：http://127.0.0.1:5244"
                />
              </n-form-item>
              <n-form-item label="逻辑路径前缀（可选）">
                <n-input
                  v-model:value="form.openlist_path_prefix"
                  aria-label="逻辑路径前缀"
                  placeholder="例如：/115（自动补齐在提取路径前）"
                />
              </n-form-item>
            </div>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <n-form-item label="API Token（AES-GCM 加密存库，只写不回显）">
                <n-input
                  v-model:value="form.openlist_token"
                  type="password"
                  show-password-on="click"
                  aria-label="OpenList API Token"
                  :placeholder="form.has_openlist_token ? '已保存（留空保持不变）' : '留空则匿名调用'"
                />
                <div v-if="form.has_openlist_token" class="mt-1">
                  <n-checkbox v-model:checked="form.clear_openlist_token" size="small">
                    清除已保存的 Token
                  </n-checkbox>
                </div>
              </n-form-item>
              <n-form-item label="目录密码（可选，加密存库）">
                <n-input
                  v-model:value="form.openlist_password"
                  type="password"
                  show-password-on="click"
                  aria-label="OpenList 目录密码"
                  :placeholder="form.has_openlist_password ? '已保存（留空保持不变）' : '无密码留空'"
                />
                <div v-if="form.has_openlist_password" class="mt-1">
                  <n-checkbox v-model:checked="form.clear_openlist_password" size="small">
                    清除已保存的目录密码
                  </n-checkbox>
                </div>
              </n-form-item>
            </div>
            <n-form-item label="请求超时（秒）">
              <n-input-number
                v-model:value="form.timeout_seconds"
                aria-label="请求超时（秒）"
                :min="2"
                :max="60"
                class="w-full"
              />
            </n-form-item>
          </div>

          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3 items-center">
            <n-form-item label="缓存 TTL（0=继承默认，-1=禁用）">
              <n-input-number
                v-model:value="form.cache_ttl_seconds"
                aria-label="缓存 TTL（秒）"
                :min="-1"
                :max="86400"
                :step="60"
                class="w-full"
              />
            </n-form-item>
            <n-form-item label="透传客户端 User-Agent">
              <div class="flex items-center gap-2 h-7">
                <n-switch v-model:value="form.forward_user_agent" aria-label="透传客户端 User-Agent" />
                <span class="text-xs text-ink-muted">115 等必开</span>
              </div>
            </n-form-item>
            <n-form-item label="允许服务端反代兜底">
              <div class="flex items-center gap-2 h-7">
                <n-switch v-model:value="form.allow_proxy_fallback" aria-label="允许服务端反代兜底" />
                <span class="text-xs text-ink-muted">仅上游直出 200 时</span>
              </div>
            </n-form-item>
          </div>

          <n-form-item label="规则级客户端黑名单（可选，逗号分隔）">
            <n-input
              v-model:value="ruleBlacklistText"
              aria-label="规则级客户端黑名单"
              placeholder="命中此黑名单的客户端将跳过本规则，例如：Infuse, VidHub"
            />
          </n-form-item>
        </n-form>
      </div>

      <template #footer>
        <div class="flex justify-end gap-2">
          <n-button size="small" @click="showEditor = false">取消</n-button>
          <n-button size="small" type="primary" @click="commitRule">确定并保存</n-button>
        </div>
      </template>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  NButton,
  NCheckbox,
  NForm,
  NFormItem,
  NInput,
  NInputNumber,
  NModal,
  NSelect,
  NSwitch,
  NTag,
  useMessage,
} from 'naive-ui'
import { apiFetch } from '../api/client'
import { useConfirm } from '../composables/useConfirm'

interface Strm302Rule {
  id: string
  name: string
  enabled: boolean
  match_type: string
  match_pattern: string
  rewrite_from: string
  rewrite_to: string
  mode: string
  max_hops: number
  timeout_seconds: number
  openlist_base_url: string
  openlist_path_prefix: string
  has_openlist_token: boolean
  has_openlist_password: boolean
  openlist_token?: string
  clear_openlist_token?: boolean
  openlist_password?: string
  clear_openlist_password?: boolean
  forward_user_agent: boolean
  cache_ttl_seconds: number
  allow_proxy_fallback: boolean
  client_blacklist?: string
}

interface Strm302Config {
  enabled: boolean
  read_disk_on_play: boolean
  probe_concurrency: number
  default_ttl_seconds: number
  client_blacklist: string
  rules: Strm302Rule[]
}

const props = defineProps<{ embedded?: boolean; masterEnabled?: boolean }>()
const message = useMessage()
const { confirmAction } = useConfirm()
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const saving = ref(false)
const clearingCache = ref(false)
const testing = ref(false)
const showEditor = ref(false)
const editingIndex = ref(-1)

const cfg = reactive<Strm302Config>({
  enabled: false,
  read_disk_on_play: false,
  probe_concurrency: 2,
  default_ttl_seconds: 300,
  client_blacklist: '',
  rules: [],
})
const globalBlacklistText = ref('')
const ruleBlacklistText = ref('')


const testForm = reactive({
  url: '',
  user_agent: 'Infuse-Direct/8.0',
  bypass_cache: true,
})
const testResult = ref<any>(null)

const uaPresets = [
  { label: 'Infuse', value: 'Infuse-Direct/8.0' },
  { label: 'VidHub', value: 'VidHub/2.0' },
  { label: 'SenPlayer', value: 'SenPlayer/5.0' },
  { label: 'Yamby', value: 'Yamby/1.5' },
]

const matchTypeOptions = [
  { label: '前缀匹配 (prefix)', value: 'prefix' },
  { label: '正则匹配 (regex)', value: 'regex' },
]

const modeOptions = [
  { label: 'HTTP 302 跟随（通用 OpenList / CD2 / Symedia）', value: 'http_follow' },
  { label: 'OpenList / AList API（POST /api/fs/get）', value: 'openlist_api' },
  { label: '仅 URL 重写（直接 302）', value: 'rewrite_only' },
]

function emptyRule(): Strm302Rule {
  return {
    id: '',
    name: '',
    enabled: true,
    match_type: 'prefix',
    match_pattern: '',
    rewrite_from: '',
    rewrite_to: '',
    mode: 'http_follow',
    max_hops: 3,
    timeout_seconds: 10,
    openlist_base_url: '',
    openlist_path_prefix: '',
    has_openlist_token: false,
    has_openlist_password: false,
    openlist_token: '',
    clear_openlist_token: false,
    openlist_password: '',
    clear_openlist_password: false,
    forward_user_agent: true,
    cache_ttl_seconds: 0,
    allow_proxy_fallback: false,
    client_blacklist: '',
  }
}

const form = reactive<Strm302Rule>(emptyRule())

function modeLabel(mode: string) {
  switch (mode) {
    case 'http_follow':
      return 'HTTP 302 跟随'
    case 'openlist_api':
      return 'OpenList API'
    case 'rewrite_only':
      return '仅 URL 重写'
    default:
      return mode
  }
}

function actionLabel(action: string) {
  switch (action) {
    case 'redirect':
      return '302 重定向'
    case 'proxy':
      return '服务端反代兜底'
    case 'not_matched':
      return '未命中规则（走默认直出 302）'
    default:
      return action
  }
}

function applyServerConfig(data: any) {
  cfg.enabled = !!data?.enabled
  cfg.read_disk_on_play = !!data?.read_disk_on_play
  cfg.probe_concurrency = Number(data?.probe_concurrency || 2)
  cfg.default_ttl_seconds = Number(data?.default_ttl_seconds || 300)
  cfg.client_blacklist = typeof data?.client_blacklist === 'string' ? data.client_blacklist : ''
  globalBlacklistText.value = cfg.client_blacklist
  cfg.rules = Array.isArray(data?.rules)
    ? data.rules.map((r: any) => ({
        ...emptyRule(),
        ...r,
        client_blacklist: typeof r?.client_blacklist === 'string' ? r.client_blacklist : '',
      }))
    : []
}

async function loadConfig() {
  loading.value = true
  loadError.value = ''
  try {
    const data = await apiFetch('/api/admin/strm302/config')
    applyServerConfig(data)
    loaded.value = true
  } catch (e: any) {
    loadError.value = e?.message || '加载 STRM 302 配置失败'
    message.error(loadError.value)
  } finally {
    loading.value = false
  }
}

async function saveConfig() {
  if (!loaded.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  saving.value = true
  try {
    cfg.client_blacklist = globalBlacklistText.value.trim()
    const payload: Record<string, any> = { ...cfg }
    // In embedded mode the master switch lives in the plugin detail header; omit
    // `enabled` so a stale snapshot can never overwrite a concurrent toggle.
    if (props.embedded) delete payload.enabled
    const data = await apiFetch('/api/admin/strm302/config', {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
    applyServerConfig(data)
    if (data?.cache_invalidation_pending) {
      message.warning(
        data.warning ? `配置已保存，但缓存清理待重试：${data.warning}` : '配置已保存，但缓存清理待重试',
      )
    } else {
      message.success('STRM 302 配置已保存生效')
    }
  } catch (e: any) {
    message.error(e.message || '保存配置失败')
  } finally {
    saving.value = false
  }
}

function openCreate() {
  editingIndex.value = -1
  Object.assign(form, emptyRule())
  ruleBlacklistText.value = ''
  showEditor.value = true
}

function openTemplate(kind: 'openlist_follow' | 'openlist_api') {
  ruleBlacklistText.value = ''
  editingIndex.value = -1
  const r = emptyRule()
  if (kind === 'openlist_follow') {
    r.name = 'OpenList /d/ 302 跟随'
    r.match_pattern = 'http://127.0.0.1:5244/d/'
    r.mode = 'http_follow'
    r.max_hops = 3
  } else {
    r.name = 'OpenList API 直链解析'
    r.match_pattern = 'http://127.0.0.1:5244/d/'
    r.mode = 'openlist_api'
    r.openlist_base_url = 'http://127.0.0.1:5244'
  }
  Object.assign(form, r)
  showEditor.value = true
}

function openEdit(idx: number) {
  editingIndex.value = idx
  Object.assign(form, emptyRule(), cfg.rules[idx], {
    openlist_token: '',
    clear_openlist_token: false,
    openlist_password: '',
    clear_openlist_password: false,
  })
  ruleBlacklistText.value = typeof form.client_blacklist === 'string' ? form.client_blacklist : ''
  showEditor.value = true
}

async function commitRule() {
  form.client_blacklist = ruleBlacklistText.value.trim()
  if (!form.match_pattern.trim()) {
    message.warning('请填写匹配模式')
    return
  }
  if (form.mode === 'openlist_api' && !form.openlist_base_url.trim()) {
    message.warning('OpenList API 模式必须填写服务地址')
    return
  }
  const snapshot: Strm302Rule = { ...form }
  if (editingIndex.value >= 0) {
    cfg.rules.splice(editingIndex.value, 1, snapshot)
  } else {
    cfg.rules.push(snapshot)
    if (!cfg.enabled) cfg.enabled = true
  }
  showEditor.value = false
  await saveConfig()
}

async function toggleRule(idx: number, val: boolean) {
  cfg.rules[idx].enabled = val
  await saveConfig()
}

async function moveRule(idx: number, delta: number) {
  const next = idx + delta
  if (next < 0 || next >= cfg.rules.length) return
  const item = cfg.rules.splice(idx, 1)[0]
  cfg.rules.splice(next, 0, item)
  await saveConfig()
}

async function removeRule(idx: number) {
  const rule = cfg.rules[idx]
  const ok = await confirmAction({
    title: '删除解析规则',
    content: `将删除规则「${rule?.name || '#' + (idx + 1)}」，删除后命中该规则的 .strm 会回到默认直出 302。`,
    positiveText: '删除',
  })
  if (!ok) return
  cfg.rules.splice(idx, 1)
  await saveConfig()
}

async function clearCache() {
  const ok = await confirmAction({
    title: '清空解析缓存',
    content: '将清空全部 STRM 302 解析结果缓存，后续播放会重新向上游解析，可能短暂变慢。',
    positiveText: '清空',
  })
  if (!ok) return
  clearingCache.value = true
  try {
    await apiFetch('/api/admin/strm302/cache', { method: 'DELETE' })
    message.success('已清空全部 STRM 302 解析缓存')
  } catch (e: any) {
    message.error(e.message || '清空缓存失败')
  } finally {
    clearingCache.value = false
  }
}

async function runTest() {
  if (!testForm.url.trim()) {
    message.warning('请输入要测试的 STRM URL')
    return
  }
  testing.value = true
  testResult.value = null
  try {
    testResult.value = await apiFetch('/api/admin/strm302/test', {
      method: 'POST',
      body: JSON.stringify({
        url: testForm.url.trim(),
        user_agent: testForm.user_agent.trim(),
        bypass_cache: testForm.bypass_cache,
      }),
    })
  } catch (e: any) {
    message.error(e.message || '测试请求失败')
  } finally {
    testing.value = false
  }
}

onMounted(() => {
  loadConfig()
})

defineExpose({ loadConfig })
</script>
