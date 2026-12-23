<script setup>
import { ref, onBeforeUnmount } from 'vue'
import Button from './components/ui/Button.vue'
const props = defineProps({ services: { type: Array, required: true }, request: { type: Function, required: true } })
const app = ref(props.services[0]?.id ?? '')
const mode = ref('levels'), keyword = ref(''), busy = ref(false), error = ref(''), result = ref(null)
const from = ref(''), to = ref('')
const levels = ref(['ERROR', 'FATAL', 'WARN'])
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
   <label>应用<select v-model="app" required><option value="" disabled>选择应用</option><option v-for="service in services" :key="service.id" :value="service.id">{{ service.groupName }} / {{ service.name }}</option></select></label>
   <div class="log-search-presets"><Button variant="outline" @click="recent(15)">最近 15 分钟</Button><Button variant="outline" @click="recent(60)">最近 1 小时</Button><Button variant="outline" @click="today">今天</Button></div>
   <label>开始时间<input v-model="from" type="datetime-local" step="1" required /></label>
   <label>结束时间<input v-model="to" type="datetime-local" step="1" required /></label>
   <label>筛选模式<select v-model="mode"><option value="levels">错误与警告（ERROR / FATAL / WARN）</option><option value="suspected">疑似异常（含错误与警告）</option><option value="all">全部日志</option></select></label>
   <fieldset v-if="mode === 'levels'"><legend>日志级别</legend><label v-for="level in ['ERROR', 'FATAL', 'WARN']" :key="level"><input v-model="levels" type="checkbox" :value="level" />{{ level }}</label></fieldset>
   <label>关键词<input v-model="keyword" type="search" maxlength="256" placeholder="异常类名、订单号、traceId…" /></label>
   <Button type="submit" :disabled="busy">{{ busy ? '检索中…' : '查询' }}</Button><Button v-if="busy" variant="outline" @click="cancel">取消</Button>
  </form>
  <p class="field-hint">输入时间使用浏览器时区 {{ Intl.DateTimeFormat().resolvedOptions().timeZone }}；无时区的日志按面板日志时区解释。单次最多 7 天。疑似异常是排查线索，不代表已确认的业务故障。</p>
  <p v-if="error" role="alert" class="form-error">{{ error }}</p>
  <div v-if="result" aria-live="polite">
   <p>已扫描 {{ result.scannedFiles }} 个文件 / {{ (result.scannedBytes / 1048576).toFixed(1) }} MiB，{{ result.scanComplete ? '扫描完成' : '扫描未完成' }}；已扫描部分匹配 {{ result.matches }} 条，展示 {{ result.entries.length }} 条。日志时区：{{ result.logTimezone }}</p>
   <p v-if="result.resultsTruncated" class="archive-note">结果超过展示上限，请缩小时间范围或增加关键词。</p>
   <p v-if="result.unrecognizedLines" class="archive-note">{{ result.unrecognizedLines }} 行没有可识别的事件时间，未归入精确时间结果；请结合归档原文检查。</p>
   <p v-for="warning in result.warnings" :key="warning" class="archive-note">{{ warning }}</p>
   <p v-if="!result.entries.length">{{ result.scanComplete ? '已扫描文件中没有匹配结果；请留意未识别记录提示。' : '扫描未完成，暂未找到匹配结果。' }}</p>
   <details v-for="(entry, index) in result.entries" :key="index" class="log-search-entry">
    <summary><time>{{ new Date(entry.time).toLocaleString() }}</time> · {{ entry.level }} · {{ entry.text.split('\n')[0].slice(0, 240) }}</summary>
    <p>{{ entry.source }}:{{ entry.line }} · {{ entry.matchReasons.join('、') || '时间与关键词匹配' }}</p>
    <p v-if="entry.contentTruncated" class="archive-note">该事件内容超过上限，已截断。</p>
    <details><summary>前文（最多 10 行，可能超出查询时间）</summary><pre>{{ entry.before.join('\n') }}</pre></details>
    <pre>{{ entry.text }}</pre>
    <details><summary>后文（最多 10 行，可能超出查询时间）</summary><pre>{{ entry.after.join('\n') }}</pre></details>
   </details>
  </div>
 </section>
</template>
<style scoped>
.log-search-panel { padding: 1rem; overflow: auto; min-height: 0; }
.log-search-form { display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; }
.log-search-form label { display: grid; gap: .35rem; font-size: .85rem; }
.log-search-form input,.log-search-form select { padding: .45rem; border: 1px solid var(--border); border-radius: .35rem; background: var(--background); color: inherit; }
.log-search-presets { display: flex; flex-wrap: wrap; gap: .3rem; }
.log-search-entry { border-bottom: 1px solid var(--border); padding: .8rem 0; }
.log-search-entry summary { cursor: pointer; overflow-wrap: anywhere; }
.log-search-entry pre { white-space: pre-wrap; overflow-wrap: anywhere; font-size: .8rem; padding: .6rem; max-height: 32rem; overflow: auto; }
</style>
