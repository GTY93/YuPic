<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import {
  Upload,
  Copy,
  X,
  RefreshCw,
  CheckCircle2,
  AlertCircle,
  Loader2,
  ShieldCheck,
  Ban,
  Trash2,
  Link as LinkIcon,
  Images,
} from 'lucide-vue-next'
import {
  api,
  allowedExts,
  copyText,
  fileExt,
  formatBytes,
  formatLink,
  formatSpeed,
  kindLabel,
  loadFormat,
  saveFormat,
  LINK_FORMATS,
  type SiteConfig,
  type Session,
  type UploadResult,
} from '../lib/api'

type Status = 'queued' | 'uploading' | 'processing' | 'success' | 'error' | 'canceled'

interface QueueItem {
  uid: string
  file: File
  preview: string
  name: string
  size: number
  loaded: number
  percent: number
  speed: number
  status: Status
  error?: string
  result?: UploadResult
  batch: number
  startedAt: number
  lastTime: number
  lastLoaded: number
}

const props = defineProps<{
  site: SiteConfig
  session: Session
  notify: (msg: string, type?: 'ok' | 'err') => void
}>()

const items = ref<QueueItem[]>([])
const results = ref<UploadResult[]>([])
const dragging = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)
const format = ref(loadFormat())
const xhrs = new Map<string, XMLHttpRequest>()
let uidSeq = 0

const canUpload = computed(() => props.session.admin || props.site.publicUpload)
const acceptStr = computed(() => {
  const exts = allowedExts(props.site.allowedFormats)
  const mimes: Record<string, string> = {
    jpg: 'image/jpeg',
    jpeg: 'image/jpeg',
    png: 'image/png',
    gif: 'image/gif',
    webp: 'image/webp',
    heic: 'image/heic',
    heif: 'image/heif',
    avif: 'image/avif',
  }
  return [...new Set([...exts.map((e) => '.' + e), ...exts.map((e) => mimes[e]).filter(Boolean)])].join(',')
})

const counts = computed(() => {
  const c = { queued: 0, uploading: 0, processing: 0, success: 0, error: 0, canceled: 0 }
  for (const it of items.value) c[it.status]++
  return c
})

const overall = computed(() => {
  let total = 0
  let done = 0
  for (const it of items.value) {
    total += it.size
    if (it.status === 'uploading') done += it.loaded
    else if (it.status === 'queued') done += 0
    else done += it.size
  }
  const percent = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : 0
  const active = counts.value.queued + counts.value.uploading + counts.value.processing
  let label = ''
  if (counts.value.processing > 0 && counts.value.uploading === 0 && counts.value.queued === 0) {
    label = '正在处理图片'
  } else if (active > 0) {
    label = counts.value.uploading > 0 ? '正在上传' : '等待上传'
  } else if (counts.value.error > 0) {
    label = '上传完成，部分图片失败'
  } else if (counts.value.success > 0 && counts.value.success === items.value.length) {
    label = '全部上传成功'
  } else {
    label = '上传已结束'
  }
  return { percent, label, active }
})

const hasCancelable = computed(() => counts.value.queued + counts.value.uploading + counts.value.processing > 0)
const hasFinished = computed(() => counts.value.success + counts.value.error + counts.value.canceled > 0)

function pick() {
  if (!canUpload.value) return
  fileInput.value?.click()
}

function onPick(e: Event) {
  const input = e.target as HTMLInputElement
  const files = input.files ? [...input.files] : []
  input.value = ''
  enqueue(files)
}

function statusLabel(s: Status): string {
  switch (s) {
    case 'queued':
      return '等待上传'
    case 'uploading':
      return '正在上传'
    case 'processing':
      return '正在处理图片'
    case 'success':
      return '上传成功'
    case 'error':
      return '上传失败'
    case 'canceled':
      return '已取消'
  }
}

