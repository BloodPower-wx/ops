<script setup>
import { computed, ref } from 'vue'
import OpsDialog from './OpsDialog.vue'
import Button from './components/ui/Button.vue'
import DropdownMenu from './components/ui/DropdownMenu.vue'
import DropdownMenuItem from './components/ui/DropdownMenuItem.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({ request: { type: Function, required: true }, groups: { type: Array, default: () => [] } })
const emit = defineEmits(['imported'])
const importOpen = ref(false)
const exportOpen = ref(false)
const exportData = ref(null)
const selectedGroupIds = ref([])
const skipConflicts = ref(false)
const conflicts = computed(() => preview.value?.conflicts ?? [])
const exportJSON = computed(() => {
  if (!exportData.value) return ''
  const pretty = JSON.stringify(exportData.value, null, 2)
  return new Blob([pretty + '\n']).size <= 4 * 1024 * 1024 ? pretty : JSON.stringify(exportData.value)
})
const busy = ref(false)
const error = ref('')
const fileName = ref('')
const documentData = ref(null)
const preview = ref(null)

function openImport() {
  error.value = ''
  preview.value = null
  documentData.value = null
  skipConflicts.value = false
  fileName.value = ''
  importOpen.value = true
}

function openExport() {
  error.value = ''
  exportData.value = null
  selectedGroupIds.value = props.groups.map(group => group.id)
  exportOpen.value = true
}

function setGroupSelected(id, checked) {
  if (busy.value) return
  exportData.value = null
  error.value = ''
  selectedGroupIds.value = checked ? [...new Set([...selectedGroupIds.value, id])] : selectedGroupIds.value.filter(value => value !== id)
}

function selectAllGroups(checked) {
  exportData.value = null
  selectedGroupIds.value = checked ? props.groups.map(group => group.id) : []
}

async function previewExport() {
  if (busy.value || !selectedGroupIds.value.length) return
  busy.value = true
  error.value = ''
  exportData.value = null
  try {
    const params = new URLSearchParams()
    selectedGroupIds.value.forEach(id => params.append('group', id))
    exportData.value = await props.request('/api/inventory/export?' + params)
  } catch (cause) {
    error.value = cause.message
  } finally {
    busy.value = false
  }
}

