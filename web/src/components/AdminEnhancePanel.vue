<template>
  <div class="space-y-5 mx-auto w-full max-w-5xl">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="text-xs text-ink-muted">
        客户端与 Web 端浏览体验、播放源展示美化、演职人员过滤、搜索策略与跨库多版本虚拟聚合。
      </div>
      <div class="flex items-center gap-2">
        <n-button size="small" secondary :loading="loading" @click="load">刷新</n-button>
        <n-button size="small" type="primary" :loading="saving" @click="save">保存全部增强设置</n-button>
      </div>
    </div>

    <div class="grid grid-cols-1 lg:grid-cols-2 gap-5">
      <!-- Playback & Detail Visual Enhancements -->
      <n-card size="small" title="播放与详情展示增强">
        <div class="space-y-3">
          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">美化多版本播放源名称</div>
              <div class="text-xs text-ink-muted">自动格式化为如 <code>4K DV P7 - 82 Mbps</code>、<code>1080p - 12 Mbps</code></div>
            </div>
            <n-switch v-model:value="cfg.enable_playback_mediasource_name" aria-label="美化多版本播放源名称" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">详情页展示片头 / 片尾流卡片</div>
              <div class="text-xs text-ink-muted">非播放态 PlaybackInfo 自动追加只读片头与片尾起止时间卡片</div>
            </div>
            <n-switch v-model:value="cfg.enable_intro_marker_cards" aria-label="详情页展示片头 / 片尾流卡片" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">单集缺图回退剧集背景图</div>
              <div class="text-xs text-ink-muted">当单集缺少缩略图时优先使用所属剧集的 16:9 背景图替代竖版海报</div>
            </div>
            <n-switch v-model:value="cfg.enable_episode_backdrop_fallback" aria-label="单集缺图回退剧集背景图" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">优化单集封面为 16:9 宽高比</div>
              <div class="text-xs text-ink-muted">避免客户端把无比例信息或竖图单集渲染成错位卡片</div>
            </div>
            <n-switch v-model:value="cfg.enable_episode_image_aspect_ratio_optimize" aria-label="优化单集封面为 16:9 宽高比" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">剧集 / 季角标显示总集数</div>
              <div class="text-xs text-ink-muted">开启后 <code>UnplayedItemCount</code> 始终展示总集数而非仅未看集数</div>
            </div>
            <n-switch v-model:value="cfg.enable_series_total_episode_count" aria-label="剧集 / 季角标显示总集数" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
            <div class="flex items-center justify-between gap-3">
              <div>
                <div class="text-sm font-semibold text-ink">隐藏演职人员过滤</div>
                <div class="text-xs text-ink-muted">精简详情页演职员列表，减少缺图或幕后人员占位</div>
              </div>
              <n-switch v-model:value="cfg.hide_person_no_image" aria-label="隐藏演职人员过滤" />
            </div>
            <div v-if="cfg.hide_person_no_image" class="flex flex-wrap gap-4 pt-1 border-t border-[var(--border)]">
              <n-checkbox
                :checked="cfg.hide_person_preference.includes('no_image')"
                @update:checked="(v: boolean) => togglePref('no_image', v)"
              >
                隐藏无头像人员
              </n-checkbox>
              <n-checkbox
                :checked="cfg.hide_person_preference.includes('actor_only')"
                @update:checked="(v: boolean) => togglePref('actor_only', v)"
              >
                仅保留演员 / 客串 (Actor / GuestStar)
              </n-checkbox>
            </div>
          </div>
        </div>
      </n-card>

      <!-- Sorting, Library Order, Search & Cross-Library Multi-Version -->
      <n-card size="small" title="排序、搜索与跨库虚拟多版本">
        <div class="space-y-3">
          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">中文标题拼音首字母排序 (SortName)</div>
              <div class="text-xs text-ink-muted">
                扫描新条目按拼音生成排序名；切换后可到「运维与迁移」执行一键数据库维护立即重算存量条目
              </div>
            </div>
            <n-switch v-model:value="cfg.enable_pinyin_sort_name" aria-label="中文标题拼音首字母排序" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
            <div>
              <div class="text-sm font-semibold text-ink">强制统一媒体库排序</div>
              <div class="text-xs text-ink-muted">所有用户视图顺序自动继承主管理员的「主屏幕排序」（仍严格受用户可见库权限限制）</div>
            </div>
            <n-switch v-model:value="cfg.enforce_library_order" aria-label="强制统一媒体库排序" />
          </div>

          <div class="rounded-2xl neu-inset p-3.5 space-y-2.5">
            <div class="flex items-center justify-between gap-3">
              <div>
                <div class="text-sm font-semibold text-ink">搜索排除原标题 (OriginalTitle)</div>
                <div class="text-xs text-ink-muted">仅按中文主标题与拼音首字母检索，减少英文原标题干扰</div>
              </div>
              <n-switch v-model:value="cfg.exclude_original_title_from_search" aria-label="搜索排除原标题" />
            </div>
            <div class="pt-1 border-t border-[var(--border)]">
              <div class="text-xs font-medium text-ink-secondary mb-1.5">默认搜索范围（客户端未显式指定类型时生效）</div>
              <n-checkbox-group v-model:value="cfg.search_scope">
                <div class="flex flex-wrap gap-3">
                  <n-checkbox value="Movie" label="电影 (Movie)" />
                  <n-checkbox value="Series" label="剧集 (Series)" />
                  <n-checkbox value="Season" label="季 (Season)" />
                  <n-checkbox value="Episode" label="单集 (Episode)" />
                  <n-checkbox value="BoxSet" label="合集 (BoxSet)" />
                  <n-checkbox value="Person" label="演职员 (Person)" />
                </div>
              </n-checkbox-group>
            </div>
          </div>

          <div class="rounded-2xl neu-inset p-3.5 space-y-3">
            <div class="flex items-center justify-between gap-3">
              <div>
                <div class="text-sm font-semibold text-ink">多版本合并与跨库虚拟聚合</div>
                <div class="text-xs text-ink-muted">
                  选择 <code>global</code> 时在播放查询态动态聚合其他可见库的同 TMDB/IMDb 版本，不破坏物理归属且严格隔离无权限库
                </div>
              </div>
              <n-switch v-model:value="cfg.merge_multi_version" aria-label="多版本合并与跨库虚拟聚合" />
            </div>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1 border-t border-[var(--border)]">
              <div>
                <div class="text-xs text-ink-secondary mb-1">电影默认合并范围</div>
                <n-select v-model:value="cfg.merge_movies_scope" size="small" aria-label="电影默认合并范围" :options="movieScopeOptions" />
              </div>
              <div>
                <div class="text-xs text-ink-secondary mb-1">剧集默认合并范围</div>
                <n-select v-model:value="cfg.merge_series_scope" size="small" aria-label="剧集默认合并范围" :options="seriesScopeOptions" />
              </div>
            </div>
          </div>
        </div>
      </n-card>
    </div>

    <!-- Web Player Danmaku Configuration -->
    <n-card size="small" title="Web 播放器弹幕（兼容弹弹play v2 / 自建 danmu_api）">
      <template #header-extra>
        <div class="flex items-center gap-2">
          <n-button size="tiny" secondary :loading="danmakuTesting" @click="onTestDanmaku">测试连接</n-button>
          <n-button size="tiny" secondary :loading="danmakuClearing" @click="onClearDanmakuCache">清空弹幕缓存</n-button>
          <n-button size="tiny" type="primary" :loading="danmakuSaving" @click="saveDanmaku">保存弹幕配置</n-button>
        </div>
      </template>
      <div class="space-y-4">
        <div class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
          <div>
            <div class="text-sm font-semibold text-ink">启用 Web 播放器弹幕</div>
            <div class="text-xs text-ink-muted">
              开启并填写弹幕 API 地址后，Web 播放器将自动匹配并渲染弹幕；关闭时播放页不显示任何弹幕入口
            </div>
          </div>
          <n-switch v-model:value="danmakuCfg.enabled" aria-label="启用 Web 播放器弹幕" />
        </div>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div class="md:col-span-2">
            <div class="text-xs font-medium text-ink-secondary mb-1">
              弹幕 API 基础地址（如 <code>https://danmu.example.com/your-token</code> 或 <code>https://api.dandanplay.net</code>）
            </div>
            <n-input
              v-model:value="danmakuCfg.api_url"
              size="small"
              clearable
              placeholder="https://danmu.example.com/token"
              aria-label="弹幕 API 基础地址"
            />
          </div>

          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">AppId（可选，官方弹弹play v2 鉴权用）</div>
            <n-input
              v-model:value="danmakuCfg.app_id"
              size="small"
              clearable
              placeholder="自建 danmu_api 留空即可"
              aria-label="弹幕 API AppId"
            />
          </div>

          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">
              AppSecret（可选，{{ danmakuCfg.has_app_secret ? '已保存，留空保持不变' : '未设置' }}）
            </div>
            <div class="flex items-center gap-2">
              <n-input
                v-model:value="danmakuCfg.app_secret"
                type="password"
                show-password-on="click"
                size="small"
                clearable
                :placeholder="danmakuCfg.has_app_secret ? '留空保持已保存密钥' : '自建 danmu_api 留空即可'"
                aria-label="弹幕 API AppSecret"
              />
              <n-button
                v-if="danmakuCfg.has_app_secret"
                size="small"
                quaternary
                type="warning"
                @click="danmakuCfg.clear_app_secret = true; danmakuCfg.app_secret = ''; danmakuCfg.has_app_secret = false"
              >
                清除
              </n-button>
            </div>
          </div>

          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">简繁转换</div>
            <n-select
              v-model:value="danmakuCfg.ch_convert"
              size="small"
              aria-label="弹幕简繁转换"
              :options="chConvertOptions"
            />
          </div>

          <div class="grid grid-cols-2 gap-3">
            <div>
              <div class="text-xs font-medium text-ink-secondary mb-1">缓存时长（小时）</div>
              <n-input-number
                v-model:value="danmakuCfg.cache_ttl_hours"
                size="small"
                :min="1"
                :max="720"
                class="w-full"
                aria-label="弹幕缓存时长（小时）"
              />
            </div>
            <div>
              <div class="text-xs font-medium text-ink-secondary mb-1">单集弹幕上限（0 不限）</div>
              <n-input-number
                v-model:value="danmakuCfg.max_comments"
                size="small"
                :min="0"
                :max="100000"
                :step="1000"
                class="w-full"
                aria-label="单集最大弹幕数"
              />
            </div>
          </div>
        </div>

        <div class="rounded-2xl neu-inset p-3 flex items-center justify-between gap-3">
          <div>
            <div class="text-xs font-semibold text-ink">请求上游弹幕 API 时走系统网络代理</div>
            <div class="text-[11px] text-ink-muted">按「运维与迁移 → 网络代理」配置的域名规则路由出站请求</div>
          </div>
          <n-switch v-model:value="danmakuCfg.use_proxy" aria-label="弹幕请求使用系统网络代理" />
        </div>
      </div>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { NButton, NCard, NCheckbox, NCheckboxGroup, NInput, NInputNumber, NSelect, NSwitch, useMessage } from 'naive-ui'
