<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { actionLabel, activityJobPath, formatJobTime, isJobResultUnconfirmed, isTerminalJobState, jobStateLabel } from './domain.js'
import NativeSelect from './components/ui/NativeSelect.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({
  jobs: { type: Array, required: true },
  serviceNames: { type: Map, required: true },
  selectedJobId: String,
  loading: Boolean,
  error: String,
})
const emit = defineEmits(['navigate', 'refresh'])
const appFilter = ref('')
const resultFilter = ref('')
const detailHeading = ref(null)
const jobClock = ref(Date.now())
let clockTimer

const appsWithJobs = computed(() => {
  const ids = new Set(props.jobs.flatMap(job => job.targetIds ?? []))
  return [...ids].map(id => ({ id, name: props.serviceNames.get(id) ?? id }))
})
const resultOptions = [
  { id: '', label: '全部结果' },
  { id: 'active', label: '进行中' },
  { id: 'success', label: '已完成' },
  { id: 'failed', label: '失败' },
  { id: 'unconfirmed', label: '结果未确认' },
]
const visibleJobs = computed(() => {
  if (props.selectedJobId) return props.jobs.filter(job => job.id === props.selectedJobId)
  return props.jobs.filter(job =>
    (!appFilter.value || job.targetIds?.includes(appFilter.value)) &&
    (!resultFilter.value || resultFilter.value === jobResult(job)))
})
const overviewStats = computed(() => {
  const count = result => props.jobs.filter(job => jobResult(job) === result).length
  return [
    { id: '', label: '全部记录', sub: '最近保留的操作任务', value: props.jobs.length, tone: '' },
    { id: 'active', label: '进行中', sub: '等待执行或正在执行', value: count('active'), tone: 'is-running' },
    { id: 'success', label: '已完成', sub: '执行成功', value: count('success'), tone: '' },
    { id: 'failed', label: '失败', sub: '执行失败的任务', value: count('failed'), tone: 'is-danger' },
  ]
})
watch(appsWithJobs, apps => {
  if (appFilter.value && !apps.some(app => app.id === appFilter.value)) appFilter.value = ''
})
watch(() => props.selectedJobId, focusDetails, { flush: 'post' })
onMounted(() => {
  focusDetails()
  clockTimer = window.setInterval(() => {
    if (!document.hidden && visibleJobs.value.some(job => !isTerminalJobState(job.status))) jobClock.value = Date.now()
  }, 1000)
})
onBeforeUnmount(() => window.clearInterval(clockTimer))

function focusDetails() {
  detailHeading.value?.focus({ preventScroll: true })
}

function jobResult(job) {
  if (isJobResultUnconfirmed(job)) return 'unconfirmed'
  if (job.status === 'canceled') return 'canceled'
  if (job.status === 'failed') return 'failed'
  return isTerminalJobState(job.status) ? 'success' : 'active'
}

function jobDuration(item) {
  if (!item.startedAt) return '等待执行'
  const start = Date.parse(item.startedAt)
  const end = item.finishedAt ? Date.parse(item.finishedAt) : jobClock.value
  const seconds = Math.max(0, Math.floor((end - start) / 1000))
  if (!Number.isFinite(seconds)) return '耗时未知'
  if (seconds < 60) return `${seconds} 秒`
  return `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`
}

function jobProgress(job) {
  const completed = job.steps.filter(step => ['succeeded', 'failed', 'skipped'].includes(step.status)).length
  return `${completed} / ${job.steps.length} 步`
}

function stepStateLabel(status) {
  const labels = { queued: '等待', pending: '等待', running: '执行中', succeeded: '完成', failed: '失败', skipped: '未执行' }
  return labels[status] ?? jobStateLabel(status)
}

function jobStepLabel(step) {
  const serviceName = props.serviceNames.get(step.serviceId) || step.serviceId || '应用'
  return `${actionLabel(step.action)} · ${serviceName}`
}

function logPath(serviceId) {
  return '/logs?app=' + encodeURIComponent(serviceId)
}
</script>

