<template>
  <div class="space-y-5 mx-auto w-full max-w-4xl">
    <n-card size="small" title="Web 播放器弹幕（兼容弹弹play v2 / 自建 danmu_api）">
      <template #header-extra>
        <div class="flex items-center gap-2">
          <n-button size="tiny" secondary :loading="danmakuTesting" @click="onTestDanmaku">测试连接</n-button>
          <n-button size="tiny" secondary :loading="danmakuClearing" @click="onClearDanmakuCache">清空弹幕缓存</n-button>
          <n-button size="tiny" type="primary" :loading="danmakuSaving" :disabled="!loaded" @click="saveDanmaku">保存弹幕配置</n-button>
        </div>
      </template>
      <div class="space-y-4">
        <div v-if="!embedded" class="rounded-2xl neu-inset p-3.5 flex items-center justify-between gap-3">
        <div
          v-if="loadError"
          class="rounded-xl neu-inset px-4 py-3 text-xs text-ink-muted flex items-center justify-between gap-3"
        >
          <span>{{ loadError }}</span>
          <n-button size="tiny" secondary @click="load">重试</n-button>
        </div>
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
            <div class="text-[11px] text-ink-muted">按「系统设置 → 网络与发现」配置的域名规则路由出站请求</div>
          </div>
          <n-switch v-model:value="danmakuCfg.use_proxy" aria-label="弹幕请求使用系统网络代理" />
        </div>
      </div>
    </n-card>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { NButton, NCard, NInput, NInputNumber, NSelect, NSwitch, useMessage } from 'naive-ui'
import {
  clearDanmakuCache,
  getDanmakuConfig,
  testDanmakuConfig,
  updateDanmakuConfig,
} from '../../../api/client'

const props = defineProps<{ embedded?: boolean; masterEnabled?: boolean }>()
const message = useMessage()
const loaded = ref(false)
const loadError = ref('')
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

async function load() {
  loadError.value = ''
  try {
    const dm = await getDanmakuConfig()
    Object.assign(danmakuCfg, dm, { app_secret: '', clear_app_secret: false })
    loaded.value = true
  } catch (e: any) {
    loadError.value = e?.message || '加载弹幕配置失败'
    message.error(loadError.value)
  }
}

async function saveDanmaku() {
  if (!loaded.value) {
    message.warning('配置尚未加载成功，暂不能保存')
    return
  }
  danmakuSaving.value = true
  try {
    const payload: Record<string, any> = { ...danmakuCfg }
    // In embedded mode the master switch lives in the plugin detail header; omit
    // `enabled` so a stale snapshot can never overwrite a concurrent toggle.
    if (props.embedded) delete payload.enabled
    const saved = await updateDanmakuConfig(payload)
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

defineExpose({ load })
onMounted(load)
</script>
