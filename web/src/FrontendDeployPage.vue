<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['uploading-change', 'unauthorized'])

const targets = ref([])
const selectedId = ref('')
const info = ref(null)
const maxUploadBytes = ref(0)
const loading = ref(true)
const refreshing = ref(false)
const detailLoading = ref(false)
const loadError = ref('')
const detailError = ref('')
const keyword = ref('')
const kindFilter = ref('all')
const file = shallowRef(null)
const fileInput = ref(null)
const uploadError = ref('')
const uploadNotice = ref('')
const uploading = ref(false)
const progress = ref(0)
const uploadSize = ref(0)
const processing = ref(false)
const dragging = ref(false)
const result = ref(null)
const showAdd = ref(false)
const addBusy = ref(false)
const addError = ref('')
const addDraft = ref({ name: '', dir: '' })
const deleteBusy = ref(false)
const deleteTargetId = ref('')
const deleteError = ref('')
let pendingUpload = null
let targetRequestId = 0
let detailRequestId = 0
let targetController = null
let detailController = null
let unmounted = false

const selectedTarget = computed(() => targets.value.find(target => target.targetId === selectedId.value) ?? null)
const maxBytes = computed(() => maxUploadBytes.value || info.value?.maxUploadBytes || 0)
const selectedDetailReady = computed(() => Boolean(
  selectedTarget.value && info.value && info.value.targetId === selectedId.value &&
  !detailLoading.value && !detailError.value
))
const fileProblem = computed(() => (file.value ? validateSelection() : ''))
const canSubmitUpload = computed(() => Boolean(
  file.value && !fileProblem.value && !uploading.value && selectedDetailReady.value
))
const progressPercent = computed(() => {
  if (!uploadSize.value) return 0
  return Math.min(100, Math.floor(progress.value / uploadSize.value * 100))
})
const filteredTargets = computed(() => {
  const query = keyword.value.trim().toLowerCase()
  return targets.value.filter(target => {
    if (kindFilter.value !== 'all' && target.kind !== kindFilter.value) return false
    if (!query) return true
    return [target.name, target.serviceName, target.groupName, target.dir]
      .filter(Boolean).some(value => String(value).toLowerCase().includes(query))
  })
})

