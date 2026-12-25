<template>
  <div class="space-y-6">
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="TMDB 刮削配置（凭据加密存储，只写不回显）">
        <n-form label-placement="top" size="small" @submit.prevent="saveTMDB">
          <n-form-item>
            <template #label>
              <span>TMDB v3 API Key</span>
              <n-tag v-if="tmdbStatus.has_api_key" size="tiny" type="success" class="ml-2">已加密保存</n-tag>
            </template>
            <n-input v-model:value="tmdbForm.api_key" type="password" show-password-on="click" placeholder="留空表示保持现有密钥不变" />
          </n-form-item>
          <n-form-item>
            <template #label>
              <span>TMDB v4 Read Access Token（与上方二选一）</span>
              <n-tag v-if="tmdbStatus.has_read_token" size="tiny" type="success" class="ml-2">已加密保存</n-tag>
            </template>
            <n-input v-model:value="tmdbForm.read_token" type="password" show-password-on="click" placeholder="留空表示保持现有 Token 不变" />
          </n-form-item>
          <div class="grid grid-cols-2 gap-3">
            <n-form-item label="API Base URL（可填镜像）">
              <n-input v-model:value="tmdbForm.api_base_url" />
            </n-form-item>
            <n-form-item label="图片 Base URL">
              <n-input v-model:value="tmdbForm.image_base_url" />
            </n-form-item>
            <n-form-item label="语言">
              <n-input v-model:value="tmdbForm.language" placeholder="zh-CN" />
            </n-form-item>
            <n-form-item label="自动匹配分数阈值 (0-100)">
              <n-input-number v-model:value="tmdbForm.auto_threshold" :min="10" :max="100" class="w-full" />
            </n-form-item>
          </div>
          <n-form-item>
            <template #label>
              <span>HTTP / SOCKS 代理（可选）</span>
              <n-tag v-if="tmdbStatus.has_proxy" size="tiny" type="info" class="ml-2">已配置</n-tag>
            </template>
            <n-input v-model:value="tmdbForm.proxy_url" placeholder="http://127.0.0.1:7890（填 __clear__ 可清除）" />
          </n-form-item>
          <n-form-item>
            <n-checkbox v-model:checked="tmdbForm.write_nfo">刮削成功后自动回写本地 NFO</n-checkbox>
          </n-form-item>
          <div class="flex items-center gap-2">
            <n-button type="primary" attr-type="submit">保存配置</n-button>
            <n-button secondary :loading="testingTMDB" @click="testTMDB">测试连接</n-button>
          </div>
        </n-form>
      </n-card>

      <n-card size="small" title="待人工匹配队列（低置信度候选并列对比）">
        <template #header-extra>
          <n-button size="tiny" secondary @click="loadMatchQueue">刷新</n-button>
        </template>
        <div v-if="matchQueue.length === 0" class="py-10 text-center text-sm text-ink-muted">
          当前没有待人工确认的刮削条目
        </div>
        <div v-else class="space-y-4 max-h-[520px] overflow-y-auto pr-1">
          <div
            v-for="entry in matchQueue"
            :key="entry.item_id"
            class="rounded-2xl neu-inset p-3.5 space-y-3"
          >
            <div class="flex items-center justify-between gap-2">
              <div>
                <div class="text-sm font-semibold text-ink">
                  {{ entry.item_name }}
                  <span v-if="entry.item_year" class="text-ink-muted font-normal">({{ entry.item_year }})</span>
                </div>
                <div class="text-xs text-ink-muted">
                  类型：{{ entry.item_type }} · 最高匹配分：{{ entry.best_score }}
                </div>
              </div>
              <div class="flex items-center gap-1.5">
                <n-button size="tiny" secondary @click="openManualSearch(entry)">手动搜索/识别</n-button>
                <n-button size="tiny" type="warning" quaternary @click="ignoreMatch(entry.item_id)">忽略</n-button>
              </div>
            </div>

            <div v-if="entry.candidates && entry.candidates.length > 0" class="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div
                v-for="c in entry.candidates.slice(0, 4)"
                :key="candidateKey(c)"
                class="flex gap-2.5 p-2 rounded-xl glass-card"
              >
                <img
                  v-if="c.poster_url"
                  :src="c.poster_url"
                  alt=""
                  class="w-12 h-[72px] object-cover rounded-lg shrink-0 bg-[var(--surface-sunken)]"
                />
                <div class="min-w-0 flex-1 space-y-1">
                  <div class="text-xs font-semibold text-ink truncate">{{ c.title }} ({{ c.year || '?' }})</div>
                  <div class="text-[11px] text-[var(--accent)] font-medium">
                    匹配分 {{ c.score }} · ★ {{ c.rating }}
                    <span v-if="c.number"> · 番号 {{ c.number }}</span>
                  </div>
                  <div class="text-[10px] text-ink-muted truncate">
                    {{ candidateSourceLabel(c) }}<span v-if="candidateRefLabel(c)"> · {{ candidateRefLabel(c) }}</span>
                  </div>
                  <div class="text-[10px] text-ink-muted truncate">{{ (c.reasons || []).join(' / ') }}</div>
                  <n-button
                    size="tiny"
                    type="primary"
                    secondary
                    :loading="resolvingMatch"
                    @click="resolveMatch(entry.item_id, c)"
                  >
                    选用此匹配
                  </n-button>
                </div>
              </div>
            </div>
            <div v-else class="text-xs text-ink-muted">无自动候选，请点击“手动搜索/识别”定位。</div>
          </div>
        </div>
      </n-card>
    </div>

    <!-- Phase 3: TMDB Enhance, Episode Groups, Douban Roles & Recent Metadata Refresh -->
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
      <n-card size="small" title="TMDB 中文回退、剧集组与豆瓣角色名增强">
        <template #header-extra>
          <n-button size="tiny" type="primary" :loading="savingScraperEnh" @click="saveScraperEnhance">保存增强配置</n-button>
        </template>
        <n-form label-placement="top" size="small">
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 mb-3">
            <n-checkbox v-model:checked="scraperEnh.enable_alternative_title_fallback">启用中文备选语言回退链</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.block_non_fallback_language">屏蔽非备选语言（英文）简介</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.enable_original_poster">优先使用原语言海报</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.enable_moviedb_episode_group">支持 TMDB 剧集组 (TmdbEg)</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.enable_local_episode_group">读取本地 episodegroup.json</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.enable_missing_episodes_enhance">启用缺失剧集查询增强</n-checkbox>
            <n-checkbox v-model:checked="scraperEnh.enable_douban_role">全局启用豆瓣中文角色名补全</n-checkbox>
          </div>
          <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <n-form-item label="备选语言回退顺序" class="sm:col-span-2">
              <n-select
                v-model:value="scraperEnh.fallback_languages"
                multiple
                :options="fallbackLangOptions"
                placeholder="zh-SG, zh-HK, zh-TW"
              />
            </n-form-item>
            <n-form-item label="刮削并发数">
              <n-input-number v-model:value="scraperEnh.max_concurrent_count" :min="1" :max="20" class="w-full" />
            </n-form-item>
          </div>
        </n-form>
      </n-card>

      <n-card size="small" title="刷新最近入库元数据（补全刚开播/缺中文条目）">
        <template #header-extra>
          <div class="flex items-center gap-1.5">
            <n-button size="tiny" secondary :loading="savingRecentRefresh" @click="saveRecentRefresh">保存配置</n-button>
            <n-button size="tiny" type="primary" :loading="runningRecentRefresh" @click="triggerRecentRefresh">
              <template #icon><IconZap class="w-3.5 h-3.5" aria-hidden="true" /></template>
              立即执行
            </n-button>
          </div>
        </template>
        <n-form label-placement="top" size="small">
          <div class="grid grid-cols-2 gap-3">
            <n-form-item label="回溯入库天数">
              <n-input-number v-model:value="recentRefresh.days" :min="1" :max="365" class="w-full" />
            </n-form-item>
            <n-form-item label="刷新模式">
              <n-select v-model:value="recentRefresh.mode" :options="refreshModeOptions" />
            </n-form-item>
          </div>
          <n-form-item label="限定媒体库（留空为全部）">
            <n-select v-model:value="recentRefresh.library_ids" multiple clearable :options="libraryOptions" placeholder="全部媒体库" />
          </n-form-item>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2">
            <n-checkbox v-model:checked="recentRefresh.enable_premiere_date_filter">仅刷新近期首播条目</n-checkbox>
            <n-checkbox v-model:checked="recentRefresh.refresh_completed_series_episodes">已完结剧集连同刷新全集</n-checkbox>
            <n-checkbox v-model:checked="recentRefresh.replace_existing_images">替换已有海报/背景图</n-checkbox>
            <n-checkbox v-model:checked="recentRefresh.replace_existing_thumbnails">替换已有单集缩略图</n-checkbox>
          </div>
        </n-form>
      </n-card>
    </div>


    <!-- Manual Search / Match Modal -->
    <n-modal v-model:show="showManualSearchModal" preset="card" :title="`手动搜索/识别：${manualSearchTarget?.item_name || ''}`" class="max-w-2xl">
      <div class="space-y-3">
        <div class="flex flex-wrap gap-2">
          <n-select
            v-model:value="manualSource"
            :options="manualSourceOptions"
            size="small"
            class="w-44"
            aria-label="搜索来源"
          />
          <n-input v-model:value="manualQuery" size="small" class="flex-1 min-w-40" placeholder="输入影视名称或番号..." aria-label="影视名称关键词" @keyup.enter="runManualSearch" />
          <n-input-number v-model:value="manualYear" size="small" placeholder="年份" :min="0" :max="2100" class="w-24" />
          <n-button size="small" type="primary" :loading="searchingManual" @click="runManualSearch">搜索</n-button>
        </div>
        <div class="flex flex-wrap gap-2">
          <n-input
            v-model:value="manualDirectRef"
            size="small"
            class="flex-1 min-w-52"
            placeholder="或输入 provider:id 精确拉取，如 metatube:javdb:abc123 / tmdb:12345"
            aria-label="provider:id 精确拉取"
            @keyup.enter="resolveDirectRef"
          />
          <n-button size="small" secondary :loading="resolvingMatch" @click="resolveDirectRef">精确拉取</n-button>
        </div>
        <div v-if="manualResults.length === 0" class="text-xs text-ink-muted py-6 text-center">
          选择来源并输入关键词搜索候选条目，或直接输入 provider:id 精确拉取
        </div>
        <div v-else class="space-y-2 max-h-96 overflow-y-auto pr-1">
          <div
            v-for="c in manualResults"
            :key="candidateKey(c)"
            class="flex items-center justify-between gap-3 p-3 rounded-xl neu-inset"
          >
            <div class="min-w-0">
              <div class="text-sm font-semibold text-ink truncate">
                {{ c.title }} ({{ c.year || '?' }})
                <span v-if="c.number" class="text-xs text-ink-muted font-normal">· {{ c.number }}</span>
              </div>
              <div class="text-xs text-ink-muted truncate">
                {{ candidateSourceLabel(c) }}<span v-if="candidateRefLabel(c)"> · {{ candidateRefLabel(c) }}</span>
                <span v-if="c.original_title"> · {{ c.original_title }}</span>
              </div>
              <div v-if="c.score || c.rating" class="text-[11px] text-[var(--accent)]">
                匹配分 {{ c.score }}<span v-if="c.rating"> · ★ {{ c.rating }}</span>
              </div>
            </div>
            <n-button
              size="small"
              type="primary"
              :loading="resolvingMatch"
              @click="resolveMatch(manualSearchTarget.item_id, c)"
            >
              应用
            </n-button>
          </div>
        </div>
      </div>
    </n-modal>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useMessage } from 'naive-ui'