function enqueue(rawFiles: File[]) {
  if (!canUpload.value || !rawFiles.length) return
  const files: File[] = []
  for (const f of rawFiles) {
    const ext = fileExt(f.name)
    if (f.type === 'image/svg+xml' || ext === 'svg') {
      props.notify(`SVG 默认禁止上传：${f.name}`, 'err')
      continue
    }
    files.push(f)
  }
  if (!files.length) return
  let limited = files
  if (limited.length > props.site.maxFiles) {
    limited = limited.slice(0, props.site.maxFiles)
    props.notify(`单次最多上传 ${props.site.maxFiles} 张，已保留前 ${props.site.maxFiles} 张`, 'err')
  }
  const exts = allowedExts(props.site.allowedFormats)
  const batchN = limited.length
  let firstError = ''
  for (const f of limited) {
    const ext = fileExt(f.name)
    const looksImage = f.type.startsWith('image/') || ['jpg', 'jpeg', 'png', 'gif', 'webp', 'heic', 'heif', 'avif'].includes(ext)
    let err = ''
    if (!looksImage) err = '不是支持的图片文件'
    else if (ext && !exts.includes(ext)) err = '该图片格式未启用或不受支持'
    else if (f.size > props.site.maxSizeBytes) err = `超过 ${props.site.maxSizeMB} MB 限制`
    else if (f.size === 0) err = '文件为空'
    const item: QueueItem = {
      uid: `u${Date.now()}_${uidSeq++}`,
      file: f,
      preview: URL.createObjectURL(f),
      name: f.name || 'image',
      size: f.size,
      loaded: 0,
      percent: 0,
      speed: 0,
      status: err ? 'error' : 'queued',
      error: err || undefined,
      batch: batchN,
      startedAt: 0,
      lastTime: 0,
      lastLoaded: 0,
    }
    items.value.push(item)
    if (err && !firstError) firstError = `${f.name}：${err}`
  }
  if (firstError) props.notify(firstError, 'err')
  nextTick(pump)
}

const concurrency = computed(() =>
  Math.max(1, props.site.uploadConcurrency || props.site.maxConcurrency || 3),
)

function activeCount(): number {
  return items.value.filter((i) => i.status === 'uploading' || i.status === 'processing').length
}

function pump() {
  while (activeCount() < concurrency.value) {
    const next = items.value.find((i) => i.status === 'queued')
    if (!next) break
    start(next)
  }
}

function updateSpeed(it: QueueItem, loaded: number) {
  const now = performance.now()
  const dt = (now - it.lastTime) / 1000
  if (dt >= 0.12) {
    const inst = Math.max(0, (loaded - it.lastLoaded) / dt)
    it.speed = it.speed > 0 ? it.speed * 0.6 + inst * 0.4 : inst
    it.lastTime = now
    it.lastLoaded = loaded
  }
}

function start(it: QueueItem) {
  if (it.status !== 'queued') return
  it.status = 'uploading'
  it.loaded = 0
  it.percent = 0
  it.speed = 0
  it.error = undefined
  it.startedAt = performance.now()
  it.lastTime = it.startedAt
  it.lastLoaded = 0

  const xhr = new XMLHttpRequest()
  xhrs.set(it.uid, xhr)
  xhr.open('POST', '/api/upload')
  xhr.setRequestHeader('X-YuPic', '1')
  xhr.setRequestHeader('X-YuPic-Batch', String(Math.min(it.batch || 1, props.site.maxFiles)))
  xhr.timeout = 180000

  xhr.upload.onprogress = (e) => {
    if (it.status !== 'uploading') return
    if (e.lengthComputable && e.total > 0) {
      it.loaded = Math.min(e.loaded, it.size)
      it.percent = Math.min(100, Math.round((e.loaded / e.total) * 100))
      if (e.loaded >= e.total) {
        it.loaded = it.size
        it.percent = 100
      }
      updateSpeed(it, it.loaded)
    }
  }
  xhr.upload.onload = () => {
    if (it.status !== 'uploading') return
    it.loaded = it.size
    it.percent = 100
    it.speed = 0
    it.status = 'processing'
  }
  xhr.onload = () => {
    xhrs.delete(it.uid)
    if (it.status === 'canceled') return
    let data: any = null
    try {
      data = JSON.parse(xhr.responseText || '{}')
    } catch {
      data = null
    }
    if (xhr.status >= 200 && xhr.status < 300 && data && data.ok) {
      it.status = 'success'
      it.percent = 100
      it.loaded = it.size
      it.speed = 0
      it.result = data as UploadResult
      results.value.unshift(data as UploadResult)
    } else {
      it.status = 'error'
      it.speed = 0
      it.error = data?.error || defaultError(xhr.status)
    }
    pump()
  }
  xhr.onerror = () => {
    xhrs.delete(it.uid)
    if (it.status === 'canceled') return
    it.status = 'error'
    it.speed = 0
    it.error = '网络连接失败，请检查网络后重试'
    pump()
  }
  xhr.ontimeout = () => {
    xhrs.delete(it.uid)
    if (it.status === 'canceled') return
    it.status = 'error'
    it.speed = 0
    it.error = '上传超时，请重试'
    pump()
  }
  xhr.onabort = () => {
    xhrs.delete(it.uid)
    if (it.status !== 'canceled') {
      it.status = 'canceled'
      it.speed = 0
    }
    pump()
  }

  const form = new FormData()
  form.append('image', it.file, it.name)
  try {
    xhr.send(form)
  } catch {
    xhrs.delete(it.uid)
    it.status = 'error'
    it.error = '无法发起上传，请重试'
    pump()
  }
}

