<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import { formatLaunchCommand, splitLaunchArgument, setLaunchOption, diffLines } from './domain.js'

const props = defineProps({ service: { type: Object, required: true }, request: { type: Function, required: true }, embedded: { type: Boolean, default: false } })
const emit = defineEmits(['close', 'saved', 'dirty-change', 'saving-change'])
const settings = ref(null)
const draft = ref({ jvmArgs: [], appArgs: [] })
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const editingId = ref(null)
const commandText = ref(null)
const copyStatus = ref('')
const mode = ref('follow')
const reviewing = ref(false)
const customSnapshot = ref(null)
const bulk = ref({ jvmArgs: '', appArgs: '' })
const sections = [
  { key: 'jvmArgs', name: 'JVM 参数', example: '-Xmx512m' },
  { key: 'appArgs', name: '应用参数', example: '--server.port=8080' },
]
const path = `/api/services/${encodeURIComponent(props.service.id)}/launch-args`
const parameterLabels = new Map([
  ['-Xms', '初始堆内存'],
  ['-Xmx', '最大堆内存'],
  ['-Xss', '线程栈大小'],
  ['--server.port', '应用端口'],
])
// Empty fields keep their placeholder semantics and repeat it as visible text, because a
// placeholder disappears as soon as the input is focused and is not announced everywhere.
const commonFields = [
  { key: 'jvmArgs', name: '-Xms', label: '初始堆', emptyText: '由 JVM 决定' },
  { key: 'jvmArgs', name: '-Xmx', label: '最大堆', emptyText: '由 JVM 决定' },
  { key: 'jvmArgs', name: '-Xss', label: '线程栈', emptyText: '由 JVM 决定' },
  { key: 'jvmArgs', name: '-Dfile.encoding', label: '编码', emptyText: '由 JVM 决定' },
  { key: 'appArgs', name: '--spring.profiles.active', label: 'Spring Profile', emptyText: '未设置' },
  { key: 'appArgs', name: '--server.port', label: '应用端口', emptyText: '由应用决定' },
]
let nextRowId = 0

const draftArgs = computed(() => ({
  jvmArgs: draft.value.jvmArgs.map(row => row.value),
  appArgs: draft.value.appArgs.map(row => row.value),
}))
const displayedSections = computed(() => sections.map(section => {
  const defaults = new Map()
  for (const argument of settings.value?.defaults[section.key] ?? []) {
    defaults.set(argument, (defaults.get(argument) ?? 0) + 1)
  }
  const rows = draft.value[section.key].map(row => {
    const count = defaults.get(row.value) ?? 0
    if (count) defaults.set(row.value, count - 1)
    const { name, value } = splitLaunchArgument(row.value)
    return { row, name, value, label: parameterLabels.get(name), isDefault: count > 0 }
  })
  return { ...section, rows }
}))
function commonValue(field) {
  const argument = draftArgs.value[field.key].findLast(value => splitLaunchArgument(value).name === field.name) ?? ''
  return splitLaunchArgument(argument).value ?? ''
}
// Update only the matching argument. Rows keep their identity and every other argument keeps
// its exact text, position and embedded spaces or quotes.
function updateCommon(field, value) {
  const rows = draft.value[field.key]
  const trimmed = value.trim()
  const [argument] = setLaunchOption([], field.name, trimmed)
  const index = rows.findLastIndex(row => splitLaunchArgument(row.value).name === field.name)
  useCustom()
  if (index >= 0) {
    if (editingId.value !== null && rows.some(row => row.id === editingId.value && splitLaunchArgument(row.value).name === field.name)) editingId.value = null
    if (argument) rows[index].value = argument
    for (let position = index; position >= 0; position--) {
      if (splitLaunchArgument(rows[position].value).name === field.name && (position !== index || !argument)) rows.splice(position, 1)
    }
  } else if (argument) {
    rows.push({ id: ++nextRowId, value: argument })
  }
}
function moveRow(key, index, direction) {
  useCustom()
  const rows = draft.value[key], target = index + direction
  if (target < 0 || target >= rows.length) return
  ;[rows[index], rows[target]] = [rows[target], rows[index]]
}
function addBulk(key) {
  useCustom()
  for (const value of bulk.value[key].split(/\r?\n/).map(value => value.trim()).filter(Boolean)) draft.value[key].push({ id: ++nextRowId, value })
  bulk.value[key] = ''
}
function preset(initial, maximum) {
  updateCommon(commonFields[0], initial); updateCommon(commonFields[1], maximum)
}
const draftSignature = computed(() => JSON.stringify(draftArgs.value))
const argumentValuesChanged = computed(() => settings.value !== null && !matchesArgs(settings.value.args))
const pendingBulk = computed(() => Object.values(bulk.value).some(value => value.trim() !== ''))
const hasChanges = computed(() => settings.value !== null && (pendingBulk.value || argumentValuesChanged.value || (mode.value === 'custom') !== settings.value.customized))
const duplicateOptions = computed(() => commonFields.filter(field => draftArgs.value[field.key].filter(value => splitLaunchArgument(value).name === field.name).length > 1).map(field => field.name))
watch(hasChanges, value => emit('dirty-change', value))
watch(saving, value => emit('saving-change', value), { flush: 'sync' })
function warnUnload(event) {
  if (hasChanges.value) { event.preventDefault(); event.returnValue = '' }
}
const argumentChanges = computed(() => settings.value ? diffLines([...settings.value.args.jvmArgs, '--- 应用参数 ---', ...settings.value.args.appArgs].join('\n'), [...draftArgs.value.jvmArgs, '--- 应用参数 ---', ...draftArgs.value.appArgs].join('\n')) : [])
const changeCount = computed(() => argumentChanges.value.filter(change => change.type !== 'same').length)
const reviewSummary = computed(() => {
  if (mode.value === 'follow') return hasChanges.value
    ? '保存后将清除面板自定义，改用服务器脚本的默认启动参数。'
    : '当前已跟随服务器配置，保存不会改变启动参数。'
  return hasChanges.value ? '保存后将用当前草稿覆盖面板自定义参数。' : '草稿与已保存的参数一致，保存后仍写入面板自定义。'
})
const invalidRow = computed(() => Object.values(draft.value).flat().find(row => !row.value.trim() || /[\r\n]/.test(row.value)))
const commandPreview = computed(() => settings.value && !invalidRow.value
  ? formatLaunchCommand(settings.value, draftArgs.value, props.service.appDir)
  : '')
