<template>
  <div>
    <div
      v-if="!masterEnabled"
      class="mb-4 admin-well px-4 py-3 text-xs text-ink-muted"
    >
      MetaTube 插件当前处于禁用状态：配置仍可编辑保存，但连接检测与维护任务需先在上方「启用插件」开关中启用后再执行。
    </div>

    <div
      v-if="loadError"
      class="mb-4 admin-well px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
    >
      <span>{{ loadError }}</span>
      <n-button size="tiny" secondary @click="load">重试</n-button>
    </div>

    <!-- ① 连接与检测 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">① 连接与检测</h2>
          <p class="admin-section-desc">MetaTube 服务器地址、API Token 与请求超时</p>
        </div>
        <div class="admin-section-actions">
          <n-button size="tiny" secondary :loading="testing" :disabled="!masterEnabled" @click="testConnection">
            测试连接
          </n-button>
          <n-button size="tiny" secondary :loading="fetchingProviders" :disabled="!masterEnabled" @click="fetchProviders">
            拉取可用 Providers
          </n-button>
          <n-button size="tiny" type="primary" :loading="saving" :disabled="!loaded" @click="saveConfig">
            保存 MetaTube 配置
          </n-button>
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
        <div class="md:col-span-2">
          <div class="text-xs font-medium text-ink-secondary mb-1">MetaTube 服务器地址</div>
          <n-input
            v-model:value="cfg.server_url"
            size="small"
            clearable
            placeholder="https://metatube.example.com"
            aria-label="MetaTube 服务器地址"
          />
        </div>
        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">
            API Token（{{ cfg.has_token ? '已保存，留空保持不变' : '未设置' }}）
          </div>
          <div class="flex items-center gap-2">
            <n-input
              v-model:value="cfg.token"
              type="password"
              show-password-on="click"
              size="small"
              clearable
              :placeholder="cfg.clear_token ? '保存后将清除已保存 Token' : cfg.has_token ? '留空保持已保存 Token' : '可选'"
              aria-label="MetaTube API Token"
            />
            <n-button
              v-if="cfg.has_token"
              size="small"
              quaternary
              type="warning"
              @click="cfg.clear_token = true; cfg.token = ''; cfg.has_token = false"
            >
              清除
            </n-button>
          </div>
        </div>
        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">请求超时（秒）</div>
          <n-input-number
            v-model:value="cfg.timeout"
            size="small"
            :min="1"
            :max="300"
            class="w-full"
            aria-label="MetaTube 请求超时秒数"
          />
        </div>
      </div>
      <div v-if="testMessage" class="mt-3 text-xs text-ink-muted">{{ testMessage }}</div>
    </section>

    <!-- ② 常规、图片与模板 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">② 常规、图片与模板</h2>
          <p class="admin-section-desc">合集、导演、评分、演员名、徽章与标题模板</p>
        </div>
      </div>
      <div class="space-y-3">
        <div class="admin-list">
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用合集</div>
              <div class="text-[11px] text-ink-muted">将同系列影片归入合集</div>
            </div>
            <n-switch v-model:value="cfg.enable_collections" aria-label="启用合集" />
          </div>
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用导演</div>
              <div class="text-[11px] text-ink-muted">刮削导演信息</div>
            </div>
            <n-switch v-model:value="cfg.enable_directors" aria-label="启用导演" />
          </div>
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用评分</div>
              <div class="text-[11px] text-ink-muted">写入社区评分</div>
            </div>
            <n-switch v-model:value="cfg.enable_ratings" aria-label="启用评分" />
          </div>
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用真实演员名</div>
              <div class="text-[11px] text-ink-muted">优先使用真实演员姓名</div>
            </div>
            <n-switch v-model:value="cfg.enable_real_actor_names" aria-label="启用真实演员名" />
          </div>
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用徽章</div>
              <div class="text-[11px] text-ink-muted">在封面叠加发行商/厂牌徽章</div>
            </div>
            <n-switch v-model:value="cfg.enable_badges" aria-label="启用徽章" />
          </div>
          <div class="admin-row">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-ink">启用模板</div>
              <div class="text-[11px] text-ink-muted">按标题/副标题模板生成名称</div>
            </div>
            <n-switch v-model:value="cfg.enable_template" aria-label="启用模板" />
          </div>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-3 gap-3">
          <div class="md:col-span-3">
            <div class="text-xs font-medium text-ink-secondary mb-1">Badge URL</div>
            <n-input
              v-model:value="cfg.badge_url"
              size="small"
              clearable
              placeholder="自定义徽章图片地址（可选）"
              aria-label="Badge URL"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">PrimaryImageRatio（-1 保持原始）</div>
            <n-input-number
              v-model:value="cfg.primary_image_ratio"
              size="small"
              :min="-1"
              :max="5"
              :step="0.1"
              class="w-full"
              aria-label="PrimaryImageRatio"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">DefaultImageQuality（1-100）</div>
            <n-input-number
              v-model:value="cfg.default_image_quality"
              size="small"
              :min="1"
              :max="100"
              class="w-full"
              aria-label="DefaultImageQuality"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">默认标题模板</div>
            <n-input
              v-model:value="cfg.default_title_template"
              size="small"
              placeholder="{number} {title}"
              aria-label="默认标题模板"
            />
          </div>
          <div class="md:col-span-3">
            <div class="text-xs font-medium text-ink-secondary mb-1">默认副标题模板</div>
            <n-input
              v-model:value="cfg.default_tagline_template"
              size="small"
              placeholder="{series}"
              aria-label="默认副标题模板"
            />
            <div class="text-[11px] text-ink-muted mt-1">
              占位符提示：<code>{number}</code> 番号、<code>{title}</code> 标题、<code>{series}</code> 系列、
              <code>{maker}</code> 制作商、<code>{label}</code> 厂牌、<code>{year}</code> 年份、<code>{date}</code> 发行日期
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- ③ Provider 过滤与排序 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">③ Provider 过滤与排序</h2>
          <p class="admin-section-desc">电影 Provider 白名单与主 Provider 无结果时的回退策略</p>
        </div>
      </div>
      <div class="space-y-3">
        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium text-ink">启用电影 Provider 过滤</div>
            <div class="text-[11px] text-ink-muted">仅使用下方指定的 Provider 搜索与刮削电影</div>
          </div>
          <n-switch v-model:value="cfg.enable_movie_provider_filter" aria-label="启用电影 Provider 过滤" />
        </div>

        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">MovieProviderFilter（可手动输入，回车添加）</div>
          <n-dynamic-tags
            v-model:value="cfg.movie_provider_filter"
            :disabled="!cfg.enable_movie_provider_filter"
          />
          <div v-if="providers.length" class="mt-2 flex flex-wrap items-center gap-1.5">
            <span class="text-[11px] text-ink-muted">已拉取 Providers（点击添加/移除）：</span>
            <n-tag
              v-for="p in providers"
              :key="p.id"
              size="small"
              :type="cfg.movie_provider_filter.includes(p.id) ? 'primary' : 'default'"
              :bordered="false"
              class="cursor-pointer"
              @click="toggleProviderFilter(p.id)"
            >
              {{ p.name || p.id }}<span v-if="p.name && p.name !== p.id"> ({{ p.id }})</span>
            </n-tag>
          </div>
          <div v-else class="text-[11px] text-ink-muted mt-1">
            尚未拉取 Providers，可点击上方「拉取可用 Providers」后点选。
          </div>
        </div>

        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium text-ink">启用 Fallback</div>
            <div class="text-[11px] text-ink-muted">主 Provider 无结果时回退尝试其他 Provider</div>
          </div>
          <n-switch v-model:value="cfg.enable_fallback" aria-label="启用 Fallback" />
        </div>
      </div>
    </section>

    <!-- ④ 翻译引擎 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">④ 翻译引擎</h2>
          <p class="admin-section-desc">翻译模式、引擎、目标语言与各引擎凭据</p>
        </div>
      </div>
      <div class="grid grid-cols-1 md:grid-cols-3 gap-3">
        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">翻译模式</div>
          <n-select v-model:value="cfg.translation_mode" size="small" :options="translationModeOptions" aria-label="翻译模式" />
        </div>
        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">翻译引擎</div>
          <n-select v-model:value="cfg.translation_engine" size="small" :options="translationEngineOptions" aria-label="翻译引擎" />
        </div>
        <div>
          <div class="text-xs font-medium text-ink-secondary mb-1">目标语言</div>
          <n-input v-model:value="cfg.target_language" size="small" clearable placeholder="zh-CN" aria-label="目标语言" />
        </div>
      </div>

      <div v-if="cfg.translation_mode === 'disabled'" class="mt-2 text-[11px] text-ink-muted">
        当前翻译模式为「关闭」，下方引擎配置仅在开启翻译后生效。
      </div>

      <div class="mt-3 grid grid-cols-1 md:grid-cols-2 gap-3">
        <template v-if="cfg.translation_engine === 'baidu'">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">百度 App ID</div>
            <n-input v-model:value="cfg.baidu_app_id" size="small" clearable aria-label="百度 App ID" />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">
              百度 Key（{{ cfg.has_baidu_key ? '已保存，留空保持不变' : '未设置' }}）
            </div>
            <div class="flex items-center gap-2">
              <n-input
                v-model:value="cfg.baidu_key"
                type="password"
                show-password-on="click"
                size="small"
                clearable
                :placeholder="cfg.clear_baidu_key ? '保存后将清除已保存 Key' : cfg.has_baidu_key ? '留空保持已保存 Key' : '未设置'"
                aria-label="百度 Key"
              />
              <n-button
                v-if="cfg.has_baidu_key"
                size="small"
                quaternary
                type="warning"
                @click="cfg.clear_baidu_key = true; cfg.baidu_key = ''; cfg.has_baidu_key = false"
              >清除</n-button>
            </div>
          </div>
          <div class="md:col-span-2">
            <div class="text-xs font-medium text-ink-secondary mb-1">百度翻译 URL（可选）</div>
            <n-input v-model:value="cfg.baidu_url" size="small" clearable placeholder="https://fanyi-api.baidu.com/api/trans/vip/translate" aria-label="百度翻译 URL" />
          </div>
        </template>

        <template v-else-if="cfg.translation_engine === 'google'">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">
              Google API Key（{{ cfg.has_google_api_key ? '已保存，留空保持不变' : '未设置' }}）
            </div>
            <div class="flex items-center gap-2">
              <n-input
                v-model:value="cfg.google_api_key"
                type="password"
                show-password-on="click"
                size="small"
                clearable
                :placeholder="cfg.clear_google_api_key ? '保存后将清除已保存 Key' : cfg.has_google_api_key ? '留空保持已保存 Key' : '未设置'"
                aria-label="Google API Key"
              />
              <n-button
                v-if="cfg.has_google_api_key"
                size="small"
                quaternary
                type="warning"
                @click="cfg.clear_google_api_key = true; cfg.google_api_key = ''; cfg.has_google_api_key = false"
              >清除</n-button>
            </div>
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">Google 翻译 URL（可选）</div>
            <n-input v-model:value="cfg.google_url" size="small" clearable aria-label="Google 翻译 URL" />
          </div>
        </template>

        <template v-else-if="cfg.translation_engine === 'google-free'">
          <div class="md:col-span-2">
            <div class="text-xs font-medium text-ink-secondary mb-1">Google Free 翻译 URL（可选）</div>
            <n-input v-model:value="cfg.google_free_url" size="small" clearable aria-label="Google Free 翻译 URL" />
          </div>
        </template>

        <template v-else-if="cfg.translation_engine === 'deepl'">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">
              DeepL API Key（{{ cfg.has_deepl_api_key ? '已保存，留空保持不变' : '未设置' }}）
            </div>
            <div class="flex items-center gap-2">
              <n-input
                v-model:value="cfg.deepl_api_key"
                type="password"
                show-password-on="click"
                size="small"
                clearable
                :placeholder="cfg.clear_deepl_api_key ? '保存后将清除已保存 Key' : cfg.has_deepl_api_key ? '留空保持已保存 Key' : '未设置'"
                aria-label="DeepL API Key"
              />
              <n-button
                v-if="cfg.has_deepl_api_key"
                size="small"
                quaternary
                type="warning"
                @click="cfg.clear_deepl_api_key = true; cfg.deepl_api_key = ''; cfg.has_deepl_api_key = false"
              >清除</n-button>
            </div>
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">DeepL 翻译 URL（可选）</div>
            <n-input v-model:value="cfg.deepl_url" size="small" clearable aria-label="DeepL 翻译 URL" />
          </div>
        </template>

        <template v-else-if="cfg.translation_engine === 'openai'">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">
              OpenAI API Key（{{ cfg.has_openai_api_key ? '已保存，留空保持不变' : '未设置' }}）
            </div>
            <div class="flex items-center gap-2">
              <n-input
                v-model:value="cfg.openai_api_key"
                type="password"
                show-password-on="click"
                size="small"
                clearable
                :placeholder="cfg.clear_openai_api_key ? '保存后将清除已保存 Key' : cfg.has_openai_api_key ? '留空保持已保存 Key' : '未设置'"
                aria-label="OpenAI API Key"
              />
              <n-button
                v-if="cfg.has_openai_api_key"
                size="small"
                quaternary
                type="warning"
                @click="cfg.clear_openai_api_key = true; cfg.openai_api_key = ''; cfg.has_openai_api_key = false"
              >清除</n-button>
            </div>
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">OpenAI Model</div>
            <n-input v-model:value="cfg.openai_model" size="small" clearable placeholder="gpt-4o-mini" aria-label="OpenAI Model" />
          </div>
          <div class="md:col-span-2">
            <div class="text-xs font-medium text-ink-secondary mb-1">OpenAI URL（可选）</div>
            <n-input v-model:value="cfg.openai_url" size="small" clearable aria-label="OpenAI URL" />
          </div>
        </template>
      </div>
    </section>

    <!-- ⑤ 替换表 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">⑤ 替换表</h2>
          <p class="admin-section-desc">对刮削结果中的标题、类型、演员名执行文本替换</p>
        </div>
      </div>
      <div class="space-y-3">
        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium text-ink">启用替换表</div>
            <div class="text-[11px] text-ink-muted">对刮削结果中的标题、类型、演员名执行文本替换</div>
          </div>
          <n-switch v-model:value="cfg.enable_substitutions" aria-label="启用替换表" />
        </div>
        <div class="text-[11px] text-ink-muted">
          每行一条规则：<code>原词=新词</code> 表示替换；<code>原词=</code>（等号后留空）表示删除该词；以 <code>#</code> 开头的行视为注释。
        </div>
        <div class="grid grid-cols-1 md:grid-cols-3 gap-3">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">标题替换表</div>
            <n-input
              v-model:value="cfg.title_substitution_table"
              type="textarea"
              :rows="7"
              class="font-mono text-xs"
              placeholder="# 每行一条&#10;旧标题=新标题&#10;多余词="
              aria-label="标题替换表"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">类型替换表</div>
            <n-input
              v-model:value="cfg.genre_substitution_table"
              type="textarea"
              :rows="7"
              class="font-mono text-xs"
              placeholder="# 每行一条&#10;旧类型=新类型"
              aria-label="类型替换表"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">演员替换表</div>
            <n-input
              v-model:value="cfg.actor_substitution_table"
              type="textarea"
              :rows="7"
              class="font-mono text-xs"
              placeholder="# 每行一条&#10;旧演员名=新演员名"
              aria-label="演员替换表"
            />
          </div>
        </div>
      </div>
    </section>

    <!-- ⑥ 维护任务与定时整理 -->
    <section class="admin-section">
      <div class="admin-section-head">
        <div>
          <h2 class="admin-section-title">⑥ 维护任务与定时整理</h2>
          <p class="admin-section-desc">按计划自动整理本地元数据，并可手动触发整理与演员补全</p>
        </div>
      </div>
      <div class="space-y-3">
        <div class="admin-row">
          <div class="min-w-0 flex-1">
            <div class="text-xs font-medium text-ink">启用定时整理元数据</div>
            <div class="text-[11px] text-ink-muted">按计划自动整理本地元数据（标题、标签、演员等）</div>
          </div>
          <n-switch v-model:value="cfg.enable_organize_metadata" aria-label="启用定时整理元数据" />
        </div>
        <div class="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">整理计划</div>
            <n-select
              v-model:value="cfg.organize_metadata_schedule"
              size="small"
              :options="scheduleOptions"
              aria-label="MetaTube 整理计划"
            />
          </div>
          <div>
            <div class="text-xs font-medium text-ink-secondary mb-1">整理间隔（小时，计划留空时使用）</div>
            <n-input-number
              v-model:value="cfg.organize_metadata_interval_hours"
              size="small"
              :min="1"
              :max="720"
              class="w-full"
              aria-label="MetaTube 整理间隔小时"
            />
          </div>
        </div>
        <div class="flex flex-wrap items-center gap-2 pt-1">
          <n-button size="small" secondary :loading="organizing" :disabled="!masterEnabled" @click="runOrganize">
            立即整理元数据
          </n-button>
          <n-button size="small" secondary :loading="refreshingActors" :disabled="!masterEnabled" @click="runActorRefresh">
            批量补全缺失演员
          </n-button>
          <span v-if="!masterEnabled" class="text-[11px] text-ink-muted">插件未启用，请先启用插件后再执行维护任务</span>
        </div>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  NButton,
  NDynamicTags,
  NInput,
  NInputNumber,
  NSelect,
  NSwitch,
  NTag,
  useMessage,
} from 'naive-ui'
import { apiFetch } from '../../../api/client'
import { scheduleOptions } from '../libraryMeta'