import {
  clearDanmakuCache,
  getDanmakuConfig,
  getEnhanceConfig,
  testDanmakuConfig,
  updateDanmakuConfig,
  updateEnhanceConfig,
} from '../api/client'

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const danmakuSaving = ref(false)
const danmakuTesting = ref(false)
const danmakuClearing = ref(false)

const danmakuCfg = reactive({
  enabled: false,
  api_url: '',
  app_id: '',
  app_secret: '',
  has_app_secret: false,
  clear_app_secret: false,
  use_proxy: false,
  ch_convert: 1,
  cache_ttl_hours: 24,
  max_comments: 8000,
})

const chConvertOptions = [
  { label: '不转换 (0)', value: 0 },
  { label: '转为简体中文 (1)', value: 1 },
  { label: '转为繁体中文 (2)', value: 2 },
]

const cfg = reactive<any>({
  enable_playback_mediasource_name: false,
  enable_intro_marker_cards: true,
  enable_episode_backdrop_fallback: false,
  enable_episode_image_aspect_ratio_optimize: false,
  hide_person_no_image: false,
  hide_person_preference: [] as string[],
  enable_pinyin_sort_name: false,
  enable_series_total_episode_count: false,
  enforce_library_order: false,
  exclude_original_title_from_search: false,
  search_scope: ['Movie', 'BoxSet', 'Series', 'Person'] as string[],
  merge_multi_version: false,
  merge_movies_scope: 'library',
  merge_series_scope: 'library',
  enable_deep_delete: false,
  deep_delete_allowed_paths: [] as string[],
  enable_notification_enhance: true,
  take_over_system_library_new: false,
})