<template>
  <main class="workspace-main activity-page" aria-labelledby="workspace-title">
    <section v-if="!selectedJobId && jobs.length" class="overview-strip" aria-label="操作记录概览">
      <div class="overview-intro">
        <strong>操作概览</strong>
        <small>保留最近 50 条已结束的操作</small>
      </div>
      <button v-for="item in overviewStats" :key="item.id" type="button" class="overview-item"
        :class="[item.tone, { 'has-zero': item.value === 0 }]" :aria-pressed="resultFilter === item.id"
        @click="resultFilter = resultFilter === item.id && item.id !== '' ? '' : item.id">
        <span class="overview-num">{{ item.value }}</span>
        <span class="overview-text"><span class="overview-label">{{ item.label }}</span><span class="overview-sub">{{ item.sub }}</span></span>
      </button>
    </section>
    <div class="activity-content inventory">
      <header class="activity-toolbar">
        <template v-if="selectedJobId">
          <a href="/activity" class="notice-action" @click.exact.prevent="emit('navigate', '/activity')">全部操作记录</a>
          <h2 ref="detailHeading" tabindex="-1">任务详情</h2>
        </template>
        <template v-else>
          <h2>操作记录</h2>
          <label>应用
            <NativeSelect v-model="appFilter" aria-label="按应用筛选">
              <option value="">全部应用</option>
              <option v-for="app in appsWithJobs" :key="app.id" :value="app.id">{{ app.name }}</option>
            </NativeSelect>
          </label>
          <label>结果
            <NativeSelect v-model="resultFilter" aria-label="按结果筛选">
              <option v-for="option in resultOptions" :key="option.id" :value="option.id">{{ option.label }}</option>
            </NativeSelect>
          </label>
          <button v-if="appFilter || resultFilter" type="button" class="clear-filters" @click="appFilter = ''; resultFilter = ''">清除筛选</button>
          <span class="toolbar-meta">显示 {{ visibleJobs.length }} / {{ jobs.length }} 条</span>
        </template>
      </header>
      <div v-if="error" class="notice notice-error activity-error" role="alert">
        <span>加载操作记录失败。{{ error }}</span>
        <button type="button" class="notice-action" @click="emit('refresh')">重试</button>
      </div>
      <div v-if="!visibleJobs.length" class="inventory-empty" role="status">
        <div class="empty-icon"><UiIcon name="activity" :size="25" /></div>
        <h3 v-if="error">暂时无法查看操作记录</h3>
        <h3 v-else-if="loading">正在加载操作记录…</h3>
        <h3 v-else-if="selectedJobId">任务不存在或已超出保留范围</h3>
        <h3 v-else>{{ jobs.length ? '没有符合筛选条件的任务' : '暂无操作任务' }}</h3>
      </div>
      <ol v-else class="job-list">
        <li v-for="job in visibleJobs" :key="job.localId" class="job-entry" :class="'job-' + jobResult(job)">
          <div class="job-topline">
            <strong>{{ job.targetName }}</strong>
            <time v-if="job.createdAt" :datetime="job.createdAt">{{ formatJobTime(job.createdAt) }}</time>
            <a v-if="!selectedJobId && job.id" class="notice-action" :href="activityJobPath(job.id)"
              @click.exact.prevent="emit('navigate', activityJobPath(job.id))">查看任务</a>
          </div>
          <div class="job-meta">
            <span>{{ actionLabel(job.action) }}</span>
            <span class="job-state"><i></i>{{ jobStateLabel(job.status, isJobResultUnconfirmed(job)) }}</span>
            <span>{{ jobDuration(job) }}</span>
            <span v-if="job.steps?.length">{{ jobProgress(job) }}</span>
          </div>
          <p v-if="job.error" class="form-error">{{ job.error }}</p>
          <p v-if="job.warning && job.warning !== job.error" class="form-error">{{ job.warning }}</p>
          <ul v-if="job.steps?.length && (selectedJobId || !job.id)" class="step-list">
            <li v-for="(step, index) in job.steps" :key="index" class="step-row" :class="'step-' + step.status">
              <div>
                <span>{{ jobStepLabel(step) }}</span>
                <span>{{ stepStateLabel(step.status) }}<template v-if="step.startedAt"> · {{ jobDuration(step) }}</template></span>
              </div>
              <p v-if="step.error" class="form-error">{{ step.error }}</p>
              <a v-if="step.status === 'failed' && step.serviceId" :href="logPath(step.serviceId)"
                @click.exact.prevent="emit('navigate', logPath(step.serviceId))">查看该应用日志</a>
              <dl v-if="step.jar" class="jar-details activity-jar-details">
                <dt>目标路径</dt><dd><code>{{ step.jar.path }}</code></dd>
                <dt>SHA-256</dt><dd><code :title="step.jar.sha256">{{ step.jar.sha256 }}</code></dd>
                <dt>大小</dt><dd>{{ step.jar.size.toLocaleString('zh-CN') }} 字节</dd>
                <dt>备份</dt><dd>{{ step.jar.backup ? '保留上一版' : '无上一版' }}</dd>
              </dl>
              <details v-if="step.output" :open="step.status === 'running' || step.status === 'failed'">
                <summary>{{ step.status === 'running' ? '执行输出' : '查看输出' }}</summary>
                <pre>{{ step.output }}</pre>
              </details>
            </li>
          </ul>
        </li>
      </ol>
      <footer v-if="jobs.length && !selectedJobId" class="inventory-footer">保留最近 50 条已结束的操作记录</footer>
    </div>
  </main>
</template>
