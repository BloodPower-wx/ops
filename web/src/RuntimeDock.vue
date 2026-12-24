<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import Button from './components/ui/Button.vue'
import UiIcon from './UiIcon.vue'
import { actionLabel, formatJobTime, isJobResultUnconfirmed, isTerminalJobState, jobStateLabel } from './domain.js'
import { mergeSnapshotLines } from './logWorkspace.js'

const props = defineProps({
  groups: { type: Array, required: true },
  jobs: { type: Array, required: true },
  appIds: { type: Array, default: () => [] },
  activeAppId: { type: String, default: '' },
  jobId: { type: String, default: '' },
  open: Boolean,
  active: Boolean,
})
const emit = defineEmits(['close', 'close-app', 'focus-app', 'open-app', 'select-job', 'open-logs', 'open-job'])

const HEIGHT_KEY = 'jarops.runtimeDock.height'
const MIN_HEIGHT = 230

function defaultHeight() {
  const viewport = typeof window !== 'undefined' ? window.innerHeight || 800 : 800
  return Math.round(viewport * 0.32)
}
function clampHeight(value) {
  const viewport = typeof window !== 'undefined' ? window.innerHeight || 800 : 800
  const max = Math.max(MIN_HEIGHT, viewport - 120)
  return Math.min(max, Math.max(MIN_HEIGHT, Math.round(Number(value) || defaultHeight())))
}
function savedHeight() {
  try {
    const raw = window.localStorage?.getItem(HEIGHT_KEY)
    return raw ? clampHeight(Number(raw)) : defaultHeight()
  } catch { return defaultHeight() }
}

const buffers = reactive({})
const clock = ref(Date.now())
const expanded = ref(false)
const collapsed = ref(false)
const heightPx = ref(savedHeight())
const dockEl = ref(null)
let source
let streamKey = ''
let clockTimer
let removeResizeListeners
let resizeObserver
let lastDockOffset = -1

const services = computed(() => props.groups.flatMap(group => (group.services ?? []).map(service => ({ ...service, groupName: group.name }))))
const serviceNames = computed(() => new Map(services.value.map(service => [service.id, service.name])))
const openServices = computed(() => props.appIds.map(id => services.value.find(service => service.id === id)).filter(Boolean))
const shownService = computed(() => openServices.value.find(service => service.id === props.activeAppId) || openServices.value[0])
const streamAppsKey = computed(() => props.appIds.slice(0, 4).join('\u0000'))
const isStreaming = computed(() => Boolean(props.open && props.active && props.appIds.length))

