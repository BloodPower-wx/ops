import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { ref, shallowRef } from 'vue'

const read = name => readFileSync(new URL('../src/' + name, import.meta.url), 'utf8')

function updateDialog({ info, request, confirm = () => true, fetch = async () => ({ ok: true, json: async () => ({ authenticated: false }) }), reload } = {}) {
  const requests = []
  const uploads = []
  const events = []
  const mounted = []
  const timers = []
  class FakeXHR {
    upload = {}
    open(method, url) { Object.assign(this, { method, url }); uploads.push(this) }
    send(body) { this.body = body }
    abort() { this.aborted = true; this.onabort?.() }
  }
  class FakeFormData {
    append(name, file) { Object.assign(this, { name, file }) }
  }
  const defaultInfo = {
    supported: true, writable: true, version: 'abc1234', os: 'linux', arch: 'amd64',
    installDir: '/opt/jar-ops', binarySize: 1024, binaryModified: '2026-12-23T00:00:00Z',
    canRestart: true, hasPrevious: false, maxUploadBytes: 200 << 20, ...info,
  }
  const setup = read('PanelUpdateDialog.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const dialog = runInNewContext(`${setup}\n;({ info, loading, loadError, file, chooseFile, startUpload, uploadError, uploading, result, actionError, rollbackConfirm, rollbackNow, restartNow, restarting, requestClose })`, {
    ref, shallowRef,
    defineProps: () => ({ request: async (path, options) => {
      const entry = [path, options?.method ?? 'GET']
      requests.push(entry)
      if (request) return request(path, options)
      if (path === '/api/panel/update') return defaultInfo
      return { installed: true, size: 2048, sha256: '1234567890abcdef', previousSaved: true, restartRequired: true, canRestart: true }
    } }),
    defineEmits: () => (...args) => events.push(args),
    onMounted: callback => mounted.push(callback),
    onBeforeUnmount() {},
    window: {
      confirm,
      setTimeout: (callback, delay) => { timers.push({ callback, delay }); return timers.length },
      clearTimeout() {},
      location: { reload: () => reload?.() },
    },
    fetch,
    XMLHttpRequest: FakeXHR, FormData: FakeFormData,
  })
  const loaded = Promise.all(mounted.map(callback => callback()))
  return { dialog, requests, uploads, events, loaded, timers }
}

const choose = (dialog, name = 'jar-ops-linux-amd64.tar.gz', size = 4096) => dialog.chooseFile({ target: { files: [{ name, size }] } })

test('panel update entry is in the account area and opens the dialog', () => {
  const app = read('App.vue')
  assert.match(app, /aria-label="面板更新"[^>]*@click="updateOpen = true"/)
  assert.match(app, /<PanelUpdateDialog v-if="updateOpen" :request="request" @close="updateOpen = false"/)
  assert.match(read('PanelUpdateDialog.vue'), /上传发布包/)
  assert.match(read('PanelUpdateDialog.vue'), /恢复上一版/)
})

test('rejects non-release files and oversized packages before uploading', async () => {
  const { dialog, requests, uploads, loaded } = updateDialog()
  await loaded
  choose(dialog, 'app.zip', 100)
  dialog.startUpload()
  assert.match(dialog.uploadError.value, /\.tar\.gz/)
  assert.equal(uploads.length, 0)
  choose(dialog, 'jar-ops-linux-amd64.tar.gz', 300 << 20)
  dialog.startUpload()
  assert.match(dialog.uploadError.value, /上传上限/)
  assert.equal(uploads.length, 0)
})