const submitLabel = computed(() => saving.value ? '正在保存…' : reviewing.value ? '确认保存' : '审阅并保存')
// Any draft or source change invalidates a previous review so the confirmation always matches
// exactly what the next save sends.
watch([draftSignature, mode], () => { copyStatus.value = ''; reviewing.value = false })

function matchesArgs(args) {
  return sections.every(({ key }) => JSON.stringify(draftArgs.value[key]) === JSON.stringify(args[key]))
}

function fillDraft(args) {
  editingId.value = null
  for (const { key } of sections) {
    draft.value[key] = (args[key] ?? []).map(value => ({ id: ++nextRowId, value }))
  }
}

function cloneRows(rows) {
  return (rows ?? []).map(row => ({ id: row.id, value: row.value }))
}

function cloneArgs(args = {}) {
  return { jvmArgs: cloneRows(args.jvmArgs), appArgs: cloneRows(args.appArgs) }
}

function restoreRows(rows) {
  editingId.value = null
  for (const { key } of sections) draft.value[key] = cloneRows(rows[key])
}

// Editing any row means the panel, not the server script, now owns the argument list.
function useCustom() {
  mode.value = 'custom'
}

function selectMode(next) {
  if (next === mode.value || !settings.value) return
  if (next === 'follow') {
    // Keep the current draft so switching back to custom does not silently discard edits.
    customSnapshot.value = cloneArgs(draft.value)
    fillDraft(settings.value.defaults)
  } else if (customSnapshot.value) {
    restoreRows(customSnapshot.value)
  } else {
    fillDraft(settings.value.args)
  }
  mode.value = next
  reviewing.value = false
  editingId.value = null
}

function addRow(key) {
  const id = ++nextRowId
  useCustom()
  draft.value[key].push({ id, value: '' })
  editRow(id)
}

async function editRow(id) {
  useCustom()
  editingId.value = id
  await nextTick()
  document.getElementById(`launch-arg-${id}`)?.focus()
}

function removeRow(key, index) {
  useCustom()
  const [row] = draft.value[key].splice(index, 1)
  if (editingId.value === row.id) editingId.value = null
}

