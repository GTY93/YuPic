<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import {
  Cloud,
  HardDrive,
  Save,
  Loader2,
  PlugZap,
  ArrowRightLeft,
  ShieldCheck,
  Eye,
  EyeOff,
  Info,
  CheckCircle2,
  AlertCircle,
  RefreshCw,
} from 'lucide-vue-next'
import { api, errorMessage, formatBytes, type Settings, type Pic } from '../lib/api'

const props = defineProps<{ notify: (msg: string, type?: 'ok' | 'err') => void }>()

const loading = ref(true)
const saving = ref(false)
const testing = ref(false)
const showSecret = ref(false)
const clearSecret = ref(false)
const secretInput = ref('')
const settings = ref<Settings | null>(null)
const testResult = ref<{ ok: boolean; msg: string } | null>(null)
const form = reactive({
  defaultStorage: 'local' as 'local' | 'r2',
  r2AccountId: '',
  r2AccessKeyId: '',
  r2Bucket: '',
  r2Endpoint: '',
  r2PublicDomain: '',
  r2Prefix: 'yupic',
})
const pics = ref<Pic[]>([])
const localCount = computed(() => pics.value.filter((p) => p.storage !== 'r2').length)
const r2Count = computed(() => pics.value.filter((p) => p.storage === 'r2').length)
const totalBytes = computed(() => pics.value.reduce((s, p) => s + p.size, 0))

const migrating = ref(false)
const migrateProgress = ref({ done: 0, total: 0, current: '', target: '' as 'local' | 'r2' | '' })
const migrateStats = ref<{ done: boolean; success: number; failed: number; skipped: number; bytes: number; errors: string[] }>({
  done: false, success: 0, failed: 0, skipped: 0, bytes: 0, errors: [],
})

function fill(s: Settings) {
  settings.value = s
  form.defaultStorage = s.defaultStorage
  form.r2AccountId = s.r2AccountId || ''
  form.r2AccessKeyId = s.r2AccessKeyId || ''
  form.r2Bucket = s.r2Bucket || ''
  form.r2Endpoint = s.r2Endpoint || ''
  form.r2PublicDomain = s.r2PublicDomain || ''
  form.r2Prefix = s.r2Prefix || ''
  clearSecret.value = false
  secretInput.value = ''
}

async function load() {
  loading.value = true
  try {
    const [s, list] = await Promise.all([api<Settings>('settings/get'), api<{ items: Pic[] }>('list')])
    fill(s)
    pics.value = list.items || []
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    loading.value = false
  }
}

function payload(includeSecret: boolean) {
  const p: Record<string, any> = {
    r2AccountId: form.r2AccountId,
    r2AccessKeyId: form.r2AccessKeyId,
    r2Bucket: form.r2Bucket,
    r2Endpoint: form.r2Endpoint,
    r2PublicDomain: form.r2PublicDomain,
    r2Prefix: form.r2Prefix,
  }
  if (includeSecret && secretInput.value.trim()) p.r2SecretKey = secretInput.value.trim()
  return p
}

async function saveR2() {
  if (saving.value) return
  saving.value = true
  testResult.value = null
  try {
    const patch = payload(true)
    if (clearSecret.value) patch.clearR2Secret = true
    const s = await api<Settings>('settings/save', { body: patch })
    fill(s)
    props.notify('R2 配置已加密保存')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    saving.value = false
  }
}

async function testR2() {
  if (testing.value) return
  testing.value = true
  testResult.value = null
  try {
    const res = await api<{ ok: boolean; message: string }>('r2/test', { body: payload(true) })
    testResult.value = { ok: true, msg: res.message || '连接成功' }
  } catch (e) {
    testResult.value = { ok: false, msg: errorMessage(e) }
  } finally {
    testing.value = false
  }
}

async function saveDefaultStorage(target: 'local' | 'r2') {
  if (saving.value) return
  saving.value = true
  try {
    const s = await api<Settings>('settings/save', { body: { defaultStorage: target } })
    fill(s)
    props.notify(target === 'r2' ? '默认存储已切换为 Cloudflare R2' : '默认存储已切换为本地')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    saving.value = false
  }
}

