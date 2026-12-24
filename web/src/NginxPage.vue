<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import DiffView from './DiffView.vue'
import NginxEditor from './NginxEditor.vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import Button from './components/ui/Button.vue'
import { diffLines } from './domain.js'
import { NGINX_SNIPPETS, breadcrumbAt, buildServerBlock, formatNginx, insertServerBlock, parseOutline } from './nginxConf.js'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['dirty-change'])

const status = ref(null)
const statusLoading = ref(true)
const files = ref([])
const filesLoading = ref(false)
const opening = ref(false)
const currentPath = ref('')
const current = ref(null)
const original = ref('')
const draft = ref('')
const cursor = ref({ line: 1, column: 1 })
const busy = ref('')
const error = ref('')
const notice = ref('')
const errorLine = ref(null)
const showOutput = ref(false)
const showTestDetail = ref(true)
const fileQuery = ref('')
const outlineQuery = ref('')
const outlineScope = ref('all')
const showEnvDetail = ref(false)
const editorRef = ref(null)
const outlineListRef = ref(null)
const loadedFiles = ref([])
const loadedAvailable = ref(false)
const actionFailure = ref(null)
const saveAndTestBusy = ref(false)
const externalChanged = ref(false)
const showWarnings = ref(true)
const searchMode = ref('name')
const contentQuery = ref('')
const contentResults = ref([])
const contentSearching = ref(false)
const contentSearched = ref(false)
const contentTruncated = ref(false)
let externalTimer = null

// 每个打开过的文件独立保存草稿：切换文件或跳转错误行都不会丢失未保存修改。
const drafts = reactive(new Map())
const reviewOpen = ref(false)
const conflictActive = ref(false)

const historyOpen = ref(false)
const backups = ref([])
const historyLoading = ref(false)
const historyPreview = ref(null)
const historyPreviewLoading = ref(false)
const historyView = ref('content') // 'content' | 'diff'
const historyCopied = ref(false)

const wizardOpen = ref(false)
const wizardError = ref('')
const wizardTarget = ref('')
const wizard = reactive({
  serverName: '', listen: '80', mode: 'proxy', proxyTarget: '', staticRoot: '', index: 'index.html',
  websocket: false, clientMaxBodySize: '', comment: '',
})

let openSeq = 0

const dirty = computed(() => original.value !== draft.value)
const dirtyPaths = computed(() => {
  const paths = new Set()
  for (const [path, entry] of drafts) {
    if (entry.original !== entry.draft) paths.add(path)
  }
  if (currentPath.value && dirty.value) paths.add(currentPath.value)
  return [...paths].sort()
})
const hasUnsaved = computed(() => dirty.value || dirtyPaths.value.length > 0)
const outline = computed(() => (current.value?.preview ? parseOutline(draft.value) : []))
const crumbs = computed(() => breadcrumbAt(outline.value, cursor.value.line))
const activeOutlineKey = computed(() => {
  const line = cursor.value.line
  let best = null
  for (const item of outline.value) {
    if (line < item.line || line > item.endLine) continue
    if (!best || item.depth > best.depth || (item.depth === best.depth && item.line >= best.line)) best = item
  }
  return best ? `${best.depth}:${best.line}` : ''
})
const lastTest = computed(() => status.value?.lastTest ?? null)
const testFreshPassed = computed(() => Boolean(lastTest.value?.passed && !lastTest.value?.stale))
const restartable = computed(() => Boolean(status.value?.ready && testFreshPassed.value && !hasUnsaved.value && !busy.value))
const reloadable = computed(() => Boolean(restartable.value && status.value?.running !== false))
const reloadHint = computed(() => {
  if (!status.value?.ready) return 'nginx 环境未就绪'
  if (hasUnsaved.value) return '有未保存的修改，请先保存并测试'
  if (!lastTest.value) return '请先测试配置，通过后才能重载或重启'
  if (!lastTest.value.passed) return '最近一次测试未通过，请修正后重新测试'
  if (lastTest.value.stale) return '配置在测试后已变化，请重新测试'
  if (status.value?.running === false) return 'nginx 当前未运行，无法重载；请使用「重启」启动并应用配置'
  return '测试已通过且配置未再变化，可以安全重载或重启'
})
const visibleFiles = computed(() => {
  const keyword = fileQuery.value.trim().toLowerCase()
  if (!keyword) return files.value
  return files.value.filter(file => file.path.toLowerCase().includes(keyword))
})
const diffStats = computed(() => {
  if (!dirty.value) return { add: 0, remove: 0 }
  const rows = diffLines(original.value, draft.value)
  return { add: rows.filter(row => row.type === 'add').length, remove: rows.filter(row => row.type === 'remove').length }
})
const diffRows = computed(() => {
  if (!dirty.value) return []
  let left = 0, right = 0
  return diffLines(original.value, draft.value).map(row => ({
    ...row,
    left: row.type === 'add' ? '' : ++left,
    right: row.type === 'remove' ? '' : ++right,
  }))
})
// 历史版本与当前文件的差异统计：以历史版本为基准（左），显示当前文件相对历史的新增/删除行数。
const historyDiffStats = computed(() => {
  if (!historyPreview.value) return { add: 0, remove: 0 }
  const rows = diffLines(historyPreview.value.content, original.value)
  return { add: rows.filter(row => row.type === 'add').length, remove: rows.filter(row => row.type === 'remove').length }
})
const historyMatchesCurrent = computed(() => Boolean(historyPreview.value) && historyDiffStats.value.add === 0 && historyDiffStats.value.remove === 0)
const wizardBlock = computed(() => {
  try {
    return { text: buildServerBlock(wizard), error: '' }
  } catch (cause) {
    return { text: '', error: cause.message }
  }
})

const visibleOutline = computed(() => {
  let list = outline.value
  if (outlineScope.value === 'sites') list = list.filter(item => item.type === 'server' || item.type === 'upstream')
  const keyword = outlineQuery.value.trim().toLowerCase()
  if (!keyword) return list
  return list.filter(item => `${item.label} ${item.detail}`.toLowerCase().includes(keyword))
})
const testWarnList = computed(() => (lastTest.value?.errors ?? []).filter(item => item.level === 'warn'))
const testIssueItems = computed(() => (lastTest.value && !lastTest.value.passed ? (lastTest.value.errors ?? []) : testWarnList.value))
const testBannerTone = computed(() => {
  if (!lastTest.value) return ''
  if (lastTest.value.passed && !lastTest.value.stale) return testWarnList.value.length ? 'is-warn' : 'is-passed'
  return 'is-failed'
})
const hasServerNameConflictWarn = computed(() => testWarnList.value.some(item => /conflicting server name/i.test(item.message)))
const currentNotLoaded = computed(() => {
  if (!loadedAvailable.value || !current.value || !currentPath.value || current.value.main) return false
  const confDir = String(status.value?.confDir || '').replace(/\/+$/, '')
  if (!confDir) return false
  const linkTo = files.value.find(file => file.path === currentPath.value)?.linkTo
  const candidates = [`${confDir}/${currentPath.value}`, linkTo ? `${confDir}/${linkTo}` : ''].filter(Boolean)
  const set = new Set(loadedFiles.value)
  return !candidates.some(p => set.has(p))
})
const wizardDuplicateNames = computed(() => {
  const wanted = [...new Set(String(wizard.serverName || '').trim().split(/\s+/).filter(name => name && name !== '_'))]
  if (!wanted.length) return []
  const targetText = wizardTarget.value === currentPath.value
    ? draft.value
    : (drafts.get(wizardTarget.value)?.draft ?? (wizardTarget.value === currentPath.value ? draft.value : ''))
  if (!targetText) return []
  const found = new Set()
  const re = /^[ \t]*server_name[ \t]+([^;]+);/gm
  let match
  while ((match = re.exec(targetText))) {
    for (const name of match[1].trim().split(/\s+/)) if (name !== '_') found.add(name)
  }
  return wanted.filter(name => found.has(name))
})

watch(hasUnsaved, value => emit('dirty-change', value), { flush: 'sync' })
watch([draft, original, current], () => cacheCurrentDraft())
// 光标进入其他配置块时，只滚动左侧大纲容器让当前块可见（不碰外层页面滚动）。
watch(activeOutlineKey, () => { void nextTick(scrollActiveOutlineIntoView) })

function scrollActiveOutlineIntoView() {
  if (outlineQuery.value.trim()) return
  const list = outlineListRef.value
  if (!list || !activeOutlineKey.value) return
  const active = list.querySelector('.nginx-outline-row.active')
  if (!active) return
  const rect = active.getBoundingClientRect()
  const box = list.getBoundingClientRect()
  if (rect.top < box.top + 4) list.scrollTop -= (box.top + 4 - rect.top)
  else if (rect.bottom > box.bottom - 4) list.scrollTop += (rect.bottom - (box.bottom - 4))
}

function goToOutlineItem(item) {
  if (!item) return
  editorRef.value?.goToLine(item.line, { focus: true })
}

function cacheCurrentDraft() {
  if (current.value && currentPath.value) {
    drafts.set(currentPath.value, { current: current.value, original: original.value, draft: draft.value })
  }
}

function isFileDirty(path) {
  if (path === currentPath.value) return dirty.value
  const entry = drafts.get(path)
  return Boolean(entry && entry.original !== entry.draft)
}

