import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, ref, shallowRef } from 'vue'
import { formatBytes } from '../src/domain.js'

const read = name => readFileSync(new URL('../src/' + name, import.meta.url), 'utf8')

function uploadDialog({ metadata, confirm = () => true } = {}) {
  const requests = []
  const events = []
  const mounted = []
  const restarts = []
  class FakeXHR {
    upload = {}
    open(method, url) { Object.assign(this, { method, url }); requests.push(this) }
    send(body) { this.body = body }
    abort() { this.aborted = true; this.onabort?.() }
  }
  class FakeFormData {
    append(name, file) { Object.assign(this, { name, file }) }
  }
  const setup = read('JarUploadDialog.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const dialog = runInNewContext(`${setup}\n;({ chooseFile, clearSelectedFile, cancelUpload, resetForReupload, dragging, onDragOver, onDragLeave, onDrop, targetPath, startUpload, progress, progressPercent, progressText, error, notice, file, fileProblem, canSubmitUpload, uploading, result, requestClose, restartNow })`, {
    computed, ref, shallowRef, formatBytes,
    defineProps: () => ({
      service: { id: 'app' }, request: async () => {
        if (!metadata) throw Object.assign(new Error('未找到 JAR'), { status: 404 })
        return metadata
      },
      restart: async (service, jar) => { restarts.push([service.id, jar?.path, jar?.sha256]) },
    }),
    defineEmits: () => (...args) => events.push(args),
    onMounted: callback => mounted.push(callback),
    onBeforeUnmount() {},
    window: { confirm },
    XMLHttpRequest: FakeXHR, FormData: FakeFormData,
  })
  const loaded = Promise.all(mounted.map(callback => callback()))
  return { dialog, requests, events, loaded, restarts, restartCount: () => restarts.length }
}

const choose = (dialog, name = 'new.jar', size = 2048) => dialog.chooseFile({ target: { files: [{ name, size }] } })

test('upload entry stays visible and explains when upload is unavailable', () => {
  const page = read('FilesPage.vue')
  assert.match(page, /上传 JAR<\/button>/)
  assert.match(page, /:disabled="[^"]*jarUploadBlocked/)
  assert.match(page, /managementMode !== 'builtin'/)
  assert.match(page, /serviceBusy/)
  assert.match(page, /先切换为内置管理才能上传/)
})

test('application table has an upload JAR column right after access URL and opens the dialog in place', () => {
  const app = read('App.vue')
  assert.match(app, /<col class="column-access" \/><col class="column-jar" \/><col class="column-actions" \/>/)
  assert.match(app, /<TableHead scope="col">访问地址<\/TableHead>\s*<TableHead scope="col">JAR 版本<\/TableHead>/)
  assert.match(app, /class="jar-cell"/)
  assert.match(app, /<Button variant="outline" size="sm" class="jar-upload-btn"/)
  assert.match(app, />上传更新<\/Button>/)
  assert.match(app, />历史版本<\/Button>/)
  assert.match(app, /<JarUploadDialog v-if="authenticated && jarUploadService"/)
  assert.match(app, /<JarBackupsDialog v-if="authenticated && jarHistoryService"/)
  assert.match(app, /function jarUploadBlockedReason\(service\)/)
  assert.match(app, /managementMode !== 'builtin'/)
  assert.match(app, /isBusy\(service\.id\)/)
  // Upload restart and restore must stay on the current page and show logs in the runtime dock.
  const restart = app.match(/async function restartUploadedJar[\s\S]*?\n\}/)[0]
  assert.match(restart, /openRuntimeDock\(\[service\.id\], job\.id\)/)
  assert.doesNotMatch(restart, /navigate\(/)
  assert.match(app, /currentPage\.value === 'apps' \|\| currentPage\.value === 'files'/)
})

test('history dialog retains renamed versions and restores a chosen version by id', async () => {
  const mounted = []
  const calls = []
  const events = []
  const historyRows = [
    { id: '20261224153000-ab12', path: 'lib/app.jar', sha256: 'a'.repeat(64), size: 2048, saved: '2026-12-24T07:30:00Z' },
    { id: '20261224150000-cd34', path: 'lib/app.jar', sha256: 'b'.repeat(64), size: 1024, saved: '2026-12-24T07:00:00Z' },
  ]
  const source = read('JarBackupsDialog.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const dialog2 = runInNewContext(`${source}\n;({ backups, loading, confirmingId, restoreVersion, load })`, {
    computed, ref,
    defineProps: () => ({
      service: { id: 'app', name: '订单' },
      serviceBusy: false,
      request: async (url, options) => {
        calls.push([url, options ? JSON.parse(options.body) : null])
        if (url.endsWith('/backups')) return { path: 'lib/app.jar', backups: historyRows, limit: 20 }
        if (url.endsWith('/restore')) return { jobId: 'restore-history-job' }
        return { path: 'lib/app.jar', size: 4096, modified: '2026-12-24T08:00:00Z' }
      },
    }),
    defineEmits: () => (...args) => events.push(args),
    onMounted: callback => mounted.push(callback),
    formatBytes: value => `${value} B`,
  })
  await Promise.all(mounted.map(cb => cb()))
  assert.equal(dialog2.backups.value.length, 2)
  assert.equal(dialog2.backups.value[1].id, '20261224150000-cd34')

  // First click arms confirmation only; second click submits the restore.
  await dialog2.restoreVersion(dialog2.backups.value[1])
  assert.equal(dialog2.confirmingId.value, '20261224150000-cd34')
  assert.equal(calls.filter(([url]) => url.endsWith('/restore')).length, 0)

  await dialog2.restoreVersion(dialog2.backups.value[1])
  assert.deepEqual(calls.filter(([url]) => url.endsWith('/restore')), [
    ['/api/services/app/jar/restore', { path: 'lib/app.jar', sha256: 'b'.repeat(64), id: '20261224150000-cd34' }],
  ])
  assert.ok(events.some(([event, payload]) => event === 'restored' && payload.jobId === 'restore-history-job'))
})

