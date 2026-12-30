<template>
  <div>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="text-xs text-ink-muted">
        客户端与 Web 端浏览体验、播放源展示美化、演职人员过滤、搜索策略与跨库多版本虚拟聚合。
      </div>
      <div class="flex items-center gap-2">
        <n-button size="small" secondary :loading="loading" @click="load">刷新</n-button>
        <n-button size="small" type="primary" :loading="saving" :disabled="!loaded || !!loadError" @click="save">
          保存显示与体验增强
        </n-button>
      </div>
    </div>
    <div v-if="loadError" class="mt-4 admin-well px-3 py-2 text-xs text-error flex items-center justify-between gap-3">
      <span>加载失败：{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
    </div>

    <div
      :inert="!loaded || !!loadError"
      :class="(!loaded || !!loadError) ? 'opacity-60 pointer-events-none select-none' : ''"
      class="mt-4 grid grid-cols-1 lg:grid-cols-2 lg:divide-x lg:divide-[var(--border)]"
    >
      <!-- Playback & Detail Visual Enhancements -->
      <section class="pb-6 border-b border-[var(--border)] lg:border-b-0 lg:pb-0 lg:pr-8">
        <div class="admin-section-head">
          <div>
            <h2 class="admin-section-title">播放与详情展示增强</h2>
            <p class="admin-section-desc">播放源展示、片头片尾卡片、单集封面与演职人员过滤</p>
          </div>
        </div>
        <div class="admin-list">
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">美化多版本播放源名称</div>
              <div class="text-xs text-ink-muted">自动格式化为如 <code>4K DV P7 - 82 Mbps</code>、<code>1080p - 12 Mbps</code></div>
            </div>
            <n-switch v-model:value="cfg.enable_playback_mediasource_name" aria-label="美化多版本播放源名称" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">详情页展示片头 / 片尾流卡片</div>
              <div class="text-xs text-ink-muted">非播放态 PlaybackInfo 自动追加只读片头与片尾起止时间卡片</div>
            </div>
            <n-switch v-model:value="cfg.enable_intro_marker_cards" aria-label="详情页展示片头 / 片尾流卡片" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">单集缺图回退剧集背景图</div>
              <div class="text-xs text-ink-muted">当单集缺少缩略图时优先使用所属剧集的 16:9 背景图替代竖版海报</div>
            </div>
            <n-switch v-model:value="cfg.enable_episode_backdrop_fallback" aria-label="单集缺图回退剧集背景图" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">优化单集封面为 16:9 宽高比</div>
              <div class="text-xs text-ink-muted">避免客户端把无比例信息或竖图单集渲染成错位卡片</div>
            </div>
            <n-switch v-model:value="cfg.enable_episode_image_aspect_ratio_optimize" aria-label="优化单集封面为 16:9 宽高比" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">剧集 / 季角标显示总集数</div>
              <div class="text-xs text-ink-muted">开启后 <code>UnplayedItemCount</code> 始终展示总集数而非仅未看集数</div>
            </div>
            <n-switch v-model:value="cfg.enable_series_total_episode_count" aria-label="剧集 / 季角标显示总集数" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1 space-y-2.5">
              <div class="flex items-center justify-between gap-3">
                <div>
                  <div class="text-sm font-semibold text-ink">隐藏演职人员过滤</div>
                  <div class="text-xs text-ink-muted">精简详情页演职员列表，减少缺图或幕后人员占位</div>
                </div>
                <n-switch v-model:value="cfg.hide_person_no_image" aria-label="隐藏演职人员过滤" />
              </div>
              <div v-if="cfg.hide_person_no_image" class="flex flex-wrap gap-4 pt-2 border-t border-[var(--border)]">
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
        </div>
      </section>

      <!-- Sorting, Library Order, Search & Cross-Library Multi-Version -->
      <section class="pt-6 lg:pt-0 lg:pl-8">
        <div class="admin-section-head">
          <div>
            <h2 class="admin-section-title">排序、搜索与跨库虚拟多版本</h2>
            <p class="admin-section-desc">拼音排序、统一库排序、搜索范围与跨库多版本聚合</p>
          </div>
        </div>
        <div class="admin-list">
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">中文标题拼音首字母排序 (SortName)</div>
              <div class="text-xs text-ink-muted">
                扫描新条目按拼音生成排序名；切换后可到「插件管理 → MediaInfoKeeper → 显示与体验增强」下方执行重建数据库索引立即重算存量条目
              </div>
            </div>
            <n-switch v-model:value="cfg.enable_pinyin_sort_name" aria-label="中文标题拼音首字母排序" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-semibold text-ink">强制统一媒体库排序</div>
              <div class="text-xs text-ink-muted">所有用户视图顺序自动继承主管理员的「主屏幕排序」（仍严格受用户可见库权限限制）</div>
            </div>
            <n-switch v-model:value="cfg.enforce_library_order" aria-label="强制统一媒体库排序" />
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1 space-y-2.5">
              <div class="flex items-center justify-between gap-3">
                <div>
                  <div class="text-sm font-semibold text-ink">搜索排除原标题 (OriginalTitle)</div>
                  <div class="text-xs text-ink-muted">仅按中文主标题与拼音首字母检索，减少英文原标题干扰</div>
                </div>
                <n-switch v-model:value="cfg.exclude_original_title_from_search" aria-label="搜索排除原标题" />
              </div>
              <div class="pt-2 border-t border-[var(--border)]">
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
          </div>

          <div class="admin-row">
            <div class="min-w-0 flex-1 space-y-3">
              <div class="flex items-center justify-between gap-3">
                <div>
                  <div class="text-sm font-semibold text-ink">多版本合并与跨库虚拟聚合</div>
                  <div class="text-xs text-ink-muted">
                    选择 <code>global</code> 时在播放查询态动态聚合其他可见库的同 TMDB/IMDb 版本，不破坏物理归属且严格隔离无权限库
                  </div>
                </div>
                <n-switch v-model:value="cfg.merge_multi_version" aria-label="多版本合并与跨库虚拟聚合" />
              </div>
              <div class="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-2 border-t border-[var(--border)]">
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
        </div>
      </section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NCheckbox, NCheckboxGroup, NSelect, NSwitch, useMessage } from 'naive-ui'
