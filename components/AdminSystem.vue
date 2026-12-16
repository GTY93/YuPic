<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  Save,
  Loader2,
  Upload,
  RotateCcw,
  DatabaseBackup,
  Download,
  Trash2,
  RefreshCw,
  AlertTriangle,
  Clock,
  FileArchive,
  HardDrive,
  ShieldCheck,
  Info,
  UserCog,
} from 'lucide-vue-next'
import {
  api,
  downloadBlob,
  errorMessage,
  formatBytes,
  formatDate,
  type Settings,
  type BackupItem,
  type SiteConfig,
} from '../lib/api'

const props = defineProps<{
  site: SiteConfig
  notify: (msg: string, type?: 'ok' | 'err') => void
}>()
const emit = defineEmits<{
  (e: 'site-updated'): void
  (e: 'logout'): void
  (e: 'go-account'): void
}>()

const loading = ref(true)
const savingSite = ref(false)
const savingBackup = ref(false)
const settings = ref<Settings | null>(null)
const siteForm = reactive({ siteName: '', siteSubtitle: '', footerText: '', defaultTheme: 'system' as 'system' | 'light' | 'dark' })
const backupForm = reactive({ backupEnabled: false, backupIntervalHours: 24, backupKeep: 7 })
const backups = ref<BackupItem[]>([])
const legacy = ref<{ exists: boolean; rows?: number; bytes?: number; migrationStats?: string } | null>(null)
const legacyBusy = ref(false)
const backupBusy = ref(false)
const restoreBusy = ref(false)
const restorePercent = ref(0)
const restoreStage = ref('')
const logoInput = ref<HTMLInputElement | null>(null)
const iconInput = ref<HTMLInputElement | null>(null)
const restoreInput = ref<HTMLInputElement | null>(null)

function fill(s: Settings) {
  settings.value = s
  siteForm.siteName = s.siteName
  siteForm.siteSubtitle = s.siteSubtitle
  siteForm.footerText = s.footerText
  siteForm.defaultTheme = s.defaultTheme
  backupForm.backupEnabled = s.backupEnabled
  backupForm.backupIntervalHours = s.backupIntervalHours
  backupForm.backupKeep = s.backupKeep
}