function formatBytes(value) {
  const bytes = Number(value) || 0
  if (bytes >= 1073741824) return `${(bytes / 1073741824).toFixed(1)} GiB`
  if (bytes >= 1048576) return `${(bytes / 1048576).toFixed(1)} MiB`
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${bytes} 字节`
}

function formatDate(value) {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString('zh-CN')
}

function isAbortError(cause) {
  return cause?.name === 'AbortError'
}

function infoEndpoint(target) {
  return target?.kind === 'custom'
    ? `/api/frontend/custom/${encodeURIComponent(target.targetId)}`
    : `/api/services/${encodeURIComponent(target?.serviceId ?? '')}/frontend`
}

function deployEndpoint(target) {
  return target?.kind === 'custom'
    ? `/api/frontend/custom/${encodeURIComponent(target.targetId)}/deploy`
    : `/api/services/${encodeURIComponent(target?.serviceId ?? '')}/frontend`
}

function targetLabel(target) {
  if (!target) return ''
  if (target.kind === 'custom') return `手动 · ${target.name}`
  return `${target.groupName ? target.groupName + ' / ' : ''}${target.name}`
}

function clearDetail() {
  detailRequestId += 1
  detailController?.abort()
  detailController = null
  info.value = null
  detailError.value = ''
  detailLoading.value = false
}

function resetUpload() {
  file.value = null
  uploadError.value = ''
  uploadNotice.value = ''
  result.value = null
  progress.value = 0
  uploadSize.value = 0
  processing.value = false
  dragging.value = false
  if (fileInput.value) fileInput.value.value = ''
}

async function loadInfo({ quiet = false } = {}) {
  const target = selectedTarget.value
  const id = selectedId.value
  const reqId = ++detailRequestId
  detailController?.abort()
  if (!target || !id) { clearDetail(); return false }
  const controller = new AbortController()
  detailController = controller
  if (info.value?.targetId !== id) info.value = null
  detailError.value = ''
  if (!quiet) detailLoading.value = true
  try {
    const data = await props.request(infoEndpoint(target), { signal: controller.signal })
    if (unmounted || controller.signal.aborted || reqId !== detailRequestId || id !== selectedId.value) return false
    if (data?.targetId !== id) {
      info.value = null
      detailError.value = '返回的目标详情与所选项目不一致，请重新读取。'
      return false
    }
    info.value = data
    detailError.value = ''
    if (Number(data?.maxUploadBytes) > 0 && !maxUploadBytes.value) maxUploadBytes.value = Number(data.maxUploadBytes)
    return true
  } catch (cause) {
    if (isAbortError(cause) || unmounted || reqId !== detailRequestId || id !== selectedId.value) return false
    info.value = null
    detailError.value = cause?.message || '读取目标详情失败。'
    return false
  } finally {
    if (!quiet && reqId === detailRequestId && !unmounted) detailLoading.value = false
  }
}

async function loadTargets({ quiet = false, reportError = false } = {}) {
  const reqId = ++targetRequestId
  targetController?.abort()
  const controller = new AbortController()
  targetController = controller
  if (!quiet) loading.value = true
  try {
    const data = await props.request('/api/frontend/targets', { signal: controller.signal })
    if (unmounted || controller.signal.aborted || reqId !== targetRequestId) return false
    const list = Array.isArray(data?.targets) ? data.targets : []
    targets.value = list
    if (Number(data?.maxUploadBytes) > 0) maxUploadBytes.value = Number(data.maxUploadBytes)
    loadError.value = ''
    if (!quiet) loading.value = false
    const previousId = selectedId.value
    if (!list.some(target => target.targetId === selectedId.value)) {
      selectedId.value = list[0]?.targetId ?? ''
    }
    if (selectedId.value !== previousId) resetUpload()
    if (selectedId.value) await loadInfo({ quiet })
    else clearDetail()
    return true
  } catch (cause) {
    if (isAbortError(cause) || unmounted || reqId !== targetRequestId) return false
    if (!quiet || reportError) loadError.value = cause?.message || '读取前端项目列表失败。'
    return false
  } finally {
    if (!quiet && reqId === targetRequestId && !unmounted) loading.value = false
  }
}

async function refreshAll() {
  if (uploading.value || loading.value || refreshing.value) return
  refreshing.value = true
  deleteError.value = ''
  try {
    await loadTargets({ quiet: true, reportError: true })
  } finally {
    if (!unmounted) refreshing.value = false
  }
}

function selectTarget(id) {
  if (uploading.value || deleteBusy.value || id === selectedId.value) return
  selectedId.value = id
  deleteError.value = ''
  resetUpload()
  void loadInfo()
}

function goUpload(id) {
  if (uploading.value || deleteBusy.value) return
  if (id !== selectedId.value) selectTarget(id)
  nextTick(() => {
    if (typeof document !== 'undefined') {
      document.getElementById('frontend-upload-panel')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
    }
  })
}

function clearFilters() {
  keyword.value = ''
  kindFilter.value = 'all'
}

function validateSelection() {
  if (!file.value) return '请选择 ZIP 文件。'
  if (!/\.zip$/i.test(file.value.name)) return '请选择 .zip 格式的前端构建包。'
  if (!Number.isFinite(file.value.size) || file.value.size <= 0) return 'ZIP 文件为空或大小无效，请重新导出构建包。'
  if (maxBytes.value && file.value.size > maxBytes.value) return `ZIP 超过上传上限（${formatBytes(maxBytes.value)}）。`
  return ''
}

function applyFile(nextFile) {
  if (uploading.value) return
  file.value = nextFile || null
  result.value = null
  uploadNotice.value = ''
  uploadError.value = ''
  progress.value = 0
  processing.value = false
}

function chooseFile(event) {
  applyFile(event.target?.files?.[0] ?? null)
}

function clearSelectedFile() {
  if (uploading.value) return
  applyFile(null)
  if (fileInput.value) fileInput.value.value = ''
}

function onDragOver(event) {
  if (uploading.value) return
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
  if (uploading.value) return
  const dropped = Array.from(event?.dataTransfer?.files ?? [])
  if (!dropped.length) return
  if (dropped.length !== 1) {
    uploadError.value = '一次只能上传一个 ZIP 文件，请只拖入一个文件。'
    return
  }
  if (fileInput.value) fileInput.value.value = ''
  applyFile(dropped[0])
}

function setUploading(value) {
  if (uploading.value === value) return
  uploading.value = value
  emit('uploading-change', value)
}

function describeUploadFailure(xhr, body) {
  const serverMessage = typeof body?.error === 'string' && body.error.trim() ? body.error.trim() : ''
  if (xhr.status === 401) return '登录状态已失效，请重新登录后再上传。'
  if (xhr.status === 403) {
    return serverMessage && /[一-龥]/.test(serverMessage)
      ? serverMessage
      : '请求来源校验未通过（403），请检查访问地址是否与 server.public_origin 一致，以及反向代理是否正确转发 Origin。'
  }
  if (xhr.status === 413) {
    return serverMessage || 'ZIP 超过上传上限，请检查面板 server.max_upload_bytes 或反向代理 client_max_body_size 限制。'
  }
  if (xhr.status === 502 || xhr.status === 503 || xhr.status === 504) {
    return `网关暂时无法响应（${xhr.status}）。若服务端已开始发布，请先点击「刷新」核对当前版本，确认未更新后再重试。`
  }
  if (xhr.status === 200) return '服务器返回了无法识别的响应格式，请先点击「刷新」核对当前版本，确认是否已发布成功。'
  return serverMessage || `发布失败（${xhr.status || '未知状态'}），请稍后重试。`
}

function startUpload() {
  const target = selectedTarget.value
  if (uploading.value || !target) return
  if (!selectedDetailReady.value) {
    uploadError.value = detailError.value || '正在读取目标目录信息，请稍候或点击重试后再上传。'
    return
  }
  const problem = validateSelection()
  if (problem) { uploadError.value = problem; return }
  uploadError.value = ''
  uploadNotice.value = ''
  result.value = null
  progress.value = 0
  processing.value = false
  const chosen = file.value
  const endpoint = deployEndpoint(target)
  const xhr = new XMLHttpRequest()
  pendingUpload = xhr
  uploadSize.value = chosen.size
  function finish() {
    if (pendingUpload !== xhr) return false
    pendingUpload = null
    processing.value = false
    setUploading(false)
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
    if (xhr.status === 200 && body?.path) {
      result.value = body
      uploadError.value = ''
      progress.value = 0
      uploadSize.value = 0
      file.value = null
      if (fileInput.value) fileInput.value.value = ''
      void loadTargets({ quiet: true, reportError: true })
      return
    }
    uploadError.value = describeUploadFailure(xhr, body)
    if (xhr.status === 401) emit('unauthorized')
  }
  xhr.onerror = () => {
    if (!finish()) return
    uploadError.value = '上传连接中断，未能收到服务器确认。若文件已传完，服务端可能仍在发布，请先点击「刷新」核对当前版本后再重试。'
  }
  xhr.ontimeout = () => {
    if (!finish()) return
    uploadError.value = '上传请求超时，服务端可能仍在处理。请先点击「刷新」核对当前版本，确认未更新后再重试。'
  }
  xhr.onabort = () => {
    if (!finish() || unmounted) return
    uploadError.value = ''
    uploadNotice.value = xhr.userCancel
      ? '已取消上传请求；若文件已传完，服务端可能已完成替换，请点击「刷新」核对当前版本。'
      : '上传已中止，请刷新核对当前版本后再试。'
  }
  const body = new FormData()
  body.append('file', chosen)
  setUploading(true)
  try {
    xhr.open('POST', endpoint)
    xhr.responseType = 'json'
    xhr.send(body)
  } catch (cause) {
    finish()
    uploadError.value = cause?.message || '无法发起上传请求，请稍后重试。'
  }
}

function cancelUpload() {
  const xhr = pendingUpload
  if (!xhr || !uploading.value) return
  if (processing.value && !window.confirm('文件已传完，服务端可能正在校验或替换目录。取消请求不能保证停止替换，确定仍要取消吗？取消后请点击「刷新」核对当前版本。')) return
  xhr.userCancel = true
  xhr.abort()
}

async function createCustomTarget() {
  if (addBusy.value || uploading.value) return
  const name = addDraft.value.name.trim()
  const dir = addDraft.value.dir.trim()
  if (!name || Array.from(name).length > 64) { addError.value = '请填写 1 到 64 个字符的前端名称。'; return }
  if (!dir) { addError.value = '请填写服务器上的绝对目录，例如 /data/www/admin/dist。'; return }
  if (!dir.startsWith('/')) { addError.value = '服务器目录需填写以 / 开头的绝对路径，例如 /data/www/admin/dist。'; return }
  addBusy.value = true
  addError.value = ''
  try {
    const created = await props.request('/api/frontend/custom', {
      method: 'POST',
      body: JSON.stringify({ name, dir }),
    })
    if (unmounted) return
    addDraft.value = { name: '', dir: '' }
    showAdd.value = false
    deleteError.value = ''
    keyword.value = ''
    kindFilter.value = 'all'
    selectedId.value = created?.targetId ?? ''
    resetUpload()
    await loadTargets({ quiet: true, reportError: true })
  } catch (cause) {
    if (!unmounted) addError.value = cause?.message || '保存前端地址失败。'
  } finally {
    addBusy.value = false
  }
}

async function deleteCustomTarget(target = selectedTarget.value) {
  if (!target || target.kind !== 'custom' || deleteBusy.value || uploading.value) return
  if (!window.confirm(`移除前端地址「${target.name}」？\n目录：${target.dir}\n\n只删除登记，不会删除服务器上的目录和文件。`)) return
  deleteBusy.value = true
  deleteTargetId.value = target.targetId
  deleteError.value = ''
  try {
    await props.request(`/api/frontend/custom/${encodeURIComponent(target.targetId)}`, { method: 'DELETE' })
    if (unmounted) return
    if (selectedId.value === target.targetId) {
      selectedId.value = ''
      resetUpload()
    }
    await loadTargets({ quiet: true, reportError: true })
  } catch (cause) {
    if (!unmounted) deleteError.value = cause?.message || '移除前端地址失败。'
  } finally {
    deleteBusy.value = false
    deleteTargetId.value = ''
  }
}

function warnBeforeUnload(event) {
  if (!uploading.value) return
  event.preventDefault?.()
  event.returnValue = ''
}

onMounted(() => {
  window.addEventListener?.('beforeunload', warnBeforeUnload)
  void loadTargets()
})
onBeforeUnmount(() => {
  unmounted = true
  window.removeEventListener?.('beforeunload', warnBeforeUnload)
  targetController?.abort()
  detailController?.abort()
  pendingUpload?.abort()
  if (uploading.value) setUploading(false)
})
</script>

<template>
  <main class="workspace-main frontend-page" aria-labelledby="workspace-title">
    <section class="frontend-intro">
      <div>
        <h2>前端静态文件发布</h2>
        <p>从下方前端项目列表选择目标，上传构建产物 ZIP 后先备份旧目录再替换。内置应用固定更新 <code>&lt;应用目录&gt;/front/dist</code>，其他位置可新增手动地址。</p>
      </div>
      <button class="button button-secondary" type="button" :disabled="loading || refreshing || uploading" @click="refreshAll">{{ refreshing ? '正在刷新…' : '刷新' }}</button>
    </section>

    <section class="frontend-panel" aria-labelledby="frontend-list-title">
      <div class="frontend-panel-head">
        <div>
          <h3 id="frontend-list-title">1. 前端项目列表 <span class="frontend-count">{{ targets.length }}</span></h3>
          <p>点击项目行或「选择发布」指定本次上传目标；手动地址可在行内移除，仅删除登记不影响服务器文件。</p>
        </div>
        <div class="frontend-panel-actions">
          <input v-model="keyword" class="frontend-search" type="search" placeholder="搜索名称、分组或目录" aria-label="搜索前端项目" />
          <select v-model="kindFilter" class="frontend-kind-filter" aria-label="按类型筛选前端项目">
            <option value="all">全部类型</option>
            <option value="service">内置应用</option>
            <option value="custom">手动地址</option>
          </select>
          <button class="button button-secondary" type="button" :disabled="uploading || deleteBusy" @click="showAdd = !showAdd; addError = ''">{{ showAdd ? '收起表单' : '新增地址' }}</button>
        </div>
      </div>

      <form v-if="showAdd" class="frontend-add-form" @submit.prevent="createCustomTarget">
        <div class="frontend-add-fields">
          <label for="frontend-custom-name">名称</label>
          <input id="frontend-custom-name" v-model="addDraft.name" type="text" placeholder="例如：管理后台前端" :disabled="addBusy || uploading" />
          <label for="frontend-custom-dir">服务器目录</label>
          <input id="frontend-custom-dir" v-model="addDraft.dir" type="text" placeholder="/data/www/admin/dist" spellcheck="false" :disabled="addBusy || uploading" />
        </div>
        <p class="field-hint">名称 1–64 个字符；目录须为至少两级的绝对路径，上级目录已存在。不能选系统目录、应用目录或其上级、脚本目录、面板/数据库目录，也不能与已有前端目录重叠。</p>
        <p v-if="addError" class="notice notice-error" role="alert"><span>{{ addError }}</span></p>
        <div class="frontend-form-actions">
          <button class="button button-primary" type="submit" :disabled="addBusy || uploading">{{ addBusy ? '正在保存…' : '保存地址' }}</button>
          <button class="button button-secondary" type="button" :disabled="addBusy" @click="showAdd = false; addError = ''">取消</button>
        </div>
      </form>

      <div v-if="loadError" class="notice notice-error" role="alert">
        <span>{{ loadError }}</span>
        <button class="notice-action" type="button" :disabled="refreshing || uploading" @click="refreshAll">重试</button>
      </div>
      <div v-if="deleteError" class="notice notice-error" role="alert">
        <span>{{ deleteError }}</span>
        <button class="notice-action" type="button" @click="deleteError = ''">关闭</button>
      </div>

      <p v-if="loading" class="frontend-status-text" role="status">正在读取前端项目列表…</p>
      <template v-else>
        <div v-if="targets.length" class="frontend-table-wrap">
          <table class="frontend-table">
            <thead>
              <tr>
                <th class="col-name">项目名称</th>
                <th class="col-kind">类型</th>
                <th class="col-dir">发布目录</th>
                <th class="col-state">发布状态</th>
                <th class="col-ops">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-if="!filteredTargets.length">
                <td colspan="5" class="frontend-table-empty">
                  没有匹配的前端项目。<button class="button button-plain button-small" type="button" @click="clearFilters">清除筛选</button>
                </td>
              </tr>
              <template v-else>
                <tr v-for="target in filteredTargets" :key="target.targetId" :class="{ 'is-selected': target.targetId === selectedId }" @click="selectTarget(target.targetId)">
                  <td>
                    <div class="frontend-project-name"><strong>{{ target.name }}</strong><span v-if="target.targetId === selectedId" class="frontend-current-mark">当前</span></div>
                    <p v-if="target.kind === 'service' && target.groupName" class="frontend-project-sub">{{ target.groupName }}</p>
                  </td>
                  <td><span class="frontend-tag" :class="{ 'is-custom': target.kind === 'custom' }">{{ target.kind === 'custom' ? '手动' : '内置' }}</span></td>
                  <td><code class="frontend-dir-code">{{ target.dir }}</code></td>
                  <td>
                    <template v-if="target.distExists">
                      <span class="frontend-state-ok">已发布</span>
                      <p class="frontend-project-sub">{{ formatDate(target.distModified) }}</p>
                    </template>
                    <span v-else class="frontend-state-none">尚未发布</span>
                  </td>
                  <td @click.stop>
                    <div class="frontend-row-actions">
                      <button class="button button-small" :class="target.targetId === selectedId ? 'button-secondary' : 'button-primary'" type="button" :disabled="uploading || deleteBusy" @click="goUpload(target.targetId)">
                        {{ target.targetId === selectedId ? '去上传' : '选择发布' }}
                      </button>
                      <button v-if="target.kind === 'custom'" class="button button-plain button-small" type="button" :disabled="uploading || deleteBusy" @click="deleteCustomTarget(target)">
                        {{ deleteTargetId === target.targetId ? '移除中…' : '移除' }}
                      </button>
                    </div>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
        <div v-else class="frontend-empty">
          <p>{{ loadError ? '暂时无法获取前端项目，请重试，或直接新增一个手动地址。' : '暂无可发布的前端项目。可先在「应用管理」登记内置应用，或直接点击下方按钮新增手动地址。' }}</p>
          <div class="frontend-empty-action">
            <button v-if="loadError" class="button button-secondary" type="button" :disabled="refreshing" @click="refreshAll">重新加载</button>
            <button class="button button-primary" type="button" :disabled="showAdd || uploading" @click="showAdd = true; addError = ''">新增地址</button>
          </div>
        </div>
        <p v-if="targets.length && (keyword.trim() || kindFilter !== 'all')" class="frontend-filter-summary">显示 {{ filteredTargets.length }} / {{ targets.length }} 个项目</p>
      </template>
    </section>

    <section v-if="selectedTarget" id="frontend-upload-panel" class="frontend-panel frontend-upload-panel" aria-labelledby="frontend-upload-title">
      <div class="frontend-panel-head">
        <div>
          <h3 id="frontend-upload-title">2. 上传 ZIP 并更新</h3>
          <p>当前目标：{{ targetLabel(selectedTarget) }}。旧版本会重命名为 <code>&lt;目录名&gt;YYYYMMDDHHMMSS</code>（同秒追加 <code>-2</code>）保留在同一上级目录。</p>
        </div>
        <span class="frontend-tag" :class="{ 'is-custom': selectedTarget.kind === 'custom' }">{{ selectedTarget.kind === 'custom' ? '手动地址' : '内置应用' }}</span>
      </div>

      <p v-if="detailLoading || (!info && !detailError)" class="field-hint" role="status">正在读取当前目标的版本信息…</p>
      <div v-else-if="detailError" class="notice notice-error" role="alert">
        <span>{{ detailError }}。为避免发布到未确认的目标目录，详情读取成功前已暂停上传。</span>
        <button class="notice-action" type="button" @click="loadInfo()">重试</button>
      </div>
      <dl v-else-if="info" class="frontend-summary">
        <div><dt>目标名称</dt><dd>{{ info.name }}</dd></div>
        <div><dt>发布目录</dt><dd><code>{{ info.dir }}</code></dd></div>
        <div>
          <dt>当前版本</dt>
          <dd>{{ info.distExists ? `${info.fileCount} 个文件 · ${formatBytes(info.size)} · ${formatDate(info.distModified)}` : '尚未发布' }}</dd>
        </div>
      </dl>

      <form class="frontend-upload" @submit.prevent="startUpload">
        <input ref="fileInput" id="frontend-zip" class="sr-only" type="file" accept=".zip,application/zip" :disabled="uploading" aria-describedby="frontend-zip-rules" @change="chooseFile" />
        <label for="frontend-zip" class="frontend-dropzone" :class="{ 'is-dragging': dragging, 'is-disabled': uploading }" @dragenter.prevent="onDragOver" @dragover.prevent="onDragOver" @dragleave.prevent="onDragLeave" @drop.prevent="onDrop">
          <strong>{{ dragging ? '松开即可选择该文件' : '点击选择，或将一个 ZIP 文件拖到此处' }}</strong>
          <span>只接受 .zip 构建包；直接压缩 dist 内容，或外层为 dist/、front/dist/、单个顶层目录均可，入口需含 index.html。</span>
        </label>
        <p id="frontend-zip-rules" class="field-hint">
          大小上限：{{ maxBytes ? formatBytes(maxBytes) : '读取中（以服务端配置为准）' }}；解压后总大小不超过 1 GiB、单文件不超过 512 MiB、条目不超过 2 万个。面板内上限受反向代理 client_max_body_size 影响。
        </p>

        <div v-if="file" class="frontend-file-card">
          <div class="frontend-file-meta"><strong>{{ file.name }}</strong><span>{{ formatBytes(file.size) }}</span></div>
          <button class="button button-secondary button-small" type="button" :disabled="uploading" @click="clearSelectedFile">移除文件</button>
        </div>

        <div v-if="uploading" class="frontend-progress-box" role="status" aria-live="polite">
          <div class="frontend-progress-head">
            <span>{{ processing ? '文件已传完，正在校验并替换…' : '正在上传 ZIP…' }}</span>
            <span v-if="!processing">{{ progressPercent }}%</span>
          </div>
          <progress class="frontend-progress" :class="{ 'is-indeterminate': processing }" :max="uploadSize || 1" :value="processing ? undefined : progress" aria-label="ZIP 上传进度"></progress>
          <p class="field-hint">{{ processing ? '服务端正在校验、解压并备份旧版本，请勿关闭或刷新页面。' : `已上传 ${formatBytes(progress)} / ${formatBytes(uploadSize)}` }}</p>
        </div>

        <p v-if="uploadError || fileProblem" class="notice notice-error" role="alert"><span>{{ uploadError || fileProblem }}</span></p>
        <p v-if="uploadNotice" class="notice notice-info" role="status"><span>{{ uploadNotice }}</span></p>

        <div class="frontend-actions">
          <button v-if="uploading" class="button button-secondary" type="button" @click="cancelUpload">取消上传</button>
          <button class="button button-primary" type="submit" :disabled="!canSubmitUpload">{{ uploading ? '正在发布…' : '上传并更新' }}</button>
        </div>
      </form>

      <div v-if="result" class="notice notice-success frontend-result" role="status">
        <span>
          已更新 <code>{{ result.dir || result.path }}</code>（{{ result.files }} 个文件，{{ formatBytes(result.size) }}）<template v-if="result.backup">，旧版本已备份为同一上级目录下的 <code>{{ result.backup }}</code></template><template v-if="result.pruned">，并自动清理了 {{ result.pruned }} 个更早的历史版本</template>。
        </span>
      </div>
      <p v-if="result?.warning" class="notice notice-warning" role="alert"><span>{{ result.warning }}</span></p>
    </section>

    <section v-if="selectedTarget" class="frontend-panel" aria-labelledby="frontend-backup-title">
      <div class="frontend-panel-head">
        <div>
          <h3 id="frontend-backup-title">历史版本</h3>
          <p>目标目录上级目录下匹配 <code>&lt;目录名&gt;YYYYMMDDHHMMSS</code> 的旧目录，最多保留最近 20 个；回滚需在服务器上改回目录名。</p>
        </div>
      </div>
      <p v-if="detailLoading" class="field-hint" role="status">正在读取历史版本…</p>
      <p v-else-if="!detailError && !info?.backups?.length" class="field-hint">暂无历史版本。</p>
      <ul v-else-if="info?.backups?.length" class="frontend-backups">
        <li v-for="backup in info.backups" :key="backup.name">
          <code>{{ backup.name }}</code><span>{{ formatDate(backup.modified) }}</span>
        </li>
      </ul>
    </section>
  </main>
</template>
