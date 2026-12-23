<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import ActivityPage from './ActivityPage.vue'
import LogsPage from './LogsPage.vue'
import TCPMonitorsPage from './TCPMonitorsPage.vue'
import FilesPage from './FilesPage.vue'
import InventoryTransfer from './InventoryTransfer.vue'
import LaunchArgsPanel from './LaunchArgsPanel.vue'
import PanelUpdateDialog from './PanelUpdateDialog.vue'
import UiIcon from './UiIcon.vue'
import Alert from './components/ui/Alert.vue'
import Button from './components/ui/Button.vue'
import Badge from './components/ui/Badge.vue'
import Card from './components/ui/Card.vue'
import Dialog from './components/ui/Dialog.vue'
import DialogContent from './components/ui/DialogContent.vue'
import DialogDescription from './components/ui/DialogDescription.vue'
import DialogFooter from './components/ui/DialogFooter.vue'
import DialogHeader from './components/ui/DialogHeader.vue'
import DialogTitle from './components/ui/DialogTitle.vue'
import Input from './components/ui/Input.vue'
import Label from './components/ui/Label.vue'
import NativeSelect from './components/ui/NativeSelect.vue'
import Table from './components/ui/Table.vue'
import TableBody from './components/ui/TableBody.vue'
import TableCell from './components/ui/TableCell.vue'
import TableHead from './components/ui/TableHead.vue'
import TableHeader from './components/ui/TableHeader.vue'
import TableRow from './components/ui/TableRow.vue'
import { buttonVariants } from './components/ui/buttonVariants'
import { actionLabel, activityJobPath, canDeleteService, canRunAction, formatJobTime, formatStatus, hasAuthenticatedSession, isJobResultUnconfirmed, isTerminalJobState, jobStateLabel, logsPathForServices, serviceRegistrationPayload } from './domain.js'

const authenticated = ref(false)
const checkingSession = ref(true)
const password = ref('')
const showPassword = ref(false)
const loginBusy = ref(false)
const loginError = ref('')
const groups = ref([])
const loadingGroups = ref(false)
const pageError = ref('')
const pageNotice = ref('')
const lastUpdated = ref(null)
const pendingAction = ref(null)
const submittingAction = ref(false)
const formDialog = ref(null)
const formBusy = ref(false)
const formError = ref('')
const serviceDraft = ref({ id: '', name: '', groupId: '', appDir: '', log: '', rotationMarker: '', port: '' })
const groupDraft = ref({ id: '', name: '', startMode: 'sequential', services: [] })
const jobs = ref([])
const jobsLoading = ref(false)
const jobsError = ref('')
let jobSession = new AbortController()
let jobsRefreshPending = false
let jobChannel
const monitoredJobs = new Set()
const activeLaunchService = ref(null)
const updateOpen = ref(false)
const logoutBusy = ref(false)
const groupFilter = ref('')
const statusFilter = ref('all')
const query = ref('')
const routePath = ref(window.location?.pathname ?? '/')
const routeSearch = ref(window.location?.search ?? '')
const fileDirty = ref(false)
const fileUploading = ref(false)
const settingsDirty = ref(false)
const settingsSaving = ref(false)
let lastRouteURL = routePath.value + routeSearch.value
const selectedJobId = computed(() => new URLSearchParams(routeSearch.value).get('job') ?? '')
const currentPage = computed(() => {
  if (routePath.value === '/logs') return 'logs'
  if (routePath.value === '/tcp-monitors') return 'tcp-monitors'
  if (routePath.value === '/activity') return 'activity'
  if (/^\/apps\/[^/]+\/files$/.test(routePath.value)) return 'files'
  if (/^\/apps\/[^/]+\/settings$/.test(routePath.value)) return 'settings'
  return 'apps'
})
const pageTitle = computed(() => ({
  apps: '应用管理', logs: '日志中心', 'tcp-monitors': '中间件监测', activity: '操作记录', files: '项目文件', settings: '启动配置',
})[currentPage.value])
const appsHeaderTitle = computed(() => currentPage.value === 'apps' && selectedGroup.value ? selectedGroup.value.name : '全部应用')
const runningCount = computed(() => services.value.filter(service => serviceState(service) === 'running').length)
const appsHeaderSummary = computed(() => {
  if (currentPage.value !== 'apps') return ''
  if (selectedGroup.value) {
    const list = selectedGroup.value.services ?? []
    const running = list.filter(service => serviceState(service) === 'running').length
    return `${list.length} 个应用 · ${startModeLabel(selectedGroup.value.startMode)} · ${running} 个运行中`
  }
  if (!groups.value.length) return '创建业务组并登记应用后，可在这里查看状态和执行操作。'
  return `${groups.value.length} 个业务组 · ${services.value.length} 个应用 · ${runningCount.value} 个运行中`
})
const overviewStats = computed(() => {
  const list = scopedServices.value
  const count = state => list.filter(service => serviceState(service) === state).length
  return [
    { id: 'attention', label: '需要关注', sub: '未就绪或状态未知', value: list.filter(serviceNeedsAttention).length, tone: 'is-danger' },
    { id: 'running', label: '运行中', sub: '可执行停止或重启', value: count('running'), tone: 'is-running' },
    { id: 'stopped', label: '已停止', sub: '可执行启动', value: count('stopped'), tone: '' },
  ]
})
const fileService = computed(() => { const match = /^\/apps\/([^/]+)\/(?:files|settings)$/.exec(routePath.value); return match ? services.value.find(service => service.id === decodeURIComponent(match[1])) : null })

let refreshTimer
let isUnmounted = false
let groupRequestId = 0
let lastGroupResult = 0
const MAX_JOB_POLL_FAILURES = 3

const services = computed(() => groups.value.flatMap((group) => group.services ?? []))
const selectedGroup = computed(() => groups.value.find((group) => group.id === groupFilter.value))
const scopedServices = computed(() => selectedGroup.value ? (selectedGroup.value.services ?? []) : services.value)
const activeJobCount = computed(() => jobs.value.filter((job) => !isTerminal(job.status)).length)
const serviceNames = computed(() => new Map(services.value.map((service) => [service.id, service.name])))
const workspaceLinks = [
  { page: 'apps', path: '/', label: '应用管理', icon: 'grid' },
  { page: 'logs', path: '/logs', label: '日志中心', icon: 'terminal' },
  { page: 'tcp-monitors', path: '/tcp-monitors', label: '中间件监测', icon: 'server' },
  { page: 'activity', path: '/activity', label: '操作记录', icon: 'activity' },
]
const serviceActions = [
  { id: 'start', label: '启动', icon: 'play' },
  { id: 'stop', label: '停止', icon: 'stop' },
  { id: 'restart', label: '重启', icon: 'refresh' },
]
const formTitle = computed(() => ({ group: '新增业务组', 'group-settings': '组设置', service: '新增应用' })[formDialog.value])
function matchesStatusFilter(service) {
  if (statusFilter.value === 'all') return true
  if (statusFilter.value === 'attention') return serviceNeedsAttention(service)
  return statusFilter.value === serviceState(service)
}
const visibleGroups = computed(() => {
  const needle = query.value.trim().toLocaleLowerCase()
  const matches = (value) => String(value ?? '').toLocaleLowerCase().includes(needle)
  return (selectedGroup.value ? [selectedGroup.value] : groups.value).flatMap((group) => {
    const groupMatches = matches(group.name) || matches(group.id)
    const items = (group.services ?? []).map((service, index) => ({
      service,
      position: index + 1,
    })).filter(({ service }) =>
      matchesStatusFilter(service) &&
      (groupMatches || matches(service.name) || matches(service.id) || matches(service.appDir)))
      .map(item => ({ ...item, action: primaryServiceAction(item.service) }))
    return items.length || (!group.services?.length && groupMatches && statusFilter.value === 'all')
      ? [{ group, items }]
      : []
  })
})
const visibleServiceCount = computed(() => visibleGroups.value.reduce((count, entry) => count + entry.items.length, 0))

