<template>
  <n-modal
    :show="show"
    preset="card"
    title="编辑元数据与字段锁定"
    class="max-w-2xl w-full"
    @update:show="emit('update:show', $event)"
  >
    <div class="max-h-[85vh] overflow-y-auto pr-1">
    <div v-if="loading" class="py-10 text-center text-ink-muted">正在加载元数据...</div>
    <n-form v-else label-placement="top" size="small" @submit.prevent="save">
      <div class="text-xs text-ink-muted mb-4">
        勾选字段右侧的 <strong>锁定</strong> 后，后续重新扫描 NFO 或 TMDB 刮削将不会覆盖该字段。
      </div>

      <div class="grid grid-cols-1 md:grid-cols-2 gap-x-4">
        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>标题</span>
              <n-checkbox
                :checked="isLocked('name')"
                :aria-label="`锁定标题`"
                @update:checked="toggleLock('name', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input v-model:value="form.name" />
        </n-form-item>

        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>原标题</span>
              <n-checkbox
                :checked="isLocked('original_name')"
                :aria-label="`锁定原标题`"
                @update:checked="toggleLock('original_name', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input v-model:value="form.original_name" />
        </n-form-item>

        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>年份</span>
              <n-checkbox
                :checked="isLocked('year')"
                :aria-label="`锁定年份`"
                @update:checked="toggleLock('year', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input-number v-model:value="form.year" :min="0" :max="2100" class="w-full" />
        </n-form-item>

        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>首映日期 (YYYY-MM-DD)</span>
              <n-checkbox
                :checked="isLocked('premiere_date')"
                :aria-label="`锁定首映日期`"
                @update:checked="toggleLock('premiere_date', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input v-model:value="form.premiere_date" placeholder="2024-05-01" />
        </n-form-item>

        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>评分</span>
              <n-checkbox
                :checked="isLocked('community_rating')"
                :aria-label="`锁定评分`"
                @update:checked="toggleLock('community_rating', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input-number v-model:value="form.community_rating" :min="0" :max="10" :step="0.1" class="w-full" />
        </n-form-item>

        <n-form-item>
          <template #label>
            <div class="flex items-center justify-between w-full">
              <span>内容分级 (MPAA)</span>
              <n-checkbox
                :checked="isLocked('official_rating')"
                :aria-label="`锁定内容分级`"
                @update:checked="toggleLock('official_rating', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
            </div>
          </template>
          <n-input v-model:value="form.official_rating" placeholder="PG-13 / TV-MA" />
        </n-form-item>
      </div>

      <n-form-item>
        <template #label>
          <div class="flex items-center justify-between w-full">
            <span>类型（逗号分隔）</span>
            <n-checkbox
                :checked="isLocked('genres')"
                :aria-label="`锁定类型`"
                @update:checked="toggleLock('genres', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
          </div>
        </template>
        <n-input v-model:value="form.genresText" placeholder="科幻, 冒险, 剧情" />
      </n-form-item>

      <n-form-item label="标签（逗号分隔）">
        <n-input v-model:value="form.tagsText" placeholder="高分, 4K, 收藏" />
      </n-form-item>

      <div class="rounded-xl neu-inset p-3 mb-4 space-y-2">
        <div class="text-xs font-semibold text-ink">外部 Provider IDs（TMDB / IMDb / 剧集组 / 豆瓣）</div>
        <div class="grid grid-cols-2 sm:grid-cols-5 gap-2">
          <n-form-item label="TMDB" :show-feedback="false">
            <n-input v-model:value="form.provider_ids.Tmdb" size="small" placeholder="如 157336" />
          </n-form-item>
          <n-form-item label="IMDb" :show-feedback="false">
            <n-input v-model:value="form.provider_ids.Imdb" size="small" placeholder="tt0816692" />
          </n-form-item>
          <n-form-item label="TVDB" :show-feedback="false">
            <n-input v-model:value="form.provider_ids.Tvdb" size="small" placeholder="可选" />
          </n-form-item>
          <n-form-item label="TMDB 剧集组" :show-feedback="false">
            <n-input v-model:value="form.provider_ids.TmdbEg" size="small" placeholder="TmdbEg ID" />
          </n-form-item>
          <n-form-item label="豆瓣 ID" :show-feedback="false">
            <n-input v-model:value="form.provider_ids.Douban" size="small" placeholder="可选" />
          </n-form-item>
        </div>
      </div>

      <n-form-item>
        <template #label>
          <div class="flex items-center justify-between w-full">
            <span>简介</span>
            <n-checkbox
                :checked="isLocked('overview')"
                :aria-label="`锁定简介`"
                @update:checked="toggleLock('overview', $event)"
              >
          <IconLock class="w-3.5 h-3.5 inline -mt-0.5" aria-hidden="true" />
          锁定
        </n-checkbox>
          </div>
        </template>
        <n-input v-model:value="form.overview" type="textarea" :rows="4" />
      </n-form-item>

      <div class="rounded-lg neu-inset p-3 mb-3 space-y-2">
        <div class="text-xs text-ink-muted">重新刮削来源（可选，默认按媒体库顺序）</div>
        <div class="flex flex-wrap gap-2">
          <n-select
            v-model:value="scrapeSource"
            :options="scrapeSourceOptions"
            size="small"
            class="w-40"
            aria-label="重新刮削来源"
          />
          <n-input
            v-model:value="scrapeDirectRef"
            size="small"
            class="flex-1 min-w-48"
            placeholder="或输入 provider:id 精确拉取，如 metatube:javdb:abc / tmdb:123"
            aria-label="provider:id 精确拉取"
          />
        </div>
      </div>
      <div class="flex flex-wrap items-center justify-between gap-3 pt-2">
        <n-checkbox v-model:checked="form.writeNFO">同时回写本地 NFO 文件</n-checkbox>
        <div class="flex items-center gap-2">
          <n-button secondary :loading="scraping" @click="rescrape">重新刮削</n-button>
          <n-button type="primary" :loading="saving" attr-type="submit">保存元数据</n-button>
        </div>
      </div>
    </n-form>
    </div>
  </n-modal>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { NButton, NCheckbox, NForm, NFormItem, NInput, NInputNumber, NModal, NSelect, useMessage } from 'naive-ui'