import IconZap from '~icons/lucide/zap'
import {
  apiFetch,
  invalidateApiCache,
  runRecentMetadataRefresh,
  updateRecentRefreshConfig,
  updateScraperEnhanceConfig,
} from '../../../api/client'
import { useAdminData } from '../../../composables/useAdminData'

const message = useMessage()
const { matchQueue, libraryOptions, tmdbStatus, tmdbForm, scraperEnh, recentRefresh } = useAdminData()

const testingTMDB = ref(false)
const savingScraperEnh = ref(false)
const savingRecentRefresh = ref(false)
const runningRecentRefresh = ref(false)
const fallbackLangOptions = [
  { label: 'zh-CN (简体中文)', value: 'zh-CN' },
  { label: 'zh-SG (新加坡中文)', value: 'zh-SG' },
  { label: 'zh-HK (香港繁体)', value: 'zh-HK' },
  { label: 'zh-TW (台湾繁体)', value: 'zh-TW' },
]
const refreshModeOptions = [
  { label: '仅补缺 (Fill)', value: 'Fill' },
  { label: '覆盖刷新 (Replace)', value: 'Replace' },
]

const showManualSearchModal = ref(false)
const manualSearchTarget = ref<any>(null)
const manualQuery = ref('')
const manualYear = ref<number | null>(null)
const manualResults = ref<any[]>([])
const manualSource = ref('')
const manualDirectRef = ref('')
const manualSourceOptions = [
  { label: '默认（按媒体库顺序）', value: '' },
  { label: 'TMDB', value: 'tmdb' },
  { label: 'MetaTube', value: 'metatube' },
]
const searchingManual = ref(false)
const resolvingMatch = ref(false)