const movieScopeOptions = [
  { label: '仅同目录 (folder)', value: 'folder' },
  { label: '同媒体库内 (library)', value: 'library' },
  { label: '跨库虚拟聚合 (global)', value: 'global' },
]

const seriesScopeOptions = [
  { label: '同媒体库内 (library)', value: 'library' },
  { label: '跨库虚拟聚合 (global)', value: 'global' },
]

function togglePref(val: string, checked: boolean) {
  const list: string[] = cfg.hide_person_preference || []
  const idx = list.indexOf(val)
  if (checked && idx < 0) list.push(val)
  if (!checked && idx >= 0) list.splice(idx, 1)
  cfg.hide_person_preference = [...list]
}

async function load() {
  loading.value = true
  try {
    const [data, dm] = await Promise.all([
      getEnhanceConfig(),
      getDanmakuConfig().catch(() => null),
    ])
    Object.assign(cfg, data)
    if (!Array.isArray(cfg.hide_person_preference)) cfg.hide_person_preference = []
    if (!Array.isArray(cfg.search_scope)) cfg.search_scope = ['Movie', 'BoxSet', 'Series', 'Person']
    if (!Array.isArray(cfg.deep_delete_allowed_paths)) cfg.deep_delete_allowed_paths = []
    if (dm) {
      Object.assign(danmakuCfg, dm, { app_secret: '', clear_app_secret: false })
    }
  } catch (e: any) {
    message.error(e.message || '加载增强体验配置失败')
  } finally {
    loading.value = false
  }
}

