<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import Badge from './components/ui/Badge.vue'
import Button from './components/ui/Button.vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({ request: { type: Function, required: true } })
const endpoint = '/api/tcp-monitors'
const monitors = ref(null)
const loading = ref(false)
const listError = ref('')
const mutationError = ref('')
const editing = ref(null)
const removing = ref(null)
const draft = ref(null)
const saving = ref(false)
const statusLabels = { pending: '等待探测', up: '可连接', down: '连接失败', paused: '已暂停' }
const statusTones = { pending: 'state-unknown', up: 'state-running', down: 'monitor-down' }
const timeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' })
const stateFilter = ref('')
const visibleMonitors = computed(() => (monitors.value ?? []).filter(monitor =>
  !stateFilter.value || (stateFilter.value === 'waiting' ? ['pending', 'paused'].includes(monitor.state) : monitor.state === stateFilter.value)))
const overviewStats = computed(() => {
  const list = monitors.value ?? []
  const count = (...states) => list.filter(monitor => states.includes(monitor.state)).length
  return [
    { id: 'up', label: '可连接', sub: '最近一次探测成功', value: count('up'), tone: 'is-running' },
    { id: 'down', label: '连接失败', sub: '请检查目标地址与网络', value: count('down'), tone: 'is-danger' },
    { id: 'waiting', label: '等待 / 已暂停', sub: '尚未返回结果或已暂停', value: count('pending', 'paused'), tone: 'is-unknown' },
  ]
})
function relativeTime(value) {
  const diff = Date.now() - Date.parse(value)
  if (!Number.isFinite(diff)) return String(value)
  if (diff < 60000) return `${Math.max(0, Math.floor(diff / 1000))} 秒前`
  if (diff < 3600000) return `${Math.floor(diff / 60000)} 分钟前`
  return timeFormat.format(new Date(value))
}
let refreshRequest
let refreshTimer
let disposed = false

function stopRefresh() {
  refreshRequest?.abort()
  refreshRequest = undefined
  loading.value = false
}

async function refresh() {
  if (disposed || refreshRequest || saving.value) return
  const request = new AbortController()
  refreshRequest = request
  loading.value = true
  try {
    const data = await props.request(endpoint, { signal: request.signal })
    if (refreshRequest !== request) return
    monitors.value = data.monitors
    listError.value = ''
  } catch (error) {
    if (refreshRequest === request) listError.value = error.message
  } finally {
    if (refreshRequest === request) {
      refreshRequest = undefined
      loading.value = false
    }
  }
}

function syncVisibility() {
  window.clearInterval(refreshTimer)
  if (document.hidden) {
    stopRefresh()
    return
  }
  void refresh()
  refreshTimer = window.setInterval(refresh, 10000)
}

onMounted(() => {
  document.addEventListener('visibilitychange', syncVisibility)
  syncVisibility()
})
onBeforeUnmount(() => {
  disposed = true
  document.removeEventListener('visibilitychange', syncVisibility)
  window.clearInterval(refreshTimer)
  stopRefresh()
})

function openForm(monitor) {
  editing.value = monitor ?? null
  draft.value = monitor
    ? { name: monitor.name, address: monitor.address, intervalSeconds: monitor.intervalSeconds }
    : { name: '', address: '', intervalSeconds: 60 }
  mutationError.value = ''
}

function closeDialog() {
  draft.value = null
  removing.value = null
  mutationError.value = ''
}

async function mutate(path, method, body) {
  if (saving.value) return
  stopRefresh()
  saving.value = true
  mutationError.value = ''
  try {
    await props.request(path, { method, ...(body && { body: JSON.stringify(body) }) })
    closeDialog()
  } catch (error) {
    mutationError.value = error.message
  } finally {
    saving.value = false
    await refresh()
  }
}

function save() {
  return editing.value
    ? mutate(`${endpoint}/${editing.value.id}`, 'PUT', draft.value)
    : mutate(endpoint, 'POST', draft.value)
}

function setEnabled(monitor) {
  return mutate(`${endpoint}/${monitor.id}`, 'PATCH', { enabled: !monitor.enabled })
}

