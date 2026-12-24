import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, ref, shallowRef } from 'vue'

const read = name => readFileSync(new URL('../src/' + name, import.meta.url), 'utf8')

function deployPage({ onUpload } = {}) {
  const uploads = []
  const mounted = []
  class FakeXHR {
    upload = {}
    open(method, url) { Object.assign(this, { method, url }); uploads.push(this) }
    send(body) { this.body = body; onUpload?.(this) }
    abort() { this.aborted = true; this.onabort?.() }
  }
  class FakeFormData {
    append(name, file) { Object.assign(this, { name, file }) }
  }
  const setup = read('FrontendDeployPage.vue').match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const page = runInNewContext(`${setup}\n;({ targets, selectedId, info, loading, loadError, file, uploadError, uploading, result, chooseFile, startUpload, loadTargets, changeTarget, formatBytes, maxBytes })`, {
    computed, ref, shallowRef,
    defineProps: () => ({
      request: async path => {
        if (path === '/api/frontend/targets') {
          return { targets: [{ serviceId: 'app', serviceName: 'App', groupName: 'Group', appDir: '/srv/app', relativePath: 'front/dist', distExists: true }] }
        }
        if (path === '/api/services/app/frontend') {
          return {
            serviceId: 'app', serviceName: 'App', groupName: 'Group', appDir: '/srv/app', relativePath: 'front/dist',
            distExists: true, fileCount: 3, size: 2048, distModified: '2026-12-24T00:00:00Z',
            backups: [{ name: 'dist20261224000000', modified: '2026-12-24T00:00:00Z' }], maxUploadBytes: 200 << 20,
          }
        }
        throw new Error('unexpected request ' + path)
      },
    }),
    onMounted: callback => mounted.push(callback),
    onBeforeUnmount() {},
    XMLHttpRequest: FakeXHR,
    FormData: FakeFormData,
  })
  const loaded = Promise.all(mounted.map(callback => callback())).then(() => new Promise(resolve => setTimeout(resolve, 0)))
  return { page, uploads, loaded }
}

test('frontend deploy page is wired into navigation and describes the backup convention', () => {
  const app = read('App.vue')
  assert.match(app, /import FrontendDeployPage from '\.\/FrontendDeployPage\.vue'/)
  assert.match(app, /path: '\/frontend', label: '前端发布'/)
  assert.match(app, /<FrontendDeployPage v-else-if="currentPage === 'frontend'" :request="request" \/>/)
  const source = read('FrontendDeployPage.vue')
  assert.match(source, /上传并更新/)
  assert.match(source, /distYYYYMMDDHHMMSS/)
  assert.match(source, /最多保留最近 20 个/)
})

test('loads targets and info, and rejects non-zip files before uploading', async () => {
  const { page, uploads, loaded } = deployPage()
  await loaded
  assert.equal(page.loading.value, false)
  assert.equal(page.selectedId.value, 'app')
  assert.equal(page.info.value.fileCount, 3)
  assert.equal(page.info.value.backups.length, 1)
  page.chooseFile({ target: { files: [{ name: 'dist.tar', size: 100 }] } })
  assert.match(page.uploadError.value, /\.zip/)
  page.startUpload()
  assert.equal(uploads.length, 0)
  assert.equal(page.uploading.value, false)
})

test('uploads zip to the service frontend endpoint and reports the backup name', async () => {
  let xhr
  const { page, uploads, loaded } = deployPage({ onUpload: instance => { xhr = instance } })
  await loaded
  const file = { name: 'dist.zip', size: 1024 }
  page.chooseFile({ target: { files: [file] } })
  assert.equal(page.uploadError.value, '')
  page.startUpload()
  assert.equal(uploads.length, 1)
  assert.equal(xhr.method, 'POST')
  assert.equal(xhr.url, '/api/services/app/frontend')
  assert.equal(xhr.body.name, 'file')
  assert.equal(xhr.body.file, file)
  assert.equal(page.uploading.value, true)
  xhr.status = 200
  xhr.response = { path: 'front/dist', backup: 'dist20261224114400', files: 2, size: 4096, pruned: 0 }
  xhr.onload()
  assert.equal(page.uploading.value, false)
  assert.equal(page.result.value.backup, 'dist20261224114400')
  assert.equal(page.file.value, null)
})

test('shows server error and keeps the selected file when upload fails', async () => {
  let xhr
  const { page, loaded } = deployPage({ onUpload: instance => { xhr = instance } })
  await loaded
  const file = { name: 'dist.zip', size: 1024 }
  page.chooseFile({ target: { files: [file] } })
  page.startUpload()
  xhr.status = 400
  xhr.response = { error: 'ZIP 中未找到 index.html' }
  xhr.onload()
  assert.equal(page.uploading.value, false)
  assert.match(page.uploadError.value, /index\.html/)
  assert.equal(page.file.value, file)
})