import IconLock from '~icons/lucide/lock'
import { apiFetch } from '../api/client'

const props = defineProps<{
  show: boolean
  itemId: string
}>()

const emit = defineEmits<{
  (e: 'update:show', val: boolean): void
  (e: 'saved'): void
}>()

const message = useMessage()
const loading = ref(false)
const saving = ref(false)
const scraping = ref(false)
const scrapeSource = ref('')
const scrapeDirectRef = ref('')
const scrapeSourceOptions = [
  { label: '默认（媒体库顺序）', value: '' },
  { label: 'TMDB', value: 'tmdb' },
  { label: 'MetaTube', value: 'metatube' },
]
const form = reactive({
  name: '',
  original_name: '',
  sort_name: '',
  overview: '',
  tagline: '',
  year: 0,
  premiere_date: '',
  community_rating: 0,
  official_rating: '',
  genresText: '',
  tagsText: '',
  provider_ids: {
    Tmdb: '',
    Imdb: '',
    Tvdb: '',
    TmdbEg: '',
    Douban: '',
  } as Record<string, string>,
  extraProviderIds: {} as Record<string, string>,
  lockedFields: [] as string[],
  writeNFO: false,
})

function isLocked(field: string) {
  return form.lockedFields.includes(field)
}

function toggleLock(field: string, checked: boolean) {
  const idx = form.lockedFields.indexOf(field)
  if (checked && idx < 0) form.lockedFields.push(field)
  if (!checked && idx >= 0) form.lockedFields.splice(idx, 1)
}

