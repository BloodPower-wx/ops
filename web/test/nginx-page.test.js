import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { diffLines } from '../src/domain.js'
import { NGINX_SNIPPETS, breadcrumbAt, buildServerBlock, formatNginx, insertServerBlock, parseOutline } from '../src/nginxConf.js'

function loadPage(request) {
  const source = readFileSync(new URL('../src/NginxPage.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const mounted = []
  const emitted = []
  const confirmations = []
  const copied = []
  const state = runInNewContext(`${setup}\n;({ status, files, currentPath, current, original, draft, error, notice, errorLine, busy, reloadable, restartable, reloadHint, lastTest, testWarnList, testIssueItems, testBannerTone, currentNotLoaded, wizardDuplicateNames, outline, visibleOutline, outlineQuery, outlineScope, crumbs, wizard, wizardTarget, wizardError, wizardBlock, dirty, dirtyPaths, hasUnsaved, reviewOpen, conflictActive, diffStats, historyOpen, backups, historyPreview, historyView, historyDiffStats, historyMatchesCurrent, historyCopied, formatRelativeTime, copyHistoryContent, actionFailure, saveAndTestBusy, externalChanged, searchMode, contentQuery, contentResults, openFile, save, saveAllDirty, saveAndTest, restartNginx, discardDraftToOriginal, testConfig, reloadNginx, formatDraft, jumpToError, openWizard, applyWizard, openHistory, previewBackup, loadBackupToDraft, restoreBackup, refreshAll, runContentSearch, jumpToSearchHit, checkExternalChange, recoverTestAndStart })`, {
    ref, computed, reactive, watch, nextTick, diffLines,
    NGINX_SNIPPETS, breadcrumbAt, buildServerBlock, formatNginx, insertServerBlock, parseOutline,
    defineProps: () => ({ request }),
    defineEmits: () => (name, value) => emitted.push([name, value]),
    onMounted: callback => mounted.push(callback),
    onBeforeUnmount() {},
    navigator: { clipboard: { writeText: async value => { copied.push(value) } } },
    window: {
      confirm: message => { confirmations.push(message); return true },
      addEventListener() {},
      removeEventListener() {},
    },
    console,
  })
  state.emitted = emitted
  state.confirmations = confirmations
  state.copied = copied
  state.mount = async () => { for (const callback of mounted) await callback() }
  return state
}

function createFakeServer(initialContents, { testResult = { passed: true, at: '2026-12-24T06:00:00Z', output: 'test is successful', errors: [], stale: false } } = {}) {
  const contents = { ...initialContents }
  const versions = {}
  let seq = 0
  const bump = path => { versions[path] = `v-${++seq}` }
  for (const path of Object.keys(contents)) bump(path)
  const snapshot = () => JSON.stringify(versions)
  const calls = []
  let currentTest = null
  let testedVersions = ''
  const request = async (path, options = {}) => {
    const method = options.method ?? 'GET'
    const parsedBody = options.body ? JSON.parse(options.body) : undefined
    calls.push({ method, path, headers: options.headers, body: parsedBody })
    if (path === '/api/nginx/status' || path === '/api/nginx/status?refresh=1') {
      return {
        enabled: true, ready: true, version: '1.25.3', bin: '/usr/sbin/nginx', binSource: 'path',
        conf: '/etc/nginx/nginx.conf', confSource: 'auto', confDir: '/etc/nginx', writable: true,
        service: 'nginx', restartMode: 'systemd', running: true, reloadable: false,
        lastTest: currentTest ? { ...currentTest, stale: testedVersions !== snapshot() } : null,
      }
    }
    if (path === '/api/nginx/files') {
      return { files: [{ path: 'nginx.conf', main: true }, { path: 'conf.d/app.conf', main: false }] }
    }
    if (path.startsWith('/api/nginx/file?path=')) {
      const rel = decodeURIComponent(path.slice('/api/nginx/file?path='.length))
      if (method === 'PUT') {
        if (options.headers['If-Match'] !== versions[rel]) throw Object.assign(new Error('配置文件已变化'), { status: 412 })
        contents[rel] = parsedBody.content
        bump(rel)
      }
      return { path: rel, content: contents[rel], version: versions[rel], preview: true, main: rel === 'nginx.conf', size: contents[rel].length }
    }
    if (path.startsWith('/api/nginx/file/history/content')) {
      return { content: 'server {\n    listen 80;\n}\n' }
    }
    if (path.startsWith('/api/nginx/file/history')) {
      return { backups: [{ id: '20261224-060000.000000000', time: '2026-12-24T06:00:00Z', size: 22 }] }
    }
    if (path === '/api/nginx/test') {
      currentTest = JSON.parse(JSON.stringify(testResult))
      testedVersions = snapshot()
      return { ...currentTest, stale: false }
    }
    if (path === '/api/nginx/reload') return { message: '配置已重载', output: '' }
    if (path === '/api/nginx/restart') return { message: 'nginx 服务已重启', output: '' }
    throw new Error(`unexpected ${method} ${path}`)
  }
  return {
    request, calls, contents, versions,
    setTest: value => { currentTest = value },
    externalEdit: (path, content) => { contents[path] = content; bump(path) },
  }
}

const mainConf = 'worker_processes auto;\nevents {}\nhttp {\n    include conf.d/*.conf;\n}\n'
const siteConf = 'server {\n    listen 80;\n}\n'

test('nginx page mounts, formats, saves, tests and reloads with the safety gate', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()

  assert.equal(page.status.value.enabled, true)
  assert.equal(page.currentPath.value, 'nginx.conf')
  assert.equal(page.files.value.length, 2)
  assert.deepEqual(page.outline.value.map(item => item.label), ['events', 'http'])
  assert.equal(page.reloadable.value, false)
  assert.match(page.reloadHint.value, /请先测试配置/)

  page.draft.value = 'http {\ninclude conf.d/*.conf;\nserver { listen 81; }\n}\n'
  assert.equal(page.dirty.value, true)
  assert.ok(page.emitted.some(([name, value]) => name === 'dirty-change' && value === true), 'dirty-change must reach App.vue')
  page.formatDraft()
  assert.match(page.draft.value, /^http \{\n  include conf\.d\/\*\.conf;\n  server \{\n    listen 81;\n  \}\n\}\n$/)
  assert.match(page.reloadHint.value, /未保存/)

  await page.save()
  const put = api.calls.find(call => call.method === 'PUT')
  assert.ok(put && put.headers['If-Match'])
  assert.equal(api.contents['nginx.conf'], page.draft.value, 'fake server must actually persist PUT content')
  assert.equal(page.dirty.value, false)
  assert.match(page.notice.value, /已保存/)

  // 保存后服务端状态里的测试结果为空或已过期，必须重新测试。
  assert.equal(page.reloadable.value, false)
  assert.match(page.reloadHint.value, /请先测试配置/)

  page.draft.value = 'server {\n    listen 81;\n}\n'
  await page.save()
  await page.testConfig()
  assert.equal(page.lastTest.value.passed, true)
  assert.equal(page.reloadable.value, true)

  await page.reloadNginx()
  assert.ok(api.calls.some(call => call.method === 'POST' && call.path === '/api/nginx/reload'))
  assert.match(page.notice.value, /已重载/)
})

test('nginx page jumps to the failing file and line after a failed test', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf }, {
    testResult: {
      passed: false,
      at: '2026-12-24T06:00:00Z',
      output: 'nginx: [emerg] unknown directive "proxy_pas" in /etc/nginx/conf.d/app.conf:2',
      errors: [{ level: 'emerg', message: 'unknown directive "proxy_pas"', file: '/etc/nginx/conf.d/app.conf', path: 'conf.d/app.conf', line: 2, managed: true }],
      stale: false,
    },
  })
  const page = loadPage(api.request)
  await page.mount()
  page.draft.value = mainConf + '# unsaved note in main\n'
  await page.testConfig()
  assert.equal(page.lastTest.value.passed, false)
  assert.match(page.error.value, /测试失败/)
  assert.equal(page.currentPath.value, 'conf.d/app.conf')
  assert.equal(page.errorLine.value, 2)
  assert.equal(page.reloadable.value, false)
  assert.match(page.reloadHint.value, /未保存|测试未通过/)

  // 跳回主配置时草稿仍在，且跳转过程没有弹出“放弃修改”确认框。
  await page.openFile('nginx.conf')
  assert.equal(page.draft.value, mainConf + '# unsaved note in main\n')
  assert.equal(page.confirmations.length, 0)
})