test('uses current launch path or falls back to the selected filename', async () => {
  const existing = uploadDialog({ metadata: { path: 'lib/app.jar', size: 1 } })
  await existing.loaded
  choose(existing.dialog)
  assert.equal(existing.dialog.targetPath.value, 'lib/app.jar')
  const missing = uploadDialog()
  await missing.loaded
  choose(missing.dialog)
  assert.equal(missing.dialog.targetPath.value, 'new.jar')
  missing.dialog.targetPath.value = 'lib/manual.jar'
  choose(missing.dialog, 'other.jar')
  assert.equal(missing.dialog.targetPath.value, 'lib/manual.jar')
})

test('reports progress, preserves the file after failure, and waits for an explicit restart', async () => {
  const { dialog, requests, events, loaded, restarts, restartCount } = uploadDialog()
  await loaded
  choose(dialog)
  dialog.startUpload()
  const first = requests[0]
  assert.equal(first.url, '/api/services/app/jar?path=new.jar')
  first.upload.onprogress({ loaded: 1100, total: 2200, lengthComputable: true })
  assert.equal(dialog.progress.value, 1024)
  assert.match(dialog.progressText.value, /1 KiB.*2 KiB/)
  first.status = 507
  first.response = { error: '磁盘空间不足' }
  first.onload()
  assert.match(dialog.error.value, /磁盘空间不足/)
  dialog.startUpload()
  const retry = requests[1]
  assert.equal(retry.body.file.name, 'new.jar')
  retry.status = 200
  retry.response = { path: 'new.jar', size: 2048, sha256: '1234567890abcdef', backup: true, canRestart: true }
  retry.onload()
  assert.equal(dialog.result.value.sha256.slice(0, 12), '1234567890ab')
  assert.ok(events.some(([event]) => event === 'uploaded'))
  assert.equal(restartCount(), 0)
  await dialog.restartNow()
  assert.equal(restartCount(), 1)
  assert.deepEqual(restarts, [['app', 'new.jar', '1234567890abcdef']])
  assert.match(read('JarUploadDialog.vue'), /上一版已备份.*无旧文件/)
  assert.match(read('JarUploadDialog.vue'), /立即重启/)
})