function confirmRemove(monitor) {
  removing.value = monitor
  mutationError.value = ''
}
</script>

<template>
  <main class="workspace-main" aria-labelledby="workspace-title">
    <Teleport defer to="#workspace-actions">
      <Button variant="outline" size="sm" :disabled="loading || saving" @click="refresh">
        <UiIcon name="refresh" :size="15" />刷新结果
      </Button>
      <Button size="sm" :disabled="saving" @click="openForm()"><UiIcon name="plus" :size="16" />新增监测</Button>
    </Teleport>

    <p v-if="listError" class="form-error" role="alert">读取监测结果失败。{{ listError }}</p>
    <p v-if="mutationError && !draft && !removing" class="form-error" role="alert">{{ mutationError }}</p>
    <section v-if="monitors && monitors.length" class="overview-strip" aria-label="探测结果概览">
      <div class="overview-intro">
        <strong>探测概览</strong>
        <small>{{ monitors.length }} 个监测项 · 每 10 秒自动刷新</small>
      </div>
      <button v-for="item in overviewStats" :key="item.id" type="button" class="overview-item"
        :class="[item.tone, { 'has-zero': item.value === 0 }]" :aria-pressed="stateFilter === item.id"
        @click="stateFilter = stateFilter === item.id ? '' : item.id">
        <span class="overview-num">{{ item.value }}</span>
        <span class="overview-text"><span class="overview-label">{{ item.label }}</span><span class="overview-sub">{{ item.sub }}</span></span>
      </button>
    </section>
    <section class="inventory" aria-label="TCP 监测项">
      <div class="card-head">
        <div>
          <h2>监测结果</h2>
          <p>对登记的主机和端口做 TCP 连通性探测。</p>
        </div>
        <span v-if="monitors" class="card-head-meta">{{ stateFilter ? `显示 ${visibleMonitors.length} / ${monitors.length} 个监测项` : `共 ${monitors.length} 个监测项` }}</span>
      </div>
      <p v-if="!monitors && loading" class="inventory-empty" role="status">正在读取监测项…</p>
      <div v-else-if="monitors && !monitors.length" class="inventory-empty">
        <div class="empty-icon"><UiIcon name="activity" :size="25" /></div>
        <h2>暂无监测项</h2>
        <p>新增一个主机和端口开始监测，例如 redis.internal:6379。</p>
      </div>
      <div v-else-if="monitors && !visibleMonitors.length" class="inventory-empty">
        <div class="empty-icon"><UiIcon name="search" :size="22" /></div>
        <h2>没有符合条件的监测项</h2>
        <p>再次点击上方已选中的统计项即可取消筛选。</p>
      </div>
      <div v-else-if="monitors" class="monitor-table-wrap" role="region" aria-label="监测结果" tabindex="0">
        <table class="application-table monitor-table">
          <thead>
            <tr>
              <th scope="col">监测项</th><th scope="col">状态</th><th scope="col">探测间隔</th>
              <th scope="col">最近探测</th><th scope="col">耗时</th><th scope="col">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="monitor in visibleMonitors" :key="monitor.id" class="app-row">
              <th scope="row" class="monitor-target"><strong>{{ monitor.name }}</strong><code>{{ monitor.address }}</code></th>
              <td>
                <Badge class="state-badge" :class="statusTones[monitor.state]">{{ statusLabels[monitor.state] }}</Badge>
                <p v-if="monitor.error && monitor.state === 'down'" class="monitor-result-error">{{ monitor.error }}</p>
              </td>
              <td>{{ monitor.intervalSeconds }} 秒</td>
              <td><time v-if="monitor.checkedAt" :datetime="monitor.checkedAt" :title="timeFormat.format(new Date(monitor.checkedAt))">{{ relativeTime(monitor.checkedAt) }}</time><span v-else>—</span></td>
              <td>{{ monitor.elapsedMs == null ? '—' : `${monitor.elapsedMs} ms` }}</td>
              <td>
                <div class="row-actions">
                  <Button variant="ghost" size="sm" :disabled="saving" :aria-label="'编辑 ' + monitor.name" @click="openForm(monitor)">编辑</Button>
                  <Button variant="ghost" size="sm" :disabled="saving" :aria-label="(monitor.enabled ? '暂停 ' : '恢复 ') + monitor.name" @click="setEnabled(monitor)">{{ monitor.enabled ? '暂停' : '恢复' }}</Button>
                  <Button variant="ghost" size="sm" :disabled="saving" :aria-label="'删除 ' + monitor.name" @click="confirmRemove(monitor)">删除</Button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <OpsDialog v-if="draft" labelledby="tcp-monitor-form-title" :busy="saving" @close="closeDialog">
      <section class="modal-section">
        <h2 id="tcp-monitor-form-title">{{ editing ? '编辑监测' : '新增监测' }}</h2>
        <form class="create-form" aria-labelledby="tcp-monitor-form-title" @submit.prevent="save">
          <label for="tcp-monitor-name">名称</label>
          <input id="tcp-monitor-name" v-model="draft.name" name="name" maxlength="80" required autofocus>
          <label for="tcp-monitor-address">TCP 地址</label>
          <input id="tcp-monitor-address" v-model="draft.address" class="path-input" name="address" maxlength="300" required
            autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby="tcp-monitor-address-hint">
          <p id="tcp-monitor-address-hint" class="field-hint">格式为主机名或 IP 加端口，例如 redis.internal:6379 或 [::1]:6379。</p>
          <label for="tcp-monitor-interval">探测间隔（秒）</label>
          <input id="tcp-monitor-interval" v-model.number="draft.intervalSeconds" name="intervalSeconds" required type="number"
            min="15" max="9223372036" step="1" aria-describedby="tcp-monitor-interval-hint">
          <p id="tcp-monitor-interval-hint" class="field-hint">至少 15 秒，从上一次探测结束后开始计时。</p>
          <p v-if="mutationError" class="form-error" role="alert">{{ mutationError }}</p>
          <div class="modal-actions">
            <Button variant="outline" :disabled="saving" @click="closeDialog">取消</Button>
            <Button type="submit" :disabled="saving">{{ saving ? '保存中…' : '保存' }}</Button>
          </div>
        </form>
      </section>
    </OpsDialog>

    <OpsDialog v-if="removing" labelledby="tcp-monitor-remove-title" :busy="saving" @close="closeDialog">
      <section class="modal-section">
        <h2 id="tcp-monitor-remove-title">删除监测项</h2>
        <p class="confirm-copy">删除「{{ removing.name }}」后将停止探测 {{ removing.address }}。</p>
        <p v-if="mutationError" class="form-error" role="alert">{{ mutationError }}</p>
        <div class="modal-actions">
          <Button variant="outline" :disabled="saving" autofocus @click="closeDialog">取消</Button>
          <Button class="button-danger" :disabled="saving" @click="mutate(`${endpoint}/${removing.id}`, 'DELETE')">删除监测</Button>
        </div>
      </section>
    </OpsDialog>
  </main>
</template>

<style scoped>
.monitor-table-wrap { overflow-x: auto; }
.inventory-empty { border-top: 0; }
.inventory-empty h2 { color: var(--ink); font-size: 15px; font-weight: 680; }
.monitor-table { table-layout: auto; min-width: 730px; }
.monitor-table th[scope="row"] { padding: 10px 16px 10px 18px; text-align: left; overflow-wrap: anywhere; }
.monitor-table th:last-child, .monitor-table td:last-child { text-align: right; }
.monitor-table .row-actions .ui-button { padding-inline: 5px; color: var(--accent); }
.monitor-table .row-actions .ui-button:last-child { color: var(--danger); }
.monitor-target { max-width: 290px; }
.monitor-target code { display: block; margin-top: 3px; color: var(--muted); font-size: 11px; font-weight: 400; }
.monitor-result-error { max-width: 240px; margin: 4px 0 0; color: var(--danger); overflow-wrap: anywhere; }
.monitor-down { color: var(--danger); background: var(--danger-soft); }
.monitor-table time, .monitor-table td:nth-child(3), .monitor-table td:nth-child(5) { white-space: nowrap; font-variant-numeric: tabular-nums; }
</style>