function formatBytes(size) {
  if (size == null) return ''
  if (size < 1024) return `${size} B`
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`
  return `${(size / (1024 * 1024)).toFixed(1)} MB`
}
function formatTime(value) {
  if (!value) return ''
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? String(value) : date.toLocaleString('zh-CN')
}
function formatRelativeTime(value) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  const diff = Date.now() - date.getTime()
  if (diff < 60_000) return '刚刚'
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`
  if (diff < 7 * 86_400_000) return `${Math.floor(diff / 86_400_000)} 天前`
  return formatTime(value).split(' ')[0]
}
function sourceLabel(source) {
  return ({ config: '配置指定', auto: '自动识别', path: 'PATH 查找' })[source] ?? ''
}
function warnUnload(event) {
  if (hasUnsaved.value || busy.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}
function onDraftUpdate(value) {
  draft.value = value
  errorLine.value = null
  if (conflictActive.value) error.value = ''
}

async function loadStatus(forceRefresh = false) {
  statusLoading.value = true
  try {
    status.value = await props.request(forceRefresh ? '/api/nginx/status?refresh=1' : '/api/nginx/status')
  } catch (cause) {
    error.value = cause.message
  } finally {
    statusLoading.value = false
  }
}
async function loadFiles() {
  filesLoading.value = true
  try {
    const data = await props.request('/api/nginx/files')
    files.value = data.files ?? []
  } catch (cause) {
    error.value = cause.message
  } finally {
    filesLoading.value = false
  }
}
async function refreshAll() {
  if (busy.value) return
  error.value = ''
  await loadStatus(true)
  if (status.value?.enabled && status.value?.ready) await loadFiles()
  void loadActiveFiles()
}

async function loadActiveFiles() {
  try {
    const data = await props.request('/api/nginx/active-files')
    loadedAvailable.value = Boolean(data?.available)
    loadedFiles.value = Array.isArray(data?.files) ? data.files.map(item => String(item).replaceAll('\\', '/')) : []
  } catch {
    loadedAvailable.value = false
  }
}

async function runContentSearch() {
  const keyword = contentQuery.value.trim()
  if (!keyword || contentSearching.value || busy.value) return
  contentSearching.value = true
  try {
    const data = await props.request(`/api/nginx/search?q=${encodeURIComponent(keyword)}`)
    contentResults.value = Array.isArray(data?.matches) ? data.matches : []
    contentTruncated.value = Boolean(data?.truncated)
    contentSearched.value = true
    error.value = ''
  } catch (cause) {
    error.value = cause.message
  } finally {
    contentSearching.value = false
  }
}

async function jumpToSearchHit(hit) {
  if (!hit?.path) return
  if (hit.path !== currentPath.value) {
    const opened = await openFile(hit.path, { quiet: true })
    if (!opened) return
  }
  for (let i = 0; i < 4 && !editorRef.value; i++) await nextTick()
  editorRef.value?.goToLine(hit.line, { focus: true })
}

// 定期检查服务器当前文件是否被外部改动：本地干净则自动同步，有未保存草稿则提示用户对比（绝不覆盖草稿）。
async function checkExternalChange() {
  if (!currentPath.value || !current.value?.preview || busy.value || opening.value || conflictActive.value) return
  if (typeof document !== 'undefined' && document.hidden) return
  const path = currentPath.value
  try {
    const latest = await props.request(`/api/nginx/file?path=${encodeURIComponent(path)}`)
    if (path !== currentPath.value || !latest?.preview) return
    if (latest.version === current.value.version) { externalChanged.value = false; return }
    if (!dirty.value) {
      applyLoadedFile(latest)
      notice.value = '检测到服务器文件已被外部更新，已同步到最新内容。'
    } else {
      externalChanged.value = true
    }
  } catch { /* 后台检查失败静默忽略，不打断编辑 */ }
}

function applyLoadedFile(data, text) {
  current.value = data
  currentPath.value = data.path
  original.value = data.preview ? data.content : ''
  draft.value = text ?? original.value
  cursor.value = { line: 1, column: 1 }
  errorLine.value = null
  outlineQuery.value = ''
  externalChanged.value = false
  conflictActive.value = false
  cacheCurrentDraft()
}

function canonicalFileTarget(path) {
  return files.value.find(file => file.path === path)?.linkTo || path
}

// sites-enabled 软链接与 sites-available 原文件指向同一物理文件：一个入口保存后，
// 同步另一个入口草稿条目的版本号和基准内容，避免两个入口互改时自己和自己撞 412。
function syncRelatedDraftVersions(savedPath, saved) {
  const target = canonicalFileTarget(savedPath)
  for (const [otherPath, entry] of drafts) {
    if (otherPath === savedPath || canonicalFileTarget(otherPath) !== target) continue
    const clean = entry.original === entry.draft
    drafts.set(otherPath, { current: saved, original: saved.content, draft: clean ? saved.content : entry.draft })
  }
}

async function openFile(path, { force = false, quiet = false } = {}) {
  if (!path || (busy.value && busy.value !== 'open')) return false
  cacheCurrentDraft()
  if (!quiet) {
    error.value = ''
    notice.value = ''
  }
  if (!force) {
    const cached = drafts.get(path)
    if (cached) {
      applyLoadedFile(cached.current, cached.draft)
      original.value = cached.original
      draft.value = cached.draft
      cacheCurrentDraft()
      return true
    }
  }
  const seq = ++openSeq
  opening.value = true
  try {
    const data = await props.request(`/api/nginx/file?path=${encodeURIComponent(path)}`)
    if (seq !== openSeq) return false
    applyLoadedFile(data)
    return true
  } catch (cause) {
    if (seq === openSeq) error.value = cause.message
    return false
  } finally {
    if (seq === openSeq) opening.value = false
  }
}

async function reloadCurrentFromDisk() {
  if (!currentPath.value || opening.value || busy.value) return
  if (dirty.value && !window.confirm('重新读取服务器版本会放弃当前文件的未保存草稿，确定继续？')) return
  notice.value = ''
  await openFile(currentPath.value, { force: true })
  if (!error.value) notice.value = '已从服务器重新读取最新文件内容。'
}

async function fetchServerFile(path) {
  const latest = await props.request(`/api/nginx/file?path=${encodeURIComponent(path)}`)
  if (!latest.preview) throw new Error('服务器文件已变化，且最新版本无法预览；你的草稿仍完整保留。')
  return latest
}

async function fetchLatestForConflict(preloaded) {
  const latest = preloaded ?? (await fetchServerFile(currentPath.value))
  // 只更新基准内容和版本号，绝不用 latest.content 覆盖 draft（包括用户故意清空的空草稿）。
  current.value = latest
  original.value = latest.content
  conflictActive.value = true
  historyOpen.value = false
  reviewOpen.value = true
  cacheCurrentDraft()
  error.value = '服务器文件已被其他操作修改。你的草稿已完整保留，请对比服务器最新版本后再决定覆盖保存或采用服务器版本。'
}

function formatDraft() {
  if (busy.value || !current.value?.preview) return
  const formatted = formatNginx(draft.value)
  errorLine.value = null
  if (formatted === draft.value) {
    notice.value = '当前内容已经是规范格式。'
    return
  }
  draft.value = formatted
  notice.value = '已格式化草稿，尚未保存；可用 Ctrl/Cmd+Z 撤销。'
}

async function save() {
  if (busy.value || !current.value?.preview) return false
  if (!dirty.value) {
    reviewOpen.value = false
    notice.value = '没有需要保存的修改。'
    return true
  }
  busy.value = 'save'
  error.value = ''
  notice.value = ''
  try {
    const saved = await props.request(`/api/nginx/file?path=${encodeURIComponent(currentPath.value)}`, {
      method: 'PUT',
      headers: { 'If-Match': current.value.version },
      body: JSON.stringify({ content: draft.value }),
    })
    applyLoadedFile(saved)
    syncRelatedDraftVersions(currentPath.value, saved)
    reviewOpen.value = false
    notice.value = '配置文件已保存，尚未生效；请点击「测试配置」，通过后再重载或重启 nginx。'
    await Promise.allSettled([loadStatus(), loadFiles()])
    return true
  } catch (cause) {
    if (cause.status === 412) {
      try {
        await fetchLatestForConflict()
      } catch (inner) {
        error.value = inner.message
      }
    } else {
      error.value = cause.message
    }
    return false
  } finally {
    busy.value = ''
  }
}

async function saveAllDirty() {
  if (busy.value || !dirtyPaths.value.length) return true
  const targets = dirtyPaths.value
  cacheCurrentDraft()
  busy.value = 'save'
  error.value = ''
  notice.value = ''
  const savedPaths = []
  try {
    for (const path of targets) {
      const entry = drafts.get(path)
      if (!entry) continue
      const saved = await props.request(`/api/nginx/file?path=${encodeURIComponent(path)}`, {
        method: 'PUT',
        headers: { 'If-Match': entry.current.version },
        body: JSON.stringify({ content: entry.draft }),
      })
      savedPaths.push(path)
      drafts.set(path, { current: saved, original: saved.content, draft: saved.content })
      if (path === currentPath.value) applyLoadedFile(saved)
      syncRelatedDraftVersions(path, saved)
    }
    notice.value = `已保存 ${savedPaths.length} 个配置文件；请测试配置通过后再重载。`
    await Promise.allSettled([loadStatus(), loadFiles()])
    return true
  } catch (cause) {
    const failedPath = targets[savedPaths.length] ?? currentPath.value
    if (cause.status === 412) {
      try {
        const latest = await fetchServerFile(failedPath)
        // 只更新该文件草稿条目的基准和版本号，保留草稿本身。
        // 不能在这里调 openFile(force)：busy='save' 会让 openFile 直接返回，且强制加载会覆盖用户草稿。
        const entry = drafts.get(failedPath)
        drafts.set(failedPath, { current: latest, original: latest.content, draft: entry ? entry.draft : latest.content })
        if (failedPath === currentPath.value) {
          await fetchLatestForConflict(latest)
        } else {
          // 非当前文件冲突：不切走当前视图、不弹无差异的对比框，指引用户切过去查看差异后再保存。
          conflictActive.value = false
          reviewOpen.value = false
          error.value = `${failedPath} 保存冲突：服务器文件已被外部修改，你的草稿已完整保留（此前已保存 ${savedPaths.length} 个文件）。请点击左侧「${failedPath}」查看差异后重新保存。`
        }
      } catch (inner) {
        error.value = `${failedPath}：${inner.message}`
      }
    } else {
      error.value = `${failedPath} 保存失败：${cause.message}${savedPaths.length ? `（此前 ${savedPaths.length} 个文件已保存）` : ''}`
    }
    return false
  } finally {
    busy.value = ''
  }
}

async function saveAndTest() {
  if (busy.value || saveAndTestBusy.value || !status.value?.ready || !current.value?.preview) return
  saveAndTestBusy.value = true
  try {
    if (hasUnsaved.value) {
      const ok = dirtyPaths.value.length > 1 ? await saveAllDirty() : await save()
      if (!ok) return
    }
    await testConfig()
  } finally {
    saveAndTestBusy.value = false
  }
}

function discardDraftToOriginal() {
  draft.value = original.value
  conflictActive.value = false
  reviewOpen.value = false
  error.value = ''
  notice.value = '已放弃草稿并采用服务器上的最新版本。'
}

async function jumpToError(item) {
  if (!item?.managed || !item.path) return
  if (item.path !== currentPath.value) {
    const opened = await openFile(item.path, { quiet: true })
    if (!opened) return
  }
  errorLine.value = null
  await nextTick()
  errorLine.value = item.line || null
  if (item.line) await nextTick(() => editorRef.value?.goToLine(item.line))
}

async function testConfig() {
  if (busy.value || !status.value?.ready) return
  busy.value = 'test'
  error.value = ''
  notice.value = ''
  errorLine.value = null
  showOutput.value = false
  showTestDetail.value = true
  let jump = null
  try {
    const result = await props.request('/api/nginx/test', { method: 'POST' })
    if (status.value) status.value = { ...status.value, lastTest: result, reloadable: result.passed && !result.stale }
    if (result.passed) {
      // 成功结果直接由下方测试结果横幅展示，不再在页顶重复弹一条绿色提示。
      notice.value = ''
    } else {
      error.value = '配置文件测试失败，请根据下方错误修正后重新测试。'
      showTestDetail.value = true
      jump = result.errors?.find(item => item.managed && item.path) ?? null
    }
  } catch (cause) {
    error.value = cause.message
  } finally {
    busy.value = ''
  }
  void loadActiveFiles()
  if (jump) await jumpToError(jump)
}

async function reloadNginx() {
  if (busy.value || !reloadable.value) return
  busy.value = 'reload'
  error.value = ''
  notice.value = ''
  actionFailure.value = null
  try {
    const result = await props.request('/api/nginx/reload', { method: 'POST' })
    notice.value = result.message || '配置已重载'
  } catch (cause) {
    error.value = ''
    actionFailure.value = { action: '重载', message: cause.message, output: cause.output || '' }
  } finally {
    busy.value = ''
    await loadStatus()
  }
}

async function restartNginx({ skipConfirm = false } = {}) {
  if (busy.value || !restartable.value) return false
  const modeText = status.value?.restartMode === 'systemd'
    ? `systemctl restart ${status.value?.service || 'nginx'}`
    : '先发送 quit 优雅退出（存在长连接时最长等待约 12 秒，超时则不启动新进程），退出后启动新进程'
  if (!skipConfirm && !window.confirm(`重启 nginx 会短暂中断当前连接（长连接可能被断开）。\n执行方式：${modeText}\n\n确定继续？`)) return false
  busy.value = 'restart'
  error.value = ''
  notice.value = ''
  actionFailure.value = null
  try {
    const result = await props.request('/api/nginx/restart', { method: 'POST' })
    notice.value = result.message || 'nginx 已重启'
    return true
  } catch (cause) {
    error.value = ''
    actionFailure.value = { action: '重启', message: cause.message, output: cause.output || '' }
    return false
  } finally {
    busy.value = ''
    await loadStatus()
  }
}

// 救援操作：nginx 未运行/重启失败后，一键先测试当前磁盘配置，通过后立即启动（不再要求人工 SSH）。
async function recoverTestAndStart() {
  if (busy.value || !status.value?.ready) return
  await testConfig()
  if (lastTest.value?.passed && !lastTest.value?.stale) await restartNginx({ skipConfirm: true })
}

function insertSnippet(event) {
  const id = event.target.value
  event.target.value = ''
  const snippet = NGINX_SNIPPETS.find(item => item.id === id)
  if (!snippet || busy.value || !current.value?.preview) return
  editorRef.value?.insertText(snippet.text)
  errorLine.value = null
  notice.value = `已把片段「${snippet.label}」插入到当前行下方（按当前缩进对齐，草稿未保存），可继续移动或修改。`
}

async function openHistory() {
  if (!currentPath.value || busy.value) return
  historyOpen.value = true
  backups.value = []
  historyPreview.value = null
  historyView.value = 'content'
  historyCopied.value = false
  historyLoading.value = true
  error.value = ''
  try {
    const data = await props.request(`/api/nginx/file/history?path=${encodeURIComponent(currentPath.value)}`)
    backups.value = data.backups ?? []
    if (backups.value.length) await previewBackup(backups.value[0])
  } catch (cause) {
    error.value = cause.message
    historyOpen.value = false
  } finally {
    historyLoading.value = false
  }
}

async function previewBackup(backup) {
  if (historyPreviewLoading.value) return
  historyPreviewLoading.value = true
  historyCopied.value = false
  try {
    const data = await props.request(`/api/nginx/file/history/content?path=${encodeURIComponent(currentPath.value)}&id=${encodeURIComponent(backup.id)}`)
    historyPreview.value = { ...backup, content: data.content }
  } catch (cause) {
    error.value = cause.message
  } finally {
    historyPreviewLoading.value = false
  }
}

async function copyHistoryContent() {
  if (!historyPreview.value?.content) return
  try {
    await navigator.clipboard?.writeText(historyPreview.value.content)
    historyCopied.value = true
  } catch {
    error.value = '复制失败，请手动选中内容复制。'
  }
}

function loadBackupToDraft() {
  if (!historyPreview.value || !current.value?.preview) return
  draft.value = historyPreview.value.content
  historyOpen.value = false
  errorLine.value = null
  notice.value = '历史版本已载入草稿，尚未保存；请检查后保存并测试。'
}

async function restoreBackup(backup) {
  if (busy.value || !current.value?.preview) return
  if (!window.confirm('恢复该历史版本会覆盖当前文件，当前内容会先自动存入历史。恢复后仍需测试配置并重载才会生效。确定继续？')) return
  busy.value = 'restore'
  error.value = ''
  notice.value = ''
  try {
    const restored = await props.request(`/api/nginx/file/restore?path=${encodeURIComponent(currentPath.value)}`, {
      method: 'POST',
      headers: { 'If-Match': current.value.version },
      body: JSON.stringify({ id: backup.id }),
    })
    applyLoadedFile(restored)
    historyOpen.value = false
    notice.value = '已恢复该历史版本，尚未生效；请先测试配置。'
    await Promise.allSettled([loadStatus(), loadFiles()])
  } catch (cause) {
    error.value = cause.message
    if (cause.status === 412) {
      try {
        await fetchLatestForConflict()
      } catch (inner) {
        error.value = inner.message
      }
    }
  } finally {
    busy.value = ''
  }
}

function openWizard() {
  if (!files.value.length) return
  wizardOpen.value = true
  wizardError.value = ''
  // 默认优先写入当前非主配置文件或 conf.d/ 下文件，只有没有分站文件时才落主配置 http 块。
  wizardTarget.value = files.value.find(file => file.path === currentPath.value && !file.main)?.path
    ?? files.value.find(file => !file.main && file.path.startsWith('conf.d/'))?.path
    ?? files.value.find(file => !file.main)?.path
    ?? files.value[0].path
  Object.assign(wizard, {
    serverName: '', listen: '80', mode: 'proxy', proxyTarget: '', staticRoot: '', index: 'index.html',
    websocket: false, clientMaxBodySize: '', comment: '',
  })
}

async function applyWizard() {
  wizardError.value = ''
  let block
  try {
    block = buildServerBlock(wizard)
  } catch (cause) {
    wizardError.value = cause.message
    return
  }
  const target = wizardTarget.value
  if (!target) {
    wizardError.value = '请选择要写入的配置文件'
    return
  }
  // 切换目标文件走草稿缓存，不会丢失其他文件的未保存草稿。
  if (target !== currentPath.value) {
    const opened = await openFile(target, { quiet: true })
    if (!opened) {
      wizardError.value = error.value || '无法打开目标文件'
      return
    }
  }
  if (!current.value?.preview) {
    wizardError.value = '目标文件无法编辑'
    return
  }
  const result = insertServerBlock(draft.value, block, { main: Boolean(current.value.main) })
  draft.value = result.text
  errorLine.value = null
  wizardOpen.value = false
  notice.value = result.placement === 'http'
    ? `已把站点配置插入 ${target} 的 http 块末尾（当前各文件草稿均已保留），请检查后保存并测试。`
    : `已把站点配置追加到 ${target} 末尾（当前各文件草稿均已保留），请检查后保存并测试。`
}

onMounted(async () => {
  window.addEventListener?.('beforeunload', warnUnload)
  window.addEventListener?.('focus', checkExternalChange)
  externalTimer = globalThis.setInterval?.(() => { void checkExternalChange() }, 45000) ?? null
  await loadStatus()
  if (status.value?.enabled && status.value?.ready) {
    await loadFiles()
    void loadActiveFiles()
    const initial = files.value.find(file => file.main) ?? files.value[0]
    if (initial) await openFile(initial.path, { force: true })
  }
})
onBeforeUnmount(() => {
  window.removeEventListener?.('beforeunload', warnUnload)
  window.removeEventListener?.('focus', checkExternalChange)
  if (externalTimer && globalThis.clearInterval) globalThis.clearInterval(externalTimer)
  externalTimer = null
  emit('dirty-change', false)
})
</script>

<template>
  <main class="workspace-main nginx-page" aria-labelledby="workspace-title">
    <div v-if="error" class="notice notice-error nginx-alert" role="alert">
      <span>{{ error }}</span>
      <button type="button" class="nginx-alert-close" aria-label="关闭错误提示" @click="error = ''">×</button>
    </div>
    <div v-if="notice" class="notice notice-success nginx-alert" role="status">
      <span>{{ notice }}</span>
      <button type="button" class="nginx-alert-close" aria-label="关闭提示" @click="notice = ''">×</button>
    </div>

    <section v-if="status" class="nginx-status-card" aria-label="nginx 环境">
      <div v-if="!status.enabled" class="nginx-empty-state">
        <strong>未启用 Nginx 配置管理</strong>
        <p>在 config.yaml 中添加 nginx 段并重启面板后，就可以在这里浏览和编辑配置文件、测试配置并重载。</p>
        <pre>nginx:
  enabled: true
  # 以下留空会自动探测，路径不同时再手动指定
  # bin: /usr/local/nginx/sbin/nginx
  # conf: /etc/nginx/nginx.conf
  # service: nginx</pre>
      </div>
      <template v-else>
        <div class="nginx-status-row">
          <span class="nginx-version">{{ status.ready ? `nginx ${status.version || '已识别'}` : 'nginx 未就绪' }}</span>
          <span v-if="status.running === true" class="nginx-pill is-running">运行中</span>
          <span v-else-if="status.running === false" class="nginx-pill is-stopped">未运行</span>
          <span v-else-if="status.ready" class="nginx-pill">运行状态未知</span>
          <span v-if="status.ready" class="nginx-pill" :class="status.writable ? 'is-running' : 'is-danger'">{{ status.writable ? '配置目录可写' : '配置目录不可写' }}</span>
          <span v-if="status.ready" class="nginx-pill">重启方式：{{ status.restartMode === 'systemd' ? `systemctl restart ${status.service}` : 'nginx -s quit 后启动' }}</span>
          <span v-if="status.pendingApply === true" class="nginx-pill is-warn" title="磁盘上的配置与最近一次成功重载/重启的配置不同">有未重载生效的修改</span>
          <span v-else-if="status.pendingApply === false" class="nginx-pill is-ok-soft" title="当前磁盘配置与最近一次成功重载/重启的配置一致">运行配置与磁盘一致</span>
          <span class="nginx-status-spacer"></span>
          <button v-if="status.ready" type="button" class="button button-secondary button-small" @click="showEnvDetail = !showEnvDetail">{{ showEnvDetail ? '收起详情' : '路径详情' }}</button>
          <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || statusLoading" @click="refreshAll">刷新环境</button>
          <button v-if="status.ready" type="button" class="button button-primary button-small" :disabled="Boolean(busy) || !files.length" @click="openWizard">
            <UiIcon name="plus" :size="13" />新增站点
          </button>
        </div>
        <p v-if="!status.ready" class="nginx-problem" role="alert">{{ status.problem }}</p>
        <p v-else-if="!status.writable" class="nginx-problem" role="alert">
          当前运行账号无法写入 {{ status.confDir }}（{{ status.writableError || '权限不足' }}）。可以查看、编辑草稿和测试，但保存会失败，请检查目录权限和属主。
        </p>
        <dl v-if="status.ready && showEnvDetail" class="nginx-meta">
          <div><dt>主配置</dt><dd><code>{{ status.conf }}</code><span class="nginx-source">{{ sourceLabel(status.confSource) }}</span></dd></div>
          <div><dt>nginx 程序</dt><dd><code>{{ status.bin }}</code><span class="nginx-source">{{ sourceLabel(status.binSource) }}</span></dd></div>
        </dl>
      </template>
    </section>

    <div v-if="status?.enabled && status?.ready" class="nginx-layout">
      <aside class="nginx-side" aria-label="配置文件与结构大纲">
        <section class="nginx-side-section nginx-files-section">
          <div class="nginx-side-title">
            <span>{{ searchMode === 'name' ? '配置文件' : '内容搜索' }} <small v-if="searchMode === 'name' && dirtyPaths.length" class="nginx-side-dirty">{{ dirtyPaths.length }} 个未保存</small></span>
            <div class="nginx-mini-tabs" role="group" aria-label="搜索方式">
              <button type="button" :class="{ on: searchMode === 'name' }" @click="searchMode = 'name'">文件</button>
              <button type="button" :class="{ on: searchMode === 'content' }" @click="searchMode = 'content'">搜内容</button>
            </div>
          </div>
          <template v-if="searchMode === 'name'">
            <div v-if="files.length > 6" class="nginx-file-search">
              <input v-model="fileQuery" type="search" placeholder="筛选文件名…" aria-label="筛选配置文件">
            </div>
            <div class="nginx-file-list">
              <p v-if="filesLoading" class="nginx-side-hint">正在加载…</p>
              <p v-else-if="!files.length" class="nginx-side-hint">没有找到可管理的配置文件</p>
              <p v-else-if="!visibleFiles.length" class="nginx-side-hint">没有匹配的文件</p>
              <template v-else>
                <button v-for="file in visibleFiles" :key="file.path" type="button" class="nginx-file-row"
                  :class="{ selected: file.path === currentPath }" :disabled="opening || Boolean(busy)" :title="file.linkTo ? `${file.path}（软链接 → ${file.linkTo}，保存的是同一文件）` : file.path" @click="openFile(file.path)">
                  <UiIcon name="file" :size="13" />
                  <span class="nginx-file-name">{{ file.path }}</span>
                  <span v-if="isFileDirty(file.path)" class="nginx-dirty-dot" title="有未保存草稿">●</span>
                  <small v-else-if="file.main">主配置</small>
                  <small v-else-if="file.linkTo" title="软链接入口，指向另一文件条目">链接</small>
                </button>
              </template>
            </div>
          </template>
          <template v-else>
            <form class="nginx-file-search nginx-search-form" @submit.prevent="runContentSearch">
              <input v-model="contentQuery" type="search" placeholder="搜配置内容，回车查找…" aria-label="搜索配置内容">
              <button type="submit" class="button button-secondary button-small" :disabled="contentSearching || !contentQuery.trim()">{{ contentSearching ? '…' : '查找' }}</button>
            </form>
            <div class="nginx-file-list nginx-search-list">
              <p v-if="!contentSearched" class="nginx-side-hint">在全部可管理配置文件中搜索内容（含域名、端口、指令）。</p>
              <p v-else-if="!contentResults.length" class="nginx-side-hint">没有匹配的内容。</p>
              <template v-else>
                <button v-for="(hit, index) in contentResults" :key="`${hit.path}-${hit.line}-${index}`" type="button" class="nginx-search-hit"
                  :title="`打开 ${hit.path} 并跳到第 ${hit.line} 行`" @click="jumpToSearchHit(hit)">
                  <code>{{ hit.path }}:{{ hit.line }}</code><span>{{ hit.text }}</span>
                </button>
                <p v-if="contentTruncated" class="nginx-side-hint">结果过多，仅显示前 {{ contentResults.length }} 条，请细化关键词。</p>
              </template>
            </div>
          </template>
        </section>

        <section class="nginx-side-section nginx-outline-section">
          <div class="nginx-side-title">
            <span>结构大纲 <small v-if="outline.length">{{ outlineQuery ? `${visibleOutline.length} / ` : '' }}{{ outline.length }} 个块</small></span>
            <small class="nginx-side-hint-inline">点击跳转行</small>
          </div>
          <div v-if="outline.length > 5" class="nginx-outline-scope" role="group" aria-label="大纲显示范围">
            <button type="button" :class="{ on: outlineScope === 'all' }" @click="outlineScope = 'all'">全部块</button>
            <button type="button" :class="{ on: outlineScope === 'sites' }" title="只显示 server 和 upstream 块，隐藏嵌套的 location" @click="outlineScope = 'sites'">仅 server / 上游</button>
          </div>
          <div v-if="outline.length > 5" class="nginx-file-search">
            <input v-model="outlineQuery" type="search" placeholder="筛选块：如 /api、server…" aria-label="筛选结构大纲">
          </div>
          <div ref="outlineListRef" class="nginx-outline">
            <p v-if="!current?.preview" class="nginx-side-hint">打开配置文件后显示</p>
            <p v-else-if="!outline.length" class="nginx-side-hint">未识别到配置块</p>
            <p v-else-if="!visibleOutline.length" class="nginx-side-hint">没有匹配的配置块</p>
            <template v-else>
              <button v-for="(item, index) in visibleOutline" :key="`${item.line}-${index}`" type="button" class="nginx-outline-row"
                :class="{ active: `${item.depth}:${item.line}` === activeOutlineKey }" :style="{ paddingLeft: 8 + Math.min(item.depth, 6) * 11 + 'px' }"
                :title="`跳转到第 ${item.line} 行：${item.label}`" @click="goToOutlineItem(item)">
                <span class="nginx-outline-label">{{ item.label }}</span>
                <small v-if="item.detail">{{ item.detail }}</small>
              </button>
            </template>
          </div>
        </section>
      </aside>

      <section class="nginx-editor-panel" aria-label="配置编辑器">
        <header class="nginx-editor-head">
          <div class="nginx-editor-title">
            <strong>{{ currentPath || '配置文件' }}</strong>
            <span v-if="current?.main" class="nginx-tag">主配置</span>
            <span v-if="dirty" class="nginx-tag is-warn">未保存</span>
            <span v-else-if="current?.preview" class="nginx-tag is-clean">已保存</span>
          </div>
          <div v-if="current?.preview" class="nginx-editor-tools">
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !draft"
              title="按花括号层级重新缩进，只修改草稿，可撤销" @click="formatDraft">格式化</button>
            <select class="nginx-snippet-select" aria-label="插入常用片段" :disabled="Boolean(busy)" @change="insertSnippet">
              <option value="">插入片段…</option>
              <option v-for="snippet in NGINX_SNIPPETS" :key="snippet.id" :value="snippet.id">{{ snippet.label }}</option>
            </select>
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy)" @click="openHistory">历史版本</button>
            <button v-if="dirty" type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || opening"
              title="放弃当前文件的未保存草稿并重新读取" @click="reloadCurrentFromDisk">还原读取</button>
          </div>
        </header>

        <div v-if="current?.preview" class="nginx-workflow-bar">
          <ol class="nginx-steps" aria-label="配置生效流程">
            <li :class="{ 'is-done': !hasUnsaved, 'is-active': hasUnsaved }"><b>1</b>保存修改</li>
            <li class="nginx-step-arrow">→</li>
            <li :class="{ 'is-done': !hasUnsaved && testFreshPassed, 'is-active': !hasUnsaved && !testFreshPassed }"><b>2</b>测试配置</li>
            <li class="nginx-step-arrow">→</li>
            <li :class="{ 'is-active': reloadable }"><b>3</b>重载 / 重启生效</li>
          </ol>
          <div class="nginx-flow-actions">
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !dirty" @click="reviewOpen = true">
              差异<template v-if="dirty"> (+{{ diffStats.add }}/-{{ diffStats.remove }})</template>
            </button>
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !dirty" @click="save">{{ busy === 'save' ? '保存中…' : '保存' }}</button>
            <button type="button" class="button button-primary button-small" :disabled="Boolean(busy) || saveAndTestBusy || !status?.ready"
              title="有未保存修改时先保存（含其他文件草稿则保存全部），保存成功后立即执行 nginx -t 测试；不会自动重载"
              @click="saveAndTest">{{ saveAndTestBusy ? '保存并测试中…' : '保存并测试' }}</button>
            <button v-if="dirtyPaths.length > 1" type="button" class="button button-secondary button-small" :disabled="Boolean(busy)" @click="saveAllDirty">保存全部 ({{ dirtyPaths.length }})</button>
            <span class="nginx-action-divider"></span>
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !status?.ready" @click="testConfig">{{ busy === 'test' ? '测试中…' : '测试配置' }}</button>
            <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !reloadable" :title="reloadHint" @click="reloadNginx">{{ busy === 'reload' ? '重载中…' : '重载' }}</button>
            <button type="button" class="button nginx-btn-danger button-small" :disabled="Boolean(busy) || !restartable" :title="restartable ? '重启 nginx 使配置生效（会短暂中断连接）' : reloadHint" @click="restartNginx">{{ busy === 'restart' ? '重启中…' : '重启' }}</button>
          </div>
        </div>
        <div v-if="current?.preview && (!reloadable || dirtyPaths.some(p => p !== currentPath))" class="nginx-gate-hint">
          <UiIcon :name="reloadable ? 'check' : 'info'" :size="13" />
          <span>{{ reloadHint }}</span>
          <span v-if="dirtyPaths.some(p => p !== currentPath)" class="nginx-other-dirty">
            其他文件也有未保存草稿（{{ dirtyPaths.filter(p => p !== currentPath).join('、') }}）
            <button type="button" class="notice-action" @click="saveAllDirty">全部保存</button>
          </span>
        </div>

        <div v-if="current?.preview" class="nginx-breadcrumb" aria-label="光标所在配置块">
          <template v-if="crumbs.length">
            <template v-for="(crumb, index) in crumbs" :key="index">
              <span v-if="index" class="nginx-crumb-sep">›</span><span>{{ crumb }}</span>
            </template>
          </template>
          <span v-else>文件顶部</span>
          <span class="nginx-cursor">第 {{ cursor.line }} 行，第 {{ cursor.column }} 列 · Ctrl/Cmd+S 保存 · Ctrl/Cmd+G 跳行</span>
        </div>

        <div v-if="currentNotLoaded" class="nginx-unloaded-bar" role="status">
          <UiIcon name="info" :size="13" />
          <span><strong>此文件未被当前 nginx 配置加载</strong>（nginx -T 中未出现）：保存和重载也不会让它生效，请检查是否已被 include。</span>
        </div>
        <div v-if="externalChanged" class="nginx-unloaded-bar is-conflict" role="status">
          <UiIcon name="info" :size="13" />
          <span>服务器上的当前文件刚被外部修改，你的草稿尚未保存。</span>
          <button type="button" class="notice-action" @click="fetchLatestForConflict().catch(c => { error = c.message })">对比差异</button>
          <button type="button" class="nginx-alert-close" aria-label="忽略本次提醒" @click="externalChanged = false">×</button>
        </div>

        <div v-if="actionFailure" class="nginx-failure-box" role="alert">
          <div class="nginx-failure-head">
            <strong>{{ actionFailure.message }}</strong>
            <div class="nginx-failure-actions">
              <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !status?.ready" @click="recoverTestAndStart">
                {{ busy === 'test' || busy === 'restart' ? '处理中…' : (status?.running === false ? '测试并启动 nginx' : '测试并重启恢复') }}
              </button>
              <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy)" title="从当前文件的历史版本中选择一份恢复" @click="openHistory">从历史恢复当前文件</button>
              <button type="button" class="nginx-alert-close" aria-label="关闭失败详情" @click="actionFailure = null">×</button>
            </div>
          </div>
          <pre v-if="actionFailure.output" class="nginx-failure-output">{{ actionFailure.output }}</pre>
        </div>

        <div v-if="lastTest" class="nginx-test-result" :class="testBannerTone" role="status">
          <div class="nginx-test-head">
            <UiIcon :name="testBannerTone === 'is-passed' ? 'check' : 'info'" :size="15" />
            <strong v-if="testBannerTone === 'is-passed'">配置文件测试成功（无警告）</strong>
            <strong v-else-if="testBannerTone === 'is-warn'">测试通过，但有 {{ testWarnList.length }} 条警告（可能被忽略，建议处理）</strong>
            <strong v-else-if="lastTest.passed && lastTest.stale">配置在测试后已修改，需要重新测试</strong>
            <strong v-else>配置文件测试失败</strong>
            <time :datetime="lastTest.at">{{ formatTime(lastTest.at) }}</time>
            <span class="nginx-status-spacer"></span>
            <button v-if="testIssueItems.length" type="button" class="notice-action"
              @click="lastTest.passed ? (showWarnings = !showWarnings) : (showTestDetail = !showTestDetail)">
              {{ lastTest.passed ? (showWarnings ? '收起警告' : `展开 ${testIssueItems.length} 条警告`) : (showTestDetail ? '收起错误' : `展开 ${testIssueItems.length} 个问题`) }}
            </button>
            <button v-if="lastTest.output" type="button" class="notice-action" @click="showOutput = !showOutput">{{ showOutput ? '收起原始输出' : '原始输出' }}</button>
          </div>
          <p v-if="hasServerNameConflictWarn" class="nginx-warn-tip">检测到 server_name 冲突（ignored）：重复的同名站点会被 nginx 忽略，请修改域名或监听端口后再重载。</p>
          <ul v-if="testIssueItems.length && (lastTest.passed ? (!lastTest.stale && showWarnings) : showTestDetail)" class="nginx-test-errors">
            <li v-for="(item, index) in testIssueItems" :key="index">
              <button v-if="item.managed && item.path" type="button" class="nginx-error-link" @click="jumpToError(item)">
                <code>{{ item.level }} · {{ item.path }}<template v-if="item.line">:{{ item.line }}</template></code><span>{{ item.message }}</span>
              </button>
              <span v-else><code v-if="item.file">{{ item.level }} · {{ item.file }}<template v-if="item.line">:{{ item.line }}</template></code> {{ item.message }}</span>
            </li>
          </ul>
          <pre v-if="showOutput && lastTest.output" class="nginx-test-output">{{ lastTest.output }}</pre>
        </div>

        <div class="nginx-editor-body">
          <div v-if="!current" class="nginx-empty">
            <strong>选择配置文件</strong>
            <p>从左侧选择要查看或修改的 nginx 配置文件，也可以点击「新增站点」生成一段配置。</p>
          </div>
          <div v-else-if="!current.preview" class="nginx-empty">
            <strong>无法预览</strong>
            <p>{{ current.reason || '文件不是 UTF-8 文本或超过 1 MiB。' }}</p>
          </div>
          <NginxEditor v-else :key="currentPath" ref="editorRef" :model-value="draft" :error-line="errorLine" @update:model-value="onDraftUpdate" @cursor="cursor = $event" @save="save" />
        </div>

        <footer class="nginx-editor-foot">
          <span>保存只写入文件，不会自动生效；测试通过后重载或重启才会应用。支持 .conf 及 sites-available/sites-enabled（软链接写入其指向的真实文件）；目录外绝对 include 改动需手动重新测试确认。</span>
          <span v-if="conflictActive" class="nginx-dirty-hint">与服务器版本存在冲突</span>
          <span v-else-if="dirty" class="nginx-dirty-hint">当前有未保存的修改。</span>
        </footer>
      </section>
    </div>

    <OpsDialog v-if="reviewOpen" class="nginx-review-modal" labelledby="nginx-review-title" :busy="Boolean(busy)" @close="reviewOpen = false">
      <section class="modal-section nginx-flex-modal">
        <h2 id="nginx-review-title">{{ conflictActive ? '与服务器最新版本对比' : '保存前差异预览' }} · {{ currentPath }}</h2>
        <p class="field-hint">
          <template v-if="conflictActive">红色为服务器当前内容，绿色为你的草稿。草稿未被覆盖；选择「覆盖保存」前请确认差异。</template>
          <template v-else>对比服务器已保存内容与当前草稿：新增 {{ diffStats.add }} 行，删除 {{ diffStats.remove }} 行。</template>
        </p>
        <div class="nginx-diff-box">
          <DiffView :before="original" :after="draft" left-label="服务器当前内容" right-label="当前草稿" title="差异" empty-text="当前草稿与基准内容一致，没有差异。" />
        </div>
        <div class="modal-actions">
          <Button variant="outline" :disabled="Boolean(busy)" @click="reviewOpen = false">继续编辑</Button>
          <Button v-if="dirty" variant="outline" :disabled="Boolean(busy)" @click="discardDraftToOriginal">采用服务器版本</Button>
          <Button v-if="dirty" :disabled="Boolean(busy)" @click="save">{{ busy === 'save' ? '保存中…' : conflictActive ? '用我的草稿覆盖保存' : '确认并保存' }}</Button>
        </div>
      </section>
    </OpsDialog>

    <OpsDialog v-if="historyOpen" class="nginx-history-modal" labelledby="nginx-history-title" :busy="Boolean(busy)" @close="historyOpen = false">
      <section class="modal-section nginx-flex-modal">
        <div class="nginx-modal-head">
          <h2 id="nginx-history-title">历史版本 · {{ currentPath }}</h2>
          <p class="field-hint">每次保存或恢复前都会把旧内容存为历史，每个文件最多保留 10 个版本<template v-if="backups.length">（当前 {{ backups.length }} 个）</template>。</p>
        </div>
        <p v-if="historyLoading" class="field-hint">正在加载…</p>
        <p v-else-if="!backups.length" class="field-hint">还没有历史版本，保存一次后才会产生。</p>
        <div v-else class="nginx-history-layout">
          <ul class="nginx-history-list" aria-label="历史版本列表">
            <li v-for="backup in backups" :key="backup.id">
              <button type="button" class="nginx-history-row" :class="{ selected: historyPreview?.id === backup.id }" @click="previewBackup(backup)">
                <span class="nginx-history-time" :title="formatTime(backup.time)">{{ formatRelativeTime(backup.time) }}</span>
                <small>{{ formatBytes(backup.size) }}</small>
              </button>
            </li>
          </ul>
          <div class="nginx-history-preview">
            <template v-if="historyPreview">
              <div class="nginx-history-preview-head">
                <div class="nginx-history-preview-meta">
                  <strong :title="formatTime(historyPreview.time)">{{ formatTime(historyPreview.time) }}</strong>
                  <span>{{ formatBytes(historyPreview.size) }}</span>
                  <span v-if="historyMatchesCurrent" class="nginx-history-current-tag">与当前一致</span>
                  <span v-else class="nginx-history-diff-tag">+{{ historyDiffStats.add }} / -{{ historyDiffStats.remove }}</span>
                </div>
                <div class="nginx-history-tools">
                  <button type="button" class="nginx-history-tool" :class="{ selected: historyView === 'content' }" @click="historyView = 'content'">原文</button>
                  <button type="button" class="nginx-history-tool" :class="{ selected: historyView === 'diff' }" @click="historyView = 'diff'">对比当前</button>
                  <button type="button" class="nginx-history-tool" :disabled="!historyPreview.content" @click="copyHistoryContent">{{ historyCopied ? '已复制' : '复制' }}</button>
                </div>
              </div>
              <div v-if="historyView === 'diff'" class="nginx-diff-box nginx-history-diff">
                <DiffView :before="historyPreview.content" :after="original" left-label="所选历史版本" right-label="当前文件" title="差异" empty-text="该版本与当前文件内容一致，没有差异。" />
              </div>
              <div v-else class="nginx-history-editor"><NginxEditor :model-value="historyPreview.content" readonly /></div>
              <p class="field-hint nginx-history-note">「载入草稿」只把内容填入编辑器，需再保存并测试；「恢复此版本」直接覆盖服务器文件，当前内容会先存入历史。</p>
              <div class="nginx-history-actions">
                <button type="button" class="button button-secondary button-small" :disabled="Boolean(busy) || !current?.preview" @click="loadBackupToDraft">载入草稿</button>
                <button type="button" class="button button-primary button-small" :disabled="Boolean(busy) || !current?.preview" @click="restoreBackup(historyPreview)">恢复此版本</button>
              </div>
            </template>
            <p v-else class="field-hint">{{ historyPreviewLoading ? '正在读取…' : '选择左侧版本查看内容，可载入草稿或直接恢复。' }}</p>
          </div>
        </div>
        <div class="modal-actions"><Button variant="outline" @click="historyOpen = false">关闭</Button></div>
      </section>
    </OpsDialog>

    <OpsDialog v-if="wizardOpen" class="nginx-wizard-modal" labelledby="nginx-wizard-title" :busy="Boolean(busy)" @close="wizardOpen = false">
      <section class="modal-section nginx-flex-modal">
        <div class="nginx-modal-head">
          <h2 id="nginx-wizard-title">新增站点</h2>
          <p class="field-hint">填写后先生成配置文本插入编辑器草稿（不影响其他文件草稿），确认无误再保存、测试、重载。</p>
        </div>
        <form class="nginx-wizard-form" @submit.prevent="applyWizard">
          <div class="nginx-wizard-field span-2">
            <label for="nginx-wizard-name">域名</label>
            <input id="nginx-wizard-name" v-model="wizard.serverName" name="serverName" placeholder="example.com 或 example.com www.example.com" maxlength="200" required autocomplete="off" spellcheck="false">
            <small v-if="wizardDuplicateNames.length" class="nginx-warn-inline">注意：目标文件中已存在同名 server_name（{{ wizardDuplicateNames.join('、') }}），若监听端口也相同，测试虽可能通过但 nginx 会忽略新站点。</small>
          </div>
          <div class="nginx-wizard-field">
            <label for="nginx-wizard-listen">监听端口</label>
            <input id="nginx-wizard-listen" v-model="wizard.listen" name="listen" type="number" min="1" max="65535" required>
          </div>
          <div class="nginx-wizard-field">
            <label for="nginx-wizard-mode">站点类型</label>
            <select id="nginx-wizard-mode" v-model="wizard.mode" name="mode">
              <option value="proxy">反向代理到后端服务</option>
              <option value="static">静态文件目录</option>
            </select>
          </div>
          <template v-if="wizard.mode === 'proxy'">
            <div class="nginx-wizard-field span-2">
              <label for="nginx-wizard-target">后端地址</label>
              <input id="nginx-wizard-target" v-model="wizard.proxyTarget" name="proxyTarget" placeholder="127.0.0.1:8080 或 http://127.0.0.1:8080" autocomplete="off" spellcheck="false">
            </div>
          </template>
          <template v-else>
            <div class="nginx-wizard-field">
              <label for="nginx-wizard-root">静态目录</label>
              <input id="nginx-wizard-root" v-model="wizard.staticRoot" name="staticRoot" placeholder="/data/www/example" autocomplete="off" spellcheck="false">
            </div>
            <div class="nginx-wizard-field">
              <label for="nginx-wizard-index">默认首页</label>
              <input id="nginx-wizard-index" v-model="wizard.index" name="index" placeholder="index.html">
            </div>
          </template>
          <div class="nginx-wizard-field">
            <label for="nginx-wizard-body">上传大小限制（可选）</label>
            <input id="nginx-wizard-body" v-model="wizard.clientMaxBodySize" name="clientMaxBodySize" placeholder="留空默认 1m，填 50m / 0">
          </div>
          <div class="nginx-wizard-field">
            <label for="nginx-wizard-comment">备注（可选）</label>
            <input id="nginx-wizard-comment" v-model="wizard.comment" name="comment" placeholder="例如 官网 / 管理后台" maxlength="80">
          </div>
          <label v-if="wizard.mode === 'proxy'" class="nginx-check span-2">
            <input v-model="wizard.websocket" type="checkbox"> 支持 WebSocket（转发 Upgrade 头）
          </label>
          <div class="nginx-wizard-field span-2">
            <label for="nginx-wizard-file">写入文件</label>
            <select id="nginx-wizard-file" v-model="wizardTarget" name="target">
              <option v-for="file in files" :key="file.path" :value="file.path">{{ file.path }}{{ file.main ? '（主配置：插入 http 块末尾）' : file.linkTo ? `（软链接 → ${file.linkTo}）` : '（追加到文件末尾）' }}</option>
            </select>
            <small class="field-hint">非主配置会追加在文件末尾，需确认该文件已被 include 到 http 块内。</small>
          </div>
          <div class="nginx-wizard-preview span-2">
            <div class="nginx-wizard-preview-head">生成的配置预览</div>
            <pre v-if="wizardBlock.text">{{ wizardBlock.text }}</pre>
            <p v-else class="field-hint">{{ wizardBlock.error ? `填写完整后在这里显示预览（${wizardBlock.error}）。` : '填写完整后在这里显示生成的配置。' }}</p>
          </div>
        </form>
        <p v-if="wizardError" class="form-error nginx-modal-error" role="alert">{{ wizardError }}</p>
        <div class="modal-actions nginx-modal-foot">
          <Button variant="outline" :disabled="Boolean(busy)" @click="wizardOpen = false">取消</Button>
          <Button type="button" :disabled="Boolean(busy)" @click="applyWizard">插入到编辑器</Button>
        </div>
      </section>
    </OpsDialog>
  </main>
