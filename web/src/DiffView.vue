<script setup>
import { computed } from 'vue'
import { sideBySideDiff } from './domain.js'

const props = defineProps({
  before: { type: String, default: '' },
  after: { type: String, default: '' },
  leftLabel: { type: String, default: '原文件' },
  rightLabel: { type: String, default: '修改后' },
  title: { type: String, default: '差异' },
  emptyText: { type: String, default: '两处内容一致，没有差异。' },
})

const rows = computed(() => sideBySideDiff(props.before, props.after))
const stats = computed(() => {
  let add = 0, remove = 0
  for (const row of rows.value) {
    if (row.type === 'add') add++
    else if (row.type === 'remove') remove++
    else if (row.type === 'change') { add++; remove++ }
  }
  return { add, remove }
})
</script>

<template>
  <div class="diff-view" aria-label="修改对比">
    <div class="diff-view-bar">
      <strong>{{ title }}</strong>
      <span v-if="stats.add || stats.remove" class="diff-view-stats">+{{ stats.add }} / -{{ stats.remove }}</span>
    </div>
    <div class="diff-view-head"><span>{{ leftLabel }}</span><span>{{ rightLabel }}</span></div>
    <div class="diff-view-body">
      <div v-for="(row, index) in rows" :key="index" class="diff-view-row" :class="'is-' + row.type">
        <div class="diff-view-cell" :class="{ 'diff-view-blank': !row.left.num, 'diff-view-neg': row.type === 'remove' || row.type === 'change' }">
          <span class="diff-view-num">{{ row.left.num }}</span>
          <code class="diff-view-code"><span v-for="(part, pi) in row.left.segments" :key="pi" :class="{ 'diff-view-inline-neg': part.changed }">{{ part.text }}</span></code>
        </div>
        <div class="diff-view-cell" :class="{ 'diff-view-blank': !row.right.num, 'diff-view-pos': row.type === 'add' || row.type === 'change' }">
          <span class="diff-view-num">{{ row.right.num }}</span>
          <code class="diff-view-code"><span v-for="(part, pi) in row.right.segments" :key="pi" :class="{ 'diff-view-inline-pos': part.changed }">{{ part.text }}</span></code>
        </div>
      </div>
      <p v-if="!rows.length" class="diff-view-empty">{{ emptyText }}</p>
    </div>
  </div>
</template>

<style scoped>
.diff-view { display: flex; flex-direction: column; flex: 1 1 auto; height: 100%; min-height: 0; overflow: hidden; border: 1px solid var(--line-strong); border-radius: 6px; background: var(--surface); font-family: var(--mono); }
.diff-view-bar { flex: 0 0 auto; display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 6px 10px; border-bottom: 1px solid var(--line); background: var(--soft); font-family: inherit; font-size: 12px; color: var(--secondary); }
.diff-view-bar strong { font-weight: 600; }
.diff-view-stats { color: var(--muted); font-size: 11px; }
.diff-view-head, .diff-view-row { display: grid; grid-template-columns: 1fr 1fr; }
.diff-view-head { flex: 0 0 auto; background: var(--soft); border-bottom: 1px solid var(--line-strong); }
.diff-view-head span { padding: 5px 10px; font-size: 11px; color: var(--muted); }
.diff-view-head span + span { border-left: 1px solid var(--line-strong); }
.diff-view-body { flex: 1 1 auto; min-height: 0; overflow: auto; overscroll-behavior: contain; }
.diff-view-cell { display: flex; align-items: flex-start; min-width: 0; border-top: 1px solid var(--line); white-space: pre-wrap; overflow-wrap: anywhere; font-size: 12px; line-height: 1.6; }
.diff-view-row:first-child .diff-view-cell { border-top: 0; }
.diff-view-cell + .diff-view-cell { border-left: 1px solid var(--line-strong); }
.diff-view-num { flex: 0 0 3em; width: 3em; padding: 2px 6px 2px 0; color: var(--muted); text-align: right; user-select: none; background: var(--soft); border-right: 1px solid var(--line); }
.diff-view-code { flex: 1 1 auto; min-width: 0; padding: 2px 8px; }
.diff-view-blank { background: var(--tint); }
.diff-view-blank .diff-view-num { background: transparent; border-right: 0; }
.diff-view-neg { background: var(--danger-soft); }
.diff-view-neg .diff-view-num { background: #ffe2e2; color: #a33b40; }
.diff-view-pos { background: var(--green-soft); }
.diff-view-pos .diff-view-num { background: #d8f0e2; color: #187a47; }
.diff-view-neg .diff-view-code { box-shadow: inset -3px 0 0 var(--danger); }
.diff-view-pos .diff-view-code { box-shadow: inset -3px 0 0 var(--green); }
.diff-view-inline-neg { background: #ffc9c9; color: #7a151c; border-radius: 2px; }
.diff-view-inline-pos { background: #b7e9cc; color: #0e5833; border-radius: 2px; }
.diff-view-empty { padding: 24px; text-align: center; font-family: inherit; font-size: 12px; color: var(--muted); }
@media (max-width: 700px) {
  .diff-view-head, .diff-view-row { grid-template-columns: 1fr; }
  .diff-view-head span + span, .diff-view-cell + .diff-view-cell { border-left: 0; }
  .diff-view-head span:nth-child(2), .diff-view-blank { display: none; }
}
</style>
