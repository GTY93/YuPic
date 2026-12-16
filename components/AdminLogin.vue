<script setup lang="ts">
import { ref } from 'vue'
import { Eye, EyeOff, User, LockKeyhole, Loader2, ArrowLeft, ShieldCheck } from 'lucide-vue-next'
import { api, errorMessage, type SiteConfig } from '../lib/api'

const props = defineProps<{
  site: SiteConfig
  notify: (msg: string, type?: 'ok' | 'err') => void
}>()
const emit = defineEmits<{ (e: 'done', username: string): void }>()

const username = ref('')
const password = ref('')
const showPassword = ref(false)
const remember = ref(false)
const busy = ref(false)
const error = ref('')

async function submit() {
  if (busy.value) return
  error.value = ''
  if (!username.value.trim() || !password.value) {
    error.value = '请输入用户名和密码'
    return
  }
  busy.value = true
  try {
    const res = await api<{ ok: boolean; username: string }>('login', {
      body: { username: username.value.trim(), password: password.value, remember: remember.value },
    })
    password.value = ''
    props.notify('登录成功')
    emit('done', res.username)
  } catch (e) {
    error.value = errorMessage(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <main class="login-page">
    <section class="login-card panel">
      <div class="login-brand">
        <img src="/icons/YuPic-1024.png" alt="YuPic" width="76" height="76" />
      </div>
      <h1>管理员登录</h1>
      <p class="login-sub">{{ site.siteName }} · {{ site.siteSubtitle }} 后台管理</p>

      <form class="login-form" autocomplete="on" @submit.prevent="submit">
        <label class="field-label" for="login-user">用户名</label>
        <div class="input-wrap">
          <User :size="17" class="input-icon" />
          <input
            id="login-user"
            v-model="username"
            type="text"
            name="username"
            autocomplete="username"
            placeholder="请输入管理员用户名"
            maxlength="32"
            required
          />
        </div>

        <label class="field-label" for="login-pass">密码</label>
        <div class="input-wrap">
          <LockKeyhole :size="17" class="input-icon" />
          <input
            id="login-pass"
            v-model="password"
            :type="showPassword ? 'text' : 'password'"
            name="password"
            autocomplete="current-password"
            placeholder="请输入密码"
            maxlength="72"
            required
          />
          <button
            class="input-action"
            type="button"
            :title="showPassword ? '隐藏密码' : '显示密码'"
            :aria-label="showPassword ? '隐藏密码' : '显示密码'"
            @click="showPassword = !showPassword"
          >
            <EyeOff v-if="showPassword" :size="17" />
            <Eye v-else :size="17" />
          </button>
        </div>

        <label class="check-row">
          <input v-model="remember" type="checkbox" />
          <span>记住登录状态</span>
        </label>

        <div v-if="error" class="form-error" role="alert">{{ error }}</div>

        <button class="primary login-submit" type="submit" :disabled="busy">
          <Loader2 v-if="busy" class="spin" :size="18" />
          <ShieldCheck v-else :size="18" />
          <span>{{ busy ? '正在登录…' : '登录后台' }}</span>
        </button>
      </form>

      <a class="back-link" href="#/">
        <ArrowLeft :size="15" />返回前台
      </a>
    </section>
  </main>
</template>
