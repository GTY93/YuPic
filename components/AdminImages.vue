<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  Search,
  RefreshCw,
  LayoutGrid,
  List,
  Copy,
  Trash2,
  Maximize2,
  ShieldCheck,
  Download,
  X,
  ChevronLeft,
  ChevronRight,
  AlertTriangle,
  Loader2,
  DatabaseBackup,
  ImageOff,
  CheckSquare,
  Square,
  HardDrive,
  Cloud,
} from 'lucide-vue-next'
import {
  api,
  copyText,
  downloadBlob,
  errorMessage,
  formatBytes,
  formatDate,
  formatLink,
  kindLabel,
  loadFormat,
  saveFormat,
  LINK_FORMATS,
  type Pic,
} from '../lib/api'

const props = defineProps<{ notify: (msg: string, type?: 'ok' | 'err') => void }>()

const pics = ref<Pic[]>([])
const loading = ref(true)
const loadError = ref('')
const q = ref('')
const formatFilter = ref('all')
const sort = ref<'newest' | 'oldest' | 'largest' | 'smallest' | 'name'>('newest')
const viewMode = ref<'grid' | 'list'>(localStorage.getItem('yp_admin_view') === 'list' ? 'list' : 'grid')
const selected = ref<string[]>([])
const page = ref(1)
const pageSize = 60
const linkFormat = ref(loadFormat())
const focus = ref<Pic | null>(null)

const replaceInput = ref<HTMLInputElement | null>(null)
const replaceTarget = ref<Pic | null>(null)
const replaceBusy = ref(false)
const replacePercent = ref(0)
const replaceStage = ref('')

const showCleanup = ref(false)
const cleanupMode = ref<'pending' | 'selected' | 'all'>('pending')
const cleanupForce = ref(false)
const cleanupRunning = ref(false)
const cleanupProgress = ref({ done: 0, total: 0, current: '' })
const cleanupStats = ref<{ done: boolean; success: number; failed: number; skipped: number; saved: number; errors: string[] }>({
  done: false,
  success: 0,
  failed: 0,
  skipped: 0,
  saved: 0,
  errors: [],
})
const backupBusy = ref(false)

const pendingPics = computed(() => pics.value.filter((p) => p.metadataStatus !== 'clean' && p.metadataStatus !== 'cleaned'))

const filtered = computed(() => {
  const term = q.value.trim().toLowerCase()
  let arr = pics.value.filter((p) => {
    if (term && !p.name.toLowerCase().includes(term)) return false
    if (formatFilter.value !== 'all' && p.kind !== formatFilter.value) return false
    return true
  })
  arr = [...arr]
  switch (sort.value) {
    case 'oldest':
      arr.sort((a, b) => a.createdAt - b.createdAt)
      break
    case 'largest':
      arr.sort((a, b) => b.size - a.size)
      break
    case 'smallest':
      arr.sort((a, b) => a.size - b.size)
      break
    case 'name':
      arr.sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
      break
    default:
      arr.sort((a, b) => b.stamp - a.stamp)
  }
  return arr
})

const totalPages = computed(() => Math.max(1, Math.ceil(filtered.value.length / pageSize)))
const paged = computed(() => filtered.value.slice((page.value - 1) * pageSize, page.value * pageSize))
const pageAllSelected = computed(() => paged.value.length > 0 && paged.value.every((p) => selected.value.includes(p.id)))
const localCount = computed(() => pics.value.filter((p) => p.storage !== 'r2').length)
const r2Count = computed(() => pics.value.filter((p) => p.storage === 'r2').length)

watch([q, formatFilter, sort], () => {
  page.value = 1
})
watch(totalPages, (n) => {
  if (page.value > n) page.value = n
})

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const data = await api<{ items: Pic[] }>('list')
    pics.value = data.items || []
    const ids = new Set(pics.value.map((p) => p.id))
    selected.value = selected.value.filter((id) => ids.has(id))
  } catch (e) {
    loadError.value = errorMessage(e)
  } finally {
    loading.value = false
  }
}

function setView(v: 'grid' | 'list') {
  viewMode.value = v
  localStorage.setItem('yp_admin_view', v)
}

function setFormat(f: string) {
  linkFormat.value = f
  saveFormat(f)
}

function toggleAllPage() {
  if (pageAllSelected.value) {
    const ids = new Set(paged.value.map((p) => p.id))
    selected.value = selected.value.filter((id) => !ids.has(id))
  } else {
    const set = new Set(selected.value)
    for (const p of paged.value) set.add(p.id)
    selected.value = [...set]
  }
}