interface MetaTubeProvider {
  id: string
  name: string
  type: string
}


function normalizeMovieProviders(list: unknown): MetaTubeProvider[] {
  if (!Array.isArray(list)) return []
  const out: MetaTubeProvider[] = []
  const seen = new Set<string>()
  for (const raw of list) {
    const item = raw as Partial<MetaTubeProvider> | null
    if (!item) continue
    const id = String(item.id ?? '').trim()
    const name = String(item.name ?? '').trim() || id
    const type = String(item.type ?? '').trim().toLowerCase()
    if (!id) continue
    if (type && type !== 'movie') continue
    if (seen.has(id)) continue
    seen.add(id)
    out.push({ id, name, type })
  }
  return out
}
const props = defineProps<{ embedded?: boolean; masterEnabled?: boolean }>()
const message = useMessage()

const loaded = ref(false)
const loadError = ref('')
const saving = ref(false)
const testing = ref(false)
const fetchingProviders = ref(false)
const organizing = ref(false)
const refreshingActors = ref(false)
const testMessage = ref('')
const providers = ref<MetaTubeProvider[]>([])

const cfg = reactive({
  enabled: false,
  server_url: '',
  token: '',
  has_token: false,
  clear_token: false,
  timeout: 30,
  enable_collections: false,
  enable_directors: false,
  enable_ratings: false,
  enable_real_actor_names: false,
  enable_badges: false,
  badge_url: '',
  primary_image_ratio: -1,
  default_image_quality: 90,
  enable_template: true,
  default_title_template: '{number} {title}',
  default_tagline_template: '{series}',
  enable_movie_provider_filter: false,
  movie_provider_filter: [] as string[],
  enable_fallback: true,
  translation_mode: 'disabled',
  translation_engine: 'google-free',
  target_language: '',
  baidu_app_id: '',
  baidu_key: '',
  has_baidu_key: false,
  clear_baidu_key: false,
  baidu_url: '',
  google_api_key: '',
  has_google_api_key: false,
  clear_google_api_key: false,
  google_url: '',
  google_free_url: '',
  deepl_api_key: '',
  has_deepl_api_key: false,
  clear_deepl_api_key: false,
  deepl_url: '',
  openai_api_key: '',
  has_openai_api_key: false,
  clear_openai_api_key: false,
  openai_url: '',
  openai_model: '',
  enable_substitutions: false,
  title_substitution_table: '',
  genre_substitution_table: '',
  actor_substitution_table: '',
  enable_organize_metadata: false,
  organize_metadata_interval_hours: 24,
  organize_metadata_schedule: '',
})