test('nginx page wizard inserts a generated server block into the http block of the main config', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  page.openWizard()
  assert.equal(page.wizardTarget.value, 'conf.d/app.conf', '默认优先写入非主配置分站文件')
  page.wizardTarget.value = 'nginx.conf'
  page.wizard.serverName = 'new.example.com'
  page.wizard.mode = 'proxy'
  page.wizard.proxyTarget = '127.0.0.1:9000'
  page.wizard.websocket = true
  assert.match(page.wizardBlock.value.text, /proxy_pass http:\/\/127\.0\.0\.1:9000;/)
  await page.applyWizard()
  assert.equal(page.dirty.value, true)
  assert.match(page.notice.value, /http 块/)
  assert.match(page.draft.value, /include conf\.d\/\*\.conf;\n\n {4}server \{\n {8}listen 80;\n {8}server_name new\.example\.com;\n/)
  assert.match(page.draft.value, /proxy_set_header Upgrade \$http_upgrade;/)
  assert.equal(page.reloadable.value, false)
})

test('nginx page history loads a backup into the draft without writing', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  await page.openHistory()
  assert.equal(page.backups.value.length, 1)
  assert.match(page.historyPreview.value.content, /listen 80/, 'opening history auto-selects the latest backup')
  page.loadBackupToDraft()
  assert.equal(page.historyOpen.value, false)
  assert.equal(page.draft.value, 'server {\n    listen 80;\n}\n')
  assert.equal(page.dirty.value, true)
  assert.ok(!api.calls.some(call => call.method === 'PUT' || (call.method === 'POST' && call.path !== '/api/nginx/test')))
})