import { getEnhanceConfig, patchEnhanceConfig } from '../../../api/client'

const props = withDefaults(defineProps<{ embedded?: boolean; masterEnabled?: boolean }>(), {
  embedded: false,
  masterEnabled: true,
})
void props.masterEnabled

const message = useMessage()
const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const saving = ref(false)
const dirty = ref(false)
let responseSeq = 0
let applying = false
let editVersion = 0

const DISPLAY_FIELDS = [
  'enable_playback_mediasource_name',
  'enable_intro_marker_cards',
  'enable_episode_backdrop_fallback',
  'enable_episode_image_aspect_ratio_optimize',
  'hide_person_no_image',
  'hide_person_preference',
  'enable_pinyin_sort_name',
  'enable_series_total_episode_count',
  'enforce_library_order',
  'exclude_original_title_from_search',
  'search_scope',
  'merge_multi_version',
  'merge_movies_scope',
  'merge_series_scope',
] as const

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

function applyDisplay(src: any) {
  applying = true
  try {
    for (const key of DISPLAY_FIELDS) {
      if (src && Object.prototype.hasOwnProperty.call(src, key)) {
        const value = src[key]
        cfg[key] = Array.isArray(value) ? [...value] : value
      }
    }
    if (!Array.isArray(cfg.hide_person_preference)) cfg.hide_person_preference = []
    if (!Array.isArray(cfg.search_scope)) cfg.search_scope = ['Movie', 'BoxSet', 'Series', 'Person']
  } finally {
    applying = false
  }
}

watch(
  cfg,
  () => {
    if (!applying) {
      editVersion += 1
      dirty.value = true
    }
  },
  { deep: true, flush: 'sync' },
)

function togglePref(val: string, checked: boolean) {
  const list: string[] = cfg.hide_person_preference || []
  const idx = list.indexOf(val)
  if (checked && idx < 0) list.push(val)
  if (!checked && idx >= 0) list.splice(idx, 1)
  cfg.hide_person_preference = [...list]
}

async function load() {
  if (dirty.value) return
  const seq = ++responseSeq
  const versionAtStart = editVersion
  loading.value = true
  loaded.value = false
  loadError.value = ''
  try {
    const data = await getEnhanceConfig()
    if (seq !== responseSeq) return
    if (!dirty.value && editVersion === versionAtStart) {
      applyDisplay(data)
      dirty.value = false
    }
    loaded.value = true
  } catch (e: any) {
    if (seq !== responseSeq) return
    loadError.value = e?.message || '加载增强体验配置失败'
    loaded.value = false
    message.error(loadError.value)
  } finally {
    if (seq === responseSeq) loading.value = false
  }
}

async function save() {
  if (!loaded.value || loadError.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  saving.value = true
  const versionAtSave = editVersion
  try {
    const payload: Record<string, any> = {}
    for (const key of DISPLAY_FIELDS) {
      payload[key] = Array.isArray(cfg[key]) ? [...cfg[key]] : cfg[key]
    }
    const saved = await patchEnhanceConfig(payload)
    responseSeq += 1
    loading.value = false
    if (editVersion === versionAtSave) {
      applyDisplay(saved)
      dirty.value = false
    }
    loaded.value = true
    loadError.value = ''
    message.success('显示与体验增强设置已保存并立即生效')
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

defineExpose({ load })
</script>