function downloadExport() {
  if (!exportData.value || busy.value) return
  const url = URL.createObjectURL(new Blob([exportJSON.value + '\n'], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `jar-ops-inventory-${new Date().toISOString().slice(0, 10)}.json`
  document.body.append(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

async function readFile(event) {
  if (busy.value) return
  preview.value = null
  documentData.value = null
  skipConflicts.value = false
  error.value = ''
  const file = event.target.files?.[0]
  event.target.value = ''
  fileName.value = file?.name ?? ''
  if (!file) return
  if (file.size > 4 * 1024 * 1024) { error.value = 'JSON 文件超过 4 MiB 上限。'; return }
  busy.value = true
  try {
    let data
    try { data = JSON.parse((await file.text()).replace(/^\uFEFF/, '')) }
    catch { throw new Error('JSON 文件格式不正确，请检查文件内容。') }
    const result = await props.request('/api/inventory/import/preview', { method: 'POST', body: JSON.stringify(data) })
    documentData.value = data
    preview.value = result
  } catch (cause) {
    error.value = cause.message
  } finally {
    busy.value = false
  }
}

async function confirmImport() {
  if (busy.value || !preview.value || !documentData.value || (conflicts.value.length && !skipConflicts.value)) return
  busy.value = true
  error.value = ''
  try {
    const result = await props.request('/api/inventory/import' + (skipConflicts.value ? '?onConflict=skip' : ''), { method: 'POST', body: JSON.stringify(documentData.value) })
    importOpen.value = false
    preview.value = null
    documentData.value = null
    emit('imported', result)
  } catch (cause) {
    error.value = cause.message
    preview.value = null
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="inventory-transfer-actions">
    <DropdownMenu>
      <template #trigger>
        <Button variant="outline" :disabled="busy">导入 / 导出<UiIcon name="down" :size="13" /></Button>
      </template>
      <template #default="{ afterClose }">
        <DropdownMenuItem @select="afterClose(openImport)">导入 JSON</DropdownMenuItem>
        <DropdownMenuItem @select="afterClose(openExport)">导出 JSON</DropdownMenuItem>
      </template>
    </DropdownMenu>
    <p v-if="error && !importOpen && !exportOpen" class="form-error" role="alert">{{ error }}</p>
  </div>
  <OpsDialog v-if="exportOpen" class="inventory-export-dialog" labelledby="inventory-export-title" :busy="busy" @close="exportOpen = false">
    <section class="modal-section inventory-export">
      <div class="modal-heading"><h2 id="inventory-export-title">导出应用登记</h2><button class="icon-button" type="button" aria-label="关闭导出" :disabled="busy" @click="exportOpen = false"><UiIcon name="close" /></button></div>
      <p class="confirm-copy">选择业务组，预览 JSON 后下载。</p>
      <div class="export-selection-toolbar"><strong>业务组</strong><button type="button" class="button button-small button-plain" :disabled="busy" @click="selectAllGroups(true)">全选</button><button type="button" class="button button-small button-plain" :disabled="busy" @click="selectAllGroups(false)">清空</button></div>
      <div class="export-group-list"><label v-for="group in groups" :key="group.id"><input type="checkbox" :checked="selectedGroupIds.includes(group.id)" :disabled="busy" @change="setGroupSelected(group.id, $event.target.checked)" /><span><strong>{{ group.name }}</strong><code>{{ group.id }}</code></span><small>{{ group.services?.length ?? 0 }} 个应用</small></label><p v-if="!groups.length" class="field-hint">暂无业务组。</p></div>
      <p v-if="busy" class="field-hint" role="status">正在生成预览…</p>
      <div v-if="exportData" class="export-json-preview"><h3>JSON 预览 · {{ exportData.groups.length }} 个业务组</h3><pre tabindex="0" aria-label="导出 JSON 内容"><code>{{ exportJSON }}</code></pre></div>
      <p v-if="error" class="form-error" role="alert">{{ error }}</p>
      <div class="modal-actions"><button class="button button-secondary" type="button" :disabled="busy" @click="exportOpen = false">取消</button><button class="button button-secondary" type="button" :disabled="busy || !selectedGroupIds.length" @click="previewExport">生成预览</button><button class="button button-primary" type="button" :disabled="busy || !exportData" @click="downloadExport">下载 JSON</button></div>
    </section>
  </OpsDialog>
  <OpsDialog v-if="importOpen" labelledby="inventory-import-title" :busy="busy" @close="importOpen = false">
    <section class="modal-section inventory-import">
      <div class="modal-heading"><h2 id="inventory-import-title">导入应用登记</h2><button class="icon-button" type="button" aria-label="关闭导入" :disabled="busy" @click="importOpen = false"><UiIcon name="close" /></button></div>
      <p class="confirm-copy">导入业务组、应用顺序和启动参数。应用目录和脚本路径会按当前服务器校验。</p>
      <label class="import-file-label" for="inventory-json-file">选择 JSON 文件</label>
      <input id="inventory-json-file" type="file" accept=".json,application/json" :disabled="busy" @change="readFile" />
      <p v-if="fileName" class="field-hint">{{ fileName }}</p>
      <p v-if="busy" class="field-hint" role="status">正在处理…</p>
      <div v-if="preview" class="import-preview">
        <h3>导入预览</h3>
        <p>新增 {{ preview.addedGroups }} 个业务组、{{ preview.addedServices }} 个应用。</p>
        <p class="field-hint">{{ preview.skippedGroups }} 个业务组、{{ preview.skippedServices }} 个应用与已有登记相同，将跳过。</p>
        <section v-if="conflicts.length" class="import-conflicts" aria-labelledby="import-conflict-title">
          <h3 id="import-conflict-title">{{ conflicts.length }} 个冲突项</h3>
          <ul><li v-for="item in conflicts" :key="item.kind + item.id"><strong>{{ item.kind === 'group' ? '业务组' : '应用' }} · {{ item.name }}</strong><code>{{ item.id }}</code><p>{{ item.reason }}<template v-if="item.kind === 'group'">（含 {{ item.serviceCount ?? 0 }} 个应用）</template></p></li></ul>
          <label class="import-skip-option"><input v-model="skipConflicts" type="checkbox" :disabled="busy" />跳过冲突项，导入其余内容</label>
        </section>
        <ul><li v-for="group in documentData.groups" :key="group.id"><strong>{{ group.name }}</strong><code>{{ group.id }}</code><span>{{ group.services.length }} 个应用</span></li></ul>
      </div>
      <p v-if="error" class="form-error" role="alert">{{ error }}</p>
      <div class="modal-actions"><button class="button button-secondary" type="button" :disabled="busy" @click="importOpen = false">取消</button><button class="button button-primary" type="button" :disabled="busy || !preview || (conflicts.length > 0 && !skipConflicts)" @click="confirmImport">确认导入</button></div>
    </section>
  </OpsDialog>
</template>
