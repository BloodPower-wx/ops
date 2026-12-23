<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { activityJobPath, diffLines, formatJobTime } from './domain.js'
import { flattenTree } from './fileTree.js'
import JarUploadDialog from './JarUploadDialog.vue'
import UiIcon from './UiIcon.vue'
const emit = defineEmits(['dirty-change', 'uploading-change', 'restore-jar', 'refresh-jobs', 'navigate'])
const props = defineProps({
  service: { type: Object, required: true },
  request: { type: Function, required: true },
  restart: { type: Function, required: true },
  serviceBusy: Boolean,
  jarChangeKey: String,
})
const folders = reactive({})
const expanded = reactive({})
const currentPath = ref('')
const current = ref(null)
const original = ref('')
const draft = ref('')
const review = ref(false)
const busy = ref(false)
const error = ref('')
const notice = ref('')
const rootLoading = ref(true)
const eol = ref('\n')
const jarDialog = ref(false)
const uploadingJar = ref(false)
const loadingJarBackup = ref(false)
const jarVersion = ref(null)
const jarVersionError = ref('')
const jarVersionLoading = ref(false)
const uploadNotice = ref('')
const uploadJobId = ref('')
const uploadWarning = ref('')
let versionRequest
const activationLabels = {
  current: '当前进程已使用磁盘版本',
  pending: '磁盘版本待重启生效',
  stopped: '应用已停止，下次启动读取磁盘版本',
  unknown: '当前运行版本待确认',
}
const jarUploadBlocked = computed(() => {
  if (props.service.managementMode !== 'builtin') return '该应用由项目脚本管理，先切换为内置管理才能上传。'
  return props.serviceBusy ? '应用正在执行任务，请稍后上传。' : ''
})
const endpoint = computed(() => `/api/services/${encodeURIComponent(props.service.id)}/files`)
const jarEndpoint = computed(() => `/api/services/${encodeURIComponent(props.service.id)}/jar`)
const editable = computed(() => current.value?.preview && currentPath.value.startsWith('config/') && /\.(ya?ml|properties|json|xml)$/i.test(currentPath.value) && !current.value.mixed)
const rows = computed(() => flattenTree(folders, expanded))
const changes = computed(() => diffLines(original.value, draft.value))
const diffRows = computed(() => { let left = 0, right = 0; return changes.value.map(row => ({ ...row, left: row.type === 'add' ? '' : ++left, right: row.type === 'remove' ? '' : ++right })) })
const dirty = computed(() => original.value !== draft.value)
watch(dirty, value => emit('dirty-change', value))
watch([() => props.jarChangeKey, () => props.service.status, () => props.service.managementMode], refreshJarVersion)
function uploadStateChanged(value) {
  uploadingJar.value = value
  emit('uploading-change', value)
}
function warnUnload(event) { if (dirty.value || uploadingJar.value) { event.preventDefault(); event.returnValue = '' } }

async function refreshJarVersion() {
  versionRequest?.abort()
  if (props.service.managementMode !== 'builtin') return
  const request = new AbortController()
  versionRequest = request
  jarVersionLoading.value = true
  jarVersionError.value = ''
  try {
    const version = await props.request(jarEndpoint.value, { signal: request.signal })
    if (!request.signal.aborted) jarVersion.value = version
  } catch (cause) {
    if (request.signal.aborted) return
    jarVersion.value = null
    jarVersionError.value = cause.status === 404 ? '未找到可读取的启动 JAR。' : cause.message
  } finally {
    if (versionRequest === request) {
      versionRequest = undefined
      jarVersionLoading.value = false
    }
  }
}

async function openJarRestore() {
  if (jarUploadBlocked.value || busy.value || loadingJarBackup.value) return
  loadingJarBackup.value = true
  error.value = ''
  notice.value = ''
  try {
    const jar = await props.request(jarEndpoint.value)
    if (!jar?.backup?.sha256) {
      notice.value = '当前启动 JAR 没有可恢复的上一版。'
      return
    }
    emit('restore-jar', jar)
  } catch (cause) {
    error.value = cause.message
  } finally {
    loadingJarBackup.value = false
  }
}

