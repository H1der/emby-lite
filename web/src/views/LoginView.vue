<template>
  <AuthShell width-class="max-w-sm">
    <template #header>
      <h1 class="text-2xl font-bold text-ink tracking-tight">{{ auth.serverName }}</h1>
      <p class="text-xs text-ink-muted">Emby 兼容轻量媒体服务器 · 纯直连 / 302</p>
    </template>
    <div
      v-if="auth.bootstrapError"
      class="mb-4 flex items-center justify-between gap-2 rounded-xl border border-[var(--border)] bg-[var(--surface)] px-3 py-2 text-xs text-ink-secondary"
      role="status"
    >
      <span>{{ auth.bootstrapError }}</span>
      <n-button size="tiny" secondary :loading="retrying" @click="retryBootstrap">重试</n-button>
    </div>
    <n-form ref="formRef" :model="model" :rules="rules" @submit.prevent="submit">
      <n-form-item label="用户名" path="username">
        <n-input
          v-model:value="model.username"
          placeholder="请输入用户名"
          size="large"
          autocomplete="username"
          aria-label="用户名"
        />
      </n-form-item>
      <n-form-item label="密码" path="password">
        <n-input
          v-model:value="model.password"
          type="password"
          show-password-on="click"
          placeholder="请输入密码"
          size="large"
          autocomplete="current-password"
          aria-label="密码"
          @keyup.enter="submit"
        />
      </n-form-item>
      <n-button type="primary" block size="large" :loading="loading" attr-type="submit" class="mt-2">
        登录进入媒体库
      </n-button>
    </n-form>
  </AuthShell>
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { NButton, NForm, NFormItem, NInput, useMessage, type FormInst, type FormRules } from 'naive-ui'
import { useAuthStore } from '../stores/auth'
import AuthShell from '../components/AuthShell.vue'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const message = useMessage()

const formRef = ref<FormInst | null>(null)
const loading = ref(false)
const retrying = ref(false)
const model = reactive({ username: '', password: '' })

const rules: FormRules = {
  username: { required: true, message: '请输入用户名', trigger: ['blur', 'input'] },
  password: { required: true, message: '请输入密码', trigger: ['blur', 'input'] },
}

async function submit() {
  try {
    await formRef.value?.validate()
  } catch {
    return
  }
  loading.value = true
  try {
    await auth.login(model.username.trim(), model.password)
    const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '/'
    router.push(redirect)
  } catch (e: any) {
    message.error(e.message || '登录失败')
  } finally {
    loading.value = false
  }
}

async function retryBootstrap() {
  retrying.value = true
  try {
    await auth.bootstrap(true)
    if (auth.isAuthenticated) {
      const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '/'
      router.push(redirect)
    }
  } catch (e: any) {
    message.error(e.message || '重试失败')
  } finally {
    retrying.value = false
  }
}
</script>
