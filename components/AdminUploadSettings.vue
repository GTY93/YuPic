<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { Save, Loader2, ShieldCheck, Info, RefreshCw } from 'lucide-vue-next'
import { api, errorMessage, type Settings } from '../lib/api'

const props = defineProps<{ notify: (msg: string, type?: 'ok' | 'err') => void }>()

const loading = ref(true)
const saving = ref(false)
const form = reactive({
  publicUpload: true,
  uploadClosedMessage: '',
  maxSizeMB: 20,
  maxFiles: 30,
  maxConcurrency: 3,
  ipPerMinute: 10,
  ipDailyMB: 200,
  siteDailyMB: 1024,
  maxPixelsMP: 24,
  minFreeMB: 1024,
  allowedFormats: [] as string[],
  autoCompress: false,
  compressQuality: 85,
  autoWebP: false,
  maxWidth: 0,
  heicConvert: true,
})
const formatOptions = [
  { key: 'jpg', label: 'JPG / JPEG' },
  { key: 'png', label: 'PNG' },
  { key: 'gif', label: 'GIF' },
  { key: 'webp', label: 'WebP' },
  { key: 'heic', label: 'HEIC / HEIF' },
  { key: 'avif', label: 'AVIF' },
]

function fill(s: Settings) {
  form.publicUpload = s.publicUpload
  form.uploadClosedMessage = s.uploadClosedMessage
  form.maxSizeMB = s.maxSizeMB
  form.maxFiles = s.maxFiles
  form.maxConcurrency = s.maxConcurrency
  form.ipPerMinute = s.ipPerMinute
  form.ipDailyMB = s.ipDailyMB
  form.siteDailyMB = s.siteDailyMB
  form.maxPixelsMP = s.maxPixelsMP
  form.minFreeMB = s.minFreeMB
  const set = new Set(s.allowedFormats.map((f) => (f === 'jpeg' ? 'jpg' : f === 'heif' ? 'heic' : f)))
  form.allowedFormats = [...set]
  form.autoCompress = s.autoCompress
  form.compressQuality = s.compressQuality
  form.autoWebP = s.autoWebP
  form.maxWidth = s.maxWidth
  form.heicConvert = s.heicConvert
}

async function load() {
  loading.value = true
  try {
    const s = await api<Settings>('settings/get')
    fill(s)
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    loading.value = false
  }
}

function toggleFormat(key: string) {
  if (form.allowedFormats.includes(key)) {
    form.allowedFormats = form.allowedFormats.filter((f) => f !== key)
  } else {
    form.allowedFormats = [...form.allowedFormats, key]
  }
}

