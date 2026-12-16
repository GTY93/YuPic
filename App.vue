<script setup lang="ts">
import { onMounted, onBeforeUnmount, ref } from 'vue'
import { Moon, Sun, LogOut, ArrowLeft, UserRound } from 'lucide-vue-next'
import { api, errorMessage, type SiteConfig, type Session } from './lib/api'
import { applyTheme, initTheme, readThemePref, toggleTheme } from './lib/theme'
import FrontUpload from './components/FrontUpload.vue'
import AdminLogin from './components/AdminLogin.vue'
import AdminPanel from './components/AdminPanel.vue'

const defaultSite: SiteConfig = {
  ok: true,
  version: '1.0.0-alpha.2.2',
  siteName: 'YuPic',
  siteSubtitle: '宇见图床',
  siteLogo: '/icons/logo.png',
  siteIcon: '/icons/favicon.ico',
  footerText: '© 2026 YuPic · 宇见图床',
  defaultTheme: 'system',
  publicUpload: true,
  uploadClosedMessage: '当前已关闭公开上传，暂不接受新图片。',
  maxSizeMB: 20,
  maxSizeBytes: 20 * 1024 * 1024,
  maxFiles: 30,
  maxConcurrency: 3,
  uploadConcurrency: 2,
  allowedFormats: ['jpg', 'jpeg', 'png', 'gif', 'webp', 'heic', 'heif', 'avif'],
  maxPixelsMP: 24,
}

const site = ref<SiteConfig>({ ...defaultSite })
const session = ref<Session>({ ok: true, admin: false, publicUpload: true })
const route = ref<'front' | 'admin'>(location.hash.startsWith('#/admin') ? 'admin' : 'front')
const ready = ref(false)
const toast = ref<{ msg: string; type: 'ok' | 'err'; id: number }>({ msg: '', type: 'ok', id: 0 })
const dark = ref(document.documentElement.classList.contains('dark'))
let toastTimer: number | undefined

function notify(msg: string, type: 'ok' | 'err' = 'ok') {
  toast.value = { msg, type, id: Date.now() }
  if (toastTimer) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toast.value = { ...toast.value, msg: '' }
  }, type === 'err' ? 4200 : 2600)
}

function onToggleTheme() {
  toggleTheme()
  dark.value = document.documentElement.classList.contains('dark')
}

function updateHead() {
  document.title = `${site.value.siteName} · ${site.value.siteSubtitle}`
  const fav = document.getElementById('yp-favicon') as HTMLLinkElement | null
  if (fav && site.value.siteIcon) fav.href = site.value.siteIcon
  applyTheme(readThemePref(), site.value.defaultTheme)
  dark.value = document.documentElement.classList.contains('dark')
}

async function loadSite() {
  try {
    site.value = await api<SiteConfig>('site', { method: 'GET' })
  } catch (e) {
    notify(errorMessage(e), 'err')
  }
  updateHead()
}

async function loadSession() {
  try {
    session.value = await api<Session>('session')
  } catch (e) {
    session.value = { ok: false, admin: false, publicUpload: site.value.publicUpload }
  }
}

function onHash() {
  route.value = location.hash.startsWith('#/admin') ? 'admin' : 'front'
  if (route.value === 'admin') loadSession()
  window.scrollTo({ top: 0 })
}

async function logout() {
  try {
    await api('logout')
  } catch {
    /* ignore */
  }
  session.value = { ...session.value, admin: false, username: undefined }
  notify('已退出登录')
}

function onLoginDone(username: string) {
  session.value = { ...session.value, admin: true, username }
  loadSite()
}

onMounted(async () => {
  initTheme()
  window.addEventListener('hashchange', onHash)
  await Promise.all([loadSite(), loadSession()])
  ready.value = true
})

onBeforeUnmount(() => {
  window.removeEventListener('hashchange', onHash)
  if (toastTimer) window.clearTimeout(toastTimer)
})
</script>

<template>
  <div class="app-shell" :class="{ 'is-admin': route === 'admin' }">
    <header class="site-header">
      <a class="brand" href="#/" @click="route = 'front'">
        <img class="brand-logo" :src="site.siteLogo" :alt="site.siteName" />
        <span class="brand-text">
          <b>{{ site.siteName }}</b>
          <small>{{ site.siteSubtitle }}</small>
        </span>
      </a>
      <div class="header-tools">
        <button class="icon-btn" type="button" title="切换主题" aria-label="切换主题" @click="onToggleTheme">
          <Sun v-if="dark" :size="19" />
          <Moon v-else :size="19" />
        </button>
        <template v-if="route === 'front'">
          <a class="icon-btn admin-entry" href="#/admin"
             :title="session.admin ? '进入后台' : '管理员登录'"
             :aria-label="session.admin ? '进入后台' : '管理员登录'">
            <UserRound :size="19" aria-hidden="true" />
          </a>
        </template>
        <template v-else>
          <a class="ghost-link" href="#/">
            <ArrowLeft :size="16" />
            <span>返回前台</span>
          </a>
          <button v-if="session.admin" class="ghost-link danger-text" type="button" @click="logout">
            <LogOut :size="16" />
            <span>退出登录</span>
          </button>
        </template>
      </div>
    </header>

    <div v-if="!ready" class="boot-screen">
      <img src="/icons/logo.png" alt="YuPic" />
      <span>正在加载…</span>
    </div>

    <template v-else>
      <FrontUpload
        v-if="route === 'front'"
        :site="site"
        :session="session"
        :notify="notify"
      />
      <AdminLogin
        v-else-if="!session.admin"
        :site="site"
        :notify="notify"
        @done="onLoginDone"
      />
      <AdminPanel
        v-else
        :site="site"
        :session="session"
        :notify="notify"
        @logout="logout"
        @site-updated="loadSite"
        @session-updated="loadSession"
      />
    </template>

    <Transition name="toast">
      <div v-if="toast.msg" :key="toast.id" class="toast" :class="toast.type" role="status">
        {{ toast.msg }}
      </div>
    </Transition>
  </div>
</template>