async function loadSettings() {
  try {
    fill(await api<Settings>('settings/get'))
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

async function loadBackups() {
  try {
    const res = await api<{ items: BackupItem[] }>('backup/list')
    backups.value = res.items || []
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

async function loadLegacy() {
  try {
    legacy.value = await api('legacy/status')
  } catch {
    legacy.value = null
  }
}

async function saveSite() {
  if (savingSite.value) return
  savingSite.value = true
  try {
    const s = await api<Settings>('settings/save', {
      body: {
        siteName: siteForm.siteName,
        siteSubtitle: siteForm.siteSubtitle,
        footerText: siteForm.footerText,
        defaultTheme: siteForm.defaultTheme,
      },
    })
    fill(s)
    props.notify('网站设置已保存')
    emit('site-updated')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    savingSite.value = false
  }
}

async function uploadBranding(type: 'logo' | 'icon', file: File) {
  const fd = new FormData()
  fd.append('type', type)
  fd.append('file', file)
  try {
    const s = await api<Settings>('branding/upload', { body: fd })
    fill(s)
    props.notify(type === 'logo' ? '网站 Logo 已更新' : '网站图标已更新')
    emit('site-updated')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

function onBrandingPick(type: 'logo' | 'icon', e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (file) uploadBranding(type, file)
}

async function resetBranding(type: 'logo' | 'icon') {
  try {
    const s = await api<Settings>('branding/reset', { body: { type } })
    fill(s)
    props.notify(type === 'logo' ? '已恢复默认 Logo' : '已恢复默认图标')
    emit('site-updated')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

async function saveBackupSettings() {
  if (savingBackup.value) return
  savingBackup.value = true
  try {
    const s = await api<Settings>('settings/save', {
      body: {
        backupEnabled: backupForm.backupEnabled,
        backupIntervalHours: Number(backupForm.backupIntervalHours),
        backupKeep: Number(backupForm.backupKeep),
      },
    })
    fill(s)
    props.notify('备份策略已保存')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    savingBackup.value = false
  }
}

async function downloadBackup(name: string) {
  try {
    const resp = await fetch('/api/backup/download?name=' + encodeURIComponent(name), { credentials: 'same-origin' })
    if (!resp.ok) throw new Error('下载备份失败')
    downloadBlob(await resp.blob(), name)
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

async function createBackup() {
  if (backupBusy.value) return
  backupBusy.value = true
  try {
    const res = await api<{ ok: boolean; item: BackupItem }>('backup/create')
    await loadBackups()
    props.notify('备份已创建，正在下载')
    await downloadBackup(res.item.name)
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    backupBusy.value = false
  }
}

async function deleteBackup(name: string) {
  if (!window.confirm(`删除本地备份 ${name}？`)) return
  try {
    await api('backup/delete', { body: { name } })
    await loadBackups()
    props.notify('备份已删除')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

function restoreLocal(name: string) {
  if (!window.confirm(`确定从备份 ${name} 恢复？恢复会覆盖当前数据库和图片，系统会先自动保留当前数据副本，完成后需要重新登录。`)) return
  runRestore({ name })
}

function onRestorePick(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (!window.confirm(`确定从文件 ${file.name} 恢复？恢复会覆盖当前数据库和图片，系统会先自动保留当前数据副本，完成后需要重新登录。`)) return
  runRestore(file)
}

function runRestore(src: File | { name: string }) {
  if (restoreBusy.value) return
  restoreBusy.value = true
  restorePercent.value = 0
  restoreStage.value = src instanceof File ? '正在上传备份文件…' : '正在校验备份并恢复…'
  const xhr = new XMLHttpRequest()
  xhr.open('POST', '/api/backup/restore')
  xhr.setRequestHeader('X-YuPic', '1')
  xhr.timeout = 600000
  if (src instanceof File) {
    const fd = new FormData()
    fd.append('backup', src, src.name)
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable && ev.total > 0) {
        restorePercent.value = Math.round((ev.loaded / ev.total) * 100)
        if (restorePercent.value >= 100) restoreStage.value = '正在校验备份并恢复，请勿关闭页面…'
      }
    }
    xhr.upload.onload = () => {
      restorePercent.value = 100
      restoreStage.value = '正在校验备份并恢复，请勿关闭页面…'
    }
    xhr.send(fd)
  } else {
    xhr.setRequestHeader('Content-Type', 'application/json')
    restorePercent.value = 50
    xhr.send(JSON.stringify(src))
  }
  xhr.onload = () => {
    restoreBusy.value = false
    let data: any = null
    try {
      data = JSON.parse(xhr.responseText || '{}')
    } catch {
      data = null
    }
    if (xhr.status >= 200 && xhr.status < 300 && data?.ok) {
      props.notify('恢复完成，请重新登录')
      emit('logout')
    } else {
      props.notify(data?.error || `恢复失败（${xhr.status}）`, 'err')
    }
  }
  xhr.onerror = () => {
    restoreBusy.value = false
    props.notify('恢复失败：网络连接错误', 'err')
  }
  xhr.ontimeout = () => {
    restoreBusy.value = false
    props.notify('恢复超时，请检查备份文件大小后重试', 'err')
  }
}

async function cleanupLegacy() {
  if (legacyBusy.value) return
  if (!window.confirm('确认清理旧版数据库中的原始 BLOB 数据？系统会先自动创建完整备份，清理后数据库文件会收缩。')) return
  legacyBusy.value = true
  try {
    const res = await api<{ ok: boolean; result: any }>('legacy/cleanup', { body: { confirm: true } })
    props.notify(res.result?.dropped ? `已清理旧版 BLOB 数据，备份：${res.result.backup}` : '无需清理')
    await Promise.all([loadLegacy(), loadBackups()])
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    legacyBusy.value = false
  }
}

function backupTypeLabel(t: string): string {
  switch (t) {
    case 'regular':
      return '手动 / 定时'
    case 'pre-restore':
      return '恢复前副本'
    case 'safety':
      return '安全备份'
    default:
      return t
  }
}

onMounted(async () => {
  loading.value = true
  await Promise.all([loadSettings(), loadBackups(), loadLegacy()])
  loading.value = false
})
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>系统设置</h2>
        <p>网站信息、品牌资源、数据备份及恢复、旧版数据清理。</p>
      </div>
    </div>

    <div v-if="loading" class="empty-state"><Loader2 class="spin" :size="26" /><p>正在读取设置…</p></div>
    <template v-else>
      <div class="panel settings-card">
        <h3>网站信息</h3>
        <div class="form-grid">
          <label class="form-field">
            <span>网站名称</span>
            <input v-model="siteForm.siteName" class="input" maxlength="40" />
          </label>
          <label class="form-field">
            <span>网站副标题</span>
            <input v-model="siteForm.siteSubtitle" class="input" maxlength="60" />
          </label>
          <label class="form-field">
            <span>页脚版权</span>
            <input v-model="siteForm.footerText" class="input" maxlength="120" />
          </label>
          <label class="form-field">
            <span>默认主题</span>
            <select v-model="siteForm.defaultTheme" class="select">
              <option value="system">跟随系统</option>
              <option value="light">浅色</option>
              <option value="dark">深色</option>
            </select>
            <small>用户手动切换后的偏好保存在浏览器本地</small>
          </label>
        </div>
        <div class="form-footer inline">
          <button class="btn primary" type="button" :disabled="savingSite" @click="saveSite">
            <Loader2 v-if="savingSite" class="spin" :size="16" /><Save v-else :size="16" />保存网站信息
          </button>
        </div>
      </div>

      <div class="panel settings-card">
        <h3>网站 Logo 与图标</h3>
        <div class="branding-grid">
          <div class="branding-item">
            <div class="branding-preview">
              <img :src="settings?.siteLogo || site.siteLogo" alt="当前 Logo" />
            </div>
            <div>
              <b>网站 Logo</b>
              <p class="muted">显示在导航栏与登录页，建议透明背景 PNG，≤ 2 MiB。</p>
              <div class="row-actions">
                <button class="btn small" type="button" @click="logoInput?.click()"><Upload :size="15" />上传 Logo</button>
                <button class="btn small" type="button" @click="resetBranding('logo')"><RotateCcw :size="15" />恢复默认</button>
              </div>
            </div>
          </div>
          <div class="branding-item">
            <div class="branding-preview square">
              <img :src="settings?.siteIcon || site.siteIcon" alt="当前图标" />
            </div>
            <div>
              <b>网站图标（favicon）</b>
              <p class="muted">支持 PNG、JPG、WebP 或 ICO，≤ 2 MiB，SVG 不支持。</p>
              <div class="row-actions">
                <button class="btn small" type="button" @click="iconInput?.click()"><Upload :size="15" />上传图标</button>
                <button class="btn small" type="button" @click="resetBranding('icon')"><RotateCcw :size="15" />恢复默认</button>
              </div>
            </div>
          </div>
        </div>
        <input ref="logoInput" class="visually-hidden" type="file" accept="image/png,image/jpeg,image/webp" @change="onBrandingPick('logo', $event)" />
        <input ref="iconInput" class="visually-hidden" type="file" accept="image/png,image/jpeg,image/webp,.ico,image/x-icon" @change="onBrandingPick('icon', $event)" />
        <div class="hint-line"><Info :size="15" /><span>正式品牌图标文件仍保留在 /icons/，可随时恢复默认；不会覆盖或重新生成原始品牌资源。</span></div>
      </div>

      <div class="panel settings-card">
        <h3>管理员账号</h3>
        <div class="row-between">
          <p class="muted">修改管理员用户名、密码、登录有效期，或注销其他登录设备。</p>
          <button class="btn" type="button" @click="emit('go-account')"><UserCog :size="16" />前往账号安全</button>
        </div>
      </div>

      <div class="panel settings-card">
        <h3><DatabaseBackup :size="19" />数据备份与恢复</h3>
        <div class="hint-line"><Info :size="15" /><span>备份 ZIP 包含 SQLite 数据库快照（图片索引、系统配置、管理员账号、Token）、存储加密密钥 secret.key、本地原图、缩略图与品牌资源。<b>不包含 R2 桶内对象</b>：R2 图片仍保存在原 R2 桶中，需另行备份；恢复时请保留原 R2 配置、密钥与桶内对象。备份文件保存在 data/backups/，仅管理员可下载。</span></div>

        <div class="form-grid backup-policy">
          <label class="switch-row compact">
            <div>
              <b>定时自动备份</b>
              <span>后台按间隔自动创建备份，并按保留数量清理旧备份。</span>
            </div>
            <input v-model="backupForm.backupEnabled" class="switch" type="checkbox" />
          </label>
          <label class="form-field">
            <span>备份间隔（小时）</span>
            <input v-model.number="backupForm.backupIntervalHours" class="input" type="number" min="1" max="168" />
          </label>
          <label class="form-field">
            <span>备份保留数量</span>
            <input v-model.number="backupForm.backupKeep" class="input" type="number" min="1" max="100" />
          </label>
          <div class="form-field align-end">
            <button class="btn" type="button" :disabled="savingBackup" @click="saveBackupSettings">
              <Loader2 v-if="savingBackup" class="spin" :size="16" /><Save v-else :size="16" />保存备份策略
            </button>
          </div>
        </div>

        <div class="backup-actions">
          <button class="btn primary-soft" type="button" :disabled="backupBusy" @click="createBackup">
            <Loader2 v-if="backupBusy" class="spin" :size="16" /><DatabaseBackup v-else :size="16" />立即备份并下载
          </button>
          <button class="btn" type="button" :disabled="restoreBusy" @click="restoreInput?.click()">
            <Upload :size="16" />从备份文件恢复
          </button>
          <input ref="restoreInput" class="visually-hidden" type="file" accept=".zip,application/zip" @change="onRestorePick" />
        </div>

        <div v-if="backups.length" class="backup-list">
          <div v-for="b in backups" :key="b.name" class="backup-row">
            <div class="backup-info">
              <FileArchive :size="18" />
              <div>
                <b>{{ b.name }}</b>
                <span>{{ formatBytes(b.size) }} · {{ formatDate(b.createdAt) }} · {{ backupTypeLabel(b.type) }}</span>
              </div>
            </div>
            <div class="row-actions">
              <button class="btn small" type="button" @click="downloadBackup(b.name)"><Download :size="15" />下载</button>
              <button class="btn small" type="button" :disabled="restoreBusy" @click="restoreLocal(b.name)"><Upload :size="15" />恢复</button>
              <button class="btn small danger" type="button" @click="deleteBackup(b.name)"><Trash2 :size="15" /></button>
            </div>
          </div>
        </div>
        <p v-else class="muted empty-inline">暂无备份文件。</p>
      </div>

      <div v-if="legacy?.exists" class="panel settings-card legacy-card">
        <h3><AlertTriangle :size="19" />旧版数据库数据（pics_legacy）</h3>
        <p class="muted">
          无损迁移已完成，旧版 SQLite BLOB 表仍保留作为回滚保障：共 {{ legacy.rows }} 条记录，占用约 {{ formatBytes(legacy.bytes || 0) }}。
          确认升级稳定并完成备份后，可清理旧数据以释放数据库空间；清理前系统会自动再次创建完整备份。
        </p>
        <button class="btn danger" type="button" :disabled="legacyBusy" @click="cleanupLegacy">
          <Loader2 v-if="legacyBusy" class="spin" :size="16" /><Trash2 v-else :size="16" />清理旧版 BLOB 数据
        </button>
      </div>

      <div class="panel settings-card version-card">
        <h3><ShieldCheck :size="19" />当前程序版本</h3>
        <div class="version-grid">
          <div><span>版本</span><b>YuPic v{{ settings?.version || site.version }}</b></div>
          <div><span>数据目录</span><b>/app/data（宿主机 ./data）</b></div>
          <div><span>图片存储</span><b>SQLite 仅保存索引，原文件独立存储</b></div>
          <div><span>元数据清除</span><b>服务器端强制开启</b></div>
        </div>
      </div>
    </template>

    <div v-if="restoreBusy" class="modal-backdrop">
      <div class="modal-card small-modal">
        <h3><Clock :size="18" />正在恢复备份</h3>
        <p class="muted">{{ restoreStage }}</p>
        <div class="progress-track modal-progress">
          <div class="progress-fill processing" :style="{ width: restorePercent + '%' }"></div>
        </div>
        <div class="modal-progress-row"><span>请勿关闭页面或刷新浏览器</span><b>{{ restorePercent }}%</b></div>
      </div>
    </div>
  </section>
</template>
