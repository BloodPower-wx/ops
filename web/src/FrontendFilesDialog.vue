<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import DiffView from './DiffView.vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import { flattenTree } from './fileTree.js'
import { formatBytes } from './domain.js'

const props = defineProps({
  target: { type: Object, required: true },
  request: { type: Function, required: true },
  pageBusy: Boolean,
})
const emit = defineEmits(['close', 'saved'])

const endpoint = computed(() => props.target.kind === 'custom'
  ? `/api/frontend/custom/${encodeURIComponent(props.target.targetId)}/files`
  : `/api/services/${encodeURIComponent(props.target.serviceId || props.target.targetId)}/frontend/files`)
const folders = reactive({})
const expanded = reactive({})
const rows = computed(() => flattenTree(folders, expanded))
const rootLoading = ref(true)
const folderError = ref('')
const current = ref(null)
const currentPath = ref('')
const original = ref('')
const draft = ref('')
const eol = ref('\n')
const busy = ref(false)
const saving = ref(false)
const review = ref(false)
const error = ref('')
const notice = ref('')
let openSeq = 0

const dirty = computed(() => Boolean(current.value?.preview) && !current.value.mixed && draft.value !== original.value)
const editable = computed(() => Boolean(current.value?.preview) && !current.value.mixed && !props.pageBusy && !saving.value && !busy.value)

function formatDate(value) {
  return value ? new Date(value).toLocaleString('zh-CN') : ''
}

function isExpanded(path) { return expanded[path] === true }

async function loadFolder(path) {
  const result = await props.request(`${endpoint.value}?path=${encodeURIComponent(path)}`)
  folders[path] = Array.isArray(result?.entries) ? result.entries : []
}

async function loadRoot() {
  rootLoading.value = true
  folderError.value = ''
  try {
    await loadFolder('')
  } catch (cause) {
    folderError.value = cause?.message || '无法读取目录。'
    folders[''] = []
  } finally {
    rootLoading.value = false
  }
}

async function toggleFolder(path) {
  if (expanded[path]) { expanded[path] = false; return }
  try {
    await loadFolder(path)
    expanded[path] = true
    folderError.value = ''
  } catch (cause) {
    error.value = cause?.message || '展开目录失败。'
  }
}

async function refreshTree() {
  await loadRoot()
  const paths = Object.keys(expanded).filter(path => expanded[path])
  await Promise.allSettled(paths.map(path => loadFolder(path)))
  if (currentPath.value && !dirty.value && current.value?.preview) await openFile(currentPath.value, { force: true })
}

function applyFileResult(result, path) {
  const text = result?.content ?? ''
  const hasCRLF = text.includes('\r\n')
  const withoutCRLF = text.replaceAll('\r\n', '')
  const mixed = (hasCRLF && /[\r\n]/.test(withoutCRLF)) || (!hasCRLF && text.includes('\r'))
  current.value = { ...result, mixed }
  currentPath.value = path
  eol.value = hasCRLF ? '\r\n' : '\n'
  original.value = text.replaceAll('\r\n', '\n')
  draft.value = original.value
  review.value = false
}

async function openFile(path, { force = false } = {}) {
  if (busy.value || saving.value) return
  if (!force && dirty.value && !window.confirm('当前文件有未保存的修改，放弃修改？')) return
  const seq = ++openSeq
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    const result = await props.request(`${endpoint.value}?path=${encodeURIComponent(path)}`)
    if (seq !== openSeq) return
    applyFileResult(result, path)
  } catch (cause) {
    if (seq === openSeq) error.value = cause?.message || '读取文件失败。'
  } finally {
    if (seq === openSeq) busy.value = false
  }
}

function reloadCurrent() {
  if (!currentPath.value) return
  return openFile(currentPath.value, { force: false })
}

function resetDraft() {
  if (saving.value || busy.value) return
  if (dirty.value && !window.confirm('放弃当前未保存的修改，恢复到服务器上的内容？')) return
  draft.value = original.value
  review.value = false
}

function inspect() {
  if (saving.value || busy.value || !dirty.value || !editable.value) return
  error.value = ''
  notice.value = ''
  review.value = true
}

function encodedDraft() {
  return eol.value === '\r\n' ? draft.value.replaceAll('\n', '\r\n') : draft.value
}

async function save() {
  if (saving.value || busy.value || !dirty.value) return
  if (props.pageBusy) {
    error.value = '上传或版本还原进行中，请等待完成后再保存文件。'
    return
  }
  const path = currentPath.value
  const sentContent = encodedDraft()
  saving.value = true
  error.value = ''
  notice.value = ''
  try {
    const updated = await props.request(`${endpoint.value}?path=${encodeURIComponent(path)}`, {
      method: 'PUT',
      headers: { 'If-Match': current.value.version },
      body: JSON.stringify({ content: sentContent }),
    })
    applyFileResult({ ...updated, content: sentContent, version: updated?.version || current.value.version }, path)
    notice.value = '文件已直接覆盖保存，未生成历史备份。'
    emit('saved', { path })
  } catch (cause) {
    if (cause?.status === 412) {
      review.value = false
      error.value = (cause.message || '服务器文件已变化') + '。你的草稿已保留，可点击「重新加载」查看服务器最新内容后再修改。'
    } else {
      error.value = cause?.message || '保存失败，请稍后重试。'
    }
  } finally {
    saving.value = false
  }
}

function warnBeforeUnload(event) {
  if (!dirty.value) return
  event.preventDefault?.()
  event.returnValue = ''
}

function requestClose() {
  if (saving.value) return
  if (dirty.value && !window.confirm('当前文件有未保存的修改，确定关闭并放弃修改？')) return
  emit('close')
}