test('cannot restart from the upload dialog when the launch path needs review', async () => {
  const { dialog, requests, loaded, restartCount } = uploadDialog()
  await loaded
  choose(dialog)
  dialog.startUpload()
  requests[0].status = 200
  requests[0].response = { path: 'new.jar', size: 2048, sha256: '1234567890abcdef', backup: false, canRestart: false }
  requests[0].onload()
  await dialog.restartNow()
  assert.equal(restartCount(), 0)
  assert.match(read('JarUploadDialog.vue'), /:disabled="!result.canRestart/)
})

test('a committed upload retains its job link and warning without offering an unsafe restart', async () => {
  const { dialog, requests, loaded, restartCount } = uploadDialog()
  await loaded
  choose(dialog)
  dialog.startUpload()
  requests[0].status = 200
  requests[0].response = { path: 'new.jar', size: 2048, sha256: '1234567890abcdef', jobId: 'task-1', warning: '无法确认磁盘同步', canRestart: true }
  requests[0].onload()
  assert.equal(dialog.result.value.jobId, 'task-1')
  await dialog.restartNow()
  assert.equal(restartCount(), 0)
  assert.match(read('JarUploadDialog.vue'), /activityJobPath\(result.jobId\)/)
})

test('supports dropping a single JAR file and rejects invalid drops', async () => {
  const { dialog, requests, loaded } = uploadDialog({ metadata: { path: 'lib/app.jar', size: 1 } })
  await loaded
  const jar = { name: 'dropped.jar', size: 4096 }
  const preventDefault = () => {}
  dialog.onDragOver({ preventDefault })
  assert.equal(dialog.dragging.value, true)
  dialog.onDragLeave({ relatedTarget: {} })
  assert.equal(dialog.dragging.value, false)

  dialog.onDrop({ preventDefault, dataTransfer: { files: [jar, { name: 'extra.jar', size: 1 }] } })
  assert.match(dialog.error.value, /一次只能上传一个/)
  dialog.onDrop({ preventDefault, dataTransfer: { files: [{ name: 'notes.txt', size: 1 }] } })
  assert.match(dialog.error.value, /\.jar/)

  dialog.onDragOver({ preventDefault })
  dialog.onDrop({ preventDefault, dataTransfer: { files: [jar] } })
  assert.equal(dialog.dragging.value, false)
  assert.equal(dialog.error.value, '')
  dialog.startUpload()
  assert.equal(requests[0].url, '/api/services/app/jar?path=lib%2Fapp.jar')
  assert.equal(requests[0].body.file.name, 'dropped.jar')
})

test('drag and drop markup highlights the dropzone and keeps the file input accessible', () => {
  const source = read('JarUploadDialog.vue')
  assert.match(source, /@dragenter\.prevent="onDragOver" @dragover\.prevent="onDragOver" @dragleave\.prevent="onDragLeave" @drop\.prevent="onDrop"/)
  assert.match(source, /class="frontend-dropzone jar-dropzone"/)
  assert.match(source, /点击选择，或将 JAR 文件拖到此处/)
  assert.match(source, /松开即可选择该 JAR 文件/)
})

test('closing during upload requires confirmation and aborts after approval', async () => {
  let confirmed = false
  const { dialog, events, requests, loaded } = uploadDialog({ confirm: () => confirmed })
  await loaded
  choose(dialog)
  dialog.startUpload()
  dialog.requestClose()
  assert.equal(requests[0].aborted, undefined)
  confirmed = true
  dialog.requestClose()
  assert.equal(requests[0].aborted, true)
  assert.ok(events.some(([event]) => event === 'close'))
})

test('selected file can be removed and invalid files are rejected before submitting', async () => {
  const { dialog, requests, loaded } = uploadDialog({ metadata: { path: 'lib/app.jar', size: 1 } })
  await loaded
  assert.equal(dialog.canSubmitUpload.value, false)
  choose(dialog, 'notes.txt')
  assert.match(dialog.fileProblem.value, /\.jar/)
  assert.equal(dialog.canSubmitUpload.value, false)
  dialog.startUpload()
  assert.equal(requests.length, 0)

  choose(dialog, 'new.jar')
  assert.equal(dialog.fileProblem.value, '')
  assert.equal(dialog.canSubmitUpload.value, true)
  dialog.clearSelectedFile()
  assert.equal(dialog.file.value, null)
  assert.equal(dialog.error.value, '')
  assert.equal(dialog.canSubmitUpload.value, false)
  dialog.startUpload()
  assert.equal(requests.length, 0)
})

test('upload can be cancelled and reports a notice without treating it as an error', async () => {
  let confirmed = false
  const { dialog, requests, loaded } = uploadDialog({ confirm: () => confirmed })
  await loaded
  choose(dialog)
  dialog.startUpload()
  const xhr = requests[0]
  xhr.upload.onload()
  assert.equal(dialog.progressPercent.value, 100)
  dialog.cancelUpload()
  assert.equal(xhr.aborted, undefined)
  confirmed = true
  dialog.cancelUpload()
  assert.equal(xhr.aborted, true)
  assert.equal(dialog.uploading.value, false)
  assert.equal(dialog.error.value, '')
  assert.match(dialog.notice.value, /已取消上传请求/)
})

test('completed upload can return to the form for another JAR', async () => {
  const { dialog, requests, loaded } = uploadDialog({ metadata: { path: 'lib/app.jar', size: 1 } })
  await loaded
  choose(dialog)
  dialog.startUpload()
  requests[0].status = 200
  requests[0].response = { path: 'lib/app.jar', size: 2048, sha256: '1234567890abcdef', backup: true, canRestart: true }
  requests[0].onload()
  assert.equal(dialog.result.value.path, 'lib/app.jar')
  await dialog.resetForReupload()
  assert.equal(dialog.result.value, null)
  assert.equal(dialog.file.value, null)
  assert.equal(dialog.targetPath.value, 'lib/app.jar')
  assert.equal(dialog.canSubmitUpload.value, false)
})

test('upload dialog uses the shared file card, compact dropzone, progress box and reupload action', () => {
  const source = read('JarUploadDialog.vue')
  assert.match(source, /'is-compact': Boolean\(file\)/)
  assert.match(source, /class="frontend-file-card"/)
  assert.match(source, /移除文件/)
  assert.match(source, /class="frontend-progress-box"/)
  assert.match(source, /取消上传/)
  assert.match(source, /重新上传 JAR/)
  assert.match(source, /formatBytes \} from '\.\/domain\.js'/)
})