test('nginx history exposes relative time, diff stats, copy and a clear restore confirmation', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  await page.openHistory()
  assert.match(page.formatRelativeTime(new Date().toISOString()), /刚刚/)
  assert.match(page.formatRelativeTime(new Date(Date.now() - 5 * 60_000).toISOString()), /分钟前/)
  assert.equal(page.historyView.value, 'content')
  assert.equal(page.historyDiffStats.value.add > 0 || page.historyDiffStats.value.remove > 0, true)
  assert.equal(page.historyMatchesCurrent.value, false)
  await page.copyHistoryContent()
  assert.equal(page.historyCopied.value, true)
  assert.match(page.copied[0], /listen 80/)
  await page.previewBackup(page.backups.value[0])
  assert.equal(page.historyCopied.value, false, 'switching version resets the copied flag')

  await page.restoreBackup(page.backups.value[0])
  assert.equal(page.confirmations.length, 1)
  assert.match(page.confirmations[0], /当前内容会先自动存入历史/)
})

test('nginx history view renders the shared DiffView and readonly editor', () => {
  const source = readFileSync(new URL('../src/NginxPage.vue', import.meta.url), 'utf8')
  assert.match(source, /<NginxEditor :model-value="historyPreview\.content" readonly \/>/)
  assert.match(source, /<DiffView :before="historyPreview\.content" :after="original"/)
  assert.match(source, /<DiffView :before="original" :after="draft"/)
})

test('nginx page 412 conflict keeps draft (even empty) and reviews diff against latest server content', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()

  // 用户在本地把文件清空（草稿为 ''），同时外部进程修改了服务器文件。
  page.draft.value = ''
  const external = mainConf + '# changed by another admin\n'
  api.externalEdit('nginx.conf', external)
  await page.save()

  assert.equal(page.draft.value, '', '412 must not overwrite an intentionally empty draft with server content')
  assert.equal(page.original.value, external)
  assert.equal(page.conflictActive.value, true)
  assert.equal(page.reviewOpen.value, true)
  assert.equal(page.current.value.version, api.versions['nginx.conf'], 'version must advance to server latest for explicit overwrite')

  // 放弃草稿采用服务器版本。
  page.discardDraftToOriginal()
  assert.equal(page.draft.value, external)
  assert.equal(page.dirty.value, false)
  assert.equal(page.conflictActive.value, false)

  // 再次冲突后选择覆盖保存，应使用最新 version 写入草稿。
  page.draft.value = '# my intentional overwrite\n'
  api.externalEdit('nginx.conf', external + '# second external edit\n')
  await page.save()
  assert.equal(page.conflictActive.value, true)
  await page.save()
  assert.equal(api.contents['nginx.conf'], '# my intentional overwrite\n')
  assert.equal(page.conflictActive.value, false)
  assert.equal(page.reviewOpen.value, false)
})