function serviceState(service) {
  return ['running', 'stopped'].includes(service.status) ? service.status : 'unknown'
}

function serviceNeedsAttention(service) {
  return serviceState(service) === 'unknown' || (serviceState(service) === 'running' && service.readiness?.status === 'not_ready')
}

function selectGroup(id) {
  if (currentPage.value !== 'apps' && !navigate('/')) return
  groupFilter.value = id
  statusFilter.value = 'all'
  query.value = ''
}

function canLeavePage() {
  if (settingsSaving.value) return false
  const dirty = fileDirty.value || settingsDirty.value
  if (fileUploading.value) {
    const warning = 'JAR 上传或校验仍在进行，确定离开？若文件已传完，请稍后核对目标文件。'
    return window.confirm(dirty ? warning + ' 当前页面的修改也会丢失。' : warning)
  }
  return !dirty || window.confirm('当前页面有未保存的修改，放弃修改？')
}

function navigate(path) {
  if (!canLeavePage()) return false
  fileDirty.value = false
  settingsDirty.value = false
  window.history?.pushState({}, '', path)
  const [pathname, search = ''] = path.split('?', 2)
  updateRoute(pathname, search ? '?' + search : '')
  return true
}

function updateRoute(pathname, search) {
  routePath.value = pathname
  routeSearch.value = search
  lastRouteURL = pathname + search
  if (pathname === '/activity') void restoreJobs({ revalidate: Boolean(selectedJobId.value) })
}

function onNavigation() {
  if (!canLeavePage()) { window.history.pushState({}, '', lastRouteURL); return }
  fileDirty.value = false
  settingsDirty.value = false
  updateRoute(window.location?.pathname ?? '/', window.location?.search ?? '')
}

function messageFrom(error) {
  return error instanceof Error ? error.message : '操作失败，请稍后重试。'
}

function clearSession() {
  authenticated.value = false
  settingsDirty.value = false
  settingsSaving.value = false
  fileDirty.value = false
  groups.value = []
  fileUploading.value = false
  lastGroupResult = ++groupRequestId
  loadingGroups.value = false
  jobSession.abort()
  jobSession = new AbortController()
  jobs.value = []
  jobsLoading.value = false
  jobsRefreshPending = false
  jobsError.value = ''
  showPassword.value = false
  groupFilter.value = ''
  statusFilter.value = 'all'
  query.value = ''
  pendingAction.value = null
  formDialog.value = null
  activeLaunchService.value = null
  updateOpen.value = false
  window.clearInterval(refreshTimer)
}

async function request(path, options = {}) {
  const session = jobSession
  const response = await fetch(path, {
    credentials: 'same-origin',
    ...options,
    headers: {
      ...(options.body ? { 'Content-Type': 'application/json' } : {}),
      ...options.headers,
    },
  })

  if (response.status === 401) {
    if (path === '/api/login') throw new Error('密码不正确，请重试。')
    if (session === jobSession) clearSession()
    throw new Error('登录状态已失效，请重新登录。')
  }

  const contentType = response.headers.get('content-type') ?? ''
  const body = contentType.includes('application/json') ? await response.json() : null
  if (!response.ok) throw Object.assign(new Error(body?.error || body?.message || `请求失败（${response.status}）。`), { status: response.status })
  return body
}

async function refreshGroups({ quiet = false } = {}) {
  if (!authenticated.value) return
  const requestId = ++groupRequestId
  if (!quiet) loadingGroups.value = true
  try {
    const data = await request('/api/groups')
    if (requestId < lastGroupResult) return
    lastGroupResult = requestId
    groups.value = Array.isArray(data?.groups) ? data.groups : []
    if (groupFilter.value && !selectedGroup.value) selectGroup('')
    lastUpdated.value = new Date()
    pageError.value = ''
  } catch (error) {
    if (requestId >= lastGroupResult) {
      lastGroupResult = requestId
      pageError.value = messageFrom(error)
    }
  } finally {
    if (!quiet) loadingGroups.value = false
  }
}

function scheduleRefresh() {
  window.clearInterval(refreshTimer)
  if (authenticated.value) {
    refreshTimer = window.setInterval(() => {
      if (document.hidden || !authenticated.value) return
      void refreshGroups({ quiet: true })
      if (currentPage.value === 'activity') void restoreJobs()
    }, 15000)
  }
}

function onVisibilityChange() {
  if (document.hidden || !authenticated.value) return
  void refreshGroups({ quiet: true })
  void restoreJobs({ revalidate: true })
}

function onWindowFocus() {
  if (!document.hidden) void restoreJobs({ revalidate: true })
}

function onJobHistoryChanged() {
  jobChannel?.postMessage('changed')
  void restoreJobs({ revalidate: true })
}

function refreshWorkspace() {
  if (currentPage.value === 'activity') void restoreJobs()
  else void refreshGroups()
}

async function checkSession() {
  checkingSession.value = true
  try {
    const session = await request('/api/session')
    authenticated.value = hasAuthenticatedSession(session)
    if (authenticated.value) { await refreshGroups(); await restoreJobs() }
  } catch {
    authenticated.value = false
  } finally {
    checkingSession.value = false
    scheduleRefresh()
  }
}

async function signIn() {
  loginBusy.value = true
  loginError.value = ''
  try {
    await request('/api/login', {
      method: 'POST',
      body: JSON.stringify({ password: password.value }),
    })
    password.value = ''
    showPassword.value = false
    authenticated.value = true
    await refreshGroups()
    await restoreJobs()
    scheduleRefresh()
  } catch (error) {
    loginError.value = messageFrom(error)
  } finally {
    loginBusy.value = false
  }
}

async function signOut() {
  if (!canLeavePage()) return
  logoutBusy.value = true
  try {
    await request('/api/logout', { method: 'POST' })
  } catch (error) {
    pageError.value = messageFrom(error)
  } finally {
    clearSession()
    logoutBusy.value = false
  }
}

function askForAction(action, target) {
  pendingAction.value = { action, ...target }
}

function askForJarRestore(service, jar) {
  askForAction('restore-jar', { scope: 'service', service, jar })
}

function formatTime(dateString) {
  if (!dateString) return '刚刚'
  const date = new Date(dateString)
  if (Number.isNaN(date.valueOf())) return String(dateString)
  return new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit' }).format(date)
}

function isTerminal(status) {
  return isTerminalJobState(status)
}

async function restoreJobs({ revalidate = false } = {}) {
  if (!authenticated.value || isUnmounted) return
  if (jobsLoading.value) {
    jobsRefreshPending ||= revalidate
    return
  }
  jobsLoading.value = true
  const { signal } = jobSession
  const knownIds = new Set(jobs.value.map(job => job.id))
  try {
    const result = await request('/api/jobs', { signal })
    if (signal.aborted) return
    const previous = new Map(jobs.value.map(job => [job.id, job]))
    const serverIds = new Set()
    const serverJobs = (result.jobs ?? []).map(snapshot => {
      serverIds.add(snapshot.id)
      const job = previous.get(snapshot.id) ?? reactive({ localId: snapshot.id })
      // The detail poll owns progress while it has a request in flight.
      // A list response captured earlier must not undo a completed detail poll.
      if (!monitoredJobs.has(job) && !(job.finishedAt && !snapshot.finishedAt && !isTerminal(snapshot.status))) {
        updateJob(job, snapshot)
      }
      return job
    })
    const localJobs = jobs.value.filter(job => !job.id || (!serverIds.has(job.id) && !knownIds.has(job.id)))
    jobs.value = [...localJobs, ...serverJobs].sort((a, b) => (Date.parse(b.createdAt) || 0) - (Date.parse(a.createdAt) || 0))
    truncateJobs()
    jobsError.value = ''
    for (const job of jobs.value) if (!isTerminal(job.status)) void monitorJob(job)
  } catch (error) {
    if (!signal.aborted) jobsError.value = messageFrom(error)
  } finally {
    if (!signal.aborted) {
      jobsLoading.value = false
      if (jobsRefreshPending) {
        jobsRefreshPending = false
        void restoreJobs()
      }
    }
  }
}