async function jarUploaded(result) {
  uploadJobId.value = result.jobId ?? ''
  uploadWarning.value = result.warning ?? ''
  uploadNotice.value = result.canRestart ? 'JAR 已替换，重启后生效。' : 'JAR 已写入。'
  error.value = ''
  if (result.jobId) emit('refresh-jobs')
  const preview = currentPath.value === result.path ? current.value : null
  const visibleFolders = Object.keys(expanded).filter(path => expanded[path])
  const work = [refreshJarVersion(), ...visibleFolders.map(loadFolder)]
  if (preview) {
    work.push(props.request(`${endpoint.value}?path=${encodeURIComponent(result.path)}`).then(latest => {
      if (current.value === preview && currentPath.value === result.path) current.value = latest
    }))
  }
  const results = await Promise.allSettled(work)
  if (results.some(({ status }) => status === 'rejected')) {
    error.value = 'JAR 已写入，但部分目录或文件信息刷新失败。请重新打开项目文件页查看。'
  }
}
function formatSize(size) {
  if (size == null) return ''
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`
  if (size < 1024 * 1024 * 1024) return `${(size / (1024 * 1024)).toFixed(1)} MB`
  return `${(size / (1024 * 1024 * 1024)).toFixed(1)} GB`
}
function fileTitle(row) {
  return row.modified && /\.jar$/i.test(row.path)
    ? `${row.path}\n修改时间 ${new Date(row.modified).toLocaleString('zh-CN')}`
    : row.path
}
function isExpanded(path) { return expanded[path] === true }
async function loadFolder(path) {
  const result = await props.request(`${endpoint.value}?path=${encodeURIComponent(path)}`)
  folders[path] = result.entries ?? []
}
async function toggleFolder(path) {
  if (expanded[path]) { expanded[path] = false; return }
  try { await loadFolder(path); expanded[path] = true } catch (cause) { error.value = cause.message } finally { if (path === '') rootLoading.value = false }
}
async function open(path) {
  if (busy.value) return
  if (dirty.value && !window.confirm('当前文件有未保存的修改，放弃修改？')) return
  busy.value = true; error.value = ''; notice.value = ''; review.value = false
  try {
    const result = await props.request(`${endpoint.value}?path=${encodeURIComponent(path)}`)
    current.value = result; currentPath.value = path
    const text = result.content ?? ''; const hasCRLF = text.includes('\r\n'); const withoutCRLF = text.replaceAll('\r\n', '')
    result.mixed = hasCRLF && /[\r\n]/.test(withoutCRLF) || !hasCRLF && text.includes('\r')
    eol.value = hasCRLF ? '\r\n' : '\n'; original.value = text.replaceAll('\r\n', '\n'); draft.value = original.value
  } catch (cause) { error.value = cause.message } finally { busy.value = false }
}
function encodedDraft() { return eol.value === '\r\n' ? draft.value.replaceAll('\n', '\r\n') : draft.value }
async function inspect() {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try { await props.request(`${endpoint.value}/validate?path=${encodeURIComponent(currentPath.value)}`, { method:'POST', body:JSON.stringify({ content:encodedDraft() }) }); review.value = true }
  catch (cause) { error.value = cause.message } finally { busy.value = false }
}
async function save() {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try {
    const response = await fetch(`${endpoint.value}?path=${encodeURIComponent(currentPath.value)}`, { method:'PUT', credentials:'same-origin', headers:{ 'Content-Type':'application/json', 'If-Match':current.value.version }, body:JSON.stringify({ content:encodedDraft() }) })
    if (response.status === 412) {
      const latest = await props.request(`${endpoint.value}?path=${encodeURIComponent(currentPath.value)}`)
      if (!latest.preview) throw new Error('服务器文件已变化，且无法预览；草稿仍保留。')
      current.value = latest; const latestCRLF = latest.content.includes('\r\n'); const latestRest = latest.content.replaceAll('\r\n', ''); latest.mixed = latestCRLF && /[\r\n]/.test(latestRest) || !latestCRLF && latest.content.includes('\r'); eol.value = latestCRLF ? '\r\n' : '\n'; original.value = latest.content.replaceAll('\r\n', '\n'); review.value = false
      error.value = '服务器文件已变化，草稿已保留。请重新审阅与最新文件的差异。'; return
    }
    if (!response.ok) { const body = await response.json().catch(() => ({})); throw new Error(body.error || `保存失败（${response.status}）`) }
    const latest = await props.request(`${endpoint.value}?path=${encodeURIComponent(currentPath.value)}`)
    current.value = latest; original.value = latest.content.replaceAll('\r\n', '\n'); draft.value = original.value; review.value = false; notice.value = '文件已保存，面板未自动重启应用。'
  } catch (cause) { error.value = cause.message } finally { busy.value = false }
}
async function restore() {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try { const result = await props.request(`${endpoint.value}/previous?path=${encodeURIComponent(currentPath.value)}`); draft.value = result.content.replaceAll('\r\n', '\n'); review.value = false; notice.value = '上一版已载入草稿，请审阅后保存。' }
  catch (cause) { error.value = cause.message } finally { busy.value = false }
}
onMounted(() => { window.addEventListener('beforeunload', warnUnload); toggleFolder(''); void refreshJarVersion() })
onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', warnUnload)
  versionRequest?.abort()
  emit('dirty-change', false)
  uploadStateChanged(false)
})
</script>
<template>
  <main class="files-workspace" aria-labelledby="workspace-title">
    <Teleport defer to="#workspace-actions">
      <button v-if="service.managementMode === 'builtin'" type="button" class="button button-secondary button-small"
        :disabled="serviceBusy || busy || loadingJarBackup" @click="openJarRestore">
        {{ loadingJarBackup ? '正在读取备份…' : '恢复上一版 JAR' }}
      </button>
      <button type="button" class="button button-primary button-small" :disabled="Boolean(jarUploadBlocked) || busy || loadingJarBackup"
        :aria-describedby="jarUploadBlocked ? 'jar-upload-blocked' : undefined" @click="jarDialog = true">上传 JAR</button>
    </Teleport>
    <p v-if="jarUploadBlocked" id="jar-upload-blocked" class="field-hint">{{ jarUploadBlocked }}</p>
    <div v-if="error" class="notice notice-error" role="alert">{{ error }}</div>
    <div v-if="notice" class="notice notice-success" role="status">{{ notice }}</div>
    <div v-if="uploadNotice" class="notice" :class="uploadWarning ? 'notice-error' : 'notice-success'" role="status">
      <span>{{ uploadNotice }} {{ uploadWarning }}</span>
      <a v-if="uploadJobId" class="notice-action" :href="activityJobPath(uploadJobId)"
        @click.exact.prevent="emit('navigate', activityJobPath(uploadJobId))">查看上传记录</a>
    </div>
    <section v-if="service.managementMode === 'builtin'" class="jar-version-panel" aria-labelledby="jar-version-title" :aria-busy="jarVersionLoading">
      <div class="jar-version-heading">
        <h2 id="jar-version-title">JAR 版本</h2>
        <span v-if="jarVersion" class="jar-activation" :class="'jar-activation-' + jarVersion.activation">
          {{ activationLabels[jarVersion.activation] ?? activationLabels.unknown }}
        </span>
        <button type="button" class="notice-action" :disabled="jarVersionLoading" @click="refreshJarVersion">刷新版本</button>
      </div>
      <p v-if="jarVersionError" class="field-hint" role="status">{{ jarVersionError }}</p>
      <p v-else-if="!jarVersion && jarVersionLoading" class="field-hint" role="status">正在读取 JAR 版本…</p>
      <dl v-if="jarVersion" class="jar-version-summary">
        <div>
          <dt>磁盘上的启动 JAR</dt>
          <dd v-if="jarVersion.disk">
            <code>{{ jarVersion.disk.path }}</code>
            <code class="jar-fingerprint" :title="jarVersion.disk.sha256">{{ jarVersion.disk.sha256.slice(0, 12) }}</code>
            <span>{{ formatSize(jarVersion.disk.size) }}</span>
          </dd>
          <dd v-else>未找到可读取的启动 JAR</dd>
        </div>
        <div>
          <dt>面板上次确认启动的版本</dt>
          <dd v-if="jarVersion.lastLaunch">
            <code>{{ jarVersion.lastLaunch.path }}</code>
            <code class="jar-fingerprint" :title="jarVersion.lastLaunch.sha256">{{ jarVersion.lastLaunch.sha256.slice(0, 12) }}</code>
            <time :datetime="jarVersion.lastLaunch.confirmedAt">{{ formatJobTime(jarVersion.lastLaunch.confirmedAt) }}</time>
          </dd>
          <dd v-else>暂无确认记录</dd>
        </div>
      </dl>
    </section>
    <div class="files-layout"><aside class="files-tree" aria-label="项目目录"><div class="files-tree-heading">项目目录</div><p v-if="rootLoading" class="files-tree-message" role="status">正在加载目录…</p><p v-else-if="!rows.length && !error" class="files-tree-message">目录为空</p><button v-for="row in rows" :key="row.path" type="button" class="file-row" :style="{ '--indent': row.depth * 14 + 'px' }" :title="fileTitle(row)" :disabled="busy || !row.available" :class="{ selected: !row.directory && currentPath === row.path }" :aria-expanded="row.directory ? isExpanded(row.path) : undefined" @click="row.directory ? toggleFolder(row.path) : open(row.path)"><UiIcon v-if="row.directory" name="chevron" :size="12" class="file-chevron" :class="{ open: isExpanded(row.path) }" /><UiIcon v-else name="file" :size="13" class="file-icon" /><span class="file-name">{{ row.name }}</span><small v-if="row.available && !row.directory">{{ formatSize(row.size) }}</small></button></aside>
      <section class="file-editor"><div v-if="!current" class="file-empty"><strong>选择文件</strong><p>从左侧项目目录选择文件，查看内容或编辑 config/ 下的配置文件。</p><p class="file-empty-hint">上传或恢复 JAR 请使用右上角操作。</p></div><template v-else><div class="file-header"><strong>{{ currentPath }}</strong><span v-if="current.preview" class="file-badge" :class="editable ? 'file-badge-editable' : 'file-badge-readonly'">{{ editable ? '可编辑' : '仅查看' }}</span><span>{{ current.size }} 字节</span><span v-if="current.modified">{{ new Date(current.modified).toLocaleString('zh-CN') }}</span><span v-if="dirty" class="file-dirty">未保存</span></div>
        <p v-if="current.preview && editable" class="file-edit-hint">支持编辑 config/ 目录下的 yml / properties / json / xml 文件；保存后不会自动重启应用。</p>
        <p v-if="!current.preview">文件较大或不是 UTF-8 文本，无法预览。</p><template v-else>
          <p v-if="current.mixed" class="field-hint">文件包含混合换行格式，仅供查看。</p>
          <div v-if="!review" class="file-input"><textarea v-model="draft" :readonly="!editable || busy" spellcheck="false" aria-label="文件内容" /></div>
          <div v-else class="file-diff" aria-label="修改对比"><div class="diff-head"><strong>原文件</strong><strong>修改后</strong></div><div v-for="(row, index) in diffRows" :key="index" class="diff-row" :class="'diff-' + row.type"><code :class="{ 'diff-blank': row.type === 'add' }"><span>{{ row.left }}</span><b v-if="row.type === 'remove'" aria-label="删除">− </b>{{ row.type === 'add' ? '' : row.text }}</code><code :class="{ 'diff-blank': row.type === 'remove' }"><span>{{ row.right }}</span><b v-if="row.type === 'add'" aria-label="新增">+ </b>{{ row.type === 'remove' ? '' : row.text }}</code></div></div>
          <div v-if="editable" class="file-actions"><button type="button" class="button button-secondary" :disabled="busy" @click="restore">载入上一版</button><button v-if="review" type="button" class="button button-secondary" :disabled="busy" @click="review = false">返回编辑</button><button v-if="!review" type="button" class="button button-primary" :disabled="busy || !dirty" @click="inspect">审阅差异</button><button v-else type="button" class="button button-primary" :disabled="busy" @click="save">确认写入</button></div>
        </template></template></section>
    </div>
    <JarUploadDialog v-if="jarDialog" :service="service" :request="request" :restart="restart" :service-busy="serviceBusy"
      @close="jarDialog = false" @uploaded="jarUploaded" @uploading-change="uploadStateChanged" @navigate="emit('navigate', $event)" />
  </main>
</template>