function buffer(id) {
  return buffers[id] ??= reactive({ lines: [], lineBytes: 0, state: 'idle', problem: '', filter: '', paused: false, frozen: [], wrap: false, follow: true, scrollTop: 0, gap: false })
}
const shownBuffer = computed(() => shownService.value ? buffer(shownService.value.id) : null)
const currentFilter = computed({ get: () => shownBuffer.value?.filter || '', set: value => { if (shownBuffer.value) shownBuffer.value.filter = value } })
const visibleLines = computed(() => {
  if (!shownBuffer.value) return []
  const lines = shownBuffer.value.paused ? shownBuffer.value.frozen : shownBuffer.value.lines
  const needle = shownBuffer.value.filter.trim().toLowerCase()
  return needle ? lines.filter(line => line.toLowerCase().includes(needle)) : lines
})
const displayJob = computed(() => {
  if (props.jobId) {
    const exact = props.jobs.find(job => job.id === props.jobId || job.localId === props.jobId)
    if (exact) return exact
  }
  const targetId = shownService.value?.id
  return props.jobs.find(job => !isTerminalJobState(job.status) && (!targetId || job.targetIds?.includes(targetId)))
    || props.jobs.find(job => targetId && job.targetIds?.includes(targetId))
    || props.jobs[0]
    || null
})
const recentJobs = computed(() => props.jobs.slice(0, 8))
const dockStyle = computed(() => ({ '--runtime-dock-height': `${heightPx.value}px` }))
const appTaskGroups = computed(() => {
  const steps = displayJob.value?.steps
  if (!Array.isArray(steps) || !steps.length) return []
  const groups = new Map()
  for (const step of steps) {
    const key = step.serviceId || '__unknown__'
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key).push(step)
  }
  return [...groups.entries()].map(([serviceId, items]) => {
    const failedCount = items.filter(step => step.status === 'failed').length
    const runningCount = items.filter(step => ['running', 'queued', 'pending'].includes(step.status)).length
    const doneCount = items.filter(step => ['succeeded', 'failed', 'skipped'].includes(step.status)).length
    const state = failedCount ? 'failed' : runningCount ? 'running' : 'succeeded'
    return {
      serviceId,
      name: serviceNames.value.get(serviceId) || items[0]?.serviceName || (serviceId === '__unknown__' ? '应用' : serviceId),
      steps: items,
      doneCount,
      failedCount,
      runningCount,
      state,
      stateText: failedCount ? `${failedCount} 步失败` : runningCount ? `${doneCount}/${items.length} 步` : `${items.length} 步完成`,
    }
  }).sort((a, b) => (a.state === 'failed' ? 0 : 1) - (b.state === 'failed' ? 0 : 1))
})

function syncDockHeightVar() {
  if (typeof document === 'undefined') return
  let visibleHeight = 0
  if (props.open) {
    visibleHeight = dockEl.value ? dockEl.value.getBoundingClientRect().height : (collapsed.value ? 44 : (expanded.value ? Math.min(window.innerHeight * 0.8, 820) : heightPx.value))
  }
  const offset = Math.max(0, Math.round(visibleHeight))
  if (offset === lastDockOffset) return
  lastDockOffset = offset
  document.documentElement.style.setProperty('--runtime-dock-offset', `${offset}px`)
}
function observeDockHeight() {
  if (typeof ResizeObserver === 'undefined') return
  resizeObserver?.disconnect()
  resizeObserver = undefined
  if (!dockEl.value) return
  resizeObserver = new ResizeObserver(syncDockHeightVar)
  resizeObserver.observe(dockEl.value)
}
function persistHeight() {
  try { window.localStorage?.setItem(HEIGHT_KEY, String(heightPx.value)) } catch { /* ignore storage errors */ }
}
function startResize(event) {
  event.preventDefault()
  if (expanded.value) expanded.value = false
  const startY = event.clientY
  const startHeight = heightPx.value
  const onMove = moveEvent => {
    heightPx.value = clampHeight(startHeight + (startY - moveEvent.clientY))
  }
  const onUp = () => {
    removeResizeListeners?.()
    removeResizeListeners = undefined
    persistHeight()
  }
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
  window.addEventListener('pointercancel', onUp)
  removeResizeListeners = () => {
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
    window.removeEventListener('pointercancel', onUp)
  }
}