function updateJob(job, snapshot) {
  const steps = Array.isArray(snapshot.steps) ? snapshot.steps : []
  const targetIds = [...new Set(steps.map(step => step.serviceId).filter(Boolean))]
  const actions = new Set(steps.map(step => step.action))
  const action = actions.has('restore-jar') ? 'restore-jar'
    : actions.has('start') && actions.has('stop') ? 'restart' : (steps[0]?.action ?? '')
  const targetName = targetIds.length === 1
    ? (serviceNames.value.get(targetIds[0]) ?? targetIds[0])
    : `整组操作（${targetIds.length} 个应用）`
  Object.assign(job, {
    id: snapshot.id ?? job.id,
    status: snapshot.status ?? 'unknown',
    steps,
    error: snapshot.error ?? '',
    warning: snapshot.warning ?? '',
    resultUnconfirmed: snapshot.resultUnconfirmed === true,
    createdAt: snapshot.createdAt ?? job.createdAt,
    startedAt: snapshot.startedAt,
    finishedAt: snapshot.finishedAt,
    targetIds: targetIds.length ? targetIds : (job.targetIds ?? []),
    action: snapshot.action || job.action || action,
    targetName: snapshot.targetName || job.targetName || targetName,
  })
}

function latestServiceJob(id) {
  return jobs.value.find(job => job.id && jobTargets(job).includes(id))
}

function serviceJarChangeKey(id) {
  return jobs.value.find(job => job.id && job.finishedAt && jobTargets(job).includes(id))?.id ?? ''
}

function rowBlockedReason(service) {
  if (isBusy(service.id)) return '应用正在执行任务'
  if (serviceState(service) === 'unknown') return service.statusReason || '状态未知，请刷新并检查应用'
  return ''
}

const readinessLabels = { ready: '已就绪', not_ready: '未就绪', unknown: '就绪待确认' }

function actionDisabledReason(service, action) {
  const blocked = rowBlockedReason(service)
  if (blocked) return blocked
  return action === 'start' ? '应用已运行' : '应用未运行'
}

function canRunServiceAction(service, action) {
  return canRunAction(serviceState(service), action, isBusy(service.id))
}

function primaryServiceAction(service) {
  return serviceActions.find(action => action.id !== 'restart' && canRunServiceAction(service, action.id))
}

function rowBlockedReasonId(service) {
  return rowBlockedReason(service) ? `app-blocked-${encodeURIComponent(service.id)}` : null
}

function jobTargets(job) {
  if (!job.targetIds?.length) return []
  return job.targetIds
}

function isBusy(serviceId) {
  return jobs.value.some((job) => !isTerminal(job.status) && jobTargets(job).includes(serviceId))
}

function groupIsBusy(group) {
  return (group.services ?? []).some((service) => isBusy(service.id))
}

function startModeLabel(mode) {
  return mode === 'parallel' ? '同时启动' : '顺序启动'
}

function groupRunningCount(group) {
  return (group.services ?? []).filter(service => serviceState(service) === 'running').length
}

function groupActionDescription({ action, group }) {
  const count = group.services?.length ?? 0
  if (action === 'stop') return `包含 ${count} 个应用，将按组内顺序倒序停止。`
  const start = group.startMode === 'parallel' ? '同时启动所有应用' : '按组内顺序逐个启动'
  return `包含 ${count} 个应用，将${action === 'restart' ? '倒序停止全部应用，再' : ''}${start}。`
}

function truncateJobs() {
  let finished = 0
  let localFailures = 0
  jobs.value = jobs.value.filter(job => {
    if (!isTerminal(job.status)) return true
    if (!job.id) return ++localFailures <= 1
    return job.status === 'monitor_error' || ++finished <= 50
  })
}

async function confirmAction() {
  const action = pendingAction.value
  if (!action || submittingAction.value) return

  submittingAction.value = true
  const switching = action.action === 'use-builtin'
  if (action.action === 'delete' || switching) {
    const endpoint = action.scope === 'group'
      ? `/api/groups/${encodeURIComponent(action.group.id)}`
      : `/api/services/${encodeURIComponent(action.service.id)}`
    try {
      await request(switching ? `${endpoint}/use-builtin` : endpoint, { method: switching ? 'POST' : 'DELETE' })
      pendingAction.value = null
      pageNotice.value = switching ? '应用已切换为内置管理。' : action.scope === 'group' ? '业务组登记已删除。' : '应用登记已删除。'
      await refreshGroups()
    } catch (error) {
      action.error = messageFrom(error)
    } finally {
      submittingAction.value = false
    }
    return
  }

  let keepOpen = false
  try {
    const job = await runAction(action)
    if (!job.id) {
      action.error = job.error
      keepOpen = true
    } else if (!fileDirty.value && !settingsDirty.value) {
      if (action.action === 'start' || action.action === 'restart') {
        const targets = action.scope === 'group' ? (action.group.services ?? []) : [action.service]
        navigate(logsPathForServices(targets.map(service => service.id)))
      } else if (action.action === 'restore-jar') {
        navigate(activityJobPath(job.id))
      }
    }
  } finally {
    submittingAction.value = false
    if (!keepOpen) pendingAction.value = null
  }
}

async function restartUploadedJar(service, jar) {
  if (isBusy(service.id)) throw new Error('应用正在执行任务，请稍后重启。')
  const job = await runAction({ action: 'restart', scope: 'service', service, jar })
  if (!job.id) throw new Error(job.error)
  if (!fileDirty.value) navigate(activityJobPath(job.id))
}

async function runAction(action) {
  const targetIds = action.scope === 'group'
    ? (action.group.services ?? []).map((service) => service.id)
    : [action.service.id]
  const localJob = reactive({
    localId: `local-${Date.now()}`,
    action: action.action,
    targetName: action.scope === 'group' ? action.group.name : action.service.name,
    targetIds,
    scope: action.scope,
    createdAt: new Date().toISOString(),
    status: 'submitting',
    steps: [],
  })
  jobs.value.unshift(localJob)
  truncateJobs()
  const { signal } = jobSession

  try {
    const restoring = action.action === 'restore-jar'
    const target = action.scope === 'group'
      ? `/api/groups/${encodeURIComponent(action.group.id)}`
      : `/api/services/${encodeURIComponent(action.service.id)}`
    const endpoint = target + (restoring ? '/jar/restore' : '/actions')
    const body = restoring
      ? { path: action.jar.path, sha256: action.jar.backup.sha256 }
      : { action: action.action, jar: action.jar }
    const result = await request(endpoint, {
      method: 'POST',
      body: JSON.stringify(body),
      signal,
    })
    if (signal.aborted) throw new Error('登录状态已失效。')
    localJob.id = result?.jobId
    if (localJob.id) jobChannel?.postMessage('changed')
    const existing = localJob.id && jobs.value.find(job => job.id === localJob.id && job !== localJob)
    if (existing) {
      jobs.value = jobs.value.filter(job => job !== localJob)
      return existing
    }
    localJob.status = 'queued'
    localJob.error = result?.jobId ? '' : '服务端未返回任务编号。'
    if (!localJob.id) localJob.status = 'monitor_error'
    else void monitorJob(localJob)
  } catch (error) {
    localJob.status = 'failed'
    localJob.error = messageFrom(error)
  }
  return localJob
}