function defaultError(status: number): string {
  const map: Record<number, string> = {
    400: '上传请求有误',
    403: '公开上传已关闭或没有权限',
    404: '接口不存在',
    413: '图片超过大小或像素限制',
    415: '图片格式不支持或文件损坏',
    422: '图片处理失败',
    429: '上传过于频繁或容量已达上限，请稍后重试',
    500: '服务器处理失败',
    502: '存储服务暂时不可用',
    507: '服务器磁盘空间不足',
  }
  return map[status] || `上传失败（${status}）`
}

function cancel(it: QueueItem) {
  if (it.status === 'queued') {
    it.status = 'canceled'
    it.speed = 0
    pump()
    return
  }
  if (it.status === 'uploading' || it.status === 'processing') {
    it.status = 'canceled'
    it.speed = 0
    const xhr = xhrs.get(it.uid)
    if (xhr) {
      xhr.abort()
      xhrs.delete(it.uid)
    }
    pump()
  }
}

function cancelAll() {
  for (const it of items.value) {
    if (it.status === 'queued') {
      it.status = 'canceled'
    } else if (it.status === 'uploading' || it.status === 'processing') {
      it.status = 'canceled'
      it.speed = 0
      const xhr = xhrs.get(it.uid)
      if (xhr) {
        xhr.abort()
        xhrs.delete(it.uid)
      }
    }
  }
}

function retry(it: QueueItem) {
  if (it.status !== 'error' && it.status !== 'canceled') return
  it.status = 'queued'
  it.loaded = 0
  it.percent = 0
  it.speed = 0
  it.error = undefined
  pump()
}

function removeItem(it: QueueItem) {
  if (it.status === 'uploading' || it.status === 'processing' || it.status === 'queued') return
  URL.revokeObjectURL(it.preview)
  items.value = items.value.filter((x) => x.uid !== it.uid)
}

function clearFinished() {
  for (const it of items.value) {
    if (it.status === 'success' || it.status === 'error' || it.status === 'canceled') {
      URL.revokeObjectURL(it.preview)
    }
  }
  items.value = items.value.filter((i) => i.status === 'queued' || i.status === 'uploading' || i.status === 'processing')
}

function onFormatChange() {
  saveFormat(format.value)
}

async function copyResults(list: UploadResult[]) {
  if (!list.length) return
  const text = list.map((r) => formatLink(r, format.value)).join('\n')
  const ok = await copyText(text)
  if (ok) props.notify(`已复制 ${list.length} 条链接`)
  else props.notify('复制失败，请手动选择链接复制', 'err')
}

function onDocDragOver(e: DragEvent) {
  if (!canUpload.value) return
  if (e.dataTransfer && [...e.dataTransfer.types].includes('Files')) {
    e.preventDefault()
    dragging.value = true
  }
}
function onDocDragLeave(e: DragEvent) {
  if (e.relatedTarget === null) dragging.value = false
}
function onDocDrop(e: DragEvent) {
  e.preventDefault()
  dragging.value = false
  if (!canUpload.value) return
  if (e.dataTransfer?.files?.length) enqueue([...e.dataTransfer.files])
}
function onPaste(e: ClipboardEvent) {
  if (!canUpload.value) return
  const files = e.clipboardData?.files
  if (files && files.length) {
    e.preventDefault()
    enqueue([...files])
  }
}