const translationModeOptions = [
  { label: '关闭', value: 'disabled' },
  { label: '仅翻译标题', value: 'title' },
  { label: '仅翻译简介', value: 'summary' },
  { label: '标题与简介', value: 'both' },
]

const translationEngineOptions = [
  { label: '百度翻译', value: 'baidu' },
  { label: 'Google 翻译', value: 'google' },
  { label: 'Google 免费翻译', value: 'google-free' },
  { label: 'DeepL', value: 'deepl' },
  { label: 'OpenAI', value: 'openai' },
]

function applyPublicConfig(data: any) {
  Object.assign(cfg, data, {
    token: '',
    clear_token: false,
    baidu_key: '',
    clear_baidu_key: false,
    google_api_key: '',
    clear_google_api_key: false,
    deepl_api_key: '',
    clear_deepl_api_key: false,
    openai_api_key: '',
    clear_openai_api_key: false,
    movie_provider_filter: Array.isArray(data?.movie_provider_filter)
      ? [...data.movie_provider_filter]
      : [],
  })
}

async function load() {
  loadError.value = ''
  try {
    const data = await apiFetch('/api/admin/metatube/config')
    applyPublicConfig(data)
    loaded.value = true
  } catch (e: any) {
    loadError.value = e?.message || '加载 MetaTube 配置失败'
    message.error(loadError.value)
  }
}

