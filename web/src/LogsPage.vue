<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import Button from './components/ui/Button.vue'
import DropdownMenu from './components/ui/DropdownMenu.vue'
import DropdownMenuItem from './components/ui/DropdownMenuItem.vue'
import UiIcon from './UiIcon.vue'
import LogSearchPanel from './LogSearchPanel.vue'
import { logSelection } from './domain.js'
import { ALL_GROUPS, MAX_BACKGROUND_TRACKS, MAX_TRACKED_IDS, chunkIds, closeFromView, filterLogLines, fitView, isLogContinuation, layoutCapacity, logGroupSelection, logTabSelection, mergeSnapshotLines, normalizeView, placeInView, selectLogEvents, uniqueIds } from './logWorkspace.js'

const STORAGE_KEY = 'jarops.logWorkspace.v2'
const emit = defineEmits(['settings-saved', 'route-sync'])
const props = defineProps({ groups: { type: Array, required: true }, request: { type: Function, required: true }, routeSearch: { type: String, default: '' } })

function readSaved() {
  try {
    const raw = window.sessionStorage?.getItem(STORAGE_KEY)
    return raw ? JSON.parse(raw) : null
  } catch {
    return null
  }
}
function groupIdForService(serviceId) {
  return props.groups.find(group => (group.services ?? []).some(service => service.id === serviceId))?.id || ''
}

const initialSearch = props.routeSearch || window.location?.search || ''
const initialParams = new URLSearchParams(initialSearch)
const hasRouteState = ['app', 'tab', 'group'].some(key => initialParams.has(key))
const saved = !hasRouteState ? readSaved() : null
const initialIds = logSelection(initialSearch)
const initialTabs = logTabSelection(initialSearch)
const explicitGroup = logGroupSelection(initialSearch)
const savedLayout = ['single', 'dual', 'grid'].includes(saved?.layout) ? saved.layout : 'single'
const layout = ref(['single', 'dual', 'grid'].includes(initialParams.get('layout')) ? initialParams.get('layout') : (initialIds.length > 1 ? (initialIds.length > 2 ? 'grid' : 'dual') : (!hasRouteState ? savedLayout : 'single')))
const initialGroupFromApp = !explicitGroup && initialIds.length ? groupIdForService(initialIds[0]) : ''
const savedGroupId = saved?.groupId && props.groups.some(group => group.id === saved.groupId) ? saved.groupId : ''
const groupId = ref(explicitGroup || initialGroupFromApp || (!hasRouteState ? (savedGroupId || props.groups[0]?.id || ALL_GROUPS) : ALL_GROUPS))
const initialOpen = initialParams.has('tab') ? initialTabs : initialIds.length ? initialIds : uniqueIds(saved?.openIds)
const initialCap = layoutCapacity(layout.value)
const initialGroupKey = groupId.value || ALL_GROUPS

const openIds = ref([...initialOpen])
const trackIds = ref(hasRouteState ? [] : uniqueIds(saved?.trackIds).slice(0, MAX_BACKGROUND_TRACKS))
const views = reactive({})
const visitedViews = new Set()
const appSearch = ref('')
const searchMode = ref(false)
const searchVisited = ref(false)
const tabMenu = ref(null)

if (saved?.views && typeof saved.views === 'object') {
  for (const [key, value] of Object.entries(saved.views)) views[key] = normalizeView(value, initialCap)
}
if (initialIds.length || initialParams.has('tab') || !views[initialGroupKey]) {
  const ids = (initialIds.length ? initialIds : initialOpen).slice(0, initialCap)
  views[initialGroupKey] = ids.length ? { visibleIds: [...ids], activeId: ids[0] } : (views[initialGroupKey] ?? normalizeView(null, initialCap))
}
for (const [key, view] of Object.entries(views)) if (view.visibleIds.length) visitedViews.add(key)

const panes = reactive({})
const outputs = {}
const outputSetters = {}
const mobilePane = ref('')
const sources = new Map()
let lastWrittenSearch = initialSearch

const services = computed(() => props.groups.flatMap(group => (group.services ?? []).map(service => ({ ...service, groupId: group.id, groupName: group.name }))))
const serviceMap = computed(() => new Map(services.value.map(service => [service.id, service])))
const activeGroupId = computed(() => groupId.value || ALL_GROUPS)
const capacity = computed(() => layoutCapacity(layout.value))