test('nginx page saves multiple dirty drafts together', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  await page.openFile('conf.d/app.conf')
  page.draft.value = 'server {\n    listen 8081;\n}\n'
  await page.openFile('nginx.conf')
  page.draft.value = mainConf.replace('http {', 'http {\n    # multi-draft\n')
  assert.deepEqual([...page.dirtyPaths.value], ['conf.d/app.conf', 'nginx.conf'])
  await page.saveAllDirty()
  assert.equal(page.hasUnsaved.value, false)
  assert.match(api.contents['conf.d/app.conf'], /listen 8081/)
  assert.match(api.contents['nginx.conf'], /# multi-draft/)
})

test('nginx page is lazy-loaded from App.vue to keep CodeMirror out of the initial bundle', () => {
  const app = readFileSync(new URL('../src/App.vue', import.meta.url), 'utf8')
  assert.match(app, /const NginxPage = defineAsyncComponent\(\(\) => import\('\.\/NginxPage\.vue'\)\)/)
  assert.doesNotMatch(app, /^import NginxPage from/m)
  assert.match(app, /<NginxPage v-else-if="currentPage === 'nginx'" :request="request" @dirty-change="fileDirty = \$event" \/>/)
})

test('saveAllDirty on non-current file 412 keeps both drafts, stays on current file and recovers cleanly', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()

  await page.openFile('conf.d/app.conf')
  await page.openFile('nginx.conf')
  const myDraft = mainConf.replace('http {', 'http {\n    # my precious nginx edit')
  page.draft.value = myDraft
  await page.openFile('conf.d/app.conf')
  page.draft.value = siteConf.replace('listen 80;', 'listen 9999;')

  const external = mainConf + '# external admin edit\n'
  api.externalEdit('nginx.conf', external)

  await page.saveAllDirty()

  assert.equal(page.currentPath.value, 'conf.d/app.conf', 'must not switch away from current file')
  assert.equal(page.reviewOpen.value, false, 'must not open an empty diff modal for the wrong file')
  assert.equal(page.conflictActive.value, false)
  assert.match(page.error.value, /nginx\.conf/)
  assert.match(page.error.value, /草稿已完整保留/)
  assert.match(api.contents['conf.d/app.conf'], /9999/)
  assert.equal(api.contents['nginx.conf'], external, 'conflicting file on server must not be overwritten')

  await page.openFile('nginx.conf')
  assert.equal(page.draft.value, myDraft, 'conflicting draft must survive')
  assert.equal(page.original.value, external, 'baseline must advance to server latest')
  assert.equal(page.dirty.value, true)
  assert.equal(page.reviewOpen.value, false)

  // 草稿已对齐最新版本号，直接对比后保存即可生效，不再陷入 412 循环。
  await page.save()
  assert.equal(page.error.value, '')
  assert.equal(api.contents['nginx.conf'], myDraft)
  assert.equal(page.dirty.value, false)
})

test('saveAllDirty on current file 412 opens diff against latest with draft intact', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  await page.openFile('nginx.conf')
  page.draft.value = mainConf.replace('http {', 'http {\n    # mine')
  const external = mainConf + '# external\n'
  api.externalEdit('nginx.conf', external)

  await page.saveAllDirty()
  assert.equal(page.reviewOpen.value, true)
  assert.equal(page.conflictActive.value, true)
  assert.equal(page.draft.value, mainConf.replace('http {', 'http {\n    # mine'))
  assert.equal(page.original.value, external)
})

test('nginx reload disabled while stopped but restart allowed, and refreshAll forces env re-detect', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  await page.testConfig()
  assert.equal(page.reloadable.value, true)
  assert.equal(page.restartable.value, true)

  page.status.value = { ...page.status.value, running: false }
  assert.equal(page.reloadable.value, false)
  assert.equal(page.restartable.value, true)
  assert.match(page.reloadHint.value, /当前未运行/)

  await page.refreshAll()
  assert.ok(api.calls.some(call => call.path === '/api/nginx/status?refresh=1'))
})