function buildPayload() {
  const payload: Record<string, any> = {
    ...cfg,
    movie_provider_filter: [...cfg.movie_provider_filter],
  }
  if (props.embedded) delete payload.enabled
  if (cfg.token) payload.clear_token = false
  if (cfg.baidu_key) payload.clear_baidu_key = false
  if (cfg.google_api_key) payload.clear_google_api_key = false
  if (cfg.deepl_api_key) payload.clear_deepl_api_key = false
  if (cfg.openai_api_key) payload.clear_openai_api_key = false
  return payload
}

async function saveConfig() {
  if (!loaded.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  saving.value = true
  try {
    const saved = await apiFetch('/api/admin/metatube/config', {
      method: 'PUT',
      body: JSON.stringify(buildPayload()),
    })
    applyPublicConfig(saved)
    message.success('MetaTube 配置已保存')
  } catch (e: any) {
    message.error(e?.message || '保存 MetaTube 配置失败')
  } finally {
    saving.value = false
  }
}

async function testConnection() {
  testing.value = true
  testMessage.value = ''
  try {
    const res = await apiFetch('/api/admin/metatube/test', {
      method: 'POST',
      body: JSON.stringify({
        server_url: cfg.server_url,
        token: cfg.token || undefined,
        clear_token: cfg.token ? false : cfg.clear_token,
      }),
    })
    if (res?.ok) {
      const list = normalizeMovieProviders(res.providers)
      if (list.length) providers.value = list
      testMessage.value = `${res.message || 'MetaTube 连接成功'}（可用 Providers：${list.length}）`
      message.success(testMessage.value)
    } else {
      testMessage.value = res?.error || 'MetaTube 连接测试失败'
      message.error(testMessage.value)
    }
  } catch (e: any) {
    testMessage.value = e?.message || 'MetaTube 连接测试失败'
    message.error(testMessage.value)
  } finally {
    testing.value = false
  }
}

async function fetchProviders() {
  fetchingProviders.value = true
  try {
    const res = await apiFetch('/api/admin/metatube/providers')
    providers.value = normalizeMovieProviders(res?.providers)
    message.success(`已拉取 ${providers.value.length} 个可用 Provider`)
  } catch (e: any) {
    message.error(e?.message || '拉取 Providers 失败')
  } finally {
    fetchingProviders.value = false
  }
}

function toggleProviderFilter(id: string) {
  if (!cfg.enable_movie_provider_filter) return
  const idx = cfg.movie_provider_filter.indexOf(id)
  if (idx >= 0) cfg.movie_provider_filter.splice(idx, 1)
  else cfg.movie_provider_filter.push(id)
}

async function runOrganize() {
  organizing.value = true
  try {
    const res = await apiFetch('/api/admin/metatube/organize', {
      method: 'POST',
      body: JSON.stringify({}),
    })
    message.success(`MetaTube 整理元数据任务已加入队列${res?.task_id ? `（${res.task_id}）` : ''}`)
  } catch (e: any) {
    message.error(e?.message || '整理元数据任务入队失败')
  } finally {
    organizing.value = false
  }
}

async function runActorRefresh() {
  refreshingActors.value = true
  try {
    const res = await apiFetch('/api/admin/metatube/actors/refresh', {
      method: 'POST',
      body: JSON.stringify({}),
    })
    message.success(`MetaTube 批量补全演员任务已加入队列${res?.task_id ? `（${res.task_id}）` : ''}`)
  } catch (e: any) {
    message.error(e?.message || '批量补全演员任务入队失败')
  } finally {
    refreshingActors.value = false
  }
}

defineExpose({ load })
onMounted(load)
</script>