function viewFor(key) {
  return views[key] ??= normalizeView(null, capacity.value)
}
const currentView = computed(() => viewFor(activeGroupId.value))
const ids = computed({
  get: () => currentView.value.visibleIds,
  set: value => {
    const next = uniqueIds(value).slice(0, capacity.value)
    openIds.value = uniqueIds([...next, ...openIds.value])
    currentView.value.visibleIds = next
    if (!next.includes(currentView.value.activeId)) currentView.value.activeId = next[0] || ''
  },
})
const validIds = computed(() => ids.value.filter(id => serviceMap.value.has(id)))
const selected = computed(() => validIds.value.map(id => serviceMap.value.get(id)))
const openServices = computed(() => openIds.value.filter(id => serviceMap.value.has(id)).map(id => serviceMap.value.get(id)))
const activeTabId = computed(() => currentView.value.activeId)
const showGroupPrefix = computed(() => new Set(openServices.value.map(service => service.groupId)).size > 1 || activeGroupId.value === ALL_GROUPS)
const gridClasses = computed(() => ({
  'logs-grid-single': selected.value.length === 1,
  'logs-grid-dual': selected.value.length > 1 && layout.value !== 'grid',
  'logs-grid-quad': selected.value.length > 1 && layout.value === 'grid',
}))
const railServices = computed(() => {
  const base = groupServices(activeGroupId.value)
  const needle = appSearch.value.trim().toLowerCase()
  return base.filter(service => !needle || `${service.name} ${service.id} ${service.groupName}`.toLowerCase().includes(needle))
})
const currentProjectOpenCount = computed(() => openIds.value.filter(id => activeGroupId.value === ALL_GROUPS || serviceMap.value.get(id)?.groupId === activeGroupId.value).length)
const searchServices = computed(() => groupServices(activeGroupId.value))
const preferredSearchApp = computed(() => searchServices.value.some(service => service.id === activeTabId.value) ? activeTabId.value : (searchServices.value[0]?.id ?? ''))
const streamTargetIds = computed(() => uniqueIds([...validIds.value, ...trackIds.value.filter(id => serviceMap.value.has(id))], MAX_TRACKED_IDS))

function runningIn(list) { return (list ?? []).filter(service => service.status === 'running').length }
function groupServices(id) {
  return id === ALL_GROUPS ? services.value : services.value.filter(service => service.groupId === id)
}
function projectCandidates(id = activeGroupId.value) {
  const list = groupServices(id)
  return [...list.filter(service => service.status === 'running'), ...list.filter(service => service.status !== 'running')].map(service => service.id)
}

function pane(id) {
  return panes[id] ??= reactive({ lines: [], lineBytes: 0, scrollPending: false, scrollTop: 0, lastElement: null, paused: false, frozen: [], filter: '', levelOnly: '', toolsOpen: false, wrap: false, state: 'connecting', problem: '', archive: '', archiveRequestId: 0, dates: [], datesLoaded: false, datesRequestId: 0, expanded: false, gap: false, archiveLines: [], archiveError: '', archiveListError: '', truncated: false, follow: true, setting: false, draftLog: '', draftMarker: '', settingError: '' })
}

function persistWorkspace() {
  try {
    const compactViews = {}
    for (const [key, view] of Object.entries(views)) compactViews[key] = { visibleIds: [...view.visibleIds], activeId: view.activeId }
    window.sessionStorage?.setItem(STORAGE_KEY, JSON.stringify({ groupId: activeGroupId.value, layout: layout.value, openIds: [...openIds.value], trackIds: [...trackIds.value], views: compactViews }))
  } catch {
    // Storage may be unavailable in private mode.
  }
}

function updateURL() {
  if ((ids.value.length || openIds.value.length) && !services.value.length) return
  const base = window.location?.href || ('http://localhost' + (window.location?.pathname || '/logs') + (window.location?.search || ''))
  const url = new URL(base)
  url.pathname = '/logs'
  url.search = ''
  if (activeGroupId.value !== ALL_GROUPS) url.searchParams.set('group', activeGroupId.value)
  if (layout.value !== 'single') url.searchParams.set('layout', layout.value)
  for (const id of validIds.value) url.searchParams.append('app', id)
  for (const id of openServices.value) url.searchParams.append('tab', id.id)
  const target = url.pathname + url.search
  const current = (window.location?.pathname || '/logs') + (window.location?.search || '')
  lastWrittenSearch = url.search
  if (target !== current) window.history?.replaceState({}, '', url)
  emit('route-sync', target)
  persistWorkspace()
}

function applyRoute(search) {
  const params = new URLSearchParams(search)
  const nextLayout = params.get('layout')
  if (['single', 'dual', 'grid'].includes(nextLayout)) layout.value = nextLayout
  const nextGroup = logGroupSelection(search)
  if (nextGroup) groupId.value = nextGroup
  else if (params.has('app') || params.has('tab')) groupId.value = groupIdForService(logSelection(search)[0]) || ALL_GROUPS
  const view = currentView.value
  if (params.has('app') || params.has('tab')) {
    const open = logTabSelection(search)
    const visible = logSelection(search)
    if (visible.length > capacity.value) layout.value = visible.length > 2 ? 'grid' : 'dual'
    const openList = open.length ? open : visible
    openIds.value = uniqueIds([...openList, ...openIds.value])
    view.visibleIds = (visible.length ? visible : openList).slice(0, capacity.value)
    view.activeId = view.visibleIds[0] || openList[0] || ''
    visitedViews.add(activeGroupId.value)
  } else {
    seedView(activeGroupId.value)
  }
  lastWrittenSearch = search
}

