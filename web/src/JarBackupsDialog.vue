<script setup>
import { computed, onMounted, ref } from 'vue'
import OpsDialog from './OpsDialog.vue'
import UiIcon from './UiIcon.vue'
import { formatBytes } from './domain.js'

const props = defineProps({
  service: { type: Object, required: true },
  request: { type: Function, required: true },
  serviceBusy: Boolean,
})
const emit = defineEmits(['close', 'restored'])

const current = ref(null)
const backups = ref([])
const problem = ref('')
const limit = ref(20)
const loading = ref(true)
const error = ref('')
const restoreError = ref('')
const confirmingId = ref('')
const restoringId = ref('')

const endpoint = computed(() => `/api/services/${encodeURIComponent(props.service.id)}/jar`)

async function load() {
  loading.value = true
  error.value = ''
  problem.value = ''
  try {
    const [jarResult, history] = await Promise.all([
      props.request(endpoint.value).catch(() => null),
      props.request(`${endpoint.value}/backups`),
    ])
    current.value = jarResult
    backups.value = Array.isArray(history?.backups) ? history.backups : []
    problem.value = typeof history?.problem === 'string' ? history.problem : ''
    if (history?.limit > 0) limit.value = history.limit
  } catch (cause) {
    error.value = cause.message
  } finally {
    loading.value = false
  }
}

function fileLabel(backup) {
  if (backup.name) return backup.name
  return backup.id === 'legacy' ? 'previous.jar（旧版备份）' : `${backup.id}.jar`
}

function formatSaved(value) {
  const date = new Date(value)
  return Number.isNaN(date.valueOf()) ? String(value) : date.toLocaleString('zh-CN', { hour12: false })
}

function requestClose() {
  if (!restoringId.value) emit('close')
}

async function restoreVersion(backup) {
  if (restoringId.value || props.serviceBusy) return
  if (confirmingId.value !== backup.id) {
    confirmingId.value = backup.id
    restoreError.value = ''
    return
  }
  restoringId.value = backup.id
  restoreError.value = ''
  try {
    const result = await props.request(`${endpoint.value}/restore`, {
      method: 'POST',
      body: JSON.stringify({ path: backup.path, sha256: backup.sha256, id: backup.id }),
    })
    if (!result?.jobId) throw new Error('服务端未返回任务编号。')
    emit('restored', { jobId: result.jobId })
  } catch (cause) {
    restoreError.value = cause.message
    confirmingId.value = ''
  } finally {
    restoringId.value = ''
  }
}

onMounted(load)
</script>

<template>
  <OpsDialog labelledby="jar-backups-title" :busy="Boolean(restoringId)" class="jar-backups-dialog" @close="requestClose">
    <section class="modal-section">
      <div class="modal-heading">
        <div>
          <h2 id="jar-backups-title">历史版本 · {{ service.name }}</h2>
          <p class="field-hint jar-backups-subtitle">上传或还原替换 JAR 时，会自动把被替换的旧版本备份到数据库同级的 jar-backups 目录（最多保留 {{ limit }} 个，超出自动清理最旧版本）。列表中的长文件名是便于识别的展示名；还原会停止应用、替换 JAR 并启动，并在底部运行现场直接看日志。</p>
        </div>
        <button type="button" class="icon-button" aria-label="关闭历史版本对话框" :disabled="Boolean(restoringId)" @click="requestClose">
          <UiIcon name="close" />
        </button>
      </div>

      <div v-if="current?.path" class="jar-current-summary">
        <span>当前磁盘 JAR</span>
        <code :title="current.path">{{ current.path }}</code>
        <span v-if="current.size">{{ formatBytes(current.size) }}</span>
        <span v-if="current.modified">更新于 {{ formatSaved(current.modified) }}</span>
      </div>

      <div v-if="error || restoreError" class="notice notice-error" role="alert">
        <span>{{ restoreError || error }}</span>
        <button v-if="error" class="notice-action" type="button" @click="load">重试</button>
      </div>
      <div v-if="problem" class="notice notice-warning" role="status">
        <span>{{ problem }}</span>
      </div>

      <p v-if="loading" class="confirm-copy" role="status">正在读取历史版本…</p>
      <p v-else-if="!backups.length" class="jar-backups-empty">{{ problem ? '暂时无法列出历史版本，请先处理上方的路径确认提示。' : '暂无历史版本。上传新 JAR 替换现有版本后，被替换的旧版本会自动备份到这里。' }}</p>
      <ul v-else class="jar-backups-list" aria-label="JAR 历史版本列表">
        <li v-for="(backup, index) in backups" :key="backup.id" class="jar-backup-item">
          <div class="jar-backup-info">
            <div class="jar-backup-name-line">
              <code>{{ fileLabel(backup) }}</code>
              <span v-if="index === 0" class="jar-backup-tag">最新备份</span>
            </div>
            <small>
              备份于 {{ formatSaved(backup.saved) }} · {{ formatBytes(backup.size) }} · SHA-256
              <code :title="backup.sha256">{{ backup.sha256.slice(0, 12) }}</code>
            </small>
          </div>
          <div class="jar-backup-actions">
            <template v-if="confirmingId === backup.id">
              <span class="field-hint">停止并恢复此版本？</span>
              <button type="button" class="button button-primary button-small" :disabled="Boolean(restoringId) || serviceBusy" @click="restoreVersion(backup)">
                {{ restoringId === backup.id ? '正在提交…' : '确认还原' }}
              </button>
              <button type="button" class="button button-secondary button-small" :disabled="Boolean(restoringId)" @click="confirmingId = ''; restoreError = ''">取消</button>
            </template>
            <button v-else type="button" class="button button-secondary button-small" :disabled="Boolean(restoringId) || serviceBusy"
              :title="serviceBusy ? '应用正在执行任务，请稍后还原' : undefined" @click="restoreVersion(backup)">还原此版本</button>
          </div>
        </li>
      </ul>

      <p v-if="serviceBusy" class="field-hint">应用正在执行任务，任务完成后才能还原。</p>
      <div class="modal-actions">
        <button type="button" class="button button-secondary" :disabled="loading || Boolean(restoringId)" @click="load">刷新</button>
        <button type="button" class="button button-secondary" :disabled="Boolean(restoringId)" @click="requestClose">关闭</button>
      </div>
    </section>
  </OpsDialog>
</template>
