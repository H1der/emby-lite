<template>
  <AuthShell width-class="max-w-md">
    <template #header>
      <h1 class="text-2xl font-bold text-ink tracking-tight">初始化 Emby-Lite</h1>
      <p class="text-xs text-ink-muted leading-relaxed">欢迎使用轻量级 Emby 兼容媒体服务器，请创建首位管理员账号。</p>
    </template>

    <n-form ref="formRef" :model="model" :rules="rules" @submit.prevent="submit">
      <n-form-item label="服务器名称" path="serverName">
        <n-input v-model:value="model.serverName" placeholder="例如：家庭影院 NAS" size="large" aria-label="服务器名称" />
      </n-form-item>
      <n-form-item label="管理员用户名" path="username">
        <n-input v-model:value="model.username" placeholder="admin" size="large" aria-label="管理员用户名" />
      </n-form-item>
      <n-form-item label="管理员密码（至少 4 位）" path="password">
        <n-input
          v-model:value="model.password"
          type="password"
          show-password-on="click"
          placeholder="输入强密码"
          size="large"
          aria-label="管理员密码"
          @keyup.enter="submit"
        />
      </n-form-item>
      <n-button type="primary" block size="large" :loading="loading" attr-type="submit" class="mt-2">
        完成初始化并登录
      </n-button>
    </n-form>
  </AuthShell>
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { NButton, NForm, NFormItem, NInput, useMessage, type FormInst, type FormRules } from 'naive-ui'
import { useAuthStore } from '../stores/auth'
import AuthShell from '../components/AuthShell.vue'

const auth = useAuthStore()
const router = useRouter()
const message = useMessage()

const formRef = ref<FormInst | null>(null)
const loading = ref(false)
const model = reactive({ serverName: auth.serverName || 'Emby-Lite', username: 'admin', password: '' })

const rules: FormRules = {
  serverName: { required: true, message: '请填写服务器名称', trigger: ['blur', 'input'] },
  username: { required: true, message: '请填写管理员用户名', trigger: ['blur', 'input'] },
  password: {
    required: true,
    trigger: ['blur', 'input'],
    validator: (_r, v: string) => (v && v.length >= 4 ? true : new Error('密码至少 4 位')),
  },
}

async function submit() {
  try {
    await formRef.value?.validate()
  } catch {
    return
  }
  loading.value = true
  try {
    await auth.setup(model.username.trim(), model.password, model.serverName.trim())
    message.success('初始化完成')
    router.push({ name: 'admin' })
  } catch (e: any) {
    message.error(e.message || '初始化失败')
  } finally {
    loading.value = false
  }
}
</script>