function applyDefaultRoute() {
  const stored = readSaved()
  const storedGroup = stored?.groupId && props.groups.some(group => group.id === stored.groupId) ? stored.groupId : ''
  groupId.value = storedGroup || props.groups[0]?.id || ALL_GROUPS
  const view = currentView.value
  fitView(view, capacity.value, projectCandidates())
  for (const id of view.visibleIds) if (!openIds.value.includes(id)) openIds.value.push(id)
  lastWrittenSearch = ''
}

function seedView(key = activeGroupId.value) {
  if (visitedViews.has(key)) return
  visitedViews.add(key)
  const view = viewFor(key)
  for (const id of projectCandidates(key)) {
    if (view.visibleIds.length >= capacity.value) break
    if (!openIds.value.includes(id)) openIds.value.push(id)
    placeInView(view, id, capacity.value)
  }
}

function pruneMissing() {
  if (!services.value.length) return
  const registered = new Set(services.value.map(service => service.id))
  openIds.value = openIds.value.filter(id => registered.has(id))
  trackIds.value = trackIds.value.filter(id => registered.has(id))
  for (const view of Object.values(views)) {
    view.visibleIds = view.visibleIds.filter(id => registered.has(id) && openIds.value.includes(id))
    if (!view.visibleIds.includes(view.activeId)) view.activeId = view.visibleIds[0] || ''
  }
}

function syncMobile() {
  const list = selected.value
  if (!list.some(service => service.id === mobilePane.value)) mobilePane.value = list.find(service => service.id === activeTabId.value)?.id || list[0]?.id || ''
}

function afterChange() {
  pruneMissing()
  syncMobile()
  for (const id of ids.value) void loadDatesIfNeeded(id)
  updateURL()
  connectIfNeeded()
}

function openApp(id) {
  if (!serviceMap.value.has(id)) return
  if (!openIds.value.includes(id)) openIds.value.push(id)
  visitedViews.add(activeGroupId.value)
  placeInView(currentView.value, id, capacity.value)
  mobilePane.value = id
  afterChange()
}

function focusTab(id) { openApp(id) }

function closeOpenTab(id) {
  openIds.value = openIds.value.filter(openId => openId !== id)
  trackIds.value = trackIds.value.filter(trackId => trackId !== id)
  closeFromView(currentView.value, id, capacity.value)
  for (const [key, view] of Object.entries(views)) {
    if (key === activeGroupId.value) continue
    view.visibleIds = view.visibleIds.filter(visibleId => visibleId !== id)
    if (!view.visibleIds.includes(view.activeId)) view.activeId = view.visibleIds[0] || ''
  }
  if (tabMenu.value?.id === id) tabMenu.value = null
  afterChange()
}

function closeOtherTabs(id) {
  if (!openIds.value.includes(id)) return
  openIds.value = [id]
  trackIds.value = trackIds.value.filter(trackId => trackId === id)
  for (const view of Object.values(views)) {
    view.visibleIds = view.visibleIds.filter(visibleId => visibleId === id)
    view.activeId = view.visibleIds[0] || ''
  }
  placeInView(currentView.value, id, capacity.value)
  tabMenu.value = null
  afterChange()
}

function toggle(id) {
  if (openIds.value.includes(id)) closeOpenTab(id)
  else openApp(id)
}

function setActivePane(id) {
  if (currentView.value.visibleIds.includes(id)) {
    currentView.value.activeId = id
    mobilePane.value = id
  }
}

function selectProject(id) {
  groupId.value = id || ALL_GROUPS
  seedView(activeGroupId.value)
  afterChange()
}

function setLayout(next) {
  if (!['single', 'dual', 'grid'].includes(next)) return
  layout.value = next
  const candidates = projectCandidates()
  fitView(currentView.value, capacity.value, candidates)
  for (const id of currentView.value.visibleIds) if (!openIds.value.includes(id)) openIds.value.push(id)
  afterChange()
}

function clearProjectTabs() {
  const toClose = new Set(openIds.value.filter(id => activeGroupId.value === ALL_GROUPS || serviceMap.value.get(id)?.groupId === activeGroupId.value))
  openIds.value = openIds.value.filter(id => !toClose.has(id))
  trackIds.value = trackIds.value.filter(id => !toClose.has(id))
  for (const view of Object.values(views)) {
    view.visibleIds = view.visibleIds.filter(id => !toClose.has(id))
    if (!view.visibleIds.includes(view.activeId)) view.activeId = view.visibleIds[0] || ''
  }
  afterChange()
}

function toggleTrack(id) {
  if (!openIds.value.includes(id)) return
  if (trackIds.value.includes(id)) trackIds.value = trackIds.value.filter(item => item !== id)
  else if (trackIds.value.length < MAX_BACKGROUND_TRACKS) trackIds.value = [...trackIds.value, id]
  tabMenu.value = null
  afterChange()
}

function openTabMenu(event, id) {
  const maxX = (window.innerWidth || 1280) - 230
  const maxY = (window.innerHeight || 800) - 230
  tabMenu.value = { id, x: Math.max(8, Math.min(event.clientX, maxX)), y: Math.max(8, Math.min(event.clientY, maxY)) }
}

