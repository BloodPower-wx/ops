<script setup>
import { computed, ref } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'

const props = defineProps({ request: { type: Function, required: true } })
const emit = defineEmits(['close', 'imported'])

const busy = ref(false)
const error = ref('')
const fileName = ref('')
const documentData = ref(null)
const preview = ref(null)
const skipConflicts = ref(false)
const conflicts = computed(() => preview.value?.conflicts ?? [])
const canImport = computed(() => Boolean(
  preview.value && documentData.value && !busy.value && (!conflicts.value.length || skipConflicts.value)
))

async function readFile(event) {
  if (busy.value) return
  preview.value = null
  documentData.value = null
  skipConflicts.value = false
  error.value = ''
  const file = event.target?.files?.[0]
  if (event.target) event.target.value = ''
  fileName.value = file?.name ?? ''
  if (!file) return
  if (file.size > 4 * 1024 * 1024) { error.value = 'JSON 文件超过 4 MiB 上限。'; return }
  if (!/\.json$/i.test(file.name)) { error.value = '请选择 .json 格式的导出文件。'; return }
  busy.value = true
  try {
    let data
    try { data = JSON.parse((await file.text()).replace(/^\uFEFF/, '')) }
    catch { throw new Error('JSON 文件格式不正确，请检查文件内容。') }
    const result = await props.request('/api/frontend/transfer/preview', { method: 'POST', body: JSON.stringify(data) })
    documentData.value = data
    preview.value = result
  } catch (cause) {
    error.value = cause?.message || '读取导入预览失败。'
  } finally {
    busy.value = false
  }
}

async function confirmImport() {
  if (!canImport.value) return
  busy.value = true
  error.value = ''
  try {
    const result = await props.request('/api/frontend/transfer/import' + (skipConflicts.value ? '?onConflict=skip' : ''), {
      method: 'POST',
      body: JSON.stringify(documentData.value),
    })
    emit('imported', result)
  } catch (cause) {
    error.value = cause?.message || '导入失败，请重试。'
    preview.value = null
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <OpsDialog class="frontend-transfer-dialog" labelledby="frontend-import-title" :busy="busy" @close="emit('close')">
    <section class="modal-section frontend-transfer-section">
      <div class="modal-heading">
        <h2 id="frontend-import-title">导入前端项目配置</h2>
        <button class="icon-button" type="button" aria-label="关闭导入窗口" :disabled="busy" @click="emit('close')"><UiIcon name="close" /></button>
      </div>
      <p class="confirm-copy">导入会恢复手动项目的名称和目录，以及内置应用的发布目录覆盖与移出标记。目录会按<strong>当前服务器</strong>重新校验安全与冲突，不会删除服务器上的文件。</p>

      <label class="import-file-label" for="frontend-json-file">选择 JSON 文件</label>
      <input id="frontend-json-file" type="file" accept=".json,application/json" :disabled="busy" @change="readFile" />
      <p v-if="fileName" class="field-hint">{{ fileName }}</p>
      <p v-if="busy" class="field-hint" role="status">正在处理…</p>

      <div v-if="preview" class="import-preview">
        <h3>导入预览</h3>
        <p>新增 {{ preview.added }} 个手动项目、更新 {{ preview.updated }} 个手动项目，应用 {{ preview.settingsCount }} 项内置设置。</p>
        <p v-if="preview.skipped" class="field-hint">{{ preview.skipped }} 个无变化的手动项目将自动跳过。</p>
        <section v-if="conflicts.length" class="import-conflicts" aria-labelledby="frontend-import-conflict-title">
          <h3 id="frontend-import-conflict-title">{{ conflicts.length }} 个冲突或不可用项</h3>
          <ul>
            <li v-for="(item, index) in conflicts" :key="index">
              <strong>{{ item.kind === 'service' ? '内置应用' : '手动项目' }} · {{ item.name }}</strong>
              <code v-if="item.dir">{{ item.dir }}</code>
              <p>{{ item.reason }}</p>
            </li>
          </ul>
          <label class="import-skip-option"><input v-model="skipConflicts" type="checkbox" :disabled="busy" />跳过冲突或不可用项，只导入其余有效内容</label>
        </section>
      </div>

      <p v-if="error" class="notice notice-error" role="alert"><span>{{ error }}</span></p>
      <div class="modal-actions">
        <button class="button button-secondary" type="button" :disabled="busy" @click="emit('close')">取消</button>
        <button class="button button-primary" type="button" :disabled="!canImport" @click="confirmImport">{{ busy ? '正在导入…' : '确认导入' }}</button>
      </div>
    </section>
  </OpsDialog>
</template>
