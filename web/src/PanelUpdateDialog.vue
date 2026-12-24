<script setup>
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['close'])

const info = ref(null)
const loading = ref(true)
const loadError = ref('')
const file = shallowRef(null)
const fileInput = ref(null)
const dragging = ref(false)
const uploadError = ref('')
const uploadNotice = ref('')
const uploading = ref(false)
const progress = ref(0)
const processing = ref(false)
const result = ref(null)
const resultMessage = ref('')
const actionError = ref('')
const rollbackConfirm = ref(false)
const rollbackBusy = ref(false)
const restarting = ref(false)
const restartMessage = ref('')
const copiedInstallDir = ref(false)
const busy = computed(() => uploading.value || rollbackBusy.value)
const fileProblem = computed(() => (file.value ? validateSelection() : ''))
const canSubmitUpload = computed(() => Boolean(file.value && !fileProblem.value && !busy.value))
const progressPercent = computed(() => {
  if (!file.value?.size) return 0
  return Math.min(100, Math.floor(progress.value / file.value.size * 100))
})
let pendingUpload = null
let restartTimer = null
let copyTimer = null
let unmounted = false

function formatBytes(value) {
  const bytes = Number(value) || 0
  if (bytes >= 1048576) return `${(bytes / 1048576).toFixed(1)} MiB`
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${bytes} 字节`
}

function formatDate(value) {
  return value ? new Date(value).toLocaleString('zh-CN') : '—'
}

async function refreshInfo({ quiet = false } = {}) {
  if (!quiet) loading.value = true
  try {
    info.value = await props.request('/api/panel/update')
    loadError.value = ''
  } catch (cause) {
    if (!quiet) loadError.value = cause.message
  } finally {
    if (!quiet) loading.value = false
  }
}

function preventFileDrop(event) {
  if (Array.from(event?.dataTransfer?.types ?? []).includes('Files')) event.preventDefault()
}

onMounted(() => {
  window.addEventListener?.('dragover', preventFileDrop)
  window.addEventListener?.('drop', preventFileDrop)
  return refreshInfo()
})

function validateSelection() {
  if (!file.value) return '请选择发布包。'
  if (!/\.(tar\.gz|tgz)$/i.test(file.value.name)) {
    return '请选择 jar-ops-linux-<架构>.tar.gz 发布包。'
  }
  if (info.value?.maxUploadBytes && file.value.size > info.value.maxUploadBytes) {
    return `发布包超过上传上限（${formatBytes(info.value.maxUploadBytes)}）。`
  }
  const arch = info.value?.arch
  if (arch) {
    const match = /jar-ops-linux-([a-z0-9]+)\.tar\.gz$/i.exec(file.value.name)
    if (match && match[1].toLowerCase() !== arch.toLowerCase()) {
      return `发布包为 ${match[1]}，与当前面板 linux/${arch} 不符，请上传 jar-ops-linux-${arch}.tar.gz。`
    }
  }
  return ''
}

function applyFile(nextFile) {
  if (busy.value) return
  file.value = nextFile || null
  uploadError.value = ''
  uploadNotice.value = ''
  progress.value = 0
  processing.value = false
}

function chooseFile(event) {
  applyFile(event?.target?.files?.[0] ?? null)
}

function clearSelectedFile() {
  applyFile(null)
  if (fileInput.value) fileInput.value.value = ''
}

function onDragOver(event) {
  if (busy.value || !info.value?.supported || !info.value?.writable) return
  event?.preventDefault?.()
  dragging.value = true
}

function onDragLeave(event) {
  if (event?.relatedTarget && event.currentTarget?.contains?.(event.relatedTarget)) return
  dragging.value = false
}

function onDrop(event) {
  event?.preventDefault?.()
  dragging.value = false
  if (busy.value || !info.value?.supported || !info.value?.writable) return
  const dropped = Array.from(event?.dataTransfer?.files ?? [])
  if (!dropped.length) return
  if (dropped.length !== 1) {
    uploadError.value = '一次只能上传一个发布包，请只拖入一个文件。'
    return
  }
  if (fileInput.value) fileInput.value.value = ''
  applyFile(dropped[0])
}

async function copyInstallDir() {
  const dir = info.value?.installDir
  if (!dir) return
  try {
    await navigator.clipboard.writeText(dir)
    copiedInstallDir.value = true
    window.clearTimeout(copyTimer)
    copyTimer = window.setTimeout(() => { copiedInstallDir.value = false }, 1500)
  } catch { /* 剪贴板不可用时忽略 */ }
}

function describeUploadFailure(xhr, body) {
  const serverMessage = typeof body?.error === 'string' && body.error.trim() ? body.error.trim() : ''
  if (xhr.status === 401) return '登录状态已失效，请重新登录后上传。'
  if (xhr.status === 403) {
    return serverMessage && /[一-龥]/.test(serverMessage)
      ? serverMessage
      : '请求来源校验未通过（403），请检查访问地址是否与 server.public_origin 一致，以及反向代理是否正确转发 Origin。'
  }
  if (xhr.status === 413) {
    return serverMessage || '发布包超过上传上限，请检查面板 server.max_upload_bytes 或反向代理 client_max_body_size 限制。'
  }
  if (xhr.status === 502 || xhr.status === 503 || xhr.status === 504) {
    return `网关暂时无法响应（${xhr.status}）。请先核对当前版本，确认未更新后再重试。`
  }
  return serverMessage || `更新失败（${xhr.status || '未知状态'}），请稍后重试。`
}

function startUpload() {
  if (!file.value || !info.value?.supported || !info.value?.writable || uploading.value || rollbackBusy.value) return
  uploadError.value = ''
  uploadNotice.value = ''
  const problem = validateSelection()
  if (problem) {
    uploadError.value = problem
    return
  }
  progress.value = 0
  processing.value = false
  const chosen = file.value
  const xhr = new XMLHttpRequest()
  pendingUpload = xhr
  function finish() {
    if (pendingUpload !== xhr) return false
    pendingUpload = null
    uploading.value = false
    return true
  }
  xhr.upload.onprogress = event => {
    if (pendingUpload !== xhr || !event.lengthComputable || !event.total) return
    progress.value = Math.min(chosen.size, Math.floor(event.loaded / event.total * chosen.size))
  }
  xhr.upload.onload = () => {
    if (pendingUpload !== xhr) return
    progress.value = chosen.size
    processing.value = true
  }
  xhr.onload = () => {
    if (!finish()) return
    const body = xhr.response && typeof xhr.response === 'object' ? xhr.response : null
    if (xhr.status === 200 && body?.installed) {
      result.value = body
      resultMessage.value = '新版本已写入，重启面板后生效。'
      actionError.value = ''
      file.value = null
      uploadNotice.value = ''
      progress.value = 0
      processing.value = false
      if (fileInput.value) fileInput.value.value = ''
      void refreshInfo({ quiet: true })
      return
    }
    uploadError.value = describeUploadFailure(xhr, body)
  }
  xhr.onerror = () => {
    if (finish()) uploadError.value = '上传连接已中断，未能收到服务器确认。若文件已传完，服务端可能仍在替换，请先核对当前版本后再重试。'
  }
  xhr.ontimeout = () => {
    if (finish()) uploadError.value = '上传请求超时，服务端可能仍在处理。请先核对当前版本，确认未更新后再重试。'
  }
  xhr.onabort = () => {
    if (!finish() || unmounted) return
    uploadError.value = ''
    uploadNotice.value = xhr.userCancel
      ? '已取消上传请求；若文件已传完，服务端可能已完成替换，请核对当前版本。'
      : '上传已中止，请核对当前版本后再试。'
  }
  const body = new FormData()
  body.append('file', chosen)
  uploading.value = true
  try {
    xhr.open('POST', '/api/panel/update')
    xhr.responseType = 'json'
    xhr.send(body)
  } catch (cause) {
    finish()
    uploadError.value = cause.message
  }
}

function cancelUpload() {
  const xhr = pendingUpload
  if (!xhr || !uploading.value) return
  if (processing.value && !window.confirm('文件已传完，服务端可能正在校验或替换程序。取消请求不能保证停止替换，确定仍要取消吗？取消后请核对当前版本。')) return
  xhr.userCancel = true
  xhr.abort()
}

async function rollbackNow() {
  if (rollbackBusy.value || uploading.value) return
  rollbackBusy.value = true
  actionError.value = ''
  try {
    const data = await props.request('/api/panel/update/rollback', { method: 'POST' })
    result.value = data
    resultMessage.value = '已恢复上一版程序，重启面板后生效。'
    rollbackConfirm.value = false
    void refreshInfo({ quiet: true })
  } catch (cause) {
    actionError.value = cause.message
  } finally {
    rollbackBusy.value = false
  }
}

async function restartNow() {
  if (restarting.value || !result.value?.canRestart) return
  restarting.value = true
  actionError.value = ''
  restartMessage.value = '正在重启面板，请稍候…'
  try {
    await props.request('/api/panel/update/restart', { method: 'POST' })
  } catch (cause) {
    restarting.value = false
    restartMessage.value = ''
    actionError.value = cause.message
    return
  }
  const deadline = Date.now() + 30000
  const poll = async () => {
    if (unmounted) return
    try {
      const response = await fetch('/api/session', { credentials: 'same-origin', cache: 'no-store' })
      if (response.ok) {
        const session = await response.json().catch(() => null)
        if (session && session.authenticated === false) {
          window.location.reload()
          return
        }
      }
    } catch { /* 面板重启期间连接会短暂失败 */ }
    if (Date.now() >= deadline) {
      restarting.value = false
      restartMessage.value = ''
      actionError.value = '面板重启时间较长，请稍后手动刷新页面，并到服务器查看 jar-ops.log。'
      return
    }
    restartTimer = window.setTimeout(poll, 500)
  }
  restartTimer = window.setTimeout(poll, 400)
}

function requestClose() {
  if (restarting.value || rollbackBusy.value) return
  if (uploading.value && !window.confirm('更新上传仍在进行，确定关闭？若文件已传完，请稍后核对面板状态。')) return
  pendingUpload?.abort()
  emit('close')
}

onBeforeUnmount(() => {
  unmounted = true
  window.clearTimeout(restartTimer)
  window.clearTimeout(copyTimer)
  window.removeEventListener?.('dragover', preventFileDrop)
  window.removeEventListener?.('drop', preventFileDrop)
  pendingUpload?.abort()
})
</script>
<template>
 <OpsDialog labelledby="panel-update-title" :busy="restarting || rollbackBusy" @close="requestClose">
  <section class="modal-section jar-upload panel-update" :class="{ 'is-dragging': dragging }"
    @dragenter.prevent="onDragOver" @dragover.prevent="onDragOver" @dragleave.prevent="onDragLeave" @drop.prevent="onDrop">
   <div class="modal-heading">
    <h2 id="panel-update-title">面板更新</h2>
    <button type="button" class="icon-button" aria-label="关闭面板更新" :disabled="restarting || rollbackBusy" @click="requestClose">
     <UiIcon name="close" />
    </button>
   </div>

   <template v-if="result">
    <p v-if="restarting" class="notice" role="status"><span class="spinner"></span> {{ restartMessage }}</p>
    <p v-else class="notice notice-success" role="status">{{ resultMessage }}</p>
    <dl class="jar-details">
     <dt>程序大小</dt><dd>{{ formatBytes(result.size) }}</dd>
     <dt>SHA-256 前 12 位</dt><dd><code>{{ result.sha256.slice(0, 12) }}</code></dd>
     <dt>上一版备份</dt><dd>{{ result.previousSaved ? '已保存为 jar-ops.previous' : '未保存' }}</dd>
    </dl>
    <p v-if="result.canRestart && !restarting" class="field-hint panel-update-hint">点击「立即重启」后页面会短暂断开，约数秒后自动刷新恢复。</p>
    <p v-if="!result.canRestart && result.restartHint" class="field-hint">{{ result.restartHint }}</p>
    <p v-if="actionError" class="notice notice-error" role="alert">{{ actionError }}</p>
    <div class="modal-actions">
     <button type="button" class="button button-secondary" :disabled="restarting" @click="requestClose">稍后</button>
     <button v-if="result.canRestart" type="button" class="button button-primary" :disabled="restarting" @click="restartNow">
      {{ restarting ? '正在重启…' : '立即重启' }}
     </button>
    </div>
   </template>

   <template v-else>
    <p v-if="loading" class="confirm-copy" role="status">正在读取面板信息…</p>
    <p v-else-if="loadError" class="notice notice-error" role="alert">{{ loadError }}，请关闭后重试。</p>
    <template v-else-if="info">
     <dl class="jar-details">
      <dt>当前版本</dt><dd><span class="version-badge">{{ info.version }}</span></dd>
      <dt>运行环境</dt><dd>linux/{{ info.arch }} · 安装目录 <code>{{ info.installDir }}</code> <button type="button" class="button button-secondary button-small" :disabled="!info.installDir" @click="copyInstallDir">{{ copiedInstallDir ? '已复制' : '复制' }}</button></dd>
      <dt>当前程序</dt><dd>{{ formatBytes(info.binarySize) }} · {{ formatDate(info.binaryModified) }}</dd>
      <dt>上一版备份</dt><dd>{{ info.hasPrevious ? `${formatBytes(info.previousSize)} · ${formatDate(info.previousModified)}` : '暂无' }}</dd>
     </dl>
     <p v-if="!info.supported" class="notice notice-error" role="alert">{{ info.reason }}</p>
     <p v-else-if="!info.writable" class="notice notice-error" role="alert">{{ info.writeHint }}</p>
     <template v-else>
      <p class="confirm-copy">上传发布包 <code>jar-ops-linux-{{ info.arch }}.tar.gz</code>。面板只取包里的 jar-ops 程序，核对为当前架构后先备份旧程序再替换。</p>
      <form v-if="!rollbackConfirm" class="create-form" @submit.prevent="startUpload">
       <input ref="fileInput" id="panel-update-file" class="sr-only" type="file" accept=".tar.gz,.tgz,application/gzip" :disabled="busy" aria-describedby="panel-update-rules" @change="chooseFile" />
       <label for="panel-update-file" class="frontend-dropzone" :class="{ 'is-dragging': dragging, 'is-disabled': busy }">
        <strong>{{ dragging ? '松开即可选择该发布包' : '点击选择，或将发布包拖到此处' }}</strong>
        <span>只接受 <code>jar-ops-linux-{{ info.arch }}.tar.gz</code> 或 .tgz，单个文件</span>
       </label>
       <p id="panel-update-rules" class="field-hint">大小上限：{{ info.maxUploadBytes ? formatBytes(info.maxUploadBytes) : '以服务端配置为准' }}；上传后服务端会校验 64 位 Linux 程序及当前架构，并先备份旧程序再替换。</p>

       <div v-if="file" class="frontend-file-card">
        <div class="frontend-file-meta"><strong>{{ file.name }}</strong><span>{{ formatBytes(file.size) }}</span></div>
        <button class="button button-secondary button-small" type="button" :disabled="busy" @click="clearSelectedFile">移除文件</button>
       </div>

       <div v-if="uploading" class="frontend-progress-box" role="status" aria-live="polite">
        <div class="frontend-progress-head">
         <span>{{ processing ? '文件已传完，正在校验并替换…' : '正在上传发布包…' }}</span>
         <span v-if="!processing">{{ progressPercent }}%</span>
        </div>
        <progress class="frontend-progress" :class="{ 'is-indeterminate': processing }" :max="file.size || 1" :value="processing ? undefined : progress" aria-label="发布包上传进度"></progress>
        <p class="field-hint">{{ processing ? '服务端正在校验架构、备份旧程序并替换，请勿关闭或刷新页面。' : `已上传 ${formatBytes(progress)} / ${formatBytes(file.size)}` }}</p>
       </div>

       <p v-if="uploadError || fileProblem" class="notice notice-error" role="alert"><span>{{ uploadError || fileProblem }}</span></p>
       <p v-if="uploadNotice" class="notice notice-info" role="status"><span>{{ uploadNotice }}</span></p>
       <div class="modal-actions">
        <button v-if="uploading" type="button" class="button button-secondary" @click="cancelUpload">取消上传</button>
        <button v-else type="button" class="button button-secondary" :disabled="rollbackBusy" @click="requestClose">取消</button>
        <button class="button button-primary" type="submit" :disabled="!canSubmitUpload">{{ uploading ? '正在更新…' : '上传更新' }}</button>
       </div>
      </form>
      <div v-if="info.hasPrevious" class="panel-update-rollback">
       <template v-if="rollbackConfirm">
        <p class="notice notice-warning">将用上一版程序覆盖当前程序（{{ info.version }}），重启面板后生效。此操作会替换正在运行的面板二进制。</p>
        <p v-if="actionError" class="notice notice-error" role="alert">{{ actionError }}</p>
        <div class="modal-actions">
         <button type="button" class="button button-secondary" :disabled="rollbackBusy" @click="rollbackConfirm = false; actionError = ''">取消</button>
         <button type="button" class="button button-primary" :disabled="rollbackBusy" @click="rollbackNow">{{ rollbackBusy ? '正在恢复…' : '确认恢复' }}</button>
        </div>
       </template>
       <div v-else class="panel-update-rollback-row">
        <span class="field-hint">上一版程序保留在安装目录，可随时恢复。</span>
        <button type="button" class="button button-secondary" :disabled="uploading" @click="actionError = ''; rollbackConfirm = true">恢复上一版</button>
       </div>
      </div>
      <p v-if="!info.canRestart && info.restartHint" class="field-hint panel-update-hint">{{ info.restartHint }}</p>
     </template>
     <div v-if="!info.supported || !info.writable" class="modal-actions">
      <button type="button" class="button button-secondary" @click="requestClose">关闭</button>
     </div>
    </template>
   </template>
  </section>
 </OpsDialog>
</template>