async function saveDanmaku() {
  danmakuSaving.value = true
  try {
    const saved = await updateDanmakuConfig({ ...danmakuCfg })
    Object.assign(danmakuCfg, saved, { app_secret: '', clear_app_secret: false })
    message.success('弹幕配置已保存')
  } catch (e: any) {
    message.error(e?.message || '保存弹幕配置失败')
  } finally {
    danmakuSaving.value = false
  }
}

async function onTestDanmaku() {
  danmakuTesting.value = true
  try {
    const res = await testDanmakuConfig({ ...danmakuCfg })
    if (res?.ok) {
      message.success(`连接成功（延迟 ${res.latency_ms}ms，测试搜索返回 ${res.matched} 条结果）`)
    } else {
      message.error(res?.error || '弹幕 API 连接测试失败')
    }
  } catch (e: any) {
    message.error(e?.message || '测试请求失败')
  } finally {
    danmakuTesting.value = false
  }
}

async function onClearDanmakuCache() {
  danmakuClearing.value = true
  try {
    const res = await clearDanmakuCache()
    message.success(`已清理 ${res?.removed ?? 0} 个弹幕缓存文件`)
  } catch (e: any) {
    message.error(e?.message || '清空弹幕缓存失败')
  } finally {
    danmakuClearing.value = false
  }
}

async function save() {
  saving.value = true
  try {
    // Re-fetch latest deep delete / notification fields to avoid overwriting edits made in other tabs.
    const latest = await getEnhanceConfig().catch(() => null)
    const payload = {
      ...cfg,
      enable_deep_delete: latest ? latest.enable_deep_delete : cfg.enable_deep_delete,
      deep_delete_allowed_paths: latest ? latest.deep_delete_allowed_paths : cfg.deep_delete_allowed_paths,
      enable_notification_enhance: latest ? latest.enable_notification_enhance : cfg.enable_notification_enhance,
      take_over_system_library_new: latest ? latest.take_over_system_library_new : cfg.take_over_system_library_new,
    }
    const saved = await updateEnhanceConfig(payload)
    Object.assign(cfg, saved)
    message.success('增强体验设置已保存并立即生效')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

defineExpose({ load })
onMounted(load)
</script>
