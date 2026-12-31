<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import FrontendFilesDialog from './FrontendFilesDialog.vue'
import FrontendTransferDialog from './FrontendTransferDialog.vue'
import { accessUrlLabel, cleanAccessUrl, formatBytes } from './domain.js'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['uploading-change', 'unauthorized'])

const targets = ref([])
const excludedTargets = ref([])
const excludedChoiceId = ref('')
const editingTarget = ref(null)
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
const addDraft = ref({ name: '', dir: '', accessUrl: '' })
const accessUrlEditingId = ref('')
const accessUrlInput = ref('')
const accessUrlError = ref('')
const accessUrlSaving = ref(false)
const accessUrlNotice = ref('')
let accessUrlField = null
const deleteBusy = ref(false)
const deleteTargetId = ref('')
const deleteError = ref('')
const restoreBusy = ref(false)
const restoreName = ref('')
const restoreError = ref('')
const restoreResult = ref(null)
const filesTarget = ref(null)
const showUploadModal = ref(false)
const showBackupsModal = ref(false)
const importOpen = ref(false)
const exportBusy = ref(false)
const transferNotice = ref('')
const transferError = ref('')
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
const pageBusy = computed(() => uploading.value || restoreBusy.value)
const canSubmitUpload = computed(() => Boolean(
  file.value && !fileProblem.value && !pageBusy.value && selectedDetailReady.value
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
    return [target.name, target.serviceName, target.groupName, target.dir, target.accessUrl]
      .filter(Boolean).some(value => String(value).toLowerCase().includes(query))
  })
})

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

function restoreEndpoint(target) {
  return target?.kind === 'custom'
    ? `/api/frontend/custom/${encodeURIComponent(target.targetId)}/restore`
    : `/api/services/${encodeURIComponent(target?.serviceId ?? '')}/frontend/restore`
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
  restoreError.value = ''
  restoreResult.value = null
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
    if (accessUrlEditingId.value && !list.some(target => target.targetId === accessUrlEditingId.value)) {
      accessUrlEditingId.value = ''
      accessUrlError.value = ''
    }
    excludedTargets.value = Array.isArray(data?.excluded) ? data.excluded : []
    if (!excludedTargets.value.some(item => item.targetId === excludedChoiceId.value)) {
      excludedChoiceId.value = ''
    }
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
  if (pageBusy.value || loading.value || refreshing.value) return
  refreshing.value = true
  deleteError.value = ''
  try {
    await loadTargets({ quiet: true, reportError: true })
  } finally {
    if (!unmounted) refreshing.value = false
  }
}

function selectTarget(id) {
  if (pageBusy.value || deleteBusy.value || id === selectedId.value) return
  selectedId.value = id
  deleteError.value = ''
  resetUpload()
  void loadInfo()
}

function goUpload(id) {
  openTargetModal(id, 'upload')
}

function openUploadModal(target) {
  openTargetModal(target?.targetId ?? '', 'upload')
}

function openBackupsModal(target) {
  openTargetModal(target?.targetId ?? '', 'backups')
}

function openTargetModal(id, kind) {
  if (!id || pageBusy.value || deleteBusy.value || addBusy.value) return
  if (id !== selectedId.value) selectTarget(id)
  else if (!info.value && !detailLoading.value && !detailError.value) void loadInfo()
  if (kind === 'upload') {
    showBackupsModal.value = false
    showUploadModal.value = true
  } else {
    showUploadModal.value = false
    showBackupsModal.value = true
  }
}

function closeUploadModal() {
  if (uploading.value) {
    if (!window.confirm('上传仍在进行，关闭窗口会中断上传请求。若文件已传完，服务端可能仍在发布，请关闭后点击「刷新」核对当前版本。确定关闭？')) return
    pendingUpload?.abort()
  }
  showUploadModal.value = false
}

function closeBackupsModal() {
  if (restoreBusy.value) return
  showBackupsModal.value = false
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
  if (pageBusy.value) return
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
  if (pageBusy.value) return
  applyFile(null)
  if (fileInput.value) fileInput.value.value = ''
}