function logLevel(line) {
  if (/\b(FATAL|ERROR)\b/.test(line)) return 'error'
  if (/\bWARN\b/.test(line)) return 'warn'
  if (/\b(DEBUG|TRACE)\b/.test(line)) return 'debug'
  return 'info'
}
function stepStateLabel(status) {
  return { queued: '等待', pending: '等待', running: '执行中', succeeded: '完成', failed: '失败', skipped: '未执行' }[status] ?? jobStateLabel(status)
}
function duration(item) {
  if (!item?.startedAt) return '等待执行'
  const start = Date.parse(item.startedAt)
  const end = item.finishedAt ? Date.parse(item.finishedAt) : clock.value
  const seconds = Math.max(0, Math.floor((end - start) / 1000))
  if (!Number.isFinite(seconds)) return ''
  return seconds < 60 ? `${seconds} 秒` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`
}
function progress(job) {
  if (!job?.steps?.length) return ''
  const done = job.steps.filter(step => ['succeeded', 'failed', 'skipped'].includes(step.status)).length
  return `${done} / ${job.steps.length} 步`
}

function scrollLatest() {
  const el = document.querySelector('.runtime-log-output')
  if (el && shownBuffer.value) { el.scrollTop = el.scrollHeight; shownBuffer.value.scrollTop = el.scrollTop }
}
function onScroll(event) {
  const el = event.target
  if (!shownBuffer.value) return
  shownBuffer.value.follow = el.scrollHeight - el.scrollTop - el.clientHeight <= 24
  shownBuffer.value.scrollTop = el.scrollTop
}
function togglePause() {
  const item = shownBuffer.value
  if (!item) return
  item.paused = !item.paused
  if (item.paused) item.frozen = [...item.lines]
  else void nextTick(scrollLatest)
}
function reloadShown() {
  const item = shownBuffer.value
  if (!item) return
  item.lines = []
  item.lineBytes = 0
  item.gap = false
  item.follow = true
  connect()
}

function closeStream() {
  source?.close()
  source = undefined
  streamKey = ''
}
function connect() {
  closeStream()
  if (!isStreaming.value) return
  const ids = props.appIds.slice(0, 4)
  if (!ids.length) return
  streamKey = ids.join('\u0000')
  const params = new URLSearchParams()
  ids.forEach(id => params.append('app', id))
  const current = new EventSource(`/api/logs/stream?${params}`, { withCredentials: true })
  source = current
  current.addEventListener('snapshot', event => {
    if (source !== current) return
    let payload
    try { payload = JSON.parse(event.data) } catch { return }
    if (!ids.includes(payload.serviceId)) return
    const item = buffer(payload.serviceId)
    const merged = mergeSnapshotLines(item.lines, (payload.lines ?? []).map(String))
    item.lines = merged.lines
    item.lineBytes = item.lines.reduce((sum, line) => sum + line.length * 2, 0)
    item.gap = merged.stale
    item.problem = payload.problem ?? ''
    item.state = 'live'
    if (payload.serviceId === shownService.value?.id && item.follow) void nextTick(scrollLatest)
  })
  current.addEventListener('line', event => {
    if (source !== current) return
    let payload
    try { payload = JSON.parse(event.data) } catch { return }
    if (!ids.includes(payload.serviceId)) return
    const item = buffer(payload.serviceId)
    const line = String(payload.line)
    item.lines.push(line)
    item.lineBytes += line.length * 2
    while (item.lines.length > 2000 || item.lineBytes > 1024 * 1024) item.lineBytes -= item.lines.shift().length * 2
    item.state = 'live'
    if (payload.serviceId === shownService.value?.id && item.follow) void nextTick(scrollLatest)
  })
  current.addEventListener('file-status', event => {
    if (source !== current) return
    try {
      const payload = JSON.parse(event.data)
      if (ids.includes(payload.serviceId)) buffer(payload.serviceId).problem = payload.problem ?? ''
    } catch { /* ignore malformed status events */ }
  })
  current.addEventListener('error', () => { if (source === current) ids.forEach(id => { buffer(id).state = 'reconnecting' }) })
}

watch([streamAppsKey, isStreaming], () => connect())
watch(() => props.open, async value => {
  if (value) {
    collapsed.value = false
    await nextTick()
    observeDockHeight()
    syncDockHeightVar()
    void nextTick(scrollLatest)
  } else {
    resizeObserver?.disconnect()
    resizeObserver = undefined
    syncDockHeightVar()
  }
})
watch([heightPx, expanded, collapsed], () => void nextTick(syncDockHeightVar))
watch(() => shownService.value?.id, () => void nextTick(() => {
  const el = document.querySelector('.runtime-log-output')
  if (el && shownBuffer.value && !shownBuffer.value.follow) el.scrollTop = shownBuffer.value.scrollTop
  else scrollLatest()
}))

onMounted(() => {
  connect()
  observeDockHeight()
  syncDockHeightVar()
  clockTimer = window.setInterval(() => { if (props.open && displayJob.value && !isTerminalJobState(displayJob.value.status)) clock.value = Date.now() }, 1000)
})
onBeforeUnmount(() => {
  closeStream()
  removeResizeListeners?.()
  resizeObserver?.disconnect()
  window.clearInterval(clockTimer)
  if (typeof document !== 'undefined') document.documentElement.style.removeProperty('--runtime-dock-offset')
})
</script>

<template>
  <section v-if="open" ref="dockEl" class="runtime-dock" :class="{ 'runtime-dock-expanded': expanded, 'runtime-dock-collapsed': collapsed }" :style="dockStyle" aria-label="运行现场">
    <div v-if="!collapsed && !expanded" class="runtime-dock-resizer" role="separator" aria-orientation="horizontal" aria-label="拖拽调整运行现场高度" title="上下拖拽调整高度" @pointerdown="startResize"></div>
    <header class="runtime-dock-header">
      <div class="runtime-dock-title">
        <UiIcon name="terminal" :size="16" />
        <strong>运行现场</strong>
        <span class="runtime-dock-subtitle">留在应用列表看状态、任务步骤和实时日志</span>
      </div>
      <div class="runtime-dock-actions">
        <Button variant="ghost" size="sm" :disabled="!openServices.length" title="在完整日志中心继续查看这些应用" @click="emit('open-logs', shownService?.id || '')">
          <UiIcon name="external" :size="13" />在日志中心打开
        </Button>
        <Button variant="ghost" size="icon-sm" :aria-label="expanded ? '还原运行现场' : '放大运行现场'" :title="expanded ? '还原' : '放大'" @click="expanded = !expanded">
          <UiIcon :name="expanded ? 'minimize' : 'maximize'" :size="15" />
        </Button>
        <Button variant="ghost" size="icon-sm" :aria-label="collapsed ? '展开运行现场' : '收起运行现场'" :title="collapsed ? '展开' : '收起'" @click="collapsed = !collapsed">
          <UiIcon name="down" :size="15" :style="{ transform: collapsed ? 'rotate(180deg)' : undefined }" />
        </Button>
        <Button variant="ghost" size="icon-sm" aria-label="关闭运行现场" title="关闭" @click="emit('close')">
          <UiIcon name="close" :size="15" />
        </Button>
      </div>
    </header>

    <template v-if="!collapsed">
      <div class="runtime-dock-tabs">
        <div v-for="service in openServices" :key="service.id" class="runtime-chip" :class="{ 'is-active': shownService?.id === service.id }">
          <button type="button" class="runtime-chip-main" @click="emit('focus-app', service.id)">
            <span class="runtime-chip-dot" :class="{ 'is-live': buffer(service.id).state === 'live' && !buffer(service.id).problem }"></span>
            <span>{{ service.name }}</span>
          </button>
          <button type="button" class="runtime-chip-close" :aria-label="'移除 ' + service.name + ' 日志'" title="移除该日志" @click.stop="emit('close-app', service.id)"><UiIcon name="close" :size="12" /></button>
        </div>
        <span v-if="!openServices.length" class="field-hint">点应用行的「日志」可在此添加实时日志。</span>
      </div>

      <div class="runtime-dock-body">
        <div class="runtime-log-side">
          <div class="runtime-pane-tools">
            <span class="logs-pane-state" :class="{ 'logs-state-live': shownBuffer?.state === 'live' && !shownBuffer?.problem }">{{ shownBuffer?.problem ? '读取异常' : shownBuffer?.state === 'live' ? '实时连接' : '连接中 / 重连中' }}</span>
            <Button v-if="shownService" variant="ghost" size="sm" @click="togglePause">{{ shownBuffer.paused ? '继续' : '暂停' }}</Button>
            <label v-if="shownBuffer"><input v-model="shownBuffer.wrap" type="checkbox" />换行</label>
            <Button v-if="shownBuffer && !shownBuffer.follow" variant="ghost" size="sm" @click="shownBuffer.follow = true; scrollLatest()">回到最新</Button>
            <input v-model="currentFilter" type="search" placeholder="筛选当前日志" aria-label="筛选运行现场日志" :disabled="!shownService" />
          </div>
          <p v-if="shownBuffer?.problem" class="form-error">{{ shownBuffer.problem }}</p>
          <p v-if="shownBuffer?.gap" class="archive-note runtime-gap-note">连接已切换或日志已轮转，已保留本地缓存。<button type="button" class="clear-filters" @click="reloadShown">重新拉取最新日志</button></p>
          <pre class="logs-output runtime-log-output" :class="{ wrapped: shownBuffer?.wrap }" @scroll.passive="onScroll"><code><span v-for="(line, index) in visibleLines" :key="index" class="log-line" :class="'log-' + logLevel(line)">{{ line }}{{ '\n' }}</span></code></pre>
        </div>

        <aside class="runtime-job-side" aria-label="任务执行进度">
          <div class="runtime-job-head">
            <strong>任务进度</strong>
            <select :value="displayJob ? (displayJob.id || displayJob.localId) : ''" aria-label="选择最近任务" @change="emit('select-job', $event.target.value)">
              <option v-if="!recentJobs.length" value="">暂无任务</option>
              <option v-for="job in recentJobs" :key="job.id || job.localId" :value="job.id || job.localId">{{ job.targetName }} · {{ actionLabel(job.action) }}</option>
            </select>
          </div>
          <template v-if="displayJob">
            <div class="runtime-job-summary">
              <strong>{{ displayJob.targetName }}</strong>
              <span class="job-state" :class="{ 'job-failed': displayJob.status === 'failed', 'job-success': displayJob.status === 'succeeded' }"><i></i>{{ jobStateLabel(displayJob.status, isJobResultUnconfirmed(displayJob)) }}</span>
              <small>{{ actionLabel(displayJob.action) }} · {{ duration(displayJob) }}<template v-if="progress(displayJob)"> · {{ progress(displayJob) }}</template></small>
              <small class="field-hint">{{ displayJob.createdAt ? formatJobTime(displayJob.createdAt) : '' }}</small>
            </div>
            <p v-if="displayJob.error" class="form-error">{{ displayJob.error }}</p>
            <div v-if="appTaskGroups.length" class="runtime-app-tasks">
              <section v-for="group in appTaskGroups" :key="group.serviceId" class="runtime-app-task" :class="'is-' + group.state">
                <header class="runtime-app-task-head">
                  <strong>{{ group.name }}</strong>
                  <span>{{ group.stateText }}</span>
                </header>
                <ul class="runtime-app-task-steps">
                  <li v-for="(step, index) in group.steps" :key="index" :class="'step-' + step.status">
                    <span>{{ actionLabel(step.action) }}</span>
                    <small>{{ stepStateLabel(step.status) }}<template v-if="step.startedAt"> · {{ duration(step) }}</template></small>
                  </li>
                </ul>
                <p v-for="(step, index) in group.steps.filter(item => item.error)" :key="'err-' + index" class="form-error">{{ step.error }}</p>
              </section>
            </div>
            <p v-else class="field-hint">任务已提交，等待执行脚本返回步骤…</p>
            <div class="runtime-job-footer">
              <Button variant="outline" size="sm" :disabled="!displayJob.id" @click="emit('open-job', displayJob)">完整任务详情</Button>
            </div>
          </template>
          <p v-else class="field-hint runtime-no-job">提交启动、停止或重启后，这里会实时显示每一步进度。</p>
        </aside>
      </div>
    </template>
  </section>
</template>
