<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import {
  KeyRound,
  Plus,
  Copy,
  Trash2,
  Power,
  Loader2,
  CheckCircle2,
  AlertTriangle,
  X,
  RefreshCw,
  BookOpen,
  Clock,
  ShieldCheck,
} from 'lucide-vue-next'
import { api, copyText, errorMessage, formatDate, type TokenItem } from '../lib/api'

const props = defineProps<{ notify: (msg: string, type?: 'ok' | 'err') => void }>()

const tokens = ref<TokenItem[]>([])
const loading = ref(true)
const creating = ref(false)
const form = reactive({ name: '', expiresDays: 365 })
const createdToken = ref<{ token: string; item: TokenItem } | null>(null)
const busyId = ref('')
const origin = location.origin

async function load() {
  loading.value = true
  try {
    const res = await api<{ items: TokenItem[] }>('tokens/list')
    tokens.value = res.items || []
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    loading.value = false
  }
}

async function create() {
  if (creating.value) return
  const name = form.name.trim()
  if (!name) {
    props.notify('请输入 Token 名称', 'err')
    return
  }
  creating.value = true
  try {
    const res = await api<{ ok: boolean; token: string; item: TokenItem }>('tokens/create', {
      body: { name, expiresDays: Number(form.expiresDays) || 0 },
    })
    createdToken.value = { token: res.token, item: res.item }
    form.name = ''
    await load()
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    creating.value = false
  }
}

async function copyToken() {
  if (!createdToken.value) return
  const ok = await copyText(createdToken.value.token)
  if (ok) props.notify('Token 已复制')
  else props.notify('复制失败，请手动选择复制', 'err')
}

async function toggle(t: TokenItem) {
  if (busyId.value) return
  busyId.value = t.id
  try {
    await api('tokens/toggle', { body: { id: t.id, disabled: !t.disabled } })
    props.notify(t.disabled ? 'Token 已启用' : 'Token 已禁用')
    await load()
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    busyId.value = ''
  }
}

async function remove(t: TokenItem) {
  if (!window.confirm(`删除 Token「${t.name}」？使用该 Token 的第三方客户端将立即无法上传，且无法恢复。`)) return
  busyId.value = t.id
  try {
    await api('tokens/delete', { body: { id: t.id } })
    props.notify('Token 已删除')
    await load()
  } catch (e) {
    props.notify(errorMessage(e), 'err')
  } finally {
    busyId.value = ''
  }
}

function tokenStatus(t: TokenItem): string {
  if (t.disabled) return '已禁用'
  if (t.expiresAt && t.expiresAt <= Date.now()) return '已过期'
  return '正常'
}

onMounted(load)
</script>

