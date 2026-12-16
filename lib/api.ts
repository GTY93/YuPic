export interface SiteConfig {
  ok: boolean
  version: string
  siteName: string
  siteSubtitle: string
  siteLogo: string
  siteIcon: string
  footerText: string
  defaultTheme: 'system' | 'light' | 'dark'
  publicUpload: boolean
  uploadClosedMessage: string
  maxSizeMB: number
  maxSizeBytes: number
  maxFiles: number
  maxConcurrency: number
  /** Effective client concurrency (anonymous requests get a lower cap). */
  uploadConcurrency?: number
  allowedFormats: string[]
  maxPixelsMP: number
}

export interface Session {
  ok: boolean
  admin: boolean
  username?: string
  publicUpload: boolean
}

export interface Pic {
  id: string
  name: string
  kind: string
  mime: string
  size: number
  width: number
  height: number
  stamp: number
  createdAt: number
  updatedAt: number
  sha256: string
  storage: 'local' | 'r2'
  metadataStatus: string
  url: string
  thumbUrl: string
}

export interface UploadResult {
  id: string
  name: string
  url: string
  thumbUrl?: string
  size: number
  width: number
  height: number
  kind: string
  mime: string
  createdAt: number
  updatedAt?: number
}

export interface Settings {
  ok: boolean
  version: string
  siteName: string
  siteSubtitle: string
  siteLogo: string
  siteIcon: string
  footerText: string
  defaultTheme: 'system' | 'light' | 'dark'
  publicUpload: boolean
  uploadClosedMessage: string
  maxSizeMB: number
  maxFiles: number
  maxConcurrency: number
  ipPerMinute: number
  ipDailyMB: number
  siteDailyMB: number
  maxPixelsMP: number
  minFreeMB: number
  allowedFormats: string[]
  autoCompress: boolean
  compressQuality: number
  autoWebP: boolean
  maxWidth: number
  heicConvert: boolean
  sessionHours: number
  rememberDays: number
  defaultStorage: 'local' | 'r2'
  r2AccountId: string
  r2AccessKeyId: string
  r2SecretKeySet: boolean
  r2Bucket: string
  r2Endpoint: string
  r2PublicDomain: string
  r2Prefix: string
  backupEnabled: boolean
  backupIntervalHours: number
  backupKeep: number
}

export interface TokenItem {
  id: string
  name: string
  prefix: string
  createdAt: number
  expiresAt: number
  lastUsedAt: number
  disabled: boolean
  lastIp: string
}

export interface BackupItem {
  name: string
  size: number
  createdAt: number
  type: string
}

const statusMessages: Record<number, string> = {
  400: '请求参数有误',
  401: '登录已过期，请重新登录',
  403: '没有权限执行此操作',
  404: '请求的资源不存在',
  405: '请求方式不支持',
  413: '文件超过大小限制',
  415: '图片格式不支持或文件损坏',
  422: '图片处理失败',
  429: '操作过于频繁，请稍后再试',
  500: '服务器内部错误',
  502: '存储服务暂时不可用',
  507: '服务器磁盘空间不足',
}

export class ApiError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

export async function api<T = any>(
  path: string,
  opts: { method?: string; body?: any; signal?: AbortSignal } = {},
): Promise<T> {
  const headers: Record<string, string> = { 'X-YuPic': '1' }
  let body: BodyInit | undefined
  if (opts.body instanceof FormData) {
    body = opts.body
  } else if (opts.body !== undefined && opts.body !== null) {
    headers['Content-Type'] = 'application/json'
    body = JSON.stringify(opts.body)
  }
  let resp: Response
  try {
    resp = await fetch('/api/' + path, {
      method: opts.method || 'POST',
      headers,
      body,
      credentials: 'same-origin',
      signal: opts.signal,
    })
  } catch (e: any) {
    if (e?.name === 'AbortError') throw e
    throw new ApiError('网络连接失败，请检查网络后重试', 0)
  }
  const ct = resp.headers.get('content-type') || ''
  let data: any = null
  if (ct.includes('application/json')) {
    data = await resp.json().catch(() => null)
  } else {
    data = await resp.text().catch(() => '')
  }
  if (!resp.ok) {
    const msg =
      (data && typeof data === 'object' && (data.error || data.message)) ||
      (typeof data === 'string' && data.trim() && data.length < 160 ? data.trim() : '') ||
      statusMessages[resp.status] ||
      `请求失败（${resp.status}）`
    throw new ApiError(msg, resp.status)
  }
  return data as T
}

export function errorMessage(e: any): string {
  if (e instanceof ApiError) return e.message
  if (e?.message) return e.message
  return '操作失败，请稍后重试'
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '0 B'
  if (n < 1024) return `${Math.round(n)} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`
}

export function formatSpeed(bps: number): string {
  if (!Number.isFinite(bps) || bps <= 0) return '0 B/s'
  return formatBytes(bps) + '/s'
}

export function formatDate(ms: number): string {
  if (!ms) return '—'
  const d = new Date(ms)
  const p = (x: number) => String(x).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

export function kindLabel(kind: string): string {
  switch (kind) {
    case 'jpeg':
      return 'JPG'
    case 'png':
      return 'PNG'
    case 'gif':
      return 'GIF'
    case 'webp':
      return 'WebP'
    default:
      return kind.toUpperCase()
  }
}

export function formatLink(pic: { id: string; url?: string }, fmt: string): string {
  const u = pic.url || `${location.origin}/i/${pic.id}`
  switch (fmt) {
    case 'Markdown':
      return `![](${u})`
    case 'HTML':
      return `<img src="${u}" alt="">`
    case 'BBCode':
      return `[img]${u}[/img]`
    default:
      return u
  }
}

export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    /* fall through */
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.style.position = 'fixed'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch {
    return false
  }
}

export function loadFormat(): string {
  return localStorage.getItem('yp_format') || 'URL'
}

export function saveFormat(f: string) {
  localStorage.setItem('yp_format', f)
}

export const LINK_FORMATS = ['URL', 'Markdown', 'HTML', 'BBCode']

export function allowedExts(allowed: string[]): string[] {
  const set = new Set<string>()
  for (const f of allowed) {
    if (f === 'jpg' || f === 'jpeg') {
      set.add('jpg')
      set.add('jpeg')
    } else if (f === 'heic' || f === 'heif') {
      set.add('heic')
      set.add('heif')
    } else {
      set.add(f)
    }
  }
  return [...set]
}

export function fileExt(name: string): string {
  const i = name.lastIndexOf('.')
  return i >= 0 ? name.slice(i + 1).toLowerCase() : ''
}

export function downloadBlob(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 30000)
}