</template>

<style scoped>
/* 编辑器页固定为一屏高：浏览器窗口不滚动，只有代码区、文件列表和大纲内部滚动，工具栏始终可见。 */
.nginx-page { display: flex; flex-direction: column; gap: 10px; box-sizing: border-box; height: calc(100dvh - var(--topbar-height)); min-height: 520px; overflow: hidden; padding-top: 12px; padding-bottom: 12px; }
.nginx-page > .notice { margin: 0; flex: 0 0 auto; max-height: 100px; overflow-y: auto; }
.nginx-alert { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
.nginx-alert span { min-width: 0; overflow-wrap: anywhere; }
.nginx-alert-close { flex: 0 0 auto; padding: 0 4px; border: 0; background: transparent; color: inherit; font-size: 18px; line-height: 1.2; cursor: pointer; opacity: 0.75; }
.nginx-alert-close:hover { opacity: 1; }
.nginx-muted { color: var(--muted); }

.nginx-status-card { flex: 0 0 auto; border: 1px solid var(--line); border-radius: var(--radius); background: var(--surface); box-shadow: var(--card-shadow); padding: 8px 12px; }
.nginx-status-row { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; }
.nginx-status-spacer { flex: 1; }
.nginx-version { font-weight: 650; font-size: 14px; }
.nginx-pill { display: inline-flex; align-items: center; min-height: 22px; padding: 1px 8px; border: 1px solid var(--line-strong); border-radius: 999px; color: var(--secondary); background: var(--soft); font-size: 12px; }
.nginx-pill.is-running { color: var(--green); border-color: var(--green-line); background: var(--green-soft); }
.nginx-pill.is-stopped { color: var(--secondary); }
.nginx-pill.is-danger { color: var(--danger); border-color: var(--danger-line); background: var(--danger-soft); }
.nginx-pill.is-warn { color: var(--amber); border-color: var(--amber-line); background: var(--amber-soft); }
.nginx-pill.is-ok-soft { color: var(--accent); border-color: var(--accent-line); background: var(--accent-soft); }
.nginx-problem { margin-top: 10px; padding: 8px 10px; border: 1px solid var(--amber-line); border-radius: 6px; background: var(--amber-soft); color: var(--amber); font-size: 13px; overflow-wrap: anywhere; }
.nginx-meta { display: grid; gap: 4px; margin: 10px 0 0; padding-top: 10px; border-top: 1px solid var(--line); }
.nginx-meta > div { display: grid; grid-template-columns: 84px minmax(0, 1fr); align-items: baseline; gap: 8px; font-size: 12px; }
.nginx-meta dt { color: var(--muted); }
.nginx-meta dd { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin: 0; min-width: 0; }
.nginx-meta code { color: var(--ink); font-size: 12px; overflow-wrap: anywhere; }
.nginx-source { color: var(--muted); font-size: 11px; }
.nginx-empty-state { display: grid; gap: 8px; }
.nginx-empty-state p { color: var(--secondary); font-size: 13px; }
.nginx-empty-state pre { margin: 0; padding: 10px 12px; border: 1px solid var(--line); border-radius: 6px; background: var(--soft); font-size: 12px; overflow: auto; }

.nginx-layout { display: grid; grid-template-columns: 272px minmax(0, 1fr); flex: 1 1 auto; min-height: 0; height: auto; border: 1px solid var(--line); border-radius: var(--radius); background: var(--surface); box-shadow: var(--card-shadow); overflow: hidden; }
.nginx-side { display: flex; flex-direction: column; min-height: 0; overflow: hidden; border-right: 1px solid var(--line); background: var(--soft); }
.nginx-side-section { display: flex; flex-direction: column; min-height: 0; }
/* 文件区按内容自然高度排列且不参与压缩（列表自身限高内部滚动），保证任何视口下都不会溢出压到大纲。 */
.nginx-files-section { flex: 0 0 auto; overflow: hidden; border-bottom: 1px solid var(--line); }
.nginx-outline-section { flex: 1 1 auto; min-height: 120px; overflow: hidden; }
.nginx-side-title { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; gap: 6px; padding: 10px 12px 6px; color: var(--secondary); font-size: 12px; font-weight: 600; }
.nginx-side-title small { color: var(--muted); font-weight: 400; }
.nginx-side-hint-inline { font-size: 11px; }
.nginx-side-dirty { color: var(--amber) !important; }
.nginx-mini-tabs { display: inline-flex; gap: 2px; padding: 1px; border: 1px solid var(--line); border-radius: 5px; background: var(--surface); }
.nginx-mini-tabs button { border: 0; background: transparent; color: var(--muted); font-size: 11px; padding: 1px 7px; border-radius: 4px; cursor: pointer; }
.nginx-mini-tabs button.on { background: var(--accent-soft); color: var(--accent); font-weight: 600; }
.nginx-search-form { display: flex; gap: 5px; }
.nginx-search-form input { flex: 1; min-width: 0; }
.nginx-search-hit { display: grid; gap: 2px; width: 100%; padding: 5px 8px; border: 1px solid var(--line); border-radius: 5px; background: var(--surface); text-align: left; cursor: pointer; }
.nginx-search-hit:hover { border-color: var(--accent-line); background: var(--accent-soft); }
.nginx-search-hit code { font-size: 11px; color: var(--accent); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nginx-search-hit span { font-size: 11px; color: var(--secondary); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nginx-outline-scope { flex: 0 0 auto; display: flex; gap: 4px; padding: 0 10px 4px; }
.nginx-outline-scope button { flex: 1 1 0; min-width: 0; border: 1px solid var(--line); border-radius: 5px; background: var(--surface); color: var(--muted); font-size: 11px; padding: 3px 6px; line-height: 1.3; white-space: nowrap; cursor: pointer; }
.nginx-outline-scope button.on { border-color: var(--accent-line); background: var(--accent-soft); color: var(--accent); }
.nginx-file-search { flex: 0 0 auto; padding: 2px 10px 6px; }
.nginx-file-search input { width: 100%; min-height: 28px; padding: 3px 8px; border: 1px solid var(--line-strong); border-radius: 6px; background: var(--surface); color: var(--ink); font-size: 12px; box-sizing: border-box; }
.nginx-side-hint { margin: 2px 8px 8px; color: var(--muted); font-size: 12px; }
.nginx-file-list { flex: 0 0 auto; min-height: 0; max-height: 164px; overflow-y: auto; overscroll-behavior: contain; display: grid; align-content: start; gap: 2px; padding: 2px 8px 8px; }
.nginx-file-row { display: flex; align-items: center; gap: 6px; width: 100%; min-height: 30px; padding: 4px 8px; border: 1px solid transparent; border-radius: 6px; background: transparent; color: var(--ink); text-align: left; font-size: 12px; }
.nginx-file-row:hover:not(:disabled) { background: var(--hover); }
.nginx-file-row.selected { border-color: var(--accent-line); background: var(--accent-soft); color: var(--accent); font-weight: 600; }
.nginx-file-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nginx-file-row small { flex: 0 0 auto; color: var(--muted); font-size: 10px; font-weight: 400; }
.nginx-dirty-dot { flex: 0 0 auto; color: var(--amber); font-size: 10px; }
.nginx-outline { flex: 1 1 auto; min-height: 0; overflow-y: auto; overscroll-behavior: contain; display: grid; align-content: start; gap: 1px; padding: 2px 6px 10px; }
.nginx-outline-row { display: grid; gap: 1px; width: 100%; padding: 4px 8px; border: 0; border-radius: 5px; background: transparent; color: var(--secondary); text-align: left; font-size: 12px; cursor: pointer; }
.nginx-outline-row:hover { background: var(--hover); color: var(--ink); }
.nginx-outline-row.active { background: var(--accent-soft); color: var(--accent); }
.nginx-outline-label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nginx-outline-row small { color: var(--muted); font-size: 11px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.nginx-outline-row.active small { color: var(--accent); opacity: 0.85; }

.nginx-editor-panel { display: flex; flex-direction: column; min-width: 0; min-height: 0; overflow: hidden; }
.nginx-editor-head { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; padding: 8px 12px; border-bottom: 1px solid var(--line); }
.nginx-editor-title { display: flex; align-items: center; gap: 6px; min-width: 0; }
.nginx-editor-title strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; }
.nginx-tag { padding: 1px 6px; border: 1px solid var(--line-strong); border-radius: 4px; background: var(--soft); color: var(--secondary); font-size: 11px; white-space: nowrap; }
.nginx-tag.is-warn { border-color: var(--amber-line); background: var(--amber-soft); color: var(--amber); }
.nginx-tag.is-clean { color: var(--green); border-color: var(--green-line); background: var(--green-soft); }
.nginx-editor-tools { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.nginx-snippet-select { min-height: 28px; padding: 2px 6px; border: 1px solid var(--line-strong); border-radius: 6px; background: var(--surface); color: var(--ink); font-size: 12px; }

.nginx-workflow-bar { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 12px; padding: 7px 12px; border-bottom: 1px solid var(--line); background: var(--surface); }
.nginx-steps { display: flex; align-items: center; gap: 6px; margin: 0; padding: 0; list-style: none; color: var(--muted); font-size: 12px; white-space: nowrap; }
.nginx-steps li { display: inline-flex; align-items: center; gap: 5px; }
.nginx-steps li b { display: inline-grid; place-content: center; width: 18px; height: 18px; border-radius: 50%; background: var(--soft); color: var(--muted); font-size: 11px; }
.nginx-steps li.is-active { color: var(--accent); font-weight: 600; }
.nginx-steps li.is-active b { background: var(--accent-soft); color: var(--accent); }
.nginx-steps li.is-done { color: var(--green); }
.nginx-steps li.is-done b { background: var(--green-soft); color: var(--green); }
.nginx-step-arrow { color: var(--line-strong); }
.nginx-flow-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.nginx-action-divider { width: 1px; height: 20px; margin: 0 2px; background: var(--line-strong); }
.nginx-btn-danger { margin-left: 8px; border: 1px solid var(--danger-line); background: var(--surface); color: var(--danger); }
.nginx-btn-danger:hover:not(:disabled) { background: var(--danger-soft); }
.nginx-gate-hint { flex: 0 0 auto; display: flex; align-items: center; flex-wrap: wrap; gap: 6px; padding: 5px 12px; border-bottom: 1px solid var(--line); background: var(--soft); color: var(--secondary); font-size: 12px; }
.nginx-gate-hint.is-ready { color: var(--green); }
.nginx-other-dirty { color: var(--amber); }

.nginx-breadcrumb { flex: 0 0 auto; display: flex; align-items: center; flex-wrap: wrap; gap: 4px; padding: 5px 12px; border-bottom: 1px solid var(--line); background: var(--surface); color: var(--secondary); font-size: 12px; }
.nginx-crumb-sep { color: var(--muted); }
.nginx-cursor { margin-left: auto; color: var(--muted); font-variant-numeric: tabular-nums; white-space: nowrap; }
.nginx-test-result { flex: 0 0 auto; max-height: 130px; overflow-y: auto; overscroll-behavior: contain; padding: 8px 12px; border-bottom: 1px solid var(--line); font-size: 12px; }
.nginx-test-result.is-passed { background: var(--green-soft); color: var(--green); }
.nginx-test-result.is-warn { background: var(--amber-soft); color: var(--amber); }
.nginx-test-result.is-warn .nginx-test-errors li > span, .nginx-test-result.is-warn .nginx-error-link span { color: var(--ink); }
.nginx-test-result.is-warn .nginx-test-errors code { color: #8a4b08; }
.nginx-test-result.is-failed { background: var(--danger-soft); color: var(--danger); }
.nginx-warn-tip { margin: 5px 0 2px; font-size: 12px; font-weight: 500; }
.nginx-warn-inline { color: var(--amber); font-size: 11px; line-height: 1.4; }
.nginx-unloaded-bar { flex: 0 0 auto; display: flex; align-items: center; gap: 6px; padding: 6px 12px; border-bottom: 1px solid var(--amber-line); background: var(--amber-soft); color: var(--amber); font-size: 12px; }
.nginx-unloaded-bar span { flex: 1; min-width: 0; }
.nginx-unloaded-bar.is-conflict { border-color: var(--accent-line); background: var(--accent-soft); color: var(--accent); }
.nginx-failure-box { flex: 0 0 auto; display: flex; flex-direction: column; max-height: 200px; padding: 8px 12px; border-bottom: 1px solid var(--danger-line); background: var(--danger-soft); color: var(--danger); font-size: 12px; overflow: hidden; gap: 6px; }
.nginx-failure-head { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
.nginx-failure-actions { display: flex; align-items: center; gap: 6px; }
.nginx-failure-output { min-height: 0; max-height: 110px; overflow: auto; margin: 0; padding: 6px 8px; border-radius: 4px; background: var(--surface); color: var(--ink); font-size: 11px; white-space: pre-wrap; }
.nginx-test-head { display: flex; align-items: center; flex-wrap: wrap; gap: 7px; }
.nginx-test-head strong { font-size: 13px; }
.nginx-test-head time { color: inherit; opacity: 0.75; font-size: 11px; }
.nginx-test-head .notice-action { padding: 2px 4px; font-size: 12px; }
.nginx-test-errors { display: grid; gap: 4px; margin: 6px 0 0; padding: 0; list-style: none; }
.nginx-test-errors li { overflow-wrap: anywhere; }
.nginx-error-link { display: inline-flex; align-items: baseline; flex-wrap: wrap; gap: 6px; padding: 0; border: 0; background: none; color: inherit; text-align: left; font-size: 12px; text-decoration: underline; text-decoration-style: dotted; }
.nginx-error-link code { font-weight: 600; }
.nginx-test-output { max-height: 160px; margin: 8px 0 0; padding: 8px; border-radius: 6px; background: var(--surface); color: var(--ink); font-size: 12px; white-space: pre-wrap; overflow: auto; }
.nginx-editor-body { flex: 1 1 auto; min-height: 0; overflow: hidden; }
.nginx-empty { display: grid; place-content: center; gap: 6px; height: 100%; padding: 24px; color: var(--muted); text-align: center; font-size: 13px; }
.nginx-empty strong { color: var(--secondary); font-size: 14px; }
.nginx-editor-foot { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px 10px; padding: 6px 12px; border-top: 1px solid var(--line); color: var(--muted); font-size: 11px; }
.nginx-dirty-hint { color: var(--amber); white-space: nowrap; }

/* 弹窗内部：头部固定、主体内部滚动、底部按钮固定在最下方不消失。 */
.nginx-flex-modal { display: flex; flex-direction: column; flex: 1 1 auto; min-height: 0; overflow: hidden; box-sizing: border-box; padding-bottom: 16px; }
.nginx-modal-head { flex: 0 0 auto; }
.nginx-flex-modal .modal-actions, .nginx-modal-foot { flex: 0 0 auto; margin-top: auto; padding-top: 12px; border-top: 1px solid var(--line); }
.nginx-modal-error { flex: 0 0 auto; margin-top: 8px; }
.nginx-diff-box { flex: 1 1 auto; min-height: 140px; max-height: none; margin-top: 10px; display: flex; overflow: hidden; }

.nginx-history-layout { flex: 1 1 auto; min-height: 0; display: grid; grid-template-columns: 210px minmax(0, 1fr); gap: 12px; margin-top: 12px; }
.nginx-history-list { display: grid; align-content: start; gap: 4px; margin: 0; padding: 0; list-style: none; min-height: 0; overflow-y: auto; overscroll-behavior: contain; }
.nginx-history-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; width: 100%; padding: 7px 9px; border: 1px solid var(--line); border-radius: 6px; background: var(--surface); color: var(--ink); font-size: 12px; text-align: left; }
.nginx-history-row:hover { background: var(--hover); }
.nginx-history-row.selected { border-color: var(--accent-line); background: var(--accent-soft); color: var(--accent); }
.nginx-history-row small { color: var(--muted); }
.nginx-history-time { font-weight: 500; }
.nginx-history-preview { display: flex; flex-direction: column; gap: 8px; min-width: 0; min-height: 0; overflow: hidden; }
.nginx-history-preview-head { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; font-size: 12px; color: var(--secondary); }
.nginx-history-preview-meta { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.nginx-history-current-tag { padding: 2px 6px; border-radius: 4px; background: var(--accent-soft); color: var(--accent); font-size: 11px; }
.nginx-history-diff-tag { padding: 2px 6px; border-radius: 4px; background: var(--tint); color: var(--secondary); font-size: 11px; font-family: var(--mono); }
.nginx-history-tools { display: flex; align-items: center; gap: 3px; }
.nginx-history-tool { padding: 3px 8px; border: 1px solid transparent; border-radius: 4px; background: transparent; color: var(--secondary); font-size: 12px; cursor: pointer; }
.nginx-history-tool:hover:not(:disabled) { background: var(--hover); }
.nginx-history-tool.selected { border-color: var(--accent-line); background: var(--accent-soft); color: var(--accent); }
.nginx-history-tool:disabled { color: var(--muted); cursor: not-allowed; }
.nginx-history-editor { flex: 1 1 auto; min-height: 120px; max-height: none; border: 1px solid var(--line); border-radius: 6px; background: var(--surface); overflow: hidden; }
.nginx-history-diff { flex: 1 1 auto; min-height: 120px; max-height: none; margin-top: 0; }
.nginx-history-diff > .diff-view { border: 0; border-radius: 0; }
.nginx-history-note { flex: 0 0 auto; }
.nginx-history-actions { flex: 0 0 auto; display: flex; justify-content: flex-end; gap: 8px; }

/* 新增站点：紧凑两列表单，宽字段跨两列，避免每行一个输入框把弹窗撑高。 */
.nginx-wizard-form { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-content: start; gap: 10px 14px; flex: 1 1 auto; min-height: 0; margin-top: 12px; overflow-y: auto; overflow-x: hidden; overscroll-behavior: contain; padding: 2px 4px 4px 2px; }
.nginx-wizard-form .span-2 { grid-column: span 2; }
.nginx-wizard-field { display: grid; align-content: start; gap: 4px; min-width: 0; }
.nginx-wizard-field > label { color: var(--secondary); font-size: 12px; font-weight: 500; }
.nginx-wizard-field input:not([type="checkbox"]), .nginx-wizard-field select { width: 100%; min-width: 0; min-height: 32px; box-sizing: border-box; }
.nginx-check { display: flex; align-items: center; gap: 6px; margin: 0; color: var(--secondary); font-size: 12px; font-weight: 400; }
.nginx-check input { width: auto; }
.nginx-wizard-preview { display: grid; gap: 4px; margin-top: 0; }
.nginx-wizard-preview-head { color: var(--secondary); font-size: 12px; font-weight: 500; }
.nginx-wizard-preview pre { max-height: 112px; margin: 0; padding: 8px 10px; border: 1px solid var(--line); border-radius: 6px; background: var(--soft); font-size: 12px; overflow: auto; }

@media (max-width: 1100px) {
  .nginx-steps { display: none; }
}
@media (max-width: 900px) {
  .nginx-page { height: auto; min-height: 0; overflow: visible; }
  .nginx-layout { grid-template-columns: minmax(0, 1fr); height: auto; flex: none; }
  .nginx-side { border-right: 0; border-bottom: 1px solid var(--line); max-height: 380px; }
  .nginx-editor-body { height: 440px; flex: none; }
  .nginx-history-layout { grid-template-columns: minmax(0, 1fr); }
  .nginx-wizard-form { grid-template-columns: minmax(0, 1fr); }
  .nginx-wizard-form .span-2 { grid-column: span 1; }
}
</style>
