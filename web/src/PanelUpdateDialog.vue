<script setup>
import { onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['close'])

const info = ref(null)
const loading = ref(true)
const loadError = ref('')
const file = shallowRef(null)
const uploadError = ref('')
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
let pendingUpload = null
let restartTimer = null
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

onMounted(() => refreshInfo())

function chooseFile(event) {
  file.value = event.target.files[0] ?? null
  uploadError.value = ''
}

function startUpload() {
  if (!file.value || !info.value?.supported || !info.value?.writable || uploading.value || rollbackBusy.value) return
  uploadError.value = ''
  const name = file.value.name
  if (!/\.(tar\.gz|tgz)$/i.test(name)) {
    uploadError.value = '请选择 jar-ops-linux-<架构>.tar.gz 发布包。'
    return
  }
  if (info.value.maxUploadBytes && file.value.size > info.value.maxUploadBytes) {
    uploadError.value = `发布包超过上传上限（${formatBytes(info.value.maxUploadBytes)}）。`
    return
  }
  progress.value = 0
  processing.value = false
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
    progress.value = Math.min(file.value.size, Math.floor(event.loaded / event.total * file.value.size))
  }
  xhr.upload.onload = () => {
    if (pendingUpload !== xhr) return
    progress.value = file.value.size
    processing.value = true
  }
  xhr.onload = () => {
    if (!finish()) return
    if (xhr.status === 200 && xhr.response?.installed) {
      result.value = xhr.response
      resultMessage.value = '新版本已写入，重启面板后生效。'
      actionError.value = ''
      void refreshInfo({ quiet: true })
      return
    }
    uploadError.value = xhr.response?.error ||
      (xhr.status === 413 ? '发布包过大，请检查面板和反向代理的上传限制。' : `更新失败（${xhr.status}），请重试。`)
    if (xhr.status === 401) uploadError.value = '登录状态已失效，请重新登录后上传。'
  }
  xhr.onerror = xhr.ontimeout = () => {
    if (finish()) uploadError.value = '上传连接已中断，请核对服务器上的面板程序后重试。'
  }
  xhr.onabort = () => { finish() }
  const body = new FormData()
  body.append('file', file.value)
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
  pendingUpload?.abort()
})
</script>
<template>
 <OpsDialog labelledby="panel-update-title" :busy="restarting || rollbackBusy" @close="requestClose">
  <section class="modal-section jar-upload panel-update">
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
      <dt>当前版本</dt><dd>{{ info.version }}</dd>
      <dt>运行环境</dt><dd>linux/{{ info.arch }} · 安装目录 <code>{{ info.installDir }}</code></dd>
      <dt>当前程序</dt><dd>{{ formatBytes(info.binarySize) }} · {{ formatDate(info.binaryModified) }}</dd>
      <dt>上一版备份</dt><dd>{{ info.hasPrevious ? `${formatBytes(info.previousSize)} · ${formatDate(info.previousModified)}` : '暂无' }}</dd>
     </dl>
     <p v-if="!info.supported" class="notice notice-error" role="alert">{{ info.reason }}</p>
     <p v-else-if="!info.writable" class="notice notice-error" role="alert">{{ info.writeHint }}</p>
     <template v-else>
      <p class="confirm-copy">上传发布包 <code>jar-ops-linux-{{ info.arch }}.tar.gz</code>。面板只取包里的 jar-ops 程序，核对为当前架构后先备份旧程序再替换。</p>
      <form v-if="!rollbackConfirm" class="create-form" @submit.prevent="startUpload">
       <label for="panel-update-file">选择发布包</label>
       <input id="panel-update-file" type="file" accept=".tar.gz,.tgz,application/gzip" :disabled="uploading || rollbackBusy" required @change="chooseFile" />
       <p v-if="file" class="field-hint">{{ file.name }} · {{ formatBytes(file.size) }}</p>
       <template v-if="uploading">
        <label for="panel-update-progress">{{ processing ? '文件已传完，正在校验并替换…' : '上传进度' }}</label>
        <progress id="panel-update-progress" :max="file.size || 1" :value="progress"></progress>
        <p class="field-hint">已传 {{ formatBytes(progress) }} / {{ formatBytes(file.size) }}</p>
       </template>
       <p v-if="uploadError" class="notice notice-error" role="alert">{{ uploadError }}</p>
       <div class="modal-actions">
        <button type="button" class="button button-secondary" :disabled="uploading || rollbackBusy" @click="requestClose">取消</button>
        <button class="button button-primary" type="submit" :disabled="!file || uploading || rollbackBusy">{{ uploading ? '正在更新…' : '上传更新' }}</button>
       </div>
      </form>
      <div v-if="info.hasPrevious" class="panel-update-rollback">
       <template v-if="rollbackConfirm">
        <p class="confirm-copy">将用上一版程序覆盖当前程序，重启面板后生效。</p>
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