function reloadLog(id) {
  const item = pane(id)
  item.lines = []
  item.lineBytes = 0
  item.gap = false
  item.follow = true
  item.state = 'connecting'
  for (const [key, entry] of sources) {
    if (entry.ids.includes(id)) { entry.source.close(); sources.delete(key) }
  }
  connectIfNeeded()
}

function tabIsLive(id) { return pane(id).state === 'live' && !pane(id).problem && !pane(id).archive }
function tabBadge(id) { return ids.value.includes(id) ? '' : (trackIds.value.includes(id) ? '后台' : '缓存') }

function setOutputRef(id) {
  return outputSetters[id] ??= el => {
    if (!el) { if (outputs[id]) delete outputs[id]; return }
    outputs[id] = el
    const item = pane(id)
    if (item.lastElement !== el) {
      item.lastElement = el
      void nextTick(() => { el.scrollTop = item.follow ? el.scrollHeight : item.scrollTop })
    }
  }
}

function openStream(chunk) {
  const key = chunk.join('\u0000')
  const params = new URLSearchParams()
  chunk.forEach(id => params.append('app', id))
  for (const id of chunk) if (pane(id).state === 'cached') pane(id).state = 'connecting'
  const current = new EventSource(`/api/logs/stream?${params}`, { withCredentials: true })
  sources.set(key, { source: current, ids: [...chunk] })
  let openedOnce = false
  const isCurrent = () => sources.get(key)?.source === current
  current.addEventListener('open', () => { if (isCurrent()) openedOnce = true })
  for (const type of ['snapshot', 'line', 'file-status']) current.addEventListener(type, event => {
    if (!isCurrent()) return
    let payload
    try { payload = JSON.parse(event.data) } catch { return }
    if (!chunk.includes(payload.serviceId)) return
    const item = pane(payload.serviceId)
    const wasConnecting = item.state === 'connecting'
    item.state = 'live'
    if (type === 'snapshot') {
      const incoming = (payload.lines ?? []).map(String)
      if (wasConnecting) {
        item.lines = incoming.slice(-2000)
        item.gap = false
      } else {
        const merged = mergeSnapshotLines(item.lines, incoming)
        item.gap = merged.stale
        item.lines = merged.lines
      }
      item.lineBytes = item.lines.reduce((total, line) => total + line.length * 2, 0)
      item.problem = payload.problem ?? ''
    }
    if (type === 'file-status') item.problem = payload.problem ?? ''
    if (type === 'line') {
      const line = String(payload.line)
      item.lines.push(line)
      item.lineBytes += line.length * 2
    }
    if (type === 'snapshot' || type === 'line') {
      let remove = 0
      while (remove < item.lines.length && (item.lines.length - remove > 2000 || item.lineBytes > 1024 * 1024)) {
        item.lineBytes -= item.lines[remove++].length * 2
      }
      if (remove) item.lines.splice(0, remove)
    }
    if (!item.paused && !item.archive && item.follow && !item.scrollPending) {
      item.scrollPending = true
      void nextTick(() => {
        item.scrollPending = false
        const el = outputs[payload.serviceId]
        if (el && !item.paused && !item.archive && item.follow) {
          el.scrollTop = el.scrollHeight
          item.scrollTop = el.scrollTop
        }
      })
    }
  })
  current.addEventListener('error', () => {
    if (!isCurrent()) return
    chunk.forEach(id => {
      pane(id).state = 'reconnecting'
      if (openedOnce) pane(id).gap = true
    })
  })
}

function markUnstreamed(entries, covered) {
  for (const ids of entries) {
    for (const id of ids) if (!covered.has(id) && panes[id]) panes[id].state = 'cached'
  }
}

function closeAllStreams() {
  const entries = [...sources.values()]
  for (const entry of entries) entry.source.close()
  sources.clear()
  markUnstreamed(entries.map(entry => entry.ids), new Set())
}

function connect() {
  closeAllStreams()
  for (const chunk of chunkIds(streamTargetIds.value, 4)) openStream(chunk)
}

function connectIfNeeded() {
  const desired = new Map(chunkIds(streamTargetIds.value, 4).map(chunk => [chunk.join('\u0000'), chunk]))
  const covered = new Set(streamTargetIds.value)
  const removed = []
  for (const [key, entry] of sources) {
    if (!desired.has(key)) { entry.source.close(); sources.delete(key); removed.push(entry.ids) }
  }
  markUnstreamed(removed, covered)
  for (const [key, chunk] of desired) if (!sources.has(key)) openStream(chunk)
}

