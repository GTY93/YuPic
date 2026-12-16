<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { Eye, EyeOff, Save, Loader2, ShieldCheck, LogOut, KeyRound, Clock, UserCog } from 'lucide-vue-next'
import { api, errorMessage, type Session, type Settings } from '../lib/api'

const props = defineProps<{
  session: Session
  notify: (msg: string, type?: 'ok' | 'err') => void
}>()
const emit = defineEmits<{
  (e: 'session-updated'): void
  (e: 'logout'): void
}>()

const loading = ref(true)
const savingAccount = ref(false)
const savingSession = ref(false)
const loggingOutOthers = ref(false)
const showCur = ref(false)
const showNew = ref(false)
const showConfirm = ref(false)
const form = reactive({
  currentPassword: '',
  username: props.session.username || 'admin',
  newPassword: '',
  confirmPassword: '',
})
const sessionForm = reactive({ sessionHours: 12, rememberDays: 30 })

const strength = computed(() => {
  const pw = form.newPassword
  if (!pw) return { score: 0, label: '未输入', cls: '' }
  let score = 0
  if (pw.length >= 8) score++
  if (pw.length >= 12) score++
  let kinds = 0
  if (/[a-z]/.test(pw)) kinds++
  if (/[A-Z]/.test(pw)) kinds++
  if (/[0-9]/.test(pw)) kinds++
  if (/[^A-Za-z0-9]/.test(pw)) kinds++
  if (kinds >= 2) score++
  if (kinds >= 3 && pw.length >= 12) score++
  score = Math.min(4, score)
  const labels = ['很弱', '较弱', '一般', '良好', '强']
  const clss = ['', 'weak', 'fair', 'good', 'strong']
  return { score, label: labels[score], cls: clss[score] }
})

async function loadSessionSettings() {
  try {
    const s = await api<Settings>('settings/get')
    sessionForm.sessionHours = s.sessionHours
    sessionForm.rememberDays = s.rememberDays
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    loading.value = false
  }
}

async function saveAccount() {
  if (savingAccount.value) return
  if (!form.currentPassword) {
    props.notify('请输入当前密码', 'err')
    return
  }
  if (form.newPassword) {
    if (form.newPassword.length < 8) {
      props.notify('新密码至少需要 8 个字符', 'err')
      return
    }
    if (form.newPassword !== form.confirmPassword) {
      props.notify('两次输入的新密码不一致', 'err')
      return
    }
  }
  if (!form.newPassword && form.username.trim() === (props.session.username || 'admin')) {
    props.notify('用户名和密码均未修改')
    return
  }
  savingAccount.value = true
  try {
    const res = await api<{ ok: boolean; username: string; passwordChanged: boolean }>('account/update', {
      body: {
        currentPassword: form.currentPassword,
        username: form.username.trim(),
        newPassword: form.newPassword,
        confirmPassword: form.confirmPassword,
      },
    })
    form.currentPassword = ''
    form.newPassword = ''
    form.confirmPassword = ''
    props.notify(res.passwordChanged ? '账号信息已更新，其他设备上的登录已全部失效' : '管理员用户名已更新')
    emit('session-updated')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    savingAccount.value = false
  }
}

async function saveSession() {
  if (savingSession.value) return
  savingSession.value = true
  try {
    const s = await api<Settings>('settings/save', {
      body: { sessionHours: Number(sessionForm.sessionHours), rememberDays: Number(sessionForm.rememberDays) },
    })
    sessionForm.sessionHours = s.sessionHours
    sessionForm.rememberDays = s.rememberDays
    props.notify('登录有效期设置已保存，新登录会话生效')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    savingSession.value = false
  }
}

async function logoutOthers() {
  if (loggingOutOthers.value) return
  if (!window.confirm('确认注销除当前设备外的所有登录会话？')) return
  loggingOutOthers.value = true
  try {
    const res = await api<{ ok: boolean; removed: number }>('account/logout-others')
    props.notify(`已注销 ${res.removed} 个其他登录会话`)
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    loggingOutOthers.value = false
  }
}

