<script setup>
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import { activityJobPath, formatBytes } from './domain.js'

const props = defineProps({
  service: { type: Object, required: true },
  request: { type: Function, required: true },
  restart: { type: Function, required: true },
  serviceBusy: Boolean,
})
const emit = defineEmits(['close', 'uploaded', 'uploading-change', 'navigate'])
const endpoint = computed(() => `/api/services/${encodeURIComponent(props.service.id)}/jar`)
const current = ref(null)
const loading = ref(true)
const metadataError = ref('')
const file = shallowRef(null)
const fileInput = ref(null)
const dragging = ref(false)
const targetPath = ref('')
const result = ref(null)
const error = ref('')
const notice = ref('')
const uploading = ref(false)
const restarting = ref(false)
const progress = ref(0)
const processing = ref(false)
const progressText = computed(() => `已传 ${formatBytes(progress.value)} / ${formatBytes(file.value?.size ?? 0)}`)
const fileProblem = computed(() => (file.value && !/\.jar$/i.test(file.value.name) ? '请选择 .jar 文件。' : ''))
const canSubmitUpload = computed(() => Boolean(file.value && !fileProblem.value && !loading.value && !uploading.value && !props.serviceBusy))
const progressPercent = computed(() => {
  if (!file.value?.size) return 0
  return Math.min(100, Math.floor(progress.value / file.value.size * 100))
})
let pending = null
let defaultPath = ''
let unmounted = false

// Prevent the browser from opening a JAR dropped outside the dialog while it is open.
function preventFileDrop(event) {
  if (Array.from(event?.dataTransfer?.types ?? []).includes('Files')) event.preventDefault()
}

onMounted(async () => {
  window.addEventListener?.('dragover', preventFileDrop)
  window.addEventListener?.('drop', preventFileDrop)
  try {
    current.value = await props.request(endpoint.value)
    targetPath.value = current.value.path ?? ''
    defaultPath = targetPath.value
  } catch (cause) {
    if (cause.status !== 404) metadataError.value = cause.message
  } finally {
    loading.value = false
  }
})

function applyFile(selected) {
  if (!selected) return
  file.value = selected
  error.value = ''
  notice.value = ''
  progress.value = 0
  processing.value = false
  if (!targetPath.value || targetPath.value === defaultPath) {
    defaultPath = current.value?.path ?? selected.name ?? ''
    targetPath.value = defaultPath
  }
}

function chooseFile(event) {
  applyFile(event.target.files?.[0] ?? null)
}

function clearSelectedFile() {
  if (uploading.value || restarting.value) return
  file.value = null
  error.value = ''
  notice.value = ''
  progress.value = 0
  processing.value = false
  if (fileInput.value) fileInput.value.value = ''
}

async function resetForReupload() {
  if (restarting.value) return
  result.value = null
  error.value = ''
  notice.value = ''
  progress.value = 0
  processing.value = false
  file.value = null
  if (fileInput.value) fileInput.value.value = ''
  try {
    current.value = await props.request(endpoint.value)
    targetPath.value = current.value.path ?? ''
  } catch { /* 沿用已读取的目标路径 */ }
  defaultPath = targetPath.value
}

function onDragOver(event) {
  if (loading.value || uploading.value || restarting.value || props.serviceBusy || result.value) return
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
  if (loading.value || uploading.value || restarting.value || props.serviceBusy || result.value) return
  const dropped = Array.from(event?.dataTransfer?.files ?? [])
  if (!dropped.length) return
  if (dropped.length !== 1) {
    error.value = '一次只能上传一个 JAR 文件，请只拖入一个文件。'
    return
  }
  if (!/\.jar$/i.test(dropped[0].name)) {
    error.value = '请选择 .jar 文件。'
    return
  }
  if (fileInput.value) fileInput.value.value = ''
  applyFile(dropped[0])
}

function setUploading(value) {
  uploading.value = value
  emit('uploading-change', value)
}