async function monitorJob(localJob) {
  if (monitoredJobs.has(localJob) || document.hidden) return
  monitoredJobs.add(localJob)
  const { signal } = jobSession
  try {
    let consecutiveFailures = 0
    while (!signal.aborted && authenticated.value && !document.hidden && localJob.id && !isTerminal(localJob.status)) {
      try {
        const snapshot = await request(`/api/jobs/${encodeURIComponent(localJob.id)}`, { signal })
        if (signal.aborted) return
        consecutiveFailures = 0
        updateJob(localJob, snapshot ?? {})
        if (isTerminal(localJob.status)) {
          truncateJobs()
          await refreshGroups({ quiet: true })
          break
        }
      } catch (error) {
        if (signal.aborted) return
        if (++consecutiveFailures >= MAX_JOB_POLL_FAILURES) {
          localJob.status = 'monitor_error'
          localJob.error = messageFrom(error)
          await refreshGroups({ quiet: true })
          break
        }
      }
      await new Promise((resolve) => window.setTimeout(resolve, 900))
    }
  } finally {
    monitoredJobs.delete(localJob)
  }
}

function openServiceLogs(service) {
  navigate('/logs?app=' + encodeURIComponent(service.id))
}

function openServiceFiles(service) {
  navigate('/apps/' + encodeURIComponent(service.id) + '/files')
}

function openLaunchSettings(service) {
  if (window.history) navigate('/apps/' + encodeURIComponent(service.id) + '/settings')
  else activeLaunchService.value = service
}

function closeLaunchSettings() {
  if (settingsSaving.value) return
  if (settingsDirty.value && !window.confirm('当前页面有未保存的修改，放弃修改？')) return
  settingsDirty.value = false
  activeLaunchService.value = null
}

function launchSettingsSaved() {
  settingsDirty.value = false
  activeLaunchService.value = null
  navigate('/')
  pageNotice.value = '启动参数已保存，下次启动或重启时生效。'
}

function canRemoveService(service) {
  return canDeleteService(service, isBusy(service.id))
}

async function inventoryImported(result) {
  await refreshGroups()
  pageNotice.value = `导入完成，新增 ${result.addedGroups} 个业务组、${result.addedServices} 个应用，跳过 ${result.skippedServices} 个相同应用${result.conflicts?.length ? `、${result.conflicts.length} 个冲突项` : ''}。`
}

function openCreateGroup() {
  formError.value = ''
  groupDraft.value = { id: '', name: '', startMode: 'sequential', services: [] }
  formDialog.value = 'group'
}

function openGroupSettings(group) {
  formError.value = ''
  groupDraft.value = { ...group, startMode: group.startMode ?? 'sequential', services: [...(group.services ?? [])] }
  formDialog.value = 'group-settings'
}

function moveGroupService(index, direction) {
  const order = groupDraft.value.services
  const target = index + direction
  if (formBusy.value || target < 0 || target >= order.length) return
  const [service] = order.splice(index, 1)
  order.splice(target, 0, service)
}

function openCreateService(groupId = selectedGroup.value?.id ?? groups.value[0]?.id ?? '') {
  formError.value = ''
  serviceDraft.value = {
    id: '',
    name: '',
    groupId,
    appDir: '',
    log: '',
    rotationMarker: '',
    port: '',
  }
  formDialog.value = 'service'
}

async function submitForm() {
  if (!formDialog.value || formBusy.value) return
  const kind = formDialog.value
  formBusy.value = true
  formError.value = ''
  const draft = groupDraft.value
  let endpoint = '/api/services'
  let method = 'POST'
  let body
  let notice
  if (kind === 'group-settings') {
    endpoint = `/api/groups/${encodeURIComponent(draft.id)}/settings`
    method = 'PUT'
    body = { startMode: draft.startMode, serviceIds: draft.services.map(service => service.id) }
    notice = '组设置已保存。'
  } else if (kind === 'group') {
    endpoint = '/api/groups'
    body = { id: draft.id.trim(), name: draft.name.trim(), startMode: draft.startMode }
    notice = '业务组已添加。'
  } else {
    body = serviceRegistrationPayload(serviceDraft.value)
    notice = '应用已添加。'
  }

  try {
    await request(endpoint, { method, body: JSON.stringify(body) })
    await refreshGroups()
    formDialog.value = null
    pageNotice.value = notice
  } catch (error) {
    formError.value = messageFrom(error)
  } finally {
    formBusy.value = false
  }
}

function askDeleteService(service) {
  askForAction('delete', { scope: 'service', service })
}

function askDeleteGroup(group) {
  askForAction('delete', { scope: 'group', group })
}

onMounted(() => {
  window.addEventListener?.('popstate', onNavigation)
  window.addEventListener?.('focus', onWindowFocus)
  document.addEventListener('visibilitychange', onVisibilityChange)
  if (typeof BroadcastChannel === 'function') {
    jobChannel = new BroadcastChannel('jarops-operation-history')
    jobChannel.onmessage = () => {
      if (!document.hidden) void restoreJobs({ revalidate: true })
    }
  }
  void checkSession()
})

onBeforeUnmount(() => {
  window.removeEventListener?.('popstate', onNavigation)
  window.removeEventListener?.('focus', onWindowFocus)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  isUnmounted = true
  jobSession.abort()
  jobChannel?.close()
  window.clearInterval(refreshTimer)
})
</script>