async function loadMatchQueue() {
  const res = await apiFetch('/api/admin/scraper/queue?status=pending')
  matchQueue.value = res.items || []
}

async function saveTMDB() {
  try {
    const res = await apiFetch('/api/admin/tmdb', { method: 'PUT', body: JSON.stringify(tmdbForm) })
    tmdbStatus.value = res
    tmdbForm.api_key = ''
    tmdbForm.read_token = ''
    tmdbForm.proxy_url = ''
    message.success('TMDB 配置已保存并立即生效')
  } catch (e: any) {
    message.error(e.message || '保存 TMDB 配置失败')
  }
}

async function testTMDB() {
  testingTMDB.value = true
  try {
    const res = await apiFetch('/api/admin/tmdb/test', { method: 'POST' })
    message.success(res.message || '连接成功')
  } catch (e: any) {
    message.error(e.message || '连接失败')
  } finally {
    testingTMDB.value = false
  }
}

async function saveScraperEnhance() {
  savingScraperEnh.value = true
  try {
    const saved = await updateScraperEnhanceConfig(scraperEnh)
    Object.assign(scraperEnh, saved)
    message.success('TMDB 增强与豆瓣配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存增强配置失败')
  } finally {
    savingScraperEnh.value = false
  }
}

async function saveRecentRefresh() {
  savingRecentRefresh.value = true
  try {
    const saved = await updateRecentRefreshConfig(recentRefresh)
    Object.assign(recentRefresh, saved)
    message.success('最近入库刷新配置已保存')
  } catch (e: any) {
    message.error(e.message || '保存配置失败')
  } finally {
    savingRecentRefresh.value = false
  }
}