async function copyCommand() {
  if (!commandPreview.value) return
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.writeText(commandPreview.value)
      copyStatus.value = '已复制'
      return
    } catch {
      // Fall back to selecting the displayed command, including on plain HTTP.
    }
  }
  const selection = window.getSelection()
  if (!selection || !commandText.value) return
  const range = document.createRange()
  range.selectNodeContents(commandText.value)
  selection.removeAllRanges()
  selection.addRange(range)
  if (document.execCommand?.('copy')) {
    selection.removeAllRanges()
    copyStatus.value = '已复制'
  } else {
    copyStatus.value = '已选中，可按 Ctrl+C 或 ⌘C 复制'
  }
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    settings.value = await props.request(path)
    fillDraft(settings.value.args)
    mode.value = settings.value.customized ? 'custom' : 'follow'
    customSnapshot.value = settings.value.customized ? cloneArgs(draft.value) : null
    reviewing.value = false
  } catch (cause) {
    error.value = cause.message
  } finally {
    loading.value = false
  }
}

async function save() {
  if (saving.value) return
  if (pendingBulk.value) { error.value = '请先添加或清空批量输入的参数，再审阅保存。'; return }
  if (invalidRow.value) {
    error.value = '每项参数必须是非空的单行文本。'
    await editRow(invalidRow.value.id)
    return
  }
  if (!reviewing.value) { reviewing.value = true; return }
  const usesDefaults = mode.value === 'follow'
  saving.value = true
  error.value = ''
  try {
    await props.request(path, usesDefaults ? { method: 'DELETE' } : { method: 'PUT', body: JSON.stringify(draftArgs.value) })
    settings.value = { ...settings.value, args: { jvmArgs: [...draftArgs.value.jvmArgs], appArgs: [...draftArgs.value.appArgs] }, customized: !usesDefaults }
  } catch (cause) {
    error.value = cause.message
    return
  } finally {
    saving.value = false
  }
  emit('dirty-change', false)
  emit('saved')
}

onMounted(() => { window.addEventListener('beforeunload', warnUnload); load() })
onBeforeUnmount(() => { window.removeEventListener('beforeunload', warnUnload); emit('dirty-change', false) })
</script>