test('uploads package, reports result, and restarts through the update endpoint', async () => {
  let reloaded = false
  const { dialog, requests, uploads, loaded, timers } = updateDialog({ reload: () => { reloaded = true } })
  await loaded
  assert.equal(dialog.info.value.arch, 'amd64')
  choose(dialog)
  dialog.startUpload()
  const xhr = uploads.at(-1)
  assert.equal(xhr.method, 'POST')
  assert.equal(xhr.url, '/api/panel/update')
  assert.equal(xhr.body.file.name, 'jar-ops-linux-amd64.tar.gz')
  xhr.upload.onprogress({ loaded: 2048, total: 4096 })
  assert.equal(dialog.uploading.value, true)
  xhr.status = 200
  xhr.response = { installed: true, size: 8192, sha256: 'abcdef1234567890', previousSaved: true, restartRequired: true, canRestart: true }
  xhr.onload()
  assert.equal(dialog.uploading.value, false)
  assert.equal(dialog.result.value.size, 8192)
  assert.match(dialog.result.value.sha256.slice(0, 12), /abcdef123456/)

  await dialog.restartNow()
  assert.ok(requests.some(([path, method]) => path === '/api/panel/update/restart' && method === 'POST'))
  assert.equal(dialog.restarting.value, true)
  const poll = timers.at(-1)
  assert.ok(poll.delay <= 500)
  poll.callback()
  await new Promise(resolve => setImmediate(resolve))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(reloaded, true)
})

test('keeps restart available for manual action when the panel is not managed by ops.sh', async () => {
  const { dialog, loaded, requests, uploads } = updateDialog({ info: { canRestart: false, restartHint: '面板不是通过同目录的 ops.sh 启动的，替换程序后请在服务器上手动重启面板。' } })
  await loaded
  assert.equal(dialog.info.value.canRestart, false)
  choose(dialog)
  dialog.startUpload()
  const xhr = uploads.at(-1)
  xhr.status = 200
  xhr.response = { installed: true, size: 8192, sha256: 'abcdef1234567890', previousSaved: true, restartRequired: true, canRestart: false, restartHint: '面板不是通过同目录的 ops.sh 启动的，替换程序后请在服务器上手动重启面板。' }
  xhr.onload()
  await dialog.restartNow()
  assert.equal(requests.some(([path]) => path === '/api/panel/update/restart'), false)
  assert.match(read('PanelUpdateDialog.vue'), /!result.canRestart && result.restartHint/)
})

test('rollback asks for confirmation and then replaces with the previous build', async () => {
  let rolledBack = false
  const { dialog, requests, loaded } = updateDialog({
    info: { hasPrevious: true, previousSize: 1024, previousModified: '2026-12-22T00:00:00Z' },
    request: async (path, options) => {
      if (path === '/api/panel/update') return { supported: true, writable: true, version: 'abc1234', os: 'linux', arch: 'amd64', installDir: '/opt/jar-ops', binarySize: 4096, binaryModified: '2026-12-23T00:00:00Z', canRestart: true, hasPrevious: true, previousSize: 1024, previousModified: '2026-12-22T00:00:00Z', maxUploadBytes: 200 << 20 }
      if (path === '/api/panel/update/rollback' && options?.method === 'POST') {
        rolledBack = true
        return { installed: true, size: 1024, sha256: 'fedcba9876543210', previousSaved: true, restartRequired: true, canRestart: true }
      }
      throw new Error('unexpected request ' + path)
    },
  })
  await loaded
  assert.equal(dialog.info.value.hasPrevious, true)
  dialog.rollbackConfirm.value = true
  await dialog.rollbackNow()
  assert.equal(rolledBack, true)
  assert.equal(dialog.result.value.sha256.slice(0, 12), 'fedcba987654')
})

test('closing while an upload is in flight requires confirmation and aborts', async () => {
  let confirmed = false
  const { dialog, events, uploads, loaded } = updateDialog({ confirm: () => confirmed })
  await loaded
  choose(dialog)
  dialog.startUpload()
  dialog.requestClose()
  assert.equal(uploads.at(-1).aborted, undefined)
  confirmed = true
  dialog.requestClose()
  assert.equal(uploads.at(-1).aborted, true)
  assert.ok(events.some(([event]) => event === 'close'))
})