async function loadDates(id) {
  const item = pane(id)
  const requestId = ++item.datesRequestId
  try { const result = await props.request(`/api/services/${encodeURIComponent(id)}/log-archives`); if (item.datesRequestId === requestId) { item.dates = result.dates ?? []; item.archiveListError = '' } }
  catch { if (item.datesRequestId === requestId) item.archiveListError = '读取归档列表失败' }
  finally { if (item.datesRequestId === requestId) item.datesLoaded = true }
}
function loadDatesIfNeeded(id) {
  if (!pane(id).datesLoaded) return loadDates(id)
  return Promise.resolve()
}
async function changeArchive(id, date) {
  const item = pane(id); item.archive = date; item.archiveError = ''; item.archiveLines = []
  const requestId = ++item.archiveRequestId
  if (!date) { item.truncated = false; return }
  try {
    const data = await props.request(`/api/services/${encodeURIComponent(id)}/log-archives/${encodeURIComponent(date)}`)
    if (item.archiveRequestId === requestId) { item.archiveLines = data.lines ?? []; item.truncated = data.truncated }
  } catch (error) { if (item.archiveRequestId === requestId) item.archiveError = error.message }
}
function openSettings(service) {
  const item = pane(service.id); item.draftLog = service.log ?? ''; item.draftMarker = service.rotationMarker ?? ''; item.settingError = ''; item.setting = true
}
async function saveSettings(service, useDefault = false) {
  const item = pane(service.id); item.settingError = ''
  try {
    await props.request(`/api/services/${encodeURIComponent(service.id)}/log-settings`, { method: 'PUT', body: JSON.stringify({ log: useDefault ? '' : item.draftLog.trim(), rotationMarker: item.draftMarker.trim() }) })
    item.setting = false; await changeArchive(service.id, ''); await loadDates(service.id); connect(); emit('settings-saved')
  } catch (error) { item.settingError = error.message }
}
function pause(id) { const item = pane(id); item.paused = !item.paused; if (item.paused) item.frozen = [...item.lines]; else latest(id) }
function latest(id) { const item = pane(id); item.follow = true; void nextTick(() => { const el = outputs[id]; if (el) { el.scrollTop = el.scrollHeight; item.scrollTop = el.scrollTop } }) }
function onScroll(id, event) { const el = event.target; const item = pane(id); item.follow = el.scrollHeight - el.scrollTop - el.clientHeight <= 24; item.scrollTop = el.scrollTop }
function displayInfo(id) {
  const item = pane(id)
  const source = item.archive ? item.archiveLines : item.paused ? item.frozen : item.lines
  const events = selectLogEvents(source, item.levelOnly)
  const lines = item.levelOnly ? events.flatMap(event => event.lines) : source
  return { events: events.length, lines: filterLogLines(lines, '', item.filter) }
}
function display(id) { return displayInfo(id).lines }
function displayCount(id) {
  const info = displayInfo(id)
  return info.events ? `${info.events} 处异常 · ${info.lines.length} 行` : `${info.lines.length} 行`
}
function cycleLevelOnly(id) {
  const item = pane(id)
  item.levelOnly = item.levelOnly === '' ? 'warn' : item.levelOnly === 'warn' ? 'error' : ''
}
function levelOnlyLabel(id) { return pane(id).levelOnly === 'error' ? '仅 ERROR' : 'ERROR/WARN' }
function levelOnlyTitle(id) {
  const mode = pane(id).levelOnly
  if (mode === 'error') return '当前仅显示 ERROR/FATAL 及完整堆栈；点击恢复全部日志'
  if (mode) return '当前显示 ERROR/WARN/FATAL 及完整堆栈；点击切换为仅 ERROR'
  return '点击筛选 ERROR/WARN/FATAL 并保留异常堆栈，再点一次只看 ERROR'
}
function logLevel(line) {
  if (/\b(FATAL|ERROR)\b/.test(line)) return 'error'
  if (/\bWARN\b/.test(line)) return 'warn'
  if (/\b(DEBUG|TRACE)\b/.test(line)) return 'debug'
  return 'info'
}
function lineSegments(line, keyword) {
  if (!keyword) return [{ text: line, match: false }]
  const lower = line.toLowerCase()
  const needle = keyword.toLowerCase()
  const parts = []
  let start = 0
  let index
  while ((index = lower.indexOf(needle, start)) !== -1) {
    if (index > start) parts.push({ text: line.slice(start, index), match: false })
    parts.push({ text: line.slice(index, index + needle.length), match: true })
    start = index + needle.length
  }
  if (start < line.length) parts.push({ text: line.slice(start), match: false })
  return parts
}
function paneState(id) {
  const item = pane(id)
  if (item.archive) return item.archiveError ? '读取异常' : '归档预览'
  if (item.problem) return '读取异常'
  if (item.state === 'live') return '实时连接'
  if (item.state === 'cached') return '本地缓存'
  return '连接中 / 重连中'
}
const hasExpandedPane = computed(() => Object.values(panes).some(item => item.expanded))
function syncFullscreenLock(value) { if (typeof document !== 'undefined') document.body.style.overflow = value ? 'hidden' : '' }
watch(hasExpandedPane, syncFullscreenLock)
function collapseExpanded() { for (const id of Object.keys(panes)) if (panes[id]?.expanded) panes[id].expanded = false }
function onKeydown(event) {
  if (event.key !== 'Escape') return
  if (typeof document !== 'undefined' && document.querySelector('[data-slot="dropdown-menu-content"]')) return
  collapseExpanded()
  tabMenu.value = null
}