<template>
  <component :is="embedded ? 'div' : OpsDialog" class="launch-dialog" :labelledby="embedded ? undefined : 'launch-title'"
    :busy="embedded ? undefined : saving" @close="emit('close')">
    <section class="modal-section">
      <template v-if="!embedded">
        <div class="modal-heading">
          <span class="modal-icon"><UiIcon name="terminal" :size="22" /></span>
          <button class="icon-button" type="button" aria-label="关闭启动参数" :disabled="saving" @click="emit('close')"><UiIcon name="close" /></button>
        </div>
        <h2 id="launch-title">{{ service.name }} · 启动配置</h2>
      </template>
      <p v-if="loading" class="confirm-copy" role="status">正在读取脚本参数…</p>
      <form v-if="settings" class="create-form" @submit.prevent="save">
        <div v-if="embedded" class="settings-heading">
          <div>
            <h2>{{ service.name }} · 启动配置</h2>
            <p>修改 JVM 与应用参数，保存后在下次启动或重启时生效。</p>
          </div>
          <span class="settings-mode">{{ mode === 'custom' ? '面板自定义' : '跟随服务器配置' }}</span>
        </div>
        <fieldset><legend>参数来源</legend>
          <label><input :disabled="saving" :checked="mode === 'follow'" type="radio" name="launch-source" value="follow" @change="selectMode('follow')" /> 跟随服务器配置</label>
          <label><input :disabled="saving" :checked="mode === 'custom'" type="radio" name="launch-source" value="custom" @change="selectMode('custom')" /> 使用面板自定义</label>
          <p class="field-hint launch-source-hint" role="status">{{ mode === 'follow' ? '跟随服务器配置：保存后清除面板自定义，使用服务器脚本的默认参数。' : '使用面板自定义：保存后以当前草稿覆盖面板参数。' }}</p>
        </fieldset>
        <details class="launch-defaults">
          <summary>服务器脚本默认参数</summary>
          <div class="launch-defaults-grid">
            <div v-for="section in sections" :key="section.key" class="launch-default">
              <strong>{{ section.name }}</strong>
              <code v-for="(value, index) in settings.defaults[section.key]" :key="index">{{ value }}</code>
              <span v-if="!settings.defaults[section.key].length" class="field-hint">脚本未显式设置</span>
            </div>
          </div>
          <p class="field-hint">未列出的堆、栈等参数由 JVM 启动时根据运行环境决定，页面不推测具体数值。</p>
        </details>
        <section class="launch-editor" aria-labelledby="launch-editor-title">
        <div class="launch-section-heading"><div><h3 id="launch-editor-title">当前参数草稿</h3><p>共 {{ draftArgs.jvmArgs.length + draftArgs.appArgs.length }} 项参数：{{ draftArgs.jvmArgs.length }} 项 JVM 参数、{{ draftArgs.appArgs.length }} 项应用参数；修改常用项或在下方调整完整参数列表。</p></div></div>
        <p v-if="duplicateOptions.length" class="notice notice-error" role="alert">重复参数 {{ duplicateOptions.join('、') }}，常用字段显示最后一项，修改时会合并同名参数。</p>
        <div class="common-args">
          <label v-for="(field, index) in commonFields" :key="field.name">
            <span>{{ field.label }}</span>
            <input :disabled="saving" :value="commonValue(field)" :placeholder="field.emptyText"
              :aria-describedby="commonValue(field) ? undefined : `launch-common-note-${index}`"
              @input="updateCommon(field, $event.target.value)" />
            <small v-if="!commonValue(field)" :id="`launch-common-note-${index}`" class="field-hint launch-common-note">{{ field.emptyText }}</small>
          </label>
        </div>
        <p class="field-hint">内存示例只填入草稿，请结合机器资源确认。留空的常用字段不会写入启动参数：堆、栈、编码由 JVM 决定，端口由应用决定。应用端口修改后请检查服务器健康检查目标。</p>
        <p v-if="commonValue(commonFields[5]) && settings.check?.portEnabled && settings.check?.port && commonValue(commonFields[5]) !== settings.check.port" class="form-error">应用端口与服务器配置的端口检查目标不同，请核对 config/.env。</p>
        <div class="row-actions"><button type="button" class="button button-secondary" :disabled="saving" @click="preset('256m', '512m')">256m / 512m</button><button type="button" class="button button-secondary" :disabled="saving" @click="preset('512m', '1024m')">512m / 1024m</button></div>
        <div class="row-actions"><button type="button" class="button button-secondary" :disabled="saving" @click="bulk.jvmArgs = '-XX:+UseG1GC'; addBulk('jvmArgs')">添加 G1 GC</button><button type="button" class="button button-secondary" :disabled="saving" @click="bulk.jvmArgs = '-XX:+HeapDumpOnOutOfMemoryError'; addBulk('jvmArgs')">添加 OOM 堆转储</button></div>
        <dl class="launch-command">
          <dt>Java</dt><dd><code>{{ settings.java }}</code></dd>
          <dt>JAR</dt><dd><code>{{ settings.jar }}</code></dd>
          <dt>健康检查</dt><dd><code>{{ settings.check?.url || '未配置 URL' }}</code></dd>
          <dt>端口检查</dt><dd><code>{{ settings.check?.portEnabled && settings.check?.port ? settings.check.port : '未配置' }}</code></dd>
        </dl>
        <p class="field-hint">参数按表格顺序传入，来源按参数值与脚本默认值对照。</p>
        <table class="launch-table" aria-label="Java 启动参数">
          <colgroup><col class="launch-col-name" /><col /><col class="launch-col-source" /><col class="launch-col-actions" /></colgroup>
          <thead><tr><th scope="col">参数名</th><th scope="col">值</th><th scope="col">来源</th><th scope="col">操作</th></tr></thead>
          <tbody v-for="section in displayedSections" :key="section.key">
            <tr class="launch-category">
              <th scope="rowgroup" colspan="3">{{ section.name }}</th>
              <td><button class="button button-small button-plain" type="button" :disabled="saving"
                :aria-label="'添加' + section.name" @click="addRow(section.key)"><UiIcon name="plus" :size="14" />添加</button></td>
            </tr>
            <template v-for="({ row, name, value, label, isDefault }, index) in section.rows" :key="row.id">
              <tr class="launch-arg-row">
                <th scope="row" class="launch-name"><code v-if="name">{{ name }}</code><span v-else>待填写</span><small v-if="label">{{ label }}</small></th>
                <td class="launch-value"><code v-if="value">{{ value }}</code><span v-else class="field-hint">{{ value === '' ? '空值' : '—' }}</span></td>
                <td class="launch-source"><span :class="{ 'launch-custom': !isDefault }">{{ isDefault ? '脚本默认' : '自定义' }}</span></td>
                <td class="launch-row-actions">
                  <button class="button button-small button-plain" type="button" :disabled="saving || index === 0" @click="moveRow(section.key, index, -1)">↑</button>
                  <button class="button button-small button-plain" type="button" :disabled="saving || index === section.rows.length - 1" @click="moveRow(section.key, index, 1)">↓</button>
                  <button class="button button-small button-plain" type="button" :disabled="saving" :aria-expanded="editingId === row.id"
                    :aria-label="'编辑' + section.name + ' ' + (index + 1)" @click="editRow(row.id)">编辑</button>
                  <button class="icon-button danger-text" type="button" :disabled="saving" :aria-label="'删除' + section.name + ' ' + (index + 1)"
                    title="删除参数" @click="removeRow(section.key, index)"><UiIcon name="trash" :size="16" /></button>
                </td>
              </tr>
              <tr v-if="editingId === row.id" class="launch-edit-row">
                <td colspan="4">
                  <label :for="`launch-arg-${row.id}`">完整参数</label>
                  <textarea :id="`launch-arg-${row.id}`" v-model="row.value" class="path-input" rows="2" :disabled="saving"
                    :placeholder="section.example" autocomplete="off" spellcheck="false" @keydown.enter.prevent />
                  <button class="button button-small button-secondary" type="button" :disabled="saving" @click="editingId = null">完成编辑</button>
                </td>
              </tr>
            </template>
            <tr v-if="!section.rows.length"><td colspan="4" class="field-hint launch-empty">暂无参数</td></tr>
          </tbody>
        </table>
        <details v-for="section in sections" :key="section.key + '-bulk'" class="form-advanced"><summary>批量添加{{ section.name }}</summary>
          <textarea :disabled="saving" v-model="bulk[section.key]" class="path-input" rows="3" placeholder="每行一个完整参数" />
          <button class="button button-secondary" type="button" :disabled="saving" @click="addBulk(section.key)">添加参数</button>
        </details>
        </section>
        <details class="form-advanced launch-preview" open>
          <summary>完整启动命令</summary>
          <p v-if="hasChanges" class="field-hint">当前为草稿预览，保存参数后生效。</p>
          <template v-if="commandPreview">
            <pre ref="commandText"><code>{{ commandPreview }}</code></pre>
            <div class="launch-copy">
              <button class="button button-small button-secondary" type="button" @click="copyCommand">复制命令</button>
              <span class="field-hint" role="status">{{ copyStatus }}</span>
            </div>
          </template>
          <p v-else class="field-hint">填完每一行参数后可预览命令。</p>
        </details>
        <template v-if="reviewing">
          <p class="field-hint" role="status">{{ reviewSummary }}</p>
          <template v-if="argumentValuesChanged">
            <p class="field-hint">参数变化（+ 新增，- 删除，共 {{ changeCount }} 项）</p>
            <pre class="launch-review" role="region" aria-label="参数变化" tabindex="0"><code v-for="(change, index) in argumentChanges" :key="index" :class="'argument-' + change.type">{{ change.type === 'add' ? '+ ' : change.type === 'remove' ? '- ' : '  ' }}{{ change.text }}
</code></pre>
          </template>
          <p v-else class="field-hint">参数值没有变化。</p>
        </template>
        <p v-if="error" class="form-error" role="alert">{{ error }}</p>
        <div class="modal-actions launch-actions" style="flex-wrap: wrap">
          <span class="field-hint launch-apply-note">参数在下次启动或重启时生效。</span>
          <button class="button button-secondary" type="button" :disabled="saving" @click="fillDraft(settings.defaults)">填入默认值</button>
          <button class="button button-primary" type="submit" :disabled="saving">{{ submitLabel }}</button>
        </div>
      </form>
      <template v-else-if="error">
        <p class="form-error" role="alert">{{ error }}</p>
        <div class="modal-actions"><button class="button button-secondary" type="button" @click="load">重试</button></div>
      </template>
    </section>
  </component>
</template>
