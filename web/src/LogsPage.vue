<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { PopoverContent, PopoverPortal, PopoverRoot, PopoverTrigger } from 'reka-ui'
import Button from './components/ui/Button.vue'
import UiIcon from './UiIcon.vue'
import LogSearchPanel from './LogSearchPanel.vue'
const searchMode = ref(false)
import { logSelection } from './domain.js'

const emit = defineEmits(['settings-saved'])
const props = defineProps({ groups: { type: Array, required: true }, request: { type: Function, required: true } })
const ids = ref(logSelection(window.location.search))
const panes = reactive({})
const mobilePane = ref('')
const searchApps = ref('')
let source
let connectedKey = ''
const outputs = {}
let connectedBefore = false
const services = computed(() => props.groups.flatMap(group => (group.services ?? []).map(service => ({ ...service, groupName: group.name }))))
const available = computed(() => services.value.filter(service => `${service.name} ${service.id} ${service.groupName}`.toLowerCase().includes(searchApps.value.toLowerCase())))
const validIds = computed(() => ids.value.filter(id => services.value.some(service => service.id === id)))
const selected = computed(() => validIds.value.map(id => services.value.find(service => service.id === id)))
function pane(id) {
  return panes[id] ??= reactive({ lines: [], lineBytes: 0, scrollPending: false, paused: false, frozen: [], filter: '', wrap: false, state: 'connecting', problem: '', archive: '', archiveRequestId: 0, dates: [], datesLoaded: false, datesRequestId: 0, expanded: false, gap: false, archiveLines: [], archiveError: '', archiveListError: '', truncated: false, follow: true, setting: false, draftLog: '', draftMarker: '', settingError: '' })
}
function updateURL() {
  // The registered applications arrive asynchronously; keep the address from the share link
  // until the list is available instead of replacing it with an empty selection.
  if (ids.value.length && !services.value.length) return
  const url = new URL(window.location.href); url.pathname = '/logs'; url.search = ''
  for (const id of validIds.value) url.searchParams.append('app', id)
  if (`${url.pathname}${url.search}` !== `${window.location.pathname ?? ''}${window.location.search ?? ''}`) window.history.replaceState({}, '', url)
}
// A registered application can be removed while its id is still in the address.
// Drop it so one stale id cannot fail the shared stream and blank every pane.
function pruneMissing() {
  if (!services.value.length) return
  if (validIds.value.length !== ids.value.length || validIds.value.some((id, index) => id !== ids.value[index])) ids.value = validIds.value
}
function toggle(id) {
  if (ids.value.includes(id)) { ids.value = ids.value.filter(value => value !== id); return }
  pruneMissing()
  if (validIds.value.length >= 4) return
  ids.value = [...ids.value, id]
}
function connect() {
  source?.close(); source = undefined
  if (searchMode.value) return
  connectedKey = validIds.value.join(',')
  if (!validIds.value.length) return
  const params = new URLSearchParams(); validIds.value.forEach(id => params.append('app', id))
  const current = new EventSource(`/api/logs/stream?${params}`, { withCredentials: true }); source = current
  current.addEventListener('open', () => { if (source !== current) return; if (connectedBefore) validIds.value.forEach(id => { pane(id).gap = true }); connectedBefore = true })
  for (const type of ['snapshot', 'line', 'file-status']) current.addEventListener(type, event => {
    if (source !== current) return
    let payload; try { payload = JSON.parse(event.data) } catch { return }
    if (!ids.value.includes(payload.serviceId)) return
    const item = pane(payload.serviceId); item.state = 'live'
    if (type === 'snapshot') {
      item.lines = (payload.lines ?? []).map(String)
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
        if (el && !item.paused && !item.archive && item.follow) el.scrollTop = el.scrollHeight
      })
    }
  })
  current.addEventListener('error', () => { if (source === current) validIds.value.forEach(id => { pane(id).state = 'reconnecting'; if (connectedBefore) pane(id).gap = true }) })
}
// Reuse the live stream while the visible selection is unchanged, so a background refresh of
// the application list does not reset every pane.
function connectIfNeeded() {
  if (source && connectedKey === validIds.value.join(',')) return
  connect()
}
async function loadDates(id) {
  const item = pane(id)
  const requestId = ++item.datesRequestId
  try { const result = await props.request(`/api/services/${encodeURIComponent(id)}/log-archives`); if (item.datesRequestId === requestId) { item.dates = result.dates ?? []; item.archiveListError = '' } }
  catch { if (item.datesRequestId === requestId) item.archiveListError = '读取归档列表失败' }
  finally { if (item.datesRequestId === requestId) item.datesLoaded = true }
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
    await props.request(`/api/services/${encodeURIComponent(service.id)}/log-settings`, { method:'PUT', body:JSON.stringify({ log:useDefault ? '' : item.draftLog.trim(), rotationMarker:item.draftMarker.trim() }) })
    item.setting = false; await changeArchive(service.id, ''); await loadDates(service.id); connect(); emit('settings-saved')
  } catch (error) { item.settingError = error.message }
}
function pause(id) { const item = pane(id); item.paused = !item.paused; if (item.paused) item.frozen = [...item.lines]; else latest(id) }
function latest(id) { pane(id).follow = true; void nextTick(() => { const el = outputs[id]; if (el) el.scrollTop = el.scrollHeight }) }
function onScroll(id, event) { const el = event.target; pane(id).follow = el.scrollHeight - el.scrollTop - el.clientHeight <= 24 }
function display(id) { const item = pane(id); const lines = item.archive ? item.archiveLines : item.paused ? item.frozen : item.lines; return item.filter ? lines.filter(line => line.toLowerCase().includes(item.filter.toLowerCase())) : lines }
function displayText(id) { const lines = display(id); return lines.length ? lines.join('\n') + '\n' : '' }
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
function paneState(id) { const item = pane(id); if (item.archive) return item.archiveError ? '读取异常' : '归档预览'; if (item.problem) return '读取异常'; return item.state === 'live' ? '实时连接' : '连接中 / 重连中' }
watch(ids, () => {
  pruneMissing(); updateURL(); mobilePane.value = validIds.value[0] ?? ''
  validIds.value.forEach(id => { pane(id); if (!pane(id).datesLoaded) void loadDates(id) })
  connectIfNeeded()
})
// The application list can load after this page or change while it is open. Keep the address,
// the panes and the live stream in sync without touching a pane that still has a valid app.
watch(services, () => {
  const before = ids.value.join(',')
  pruneMissing(); updateURL()
  if (ids.value.join(',') !== before) return
  if (!validIds.value.length) { mobilePane.value = ''; return }
  if (!selected.value.some(service => service.id === mobilePane.value)) mobilePane.value = validIds.value[0] ?? ''
  validIds.value.forEach(id => { pane(id); if (!pane(id).datesLoaded) void loadDates(id) })
  connectIfNeeded()
})
function collapseExpanded() {
  for (const id of Object.keys(panes)) if (panes[id]?.expanded) panes[id].expanded = false
}
function onKeydown(event) {
  if (event.key === 'Escape') collapseExpanded()
}
watch(searchMode, () => connect())
onMounted(() => { pruneMissing(); updateURL(); validIds.value.forEach(id => { pane(id); void loadDates(id) }); mobilePane.value = validIds.value[0] ?? ''; connect(); window.addEventListener('keydown', onKeydown) })
onBeforeUnmount(() => { source?.close(); window.removeEventListener('keydown', onKeydown) })
</script>
<template>
  <main class="logs-workspace" aria-labelledby="workspace-title">
    <Teleport defer to="#workspace-actions">
      <PopoverRoot v-if="!searchMode">
        <PopoverTrigger as-child>
          <Button variant="outline" size="sm">
            <UiIcon name="plus" :size="15" />选择应用
            <span class="logs-count">{{ selected.length }} / 4</span>
            <UiIcon name="down" :size="13" />
          </Button>
        </PopoverTrigger>
        <PopoverPortal>
          <PopoverContent class="logs-picker" align="end" :side-offset="6" :collision-padding="12">
            <label class="search-field">
              <UiIcon name="search" :size="16" /><span class="sr-only">搜索应用或业务组</span>
              <input v-model="searchApps" type="search" placeholder="搜索应用或业务组" />
            </label>
            <div class="logs-picker-head">
              <span>最多同时查看 4 个应用 · 已选 {{ selected.length }}</span>
              <button type="button" :disabled="!selected.length" @click="ids = []">清空</button>
            </div>
            <div v-if="available.length" class="logs-picker-list" role="group" aria-label="最多选择四个应用">
              <label v-for="service in available" :key="service.id">
                <input type="checkbox" :checked="ids.includes(service.id)" :disabled="validIds.length >= 4 && !ids.includes(service.id)" @change="toggle(service.id)" />
                <span><strong>{{ service.name }}</strong><small>{{ service.groupName }}</small></span>
              </label>
            </div>
            <p v-else class="field-hint">{{ services.length ? '没有找到匹配的应用。' : '暂无已登记的应用。' }}</p>
          </PopoverContent>
        </PopoverPortal>
      </PopoverRoot>
    </Teleport>
    <div class="logs-mode-tabs"><Button :variant="searchMode ? 'outline' : 'default'" @click="searchMode = false">实时日志</Button><Button :variant="searchMode ? 'default' : 'outline'" @click="searchMode = true">异常检索</Button><span class="logs-mode-hint">{{ searchMode ? '按时间范围检索单个应用 · 单次最多 7 天' : '最多同时查看 4 个应用 · 支持实时流与按日期归档回看' }}</span></div>
    <LogSearchPanel v-if="searchMode" :services="services" :request="request" />
    <template v-else>
    <p v-if="selected.length !== ids.length" class="form-error">部分应用不存在，请在地址中移除后重试。</p>
    <div class="logs-mobile-tabs"><button v-for="service in selected" :key="service.id" type="button" :aria-pressed="mobilePane === service.id" @click="mobilePane = service.id">{{ service.name }}</button></div>
    <div v-if="selected.length" class="logs-grid" :class="{ 'logs-grid-single': selected.length === 1 }">
      <section v-for="service in selected" :key="service.id" class="logs-pane" :class="{ 'logs-pane-mobile-active': mobilePane === service.id, 'logs-pane-expanded': pane(service.id).expanded }">
        <header class="logs-pane-header">
          <UiIcon class="logs-pane-icon" name="terminal" :size="16" />
          <strong :title="service.name">{{ service.name }}</strong>
          <span class="logs-pane-count" :title="pane(service.id).filter ? '筛选后的行数' : '已加载行数'">{{ display(service.id).length }} 行</span>
          <span class="logs-pane-state" :class="{ 'logs-state-live': !pane(service.id).archive && !pane(service.id).problem && pane(service.id).state === 'live' }">{{ paneState(service.id) }}</span>
          <Button variant="ghost" size="icon-sm" aria-label="日志路径" title="日志路径" @click="openSettings(service)">
            <UiIcon name="settings" :size="15" />
          </Button>
          <Button variant="ghost" size="icon-sm" :aria-label="pane(service.id).expanded ? '还原日志窗格' : '放大日志窗格'" :title="pane(service.id).expanded ? '还原' : '放大'"
            :aria-pressed="pane(service.id).expanded" @click="pane(service.id).expanded = !pane(service.id).expanded">
            <UiIcon :name="pane(service.id).expanded ? 'minimize' : 'maximize'" :size="15" />
          </Button>
          <Button variant="ghost" size="icon-sm" :aria-label="'关闭 ' + service.name" title="关闭" @click="toggle(service.id)">
            <UiIcon name="close" :size="16" />
          </Button>
        </header>
        <form v-if="pane(service.id).setting" class="log-settings-inline" @submit.prevent="saveSettings(service)"><label>日志路径 <input v-model="pane(service.id).draftLog" /></label><label>轮转标记 <input v-model="pane(service.id).draftMarker" /></label><span v-if="pane(service.id).settingError" class="form-error">{{ pane(service.id).settingError }}</span><button v-if="service.managementMode === 'builtin'" type="button" @click="saveSettings(service, true)">使用默认路径</button><button type="button" @click="pane(service.id).setting = false">取消</button><button type="submit">保存</button></form>
        <div class="logs-pane-tools">
          <select :value="pane(service.id).archive" aria-label="日志来源和归档日期" @change="changeArchive(service.id, $event.target.value)">
            <option value="">实时日志</option>
            <option v-for="date in pane(service.id).dates" :key="date">{{ date }}</option>
          </select>
          <Button v-if="!pane(service.id).archive" variant="ghost" size="sm" @click="pause(service.id)">{{ pane(service.id).paused ? '继续' : '暂停' }}</Button>
          <label><input v-model="pane(service.id).wrap" type="checkbox" />换行</label>
          <Button v-if="!pane(service.id).follow && !pane(service.id).archive" variant="ghost" size="sm" @click="latest(service.id)">回到最新</Button>
          <input v-model="pane(service.id).filter" type="search" placeholder="筛选日志" aria-label="搜索已加载日志" />
        </div>
        <p v-if="pane(service.id).gap" class="archive-note">连接已重置，期间日志可能有缺口。</p><p v-if="pane(service.id).archive ? pane(service.id).archiveError : pane(service.id).problem" class="form-error">{{ pane(service.id).archive ? pane(service.id).archiveError : pane(service.id).problem }}</p><p v-if="pane(service.id).archiveListError" class="form-error">{{ pane(service.id).archiveListError }}</p><p v-if="pane(service.id).truncated && pane(service.id).archive" class="archive-note">归档预览已截断。</p>
        <pre :ref="el => outputs[service.id] = el" class="logs-output" tabindex="0" role="region" :aria-label="service.name + '日志内容'" :class="{ wrapped: pane(service.id).wrap }" @scroll.passive="onScroll(service.id, $event)"><code><span v-for="(line, lineIndex) in display(service.id)" :key="lineIndex" class="log-line" :class="'log-' + logLevel(line)"><template v-for="(part, partIndex) in lineSegments(line, pane(service.id).filter)" :key="partIndex"><mark v-if="part.match">{{ part.text }}</mark><template v-else>{{ part.text }}</template></template>{{ '\n' }}</span></code></pre>
      </section>
    </div>
    <div v-else-if="!ids.length" class="logs-empty">
      <div class="empty-icon"><UiIcon name="terminal" :size="22" /></div>
      <strong>选择应用查看日志</strong>
      <p>在右上角点击「选择应用」，最多同时查看 4 个应用的实时日志；需要按时间范围排查报错时，切换到「异常检索」。</p>
    </div>
    </template>
  </main>
</template>