function toggleOne(id: string) {
  if (selected.value.includes(id)) selected.value = selected.value.filter((x) => x !== id)
  else selected.value = [...selected.value, id]
}

async function copyPics(list: Pic[]) {
  if (!list.length) return
  const text = list.map((p) => formatLink(p, linkFormat.value)).join('\n')
  const ok = await copyText(text)
  if (ok) props.notify(`已复制 ${list.length} 条链接`)
  else props.notify('复制失败，请手动复制', 'err')
}

async function deletePics(ids: string[]) {
  if (!ids.length) return
  if (!window.confirm(`永久删除 ${ids.length} 张图片？原外链将立即失效，且无法恢复。`)) return
  let ok = 0
  let firstErr = ''
  for (const id of ids) {
    try {
      await api('delete?id=' + encodeURIComponent(id))
      ok++
    } catch (e) {
      if (!firstErr) firstErr = errorMessage(e)
    }
  }
  if (firstErr) props.notify(`已删除 ${ok} 张，部分失败：${firstErr}`, 'err')
  else props.notify(`已删除 ${ok} 张图片`)
  selected.value = selected.value.filter((id) => !ids.includes(id))
  if (focus.value && ids.includes(focus.value.id)) focus.value = null
  await load()
}

function askReplace(p: Pic) {
  replaceTarget.value = p
  replaceInput.value?.click()
}

function onReplacePick(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file || !replaceTarget.value) return
  doReplace(replaceTarget.value, file)
}

function doReplace(p: Pic, file: File) {
  if (replaceBusy.value) return
  replaceBusy.value = true
  replacePercent.value = 0
  replaceStage.value = '正在上传…'
  const xhr = new XMLHttpRequest()
  xhr.open('POST', '/api/replace?id=' + encodeURIComponent(p.id))
  xhr.setRequestHeader('X-YuPic', '1')
  xhr.timeout = 180000
  xhr.upload.onprogress = (e) => {
    if (e.lengthComputable && e.total > 0) {
      replacePercent.value = Math.min(100, Math.round((e.loaded / e.total) * 100))
    }
  }
  xhr.upload.onload = () => {
    replacePercent.value = 100
    replaceStage.value = '正在处理图片并清除元数据…'
  }
  xhr.onload = async () => {
    replaceBusy.value = false
    let data: any = null
    try {
      data = JSON.parse(xhr.responseText || '{}')
    } catch {
      data = null
    }
    if (xhr.status >= 200 && xhr.status < 300 && data?.ok) {
      props.notify('图片已替换，原外链保持不变')
      replaceTarget.value = null
      focus.value = null
      await load()
    } else {
      props.notify(data?.error || `替换失败（${xhr.status}）`, 'err')
    }
  }
  xhr.onerror = () => {
    replaceBusy.value = false
    props.notify('替换失败：网络连接错误', 'err')
  }
  xhr.ontimeout = () => {
    replaceBusy.value = false
    props.notify('替换超时，请重试', 'err')
  }
  const form = new FormData()
  form.append('image', file, file.name)
  xhr.send(form)
}

function thumbError(e: Event, p: Pic) {
  const img = e.target as HTMLImageElement
  if (img && img.src !== p.url) img.src = p.url
}

function statusText(p: Pic): string {
  if (p.metadataStatus === 'clean' || p.metadataStatus === 'cleaned') return '已清理'
  if (p.metadataStatus === 'legacy') return '待清理'
  return p.metadataStatus || '未知'
}

async function cleanupSingle(p: Pic) {
  if (!window.confirm(`清理「${p.name}」的隐私元数据？清理后外链保持不变，建议先备份数据。`)) return
  try {
    const data = await api<{ ok: boolean; result: any }>('cleanup/one?id=' + encodeURIComponent(p.id) + '&force=1')
    const r = data.result
    if (r.skipped) props.notify('该图片已清理，无需重复处理')
    else props.notify(`已清理元数据，体积 ${formatBytes(r.before)} → ${formatBytes(r.after)}`)
    await load()
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  }
}

function openCleanup(mode: 'pending' | 'selected' | 'all' = 'pending') {
  if (mode === 'selected' && !selected.value.length) {
    props.notify('请先勾选需要清理的图片', 'err')
    return
  }
  cleanupMode.value = mode
  cleanupForce.value = false
  cleanupStats.value = { done: false, success: 0, failed: 0, skipped: 0, saved: 0, errors: [] }
  cleanupProgress.value = { done: 0, total: 0, current: '' }
  showCleanup.value = true
}