async function migrateAll(target: 'local' | 'r2') {
  if (migrating.value) return
  const targets = pics.value.filter((p) => p.storage !== target)
  if (!targets.length) {
    props.notify(target === 'r2' ? '所有图片已存储在 R2' : '所有图片已存储在本地')
    return
  }
  const label = target === 'r2' ? 'Cloudflare R2' : '本地存储'
  if (!window.confirm(`确认将 ${targets.length} 张图片（${formatBytes(targets.reduce((s, p) => s + p.size, 0))}）迁移到${label}？迁移期间原外链保持不变，失败项会保留原文件。`)) return
  migrating.value = true
  migrateProgress.value = { done: 0, total: targets.length, current: '', target }
  migrateStats.value = { done: false, success: 0, failed: 0, skipped: 0, bytes: 0, errors: [] }
  for (let i = 0; i < targets.length; i++) {
    const p = targets[i]
    migrateProgress.value = { done: i, total: targets.length, current: p.name, target }
    try {
      const resp = await fetch(`/api/storage/migrate/one?id=${encodeURIComponent(p.id)}&target=${target}`, {
        method: 'POST',
        headers: { 'X-YuPic': '1' },
        credentials: 'same-origin',
      })
      let data: any = null
      try {
        data = await resp.json()
      } catch {
        data = null
      }
      if (resp.ok && data?.ok && data.result) {
        const r = data.result
        if (r.skipped) migrateStats.value.skipped++
        else {
          migrateStats.value.success++
          migrateStats.value.bytes += r.bytes || 0
        }
      } else {
        migrateStats.value.failed++
        if (migrateStats.value.errors.length < 30) {
          migrateStats.value.errors.push(`${p.name}：${data?.error || data?.result?.error || `HTTP ${resp.status}`}`)
        }
      }
    } catch (e) {
      migrateStats.value.failed++
      if (migrateStats.value.errors.length < 30) migrateStats.value.errors.push(`${p.name}：${errorMessage(e)}`)
    }
    migrateProgress.value = { done: i + 1, total: targets.length, current: p.name, target }
  }
  migrating.value = false
  migrateStats.value.done = true
  try {
    const [s, list] = await Promise.all([api<Settings>('settings/get'), api<{ items: Pic[] }>('list')])
    fill(s)
    pics.value = list.items || []
  } catch {
    /* ignore refresh error */
  }
  props.notify(`迁移完成：成功 ${migrateStats.value.success}，失败 ${migrateStats.value.failed}，跳过 ${migrateStats.value.skipped}`)
}