onMounted(loadSessionSettings)
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>账号安全</h2>
        <p>单管理员模式，不开放注册。密码使用 bcrypt 哈希存储，数据库不保存明文。</p>
      </div>
    </div>

    <div class="panel settings-card">
      <h3><UserCog :size="19" />管理员用户名与密码</h3>
      <div class="account-current">
        <span class="avatar-badge"><ShieldCheck :size="18" /></span>
        <div>
          <b>{{ session.username || 'admin' }}</b>
          <span>当前登录的管理员账号</span>
        </div>
      </div>
      <form class="form-grid" @submit.prevent="saveAccount">
        <label class="form-field">
          <span>管理员用户名</span>
          <input v-model="form.username" class="input" maxlength="32" autocomplete="username" required />
          <small>3-32 位字母、数字、点、下划线或连字符</small>
        </label>
        <label class="form-field">
          <span>当前密码（必填）</span>
          <div class="input-wrap">
            <input
              v-model="form.currentPassword"
              :type="showCur ? 'text' : 'password'"
              class="input with-action"
              autocomplete="current-password"
              placeholder="确认当前密码"
              maxlength="72"
              required
            />
            <button class="input-action" type="button" :title="showCur ? '隐藏' : '显示'" @click="showCur = !showCur">
              <EyeOff v-if="showCur" :size="17" /><Eye v-else :size="17" />
            </button>
          </div>
        </label>
        <label class="form-field">
          <span>新密码（不修改请留空）</span>
          <div class="input-wrap">
            <input
              v-model="form.newPassword"
              :type="showNew ? 'text' : 'password'"
              class="input with-action"
              autocomplete="new-password"
              placeholder="8-72 字节，建议 12 位以上"
              maxlength="72"
            />
            <button class="input-action" type="button" :title="showNew ? '隐藏' : '显示'" @click="showNew = !showNew">
              <EyeOff v-if="showNew" :size="17" /><Eye v-else :size="17" />
            </button>
          </div>
          <div class="strength">
            <div class="strength-bars">
              <i v-for="n in 4" :key="n" :class="[{ on: n <= strength.score }, strength.cls]"></i>
            </div>
            <small>密码强度：{{ strength.label }}（建议混合大小写字母、数字和符号）</small>
          </div>
        </label>
        <label class="form-field">
          <span>确认新密码</span>
          <div class="input-wrap">
            <input
              v-model="form.confirmPassword"
              :type="showConfirm ? 'text' : 'password'"
              class="input with-action"
              autocomplete="new-password"
              placeholder="再次输入新密码"
              maxlength="72"
            />
            <button class="input-action" type="button" :title="showConfirm ? '隐藏' : '显示'" @click="showConfirm = !showConfirm">
              <EyeOff v-if="showConfirm" :size="17" /><Eye v-else :size="17" />
            </button>
          </div>
        </label>
        <div class="form-footer inline full">
          <button class="btn primary" type="submit" :disabled="savingAccount">
            <Loader2 v-if="savingAccount" class="spin" :size="16" /><KeyRound v-else :size="16" />保存账号修改
          </button>
        </div>
      </form>
      <div class="hint-line"><ShieldCheck :size="15" /><span>修改密码后，所有旧登录会话立即失效，当前浏览器会自动获得新的登录会话。</span></div>
    </div>

    <div class="panel settings-card">
      <h3><Clock :size="19" />登录有效期与设备管理</h3>
      <div v-if="loading" class="muted">正在读取设置…</div>
      <form v-else class="form-grid" @submit.prevent="saveSession">
        <label class="form-field">
          <span>普通登录有效期（小时）</span>
          <input v-model.number="sessionForm.sessionHours" class="input" type="number" min="1" max="720" required />
          <small>默认 12 小时，关闭浏览器后会话 Cookie 失效</small>
        </label>
        <label class="form-field">
          <span>“记住登录”有效期（天）</span>
          <input v-model.number="sessionForm.rememberDays" class="input" type="number" min="1" max="365" required />
          <small>默认 30 天，仅对勾选“记住登录”的新会话生效</small>
        </label>
        <div class="form-footer inline full">
          <button class="btn primary" type="submit" :disabled="savingSession">
            <Loader2 v-if="savingSession" class="spin" :size="16" /><Save v-else :size="16" />保存有效期设置
          </button>
        </div>
      </form>
      <div class="danger-zone">
        <div>
          <b>注销其他登录设备</b>
          <span>保留当前浏览器会话，注销其他所有已登录的管理员会话。</span>
        </div>
        <button class="btn danger" type="button" :disabled="loggingOutOthers" @click="logoutOthers">
          <Loader2 v-if="loggingOutOthers" class="spin" :size="16" /><LogOut v-else :size="16" />注销其他设备
        </button>
      </div>
    </div>
  </section>
</template>