function startUpload() {
  if (!canSubmitUpload.value) return
  error.value = ''
  notice.value = ''
  const path = targetPath.value
  if (fileProblem.value || !/\.jar$/i.test(path) ||
    path.split('/').some(part => !part || part === '.' || part === '..' || /^\.env/i.test(part))) {
    error.value = '请选择 .jar 文件，并填写有效的目标相对路径。'
    return
  }
  const chosen = file.value
  progress.value = 0
  processing.value = false
  const xhr = new XMLHttpRequest()
  pending = xhr
  function finish() {
    if (pending !== xhr) return false
    pending = null
    setUploading(false)
    return true
  }
  xhr.upload.onprogress = event => {
    if (pending !== xhr || !event.lengthComputable || !event.total) return
    progress.value = Math.min(chosen.size, Math.floor(event.loaded / event.total * chosen.size))
  }
  xhr.upload.onload = () => {
    if (pending !== xhr) return
    progress.value = chosen.size
    processing.value = true
  }
  xhr.onload = () => {
    if (!finish()) return
    if (xhr.status === 200 && xhr.response?.sha256) {
      result.value = xhr.response
      emit('uploaded', result.value)
      return
    }
    error.value = xhr.response?.error ||
      (xhr.status === 413 ? '文件过大，请检查面板和反向代理的上传限制。' : `上传失败（${xhr.status}），请重试。`)
    if (xhr.status === 401) error.value = '登录状态已失效，请重新登录后上传。'
  }
  xhr.onerror = xhr.ontimeout = () => {
    if (finish()) error.value = '上传连接已中断。请核对服务器上的目标文件后重试。'
  }
  xhr.onabort = () => {
    if (!finish() || unmounted) return
    error.value = ''
    notice.value = xhr.userCancel
      ? '已取消上传请求；若文件已传完，服务端可能已完成替换，请核对目标 JAR。'
      : '上传已中止，请核对目标 JAR 后再试。'
  }
  const body = new FormData()
  body.append('file', chosen)
  setUploading(true)
  try {
    xhr.open('POST', `${endpoint.value}?path=${encodeURIComponent(path)}`)
    xhr.responseType = 'json'
    xhr.send(body)
  } catch (cause) {
    finish()
    error.value = cause.message
  }
}

function cancelUpload() {
  const xhr = pending
  if (!xhr || !uploading.value) return
  if (processing.value && !window.confirm('文件已传完，服务端可能正在校验或写入 JAR。取消请求不能保证停止替换，确定仍要取消吗？')) return
  xhr.userCancel = true
  xhr.abort()
}

function requestClose() {
  if (restarting.value) return
  if (uploading.value && !window.confirm('JAR 上传或校验仍在进行，确定关闭？若文件已传完，请稍后核对目标文件。')) return
  pending?.abort()
  emit('close')
}

async function restartNow() {
  if (!result.value?.canRestart || result.value.warning || restarting.value || props.serviceBusy) return
  restarting.value = true
  error.value = ''
  try {
    const { path, sha256 } = result.value
    await props.restart(props.service, { path, sha256 })
    if (!unmounted) emit('close')
  } catch (cause) {
    if (!unmounted) error.value = cause.message
  } finally {
    restarting.value = false
  }
}

onBeforeUnmount(() => {
  unmounted = true
  window.removeEventListener?.('dragover', preventFileDrop)
  window.removeEventListener?.('drop', preventFileDrop)
  pending?.abort()
})
</script>