<template>
  <section class="admin-section">
    <div class="section-head">
      <div>
        <h2>API Token 与第三方上传</h2>
        <p>通过标准 RESTful 接口上传图片，兼容 PicGo、PicList、Obsidian、Typora、ShareX、Quicker 及 iOS 快捷指令。</p>
      </div>
      <button class="btn" type="button" :disabled="loading" @click="load"><RefreshCw :size="16" />刷新</button>
    </div>

    <div class="panel settings-card">
      <h3><KeyRound :size="19" />创建 API Token</h3>
      <form class="token-create" @submit.prevent="create">
        <label class="form-field grow">
          <span>Token 名称</span>
          <input v-model="form.name" class="input" maxlength="50" placeholder="例如：PicGo 笔记本 / Obsidian 仓库" required />
        </label>
        <label class="form-field">
          <span>有效期（天，0 为永久）</span>
          <input v-model.number="form.expiresDays" class="input narrow" type="number" min="0" max="3650" />
        </label>
        <button class="btn primary" type="submit" :disabled="creating">
          <Loader2 v-if="creating" class="spin" :size="16" /><Plus v-else :size="16" />创建 Token
        </button>
      </form>
      <div class="hint-line"><ShieldCheck :size="15" /><span>Token 默认仅拥有上传权限，不能读取、删除或修改图片。数据库只保存 Token 的 SHA-256 哈希，完整 Token 仅在创建时显示一次。</span></div>
    </div>

    <div class="panel settings-card">
      <h3>已创建的 Token</h3>
      <div v-if="loading" class="empty-state small"><Loader2 class="spin" :size="22" /><p>正在加载…</p></div>
      <div v-else-if="!tokens.length" class="muted empty-inline">尚未创建 Token。创建后可用于 PicGo、PicList、Obsidian 等客户端。</div>
      <div v-else class="token-list">
        <div v-for="t in tokens" :key="t.id" class="token-row">
          <div class="token-main">
            <span class="token-icon"><KeyRound :size="17" /></span>
            <div>
              <b>{{ t.name }}</b>
              <code>{{ t.prefix }}••••••••••••</code>
            </div>
          </div>
          <div class="token-meta">
            <span>创建：{{ formatDate(t.createdAt) }}</span>
            <span>有效期：{{ t.expiresAt ? formatDate(t.expiresAt) : '永久有效' }}</span>
            <span>最后使用：{{ t.lastUsedAt ? formatDate(t.lastUsedAt) : '从未使用' }}</span>
          </div>
          <span class="tag" :class="tokenStatus(t) === '正常' ? 'ok' : tokenStatus(t) === '已禁用' ? 'warn' : 'err'">{{ tokenStatus(t) }}</span>
          <div class="row-actions">
            <button class="btn small" type="button" :disabled="busyId === t.id" @click="toggle(t)">
              <Power :size="15" />{{ t.disabled ? '启用' : '禁用' }}
            </button>
            <button class="btn small danger" type="button" :disabled="busyId === t.id" @click="remove(t)"><Trash2 :size="15" /></button>
          </div>
        </div>
      </div>
    </div>

    <div class="panel settings-card">
      <h3><BookOpen :size="19" />第三方客户端配置说明</h3>
      <div class="api-endpoint">
        <span>上传接口</span>
        <code>POST {{ origin }}/api/v1/upload</code>
      </div>
      <div class="api-endpoint">
        <span>请求头</span>
        <code>Authorization: Bearer &lt;你的 Token&gt;</code>
      </div>
      <div class="api-endpoint">
        <span>表单字段</span>
        <code>image（兼容 file），multipart/form-data</code>
      </div>
      <div class="api-endpoint">
        <span>返回示例</span>
        <code>{ "success": true, "url": "{{ origin }}/i/…", "data": { "url": "…" } }</code>
      </div>
      <div class="tutorial-grid">
        <details open>
          <summary>PicGo 配置（中文）</summary>
          <ol>
            <li>安装 PicGo，打开「图床设置」→「插件设置」，搜索并安装 <code>picgo-plugin-web-uploader</code>（自定义 Web 上传）。</li>
            <li>在图床设置中选择「web-uploader」，上传接口填写 <code>{{ origin }}/api/v1/upload</code>。</li>
            <li>请求方法选择 POST，表单字段名填写 <code>image</code>，文件字段类型为 file。</li>
            <li>自定义请求头添加 <code>Authorization</code>，值为 <code>Bearer 你的Token</code>。</li>
            <li>响应 URL 路径填写 <code>data.url</code>（或 <code>url</code>），保存并设为默认图床。</li>
          </ol>
        </details>
        <details>
          <summary>PicList 配置（中文）</summary>
          <ol>
            <li>打开 PicList「设置」→「图床设置」，选择内置的「自定义图床 / WebUploader」。</li>
            <li>上传 URL 填写 <code>{{ origin }}/api/v1/upload</code>，请求方式 POST。</li>
            <li>表单字段名填写 <code>image</code>，请求头添加 <code>Authorization: Bearer 你的Token</code>。</li>
            <li>返回格式选择 JSON，URL 路径填写 <code>data.url</code>；保存后点击「测试上传」。</li>
            <li>在「上传」页选择该自定义图床即可作为默认图床使用。</li>
          </ol>
        </details>
        <details>
          <summary>Obsidian 配置（中文）</summary>
          <ol>
            <li>推荐使用社区插件 <b>Image auto upload</b>（或同类支持 PicGo-Core / PicList 的插件）。</li>
            <li>先按上方配置好 PicList 或 PicGo-Core 的自定义上传，并在本机确认命令行上传可用。</li>
            <li>在 Obsidian 插件设置中将上传器指向本机 PicList / PicGo-Core，粘贴图片时自动上传并插入返回的 <code>url</code>。</li>
            <li>也可使用社区插件 <b>Shell commands</b> 调用仓库内 <code>scripts/obsidian-upload.sh</code>，通过环境变量 <code>YP_TOKEN</code> 与 <code>YP_ENDPOINT</code> 上传，脚本会输出 Markdown 链接。</li>
            <li>详细步骤与脚本用法见仓库 <code>docs/API.md</code> 与 README。</li>
          </ol>
        </details>
      </div>
    </div>

    <div v-if="createdToken" class="modal-backdrop" @click.self="createdToken = null">
      <div class="modal-card token-modal">
        <button class="modal-close" type="button" aria-label="关闭" @click="createdToken = null"><X :size="20" /></button>
        <h3><CheckCircle2 :size="20" />Token 创建成功</h3>
        <div class="warning-box">
          <AlertTriangle :size="18" />
          <div>
            <b>完整 Token 仅显示这一次，请立即复制并妥善保存。</b>
            <span>关闭此窗口后将无法再次查看完整 Token，只能重新创建。</span>
          </div>
        </div>
        <div class="token-secret">
          <code>{{ createdToken.token }}</code>
          <button class="btn primary small" type="button" @click="copyToken"><Copy :size="15" />复制 Token</button>
        </div>
        <p class="muted">名称：{{ createdToken.item.name }} · 有效期：{{ createdToken.item.expiresAt ? formatDate(createdToken.item.expiresAt) : '永久有效' }}</p>
        <div class="modal-actions">
          <button class="btn" type="button" @click="createdToken = null">我已保存，关闭</button>
        </div>
      </div>
    </div>
  </section>
</template>