onMounted(() => {
  document.addEventListener('dragover', onDocDragOver)
  document.addEventListener('dragleave', onDocDragLeave)
  document.addEventListener('drop', onDocDrop)
  document.addEventListener('paste', onPaste)
})

onBeforeUnmount(() => {
  document.removeEventListener('dragover', onDocDragOver)
  document.removeEventListener('dragleave', onDocDragLeave)
  document.removeEventListener('drop', onDocDrop)
  document.removeEventListener('paste', onPaste)
  for (const xhr of xhrs.values()) xhr.abort()
  xhrs.clear()
  for (const it of items.value) URL.revokeObjectURL(it.preview)
})
</script>

<template>
  <main class="front-main">
    <section
      v-if="canUpload"
      class="hero-card"
      :class="{ dragging }"
      role="button"
      tabindex="0"
      aria-label="选择图片上传"
      @click="pick"
      @keydown.enter.prevent="pick"
      @keydown.space.prevent="pick"
    >
      <div class="hero-glow" aria-hidden="true"></div>
      <img class="hero-art" src="/art.svg" alt="" />
      <h1>上传图片</h1>
      <p class="hero-sub">点击选择、拖放图片，或粘贴剪贴板中的截图</p>
      <button class="primary upload-btn" type="button" :disabled="!canUpload" @click.stop="pick">
        <Upload :size="19" />
        <span>选择图片</span>
      </button>
      <div class="hero-hint">
        支持 JPG · PNG · GIF · WebP · HEIC · AVIF　单张 ≤ {{ site.maxSizeMB }} MB · 单次最多 {{ site.maxFiles }} 张
      </div>
      <div v-if="dragging" class="drop-overlay">
        <Upload :size="34" />
        <b>松开鼠标即可上传</b>
      </div>
    </section>

    <section v-else class="closed-card panel">
      <div class="closed-icon"><Ban :size="30" /></div>
      <h2>公开上传已关闭</h2>
      <p>{{ site.uploadClosedMessage }}</p>
      <a class="btn" href="#/admin">管理员登录</a>
    </section>

    <input
      ref="fileInput"
      class="visually-hidden"
      type="file"
      multiple
      :accept="acceptStr"
      @change="onPick"
    />

    <div class="privacy-note">
      <ShieldCheck :size="20" />
      <div>
        <b>上传图片将自动清除拍摄位置及隐私元数据，请勿上传包含敏感内容的图片。</b>
        <span>元数据清除无法消除图片画面本身包含的隐私信息。</span>
      </div>
    </div>

    <section v-if="items.length" class="queue panel">
      <div class="queue-head">
        <div class="queue-title">
          <Images :size="19" />
          <h2>上传队列</h2>
          <span class="queue-count">{{ counts.success }} / {{ items.length }} 已完成</span>
        </div>
        <div class="queue-actions">
          <button v-if="hasCancelable" class="btn small" type="button" @click="cancelAll">
            <X :size="15" />取消全部
          </button>
          <button v-if="hasFinished" class="btn small" type="button" @click="clearFinished">
            <Trash2 :size="15" />清除已结束
          </button>
        </div>
      </div>

      <div class="overall">
        <div class="overall-row">
          <span class="overall-label">
            <Loader2 v-if="overall.active > 0" class="spin" :size="15" />
            {{ overall.label }}
          </span>
          <b class="overall-pct">{{ overall.percent }}%</b>
        </div>
        <div class="progress-track overall-track">
          <div
            class="progress-fill"
            :class="{ processing: counts.processing > 0, complete: overall.percent === 100 && overall.active === 0 }"
            :style="{ width: overall.percent + '%' }"
          ></div>
        </div>
      </div>

      <ul class="queue-list">
        <li v-for="it in items" :key="it.uid" class="queue-item" :class="'is-' + it.status">
          <div class="q-thumb">
            <img :src="it.preview" :alt="it.name" loading="lazy" />
            <span v-if="it.status === 'success'" class="thumb-badge ok"><CheckCircle2 :size="14" /></span>
            <span v-else-if="it.status === 'error'" class="thumb-badge err"><AlertCircle :size="14" /></span>
          </div>
          <div class="q-body">
            <div class="q-top">
              <b class="q-name" :title="it.name">{{ it.name }}</b>
              <span class="status-pill" :class="'is-' + it.status">
                <Loader2 v-if="it.status === 'uploading' || it.status === 'processing'" class="spin" :size="12" />
                <CheckCircle2 v-else-if="it.status === 'success'" :size="12" />
                <AlertCircle v-else-if="it.status === 'error'" :size="12" />
                <X v-else-if="it.status === 'canceled'" :size="12" />
                {{ statusLabel(it.status) }}
              </span>
            </div>
            <div class="q-meta">
              <span>{{ formatBytes(it.size) }}</span>
              <span class="dot">·</span>
              <span>{{ formatBytes(it.status === 'success' || it.status === 'processing' ? it.size : it.loaded) }} / {{ formatBytes(it.size) }}</span>
              <template v-if="it.status === 'uploading'">
                <span class="dot">·</span>
                <span class="speed">{{ formatSpeed(it.speed) }}</span>
              </template>
              <template v-if="it.status === 'processing'">
                <span class="dot">·</span>
                <span class="processing-text">服务器正在清除元数据并保存…</span>
              </template>
            </div>
            <div class="q-progress">
              <div class="progress-track">
                <div
                  class="progress-fill"
                  :class="{ processing: it.status === 'processing', complete: it.status === 'success', error: it.status === 'error', canceled: it.status === 'canceled' }"
                  :style="{ width: (it.status === 'success' || it.status === 'processing' ? 100 : it.percent) + '%' }"
                ></div>
              </div>
              <span class="q-pct">
                {{ it.status === 'processing' ? '处理中' : it.status === 'success' ? '100%' : it.status === 'canceled' ? '已取消' : it.percent + '%' }}
              </span>
            </div>
            <div v-if="it.error" class="q-error"><AlertCircle :size="14" />{{ it.error }}</div>
          </div>
          <div class="q-actions">
            <button
              v-if="it.status === 'queued' || it.status === 'uploading' || it.status === 'processing'"
              class="icon-btn small"
              type="button"
              title="取消上传"
              aria-label="取消上传"
              @click="cancel(it)"
            >
              <X :size="16" />
            </button>
            <button
              v-if="it.status === 'error' || it.status === 'canceled'"
              class="icon-btn small"
              type="button"
              title="重试上传"
              aria-label="重试上传"
              @click="retry(it)"
            >
              <RefreshCw :size="16" />
            </button>
            <button
              v-if="it.status === 'success' || it.status === 'error' || it.status === 'canceled'"
              class="icon-btn small muted"
              type="button"
              title="从列表移除"
              aria-label="从列表移除"
              @click="removeItem(it)"
            >
              <Trash2 :size="15" />
            </button>
          </div>
        </li>
      </ul>
    </section>

    <section v-if="results.length" class="results panel">
      <div class="results-head">
        <div class="queue-title">
          <LinkIcon :size="19" />
          <h2>上传结果</h2>
          <span class="queue-count">{{ results.length }} 张</span>
        </div>
        <div class="results-tools">
          <select v-model="format" class="select small" aria-label="链接格式" @change="onFormatChange">
            <option v-for="f in LINK_FORMATS" :key="f" :value="f">{{ f }}</option>
          </select>
          <button class="btn small primary-soft" type="button" @click="copyResults(results)">
            <Copy :size="15" />复制全部
          </button>
          <button class="btn small" type="button" @click="results = []">清空结果</button>
        </div>
      </div>
      <ul class="result-list">
        <li v-for="r in results" :key="r.id" class="result-item">
          <img :src="r.thumbUrl || r.url" :alt="r.name" loading="lazy" />
          <div class="result-info">
            <b :title="r.name">{{ r.name }}</b>
            <span>{{ kindLabel(r.kind) }} · {{ r.width }}×{{ r.height }} · {{ formatBytes(r.size) }}</span>
            <code :title="r.url">{{ formatLink(r, format) }}</code>
          </div>
          <button class="btn small" type="button" @click="copyResults([r])">
            <Copy :size="15" />复制链接
          </button>
        </li>
      </ul>
    </section>

    <footer class="site-footer">{{ site.footerText }}</footer>
  </main>
</template>