function cleanupIds(): string[] {
  if (cleanupMode.value === 'all') return pics.value.map((p) => p.id)
  if (cleanupMode.value === 'selected') return [...selected.value]
  return pendingPics.value.map((p) => p.id)
}

async function startCleanup() {
  if (cleanupRunning.value) return
  const ids = cleanupIds()
  if (!ids.length) {
    props.notify('没有需要清理的图片', 'err')
    return
  }
  const force = cleanupForce.value && cleanupMode.value !== 'pending'
  if (!window.confirm(`即将处理 ${ids.length} 张图片，处理过程不会改变外链。确认开始？`)) return
  cleanupRunning.value = true
  cleanupStats.value = { done: false, success: 0, failed: 0, skipped: 0, saved: 0, errors: [] }
  cleanupProgress.value = { done: 0, total: ids.length, current: '' }
  const nameMap = new Map(pics.value.map((p) => [p.id, p.name]))
  for (let i = 0; i < ids.length; i++) {
    const id = ids[i]
    cleanupProgress.value = { done: i, total: ids.length, current: nameMap.get(id) || id }
    try {
      const resp = await fetch(`/api/cleanup/one?id=${encodeURIComponent(id)}&force=${force ? 1 : 0}`, {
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
        if (r.skipped) cleanupStats.value.skipped++
        else {
          cleanupStats.value.success++
          cleanupStats.value.saved += r.saved || 0
        }
      } else {
        cleanupStats.value.failed++
        if (cleanupStats.value.errors.length < 30) {
          cleanupStats.value.errors.push(`${nameMap.get(id) || id}：${data?.error || data?.result?.error || `HTTP ${resp.status}`}`)
        }
      }
    } catch (e) {
      cleanupStats.value.failed++
      if (cleanupStats.value.errors.length < 30) {
        cleanupStats.value.errors.push(`${nameMap.get(id) || id}：${errorMessage(e)}`)
      }
    }
    cleanupProgress.value = { done: i + 1, total: ids.length, current: nameMap.get(id) || id }
  }
  cleanupRunning.value = false
  cleanupStats.value.done = true
  await load()
  props.notify(`清理完成：成功 ${cleanupStats.value.success}，跳过 ${cleanupStats.value.skipped}，失败 ${cleanupStats.value.failed}`)
}

async function backupNow() {
  if (backupBusy.value) return
  backupBusy.value = true
  try {
    const res = await api<{ ok: boolean; item: { name: string } }>('backup/create')
    const resp = await fetch('/api/backup/download?name=' + encodeURIComponent(res.item.name), { credentials: 'same-origin' })
    if (!resp.ok) throw new Error('下载备份失败')
    downloadBlob(await resp.blob(), res.item.name)
    props.notify('备份已创建并开始下载')
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    backupBusy.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>图片管理 <small>{{ pics.length }} 张</small></h2>
        <p>本地 {{ localCount }} 张 · R2 {{ r2Count }} 张 · 待清理元数据 {{ pendingPics.length }} 张</p>
      </div>
      <div class="head-actions">
        <button class="btn" type="button" :disabled="loading" @click="load">
          <RefreshCw :size="16" :class="{ spin: loading }" />刷新
        </button>
        <button class="btn primary-soft" type="button" @click="openCleanup('pending')">
          <ShieldCheck :size="16" />历史元数据清理
        </button>
      </div>
    </div>

    <div class="toolbar panel">
      <div class="search-box">
        <Search :size="17" />
        <input v-model="q" type="search" placeholder="搜索文件名…" aria-label="搜索文件名" />
      </div>
      <select v-model="formatFilter" class="select" aria-label="格式筛选">
        <option value="all">全部格式</option>
        <option value="jpeg">JPG</option>
        <option value="png">PNG</option>
        <option value="gif">GIF</option>
        <option value="webp">WebP</option>
      </select>
      <select v-model="sort" class="select" aria-label="排序方式">
        <option value="newest">最新上传</option>
        <option value="oldest">最早上传</option>
        <option value="largest">文件从大到小</option>
        <option value="smallest">文件从小到大</option>
        <option value="name">文件名 A-Z</option>
      </select>
      <select :value="linkFormat" class="select" aria-label="复制链接格式" @change="setFormat(($event.target as HTMLSelectElement).value)">
        <option v-for="f in LINK_FORMATS" :key="f" :value="f">链接格式：{{ f }}</option>
      </select>
      <div class="view-toggle" role="group" aria-label="视图切换">
        <button type="button" :class="{ active: viewMode === 'grid' }" title="网格视图" @click="setView('grid')">
          <LayoutGrid :size="17" />
        </button>
        <button type="button" :class="{ active: viewMode === 'list' }" title="列表视图" @click="setView('list')">
          <List :size="17" />
        </button>
      </div>
    </div>

    <div v-if="selected.length" class="selection-bar panel">
      <b>已选 {{ selected.length }} 张</b>
      <div class="row-actions">
        <button class="btn small" type="button" @click="copyPics(pics.filter((p) => selected.includes(p.id)))">
          <Copy :size="15" />复制所选
        </button>
        <button class="btn small" type="button" @click="openCleanup('selected')">
          <ShieldCheck :size="15" />清理所选
        </button>
        <button class="btn small danger" type="button" @click="deletePics([...selected])">
          <Trash2 :size="15" />删除 {{ selected.length }} 张
        </button>
        <button class="btn small" type="button" @click="selected = []">取消选择</button>
      </div>
    </div>

    <div v-if="loadError" class="empty-state error">
      <AlertTriangle :size="30" />
      <p>{{ loadError }}</p>
      <button class="btn" type="button" @click="load">重试</button>
    </div>
    <div v-else-if="loading && !pics.length" class="empty-state">
      <Loader2 class="spin" :size="28" />
      <p>正在加载图片…</p>
    </div>
    <div v-else-if="!pics.length" class="empty-state">
      <ImageOff :size="34" />
      <p>还没有上传图片</p>
      <a class="btn" href="#/">去前台上传</a>
    </div>
    <div v-else-if="!filtered.length" class="empty-state">
      <Search :size="30" />
      <p>没有找到符合条件的图片</p>
    </div>

    <template v-else>
      <div class="list-tools">
        <button class="btn small ghost" type="button" @click="toggleAllPage">
          <component :is="pageAllSelected ? CheckSquare : Square" :size="16" />
          {{ pageAllSelected ? '取消本页全选' : '全选本页' }}
        </button>
        <span>第 {{ page }} / {{ totalPages }} 页 · 共 {{ filtered.length }} 张</span>
      </div>

      <div v-if="viewMode === 'grid'" class="pic-grid">
        <article v-for="p in paged" :key="p.id" class="pic-card" :class="{ selected: selected.includes(p.id) }">
          <div class="pic-thumb" @click="focus = p">
            <img loading="lazy" :src="p.thumbUrl" :alt="p.name" @error="thumbError($event, p)" />
            <button class="pic-check" type="button" :aria-label="selected.includes(p.id) ? '取消选择' : '选择图片'" @click.stop="toggleOne(p.id)">
              <component :is="selected.includes(p.id) ? CheckSquare : Square" :size="19" />
            </button>
            <span v-if="p.storage === 'r2'" class="pic-badge r2"><Cloud :size="12" />R2</span>
            <span v-else class="pic-badge"><HardDrive :size="12" />本地</span>
            <span v-if="p.metadataStatus === 'legacy'" class="pic-badge warn">待清理</span>
          </div>
          <div class="pic-info">
            <b :title="p.name">{{ p.name }}</b>
            <span class="pic-meta">{{ kindLabel(p.kind) }} · {{ p.width }}×{{ p.height }} · {{ formatBytes(p.size) }}</span>
            <span class="pic-date">{{ formatDate(p.createdAt) }}</span>
          </div>
          <div class="pic-actions">
            <button class="icon-btn small" type="button" title="预览" @click="focus = p"><Maximize2 :size="16" /></button>
            <button class="icon-btn small" type="button" title="复制链接" @click="copyPics([p])"><Copy :size="16" /></button>
            <button class="icon-btn small" type="button" title="替换图片（外链不变）" @click="askReplace(p)"><RefreshCw :size="16" /></button>
            <button
              v-if="p.metadataStatus !== 'clean' && p.metadataStatus !== 'cleaned'"
              class="icon-btn small"
              type="button"
              title="清理元数据"
              @click="cleanupSingle(p)"
            >
              <ShieldCheck :size="16" />
            </button>
            <button class="icon-btn small danger" type="button" title="删除" @click="deletePics([p.id])"><Trash2 :size="16" /></button>
          </div>
        </article>
      </div>

      <div v-else class="pic-list panel">
        <div class="pic-row pic-row-head">
          <span></span><span>图片</span><span>格式 / 尺寸</span><span>大小</span><span>上传时间</span><span>状态</span><span>操作</span>
        </div>
        <div v-for="p in paged" :key="p.id" class="pic-row" :class="{ selected: selected.includes(p.id) }">
          <button class="check-btn" type="button" @click="toggleOne(p.id)">
            <component :is="selected.includes(p.id) ? CheckSquare : Square" :size="18" />
          </button>
          <div class="row-pic" @click="focus = p">
            <img loading="lazy" :src="p.thumbUrl" :alt="p.name" @error="thumbError($event, p)" />
            <b :title="p.name">{{ p.name }}</b>
          </div>
          <span>{{ kindLabel(p.kind) }} · {{ p.width }}×{{ p.height }}</span>
          <span>{{ formatBytes(p.size) }}</span>
          <span>{{ formatDate(p.createdAt) }}</span>
          <span>
            <span class="tag" :class="p.storage === 'r2' ? 'info' : ''">{{ p.storage === 'r2' ? 'R2' : '本地' }}</span>
            <span class="tag" :class="p.metadataStatus === 'legacy' ? 'warn' : 'ok'">{{ statusText(p) }}</span>
          </span>
          <div class="pic-actions">
            <button class="icon-btn small" type="button" title="预览" @click="focus = p"><Maximize2 :size="16" /></button>
            <button class="icon-btn small" type="button" title="复制链接" @click="copyPics([p])"><Copy :size="16" /></button>
            <button class="icon-btn small" type="button" title="替换图片" @click="askReplace(p)"><RefreshCw :size="16" /></button>
            <button
              v-if="p.metadataStatus !== 'clean' && p.metadataStatus !== 'cleaned'"
              class="icon-btn small"
              type="button"
              title="清理元数据"
              @click="cleanupSingle(p)"
            >
              <ShieldCheck :size="16" />
            </button>
            <button class="icon-btn small danger" type="button" title="删除" @click="deletePics([p.id])"><Trash2 :size="16" /></button>
          </div>
        </div>
      </div>

      <div v-if="totalPages > 1" class="pagination">
        <button class="btn small" type="button" :disabled="page <= 1" @click="page--"><ChevronLeft :size="16" />上一页</button>
        <span>第 {{ page }} / {{ totalPages }} 页</span>
        <button class="btn small" type="button" :disabled="page >= totalPages" @click="page++">下一页<ChevronRight :size="16" /></button>
      </div>
    </template>

    <input ref="replaceInput" class="visually-hidden" type="file" accept="image/*,.heic,.heif,.avif" @change="onReplacePick" />

    <!-- Preview modal -->
    <div v-if="focus" class="modal-backdrop" @click.self="focus = null">
      <div class="modal-card preview-modal">
        <button class="modal-close" type="button" aria-label="关闭预览" @click="focus = null"><X :size="20" /></button>
        <div class="preview-img-wrap">
          <img :src="focus.url" :alt="focus.name" />
        </div>
        <div class="preview-meta">
          <div>
            <h3>{{ focus.name }}</h3>
            <p>
              {{ kindLabel(focus.kind) }} · {{ focus.width }}×{{ focus.height }} · {{ formatBytes(focus.size) }} ·
              {{ formatDate(focus.createdAt) }} · {{ focus.storage === 'r2' ? 'Cloudflare R2' : '本地存储' }}
            </p>
            <code class="url-line">{{ formatLink(focus, linkFormat) }}</code>
          </div>
          <div class="preview-actions">
            <button class="btn small" type="button" @click="copyPics([focus])"><Copy :size="15" />复制链接</button>
            <a class="btn small" :href="focus.url" :download="focus.name" target="_blank" rel="noopener"><Download :size="15" />下载</a>
            <button class="btn small" type="button" @click="askReplace(focus)"><RefreshCw :size="15" />替换</button>
            <button class="btn small danger" type="button" @click="deletePics([focus.id])"><Trash2 :size="15" />删除</button>
          </div>
        </div>
      </div>
    </div>

    <!-- Replace progress -->
    <div v-if="replaceBusy" class="modal-backdrop">
      <div class="modal-card small-modal">
        <h3>正在替换图片</h3>
        <p class="muted">{{ replaceTarget?.name }}</p>
        <div class="progress-track modal-progress">
          <div class="progress-fill" :class="{ processing: replaceStage.includes('处理') }" :style="{ width: replacePercent + '%' }"></div>
        </div>
        <div class="modal-progress-row"><span>{{ replaceStage }}</span><b>{{ replacePercent }}%</b></div>
      </div>
    </div>

    <!-- Cleanup modal -->
    <div v-if="showCleanup" class="modal-backdrop" @click.self="!cleanupRunning && (showCleanup = false)">
      <div class="modal-card cleanup-modal">
        <button class="modal-close" type="button" :disabled="cleanupRunning" aria-label="关闭" @click="showCleanup = false"><X :size="20" /></button>
        <h3><ShieldCheck :size="20" />历史图片元数据清理</h3>
        <div class="warning-box">
          <AlertTriangle :size="18" />
          <div>
            <b>执行前请先备份数据。</b>
            <span>清理会在服务器端重新处理图片并移除 EXIF、GPS、XMP、IPTC 等隐私信息；原外链保持不变，失败的图片会保留原文件并列入失败报告。不会自动修改任何图片。</span>
          </div>
        </div>
        <div class="row-between">
          <span class="muted">当前共有 {{ pics.length }} 张图片，其中 {{ pendingPics.length }} 张待清理。</span>
          <button class="btn small" type="button" :disabled="backupBusy || cleanupRunning" @click="backupNow">
            <Loader2 v-if="backupBusy" class="spin" :size="15" /><DatabaseBackup v-else :size="15" />先备份数据
          </button>
        </div>

        <div class="radio-list" :class="{ disabled: cleanupRunning }">
          <label class="radio-row">
            <input v-model="cleanupMode" type="radio" value="pending" :disabled="cleanupRunning" />
            <div><b>仅待清理图片</b><span>已迁移的历史图片（{{ pendingPics.length }} 张）</span></div>
          </label>
          <label class="radio-row">
            <input v-model="cleanupMode" type="radio" value="selected" :disabled="cleanupRunning || !selected.length" />
            <div><b>已选图片</b><span>当前勾选 {{ selected.length }} 张</span></div>
          </label>
          <label class="radio-row">
            <input v-model="cleanupMode" type="radio" value="all" :disabled="cleanupRunning" />
            <div><b>全部图片</b><span>共 {{ pics.length }} 张，未勾选强制时已清理图片会跳过</span></div>
          </label>
        </div>
        <label v-if="cleanupMode !== 'pending'" class="check-row">
          <input v-model="cleanupForce" type="checkbox" :disabled="cleanupRunning" />
          <span>强制重新清理已清理过的图片（force）</span>
        </label>

        <div v-if="cleanupRunning || cleanupStats.done" class="cleanup-progress">
          <div class="progress-track">
            <div
              class="progress-fill"
              :class="{ processing: cleanupRunning }"
              :style="{ width: cleanupProgress.total ? Math.round((cleanupProgress.done / cleanupProgress.total) * 100) + '%' : '0%' }"
            ></div>
          </div>
          <div class="modal-progress-row">
            <span v-if="cleanupRunning">正在处理 {{ cleanupProgress.done + 1 }} / {{ cleanupProgress.total }}：{{ cleanupProgress.current }}</span>
            <span v-else>处理完成</span>
            <b>{{ cleanupProgress.total ? Math.round((cleanupProgress.done / cleanupProgress.total) * 100) : 0 }}%</b>
          </div>
          <div v-if="cleanupStats.done" class="cleanup-stats">
            <div class="stat ok"><b>{{ cleanupStats.success }}</b><span>清理成功</span></div>
            <div class="stat"><b>{{ cleanupStats.skipped }}</b><span>已跳过</span></div>
            <div class="stat err"><b>{{ cleanupStats.failed }}</b><span>失败</span></div>
            <div class="stat"><b>{{ formatBytes(cleanupStats.saved) }}</b><span>体积减少</span></div>
          </div>
          <ul v-if="cleanupStats.errors.length" class="error-list">
            <li v-for="(er, i) in cleanupStats.errors" :key="i">{{ er }}</li>
          </ul>
        </div>

        <div class="modal-actions">
          <button class="btn" type="button" :disabled="cleanupRunning" @click="showCleanup = false">关闭</button>
          <button class="btn primary" type="button" :disabled="cleanupRunning || !cleanupIds().length" @click="startCleanup">
            <Loader2 v-if="cleanupRunning" class="spin" :size="16" /><ShieldCheck v-else :size="16" />
            {{ cleanupRunning ? '正在清理…' : `开始清理（${cleanupIds().length} 张）` }}
          </button>
        </div>
      </div>
    </div>
  </section>
</template>
