import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, nextTick, reactive, ref, shallowRef } from 'vue'
import { flattenTree } from '../src/fileTree.js'
import { accessUrlLabel, cleanAccessUrl, formatBytes } from '../src/domain.js'

const read = name => readFileSync(new URL('../src/' + name, import.meta.url), 'utf8')
const flush = () => new Promise(resolve => setTimeout(resolve, 10))

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function deployPage({ onUpload, request, confirm } = {}) {
  const uploads = []
  const mounted = []
  const unmountedHooks = []
  const requests = []
  const emitted = []
  const confirms = []
  const listeners = {}
  class FakeXHR {
    upload = {}
    open(method, url) { Object.assign(this, { method, url }); uploads.push(this) }
    send(body) { this.body = body; onUpload?.(this) }
    abort() { this.aborted = true; this.onabort?.() }
  }
  class FakeFormData {
    append(name, file) { Object.assign(this, { name, file }) }
  }
  const serviceTarget = {
    kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', serviceName: 'App', groupName: 'Group',
    appDir: '/srv/app', dir: '/srv/app/front/dist', relativePath: 'front/dist', distExists: true,
    distModified: '2026-12-24T00:00:00Z',
  }
  const serviceInfo = {
    ...serviceTarget, fileCount: 3, size: 2048, distModified: '2026-12-24T00:00:00Z',
    backups: [{ name: 'dist20261224000000', modified: '2026-12-24T00:00:00Z' }], maxUploadBytes: 200 << 20,
  }
  const state = {
    maxUploadBytes: 200 << 20,
    targets: [serviceTarget],
    infos: { '/api/services/app/frontend': serviceInfo },
  }
  const setup = read('FrontendDeployPage.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const page = runInNewContext(`${setup}\n;({
    targets, selectedId, selectedTarget, info, loading, refreshing, detailLoading, loadError, detailError,
    keyword, kindFilter, filteredTargets, file, uploadError, uploadNotice, uploading, progress, processing, dragging,
    result, showAdd, addDraft, addError, deleteError, maxBytes, canSubmitUpload, progressPercent, fileProblem,
    chooseFile, clearSelectedFile, onDragOver, onDragLeave, onDrop, startUpload, cancelUpload, loadTargets, loadInfo,
    refreshAll, selectTarget, goUpload, clearFilters, formatBytes, createCustomTarget, deleteCustomTarget,
    restoreBusy, restoreName, restoreError, restoreResult, restoreBackup, filesTarget, openFiles, onFrontendFileSaved,
    excludedTargets, excludedChoiceId, editingTarget, toggleAddForm, openAddForm, closeForm, openEditForm, removeServiceFromList,
    showUploadModal, showBackupsModal, importOpen, exportBusy, transferNotice, transferError, openUploadModal, openBackupsModal,
    closeUploadModal, closeBackupsModal, openImportModal, onTransferImported, exportFrontendJSON,
    accessUrlEditingId, accessUrlInput, accessUrlError, accessUrlSaving, accessUrlNotice,
    startEditAccessUrl, cancelEditAccessUrl, saveAccessUrl,
  })`, {
    computed, nextTick, ref, shallowRef, AbortController, formatBytes, cleanAccessUrl, accessUrlLabel,
    defineProps: () => ({
      request: async (path, options = {}) => {
        const method = options.method ?? 'GET'
        requests.push([path, method, options.body])
        if (request) return request(path, options, state)
        if (path === '/api/frontend/targets') return { targets: state.targets.map(target => ({ ...target })), maxUploadBytes: state.maxUploadBytes }
        if (path === '/api/frontend/custom' && method === 'POST') {
          const body = JSON.parse(options.body)
          if (body.dir === '/etc/nginx') throw Object.assign(new Error('不能使用系统目录作为前端目录'), { status: 400 })
          const created = { kind: 'custom', targetId: 'ft_1', customId: 'ft_1', name: body.name, dir: body.dir, distExists: false }
          state.targets = [...state.targets, created]
          state.infos['/api/frontend/custom/ft_1'] = { ...created, fileCount: 0, size: 0, backups: [], maxUploadBytes: 200 << 20 }
          return created
        }
        if (path === '/api/frontend/custom/ft_1' && method === 'GET') return state.infos[path]
        if (path === '/api/frontend/custom/ft_1' && method === 'DELETE') {
          state.targets = state.targets.filter(target => target.targetId !== 'ft_1')
          delete state.infos[path]
          return null
        }
        if (path === '/api/services/app/frontend/restore' && method === 'POST') {
          const body = JSON.parse(options.body)
          return { path: 'front/dist', dir: '/srv/app/front/dist', backup: 'dist20261224125959', restoredFrom: body.backup, files: 3, size: 3000, pruned: 0 }
        }
        if (path === '/api/frontend/custom/ft_1/restore' && method === 'POST') {
          const body = JSON.parse(options.body)
          return { path: '/data/site/dist', dir: '/data/site/dist', backup: 'dist20261224125858', restoredFrom: body.backup, files: 2, size: 2000, pruned: 0 }
        }
        if (state.infos[path]) return state.infos[path]
        throw new Error('unexpected request ' + path)
      },
    }),
    defineEmits: () => (name, value) => emitted.push([name, value]),
    onMounted: callback => mounted.push(callback),
    onBeforeUnmount: callback => unmountedHooks.push(callback),
    window: {
      confirm: message => { confirms.push(message); return confirm ? confirm(message) : true },
      addEventListener: (type, handler) => { listeners[type] = handler },
      removeEventListener: type => { delete listeners[type] },
    },
    XMLHttpRequest: FakeXHR,
    FormData: FakeFormData,
  })
  const loaded = Promise.all(mounted.map(callback => callback())).then(() => flush())
  return {
    page, uploads, requests, emitted, confirms, listeners, state, loaded,
    unmount() { unmountedHooks.forEach(callback => callback()) },
  }
}

const zipFile = (name = 'dist.zip', size = 1024) => ({ name, size })

test('frontend deploy page is wired into navigation with leave and auth guards', () => {
  const app = read('App.vue')
  assert.match(app, /import FrontendDeployPage from '\.\/FrontendDeployPage\.vue'/)
  assert.match(app, /path: '\/frontend', label: '前端发布'/)
  assert.match(app, /<FrontendDeployPage v-else-if="currentPage === 'frontend'" :request="request" @uploading-change="frontendUploading = \$event" @unauthorized="clearSession" \/>/)
  assert.match(app, /if \(frontendUploading\.value\)/)
  const source = read('FrontendDeployPage.vue')
  for (const text of ['前端项目列表', '上传更新', '上传并更新', '历史版本', '导出 JSON', '导入 JSON', 'YYYYMMDDHHMMSS', '最多保留最近 20 个', '新增项目', 'front/dist/', '取消上传', 'beforeunload', '移出', '还原此版本']) {
    assert.ok(source.includes(text), `missing ${text}`)
  }
})

test('loads frontend project list with global upload limit and filters by keyword and kind', async () => {
  const { page, loaded } = deployPage()
  await loaded
  assert.equal(page.loading.value, false)
  assert.equal(page.targets.value.length, 1)
  assert.equal(page.selectedId.value, 'app')
  assert.equal(page.info.value.fileCount, 3)
  assert.equal(page.maxBytes.value, 200 << 20)
  assert.equal(page.filteredTargets.value.length, 1)

  page.keyword.value = '不存在的目录'
  assert.equal(page.filteredTargets.value.length, 0)
  page.clearFilters()
  assert.equal(page.keyword.value, '')
  assert.equal(page.kindFilter.value, 'all')
  page.kindFilter.value = 'custom'
  assert.equal(page.filteredTargets.value.length, 0)
  assert.equal(page.filteredTargets.value[0], undefined)
})

test('selecting an already selected target keeps chosen file while switching target resets it', async () => {
  const { page, loaded } = deployPage()
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })
  assert.equal(page.canSubmitUpload.value, true)
  page.selectTarget('app')
  assert.equal(page.file.value.name, 'dist.zip')
  page.goUpload('app')
  assert.equal(page.selectedId.value, 'app')
  assert.equal(page.file.value.name, 'dist.zip')
  page.clearSelectedFile()
  assert.equal(page.file.value, null)
  assert.equal(page.canSubmitUpload.value, false)
})

test('rejects non-zip, empty and oversized files before uploading and supports drag-drop checks', async () => {
  const { page, uploads, loaded } = deployPage()
  await loaded
  for (const [candidate, pattern] of [
    [zipFile('dist.tar'), /\.zip/],
    [zipFile('empty.zip', 0), /为空/],
    [zipFile('huge.zip', (200 << 20) + 1), /超过上传上限/],
  ]) {
    page.chooseFile({ target: { files: [candidate] } })
    assert.match(page.fileProblem.value, pattern)
    assert.equal(page.canSubmitUpload.value, false)
    page.startUpload()
    assert.equal(uploads.length, 0)
  }
  page.chooseFile({ target: { files: [zipFile('DIST.ZIP', 2048)] } })
  assert.equal(page.fileProblem.value, '')
  assert.equal(page.canSubmitUpload.value, true)

  page.onDrop({ dataTransfer: { files: [zipFile('a.zip'), zipFile('b.zip')] } })
  assert.match(page.uploadError.value, /一次只能上传一个/)
  assert.equal(page.file.value.name, 'DIST.ZIP')

  page.onDragOver({})
  assert.equal(page.dragging.value, true)
  page.onDrop({ dataTransfer: { files: [zipFile('dropped.zip', 500)] } })
  assert.equal(page.dragging.value, false)
  assert.equal(page.file.value.name, 'dropped.zip')
  page.startUpload()
  assert.equal(uploads.length, 1)
  assert.equal(uploads[0].body.file.name, 'dropped.zip')
})

test('size limit from target list applies even while target detail is still loading', async () => {
  const pendingInfo = deferred()
  const { page, loaded } = deployPage({
    request: async path => {
      if (path === '/api/frontend/targets') return { targets: [{ kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' }], maxUploadBytes: 1024 }
      if (path === '/api/services/app/frontend') return pendingInfo.promise
      throw new Error('unexpected ' + path)
    },
  })
  await new Promise(resolve => setTimeout(resolve, 5))
  assert.equal(page.loading.value, false)
  assert.equal(page.maxBytes.value, 1024)
  page.chooseFile({ target: { files: [zipFile('big.zip', 2048)] } })
  assert.match(page.fileProblem.value, /1 KiB/)
  page.chooseFile({ target: { files: [zipFile('ok.zip', 512)] } })
  assert.equal(page.fileProblem.value, '')
  assert.equal(page.canSubmitUpload.value, false, 'must not allow upload before target detail is confirmed')
  pendingInfo.resolve({ kind: 'service', targetId: 'app', dir: '/srv/app/front/dist', distExists: false, backups: [], maxUploadBytes: 1024 })
  await loaded
  assert.equal(page.canSubmitUpload.value, true)
})

test('switching targets clears previous summary immediately and blocks upload when detail fails', async () => {
  const slowInfo = deferred()
  let failSecond = false
  let slowReturned = false
  const custom = { kind: 'custom', targetId: 'ft_b', customId: 'ft_b', name: '后台', dir: '/data/site/dist', distExists: false }
  const { page, uploads, loaded } = deployPage({
    request: async path => {
      if (path === '/api/frontend/targets') return { targets: [
        { kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' }, custom,
      ], maxUploadBytes: 200 << 20 }
      if (path === '/api/services/app/frontend') return { targetId: 'app', name: 'App', dir: '/srv/app/front/dist', fileCount: 2, size: 10, distExists: true, backups: [] }
      if (path === '/api/frontend/custom/ft_b') {
        if (failSecond) throw Object.assign(new Error('目标不存在'), { status: 404 })
        if (!slowReturned) { slowReturned = true; return slowInfo.promise }
        return { ...custom, fileCount: 0, size: 0, backups: [], maxUploadBytes: 200 << 20 }
      }
      throw new Error('unexpected ' + path)
    },
  })
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })
  page.selectTarget('ft_b')
  assert.equal(page.selectedId.value, 'ft_b')
  assert.equal(page.info.value, null, 'old target summary must disappear right away')
  assert.equal(page.file.value, null, 'selected file from previous target is cleared on target switch')
  assert.equal(page.canSubmitUpload.value, false)
  page.chooseFile({ target: { files: [zipFile()] } })
  page.startUpload()
  assert.equal(uploads.length, 0, 'cannot upload while target detail is unconfirmed')
  slowInfo.reject(new Error('网络超时'))
  await flush()
  assert.equal(page.info.value, null)
  assert.match(page.detailError.value, /网络超时/)
  page.startUpload()
  assert.match(page.uploadError.value, /网络超时/)

  // Retry succeeds and restores upload capability.
  failSecond = false
  await page.loadInfo()
  assert.equal(page.detailError.value, '')
  assert.equal(page.info.value.targetId, 'ft_b')
  assert.equal(page.canSubmitUpload.value, true)
  failSecond = true
  await page.loadInfo()
  assert.equal(page.info.value, null, 'failed refresh must not leave stale info on screen')
  assert.match(page.detailError.value, /目标不存在/)
})

test('stale detail responses from previously selected targets are ignored', async () => {
  const first = deferred()
  const second = deferred()
  let aCalls = 0
  const { page, loaded } = deployPage({
    request: async path => {
      if (path === '/api/frontend/targets') return { targets: [
        { kind: 'service', targetId: 'a', serviceId: 'a', name: 'A', dir: '/srv/a/front/dist' },
        { kind: 'service', targetId: 'b', serviceId: 'b', name: 'B', dir: '/srv/b/front/dist' },
      ], maxUploadBytes: 1000 }
      if (path === '/api/services/a/frontend') { aCalls += 1; return aCalls === 1 ? first.promise : { targetId: 'a' } }
      if (path === '/api/services/b/frontend') return second.promise
      throw new Error('unexpected ' + path)
    },
  })
  await new Promise(resolve => setTimeout(resolve, 5))
  page.selectTarget('b')
  second.resolve({ targetId: 'b', dir: '/srv/b/front/dist', fileCount: 1, size: 5, distExists: true, backups: [] })
  await flush()
  first.resolve({ targetId: 'a', dir: '/srv/a/front/dist' })
  await flush()
  assert.equal(page.info.value.targetId, 'b')
  assert.equal(page.detailError.value, '')
  await loaded
})

test('uploads zip with progress and processing feedback, then refreshes info only once', async () => {
  let xhr
  const { page, uploads, requests, emitted, loaded } = deployPage({ onUpload: instance => { xhr = instance } })
  await loaded
  const beforeInfoCalls = requests.filter(([p]) => p === '/api/services/app/frontend').length
  const chosen = zipFile('dist.zip', 1024)
  page.chooseFile({ target: { files: [chosen] } })
  page.startUpload()
  assert.equal(uploads.length, 1)
  assert.equal(xhr.url, '/api/services/app/frontend')
  assert.equal(xhr.body.name, 'file')
  assert.equal(xhr.body.file, chosen)
  assert.equal(page.uploading.value, true)
  assert.deepEqual(emitted, [['uploading-change', true]])

  xhr.upload.onprogress({ lengthComputable: true, loaded: 512, total: 1024 })
  assert.equal(page.progress.value, 512)
  assert.equal(page.progressPercent.value, 50)
  xhr.upload.onload()
  assert.equal(page.processing.value, true)
  assert.equal(page.progressPercent.value, 100)

  xhr.status = 200
  xhr.response = { path: 'front/dist', dir: '/srv/app/front/dist', backup: 'dist20261224114400', files: 2, size: 4096, pruned: 0 }
  xhr.onload()
  assert.equal(page.uploading.value, false)
  assert.equal(page.processing.value, false)
  assert.equal(page.result.value.backup, 'dist20261224114400')
  assert.equal(page.file.value, null)
  assert.deepEqual(emitted, [['uploading-change', true], ['uploading-change', false]])
  await flush()
  const afterInfoCalls = requests.filter(([p]) => p === '/api/services/app/frontend').length
  assert.equal(afterInfoCalls - beforeInfoCalls, 1, 'post-deploy refresh must fetch target detail once')
})

test('keeps file on failure and maps status codes to actionable messages', async () => {
  const { page, uploads, loaded } = deployPage()
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })
  const cases = [
    [400, { error: 'ZIP 中未找到 index.html' }, /index\.html/],
    [409, { error: '已有前端发布、还原或文件保存任务正在进行，请稍后重试' }, /已有前端发布.*任务正在进行/],
    [413, null, /上传上限.*反向代理/s],
    [403, { error: 'cross-origin request rejected' }, /public_origin.*Origin/s],
    [504, null, /核对当前版本/],
    [200, null, /无法识别的响应格式.*核对当前版本/],
  ]
  for (const [status, response, pattern] of cases) {
    page.startUpload()
    const xhr = uploads.at(-1)
    xhr.status = status
    xhr.response = response
    xhr.onload()
    assert.equal(page.uploading.value, false, `status ${status}`)
    assert.match(page.uploadError.value, pattern)
    assert.equal(page.file.value.name, 'dist.zip', 'file retained for retry')
  }
})

test('401 emits unauthorized so app clears session and returns to login', async () => {
  const { page, uploads, emitted, loaded } = deployPage()
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })
  page.startUpload()
  uploads[0].status = 401
  uploads[0].response = { error: 'authentication required' }
  uploads[0].onload()
  assert.match(page.uploadError.value, /登录状态已失效/)
  assert.ok(emitted.some(([event]) => event === 'unauthorized'))
})

test('distinguishes network interruption, timeout and user cancellation with safe follow-up hints', async () => {
  const { page, uploads, loaded } = deployPage({ confirm: () => false })
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })

  page.startUpload()
  uploads.at(-1).onerror()
  assert.match(page.uploadError.value, /连接中断.*核对当前版本/)

  page.startUpload()
  uploads.at(-1).ontimeout()
  assert.match(page.uploadError.value, /超时.*核对当前版本/)

  // Cancel during byte upload needs no confirm and shows a notice.
  page.startUpload()
  page.cancelUpload()
  assert.equal(uploads.at(-1).aborted, true)
  assert.equal(page.uploading.value, false)
  assert.equal(page.uploadError.value, '')
  assert.match(page.uploadNotice.value, /已取消上传请求/)

  // Cancel during processing asks for confirmation; declining keeps it running.
  page.startUpload()
  uploads.at(-1).upload.onload()
  page.cancelUpload()
  assert.notEqual(uploads.at(-1).aborted, true)
  assert.equal(page.uploading.value, true)
})

test('beforeunload warning and unmount abort protect in-flight uploads and release app flag', async () => {
  const { page, uploads, listeners, emitted, loaded, unmount } = deployPage()
  await loaded
  assert.ok(listeners.beforeunload)
  let prevented = false
  listeners.beforeunload({ preventDefault() { prevented = true }, returnValue: null })
  assert.equal(prevented, false, 'no beforeunload prompt when idle')

  page.chooseFile({ target: { files: [zipFile()] } })
  page.startUpload()
  const event = { preventDefault() { prevented = true }, returnValue: undefined }
  listeners.beforeunload(event)
  assert.equal(prevented, true)
  assert.equal(event.returnValue, '')

  unmount()
  assert.equal(uploads[0].aborted, true)
  assert.equal(page.uploading.value, false)
  assert.equal(listeners.beforeunload, undefined)
  assert.deepEqual(emitted, [['uploading-change', true], ['uploading-change', false]])
})

test('manual quiet refresh reports failures and shows retry while allowing add form after initial failure', async () => {
  let failList = false
  const { page, loaded } = deployPage({
    request: async path => {
      if (path === '/api/frontend/targets') {
        if (failList) throw new Error('目标接口不可用')
        return { targets: [{ kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' }], maxUploadBytes: 2000 }
      }
      if (path === '/api/services/app/frontend') return { targetId: 'app', name: 'App', dir: '/srv/app/front/dist', fileCount: 1, size: 5, distExists: true, backups: [] }
      throw new Error('unexpected ' + path)
    },
  })
  await loaded
  failList = true
  await page.refreshAll()
  assert.match(page.loadError.value, /目标接口不可用/)
  assert.equal(page.refreshing.value, false)

  failList = false
  await page.refreshAll()
  assert.equal(page.loadError.value, '')

  // Initial failure leaves page in non-loading state with empty targets (no stale selection).
  const failedInit = deployPage({ request: async () => { throw new Error('首次加载失败') } })
  await failedInit.loaded
  assert.equal(failedInit.page.loading.value, false)
  assert.equal(failedInit.page.targets.value.length, 0)
  assert.match(failedInit.page.loadError.value, /首次加载失败/)
})

test('adds a custom frontend address with local validation and removes it with full directory in confirm', async () => {
  const { page, uploads, requests, confirms, loaded } = deployPage()
  await loaded
  page.keyword.value = '过滤中'
  page.kindFilter.value = 'service'
  page.showAdd.value = true
  page.addDraft.value = { name: '独立前端', dir: 'relative/dist' }
  await page.createCustomTarget()
  assert.match(page.addError.value, /绝对路径/)
  assert.equal(requests.some(([p, m]) => p === '/api/frontend/custom' && m === 'POST'), false)

  page.addDraft.value = { name: '独立前端', dir: '/data/site/dist' }
  await page.createCustomTarget()
  assert.equal(page.addError.value, '')
  assert.equal(page.selectedId.value, 'ft_1')
  assert.equal(page.keyword.value, '', 'keyword reset so newly added row is visible')
  assert.equal(page.kindFilter.value, 'all')
  assert.equal(page.info.value.dir, '/data/site/dist')

  // Non-selected row removal keeps current selection; selected row removal falls back to first target.
  const file = zipFile('site.zip')
  page.chooseFile({ target: { files: [file] } })
  page.startUpload()
  assert.equal(uploads.length, 1)
  assert.equal(uploads[0].url, '/api/frontend/custom/ft_1/deploy')
  uploads[0].status = 200
  uploads[0].response = { path: '/data/site/dist', dir: '/data/site/dist', backup: 'dist20261224120000', files: 1, size: 10, pruned: 0 }
  uploads[0].onload()
  await flush()
  assert.equal(page.result.value.backup, 'dist20261224120000')

  await page.deleteCustomTarget()
  assert.ok(confirms.some(text => text.includes('/data/site/dist')))
  assert.ok(requests.some(([path, method]) => path === '/api/frontend/custom/ft_1' && method === 'DELETE'))
  assert.equal(page.selectedId.value, 'app')
  assert.equal(page.targets.value.length, 1)
})

test('blocks custom address creation during upload and rejects unsafe server directory', async () => {
  const { page, uploads, requests, loaded } = deployPage()
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })
  page.startUpload()
  page.addDraft.value = { name: '新前端', dir: '/data/new/dist' }
  await page.createCustomTarget()
  assert.equal(requests.some(([p, m]) => p === '/api/frontend/custom' && m === 'POST'), false, 'no custom create POST while uploading')
  assert.equal(page.addDraft.value.dir, '/data/new/dist')

  uploads[0].onerror()
  page.showAdd.value = true
  page.addDraft.value = { name: '系统目录', dir: '/etc/nginx' }
  await page.createCustomTarget()
  assert.match(page.addError.value, /系统目录/)
  assert.equal(page.selectedId.value, 'app')
})

test('restores a backup after confirmation, emits busy flag and refreshes info', async () => {
  let allow = false
  const { page, requests, emitted, confirms, loaded } = deployPage({ confirm: () => allow })
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })

  await page.restoreBackup({ name: 'dist20261224000000' })
  assert.equal(confirms.length, 1)
  assert.match(confirms[0], /还原前的版本|当前目录会先自动备份/)
  assert.equal(requests.some(([p, m]) => p === '/api/services/app/frontend/restore' && m === 'POST'), false)

  allow = true
  await page.restoreBackup({ name: 'dist20261224000000' })
  const restoreCall = requests.find(([p, m]) => p === '/api/services/app/frontend/restore' && m === 'POST')
  assert.ok(restoreCall)
  assert.deepEqual(JSON.parse(restoreCall[2]), { backup: 'dist20261224000000' })
  assert.equal(page.restoreResult.value.restoredFrom, 'dist20261224000000')
  assert.equal(page.restoreResult.value.backup, 'dist20261224125959')
  assert.equal(page.restoreError.value, '')
  assert.equal(page.restoreBusy.value, false)
  assert.deepEqual(emitted, [['uploading-change', true], ['uploading-change', false]])
})

test('restore blocks upload/switch/unload while running and reports server errors', async () => {
  let pending
  let failRestore = false
  const { page, listeners, loaded } = deployPage({
    request: async (path, options = {}) => {
      if (path === '/api/services/app/frontend/restore' && options.method === 'POST') {
        if (failRestore) throw Object.assign(new Error('历史版本缺少 index.html'), { status: 400 })
        return new Promise(resolve => { pending = resolve })
      }
      if (path === '/api/frontend/targets') return { targets: [
        { kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' },
        { kind: 'service', targetId: 'other', serviceId: 'other', name: 'Other', dir: '/srv/other/front/dist' },
      ], maxUploadBytes: 200 << 20 }
      if (path === '/api/services/other/frontend') return { targetId: 'other', dir: '/srv/other/front/dist', fileCount: 0, size: 0, distExists: false, backups: [] }
      if (path === '/api/services/app/frontend') return { targetId: 'app', dir: '/srv/app/front/dist', fileCount: 1, size: 10, distExists: true, backups: [] }
      throw new Error('unexpected ' + path)
    },
  })
  await loaded
  page.chooseFile({ target: { files: [zipFile()] } })

  const running = page.restoreBackup({ name: 'dist20261224000000' })
  assert.equal(page.restoreBusy.value, true)
  assert.equal(page.canSubmitUpload.value, false)
  page.selectTarget('other')
  assert.equal(page.selectedId.value, 'app', 'cannot switch target while restoring')
  await page.refreshAll()
  assert.equal(page.refreshing.value, false, 'manual refresh skipped while restoring')
  let prevented = false
  listeners.beforeunload({ preventDefault() { prevented = true } })
  assert.equal(prevented, true)

  pending({ path: 'front/dist', dir: '/srv/app/front/dist', backup: 'distB', restoredFrom: 'dist20261224000000', files: 1, size: 10 })
  await running
  assert.equal(page.restoreBusy.value, false)
  assert.equal(page.restoreResult.value.restoredFrom, 'dist20261224000000')

  failRestore = true
  await page.restoreBackup({ name: 'dist20261224000000' })
  assert.match(page.restoreError.value, /index\.html/)
  assert.equal(page.restoreResult.value, null)
  assert.equal(page.restoreBusy.value, false)
})

function filesDialogPage({ target, request, confirm = () => true } = {}) {
  const mounted = []
  const unmountedHooks = []
  const requests = []
  const emitted = []
  const listeners = {}
  const resolvedTarget = target || { kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' }
  const setup = read('FrontendFilesDialog.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const page = runInNewContext(`${setup}\n;({ rows, current, currentPath, draft, original, dirty, editable, review, inspect, error, notice, rootLoading, folderError, toggleFolder, openFile, save, resetDraft, reloadCurrent, requestClose, refreshTree, loadRoot, endpoint })`, {
    computed, reactive, ref, onMounted: cb => mounted.push(cb), onBeforeUnmount: cb => unmountedHooks.push(cb),
    defineProps: () => ({ target: resolvedTarget, pageBusy: false, request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      requests.push([path, method, options])
      if (request) return request(path, options)
      throw new Error('unexpected request ' + path)
    } }),
    defineEmits: () => (name, value) => emitted.push([name, value]),
    flattenTree, formatBytes,
    window: {
      confirm,
      addEventListener: (type, handler) => { listeners[type] = handler },
      removeEventListener: type => { delete listeners[type] },
    },
  })
  mounted.forEach(cb => cb())
  return { page, requests, emitted, listeners, loaded: flush(), unmount: () => unmountedHooks.forEach(cb => cb()) }
}

test('files dialog lazily expands tree, edits text with CRLF preserved, and saves via If-Match without backup', async () => {
  const versionV1 = 'version-1'
  const dialog = filesDialogPage({
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      const url = new URL('http://localhost' + path)
      const rel = url.searchParams.get('path') ?? ''
      if (method === 'GET' && rel === '') return { type: 'directory', entries: [
        { name: 'assets', directory: true, size: 0, available: true },
        { name: 'index.html', directory: false, size: 40, available: true },
      ] }
      if (method === 'GET' && rel === 'assets') return { type: 'directory', entries: [{ name: 'app.js', directory: false, size: 20, available: true }] }
      if (method === 'GET' && rel === 'assets/app.js') return { type: 'file', preview: true, size: 20, version: versionV1, content: 'let a = 1\r\nlet b = 2\r\n' }
      if (method === 'PUT' && rel === 'assets/app.js') return { type: 'file', preview: true, size: 22, version: 'version-2', modified: '2026-12-24T05:00:00Z' }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await dialog.loaded
  assert.equal(dialog.page.rootLoading.value, false)
  assert.equal(dialog.page.rows.value.length, 2)

  await dialog.page.toggleFolder('assets')
  assert.equal(dialog.page.rows.value.length, 3)
  assert.equal(dialog.page.rows.value[1].path, 'assets/app.js')

  await dialog.page.openFile('assets/app.js')
  assert.equal(dialog.page.draft.value, 'let a = 1\nlet b = 2\n')
  assert.equal(dialog.page.dirty.value, false)
  dialog.page.draft.value = 'let a = 9\nlet b = 2\n'
  assert.equal(dialog.page.dirty.value, true)
  assert.equal(dialog.page.editable.value, true)

  await dialog.page.save()
  const put = dialog.requests.find(([, method]) => method === 'PUT')
  assert.ok(put)
  assert.equal(put[2].headers['If-Match'], versionV1)
  assert.equal(JSON.parse(put[2].body).content, 'let a = 9\r\nlet b = 2\r\n', 'CRLF line endings preserved on save')
  assert.equal(dialog.page.dirty.value, false)
  assert.match(dialog.page.notice.value, /未生成历史备份/)
  assert.ok(dialog.emitted.some(([event]) => event === 'saved'))
})

test('files dialog offers a review-diff step before writing and resets review on reload or conflict', async () => {
  let conflict = false
  const dialog = filesDialogPage({
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      const url = new URL('http://localhost' + path)
      const rel = url.searchParams.get('path') ?? ''
      if (method === 'GET' && rel === '') return { type: 'directory', entries: [{ name: 'index.html', directory: false, size: 12, available: true }] }
      if (method === 'GET' && rel === 'index.html') return { type: 'file', preview: true, content: '<p>old</p>', version: 'v1' }
      if (method === 'PUT' && rel === 'index.html') {
        if (conflict) throw Object.assign(new Error('文件已在服务器上变化'), { status: 412 })
        return { type: 'file', preview: true, size: 12, version: 'v2' }
      }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await dialog.loaded
  await dialog.page.openFile('index.html')
  assert.equal(dialog.page.review.value, false)
  dialog.page.inspect()
  assert.equal(dialog.page.review.value, false, 'no review when clean')

  dialog.page.draft.value = '<p>new</p>'
  dialog.page.inspect()
  assert.equal(dialog.page.review.value, true)
  assert.equal(dialog.requests.filter(([, method]) => method === 'PUT').length, 0, 'review does not write')
  dialog.page.resetDraft()
  assert.equal(dialog.page.review.value, false, 'resetting draft exits review')

  dialog.page.draft.value = '<p>new</p>'
  dialog.page.inspect()
  conflict = true
  await dialog.page.save()
  assert.equal(dialog.page.review.value, false, '412 conflict exits review')
  conflict = false
  await dialog.page.save()
  assert.equal(dialog.page.review.value, false, 'successful write exits review')
  assert.match(dialog.page.notice.value, /未生成历史备份/)

  const source = read('FrontendFilesDialog.vue')
  assert.match(source, /<DiffView v-else :before="original" :after="draft"/)
  assert.match(source, /@click="inspect">审阅差异</)
})

test('files dialog guards dirty file switches, close, 412 conflicts and binary files', async () => {
  let allow = false
  const dialog = filesDialogPage({
    confirm: () => allow,
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      const url = new URL('http://localhost' + path)
      const rel = url.searchParams.get('path') ?? ''
      if (method === 'GET' && rel === '') return { type: 'directory', entries: [
        { name: 'index.html', directory: false, size: 5, available: true },
        { name: 'img.png', directory: false, size: 900, available: true },
      ] }
      if (method === 'GET' && rel === 'index.html') return { type: 'file', preview: true, content: '<p>a</p>', version: 'v1' }
      if (method === 'GET' && rel === 'other.html') return { type: 'file', preview: true, content: '<p>other</p>', version: 'v2' }
      if (method === 'GET' && rel === 'img.png') return { type: 'file', preview: false, size: 900 }
      if (method === 'PUT' && rel === 'index.html') throw Object.assign(new Error('文件已在服务器上发生变化，请重新加载后再保存'), { status: 412 })
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await dialog.loaded
  await dialog.page.openFile('index.html')
  dialog.page.draft.value = '<p>draft</p>'

  // Switch to another file while dirty, declining confirm keeps draft.
  await dialog.page.openFile('other.html')
  assert.equal(dialog.page.currentPath.value, 'index.html')
  assert.equal(dialog.page.draft.value, '<p>draft</p>')

  // Close declined -> not closed; close accepted -> emits close.
  dialog.page.requestClose()
  assert.equal(dialog.emitted.some(([e]) => e === 'close'), false)
  allow = true
  dialog.page.requestClose()
  assert.equal(dialog.emitted.some(([e]) => e === 'close'), true)

  // 412 conflict preserves draft and mentions reloading.
  await dialog.page.save()
  assert.equal(dialog.page.draft.value, '<p>draft</p>')
  assert.match(dialog.page.error.value, /草稿已保留/)

  // Binary file not previewable -> editable false and cannot save.
  allow = false
  await dialog.page.openFile('img.png', { force: true })
  assert.equal(dialog.page.editable.value, false)
  await dialog.page.save()
  assert.equal(dialog.page.error.value, '')
})

test('files dialog handles missing directory on root load with retry state', async () => {
  let fail = true
  const dialog = filesDialogPage({
    target: { kind: 'custom', targetId: 'ft_1', name: '空目录', dir: '/data/new/dist' },
    request: async path => {
      if (fail) throw Object.assign(new Error('目录或文件不存在（前端目录可能尚未发布）'), { status: 404 })
      return { type: 'directory', entries: [{ name: 'index.html', directory: false, size: 10, available: true }] }
    },
  })
  await dialog.loaded
  assert.equal(dialog.page.rootLoading.value, false)
  assert.match(dialog.page.folderError.value, /尚未发布/)
  assert.equal(dialog.page.endpoint.value, '/api/frontend/custom/ft_1/files')

  fail = false
  await dialog.page.loadRoot()
  assert.equal(dialog.page.folderError.value, '')
  assert.equal(dialog.page.rows.value.length, 1)
})

test('编辑手动项目可改名和改目录（排除自身冲突），删除只删登记', async () => {
  let item = { kind: 'custom', targetId: 'ft_x', customId: 'ft_x', name: '旧名称', dir: '/data/site/dist', distExists: true }
  const calls = []
  const { page, loaded } = deployPage({
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      calls.push([path, method, options.body])
      if (path === '/api/frontend/targets') return { targets: item ? [{ ...item }] : [], excluded: [], maxUploadBytes: 200 << 20 }
      if (path === '/api/frontend/custom/ft_x' && method === 'GET') return { ...item, fileCount: 2, size: 100, backups: [], maxUploadBytes: 200 << 20 }
      if (path === '/api/frontend/custom/ft_x' && method === 'PUT') {
        const body = JSON.parse(options.body)
        item = { ...item, name: body.name, dir: body.dir }
        return { ...item }
      }
      if (path === '/api/frontend/custom/ft_x' && method === 'DELETE') { item = null; return null }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await loaded
  page.openEditForm(page.targets.value[0])
  assert.equal(page.editingTarget.value.targetId, 'ft_x')
  assert.equal(page.addDraft.value.dir, '/data/site/dist')
  page.addDraft.value = { name: '新名称', dir: '/data/new-site/dist' }
  await page.createCustomTarget()
  assert.equal(page.editingTarget.value, null)
  assert.equal(page.showAdd.value, false)
  assert.equal(page.addError.value, '')
  const put = calls.find(([, m]) => m === 'PUT')
  assert.deepEqual(JSON.parse(put[2]), { name: '新名称', dir: '/data/new-site/dist', accessUrl: '' })
  assert.equal(page.targets.value[0].dir, '/data/new-site/dist')
  assert.equal(page.info.value.dir, '/data/new-site/dist')

  await page.deleteCustomTarget(page.targets.value[0])
  assert.ok(calls.some(([p, m]) => p === '/api/frontend/custom/ft_x' && m === 'DELETE'))
  assert.equal(page.targets.value.length, 0)
})

test('内置项目可编辑目录、移出列表并在新增项目中恢复', async () => {
  const baseDir = '/srv/app/front/dist'
  let dirOverride = ''
  let hidden = false
  const settingsCalls = []
  const makeSummary = () => ({ kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', groupName: 'G', appDir: '/srv/app', dir: dirOverride || baseDir, dirCustomized: Boolean(dirOverride), distExists: true })
  const { page, loaded } = deployPage({
    confirm: () => true,
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      if (path === '/api/frontend/targets') return hidden ? { targets: [], excluded: [makeSummary()], maxUploadBytes: 200 << 20 } : { targets: [makeSummary()], excluded: [], maxUploadBytes: 200 << 20 }
      if (path === '/api/services/app/frontend') return { ...makeSummary(), fileCount: 2, size: 100, backups: [], maxUploadBytes: 200 << 20 }
      if (path === '/api/services/app/frontend/settings' && method === 'PUT') {
        const body = JSON.parse(options.body)
        settingsCalls.push(body)
        if (body.dir !== undefined) dirOverride = body.dir === '' || body.dir === baseDir ? '' : body.dir
        if (body.hidden !== undefined) hidden = body.hidden
        return { serviceId: 'app', dir: dirOverride || baseDir, hidden }
      }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await loaded

  // Edit built-in directory location.
  page.openEditForm(page.targets.value[0])
  page.addDraft.value.dir = '/data/www/fe/dist'
  await page.createCustomTarget()
  assert.deepEqual(settingsCalls.at(-1), { dir: '/data/www/fe/dist', accessUrl: '' })
  assert.equal(page.targets.value[0].dir, '/data/www/fe/dist')
  assert.equal(page.targets.value[0].dirCustomized, true)
  assert.equal(page.info.value.dir, '/data/www/fe/dist')

  // Restore default via empty dir input.
  page.openEditForm(page.targets.value[0])
  page.addDraft.value.dir = ''
  await page.createCustomTarget()
  assert.deepEqual(settingsCalls.at(-1), { dir: '', accessUrl: '' })
  assert.equal(page.targets.value[0].dir, baseDir)
  assert.equal(page.targets.value[0].dirCustomized, false)

  // Remove (hide) built-in row from list -> moves to excludedTargets.
  await page.removeServiceFromList(page.targets.value[0])
  assert.deepEqual(settingsCalls.at(-1), { hidden: true })
  assert.equal(page.targets.value.length, 0)
  assert.equal(page.excludedTargets.value.length, 1)
  assert.equal(page.selectedId.value, '')

  // Re-add via 新增项目 form dropdown choice -> hidden=false.
  page.openAddForm()
  page.excludedChoiceId.value = 'app'
  await page.createCustomTarget()
  assert.deepEqual(settingsCalls.at(-1), { hidden: false })
  assert.equal(page.targets.value.length, 1)
  assert.equal(page.excludedTargets.value.length, 0)
  assert.equal(page.selectedId.value, 'app')
})

test('列表行按钮分别打开上传弹窗和历史版本弹窗，上传中关闭需确认', async () => {
  let allowClose = false
  const { page, uploads, loaded } = deployPage({ confirm: () => allowClose })
  await loaded

  page.openBackupsModal(page.targets.value[0])
  assert.equal(page.showBackupsModal.value, true)
  assert.equal(page.showUploadModal.value, false)
  page.closeBackupsModal()
  assert.equal(page.showBackupsModal.value, false)

  page.openUploadModal(page.targets.value[0])
  assert.equal(page.showUploadModal.value, true)
  assert.equal(page.showBackupsModal.value, false)

  // Start upload then attempt modal close: declining keeps it open and uploading.
  page.chooseFile({ target: { files: [zipFile()] } })
  page.startUpload()
  page.closeUploadModal()
  assert.equal(page.showUploadModal.value, true)
  assert.equal(page.uploading.value, true)

  // Accept close -> aborts XHR and closes modal.
  allowClose = true
  page.closeUploadModal()
  assert.equal(uploads[0].aborted, true)
  assert.equal(page.uploading.value, false)
  assert.equal(page.showUploadModal.value, false)
})

test('导出 JSON 调用导出接口并给出提示，失败时给出错误提示', async () => {
  let fail = false
  const exported = { kind: 'jar-ops-frontend', version: 1, customTargets: [{ name: 'A', dir: '/a/b' }], serviceSettings: [{}] }
  const calls = []
  const { page, loaded } = deployPage({
    request: async path => {
      calls.push(path)
      if (path === '/api/frontend/transfer/export') {
        if (fail) throw new Error('模拟导出失败')
        return exported
      }
      if (path === '/api/frontend/targets') return { targets: [{ kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist' }], maxUploadBytes: 1000 }
      if (path === '/api/services/app/frontend') return { targetId: 'app', dir: '/srv/app/front/dist', fileCount: 1, size: 1, distExists: true, backups: [] }
      throw new Error('unexpected ' + path)
    },
  })
  await loaded
  await page.exportFrontendJSON()
  assert.ok(calls.includes('/api/frontend/transfer/export'))
  assert.match(page.transferNotice.value, /1 个手动项目/)
  assert.equal(page.transferError.value, '')
  assert.equal(page.exportBusy.value, false)

  fail = true
  await page.exportFrontendJSON()
  assert.match(page.transferError.value, /模拟导出失败/)
  assert.equal(page.exportBusy.value, false)
})

function transferDialogPage(request) {
  const emitted = []
  const setup = read('FrontendTransferDialog.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const page = runInNewContext(`${setup}\n;({ busy, error, fileName, documentData, preview, skipConflicts, conflicts, canImport, readFile, confirmImport })`, {
    computed, ref,
    defineProps: () => ({ request }),
    defineEmits: () => (name, value) => emitted.push([name, value]),
  })
  return { page, emitted }
}

test('导入预览弹窗处理文件选择、冲突拦截与跳过冲突导入', async () => {
  const requests = []
  const doc = { kind: 'jar-ops-frontend', version: 1, customTargets: [{ name: 'A', dir: '/data/a/b' }], serviceSettings: [] }
  const dialog = transferDialogPage(async (path, options = {}) => {
    requests.push([path, options.method ?? 'GET', options.body])
    if (path === '/api/frontend/transfer/preview') return { added: 1, updated: 0, skipped: 0, settingsCount: 0, conflicts: [{ kind: 'custom', name: '坏', dir: '/etc', reason: '系统目录' }] }
    if (path === '/api/frontend/transfer/import?onConflict=skip') return { added: 1, updated: 0, skipped: 0, settingsApplied: 0, failedCount: 0 }
    throw new Error('unexpected ' + path)
  })

  // Non-json extension rejected before server call.
  await dialog.page.readFile({ target: { files: [{ name: 'a.txt', size: 20, text: async () => '{}' }], value: 'x' } })
  assert.match(dialog.page.error.value, /\.json/)
  assert.equal(requests.length, 0)

  // Invalid JSON rejected without calling server.
  await dialog.page.readFile({ target: { files: [{ name: 'bad.json', size: 20, text: async () => '{bad' }], value: 'x' } })
  assert.match(dialog.page.error.value, /格式不正确/)
  assert.equal(requests.length, 0)

  // Valid JSON with conflict -> preview shown, confirm blocked until skip checked.
  await dialog.page.readFile({ target: { files: [{ name: 'fe.json', size: 100, text: async () => JSON.stringify(doc) }], value: 'x' } })
  assert.equal(dialog.page.conflicts.value.length, 1)
  assert.equal(dialog.page.canImport.value, false)
  await dialog.page.confirmImport()
  assert.equal(requests.some(([p]) => String(p).includes('transfer/import')), false)

  dialog.page.skipConflicts.value = true
  assert.equal(dialog.page.canImport.value, true)
  await dialog.page.confirmImport()
  assert.ok(requests.some(([p]) => p === '/api/frontend/transfer/import?onConflict=skip'))
  assert.equal(dialog.emitted.some(([event]) => event === 'imported'), true)
})

test('父页面处理导入完成结果并刷新项目列表', async () => {
  const { page, requests, loaded } = deployPage()
  await loaded
  page.openImportModal()
  assert.equal(page.importOpen.value, true)
  await page.onTransferImported({ added: 2, updated: 1, skipped: 1, settingsApplied: 3, failedCount: 0 })
  assert.equal(page.importOpen.value, false)
  assert.match(page.transferNotice.value, /新增 2 个、更新 1 个/)
  assert.ok(requests.some(([p]) => p === '/api/frontend/targets'))
})

test('新增/编辑表单弹窗有未保存输入时关闭需确认，程序重置不误弹', async () => {
  let allow = false
  const { page, confirms, loaded } = deployPage({ confirm: () => allow })
  await loaded

  page.openAddForm()
  page.addDraft.value = { name: '管理后台', dir: '/data/www/admin/dist' }
  page.closeForm()
  assert.equal(page.showAdd.value, true, 'dirty close must be blocked when user cancels')
  assert.equal(page.addDraft.value.dir, '/data/www/admin/dist')
  assert.equal(confirms.length, 1)

  allow = true
  page.closeForm()
  assert.equal(page.showAdd.value, false)
  assert.equal(confirms.length, 2)

  // 未改动的编辑表单直接关闭，不弹确认。
  page.openAddForm()
  page.closeForm()
  assert.equal(page.showAdd.value, false)
  assert.equal(confirms.length, 2)
})

test('非空非 dist 目录收到 non_dist_dir 409 后需二次确认才重试携带 confirmNonDist', async () => {
  let allow = false
  const posts = []
  const { page, loaded } = deployPage({
    confirm: () => allow,
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      if (method === 'POST' && path === '/api/frontend/custom') {
        const body = JSON.parse(options.body)
        posts.push(body)
        if (!body.confirmNonDist) {
          throw Object.assign(new Error('目标目录已存在且不为空，但没有 index.html'), { status: 409, code: 'non_dist_dir' })
        }
        return { kind: 'custom', targetId: 'ft_nd', customId: 'ft_nd', name: body.name, dir: body.dir, distExists: true }
      }
      if (path === '/api/frontend/targets') return { targets: [], excluded: [], maxUploadBytes: 200 << 20 }
      if (path.startsWith('/api/frontend/custom/ft_nd')) return { kind: 'custom', targetId: 'ft_nd', name: '数据目录', dir: '/srv/data-dir', distExists: true, backups: [] }
      return null
    },
  })
  await loaded
  page.openAddForm()
  page.addDraft.value = { name: '数据目录', dir: '/srv/data-dir' }

  // 取消确认：只发一次 POST，表单保留并报友好取消原因。
  await page.createCustomTarget()
  assert.equal(posts.length, 1)
  assert.ok(!posts[0].confirmNonDist)
  assert.equal(page.showAdd.value, true)
  assert.match(page.addError.value, /已取消保存/)

  // 用户确认：带 confirmNonDist: true 重试成功并关闭弹窗。
  allow = true
  await page.createCustomTarget()
  assert.equal(posts.length, 3)
  assert.equal(posts[2].confirmNonDist, true)
  assert.equal(page.showAdd.value, false)
})

test('前端在线文件编辑放弃未保存修改需要确认', async () => {
  let allow = false
  const dialog = filesDialogPage({
    confirm: () => allow,
    request: async (path) => {
      const rel = new URL('http://localhost' + path).searchParams.get('path') ?? ''
      if (!rel) return { type: 'directory', entries: [{ name: 'a.js', directory: false, size: 10, available: true }] }
      return { type: 'file', preview: true, size: 6, version: 'v1', content: 'let a=1' }
    },
  })
  await dialog.loaded
  await dialog.page.openFile('a.js')
  dialog.page.draft.value = 'let a=2'
  dialog.page.resetDraft()
  assert.equal(dialog.page.draft.value, 'let a=2', 'must not discard when confirm is cancelled')
  allow = true
  dialog.page.resetDraft()
  assert.equal(dialog.page.draft.value, 'let a=1')
})

test('前端项目表格包含可为空的访问地址列及行内编辑入口', () => {
  const source = read('FrontendDeployPage.vue')
  assert.match(source, /<th class="col-access">访问地址<\/th>/)
  assert.match(source, /colspan="6" class="frontend-table-empty"/)
  assert.match(source, /class="frontend-access-cell" @click\.stop/)
  assert.match(source, /accessUrlLabel\(target\.accessUrl\)/)
  assert.match(source, /placeholder="http:\/\/ 或 https:\/\//)
  assert.match(source, /id="frontend-custom-access-url"/)
  const css = read('style.css')
  assert.match(css, /\.frontend-table \.col-access \{ width: 17%; \}/)
})

test('行内保存访问地址支持新增、清空与格式校验', async () => {
  const calls = []
  let targets = [
    { kind: 'service', targetId: 'app', serviceId: 'app', name: 'App', dir: '/srv/app/front/dist', accessUrl: '' },
    { kind: 'custom', targetId: 'ft_1', customId: 'ft_1', name: '站点', dir: '/data/site/dist', accessUrl: 'http://old.example.com' },
  ]
  const { page, loaded } = deployPage({
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      if (path === '/api/frontend/targets') return { targets: targets.map(t => ({ ...t })), excluded: [], maxUploadBytes: 200 << 20 }
      if (method === 'PUT') {
        calls.push([path, JSON.parse(options.body)])
        if (path === '/api/services/app/frontend/settings') {
          targets = targets.map(t => t.targetId === 'app' ? { ...t, accessUrl: JSON.parse(options.body).accessUrl } : t)
          return { serviceId: 'app', accessUrl: JSON.parse(options.body).accessUrl }
        }
        if (path === '/api/frontend/custom/ft_1') {
          const body = JSON.parse(options.body)
          targets = targets.map(t => t.targetId === 'ft_1' ? { ...t, accessUrl: body.accessUrl } : t)
          return { ...targets[1] }
        }
      }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await loaded

  page.startEditAccessUrl(page.targets.value[0])
  assert.equal(page.accessUrlEditingId.value, 'app')
  page.accessUrlInput.value = 'not-a-url'
  await page.saveAccessUrl(page.targets.value[0])
  assert.equal(page.accessUrlEditingId.value, 'app')
  assert.match(page.accessUrlError.value, /http:\/\//)
  assert.equal(calls.length, 0)

  page.accessUrlInput.value = ' http://192.168.1.10:8080/admin '
  await page.saveAccessUrl(page.targets.value[0])
  assert.deepEqual(calls.at(-1), ['/api/services/app/frontend/settings', { accessUrl: 'http://192.168.1.10:8080/admin' }])
  assert.equal(page.targets.value[0].accessUrl, 'http://192.168.1.10:8080/admin')
  assert.equal(page.accessUrlEditingId.value, '')

  // 允许清空访问地址。
  page.startEditAccessUrl(page.targets.value[0])
  page.accessUrlInput.value = ''
  await page.saveAccessUrl(page.targets.value[0])
  assert.deepEqual(calls.at(-1), ['/api/services/app/frontend/settings', { accessUrl: '' }])
  assert.equal(page.targets.value[0].accessUrl, '')

  // 手动项目通过原有 PUT 接口保存访问地址，不改动名称与目录。
  page.startEditAccessUrl(page.targets.value[1])
  page.accessUrlInput.value = 'https://site.example.com/'
  await page.saveAccessUrl(page.targets.value[1])
  assert.deepEqual(calls.at(-1), ['/api/frontend/custom/ft_1', { name: '站点', dir: '/data/site/dist', accessUrl: 'https://site.example.com/' }])
  assert.equal(page.targets.value[1].accessUrl, 'https://site.example.com/')
})

test('新增与编辑表单可填写可选访问地址', async () => {
  const calls = []
  let created = null
  const { page, loaded } = deployPage({
    request: async (path, options = {}) => {
      const method = options.method ?? 'GET'
      if (path === '/api/frontend/targets') return { targets: created ? [created] : [], excluded: [], maxUploadBytes: 200 << 20 }
      if (path === '/api/frontend/custom' && method === 'POST') {
        calls.push(JSON.parse(options.body))
        created = { kind: 'custom', ...JSON.parse(options.body), targetId: 'ft_2', customId: 'ft_2', distExists: false }
        return created
      }
      throw new Error('unexpected ' + method + ' ' + path)
    },
  })
  await loaded
  page.openAddForm()
  page.addDraft.value = { name: '后台', dir: '/data/admin/dist', accessUrl: 'javascript:alert(1)' }
  await page.createCustomTarget()
  assert.equal(page.showAdd.value, true)
  assert.match(page.addError.value, /http:\/\//)
  assert.equal(calls.length, 0)

  page.addDraft.value.accessUrl = 'https://admin.example.com'
  await page.createCustomTarget()
  assert.deepEqual(calls[0], { name: '后台', dir: '/data/admin/dist', accessUrl: 'https://admin.example.com' })
  assert.equal(page.showAdd.value, false)
  assert.equal(page.targets.value[0].accessUrl, 'https://admin.example.com')
})
