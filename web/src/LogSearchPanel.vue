<script setup>
import { ref, onBeforeUnmount, watch } from 'vue'
import Button from './components/ui/Button.vue'
const props = defineProps({ services: { type: Array, required: true }, request: { type: Function, required: true }, preferredApp: { type: String, default: '' } })
const LEVELS = ['ERROR', 'FATAL', 'WARN']
const app = ref(props.preferredApp && props.services.some(service => service.id === props.preferredApp) ? props.preferredApp : (props.services[0]?.id ?? ''))
watch(() => props.preferredApp, id => {
  if (id && props.services.some(service => service.id === id)) app.value = id
})
watch(() => props.services.map(service => service.id).join('\n'), () => {
  if (!props.services.some(service => service.id === app.value)) {
    app.value = props.preferredApp && props.services.some(service => service.id === props.preferredApp) ? props.preferredApp : (props.services[0]?.id ?? '')
  }
})
const mode = ref('levels'), keyword = ref(''), busy = ref(false), error = ref(''), result = ref(null)
const from = ref(''), to = ref('')
const levels = ref([...LEVELS])
let controller, generation = 0
function localInput(date) { return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19) }
function recent(minutes) { const now = new Date(); to.value = localInput(now); from.value = localInput(new Date(now.getTime() - minutes * 60000)) }
function today() { const now = new Date(); const start = new Date(now); start.setHours(0,0,0,0); from.value = localInput(start); to.value = localInput(now) }
recent(60)
function cancel() { generation++; controller?.abort(); busy.value = false }
async function search() {
 cancel(); const id = generation; error.value = ''; result.value = null
 if (mode.value === 'levels' && !levels.value.length) { error.value = '至少选择一个日志级别'; return }
 if (!app.value || !from.value || !to.value) { error.value = '请选择应用和起止时间'; return }
 const start = new Date(from.value), end = new Date(to.value)
 if (!Number.isFinite(+start) || !Number.isFinite(+end) || start >= end || end - start > 7 * 86400000) { error.value = '请选择不超过 7 天的有效时间范围'; return }
 controller = new AbortController(); busy.value = true
 try {
  const params = new URLSearchParams({ from: start.toISOString(), to: end.toISOString(), mode: mode.value, q: keyword.value, levels: levels.value.join(',') })
  const data = await props.request(`/api/services/${encodeURIComponent(app.value)}/log-search?${params}`, { signal: controller.signal })
  if (id === generation) result.value = data
 } catch (e) { if (id === generation && e.name !== 'AbortError') error.value = e.message }
 finally { if (id === generation) busy.value = false }
}
onBeforeUnmount(cancel)
</script>
<template>
 <section class="log-search-panel" aria-label="异常检索">
  <form @submit.prevent="search" class="log-search-form">
   <div class="log-search-row">
    <label>应用<select v-model="app" required><option value="" disabled>选择应用</option><option v-for="service in services" :key="service.id" :value="service.id">{{ service.groupName }} / {{ service.name }}</option></select></label>
    <div class="log-search-times"><span class="log-search-label">时间范围</span><div class="log-search-presets"><Button variant="outline" @click="recent(15)">最近 15 分钟</Button><Button variant="outline" @click="recent(60)">最近 1 小时</Button><Button variant="outline" @click="today">今天</Button></div></div>
    <label>开始时间<input v-model="from" type="datetime-local" step="1" required /></label>
    <label>结束时间<input v-model="to" type="datetime-local" step="1" required /></label>
   </div>
   <div class="log-search-row">
    <label>筛选模式<select v-model="mode"><option value="levels">错误与警告（ERROR / FATAL / WARN）</option><option value="suspected">疑似异常（含错误与警告）</option><option value="all">全部日志</option></select></label>
    <div class="log-search-levels" role="group" aria-labelledby="log-search-levels-label">
     <span id="log-search-levels-label" class="log-search-label">日志级别</span>
     <div class="log-search-level-group" :class="{ 'is-disabled': mode !== 'levels' }">
      <label v-for="level in LEVELS" :key="level"><input v-model="levels" type="checkbox" :value="level" :disabled="mode !== 'levels'" />{{ level }}</label>
     </div>
    </div>
    <label class="log-search-keyword">关键词<input v-model="keyword" type="search" maxlength="256" placeholder="异常类名、订单号、traceId…" /></label>
    <div class="log-search-actions"><Button type="submit" :disabled="busy">{{ busy ? '检索中…' : '查询' }}</Button><Button v-if="busy" variant="outline" @click="cancel">取消</Button></div>
   </div>
  </form>
  <p class="field-hint log-search-hint">输入时间使用浏览器时区 {{ Intl.DateTimeFormat().resolvedOptions().timeZone }}；无时区的日志按面板日志时区解释。单次最多 7 天。疑似异常是排查线索，不代表已确认的业务故障。</p>
  <p v-if="error" role="alert" class="form-error">{{ error }}</p>
  <p v-if="busy && !result" class="log-search-loading" role="status"><span class="spinner"></span>正在扫描日志…</p>
  <div v-if="result" class="log-search-result" aria-live="polite">
   <div class="log-search-summary">
    <span class="log-search-state" :class="result.scanComplete ? 'is-complete' : 'is-partial'">{{ result.scanComplete ? '扫描完成' : '扫描未完成' }}</span>
    <span>扫描 <strong>{{ result.scannedFiles }}</strong> 个文件 / <strong>{{ (result.scannedBytes / 1048576).toFixed(1) }}</strong> MiB</span>
    <span>匹配 <strong>{{ result.matches }}</strong> 条，展示 <strong>{{ result.entries.length }}</strong> 条</span>
    <span>日志时区：{{ result.logTimezone }}</span>
   </div>
   <div v-if="result.resultsTruncated || result.unrecognizedLines || result.warnings?.length" class="log-search-notes">
    <p v-if="result.resultsTruncated" class="log-search-note">结果超过展示上限，请缩小时间范围或增加关键词。</p>
    <p v-if="result.unrecognizedLines" class="log-search-note">{{ result.unrecognizedLines }} 行没有可识别的事件时间，未归入精确时间结果；请结合归档原文检查。</p>
    <p v-for="warning in result.warnings" :key="warning" class="log-search-note">{{ warning }}</p>
   </div>
   <p v-if="!result.entries.length" class="log-search-empty">{{ result.scanComplete ? '已扫描文件中没有匹配结果；请留意未识别记录提示。' : '扫描未完成，暂未找到匹配结果。' }}</p>
   <div v-else class="log-search-entries">
    <details v-for="(entry, index) in result.entries" :key="index" class="log-search-entry">
     <summary>
      <time>{{ new Date(entry.time).toLocaleString() }}</time>
      <span class="log-search-level" :class="'level-' + entry.level.toLowerCase()">{{ entry.level }}</span>
      <span class="log-search-preview">{{ entry.text.split('\n')[0].slice(0, 240) }}</span>
     </summary>
     <div class="log-search-entry-body">
      <p class="log-search-meta"><code>{{ entry.source }}:{{ entry.line }}</code> · {{ entry.matchReasons.join('、') || '时间与关键词匹配' }}</p>
      <p v-if="entry.contentTruncated" class="log-search-note">该事件内容超过上限，已截断。</p>
      <details class="log-search-context"><summary>前文（最多 10 行，可能超出查询时间）</summary><pre>{{ entry.before.join('\n') }}</pre></details>
      <pre class="log-search-text">{{ entry.text }}</pre>
      <details class="log-search-context"><summary>后文（最多 10 行，可能超出查询时间）</summary><pre>{{ entry.after.join('\n') }}</pre></details>
     </div>
    </details>
   </div>
  </div>
 </section>
</template>