test('saving via real file syncs cached symlink entry version so it never self-conflicts', async () => {
  const siteConf = 'server {\n    listen 80;\n}\n'
  const contents = { 'sites-available/default': siteConf, 'sites-enabled/default': siteConf }
  const versions = { 'sites-available/default': 'v1', 'sites-enabled/default': 'v1' }
  const request = async (path, options = {}) => {
    if (path === '/api/nginx/status') return { enabled: true, ready: true, lastTest: null }
    if (path === '/api/nginx/files') return { files: [
      { path: 'sites-available/default', main: false },
      { path: 'sites-enabled/default', main: false, linkTo: 'sites-available/default' },
    ] }
    const rel = decodeURIComponent(path.split('path=')[1])
    if (options.method === 'PUT') {
      const body = JSON.parse(options.body)
      contents['sites-available/default'] = body.content
      versions['sites-available/default'] = 'v2'
      return { path: rel, content: body.content, version: 'v2', preview: true, main: false }
    }
    return { path: rel, content: contents['sites-available/default'], version: versions['sites-available/default'], preview: true, main: false }
  }
  const page = loadPage(request)
  await page.mount()

  // 先缓存软链接入口（旧基准 v1），再通过真实文件入口修改并保存。
  await page.openFile('sites-enabled/default')
  await page.openFile('sites-available/default')
  page.draft.value = siteConf.replace('80', '8080')
  await page.save()
  assert.equal(page.dirtyPaths.value.length, 0)

  // 切回软链接入口应直接看到新内容且无残留假冲突。
  await page.openFile('sites-enabled/default')
  assert.match(page.draft.value, /listen 8080;/)
  assert.equal(page.dirty.value, false)
})

test('outline filter narrows blocks and preserves original line numbers', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  assert.ok(page.outline.value.length > 0)

  page.outlineQuery.value = '不存在的块xyz'
  assert.equal(page.visibleOutline.value.length, 0)
  page.outlineQuery.value = 'http'
  assert.ok(page.visibleOutline.value.length > 0)
  assert.ok(page.visibleOutline.value.every(item => item.line >= 1 && item.line <= mainConf.split('\n').length))

  // 切换文件时自动清空大纲筛选。
  await page.openFile('conf.d/app.conf')
  assert.equal(page.outlineQuery.value, '')
})

test('nginx dialogs apply width classes on OpsDialog outer shell instead of inner section', () => {
  const source = readFileSync(new URL('../src/NginxPage.vue', import.meta.url), 'utf8')
  assert.match(source, /<OpsDialog v-if="wizardOpen" class="nginx-wizard-modal"/)
  assert.match(source, /<OpsDialog v-if="reviewOpen" class="nginx-review-modal"/)
  assert.match(source, /<OpsDialog v-if="historyOpen" class="nginx-history-modal"/)
  assert.doesNotMatch(source, /<section class="modal-section nginx-wizard">/)
})

test('passed nginx -t with warn shows amber warning banner instead of hiding warnings', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  page.status.value = {
    ...page.status.value,
    lastTest: {
      passed: true, at: '2026-12-24T08:00:00Z', stale: false, output: 'syntax is ok',
      errors: [{ level: 'warn', message: 'conflicting server name "a.com" on 0.0.0.0:80, ignored', file: '/etc/nginx/conf.d/a.conf', line: 3, path: 'conf.d/app.conf', managed: true }],
    },
  }
  assert.equal(page.testBannerTone.value, 'is-warn')
  assert.equal(page.testWarnList.value.length, 1)
  assert.equal(page.testIssueItems.value.length, 1)
})

test('saveAndTest saves before testing and aborts test when save hits 412 conflict', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()

  page.draft.value = mainConf.replace('worker_processes auto;', 'worker_processes 4;')
  await page.saveAndTest()
  assert.equal(api.contents['nginx.conf'], page.draft.value)
  assert.ok(api.calls.some(call => call.method === 'POST' && call.path === '/api/nginx/test'))
  assert.equal(page.lastTest.value.passed, true)

  const beforeTestCalls = api.calls.filter(call => call.method === 'POST' && call.path === '/api/nginx/test').length
  page.draft.value = 'worker_processes 8;\n'
  api.externalEdit('nginx.conf', mainConf + '# external\n')
  await page.saveAndTest()
  assert.equal(page.conflictActive.value, true)
  assert.equal(api.calls.filter(call => call.method === 'POST' && call.path === '/api/nginx/test').length, beforeTestCalls, 'must not test after failed save')
})