async function load() {
  if (!props.itemId) return
  loading.value = true
  try {
    const data = await apiFetch(`/api/admin/metadata/${props.itemId}`)
    form.name = data.name || ''
    form.original_name = data.original_name || ''
    form.sort_name = data.sort_name || ''
    form.overview = data.overview || ''
    form.tagline = data.tagline || ''
    form.year = data.year || 0
    form.premiere_date = data.premiere_date || ''
    form.community_rating = data.community_rating || 0
    form.official_rating = data.official_rating || ''
    form.genresText = (data.genres || []).join(', ')
    form.tagsText = (data.tags || []).join(', ')
    const pids: Record<string, string> = data.provider_ids || {}
    form.provider_ids = {
      Tmdb: pids.Tmdb || pids.tmdb || '',
      Imdb: pids.Imdb || pids.imdb || '',
      Tvdb: pids.Tvdb || pids.tvdb || '',
      TmdbEg: pids.TmdbEg || pids.tmdbeg || '',
      Douban: pids.Douban || pids.douban || '',
    }
    const extra: Record<string, string> = {}
    for (const [k, v] of Object.entries(pids)) {
      if (!['tmdb', 'imdb', 'tvdb', 'tmdbeg', 'douban'].includes(k.toLowerCase()) && v) {
        extra[k] = String(v)
      }
    }
    form.extraProviderIds = extra
    form.lockedFields = [...(data.locked_fields || [])]
    form.writeNFO = false
  } finally {
    loading.value = false
  }
}

async function save() {
  saving.value = true
  try {
    const genres = form.genresText.split(/[,，]/).map((s) => s.trim()).filter(Boolean)
    const tags = form.tagsText.split(/[,，]/).map((s) => s.trim()).filter(Boolean)
    const mergedProviderIds: Record<string, string> = { ...form.extraProviderIds }
    for (const [k, v] of Object.entries(form.provider_ids)) {
      const trimmed = String(v || '').trim()
      if (trimmed) mergedProviderIds[k] = trimmed
    }
    await apiFetch(`/api/admin/metadata/${props.itemId}`, {
      method: 'PUT',
      body: JSON.stringify({
        name: form.name,
        original_name: form.original_name,
        sort_name: form.sort_name,
        overview: form.overview,
        tagline: form.tagline,
        year: form.year,
        premiere_date: form.premiere_date,
        community_rating: form.community_rating,
        official_rating: form.official_rating,
        genres,
        update_genres: true,
        tags,
        update_tags: true,
        provider_ids: mergedProviderIds,
        update_provider_ids: true,
        locked_fields: form.lockedFields,
        write_nfo: form.writeNFO,
      }),
    })
    message.success('元数据与字段锁已保存')
    emit('saved')
    emit('update:show', false)
  } catch (e: any) {
    message.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

async function rescrape() {
  scraping.value = true
  try {
    const body: Record<string, any> = {}
    const raw = scrapeDirectRef.value.trim()
    if (raw) {
      const sep = raw.indexOf(':')
      if (sep <= 0 || sep === raw.length - 1) {
        message.warning('格式应为 provider:id，例如 metatube:javdb:abc 或 tmdb:123')
        return
      }
      body.provider = raw.slice(0, sep).trim().toLowerCase()
      body.external_id = raw.slice(sep + 1).trim()
    } else if (scrapeSource.value) {
      body.source = scrapeSource.value
    }
    const res = await apiFetch(`/api/admin/items/${props.itemId}/scrape?force=true`, {
      method: 'POST',
      body: JSON.stringify(body),
    })
    message.success(res.outcome === 'queued' ? '低置信度，已进入后台人工匹配队列' : '重新刮削完成（已跳过锁定字段）')
    await load()
    emit('saved')
  } catch (e: any) {
    message.error(e.message || '刮削失败')
  } finally {
    scraping.value = false
  }
}

watch(
  () => props.show,
  (visible) => {
    if (visible) load()
  },
)
</script>