async function triggerRecentRefresh() {
  runningRecentRefresh.value = true
  try {
    await runRecentMetadataRefresh(recentRefresh)
    message.success('刷新最近入库元数据任务已提交到后台队列')
  } catch (e: any) {
    message.error(e.message || '触发刷新失败')
  } finally {
    runningRecentRefresh.value = false
  }
}

function openManualSearch(entry: any) {
  manualSearchTarget.value = entry
  manualQuery.value = entry.item_name || ''
  manualYear.value = entry.item_year || null
  manualResults.value = []
  manualSource.value = ''
  manualDirectRef.value = ''
  showManualSearchModal.value = true
}

function candidateSourceLabel(c: any) {
  const p = String(c?.provider || 'tmdb').toLowerCase()
  if (p === 'tmdb') return 'TMDB'
  if (p === 'metatube') return 'MetaTube'
  return p
}

function candidateKey(c: any) {
  const p = String(c?.provider || 'tmdb').toLowerCase()
  return `${p}-${c?.external_id || c?.provider_id || c?.title || ''}`
}

function candidateRefLabel(c: any) {
  const p = String(c?.provider || 'tmdb').toLowerCase()
  if (c?.external_id) return `${p}:${c.external_id}`
  if (c?.provider_id) return p === 'tmdb' ? `TMDB #${c.provider_id}` : `${p} #${c.provider_id}`
  return ''
}