onMounted(() => {
  window.addEventListener?.('beforeunload', warnBeforeUnload)
  void loadRoot()
})
onBeforeUnmount(() => {
  window.removeEventListener?.('beforeunload', warnBeforeUnload)
})
</script>

<template>
  <OpsDialog variant="frontend-files" labelledby="frontend-files-title" :busy="saving" @close="requestClose">
    <div class="frontend-files-modal">
      <header class="frontend-files-head">
        <div>
          <h2 id="frontend-files-title">文件浏览与修改 · {{ target.name }}</h2>
          <p>当前目录：<code>{{ target.dir }}</code>（仅限此目录内部）</p>
        </div>
        <button class="icon-button" type="button" aria-label="关闭文件窗口" :disabled="saving" @click="requestClose"><UiIcon name="close" /></button>
      </header>
      <div class="frontend-files-tip">
        <span>支持查看目录结构并编辑保存 UTF-8 文本文件（不超过 2 MiB）。保存为<strong>直接覆盖原文件，不生成历史备份</strong>；符号链接不可访问。</span>
        <button class="button button-secondary button-small" type="button" :disabled="rootLoading || busy || saving" @click="refreshTree">刷新目录</button>
      </div>

      <div v-if="error" class="notice notice-error" role="alert"><span>{{ error }}</span></div>
      <div v-if="notice" class="notice notice-success" role="status"><span>{{ notice }}</span></div>

      <div class="files-layout frontend-files-layout">
        <aside class="files-tree" aria-label="前端文件目录">
          <div class="frontend-tree-heading">目录结构</div>
          <p v-if="rootLoading" class="files-tree-message" role="status">正在加载目录…</p>
          <div v-else-if="folderError" class="files-tree-message" role="alert">
            <p>{{ folderError }}</p>
            <button class="button button-secondary button-small" type="button" @click="loadRoot">重试读取</button>
          </div>
          <template v-else>
            <p v-if="!rows.length" class="files-tree-message">目录为空</p>
            <button v-for="row in rows" :key="row.path" type="button" class="file-row" :style="{ '--indent': row.depth * 14 + 'px' }" :title="row.path + (!row.available ? '（符号链接或特殊文件不可访问）' : '')" :disabled="busy || saving || !row.available" :class="{ selected: !row.directory && currentPath === row.path }" :aria-expanded="row.directory ? isExpanded(row.path) : undefined" @click="row.directory ? toggleFolder(row.path) : openFile(row.path)">
              <UiIcon v-if="row.directory" name="chevron" :size="12" class="file-chevron" :class="{ open: isExpanded(row.path) }" />
              <UiIcon v-else name="file" :size="13" class="file-icon" />
              <span class="file-name">{{ row.name }}</span>
              <small v-if="row.available && !row.directory">{{ formatBytes(row.size) }}</small>
            </button>
          </template>
        </aside>

        <section class="file-editor" aria-label="文件内容">
          <div v-if="!current" class="file-empty">
            <strong>选择左侧文件查看内容</strong>
            <p>可展开文件夹浏览目录结构；点击 .html、.js、.css、.json 等文本文件可直接编辑保存。</p>
            <p class="file-empty-hint">目录尚未发布时左侧会提示目录不存在，上传一次 ZIP 后即可浏览。</p>
          </div>
          <template v-else>
            <div class="file-header">
              <strong :title="currentPath">{{ currentPath }}</strong>
              <span class="file-badge" :class="editable && current.preview && !current.mixed ? 'file-badge-editable' : 'file-badge-readonly'">{{ current.preview && !current.mixed ? (pageBusy ? '任务中暂不可改' : '可编辑') : '仅查看' }}</span>
              <span>{{ formatBytes(current.size) }}</span>
              <span v-if="current.modified">{{ formatDate(current.modified) }}</span>
              <span v-if="dirty" class="file-dirty">未保存</span>
              <button class="button button-plain button-small" type="button" :disabled="busy || saving" @click="reloadCurrent">重新加载</button>
            </div>

            <p v-if="!current.preview" class="file-edit-hint">文件较大（超过 2 MiB）或为二进制/非 UTF-8 内容，仅显示基本信息，不支持在线编辑。</p>
            <p v-else-if="current.mixed" class="file-edit-hint">文件包含混合换行格式，为避免改坏格式仅供查看。</p>

            <template v-if="current.preview">
              <div v-if="!review" class="file-input"><textarea v-model="draft" :readonly="!editable" spellcheck="false" aria-label="文件内容"></textarea></div>
              <DiffView v-else :before="original" :after="draft" left-label="原文件" right-label="修改后" title="差异" />
              <div class="file-actions">
                <span class="file-actions-hint">{{ review ? '确认差异无误后写入，保存后立即生效，不会生成备份' : '保存后立即生效（nginx 无需重启），但不会生成备份' }}</span>
                <button v-if="review" class="button button-secondary" type="button" :disabled="saving || busy" @click="review = false">返回编辑</button>
                <button v-else class="button button-secondary" type="button" :disabled="saving || !dirty" @click="resetDraft">放弃未保存修改</button>
                <button v-if="!review" class="button button-secondary" type="button" :disabled="saving || busy || !dirty || !editable || pageBusy" @click="inspect">审阅差异</button>
                <button v-else class="button button-primary" type="button" :disabled="saving || busy || !dirty || !editable || pageBusy" @click="save">{{ saving ? '正在保存…' : '确认写入' }}</button>
              </div>
            </template>
          </template>
        </section>
      </div>
    </div>
  </OpsDialog>
</template>