async function save() {
  if (saving.value) return
  saving.value = true
  try {
    const formats = [...form.allowedFormats]
    if (formats.includes('heic')) formats.push('heif')
    const patch: Record<string, any> = {
      publicUpload: form.publicUpload,
      uploadClosedMessage: form.uploadClosedMessage,
      maxSizeMB: Number(form.maxSizeMB),
      maxFiles: Number(form.maxFiles),
      maxConcurrency: Number(form.maxConcurrency),
      ipPerMinute: Number(form.ipPerMinute),
      ipDailyMB: Number(form.ipDailyMB),
      siteDailyMB: Number(form.siteDailyMB),
      maxPixelsMP: Number(form.maxPixelsMP),
      minFreeMB: Number(form.minFreeMB),
      allowedFormats: formats,
      autoCompress: form.autoCompress,
      compressQuality: Number(form.compressQuality),
      autoWebP: form.autoWebP,
      maxWidth: Number(form.maxWidth),
      heicConvert: form.heicConvert,
    }
    const s = await api<Settings>('settings/save', { body: patch })
    fill(s)
    props.notify('上传设置已保存')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>上传设置</h2>
        <p>所有限制均在服务器端实际执行，修改后立即生效并持久化保存。</p>
      </div>
      <button class="btn" type="button" :disabled="loading" @click="load"><RefreshCw :size="16" />重新读取</button>
    </div>

    <div v-if="loading" class="empty-state"><Loader2 class="spin" :size="26" /><p>正在读取设置…</p></div>
    <form v-else class="settings-form" @submit.prevent="save">
      <div class="panel settings-card">
        <h3>公开上传</h3>
        <label class="switch-row">
          <div>
            <b>允许公开上传</b>
            <span>关闭后普通访客无法上传，前台显示自定义关闭提示；管理员登录后仍可上传。</span>
          </div>
          <input v-model="form.publicUpload" class="switch" type="checkbox" />
        </label>
        <label class="field-label" for="closed-msg">关闭时的前台提示</label>
        <textarea id="closed-msg" v-model="form.uploadClosedMessage" class="input" rows="2" maxlength="200"></textarea>
      </div>

      <div class="panel settings-card">
        <h3>匿名上传安全限制</h3>
        <div class="form-grid">
          <label class="form-field">
            <span>单张图片大小（MiB）</span>
            <input v-model.number="form.maxSizeMB" class="input" type="number" min="1" max="200" required />
            <small>默认 20 MiB</small>
          </label>
          <label class="form-field">
            <span>单次上传数量（张）</span>
            <input v-model.number="form.maxFiles" class="input" type="number" min="1" max="100" required />
            <small>默认 30 张</small>
          </label>
          <label class="form-field">
            <span>上传并发数量</span>
            <input v-model.number="form.maxConcurrency" class="input" type="number" min="1" max="20" required />
            <small>默认 3 个并发任务</small>
          </label>
          <label class="form-field">
            <span>每个 IP 每分钟上传数量</span>
            <input v-model.number="form.ipPerMinute" class="input" type="number" min="1" max="1000" required />
            <small>默认 10 张 / 分钟</small>
          </label>
          <label class="form-field">
            <span>每个 IP 每日上传容量（MiB）</span>
            <input v-model.number="form.ipDailyMB" class="input" type="number" min="1" max="102400" required />
            <small>默认 200 MiB</small>
          </label>
          <label class="form-field">
            <span>全站每日匿名上传容量（MiB）</span>
            <input v-model.number="form.siteDailyMB" class="input" type="number" min="1" max="1048576" required />
            <small>默认 1024 MiB（1 GiB）</small>
          </label>
          <label class="form-field">
            <span>最大图片像素（百万）</span>
            <input v-model.number="form.maxPixelsMP" class="input" type="number" min="1" max="200" required />
            <small>默认 24（2400 万像素）</small>
          </label>
          <label class="form-field">
            <span>最低剩余磁盘空间（MiB）</span>
            <input v-model.number="form.minFreeMB" class="input" type="number" min="0" max="1048576" required />
            <small>默认 1024 MiB，不足时拒绝上传</small>
          </label>
        </div>
      </div>

      <div class="panel settings-card">
        <h3>支持的图片格式</h3>
        <p class="muted">后端会按文件真实内容校验格式，拒绝伪装文件；SVG 始终禁止上传。</p>
        <div class="format-grid">
          <button
            v-for="f in formatOptions"
            :key="f.key"
            type="button"
            class="format-chip"
            :class="{ active: form.allowedFormats.includes(f.key) }"
            @click="toggleFormat(f.key)"
          >
            {{ f.label }}
          </button>
          <span class="format-chip disabled" title="SVG 可能包含脚本，默认禁止上传">SVG · 禁止</span>
        </div>
        <div class="hint-line">
          <Info :size="15" />
          <span>HEIC / HEIF 与 AVIF 需要服务器端 libvips 解码并转换为 JPG / PNG 后清除元数据；转换关闭时会被明确拒绝。</span>
        </div>
      </div>

      <div class="panel settings-card">
        <h3>图片优化与格式转换</h3>
        <div class="hint-line good">
          <ShieldCheck :size="16" />
          <span>隐私元数据清除为强制开启项，始终在服务器端执行，与压缩、转换相互独立。</span>
        </div>
        <label class="switch-row">
          <div>
            <b>自动压缩</b>
            <span>在清除元数据后按指定质量重新编码；仅在结果更小时采用，默认关闭以保留原始画质。</span>
          </div>
          <input v-model="form.autoCompress" class="switch" type="checkbox" />
        </label>
        <label class="form-field compact">
          <span>压缩质量：{{ form.compressQuality }}%</span>
          <input v-model.number="form.compressQuality" type="range" min="1" max="100" step="1" />
          <small>默认 85%</small>
        </label>
        <label class="switch-row">
          <div>
            <b>自动转换 WebP</b>
            <span>JPG / 静态 PNG 转换为 WebP（保留透明），仅在文件更小时采用；GIF 动画不会被破坏。</span>
          </div>
          <input v-model="form.autoWebP" class="switch" type="checkbox" />
        </label>
        <label class="form-field compact">
          <span>最大图片宽度（像素，0 为不限制）</span>
          <input v-model.number="form.maxWidth" class="input narrow" type="number" min="0" max="20000" />
          <small>仅缩小静态图片，默认 0 不限制；GIF 动画保持原尺寸。</small>
        </label>
        <label class="switch-row">
          <div>
            <b>HEIC / HEIF / AVIF 转换</b>
            <span>转换为兼容的 JPG / PNG 并自动修正方向，随后再次清除元数据；默认开启。</span>
          </div>
          <input v-model="form.heicConvert" class="switch" type="checkbox" />
        </label>
      </div>

      <div class="form-footer">
        <button class="btn primary" type="submit" :disabled="saving">
          <Loader2 v-if="saving" class="spin" :size="16" /><Save v-else :size="16" />
          {{ saving ? '正在保存…' : '保存上传设置' }}
        </button>
      </div>
    </form>
  </section>
</template>