<template>
  <div class="app-shell">
    <div v-if="checkingSession" class="loading-screen" role="status">
      <span class="brand-mark"><UiIcon name="logo" :size="24" /></span>
      <span>正在连接控制台…</span>
    </div>

    <main v-else-if="!authenticated" class="login-screen">
      <section class="login-main" aria-labelledby="login-title">
        <div class="login-topbar">
          <div class="brand">
            <span class="brand-mark"><UiIcon name="logo" :size="22" /></span>
            <div><strong>JAR Ops</strong><span>运维控制台</span></div>
          </div>
        </div>
        <div class="login-content">
          <div class="login-symbol"><UiIcon name="lock" :size="23" /></div>
          <h1 id="login-title">管理员登录</h1>
          <p>输入管理员密码进入运维控制台。</p>
          <form class="login-form" @submit.prevent="signIn">
            <label for="admin-password">管理员密码</label>
            <div class="password-field">
              <input id="admin-password" v-model="password" :type="showPassword ? 'text' : 'password'"
                autocomplete="current-password" placeholder="输入密码" required autofocus />
              <button class="icon-button" type="button" :aria-label="showPassword ? '隐藏密码' : '显示密码'"
                @click="showPassword = !showPassword"><UiIcon :name="showPassword ? 'eye-off' : 'eye'" /></button>
            </div>
            <p v-if="loginError" class="form-error" role="alert">{{ loginError }}</p>
            <button class="button button-primary login-submit" type="submit" :disabled="loginBusy || !password">
              {{ loginBusy ? '正在登录…' : '登录' }} <UiIcon name="arrow" :size="17" />
            </button>
          </form>
          <ul class="login-features">
            <li><UiIcon name="check" :size="14" />应用状态总览与整组启停</li>
            <li><UiIcon name="check" :size="14" />实时日志与异常检索</li>
            <li><UiIcon name="check" :size="14" />JAR 上传、备份恢复与启动参数配置</li>
          </ul>
        </div>
      </section>
      <aside class="login-visual" aria-hidden="true">
        <svg viewBox="0 0 460 330" class="login-diagram" fill="none">
          <path d="M40 50H420M40 280H420M94 25V305M366 25V305" stroke="var(--diagram-blue)" stroke-opacity=".13"/>
          <circle cx="230" cy="165" r="126" stroke="var(--diagram-blue)" stroke-opacity=".28" stroke-dasharray="5 8"/>
          <circle cx="230" cy="165" r="89" stroke="var(--diagram-blue)" stroke-opacity=".25"/>
          <path d="M230 59v52m-54 54h-53m161 0h53m-107 53v51" stroke="var(--diagram-blue)" stroke-width="1.5"/>
          <rect x="177" y="112" width="106" height="106" rx="25" fill="#1677ff"/>
          <path d="m230 137 27 15.5-27 15.5-27-15.5 27-15.5Zm-27 28.5 27 15.5 27-15.5m-54 12.5 27 15.5 27-15.5" stroke="#fff" stroke-width="3.5" stroke-linecap="round" stroke-linejoin="round"/>
          <g fill="#173352" stroke="var(--diagram-blue)" stroke-opacity=".55">
            <rect x="201" y="30" width="58" height="58" rx="15"/><rect x="65" y="136" width="58" height="58" rx="15"/>
            <rect x="337" y="136" width="58" height="58" rx="15"/><rect x="201" y="242" width="58" height="58" rx="15"/>
          </g>
          <path d="M218 51h24v16h-24zm4 5h1m-1 6h1M80 165h6l4-8 6 16 5-8h7m247-7h22v15h-22zm4 4 4 3-4 4m7-2h6m-150 98 7 4 7-4-7-4-7 4Zm0 5 7 4 7-4m-14 5 7 4 7-4" stroke="var(--diagram-highlight)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>
          <g fill="var(--diagram-highlight)">
            <circle cx="230" cy="101" r="3"/><circle cx="320" cy="165" r="3"/>
            <circle cx="140" cy="165" r="3"/><circle cx="230" cy="229" r="3"/>
          </g>
        </svg>
        <div class="login-visual-caption"><span></span>应用状态、启停与日志</div>
      </aside>
    </main>

    <div v-else class="workspace">
      <aside class="sidebar" aria-label="控制台导航">
        <button type="button" class="brand sidebar-brand" @click="selectGroup('')">
          <span class="brand-mark"><UiIcon name="logo" :size="22" /></span>
          <div><strong>JAR Ops</strong><span>运维控制台</span></div>
        </button>
        <nav class="workspace-nav" aria-label="工作区">
          <a v-for="link in workspaceLinks" :key="link.page" :href="link.path" class="nav-item"
            :aria-current="currentPage === link.page ? 'page' : undefined"
            @click.exact.prevent="link.page === 'apps' ? selectGroup('') : lastRouteURL !== link.path && navigate(link.path)">
            <UiIcon :name="link.icon" :size="17" /><span>{{ link.label }}</span>
            <template v-if="link.page === 'activity' && activeJobCount">
              <span class="nav-count active-count" aria-hidden="true">{{ activeJobCount }}</span>
              <span class="sr-only">{{ activeJobCount }} 个进行中的任务</span>
            </template>
          </a>
        </nav>
        <nav class="groups-nav" aria-label="业务组">
          <div class="nav-heading">
            <span class="nav-label">业务组</span>
            <button class="nav-add" type="button" aria-label="新增业务组" title="新增业务组" @click="openCreateGroup">
              <UiIcon name="plus" :size="16" />
            </button>
          </div>
          <button v-for="group in groups" :key="group.id" type="button" class="nav-item nav-group"
            :aria-pressed="currentPage === 'apps' && groupFilter === group.id" @click="selectGroup(group.id)">
            <UiIcon name="folder" :size="17" /><span>{{ group.name }}</span><span class="nav-count">{{ group.services?.length ?? 0 }}</span>
          </button>
          <p v-if="!groups.length" class="nav-empty">暂无业务组</p>
        </nav>
        <div class="sidebar-account">
          <span class="account-avatar" aria-hidden="true">管</span>
          <span class="account-name">管理员</span>
          <button class="nav-signout" type="button" aria-label="面板更新" title="面板更新" @click="updateOpen = true">
            <UiIcon name="upload" :size="18" />
          </button>
          <button class="nav-signout" type="button" :disabled="logoutBusy" aria-label="退出登录" title="退出登录" @click="signOut">
            <UiIcon name="logout" :size="18" />
          </button>
        </div>
      </aside>

      <div class="workspace-body">
        <header class="workspace-topbar">
          <div class="breadcrumb">
            <template v-if="currentPage === 'apps'">
              <span>工作区</span>
              <UiIcon name="chevron" :size="13" />
              <span class="breadcrumb-context">应用管理</span>
            </template>
            <template v-else>
              <template v-if="currentPage === 'files' || currentPage === 'settings'">
                <a href="/" :aria-disabled="settingsSaving || undefined" @click.exact.prevent="navigate('/')">应用管理</a>
                <template v-if="fileService">
                  <UiIcon name="chevron" :size="13" /><span class="breadcrumb-context" :title="fileService.name">{{ fileService.name }}</span>
                </template>
              </template>
              <span v-else>工作区</span>
              <UiIcon name="chevron" :size="13" />
              <h1 id="workspace-title" :title="pageTitle">{{ pageTitle }}</h1>
            </template>
          </div>
          <div class="sync-controls">
            <template v-if="currentPage !== 'tcp-monitors'">
            <span v-if="currentPage !== 'activity'" class="sync-label" :class="{ 'sync-error': pageError, 'sync-pending': !lastUpdated }">
              <i></i>{{ pageError ? '同步失败' : lastUpdated ? '同步于 ' + formatTime(lastUpdated) : '等待同步' }}
            </span>
            <Button variant="ghost" size="icon" class="shrink-0" :disabled="currentPage === 'activity' ? jobsLoading : loadingGroups"
              :aria-label="currentPage === 'activity' ? '刷新操作记录' : '刷新应用状态'"
              :title="currentPage === 'activity' ? '刷新操作记录' : '刷新应用状态'" @click="refreshWorkspace"><UiIcon name="refresh" :size="18" /></Button>
            </template>
            <div id="workspace-actions" class="workspace-actions"></div>
          </div>
        </header>

        <main v-if="currentPage === 'apps'" class="workspace-main apps-main" aria-labelledby="workspace-title">
          <div class="apps-page-head">
            <div class="min-w-0">
              <h1 id="workspace-title" class="text-xl font-semibold tracking-tight text-foreground">{{ appsHeaderTitle }}</h1>
              <p class="mt-1 text-sm text-muted-foreground">{{ appsHeaderSummary }}</p>
            </div>
            <div class="flex flex-wrap items-center gap-2">
              <InventoryTransfer :request="request" :groups="groups" @imported="inventoryImported" />
              <Button class="new-group-action" variant="outline" @click="openCreateGroup">新增业务组</Button>
              <Button :disabled="!groups.length" :title="groups.length ? '' : '请先新增业务组'" @click="openCreateService()">
                <UiIcon name="plus" :size="16" />新增应用
              </Button>
            </div>
          </div>

          <Alert v-if="pageError" variant="destructive" class="mb-4">
            <UiIcon name="info" :size="17" class="mt-0.5" />
            <div class="flex min-w-0 flex-1 items-start justify-between gap-3">
              <span class="min-w-0 break-words">{{ pageError }}</span>
              <Button variant="link" size="sm" class="h-auto shrink-0 p-0 text-current" @click="refreshGroups()">重试</Button>
            </div>
          </Alert>
          <Alert v-if="pageNotice" variant="success" role="status" class="mb-4">
            <UiIcon name="check" :size="17" class="mt-0.5" />
            <div class="flex min-w-0 flex-1 items-start justify-between gap-3">
              <span class="min-w-0 break-words">{{ pageNotice }}</span>
              <Button variant="ghost" size="icon-sm" class="shrink-0 text-current" aria-label="关闭提示" @click="pageNotice = ''"><UiIcon name="close" :size="15" /></Button>
            </div>
          </Alert>

          <section v-if="groups.length" class="overview-strip" aria-label="应用状态概览">
            <div class="overview-intro">
              <strong>状态概览</strong>
              <small>{{ selectedGroup ? selectedGroup.name : groups.length + ' 个业务组' }} · {{ scopedServices.length }} 个应用</small>
            </div>
            <button v-for="item in overviewStats" :key="item.id" type="button" class="overview-item"
              :class="[item.tone, { 'has-zero': item.value === 0 }]" :aria-pressed="statusFilter === item.id"
              @click="statusFilter = statusFilter === item.id ? 'all' : item.id">
              <span class="overview-num">{{ item.value }}</span>
              <span class="overview-text"><span class="overview-label">{{ item.label }}</span><span class="overview-sub">{{ item.sub }}</span></span>
            </button>
          </section>

          <section aria-labelledby="inventory-title">
            <Card class="inventory gap-0 overflow-hidden py-0">
              <h2 id="inventory-title" class="sr-only">应用列表</h2>
              <div class="inventory-toolbar">
                <span class="toolbar-title">应用列表</span>
                <div class="inventory-filters">
                  <Button v-if="query || statusFilter !== 'all'" variant="ghost" size="sm" @click="query = ''; statusFilter = 'all'">清除筛选</Button>
                  <label class="search-field">
                    <UiIcon name="search" :size="17" /><span class="sr-only">搜索应用</span>
                    <Input v-model="query" type="search" placeholder="搜索名称、ID 或路径" class="pl-9" />
                  </label>
                  <label class="group-filter">
                    <span class="sr-only">筛选业务组</span>
                    <NativeSelect :model-value="groupFilter" class="min-w-32" @update:model-value="selectGroup($event)">
                      <option value="">全部业务组</option>
                      <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option>
                    </NativeSelect>
                  </label>
                </div>
              </div>

              <div v-if="loadingGroups && !groups.length" role="status"
                class="flex min-h-56 flex-col items-center justify-center gap-3 border-t border-solid border-border px-4 py-10 text-sm text-muted-foreground">
                <span class="spinner"></span><p>正在加载应用…</p>
              </div>
              <div v-else-if="!groups.length"
                class="flex min-h-56 flex-col items-center justify-center gap-3 border-t border-solid border-border px-4 py-10 text-center">
                <div class="flex size-11 items-center justify-center rounded-full border border-dashed border-border bg-muted text-muted-foreground">
                  <UiIcon name="folder" :size="22" />
                </div>
                <div>
                  <h3 class="text-base font-semibold text-foreground">{{ pageError ? '无法加载业务组' : '还没有业务组' }}</h3>
                  <p class="mt-1 text-sm text-muted-foreground">{{ pageError ? '刷新后重试。' : '创建一个业务组，即可登记和管理应用。' }}</p>
                </div>
                <Button v-if="!pageError" class="mt-1" @click="openCreateGroup">
                  <UiIcon name="plus" :size="17" /> 新增业务组
                </Button>
              </div>
              <div v-else-if="!visibleGroups.length"
                class="flex min-h-56 flex-col items-center justify-center gap-3 border-t border-solid border-border px-4 py-10 text-center">
                <div class="flex size-11 items-center justify-center rounded-full border border-dashed border-border bg-muted text-muted-foreground">
                  <UiIcon name="search" :size="21" />
                </div>
                <div>
                  <h3 class="text-base font-semibold text-foreground">没有符合条件的应用</h3>
                  <p class="mt-1 text-sm text-muted-foreground">试试更换搜索词或状态筛选。</p>
                </div>
                <Button variant="outline" @click="query = ''; statusFilter = 'all'">清除筛选</Button>
              </div>
              <Table v-else class="application-table">
                <colgroup><col class="column-app" /><col class="column-status" /><col /></colgroup>
                <TableHeader>
                  <TableRow>
                    <TableHead scope="col">应用</TableHead>
                    <TableHead scope="col">运行状态</TableHead>
                    <TableHead scope="col">操作</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody v-for="{ group, items } in visibleGroups" :key="group.id">
                  <TableRow class="group-row">
                    <TableHead colspan="3" scope="rowgroup">
                      <div class="group-bar">
                        <div class="group-name"><UiIcon name="folder" :size="18" /><strong :title="group.name">{{ group.name }}</strong>
                          <span>{{ items.length === group.services?.length ? items.length : items.length + ' / ' + (group.services?.length ?? 0) }} 个应用</span>
                          <span v-if="group.services?.length" class="group-running">运行中 {{ groupRunningCount(group) }}</span>
                          <span class="group-start-mode">{{ startModeLabel(group.startMode) }}</span>
                        </div>
                        <div class="group-actions" role="group" :aria-label="group.name + '的组操作'">
                          <template v-if="group.services?.length">
                            <Button variant="ghost" size="sm" :disabled="groupIsBusy(group) || groupRunningCount(group) === group.services.length"
                              @click="askForAction('start', { scope: 'group', group })"><UiIcon name="play" :size="13" />启动整组</Button>
                            <Button variant="ghost" size="sm" :disabled="groupIsBusy(group) || !groupRunningCount(group)"
                              @click="askForAction('stop', { scope: 'group', group })"><UiIcon name="stop" :size="13" />停止整组</Button>
                            <Button variant="ghost" size="sm" :disabled="groupIsBusy(group) || !groupRunningCount(group)"
                              @click="askForAction('restart', { scope: 'group', group })"><UiIcon name="refresh" :size="13" />整组重启</Button>
                          </template>
                          <Button v-else variant="ghost" size="sm" @click="openCreateService(group.id)"><UiIcon name="plus" :size="13" />添加应用</Button>
                          <Button variant="ghost" size="sm" :disabled="groupIsBusy(group)"
                            @click="openGroupSettings(group)"><UiIcon name="settings" :size="13" />组设置</Button>
                          <Button v-if="!group.services?.length" variant="ghost" size="sm" @click="askDeleteGroup(group)"><UiIcon name="trash" :size="13" />删除空组</Button>
                        </div>
                      </div>
                    </TableHead>
                  </TableRow>
                  <TableRow v-if="!items.length" class="group-empty-row"><TableCell colspan="3">该业务组暂无应用</TableCell></TableRow>
                  <TableRow v-for="{ service, position, action } in items" :key="service.id" class="app-row">
                    <TableHead scope="row" class="app-cell">
                      <div class="app-identity">
                        <span v-if="group.startMode === 'sequential'" class="app-order" :aria-label="'启动顺序 ' + position">{{ position }}</span>
                        <UiIcon v-else class="app-row-icon" name="box" :size="17" />
                        <div><strong :title="service.name">{{ service.name }}</strong><code :title="service.id">{{ service.id }}</code><small v-if="service.managementMode === 'script'">项目脚本</small></div>
                      </div>
                    </TableHead>
                    <TableCell class="state-cell">
                      <div class="app-status-line">
                        <Badge v-if="isBusy(service.id)" class="state-badge state-busy"><span class="spinner"></span>执行中</Badge>
                        <Badge v-else class="state-badge" :class="'state-' + serviceState(service)"><i></i>{{ formatStatus(serviceState(service)) }}</Badge>
                        <small v-if="service.pid" class="pid-label" :title="'进程号 ' + service.pid">PID {{ service.pid }}</small>
                        <small v-if="service.port" class="port-label" :title="'监听端口 ' + service.port">端口 {{ service.port }}</small>
                        <span v-if="service.readiness && serviceState(service) === 'running'" class="app-readiness-inline" :class="'readiness-' + service.readiness.status"
                          :title="service.readiness.reason || (service.readiness.checkedAt ? '检查于 ' + formatTime(service.readiness.checkedAt) : undefined)">
                          {{ readinessLabels[service.readiness.status] || readinessLabels.unknown }}<template v-if="service.readiness.status === 'not_ready' && service.readiness.reason"> · {{ service.readiness.reason }}</template>
                        </span>
                      </div>
                      <small v-if="rowBlockedReason(service)" :id="rowBlockedReasonId(service)" class="field-hint app-blocked-reason">{{ rowBlockedReason(service) }}</small>
                      <a v-if="latestServiceJob(service.id)" class="app-job-link" :href="activityJobPath(latestServiceJob(service.id).id)"
                        @click.exact.prevent="navigate(activityJobPath(latestServiceJob(service.id).id))">
                        最近操作 · {{ jobStateLabel(latestServiceJob(service.id).status, isJobResultUnconfirmed(latestServiceJob(service.id))) }}
                      </a>
                    </TableCell>
                    <TableCell class="action-cell">
                      <div class="row-actions" role="group" :aria-label="service.name + '操作'" :aria-describedby="rowBlockedReasonId(service)">
                        <Button v-if="action" class="lifecycle-action" variant="outline" size="sm"
                          @click="askForAction(action.id, { scope: 'service', service })">
                          <UiIcon :name="action.icon" :size="14" />{{ action.label }}
                        </Button>
                        <Button class="restart-action" variant="ghost" size="sm"
                          :disabled="!canRunServiceAction(service, 'restart')"
                          :title="canRunServiceAction(service, 'restart') ? undefined : actionDisabledReason(service, 'restart')"
                          @click="askForAction('restart', { scope: 'service', service })">
                          <UiIcon name="refresh" :size="13" />重启
                        </Button>
                        <a :class="buttonVariants({ variant: 'ghost', size: 'sm' })" class="log-link" :href="'/logs?app=' + encodeURIComponent(service.id)" @click.exact.prevent="openServiceLogs(service)"><UiIcon name="terminal" :size="15" />日志</a>
                        <Button variant="ghost" size="sm" :disabled="isBusy(service.id)" @click="openLaunchSettings(service)">
                          <UiIcon name="settings" :size="15" />启动配置
                        </Button>
                        <a :class="buttonVariants({ variant: 'ghost', size: 'sm' })" class="log-link" :href="'/apps/' + encodeURIComponent(service.id) + '/files'" @click.exact.prevent="openServiceFiles(service)">
                          <UiIcon name="folder" :size="15" />{{ service.managementMode === 'builtin' ? '项目文件与 JAR' : '项目文件' }}
                        </a>
                        <Button v-if="service.managementMode === 'script'" variant="ghost" size="sm" :disabled="isBusy(service.id)"
                          @click="askForAction('use-builtin', { scope: 'service', service })">
                          <UiIcon name="swap" :size="15" />切换为内置管理
                        </Button>
                        <Button variant="ghost" size="sm" class="remove-action" :disabled="!canRemoveService(service)"
                          :title="canRemoveService(service) ? undefined : isBusy(service.id) ? '应用正在执行任务' : '请先停止应用再移除登记'"
                          @click="askDeleteService(service)">
                          <UiIcon name="trash" :size="15" />移除登记
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                </TableBody>
              </Table>
              <footer v-if="groups.length" class="inventory-footer">显示 {{ visibleServiceCount }} / {{ scopedServices.length }} 个应用</footer>
            </Card>
          </section>
        </main>
        <ActivityPage v-else-if="currentPage === 'activity'" :jobs="jobs" :service-names="serviceNames"
          :selected-job-id="selectedJobId" :loading="jobsLoading" :error="jobsError"
          @navigate="navigate" @refresh="restoreJobs" />
        <LogsPage v-else-if="currentPage === 'logs'" :groups="groups" :request="request" @settings-saved="refreshGroups({ quiet: true })" />
        <TCPMonitorsPage v-else-if="currentPage === 'tcp-monitors'" :request="request" />
        <FilesPage v-else-if="currentPage === 'files' && fileService" :key="fileService.id" :service="fileService" :request="request"
          :service-busy="isBusy(fileService.id)" :jar-change-key="serviceJarChangeKey(fileService.id)" :restart="restartUploadedJar"
          @dirty-change="fileDirty = $event" @uploading-change="fileUploading = $event" @restore-jar="askForJarRestore(fileService, $event)"
          @refresh-jobs="onJobHistoryChanged" @navigate="navigate" />
        <main v-else-if="currentPage === 'settings' && fileService" class="workspace-main settings-page" aria-labelledby="workspace-title">
          <LaunchArgsPanel v-if="fileService.managementMode === 'builtin'" :service="fileService" :request="request" embedded
            @dirty-change="settingsDirty = $event" @saving-change="settingsSaving = $event" @saved="launchSettingsSaved" />
          <div v-else class="script-settings"><p>该应用由项目脚本管理，启动参数在项目脚本中维护。</p><Button @click="askForAction('use-builtin', { scope: 'service', service: fileService })">切换为内置管理</Button></div>
        </main>
        <main v-else class="workspace-main" aria-labelledby="workspace-title">应用不存在或已移除。</main>
      </div>
    </div>


    <PanelUpdateDialog v-if="updateOpen" :request="request" @close="updateOpen = false" />

    <Dialog :open="Boolean(pendingAction)" @update:open="value => { if (!value && !submittingAction) pendingAction = null }">
      <DialogContent v-if="pendingAction" :busy="submittingAction" size="sm">
        <DialogHeader>
          <div class="flex items-start gap-3 pr-10">
            <span class="modal-icon" :class="{ 'modal-danger': ['stop', 'delete', 'restore-jar'].includes(pendingAction.action) }">
              <UiIcon :name="({ start: 'play', stop: 'stop', delete: 'trash', 'use-builtin': 'swap' })[pendingAction.action] ?? 'refresh'" :size="22" />
            </span>
            <div class="min-w-0 flex-1">
              <DialogTitle class="text-lg font-semibold leading-6">
                <template v-if="pendingAction.action === 'delete'">{{ pendingAction.scope === 'group' ? '删除空业务组？' : '移除应用登记？' }}</template>
                <template v-else-if="pendingAction.action === 'use-builtin'">切换为内置管理？</template>
                <template v-else-if="pendingAction.action === 'restore-jar'">恢复上一版 JAR？</template>
                <template v-else>{{ pendingAction.scope === 'group' ? '整组' : '' }}{{ actionLabel(pendingAction.action) }}确认</template>
              </DialogTitle>
              <DialogDescription class="mt-1.5 text-sm leading-relaxed text-muted-foreground">
                <strong class="font-medium text-foreground">{{ pendingAction.scope === 'group' ? pendingAction.group.name : pendingAction.service.name }}</strong>
                <template v-if="pendingAction.action === 'delete' && pendingAction.scope === 'service'"> 将从面板中移除，服务器上的 JAR、配置和日志文件会保留。</template>
                <template v-else-if="pendingAction.action === 'delete'"> 将从业务组列表移除。</template>
                <template v-else-if="pendingAction.action === 'use-builtin'"> 将使用 <code>{{ pendingAction.service.appDir }}</code> 中的 JAR 和配置。切换无需重启。</template>
                <template v-else-if="pendingAction.action === 'restore-jar'"> 将在校验备份后停止，恢复 <code>{{ pendingAction.jar.path }}</code> 并重新启动。</template>
                <template v-else-if="pendingAction.scope === 'group'"> {{ groupActionDescription(pendingAction) }}</template>
                <template v-else> 将收到{{ actionLabel(pendingAction.action) }}命令。</template>
              </DialogDescription>
            </div>
          </div>
        </DialogHeader>
        <p v-if="pendingAction.scope === 'group' && pendingAction.action !== 'delete'" class="mt-3 pr-8 text-sm leading-relaxed text-muted-foreground">涉及应用：{{ (pendingAction.action === 'stop' ? [...pendingAction.group.services].reverse() : pendingAction.group.services).map(service => service.name).join('、') }}</p>
        <p v-if="pendingAction.action === 'restore-jar'" class="mt-3 text-sm leading-relaxed text-muted-foreground">
          备份于 {{ formatJobTime(pendingAction.jar.backup.saved) }} · SHA-256
          <code :title="pendingAction.jar.backup.sha256">{{ pendingAction.jar.backup.sha256.slice(0, 12) }}</code>
        </p>
        <p v-if="['stop', 'restart', 'restore-jar'].includes(pendingAction.action)" class="mt-3 rounded-md bg-warning-soft px-2.5 py-2 text-xs text-warning">当前运行的任务可能中断。</p>
        <p v-if="pendingAction.error" class="mt-3 text-sm text-destructive" role="alert">{{ pendingAction.error }}</p>
        <DialogFooter class="mt-5">
          <Button variant="outline" :disabled="submittingAction" @click="pendingAction = null">取消</Button>
          <Button :variant="['stop', 'delete', 'restore-jar'].includes(pendingAction.action) ? 'destructive' : 'default'"
            :disabled="submittingAction" @click="confirmAction">
            {{ submittingAction ? '正在提交…' : pendingAction.action === 'delete' ? '确认移除' : pendingAction.action === 'restore-jar' ? '恢复并启动' : '确认' + actionLabel(pendingAction.action) }}
          </Button>
        </DialogFooter>
        <Button variant="ghost" size="icon-sm" class="absolute right-4 top-4" aria-label="关闭确认框" :disabled="submittingAction" @click="pendingAction = null">
          <UiIcon name="close" :size="16" />
        </Button>
      </DialogContent>
    </Dialog>

    <Dialog :open="Boolean(formDialog)" @update:open="value => { if (!value && !formBusy) formDialog = null }">
      <DialogContent v-if="formDialog" :busy="formBusy" size="lg">
        <DialogHeader>
          <div class="flex items-start gap-3 pr-10">
            <span class="modal-icon"><UiIcon :name="formDialog === 'service' ? 'box' : 'folder'" :size="22" /></span>
            <div class="min-w-0">
              <DialogTitle class="text-lg font-semibold leading-6">{{ formTitle }}</DialogTitle>
              <DialogDescription v-if="formDialog === 'service'" class="mt-1 text-sm text-muted-foreground">填写应用在 Linux 服务器上的目录和日志路径。</DialogDescription>
              <DialogDescription v-else-if="formDialog === 'group-settings'" class="mt-1 text-sm text-muted-foreground">{{ groupDraft.name }}</DialogDescription>
            </div>
          </div>
        </DialogHeader>
        <form class="mt-5 grid gap-4" @submit.prevent="submitForm">
          <template v-if="formDialog !== 'service'">
            <template v-if="formDialog === 'group'">
              <div class="grid gap-2">
                <Label for="new-group-name">显示名称</Label>
                <Input id="new-group-name" v-model="groupDraft.name" autocomplete="off" placeholder="例如：订单系统" required autofocus />
              </div>
              <div class="grid gap-2">
                <Label for="new-group-id">业务组 ID</Label>
                <Input id="new-group-id" v-model="groupDraft.id" autocomplete="off" placeholder="例如：orders" required />
              </div>
            </template>
            <div class="grid gap-2">
              <Label for="group-start-mode">启动方式</Label>
              <NativeSelect id="group-start-mode" v-model="groupDraft.startMode" aria-describedby="group-start-hint" :disabled="formBusy">
                <option value="sequential">顺序启动</option>
                <option value="parallel">同时启动</option>
              </NativeSelect>
              <p id="group-start-hint" class="text-xs text-muted-foreground">
                {{ groupDraft.startMode === 'parallel' ? '所有应用一起启动，各自返回启动结果。' : '等前一个应用启动成功后再启动下一项。' }}
              </p>
            </div>
            <section v-if="formDialog === 'group-settings'" class="group-order rounded-lg border border-solid border-border p-4" aria-labelledby="group-order-title">
              <h3 id="group-order-title" class="text-sm font-medium text-foreground">组内顺序</h3>
              <p class="field-hint">顺序启动从上往下，整组停止从下往上。新登记的应用排在末尾。</p>
              <ol v-if="groupDraft.services.length" class="group-order-list" role="list">
                <li v-for="(service, index) in groupDraft.services" :key="service.id">
                  <span class="order-position" aria-hidden="true">{{ index + 1 }}</span>
                  <div class="order-service"><strong>{{ service.name }}</strong><code>{{ service.id }}</code></div>
                  <Button variant="outline" size="sm" :disabled="formBusy || index === 0"
                    :aria-label="'上移 ' + service.name" @click="moveGroupService(index, -1)">上移</Button>
                  <Button variant="outline" size="sm" :disabled="formBusy || index === groupDraft.services.length - 1"
                    :aria-label="'下移 ' + service.name" @click="moveGroupService(index, 1)">下移</Button>
                </li>
              </ol>
              <p v-else class="field-hint order-empty">组内暂无应用</p>
            </section>
          </template>
          <template v-else>
            <div class="grid gap-4 sm:grid-cols-2">
              <div class="grid gap-2">
                <Label for="new-service-name">显示名称</Label>
                <Input id="new-service-name" v-model="serviceDraft.name" autocomplete="off" placeholder="例如：订单 API" required autofocus />
              </div>
              <div class="grid gap-2">
                <Label for="new-service-id">应用 ID</Label>
                <Input id="new-service-id" v-model="serviceDraft.id" autocomplete="off" placeholder="例如：orders-api" required />
              </div>
            </div>
            <div class="grid gap-2">
              <Label for="new-service-group">所属业务组</Label>
              <NativeSelect id="new-service-group" v-model="serviceDraft.groupId" required>
                <option value="" disabled>选择业务组</option>
                <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }}</option>
              </NativeSelect>
            </div>
            <div class="grid gap-2">
              <Label for="new-service-directory">应用目录</Label>
              <Input id="new-service-directory" v-model="serviceDraft.appDir" class="path-input font-mono" autocomplete="off"
                placeholder="/srv/orders/api" aria-describedby="directory-hint" required />
              <p id="directory-hint" class="text-xs text-muted-foreground">放好 <code>config/</code>。JAR 可以放在应用目录或其 <code>lib/</code> 子目录。</p>
            </div>
            <div class="grid gap-2">
              <Label for="new-service-log">日志文件路径（可选）</Label>
              <Input id="new-service-log" v-model="serviceDraft.log" class="path-input font-mono" autocomplete="off" placeholder="留空时使用脚本日志"
                aria-describedby="new-service-log-hint" />
              <p id="new-service-log-hint" class="text-xs text-muted-foreground">默认读取应用目录下的 <code>logs/&lt;JAR 文件名去掉 .jar&gt;.log</code>。应用自己写到其他文件时，填写其实际路径。</p>
            </div>
            <div class="grid gap-2">
              <Label for="new-service-port">端口（可选）</Label>
              <Input id="new-service-port" v-model="serviceDraft.port" inputmode="numeric" pattern="[0-9]{1,5}" title="1-65535 的数字" autocomplete="off" placeholder="例如：8080"
                aria-describedby="new-service-port-hint" />
              <p id="new-service-port-hint" class="text-xs text-muted-foreground">应用列表会显示监听端口。内置管理优先读取 <code>config/.env</code> 的 <code>APP_PORT</code>，未配置时显示这里填写的端口。</p>
            </div>
            <details class="form-advanced">
              <summary>日志归档设置 <span>可选</span></summary>
              <div class="mt-2 grid gap-2">
                <Label for="new-service-marker">日志轮转标记路径</Label>
                <Input id="new-service-marker" v-model="serviceDraft.rotationMarker" class="path-input font-mono" autocomplete="off"
                  placeholder="/srv/orders/api/run/logrotate.done" />
              </div>
            </details>
          </template>
          <p v-if="formError" class="text-sm text-destructive" role="alert">{{ formError }}</p>
          <DialogFooter class="mt-2">
            <Button variant="outline" :disabled="formBusy" @click="formDialog = null">取消</Button>
            <Button type="submit" :disabled="formBusy">{{ formBusy ? '正在保存…' : formDialog === 'group-settings' ? '保存设置' : '添加' }}</Button>
          </DialogFooter>
        </form>
        <Button variant="ghost" size="icon-sm" class="absolute right-4 top-4" aria-label="关闭表单" :disabled="formBusy" @click="formDialog = null">
          <UiIcon name="close" :size="16" />
        </Button>
      </DialogContent>
    </Dialog>

    <LaunchArgsPanel v-if="authenticated && activeLaunchService" :service="activeLaunchService" :request="request"
      @dirty-change="settingsDirty = $event" @saving-change="settingsSaving = $event" @close="closeLaunchSettings" @saved="launchSettingsSaved" />
  </div>
</template>
