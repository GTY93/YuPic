<script setup lang="ts">
import { ref, watch } from 'vue'
import { Images, SlidersHorizontal, Settings, ShieldCheck, Cloud, KeyRound } from 'lucide-vue-next'
import type { SiteConfig, Session } from '../lib/api'
import AdminImages from './AdminImages.vue'
import AdminUploadSettings from './AdminUploadSettings.vue'
import AdminSystem from './AdminSystem.vue'
import AdminAccount from './AdminAccount.vue'
import AdminStorage from './AdminStorage.vue'
import AdminTokens from './AdminTokens.vue'

const props = defineProps<{
  site: SiteConfig
  session: Session
  notify: (msg: string, type?: 'ok' | 'err') => void
}>()
const emit = defineEmits<{
  (e: 'logout'): void
  (e: 'site-updated'): void
  (e: 'session-updated'): void
}>()

type TabKey = 'images' | 'upload' | 'system' | 'account' | 'storage' | 'tokens'
const tabs: { key: TabKey; label: string; icon: any }[] = [
  { key: 'images', label: '图片管理', icon: Images },
  { key: 'upload', label: '上传设置', icon: SlidersHorizontal },
  { key: 'system', label: '系统设置', icon: Settings },
  { key: 'account', label: '账号安全', icon: ShieldCheck },
  { key: 'storage', label: '存储设置', icon: Cloud },
  { key: 'tokens', label: 'API Token', icon: KeyRound },
]
const saved = localStorage.getItem('yp_admin_tab') as TabKey | null
const tab = ref<TabKey>(tabs.some((t) => t.key === saved) ? (saved as TabKey) : 'images')
watch(tab, (v) => localStorage.setItem('yp_admin_tab', v))
</script>

<template>
  <main class="admin-main">
    <div class="admin-top">
      <div class="admin-title">
        <h1>管理后台</h1>
        <p>当前账号：<b>{{ session.username || 'admin' }}</b> · 单管理员模式</p>
      </div>
      <nav class="admin-tabs" aria-label="后台模块">
        <button
          v-for="t in tabs"
          :key="t.key"
          class="tab-btn"
          :class="{ active: tab === t.key }"
          type="button"
          @click="tab = t.key"
        >
          <component :is="t.icon" :size="17" />
          <span>{{ t.label }}</span>
        </button>
      </nav>
    </div>

    <AdminImages v-if="tab === 'images'" :notify="notify" />
    <AdminUploadSettings v-else-if="tab === 'upload'" :notify="notify" />
    <AdminSystem
      v-else-if="tab === 'system'"
      :site="site"
      :notify="notify"
      @site-updated="emit('site-updated')"
      @logout="emit('logout')"
      @go-account="tab = 'account'"
    />
    <AdminAccount
      v-else-if="tab === 'account'"
      :session="session"
      :notify="notify"
      @session-updated="emit('session-updated')"
      @logout="emit('logout')"
    />
    <AdminStorage v-else-if="tab === 'storage'" :notify="notify" />
    <AdminTokens v-else-if="tab === 'tokens'" :notify="notify" />
  </main>
</template>