onMounted(load)
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>存储设置</h2>
        <p>本地存储为默认方式；可选配置 Cloudflare R2，图片外链始终统一为 /i/{id}。</p>
      </div>
      <button class="btn" type="button" :disabled="loading" @click="load"><RefreshCw :size="16" />刷新</button>
    </div>

    <div v-if="loading" class="empty-state"><Loader2 class="spin" :size="26" /><p>正在读取存储设置…</p></div>
    <template v-else>
      <div class="storage-summary">
        <div class="storage-card panel" :class="{ active: form.defaultStorage === 'local' }">
          <div class="storage-icon"><HardDrive :size="24" /></div>
          <div class="grow">
            <h3>本地存储</h3>
            <p>{{ localCount }} 张图片 · 数据保存在 ./data/uploads 与 ./data/thumbnails</p>
          </div>
          <button class="btn small" type="button" :disabled="saving || form.defaultStorage === 'local'" @click="saveDefaultStorage('local')">
            {{ form.defaultStorage === 'local' ? '当前默认' : '设为默认' }}
          </button>
        </div>
        <div class="storage-card panel" :class="{ active: form.defaultStorage === 'r2' }">
          <div class="storage-icon"><Cloud :size="24" /></div>
          <div class="grow">
            <h3>Cloudflare R2</h3>
            <p>{{ r2Count }} 张图片 · 通过 S3 兼容接口访问，密钥加密保存</p>
          </div>
          <button
            class="btn small"
            type="button"
            :disabled="saving || form.defaultStorage === 'r2' || !settings?.r2SecretKeySet"
            :title="!settings?.r2SecretKeySet ? '请先保存完整的 R2 配置和密钥' : ''"
            @click="saveDefaultStorage('r2')"
          >
            {{ form.defaultStorage === 'r2' ? '当前默认' : '设为默认' }}
          </button>
        </div>
      </div>

      <div class="panel settings-card">
        <h3><Cloud :size="19" />Cloudflare R2 配置</h3>
        <div class="hint-line">
          <ShieldCheck :size="15" />
          <span>Secret Access Key 使用服务端密钥（data/secret.key）进行 AES-256-GCM 加密后存入数据库，不会返回前端，也不会写入日志。</span>
        </div>
        <div class="form-grid">
          <label class="form-field">
            <span>Account ID</span>
            <input v-model="form.r2AccountId" class="input" placeholder="Cloudflare 账户 ID" autocomplete="off" />
            <small>未填写 Endpoint 时自动使用 &lt;Account ID&gt;.r2.cloudflarestorage.com</small>
          </label>
          <label class="form-field">
            <span>Bucket 名称</span>
            <input v-model="form.r2Bucket" class="input" placeholder="例如 yupic-images" autocomplete="off" />
          </label>
          <label class="form-field">
            <span>Access Key ID</span>
            <input v-model="form.r2AccessKeyId" class="input" placeholder="R2 API Token 的 Access Key ID" autocomplete="off" />
          </label>
          <label class="form-field">
            <span>Secret Access Key</span>
            <div class="input-wrap">
              <input
                v-model="secretInput"
                :type="showSecret ? 'text' : 'password'"
                class="input with-action"
                :placeholder="settings?.r2SecretKeySet ? '已保存（留空表示不修改）' : '输入 Secret Access Key'"
                autocomplete="new-password"
              />
              <button class="input-action" type="button" :title="showSecret ? '隐藏' : '显示'" @click="showSecret = !showSecret">
                <EyeOff v-if="showSecret" :size="17" /><Eye v-else :size="17" />
              </button>
            </div>
            <label v-if="settings?.r2SecretKeySet" class="check-row tiny">
              <input v-model="clearSecret" type="checkbox" /><span>清除已保存的密钥</span>
            </label>
          </label>
          <label class="form-field">
            <span>Endpoint（可选）</span>
            <input v-model="form.r2Endpoint" class="input" placeholder="https://<account>.r2.cloudflarestorage.com" autocomplete="off" />
            <small>可填写自定义 S3 兼容 Endpoint；留空则按 Account ID 自动生成</small>
          </label>
          <label class="form-field">
            <span>自定义访问域名（可选）</span>
            <input v-model="form.r2PublicDomain" class="input" placeholder="https://img.example.com" autocomplete="off" />
            <small>保存用于后续直连扩展；当前外链仍由 /i/{id} 代理，确保替换与清理后缓存即时更新</small>
          </label>
          <label class="form-field">
            <span>存储目录前缀</span>
            <input v-model="form.r2Prefix" class="input" placeholder="yupic" autocomplete="off" />
            <small>对象键格式：前缀/uploads/YYYY/MM/随机文件名</small>
          </label>
        </div>

        <div v-if="testResult" class="test-result" :class="testResult.ok ? 'ok' : 'err'">
          <component :is="testResult.ok ? CheckCircle2 : AlertCircle" :size="17" />
          <span>{{ testResult.msg }}</span>
        </div>

        <div class="form-footer inline">
          <button class="btn" type="button" :disabled="testing" @click="testR2">
            <Loader2 v-if="testing" class="spin" :size="16" /><PlugZap v-else :size="16" />测试连接
          </button>
          <button class="btn primary" type="button" :disabled="saving" @click="saveR2">
            <Loader2 v-if="saving" class="spin" :size="16" /><Save v-else :size="16" />保存 R2 配置
          </button>
        </div>
      </div>

      <div class="panel settings-card">
        <h3><ArrowRightLeft :size="19" />本地与 R2 图片迁移</h3>
        <p class="muted">
          当前共 {{ pics.length }} 张图片（{{ formatBytes(totalBytes) }}）：本地 {{ localCount }} 张，R2 {{ r2Count }} 张。
          迁移会校验源文件 SHA-256、写入目标存储并回读校验，成功后更新索引并删除源副本；原外链 /i/{id} 保持不变。失败项保留原文件并报告。
        </p>
        <div class="row-actions">
          <button class="btn" type="button" :disabled="migrating || !localCount || !settings?.r2SecretKeySet" @click="migrateAll('r2')">
            <Cloud :size="16" />迁移全部到 R2（{{ localCount }}）
          </button>
          <button class="btn" type="button" :disabled="migrating || !r2Count" @click="migrateAll('local')">
            <HardDrive :size="16" />迁移全部到本地（{{ r2Count }}）
          </button>
        </div>

        <div v-if="migrating || migrateStats.done" class="cleanup-progress">
          <div class="progress-track">
            <div
              class="progress-fill"
              :class="{ processing: migrating }"
              :style="{ width: migrateProgress.total ? Math.round((migrateProgress.done / migrateProgress.total) * 100) + '%' : '0%' }"
            ></div>
          </div>
          <div class="modal-progress-row">
            <span v-if="migrating">
              正在迁移 {{ migrateProgress.done + 1 }} / {{ migrateProgress.total }}：{{ migrateProgress.current }} →
              {{ migrateProgress.target === 'r2' ? 'R2' : '本地' }}
            </span>
            <span v-else>迁移完成</span>
            <b>{{ migrateProgress.total ? Math.round((migrateProgress.done / migrateProgress.total) * 100) : 0 }}%</b>
          </div>
          <div v-if="migrateStats.done" class="cleanup-stats">
            <div class="stat ok"><b>{{ migrateStats.success }}</b><span>迁移成功</span></div>
            <div class="stat"><b>{{ migrateStats.skipped }}</b><span>已跳过</span></div>
            <div class="stat err"><b>{{ migrateStats.failed }}</b><span>失败</span></div>
            <div class="stat"><b>{{ formatBytes(migrateStats.bytes) }}</b><span>迁移数据量</span></div>
          </div>
          <ul v-if="migrateStats.errors.length" class="error-list">
            <li v-for="(er, i) in migrateStats.errors" :key="i">{{ er }}</li>
          </ul>
        </div>
      </div>
    </template>
  </section>
</template>