test('restart works when nginx is stopped and failure exposes raw output for rescue', async () => {
  let restartFails = true
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const request = async (path, options = {}) => {
    if (path === '/api/nginx/restart' && options?.method === 'POST') {
      if (restartFails) {
        const err = Object.assign(new Error('重启失败（旧进程已退出）：bind() failed'), { status: 502, output: 'nginx: [emerg] bind() to 0.0.0.0:80 failed (98: Address already in use)' })
        throw err
      }
      return { message: 'nginx 已重启' }
    }
    return api.request(path, options)
  }
  const page = loadPage(request)
  await page.mount()
  await page.testConfig()
  page.status.value = { ...page.status.value, running: false }
  assert.equal(page.reloadable.value, false)
  assert.equal(page.restartable.value, true)

  const okFail = await page.restartNginx({ skipConfirm: true })
  assert.equal(okFail, false)
  assert.match(page.actionFailure.value.output, /Address already in use/)

  restartFails = false
  const okRecover = await page.restartNginx({ skipConfirm: true })
  assert.equal(okRecover, true)
  assert.equal(page.actionFailure.value, null)
})

test('wizard duplicate domain detection, outline scope and cross-file content search', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const baseRequest = api.request
  const request = async (path, options = {}) => {
    if (path.startsWith('/api/nginx/search?')) return { matches: [{ path: 'conf.d/app.conf', line: 2, text: 'listen 8080;' }], truncated: false }
    return baseRequest(path, options)
  }
  const page = loadPage(request)
  await page.mount()

  page.draft.value = 'server {\n    server_name dup.example.com;\n    location /api {\n        proxy_pass http://127.0.0.1:9000;\n    }\n}\nserver {\n    server_name other.example.com;\n}\nupstream backend {\n    server 127.0.0.1:9000;\n}\n'
  page.openWizard()
  page.wizardTarget.value = 'nginx.conf'
  page.wizard.serverName = 'dup.example.com fresh.example.com'
  assert.deepEqual([...page.wizardDuplicateNames.value], ['dup.example.com'])

  page.outlineScope.value = 'sites'
  assert.ok(page.visibleOutline.value.length >= 3)
  assert.ok(page.visibleOutline.value.every(item => item.type === 'server' || item.type === 'upstream'))

  page.searchMode.value = 'content'
  page.contentQuery.value = 'listen'
  await page.runContentSearch()
  assert.equal(page.contentResults.value.length, 1)
  await page.jumpToSearchHit(page.contentResults.value[0])
  assert.equal(page.currentPath.value, 'conf.d/app.conf')
})

test('external server change auto-syncs clean file but only flags dirty draft', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const page = loadPage(api.request)
  await page.mount()
  assert.equal(page.currentPath.value, 'nginx.conf')

  api.externalEdit('nginx.conf', mainConf + '# clean external\n')
  await page.checkExternalChange()
  assert.equal(page.draft.value, mainConf + '# clean external\n')
  assert.equal(page.externalChanged.value, false)

  page.draft.value = 'my precious dirty draft'
  api.externalEdit('nginx.conf', mainConf + '# second external\n')
  await page.checkExternalChange()
  assert.equal(page.draft.value, 'my precious dirty draft', 'dirty draft must never be overwritten')
  assert.equal(page.externalChanged.value, true)
})

test('currentNotLoaded flags non-main file missing from nginx -T loaded paths', async () => {
  const api = createFakeServer({ 'nginx.conf': mainConf, 'conf.d/app.conf': siteConf })
  const request = async (path, options = {}) => {
    if (path === '/api/nginx/active-files') return { available: true, files: ['/etc/nginx/nginx.conf'] }
    return api.request(path, options)
  }
  const page = loadPage(request)
  await page.mount()
  await new Promise(resolve => setTimeout(resolve, 20))
  assert.equal(page.currentNotLoaded.value, false, 'main conf never flagged')
  await page.openFile('conf.d/app.conf')
  assert.equal(page.currentNotLoaded.value, true, 'non-main file absent from nginx -T must be flagged')
})