function onDragOver(event) {
  if (pageBusy.value) return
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
  if (pageBusy.value) return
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
  if (pageBusy.value || !target) return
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

function defaultDirFor(target) {
  if (!target?.appDir) return `${target?.dir || ''}/front/dist`
  return target.appDir.replace(/\/+$/, '') + '/front/dist'
}

const formBaseline = ref({ name: '', dir: '', choice: '', accessUrl: '' })

function isFormDirty() {
  return addDraft.value.name !== formBaseline.value.name ||
    addDraft.value.dir !== formBaseline.value.dir ||
    addDraft.value.accessUrl !== formBaseline.value.accessUrl ||
    excludedChoiceId.value !== formBaseline.value.choice
}

function resetForm() {
  showAdd.value = false
  editingTarget.value = null
  addDraft.value = { name: '', dir: '', accessUrl: '' }
  excludedChoiceId.value = ''
  addError.value = ''
  formBaseline.value = { name: '', dir: '', choice: '', accessUrl: '' }
}

// closeForm 处理用户主动关闭：有未保存输入时先确认，避免误点遮罩/ESC 丢失内容；程序内部重置请用 resetForm。
function closeForm() {
  if (addBusy.value) return
  if (isFormDirty() && !window.confirm('表单中有未保存的修改，确定关闭并放弃这些修改吗？')) return
  resetForm()
}

function toggleAddForm() {
  if (addBusy.value) return
  if (showAdd.value) { closeForm(); return }
  openAddForm()
}

function openAddForm() {
  resetForm()
  showAdd.value = true
}

function openEditForm(target) {
  if (!target || pageBusy.value || deleteBusy.value || addBusy.value) return
  editingTarget.value = target
  excludedChoiceId.value = ''
  const accessUrl = target.accessUrl ?? ''
  addDraft.value = { name: target.name, dir: target.dir, accessUrl }
  formBaseline.value = { name: target.name, dir: target.dir, choice: '', accessUrl }
  addError.value = ''
  showAdd.value = true
}

function startEditAccessUrl(target) {
  if (!target || pageBusy.value || deleteBusy.value || addBusy.value) return
  accessUrlEditingId.value = target.targetId
  accessUrlInput.value = target.accessUrl ?? ''
  accessUrlError.value = ''
  accessUrlNotice.value = ''
  void nextTick(() => accessUrlField?.focus())
}

function cancelEditAccessUrl() {
  if (accessUrlSaving.value) return
  accessUrlEditingId.value = ''
  accessUrlError.value = ''
}

async function saveAccessUrl(target) {
  if (accessUrlSaving.value || !target) return
  let value
  try {
    value = cleanAccessUrl(accessUrlInput.value)
  } catch (cause) {
    accessUrlError.value = cause?.message || '访问地址格式不正确。'
    void nextTick(() => accessUrlField?.focus())
    return
  }
  if (value === (target.accessUrl ?? '')) {
    cancelEditAccessUrl()
    return
  }
  accessUrlSaving.value = true
  accessUrlError.value = ''
  try {
    if (target.kind === 'custom') {
      await props.request(`/api/frontend/custom/${encodeURIComponent(target.targetId)}`, {
        method: 'PUT',
        body: JSON.stringify({ name: target.name, dir: target.dir, accessUrl: value }),
      })
    } else {
      await props.request(`/api/services/${encodeURIComponent(target.serviceId || target.targetId)}/frontend/settings`, {
        method: 'PUT',
        body: JSON.stringify({ accessUrl: value }),
      })
    }
    if (unmounted) return
    const current = targets.value.find(item => item.targetId === target.targetId)
    if (current) current.accessUrl = value
    accessUrlEditingId.value = ''
    accessUrlError.value = ''
    accessUrlNotice.value = value ? `已保存「${target.name}」的访问地址。` : `已清除「${target.name}」的访问地址。`
    if (selectedId.value === target.targetId) {
      await loadInfo({ quiet: true })
      if (unmounted) return
    }
  } catch (cause) {
    if (!unmounted) accessUrlError.value = cause?.message || '保存访问地址失败，请稍后重试。'
  } finally {
    accessUrlSaving.value = false
  }
}

// 非空且缺少 index.html 的已有目录触发 409 non_dist_dir 时，先让用户二次确认再带 confirmNonDist 重试一次。
async function requestWithNonDistConfirm(send) {
  try {
    return await send(false)
  } catch (cause) {
    if (cause?.status === 409 && cause?.code === 'non_dist_dir') {
      if (!window.confirm(`${cause.message}\n\n确定这是要发布前端的目标目录，并继续保存登记吗？`)) {
        throw new Error('已取消保存：目标目录未确认。')
      }
      return await send(true)
    }
    throw cause
  }
}

async function createCustomTarget() {
  if (addBusy.value || pageBusy.value || deleteBusy.value) return
  const editing = editingTarget.value

  // 新增模式下选择了「恢复已移出的内置应用」：直接恢复可见。
  if (!editing && excludedChoiceId.value) {
    const choice = excludedTargets.value.find(item => item.targetId === excludedChoiceId.value)
    if (!choice) { addError.value = '所选项目已不在待恢复列表中，请重新选择。'; return }
    addBusy.value = true
    addError.value = ''
    try {
      await props.request(`/api/services/${encodeURIComponent(choice.serviceId || choice.targetId)}/frontend/settings`, {
        method: 'PUT',
        body: JSON.stringify({ hidden: false }),
      })
      if (unmounted) return
      resetForm()
      keyword.value = ''
      kindFilter.value = 'all'
      selectedId.value = choice.targetId
      resetUpload()
      await loadTargets({ quiet: true, reportError: true })
    } catch (cause) {
      if (!unmounted) addError.value = cause?.message || '恢复前端项目失败。'
    } finally {
      addBusy.value = false
    }
    return
  }

  const isServiceEdit = editing?.kind === 'service'
  const name = (isServiceEdit ? editing.name : addDraft.value.name).trim()
  const dir = addDraft.value.dir.trim()
  if (!isServiceEdit) {
    if (!name || Array.from(name).length > 64) { addError.value = '请填写 1 到 64 个字符的前端名称。'; return }
    if (!dir) { addError.value = '请填写服务器上的绝对目录，例如 /data/www/admin/dist。'; return }
  }
  if (dir && !dir.startsWith('/')) { addError.value = '服务器目录需填写以 / 开头的绝对路径，例如 /data/www/admin/dist。'; return }
  let accessUrl
  try {
    accessUrl = cleanAccessUrl(addDraft.value.accessUrl)
  } catch (cause) {
    addError.value = cause?.message || '访问地址格式不正确。'
    return
  }
  addBusy.value = true
  addError.value = ''
  try {
    if (editing?.kind === 'custom') {
      await requestWithNonDistConfirm(confirmNonDist => props.request(`/api/frontend/custom/${encodeURIComponent(editing.targetId)}`, {
        method: 'PUT',
        body: JSON.stringify(confirmNonDist ? { name, dir, accessUrl, confirmNonDist: true } : { name, dir, accessUrl }),
      }))
      if (unmounted) return
      resetForm()
      deleteError.value = ''
      await loadTargets({ quiet: true, reportError: true })
    } else if (isServiceEdit) {
      await requestWithNonDistConfirm(confirmNonDist => props.request(`/api/services/${encodeURIComponent(editing.serviceId || editing.targetId)}/frontend/settings`, {
        method: 'PUT',
        body: JSON.stringify(confirmNonDist ? { dir, accessUrl, confirmNonDist: true } : { dir, accessUrl }),
      }))
      if (unmounted) return
      resetForm()
      deleteError.value = ''
      await loadTargets({ quiet: true, reportError: true })
    } else {
      const created = await requestWithNonDistConfirm(confirmNonDist => props.request('/api/frontend/custom', {
        method: 'POST',
        body: JSON.stringify(confirmNonDist ? { name, dir, accessUrl, confirmNonDist: true } : { name, dir, accessUrl }),
      }))
      if (unmounted) return
      resetForm()
      deleteError.value = ''
      keyword.value = ''
      kindFilter.value = 'all'
      selectedId.value = created?.targetId ?? ''
      resetUpload()
      await loadTargets({ quiet: true, reportError: true })
    }
  } catch (cause) {
    if (!unmounted) addError.value = cause?.message || '保存失败，请检查目录后重试。'
  } finally {
    addBusy.value = false
  }
}

async function deleteCustomTarget(target = selectedTarget.value) {
  if (!target || target.kind !== 'custom' || deleteBusy.value || pageBusy.value || addBusy.value) return
  if (!window.confirm(`删除前端项目「${target.name}」的登记？\n目录：${target.dir}\n\n只删除该手动项目的登记，不会删除服务器上的目录和文件。`)) return
  deleteBusy.value = true
  deleteTargetId.value = target.targetId
  deleteError.value = ''
  try {
    await props.request(`/api/frontend/custom/${encodeURIComponent(target.targetId)}`, { method: 'DELETE' })
    if (unmounted) return
    if (editingTarget.value?.targetId === target.targetId) resetForm()
    if (selectedId.value === target.targetId) {
      selectedId.value = ''
      resetUpload()
    }
    await loadTargets({ quiet: true, reportError: true })
  } catch (cause) {
    if (!unmounted) deleteError.value = cause?.message || '删除前端项目失败。'
  } finally {
    deleteBusy.value = false
    deleteTargetId.value = ''
  }
}

async function removeServiceFromList(target) {
  if (!target || target.kind !== 'service' || deleteBusy.value || pageBusy.value || addBusy.value) return
  if (!window.confirm(`将「${target.name}」移出前端项目列表？\n当前目录：${target.dir}\n\n适用于纯后端等不需要前端发布的项目。只在前端发布页隐藏该项目，不删除应用登记和服务器文件；以后可在「新增项目」里重新加入。`)) return
  deleteBusy.value = true
  deleteTargetId.value = target.targetId
  deleteError.value = ''
  try {
    await props.request(`/api/services/${encodeURIComponent(target.serviceId || target.targetId)}/frontend/settings`, {
      method: 'PUT',
      body: JSON.stringify({ hidden: true }),
    })
    if (unmounted) return
    if (editingTarget.value?.targetId === target.targetId) resetForm()
    if (selectedId.value === target.targetId) {
      selectedId.value = ''
      resetUpload()
    }
    await loadTargets({ quiet: true, reportError: true })
  } catch (cause) {
    if (!unmounted) deleteError.value = cause?.message || '移出前端项目失败。'
  } finally {
    deleteBusy.value = false
    deleteTargetId.value = ''
  }
}

async function restoreBackup(backup) {
  const target = selectedTarget.value
  if (!target || !backup?.name || pageBusy.value || deleteBusy.value) return
  const dir = info.value?.dir || target.dir
  if (!window.confirm(`将「${target.name}」还原到此历史版本？\n还原来源：${backup.name}\n目标目录：${dir}\n\n当前目录会先自动备份，所选历史版本也会保留（复制还原），以后可随时再切换。确定还原？`)) return
  restoreBusy.value = true
  restoreName.value = backup.name
  restoreError.value = ''
  restoreResult.value = null
  result.value = null
  emit('uploading-change', true)
  try {
    const restored = await props.request(restoreEndpoint(target), {
      method: 'POST',
      body: JSON.stringify({ backup: backup.name }),
    })
    if (unmounted) return
    restoreResult.value = restored || { restoredFrom: backup.name, files: 0, size: 0 }
    await loadTargets({ quiet: true, reportError: true })
  } catch (cause) {
    if (!unmounted) restoreError.value = cause?.message || '还原失败，请稍后重试。'
  } finally {
    restoreBusy.value = false
    restoreName.value = ''
    if (!unmounted) emit('uploading-change', uploading.value)
  }
}

function openFiles(target) {
  if (!target) return
  filesTarget.value = target
}

function onFrontendFileSaved() {
  if (!unmounted && !pageBusy.value) void loadTargets({ quiet: true })
}

function openImportModal() {
  if (pageBusy.value || addBusy.value || deleteBusy.value) return
  transferNotice.value = ''
  transferError.value = ''
  importOpen.value = true
}

async function onTransferImported(result) {
  importOpen.value = false
  const failedCount = Number(result?.failedCount ?? 0)
  transferNotice.value = `导入完成：新增 ${result?.added ?? 0} 个、更新 ${result?.updated ?? 0} 个手动项目，应用 ${result?.settingsApplied ?? 0} 项内置设置（跳过 ${result?.skipped ?? 0} 个无变化项）${failedCount ? `，${failedCount} 项写入失败` : ''}。`
  transferError.value = failedCount ? (result.failed || []).join('；') : ''
  await loadTargets({ quiet: true, reportError: true })
}

function triggerJsonDownload(fileName, text) {
  if (typeof document === 'undefined' || !window.URL?.createObjectURL) return
  const url = window.URL.createObjectURL(new Blob([text + '\n'], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = url
  link.download = fileName
  document.body.append(link)
  link.click()
  link.remove()
  window.setTimeout(() => window.URL.revokeObjectURL(url), 1000)
}

async function exportFrontendJSON() {
  if (exportBusy.value || pageBusy.value) return
  exportBusy.value = true
  transferNotice.value = ''
  transferError.value = ''
  try {
    const doc = await props.request('/api/frontend/transfer/export')
    const text = JSON.stringify(doc, null, 2)
    const name = `jar-ops-frontend-${new Date().toISOString().slice(0, 10)}.json`
    triggerJsonDownload(name, text)
    transferNotice.value = `已生成前端配置备份：${doc?.customTargets?.length ?? 0} 个手动项目、${doc?.serviceSettings?.length ?? 0} 项内置目录/移出设置。`
  } catch (cause) {
    transferError.value = cause?.message || '导出 JSON 失败，请重试。'
  } finally {
    exportBusy.value = false
  }
}

function warnBeforeUnload(event) {
  if (!pageBusy.value) return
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
  if (uploading.value || restoreBusy.value) emit('uploading-change', false)
})
</script>

<template>
  <main class="workspace-main frontend-page" aria-labelledby="workspace-title">
    <section class="frontend-intro">
      <div>
        <h2>前端静态文件发布</h2>
        <p>从下方前端项目列表选择目标，上传构建产物 ZIP 后先备份旧目录再替换。内置应用默认更新 <code>&lt;应用目录&gt;/front/dist</code>（可「编辑」改目录）；纯后端应用可「移出列表」，其他位置点「新增项目」。</p>
      </div>
      <button class="button button-secondary" type="button" :disabled="loading || refreshing || pageBusy" @click="refreshAll">{{ refreshing ? '正在刷新…' : '刷新' }}</button>
    </section>

    <section class="frontend-panel" aria-labelledby="frontend-list-title">
      <div class="frontend-panel-head">
        <div>
          <h3 id="frontend-list-title">前端项目列表 <span class="frontend-count">{{ targets.length }}</span></h3>
          <p>点行或「上传更新」打开上传弹窗；「历史版本」弹窗内可一键还原；「文件」查看或修改目录内文件。纯后端等不需要的项目可「移出」。</p>
        </div>
        <div class="frontend-panel-actions">
          <input v-model="keyword" class="frontend-search" type="search" placeholder="搜索名称、分组、目录或访问地址" aria-label="搜索前端项目" />
          <select v-model="kindFilter" class="frontend-kind-filter" aria-label="按类型筛选前端项目">
            <option value="all">全部类型</option>
            <option value="service">内置应用</option>
            <option value="custom">手动地址</option>
          </select>
          <button class="button button-secondary" type="button" :disabled="exportBusy || pageBusy || loading" @click="exportFrontendJSON">{{ exportBusy ? '导出中…' : '导出 JSON' }}</button>
          <button class="button button-secondary" type="button" :disabled="pageBusy || deleteBusy || addBusy || loading" @click="openImportModal">导入 JSON</button>
          <button class="button button-secondary" type="button" :disabled="pageBusy || deleteBusy || addBusy" @click="openAddForm">新增项目</button>
        </div>
      </div>

      <div v-if="loadError" class="notice notice-error" role="alert">
        <span>{{ loadError }}</span>
        <button class="notice-action" type="button" :disabled="refreshing || pageBusy" @click="refreshAll">重试</button>
      </div>
      <div v-if="deleteError" class="notice notice-error" role="alert">
        <span>{{ deleteError }}</span>
        <button class="notice-action" type="button" @click="deleteError = ''">关闭</button>
      </div>
      <div v-if="transferNotice" class="notice notice-success" role="status">
        <span>{{ transferNotice }}</span>
        <button class="notice-action" type="button" @click="transferNotice = ''">关闭</button>
      </div>
      <div v-if="transferError" class="notice notice-error" role="alert">
        <span>{{ transferError }}</span>
        <button class="notice-action" type="button" @click="transferError = ''">关闭</button>
      </div>
      <div v-if="accessUrlNotice" class="notice notice-success" role="status">
        <span>{{ accessUrlNotice }}</span>
        <button class="notice-action" type="button" @click="accessUrlNotice = ''">关闭</button>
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
                <th class="col-access">访问地址</th>
                <th class="col-ops">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-if="!filteredTargets.length">
                <td colspan="6" class="frontend-table-empty">
                  没有匹配的前端项目。<button class="button button-plain button-small" type="button" @click="clearFilters">清除筛选</button>
                </td>
              </tr>
              <template v-else>
                <tr v-for="target in filteredTargets" :key="target.targetId" :class="{ 'is-selected': (showUploadModal || showBackupsModal) && target.targetId === selectedId }" @click="openUploadModal(target)">
                  <td>
                    <div class="frontend-project-name"><strong>{{ target.name }}</strong><span v-if="target.dirCustomized" class="frontend-dir-customized">已改目录</span></div>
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
                  <td class="frontend-access-cell" @click.stop>
                    <div v-if="accessUrlEditingId === target.targetId" class="access-url-editor">
                      <div class="access-url-editor-row">
                        <input :ref="el => { accessUrlField = el }" v-model="accessUrlInput" type="url" class="access-url-input"
                          placeholder="http:// 或 https://" autocomplete="off" aria-label="访问地址" :disabled="accessUrlSaving"
                          @keydown.enter.prevent="saveAccessUrl(target)" @keydown.esc.prevent="cancelEditAccessUrl" />
                        <button class="frontend-access-icon-button is-save" type="button" :disabled="accessUrlSaving" title="保存访问地址" aria-label="保存访问地址" @click="saveAccessUrl(target)"><UiIcon name="check" :size="14" /></button>
                        <button class="frontend-access-icon-button" type="button" :disabled="accessUrlSaving" title="取消" aria-label="取消编辑访问地址" @click="cancelEditAccessUrl"><UiIcon name="close" :size="14" /></button>
                      </div>
                      <small v-if="accessUrlError" class="access-url-error" role="alert">{{ accessUrlError }}</small>
                    </div>
                    <div v-else-if="target.accessUrl" class="access-url-display">
                      <a class="access-url-link" :href="target.accessUrl" target="_blank" rel="noopener noreferrer" :title="target.accessUrl + '（新标签页打开）'">
                        <UiIcon name="external" :size="13" /><span>{{ accessUrlLabel(target.accessUrl) }}</span>
                      </a>
                      <button class="frontend-access-icon-button frontend-access-edit" type="button" :disabled="pageBusy || deleteBusy || addBusy" :title="'修改 ' + target.name + ' 的访问地址'" :aria-label="'修改 ' + target.name + ' 的访问地址'" @click="startEditAccessUrl(target)"><UiIcon name="edit" :size="13" /></button>
                    </div>
                    <button v-else class="frontend-access-add" type="button" :disabled="pageBusy || deleteBusy || addBusy" :aria-label="'添加 ' + target.name + ' 的访问地址'" @click="startEditAccessUrl(target)"><UiIcon name="plus" :size="13" />添加链接</button>
                  </td>
                  <td @click.stop>
                    <div class="frontend-row-actions">
                      <button class="button button-primary button-small" type="button" :disabled="pageBusy || deleteBusy || addBusy" @click="openUploadModal(target)">上传更新</button>
                      <button class="button button-secondary button-small" type="button" :disabled="pageBusy || deleteBusy || addBusy" @click="openBackupsModal(target)">历史版本</button>
                      <button class="button button-secondary button-small" type="button" :disabled="deleteBusy" :title="'查看或修改 ' + target.dir + ' 下的文件'" @click="openFiles(target)">文件</button>
                      <button class="button button-secondary button-small" type="button" :disabled="pageBusy || deleteBusy || addBusy" title="编辑名称、发布目录和访问地址" @click="openEditForm(target)">编辑</button>
                      <button v-if="target.kind === 'custom'" class="button button-secondary button-small" type="button" :disabled="pageBusy || deleteBusy || addBusy" @click="deleteCustomTarget(target)">
                        {{ deleteTargetId === target.targetId ? '删除中…' : '删除' }}
                      </button>
                      <button v-else class="button button-secondary button-small" type="button" :disabled="pageBusy || deleteBusy || addBusy" title="移出前端列表（不删除应用和文件，可在新增项目中恢复）" @click="removeServiceFromList(target)">
                        {{ deleteTargetId === target.targetId ? '移出中…' : '移出' }}
                      </button>
                    </div>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
        <div v-else class="frontend-empty">
          <p>{{ loadError ? '暂时无法获取前端项目，请重试，或直接新增一个前端项目。' : (excludedTargets.length ? `当前列表为空（已有 ${excludedTargets.length} 个内置应用被移出列表）。可新增项目，或在「新增项目」里恢复已移出的项目。` : '暂无前端项目。可点击下方按钮新增项目，或在「应用管理」中登记内置应用。') }}</p>
          <div class="frontend-empty-action">
            <button v-if="loadError" class="button button-secondary" type="button" :disabled="refreshing" @click="refreshAll">重新加载</button>
            <button class="button button-primary" type="button" :disabled="showAdd || pageBusy" @click="openAddForm">新增项目</button>
          </div>
        </div>
        <p v-if="targets.length && (keyword.trim() || kindFilter !== 'all')" class="frontend-filter-summary">显示 {{ filteredTargets.length }} / {{ targets.length }} 个项目</p>
      </template>
    </section>

    <OpsDialog v-if="showUploadModal && selectedTarget" class="frontend-upload-dialog" labelledby="frontend-upload-title" :busy="false" @close="closeUploadModal">
      <section class="modal-section frontend-op-content" aria-labelledby="frontend-upload-title">
        <div class="modal-heading">
          <div>
            <h2 id="frontend-upload-title">上传 ZIP 并更新 · {{ selectedTarget.name }}</h2>
            <p class="confirm-copy">旧版本会重命名为 <code>&lt;目录名&gt;YYYYMMDDHHMMSS</code> 保留在同一上级目录。</p>
          </div>
          <button class="icon-button" type="button" aria-label="关闭上传窗口" @click="closeUploadModal"><UiIcon name="close" /></button>
        </div>

        <p v-if="detailLoading || (!info && !detailError)" class="field-hint" role="status">正在读取当前目标的版本信息…</p>
        <div v-else-if="detailError" class="notice notice-error" role="alert">
          <span>{{ detailError }}。为避免发布到未确认的目标目录，详情读取成功前已暂停上传。</span>
          <button class="notice-action" type="button" @click="loadInfo()">重试</button>
        </div>
        <dl v-else-if="info" class="frontend-summary">
          <div><dt>目标名称</dt><dd>{{ info.name }} <span class="frontend-tag" :class="{ 'is-custom': selectedTarget.kind === 'custom' }">{{ selectedTarget.kind === 'custom' ? '手动' : '内置' }}</span></dd></div>
          <div><dt>发布目录</dt><dd><code>{{ info.dir }}</code></dd></div>
          <div><dt>当前版本</dt><dd>{{ info.distExists ? `${info.fileCount} 个文件 · ${formatBytes(info.size)} · ${formatDate(info.distModified)}` : '尚未发布' }}</dd></div>
        </dl>

        <form class="frontend-upload" @submit.prevent="startUpload">
          <input ref="fileInput" id="frontend-zip" class="sr-only" type="file" accept=".zip,application/zip" :disabled="pageBusy" aria-describedby="frontend-zip-rules" @change="chooseFile" />
          <label for="frontend-zip" class="frontend-dropzone" :class="{ 'is-dragging': dragging, 'is-disabled': pageBusy }" @dragenter.prevent="onDragOver" @dragover.prevent="onDragOver" @dragleave.prevent="onDragLeave" @drop.prevent="onDrop">
            <strong>{{ dragging ? '松开即可选择该文件' : '点击选择，或将一个 ZIP 文件拖到此处' }}</strong>
            <span>只接受 .zip 构建包；直接压缩 dist 内容，或外层为 dist/、front/dist/、单个顶层目录均可，入口需含 index.html。</span>
          </label>
          <p id="frontend-zip-rules" class="field-hint">
            大小上限：{{ maxBytes ? formatBytes(maxBytes) : '读取中（以服务端配置为准）' }}；解压后不超过 1 GiB、单文件不超过 512 MiB、条目不超过 2 万个。面板内上限同时受反向代理 client_max_body_size 限制。
          </p>

          <div v-if="file" class="frontend-file-card">
            <div class="frontend-file-meta"><strong>{{ file.name }}</strong><span>{{ formatBytes(file.size) }}</span></div>
            <button class="button button-secondary button-small" type="button" :disabled="pageBusy" @click="clearSelectedFile">移除文件</button>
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
          <span>已更新 <code>{{ result.dir || result.path }}</code>（{{ result.files }} 个文件，{{ formatBytes(result.size) }}）<template v-if="result.backup">，旧版本已备份为同一上级目录下的 <code>{{ result.backup }}</code></template><template v-if="result.pruned">，并自动清理了 {{ result.pruned }} 个更早的历史版本</template>。</span>
        </div>
        <p v-if="result?.warning" class="notice notice-warning" role="alert"><span>{{ result.warning }}</span></p>
      </section>
    </OpsDialog>

    <OpsDialog v-if="showBackupsModal && selectedTarget" class="frontend-backups-dialog" labelledby="frontend-backup-title" :busy="restoreBusy" @close="closeBackupsModal">
      <section class="modal-section frontend-op-content" aria-labelledby="frontend-backup-title">
        <div class="modal-heading">
          <div>
            <h2 id="frontend-backup-title">历史版本 · {{ selectedTarget.name }}</h2>
            <p class="confirm-copy">最多保留最近 20 个历史目录（同秒追加 <code>-2</code>）。「还原此版本」会先自动备份当前目录再复制所选版本替换，源备份保留可反复切换。</p>
          </div>
          <button class="icon-button" type="button" aria-label="关闭历史版本窗口" :disabled="restoreBusy" @click="closeBackupsModal"><UiIcon name="close" /></button>
        </div>
        <div v-if="restoreError" class="notice notice-error" role="alert">
          <span>{{ restoreError }}</span>
          <button class="notice-action" type="button" @click="restoreError = ''">关闭</button>
        </div>
        <div v-if="restoreResult" class="notice notice-success" role="status">
          <span>已还原为历史版本 <code>{{ restoreResult.restoredFrom }}</code>（{{ restoreResult.files }} 个文件，{{ formatBytes(restoreResult.size) }}）<template v-if="restoreResult.backup">，还原前的版本已备份为 <code>{{ restoreResult.backup }}</code>，可随时再还原回去</template>。</span>
        </div>
        <p v-if="restoreResult?.warning" class="notice notice-warning" role="alert"><span>{{ restoreResult.warning }}</span></p>
        <p v-if="detailLoading && !info?.backups?.length" class="field-hint" role="status">正在读取历史版本…</p>
        <p v-else-if="detailError && !info" class="field-hint">历史版本读取失败，请关闭后重试。</p>
        <p v-else-if="!info?.backups?.length" class="field-hint">暂无历史版本。</p>
        <ul v-else class="frontend-backups">
          <li v-for="backup in info.backups" :key="backup.name">
            <div class="frontend-backup-info"><code>{{ backup.name }}</code><span>{{ formatDate(backup.modified) }}</span></div>
            <button class="button button-secondary button-small" type="button" :disabled="pageBusy || deleteBusy || detailLoading" @click="restoreBackup(backup)">{{ restoreName === backup.name ? '还原中…' : '还原此版本' }}</button>
          </li>
        </ul>
      </section>
    </OpsDialog>

    <OpsDialog v-if="showAdd" class="frontend-form-dialog" labelledby="frontend-form-title" :busy="addBusy" @close="closeForm">
      <section class="modal-section frontend-op-content" aria-labelledby="frontend-form-title">
        <div class="modal-heading">
          <div>
            <h2 id="frontend-form-title">{{ editingTarget ? `编辑项目 · ${editingTarget.name}` : '新增前端项目' }}</h2>
            <p class="confirm-copy">{{ editingTarget?.kind === 'service' ? '修改内置应用的发布目录，不会改动应用本身或删除旧目录文件。' : (editingTarget ? '修改手动项目的名称和服务器发布目录。' : '添加自定义前端目录，或恢复之前移出列表的内置应用。') }}</p>
          </div>
          <button class="icon-button" type="button" aria-label="关闭编辑窗口" :disabled="addBusy" @click="closeForm"><UiIcon name="close" /></button>
        </div>
        <form id="frontend-add-form" class="frontend-add-form" @submit.prevent="createCustomTarget">
          <div v-if="!editingTarget && excludedTargets.length" class="frontend-excluded-picker">
            <label for="frontend-excluded-choice">恢复已移出项目</label>
            <select id="frontend-excluded-choice" v-model="excludedChoiceId" :disabled="addBusy || pageBusy">
              <option value="">添加新的手动目录…</option>
              <option v-for="item in excludedTargets" :key="item.targetId" :value="item.targetId">{{ item.groupName ? item.groupName + ' / ' : '' }}{{ item.name }}</option>
            </select>
          </div>
          <div v-if="editingTarget || !excludedChoiceId" class="frontend-add-fields">
            <template v-if="editingTarget?.kind !== 'service'">
              <label for="frontend-custom-name">名称</label>
              <input id="frontend-custom-name" v-model="addDraft.name" type="text" placeholder="例如：管理后台前端" :disabled="addBusy || pageBusy" />
            </template>
            <label for="frontend-custom-dir">发布目录</label>
            <input id="frontend-custom-dir" v-model="addDraft.dir" type="text" :placeholder="editingTarget?.kind === 'service' ? defaultDirFor(editingTarget) : '/data/www/admin/dist'" spellcheck="false" :disabled="addBusy || pageBusy" />
            <label for="frontend-custom-access-url">访问地址</label>
            <input id="frontend-custom-access-url" v-model="addDraft.accessUrl" type="url" placeholder="例如：http://192.168.1.10:8080/admin" autocomplete="off" :disabled="addBusy || pageBusy" />
          </div>
          <template v-if="editingTarget?.kind === 'service'">
            <p class="field-hint">修改后上传 ZIP、文件浏览和历史版本还原都会使用该目录；也可直接清空目录框后保存恢复默认。访问地址可留空，填写后可在项目列表中直接打开。</p>
            <div><button class="button button-plain button-small" type="button" :disabled="addBusy" @click="addDraft.dir = defaultDirFor(editingTarget)">恢复默认目录（{{ defaultDirFor(editingTarget) }}）</button></div>
          </template>
          <p v-else-if="!excludedChoiceId || editingTarget" class="field-hint">名称 1–64 个字符；目录须为至少两级的绝对路径且上级目录已存在。不能选系统目录、应用目录或其上级、脚本目录、面板/数据库目录，也不能与已有前端目录重叠。访问地址可留空。</p>
          <p v-if="excludedChoiceId && !editingTarget" class="field-hint">恢复后该项目会重新出现在前端项目列表中，默认使用上次设置的发布目录（如需调整可先恢复再点「编辑」）。</p>
          <p v-if="addError" class="notice notice-error" role="alert"><span>{{ addError }}</span></p>
          <div class="frontend-form-actions">
            <button class="button button-primary" type="submit" :disabled="addBusy || pageBusy">{{ addBusy ? '正在保存…' : (excludedChoiceId && !editingTarget ? '恢复项目' : (editingTarget ? '保存修改' : '保存项目')) }}</button>
            <button class="button button-secondary" type="button" :disabled="addBusy" @click="closeForm">取消</button>
          </div>
        </form>
      </section>
    </OpsDialog>

    <FrontendFilesDialog v-if="filesTarget" :target="filesTarget" :request="request" :page-busy="pageBusy" @close="filesTarget = null" @saved="onFrontendFileSaved" />
    <FrontendTransferDialog v-if="importOpen" :request="request" @close="importOpen = false" @imported="onTransferImported" />
  </main>
</template>