<template>
  <OpsDialog labelledby="jar-upload-title" :busy="restarting" @close="requestClose">
    <section class="modal-section jar-upload" :class="{ 'is-dragging': dragging }"
      @dragenter.prevent="onDragOver" @dragover.prevent="onDragOver" @dragleave.prevent="onDragLeave" @drop.prevent="onDrop">
      <div class="modal-heading">
        <h2 id="jar-upload-title">{{ result ? 'JAR 上传完成' : '上传 JAR' }}</h2>
        <button type="button" class="icon-button" aria-label="关闭上传对话框" :disabled="restarting" @click="requestClose">
          <UiIcon name="close" />
        </button>
      </div>

      <template v-if="result">
        <p v-if="result.warning" class="notice notice-error" role="alert">JAR 已写入。{{ result.warning }}</p>
        <p v-else-if="result.canRestart" class="notice notice-success" role="status">JAR 已替换，重启后生效。</p>
        <p v-else class="notice notice-success" role="status">JAR 已写入。请核对 APP_JAR 和运行中的进程，再手动重启。</p>
        <dl class="jar-details">
          <dt>目标路径</dt><dd>{{ result.path }}</dd>
          <dt>大小</dt><dd>{{ formatBytes(result.size) }}</dd>
          <dt>SHA-256 前 12 位</dt><dd><code>{{ result.sha256.slice(0, 12) }}</code></dd>
          <dt>备份</dt><dd>{{ result.backup ? '上一版已备份' : '无旧文件' }}</dd>
        </dl>
        <p v-if="error" class="notice notice-error" role="alert">{{ error }}</p>
        <div class="modal-actions">
          <a v-if="result.jobId" class="notice-action" :href="activityJobPath(result.jobId)"
            @click.exact.prevent="emit('navigate', activityJobPath(result.jobId))">查看上传记录</a>
          <button type="button" class="notice-action jar-reupload-action" :disabled="restarting" @click="resetForReupload">重新上传 JAR</button>
          <button type="button" class="button button-secondary" :disabled="restarting" @click="requestClose">稍后</button>
          <button type="button" class="button button-primary" :disabled="!result.canRestart || Boolean(result.warning) || restarting || serviceBusy" @click="restartNow">
            {{ restarting ? '正在提交…' : '立即重启' }}
          </button>
        </div>
      </template>

      <template v-else>
        <p v-if="loading" class="confirm-copy" role="status">正在读取当前 JAR…</p>
        <dl v-else-if="current?.path" class="jar-details">
          <dt>当前 JAR</dt><dd>{{ current.path }}</dd>
          <dt>大小</dt><dd>{{ formatBytes(current.size) }}</dd>
          <dt>修改时间</dt><dd>{{ new Date(current.modified).toLocaleString('zh-CN') }}</dd>
        </dl>
        <p v-else class="confirm-copy">{{ metadataError ? `${metadataError}。可手动指定目标路径。` : '未找到 JAR，请指定目标路径。' }}</p>

        <form class="create-form" @submit.prevent="startUpload">
          <input ref="fileInput" id="jar-upload-file" class="sr-only" type="file" accept=".jar" :disabled="loading || uploading || serviceBusy" autofocus @change="chooseFile" />
          <label for="jar-upload-file" class="frontend-dropzone jar-dropzone" :class="{ 'is-dragging': dragging, 'is-disabled': loading || uploading || serviceBusy, 'is-compact': Boolean(file) }">
            <strong>{{ dragging ? '松开即可选择该 JAR 文件' : file ? '点击或拖入其他 JAR 以替换' : '点击选择，或将 JAR 文件拖到此处' }}</strong>
            <span v-if="!file">只接受 .jar 文件；上传会覆盖同路径的 JAR。</span>
          </label>
          <div v-if="file" class="frontend-file-card">
            <div class="frontend-file-meta">
              <span class="jar-file-badge" aria-hidden="true">JAR</span>
              <strong>{{ file.name }}</strong>
              <span>{{ formatBytes(file.size) }}</span>
              <span v-if="!fileProblem" class="jar-file-ready">已就绪</span>
            </div>
            <button class="button button-secondary button-small" type="button" :disabled="uploading || restarting" @click="clearSelectedFile">移除文件</button>
          </div>
          <label for="jar-upload-path">目标相对路径</label>
          <input id="jar-upload-path" v-model="targetPath" class="path-input" type="text" placeholder="lib/app.jar"
            aria-describedby="jar-upload-path-hint" spellcheck="false" :disabled="loading || uploading" required />
          <p id="jar-upload-path-hint" class="field-hint">上传会覆盖同路径的 JAR。下次启动使用内置脚本解析到的路径。</p>
          <div v-if="uploading" class="frontend-progress-box" role="status" aria-live="polite">
            <div class="frontend-progress-head">
              <span>{{ processing ? '文件已传完，正在校验和写入…' : '正在上传 JAR…' }}</span>
              <span v-if="!processing">{{ progressPercent }}%</span>
            </div>
            <progress id="jar-upload-progress" class="frontend-progress" :class="{ 'is-indeterminate': processing }" :max="file.size || 1" :value="processing ? undefined : progress" aria-label="JAR 上传进度"></progress>
            <p class="field-hint">{{ progressText }}</p>
          </div>
          <p v-if="notice" class="notice notice-info" role="status">{{ notice }}</p>
          <p v-if="error || fileProblem" class="notice notice-error" role="alert">{{ error || fileProblem }}</p>
          <div class="modal-actions">
            <button v-if="uploading" type="button" class="button button-secondary" @click="cancelUpload">取消上传</button>
            <button v-else type="button" class="button button-secondary" @click="requestClose">取消</button>
            <button class="button button-primary" type="submit" :disabled="!canSubmitUpload">{{ uploading ? '正在上传…' : '上传' }}</button>
          </div>
        </form>
      </template>
    </section>
  </OpsDialog>
</template>
