import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, nextTick, ref, shallowRef } from 'vue'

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
  })`, {
    computed, nextTick, ref, shallowRef, AbortController,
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
  for (const text of ['前端项目列表', '上传并更新', 'YYYYMMDDHHMMSS', '最多保留最近 20 个', '新增地址', 'front/dist/', '取消上传', 'beforeunload']) {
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
  assert.match(page.fileProblem.value, /1\.0 KiB/)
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
    [409, { error: '已有前端发布任务正在进行，请稍后重试' }, /已有前端发布任务/],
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
