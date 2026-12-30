<template>
  <div class="admin-section">
    <div class="admin-section-head">
      <div>
        <h2 class="admin-section-title">全局按域名分流代理 &amp; UDP 7359 局域网发现</h2>
        <p class="admin-section-desc">作用于 TMDB/豆瓣/IntroDB/Webhook 的出站代理与局域网发现地址</p>
      </div>
      <div class="admin-section-actions">
        <n-button size="tiny" secondary :loading="proxyTesting" @click="runProxyTest">测试代理连通性</n-button>
        <n-button size="tiny" type="primary" :loading="proxySaving" @click="saveProxyCfg">保存</n-button>
      </div>
    </div>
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
          <n-input v-model:value="proxyCfg.proxy_domains" type="textarea" :rows="3" aria-label="分流代理域名列表" />
        </n-form-item>
        <n-form-item label="自定义局域网发现地址（UDP 7359 与 /System/Info/Public；填 BLOCKED 可禁用）">
          <n-input
            v-model:value="proxyCfg.custom_local_discovery_address"
            aria-label="自定义局域网发现地址"
            placeholder="例如：http://192.168.1.10:8096 或 BLOCKED（留空自动探测 LAN IP）"
          />
        </n-form-item>
        <div class="flex flex-wrap items-center gap-4">
          <n-checkbox v-model:checked="proxyCfg.ignore_certificate_validation">忽略上游 HTTPS 证书校验</n-checkbox>
          <n-checkbox v-model:checked="proxyCfg.enable_gzip">启用出站 Gzip 压缩</n-checkbox>
          <n-checkbox v-if="proxyCfg.has_proxy_server_url" v-model:checked="proxyCfg.clear_proxy_server_url">清除已保存代理地址</n-checkbox>
        </div>
        <div v-if="proxyTestRes" class="mt-2 admin-well px-3 py-2 text-xs">
          <n-tag size="tiny" :type="proxyTestRes.ok ? 'success' : 'error'">{{ proxyTestRes.ok ? '连通成功' : '连通失败' }}</n-tag>
          <span class="ml-2 text-ink-secondary">
            HTTP {{ proxyTestRes.status_code || '-' }} · {{ proxyTestRes.latency_ms ?? 0 }} ms
            <span v-if="proxyTestRes.error" class="text-[var(--text-secondary)] ml-1">{{ proxyTestRes.error }}</span>
          </span>
        </div>
      </n-form>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { NButton, NCheckbox, NForm, NFormItem, NInput, NTag, useMessage } from 'naive-ui'
import { getNetProxyConfig, testNetProxy, updateNetProxyConfig } from '../../../api/client'

const message = useMessage()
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

async function load() {
  const np = await getNetProxyConfig().catch(() => null)
  if (np) Object.assign(proxyCfg, np, { proxy_server_url: '', clear_proxy_server_url: false })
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

defineExpose({ load })
onMounted(load)
</script>