async function runManualSearch() {
  if (!manualQuery.value.trim()) return
  searchingManual.value = true
  try {
    const mediaType = manualSearchTarget.value?.item_type === 'Series' ? 'tv' : 'movie'
    const payload: Record<string, any> = {
      query: manualQuery.value.trim(),
      year: manualYear.value || 0,
      media_type: mediaType,
      item_id: manualSearchTarget.value?.item_id,
    }
    if (manualSource.value) payload.source = manualSource.value
    const res = await apiFetch('/api/admin/scraper/search', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    manualResults.value = res.candidates || []
  } catch (e: any) {
    message.error(e.message || '搜索失败')
  } finally {
    searchingManual.value = false
  }
}

async function resolveMatch(itemId: string, candidate: any) {
  if (!itemId) return
  resolvingMatch.value = true
  try {
    const mediaType = candidate?.media_type || (manualSearchTarget.value?.item_type === 'Series' ? 'tv' : 'movie')
    const provider = String(candidate?.provider || '').trim().toLowerCase()
    const externalId = String(candidate?.external_id || '').trim()
    const tmdbId = Number(candidate?.provider_id || candidate?.tmdb_id || 0)
    const payload: Record<string, any> = { media_type: mediaType }
    if (provider) {
      payload.provider = provider
      payload.source = provider
    }
    if (externalId) payload.external_id = externalId
    if ((!provider || provider === 'tmdb') && !externalId && tmdbId > 0) {
      payload.tmdb_id = tmdbId
    }
    await apiFetch(`/api/admin/scraper/queue/${itemId}/resolve`, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    showManualSearchModal.value = false
    invalidateApiCache('/api/web/home')
    message.success('已应用选中匹配')
    await loadMatchQueue()
  } catch (e: any) {
    message.error(e.message || '应用匹配失败')
  } finally {
    resolvingMatch.value = false
  }
}

async function resolveDirectRef() {
  const raw = manualDirectRef.value.trim()
  if (!raw) {
    message.warning('请输入 provider:id')
    return
  }
  const sep = raw.indexOf(':')
  if (sep <= 0 || sep === raw.length - 1) {
    message.warning('格式应为 provider:id，例如 metatube:javdb:abc123 或 tmdb:12345')
    return
  }
  const provider = raw.slice(0, sep).trim().toLowerCase()
  const externalId = raw.slice(sep + 1).trim()
  if (!provider || !externalId) {
    message.warning('格式应为 provider:id，例如 metatube:javdb:abc123 或 tmdb:12345')
    return
  }
  const mediaType = manualSearchTarget.value?.item_type === 'Series' ? 'tv' : 'movie'
  await resolveMatch(manualSearchTarget.value?.item_id, {
    provider,
    external_id: externalId,
    media_type: mediaType,
  })
}

async function ignoreMatch(itemId: string) {
  await apiFetch(`/api/admin/scraper/queue/${itemId}/ignore`, { method: 'POST' })
  message.info('已忽略该条目')
  await loadMatchQueue()
}

</script>