watch(searchMode, value => { if (value) searchVisited.value = true })
watch(() => props.routeSearch ?? '', value => {
  if (value === lastWrittenSearch) return
  if (!value) applyDefaultRoute()
  else applyRoute(value)
  pruneMissing()
  syncMobile()
  for (const id of ids.value) void loadDatesIfNeeded(id)
  updateURL()
  connectIfNeeded()
})
watch(streamTargetIds, () => connectIfNeeded())
watch(services, () => {
  pruneMissing()
  if (!services.value.length) { mobilePane.value = ''; return }
  seedView(activeGroupId.value)
  syncMobile()
  for (const id of ids.value) void loadDatesIfNeeded(id)
  updateURL()
  connectIfNeeded()
})

onMounted(() => {
  if (props.groups.length) seedView(activeGroupId.value)
  pruneMissing()
  syncMobile()
  for (const id of ids.value) void loadDatesIfNeeded(id)
  updateURL()
  connect()
  window.addEventListener('keydown', onKeydown)
})
onBeforeUnmount(() => { closeAllStreams(); syncFullscreenLock(false); window.removeEventListener('keydown', onKeydown) })
</script>
<template>
  <main class="logs-workspace" aria-labelledby="workspace-title">
    <div class="logs-project-strip">
      <div class="logs-project-inline" role="group" aria-label="按项目筛选应用">
        <div class="logs-project-scroll">
          <button v-for="group in groups" :key="group.id" type="button" class="logs-project-tab" :class="{ 'is-active': activeGroupId === group.id }" :aria-pressed="activeGroupId === group.id" @click="selectProject(group.id)">
            <span>{{ group.name }}</span><small>{{ runningIn(group.services) }}/{{ (group.services ?? []).length }}</small>
          </button>
          <button type="button" class="logs-project-tab" :class="{ 'is-active': activeGroupId === ALL_GROUPS }" :aria-pressed="activeGroupId === ALL_GROUPS" title="在应用列表中显示全部项目的应用" @click="selectProject(ALL_GROUPS)">
            <span>全部项目</span><small>{{ runningIn(services) }}/{{ services.length }}</small>
          </button>
        </div>
      </div>
      <template v-if="!searchMode">
        <span class="logs-strip-divider" aria-hidden="true"></span>
        <label class="search-field logs-app-strip-search">
          <UiIcon name="search" :size="14" /><span class="sr-only">搜索当前项目应用</span>
          <input v-model="appSearch" type="search" placeholder="搜索应用" />
        </label>
        <div class="logs-app-strip-list" role="group" aria-label="当前项目应用">
          <button v-for="service in railServices" :key="service.id" type="button" class="logs-app-chip" :class="{ 'is-open': openIds.includes(service.id), 'is-active': activeTabId === service.id }" :aria-pressed="openIds.includes(service.id)" :title="service.name + (openIds.includes(service.id) ? '（已打开，点击聚焦）' : '（点击打开日志）')" @click="openApp(service.id)">
            <i class="logs-rail-dot" :class="'is-' + (service.status || 'unknown')"></i>
            <span>{{ service.name }}</span>
            <small v-if="activeGroupId === ALL_GROUPS" class="logs-app-chip-group">{{ service.groupName }}</small>
          </button>
          <span v-if="!railServices.length" class="logs-app-strip-empty">{{ appSearch ? '无匹配应用' : '暂无应用' }}</span>
        </div>
      </template>
      <span v-else class="logs-project-hint">切回实时日志不会丢失检索条件与结果</span>
      <Button variant="outline" size="sm" class="logs-mode-toggle" :aria-label="searchMode ? '实时日志' : '异常检索'" :title="searchMode ? '返回实时日志（检索条件与结果保留）' : '切换到异常检索（按时间范围检索历史日志）'" @click="searchMode = !searchMode">
        <UiIcon :name="searchMode ? 'terminal' : 'search'" :size="14" />{{ searchMode ? '实时日志' : '异常检索' }}
      </Button>
    </div>

    <div v-if="searchVisited" v-show="searchMode" class="logs-search-wrap">
      <LogSearchPanel :services="searchServices" :preferred-app="preferredSearchApp" :request="request" />
    </div>

    <div v-show="!searchMode" class="logs-realtime">
      <section class="logs-stage" aria-label="日志查看区">
        <div class="logs-open-tabs" title="标签跨项目常驻；右键标签可开启后台持续跟踪">
          <div class="logs-open-tabs-scroll" role="tablist" aria-label="已打开日志标签">
            <div v-for="service in openServices" :key="service.id" class="logs-open-tab" :class="{ 'is-active': service.id === activeTabId, 'is-visible': ids.includes(service.id) }" @contextmenu.prevent="openTabMenu($event, service.id)">
              <button type="button" role="tab" :aria-selected="service.id === activeTabId" class="logs-open-tab-main" :title="(service.groupName ? service.groupName + ' / ' : '') + service.name + (ids.includes(service.id) ? ' · 正在实时显示 · 右键更多操作' : ' · 未在窗格中显示 · 点击显示，右键可设后台跟踪')" @click="focusTab(service.id)">
                <i class="logs-tab-dot" :class="{ 'is-live': tabIsLive(service.id), 'is-warn': pane(service.id).state === 'reconnecting' }"></i>
                <span v-if="showGroupPrefix" class="logs-tab-group">{{ service.groupName }}</span><span v-if="showGroupPrefix" class="logs-tab-sep">/</span><span class="logs-tab-name">{{ service.name }}</span>
                <small v-if="tabBadge(service.id)" class="logs-tab-badge">{{ tabBadge(service.id) }}</small>
              </button>
              <button type="button" class="logs-open-tab-close" :aria-label="'关闭 ' + service.name + ' 日志标签'" title="关闭标签" @click="closeOpenTab(service.id)"><UiIcon name="close" :size="12" /></button>
            </div>
            <span v-if="!openServices.length" class="logs-open-tabs-empty">还没有打开的日志，点击上方应用即可加入。</span>
          </div>
          <div class="logs-tabs-actions">
            <span class="logs-stage-meta">已开 {{ openServices.length }} · 显示 {{ selected.length }}</span>
            <div class="logs-layout-switch" role="group" aria-label="日志窗格布局">
              <button v-for="item in [{ id: 'single', label: '单窗格' }, { id: 'dual', label: '双栏' }, { id: 'grid', label: '2×2' }]" :key="item.id" type="button" :class="{ 'is-active': layout === item.id }" :aria-pressed="layout === item.id" @click="setLayout(item.id)">{{ item.label }}</button>
            </div>
            <Button v-if="currentProjectOpenCount" variant="ghost" size="sm" @click="clearProjectTabs">关闭本项目标签</Button>
          </div>
        </div>

        <p v-if="selected.length !== ids.length" class="form-error">部分应用不存在，已保留其余日志标签。</p>
        <div v-if="selected.length" class="logs-grid" :class="gridClasses">
          <section v-for="service in selected" :key="service.id" class="logs-pane" :class="{ 'logs-pane-mobile-active': mobilePane === service.id, 'logs-pane-expanded': pane(service.id).expanded, 'logs-pane-focused': service.id === activeTabId }" @mousedown="setActivePane(service.id)">
            <header class="logs-pane-header" @dblclick="event => { if (!event.target.closest('button, input')) pane(service.id).expanded = !pane(service.id).expanded }">
              <UiIcon class="logs-pane-icon" name="terminal" :size="15" />
              <strong :title="service.name">{{ service.name }}</strong>
              <span v-if="showGroupPrefix" class="logs-pane-group">{{ service.groupName }}</span>
              <span v-if="pane(service.id).expanded" class="logs-fullscreen-hint">按 Esc 退出全屏</span>
              <span class="logs-pane-state" :class="{ 'logs-state-live': tabIsLive(service.id) }">{{ paneState(service.id) }}</span>
              <span class="logs-pane-count" :title="pane(service.id).levelOnly ? '筛选后的异常事件与行数（含完整堆栈）' : pane(service.id).filter ? '筛选后的行数' : '已加载行数'">{{ displayCount(service.id) }}</span>
              <div class="logs-pane-head-tools">
                <Button variant="ghost" size="sm" class="level-filter-btn" :class="{ 'is-active': pane(service.id).wrap }" :aria-pressed="pane(service.id).wrap" title="切换自动换行" @click="pane(service.id).wrap = !pane(service.id).wrap">自动换行</Button>
                <Button v-if="!pane(service.id).archive" variant="ghost" size="sm" :title="pane(service.id).paused ? '继续接收滚动' : '暂停滚动查看'" @click="pause(service.id)">{{ pane(service.id).paused ? '继续' : '暂停' }}</Button>
                <Button variant="ghost" size="sm" class="level-filter-btn" :class="{ 'is-active': pane(service.id).levelOnly, 'is-error-only': pane(service.id).levelOnly === 'error' }" :aria-pressed="!!pane(service.id).levelOnly" :title="levelOnlyTitle(service.id)" @click="cycleLevelOnly(service.id)">{{ levelOnlyLabel(service.id) }}</Button>
                <Button v-if="!pane(service.id).follow && !pane(service.id).archive" variant="ghost" size="icon-sm" class="logs-head-icon" aria-label="回到最新" title="回到最新" @click="latest(service.id)"><UiIcon name="down" :size="14" /></Button>
                <input v-model="pane(service.id).filter" class="logs-head-filter" type="search" placeholder="筛选日志" aria-label="搜索已加载日志" />
                <DropdownMenu>
                  <template #trigger>
                    <Button variant="ghost" size="icon-sm" class="logs-head-icon" :aria-label="service.name + '更多日志工具'" title="归档与路径设置"><UiIcon name="more" :size="15" /></Button>
                  </template>
                  <template #default="{ afterClose }">
                    <div class="logs-more-panel">
                      <label class="logs-more-field"><span>日志来源</span><select :value="pane(service.id).archive" aria-label="日志来源和归档日期" @change="changeArchive(service.id, $event.target.value)"><option value="">实时日志</option><option v-for="date in pane(service.id).dates" :key="date">{{ date }}</option></select></label>
                      <div class="dropdown-divider" role="separator"></div>
                      <DropdownMenuItem @select="afterClose(() => openSettings(service))">日志路径设置</DropdownMenuItem>
                    </div>
                  </template>
                </DropdownMenu>
                <Button variant="ghost" size="icon-sm" class="logs-head-icon" :aria-label="pane(service.id).expanded ? '退出全屏' : '全屏显示日志'" :title="pane(service.id).expanded ? '退出全屏（Esc）' : '全屏显示（Esc 退出，双击标题栏也可切换）'"
                  :aria-pressed="pane(service.id).expanded" @click="pane(service.id).expanded = !pane(service.id).expanded">
                  <UiIcon :name="pane(service.id).expanded ? 'minimize' : 'maximize'" :size="14" />
                </Button>
                <Button variant="ghost" size="icon-sm" class="logs-head-icon" :aria-label="'关闭 ' + service.name + ' 窗格'" title="关闭该日志标签" @click="closeOpenTab(service.id)">
                  <UiIcon name="close" :size="15" />
                </Button>
              </div>
            </header>
            <form v-if="pane(service.id).setting" class="log-settings-inline" @submit.prevent="saveSettings(service)"><label>日志路径 <input v-model="pane(service.id).draftLog" /></label><label>轮转标记 <input v-model="pane(service.id).draftMarker" /></label><span v-if="pane(service.id).settingError" class="form-error">{{ pane(service.id).settingError }}</span><button v-if="service.managementMode === 'builtin'" type="button" @click="saveSettings(service, true)">使用默认路径</button><button type="button" @click="pane(service.id).setting = false">取消</button><button type="submit">保存</button></form>
            <p v-if="pane(service.id).gap" class="archive-note">连接曾中断，缓存期间可能有缺口。<button type="button" class="clear-filters" @click="reloadLog(service.id)">重新拉取最新日志</button></p><p v-if="pane(service.id).archive ? pane(service.id).archiveError : pane(service.id).problem" class="form-error">{{ pane(service.id).archive ? pane(service.id).archiveError : pane(service.id).problem }}</p><p v-if="pane(service.id).archiveListError" class="form-error">{{ pane(service.id).archiveListError }}</p><p v-if="pane(service.id).truncated && pane(service.id).archive" class="archive-note">归档预览已截断。</p>
            <pre :ref="setOutputRef(service.id)" class="logs-output" tabindex="0" role="region" :aria-label="service.name + '日志内容'" :class="{ wrapped: pane(service.id).wrap }" @scroll.passive="onScroll(service.id, $event)"><code><span v-for="(line, lineIndex) in display(service.id)" :key="lineIndex" class="log-line" :class="['log-' + logLevel(line), { 'log-stack': pane(service.id).levelOnly && isLogContinuation(line) }]"><template v-for="(part, partIndex) in lineSegments(line, pane(service.id).filter)" :key="partIndex"><mark v-if="part.match">{{ part.text }}</mark><template v-else>{{ part.text }}</template></template>{{ '\n' }}</span></code></pre>
          </section>
        </div>
        <div v-else class="logs-empty">
          <div class="empty-icon"><UiIcon name="terminal" :size="22" /></div>
          <strong>选择应用查看日志</strong>
          <p>点击顶部应用标签即可打开日志；已打开的标签在其他项目下也不会被关闭。</p>
        </div>
      </section>
    </div>

    <Teleport to="body">
      <template v-if="tabMenu">
        <div class="logs-menu-mask" @click="tabMenu = null" @contextmenu.prevent="tabMenu = null"></div>
        <div class="logs-tab-menu" role="menu" aria-label="日志标签操作" :style="{ left: tabMenu.x + 'px', top: tabMenu.y + 'px' }">
          <button type="button" role="menuitem" @click="openApp(tabMenu.id); tabMenu = null">在窗格中显示</button>
          <button type="button" role="menuitemcheckbox" :aria-checked="trackIds.includes(tabMenu.id)" :disabled="!trackIds.includes(tabMenu.id) && trackIds.length >= MAX_BACKGROUND_TRACKS" @click="toggleTrack(tabMenu.id)">
            <span>后台持续跟踪</span><small>{{ trackIds.includes(tabMenu.id) ? '已开启' : trackIds.length >= MAX_BACKGROUND_TRACKS ? '已满' : '开启' }}</small>
          </button>
          <div class="dropdown-divider" role="separator"></div>
          <button type="button" role="menuitem" @click="closeOpenTab(tabMenu.id)">关闭标签</button>
          <button type="button" role="menuitem" :disabled="openIds.length <= 1" @click="closeOtherTabs(tabMenu.id)">关闭其他标签</button>
        </div>
      </template>
    </Teleport>
  </main>
</template>
