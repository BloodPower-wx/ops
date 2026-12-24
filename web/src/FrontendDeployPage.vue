<script setup>
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'

const props = defineProps({ request: { type: Function, required: true } })

const targets = ref([])
const selectedId = ref('')
const info = ref(null)
const loading = ref(true)
const detailLoading = ref(false)
const loadError = ref('')
const file = shallowRef(null)
const fileInput = ref(null)
const uploadError = ref('')
const uploading = ref(false)
const progress = ref(0)
const processing = ref(false)
const result = ref(null)
let pendingUpload = null
let unmounted = false

const maxBytes = computed(() => info.value?.maxUploadBytes ?? 0)

function formatBytes(value) {
  const bytes = Number(value) || 0
  if (bytes >= 1048576) return `${(bytes / 1048576).toFixed(1)} MiB`
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${bytes} 字节`
}

function formatDate(value) {
  return value ? new Date(value).toLocaleString('zh-CN') : '—'
}

async function loadTargets({ quiet = false } = {}) {
  if (!quiet) loading.value = true
  try {
    const data = await props.request('/api/frontend/targets')
    targets.value = Array.isArray(data?.targets) ? data.targets : []
    if (!targets.value.some(target => target.serviceId === selectedId.value)) {
      selectedId.value = targets.value[0]?.serviceId ?? ''
    }
    loadError.value = ''
    if (selectedId.value) await loadInfo({ quiet })
    else info.value = null
  } catch (cause) {
    if (!quiet) loadError.value = cause.message
  } finally {
    if (!quiet) loading.value = false
  }
}

async function loadInfo({ quiet = false } = {}) {
  const id = selectedId.value
  if (!id) { info.value = null; return }
  if (!quiet) detailLoading.value = true
  try {
    const data = await props.request(`/api/services/${encodeURIComponent(id)}/frontend`)
    if (id === selectedId.value && data?.serviceId === id) info.value = data
    loadError.value = ''
  } catch (cause) {
    loadError.value = cause.message
  } finally {
    if (!quiet && id === selectedId.value) detailLoading.value = false
  }
}

function resetUpload() {
  file.value = null
  uploadError.value = ''
  result.value = null
  progress.value = 0
  processing.value = false
  if (fileInput.value) fileInput.value.value = ''
}

function changeTarget() {
  resetUpload()
  void loadInfo()
}

function validateSelection() {
  if (!file.value) return '请选择 ZIP 文件。'
  if (!/\.zip$/i.test(file.value.name)) return '请选择 .zip 格式的前端构建包。'
  if (maxBytes.value && file.value.size > maxBytes.value) return `ZIP 超过上传上限（${formatBytes(maxBytes.value)}）。`
  return ''
}

function chooseFile(event) {
  file.value = event.target.files?.[0] ?? null
  result.value = null
  progress.value = 0
  processing.value = false
  uploadError.value = file.value ? validateSelection() : ''
}

function startUpload() {
  if (uploading.value || !selectedId.value) return
  const problem = validateSelection()
  if (problem) { uploadError.value = problem; return }
  uploadError.value = ''
  result.value = null
  progress.value = 0
  processing.value = false
  const chosen = file.value
  const endpoint = `/api/services/${encodeURIComponent(selectedId.value)}/frontend`
  const xhr = new XMLHttpRequest()
  pendingUpload = xhr
  function finish() {
    if (pendingUpload !== xhr) return false
    pendingUpload = null
    uploading.value = false
    processing.value = false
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
    if (xhr.status === 200 && xhr.response?.path) {
      result.value = xhr.response
      uploadError.value = ''
      file.value = null
      if (fileInput.value) fileInput.value.value = ''
      void loadInfo({ quiet: true })
      void loadTargets({ quiet: true })
      return
    }
    if (xhr.status === 401) uploadError.value = '登录状态已失效，请重新登录后上传。'
    else uploadError.value = xhr.response?.error ||
      (xhr.status === 413 ? 'ZIP 超过上传上限，请检查面板或反向代理的上传限制。' : `发布失败（${xhr.status}），请重试。`)
  }
  xhr.onerror = xhr.ontimeout = () => {
    if (finish()) uploadError.value = '上传连接已中断，请检查网络后重试。'
  }
  xhr.onabort = () => { finish() }
  const body = new FormData()
  body.append('file', chosen)
  uploading.value = true
  try {
    xhr.open('POST', endpoint)
    xhr.responseType = 'json'
    xhr.send(body)
  } catch (cause) {
    finish()
    uploadError.value = cause.message
  }
}

function refreshAll() {
  if (uploading.value) return
  void loadTargets({ quiet: true })
}

onMounted(() => { if (!unmounted) void loadTargets() })
onBeforeUnmount(() => {
  unmounted = true
  pendingUpload?.abort()
})
</script>

<template>
  <main class="workspace-main frontend-page" aria-labelledby="workspace-title">
    <section class="frontend-intro">
      <div>
        <h2>前端静态文件发布</h2>
        <p>上传前端构建产物 ZIP，面板会先备份当前目录，再把新内容解压到 <code>&lt;应用目录&gt;/front/dist</code>。</p>
      </div>
      <button class="button button-secondary button-small" type="button" :disabled="loading || detailLoading || uploading" @click="refreshAll">刷新</button>
    </section>

    <div v-if="loadError" class="notice notice-error" role="alert">{{ loadError }}</div>
    <p v-if="loading" class="frontend-empty" role="status">正在读取可发布的项目…</p>
    <p v-else-if="!loadError && !targets.length" class="frontend-empty">暂无可发布前端的项目。请先在「应用管理」中登记内置管理的应用。</p>

    <template v-else>
      <section class="frontend-panel">
        <div class="frontend-panel-head">
          <div>
            <h3>1. 选择项目</h3>
            <p>目标目录固定为项目下的 <code>front/dist</code>。</p>
          </div>
          <select id="frontend-target" v-model="selectedId" class="frontend-select" :disabled="uploading" aria-label="选择项目" @change="changeTarget">
            <option v-for="target in targets" :key="target.serviceId" :value="target.serviceId">
              {{ target.groupName ? target.groupName + ' / ' : '' }}{{ target.serviceName }}
            </option>
          </select>
        </div>
        <dl v-if="info" class="frontend-summary">
          <div><dt>项目目录</dt><dd><code>{{ info.appDir }}</code></dd></div>
          <div><dt>发布目录</dt><dd><code>{{ info.relativePath }}</code></dd></div>
          <div>
            <dt>当前版本</dt>
            <dd>{{ info.distExists ? `${info.fileCount} 个文件 · ${formatBytes(info.size)} · ${formatDate(info.distModified)}` : '尚未发布' }}</dd>
          </div>
        </dl>
        <p v-else-if="detailLoading" class="field-hint" role="status">正在读取当前版本…</p>
      </section>

      <section class="frontend-panel">
        <div class="frontend-panel-head">
          <div>
            <h3>2. 上传 ZIP 并更新</h3>
            <p>ZIP 根目录需包含 <code>index.html</code>；直接压缩 dist 目录内容，或压缩 dist 文件夹均可。旧版本会重命名为 <code>distYYYYMMDDHHMMSS</code> 保留在 front 目录。</p>
          </div>
        </div>
        <form class="frontend-upload" @submit.prevent="startUpload">
          <input ref="fileInput" id="frontend-zip" type="file" accept=".zip,application/zip" :disabled="uploading" @change="chooseFile" />
          <p v-if="file" class="field-hint">{{ file.name }} · {{ formatBytes(file.size) }}</p>
          <template v-if="uploading">
            <progress :max="file?.size || 1" :value="progress"></progress>
            <p class="field-hint">{{ processing ? '文件已传完，正在校验并替换…' : `已上传 ${formatBytes(progress)} / ${formatBytes(file?.size || 0)}` }}</p>
          </template>
          <p v-if="uploadError" class="notice notice-error" role="alert">{{ uploadError }}</p>
          <div class="frontend-actions">
            <button class="button button-primary" type="submit" :disabled="!file || uploading">{{ uploading ? '正在发布…' : '上传并更新' }}</button>
          </div>
        </form>
        <div v-if="result" class="notice notice-success" role="status">
          <span>
            已更新 <code>{{ result.path }}</code>（{{ result.files }} 个文件，{{ formatBytes(result.size) }}）<template v-if="result.backup">，旧版本已备份为 <code>{{ result.backup }}</code></template><template v-if="result.pruned">，并清理了 {{ result.pruned }} 个更早的历史版本</template>。
          </span>
        </div>
        <p v-if="result?.warning" class="notice notice-error" role="alert">{{ result.warning }}</p>
      </section>

      <section class="frontend-panel">
        <div class="frontend-panel-head">
          <div>
            <h3>历史版本</h3>
            <p>front 目录下保留的旧版本目录，最多保留最近 20 个；更早的会在发布成功后自动清理。</p>
          </div>
        </div>
        <p v-if="!info?.backups?.length" class="field-hint">暂无历史版本。</p>
        <ul v-else class="frontend-backups">
          <li v-for="backup in info.backups" :key="backup.name">
            <code>{{ backup.name }}</code><span>{{ formatDate(backup.modified) }}</span>
          </li>
        </ul>
      </section>
    </template>
  </main>
</template>
