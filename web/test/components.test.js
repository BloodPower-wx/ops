import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, defineAsyncComponent, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'
import * as logWorkspace from '../src/logWorkspace.js'

function componentState(file, bindings, overrides = {}) {
  const source = readFileSync(new URL(`../src/${file}`, import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ ${bindings} })`, {
    ...domain,
    ...logWorkspace,
    computed, defineAsyncComponent, reactive, ref,
    nextTick: callback => callback(),
    Error,
    AbortController,
    URLSearchParams,
    document: { hidden: false },
    defineProps: () => ({ service: { id: 'worker' } }),
    defineEmits: () => () => {},
    onMounted() {},
    onBeforeUnmount() {},
    watch() {},
    requestAnimationFrame() {},
    window: { clearInterval() {}, setTimeout: callback => callback() },
    ...overrides,
  })
}

function jsonResponse(body, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

test('an expired session clears polling and the launch editor navigation lock', async () => {
  const cleared = []
  let timer = 0
  const app = componentState('App.vue', 'authenticated, jobs, request, scheduleRefresh, settingsSaving, navigate', {
    fetch: async () => jsonResponse({}, 401),
    window: {
      clearInterval: id => cleared.push(id),
      setInterval: () => ++timer,
      setTimeout: callback => callback(),
    },
  })
  app.authenticated.value = true
  app.settingsSaving.value = true
  app.scheduleRefresh()
  app.jobs.value.push(reactive({ id: 'job', status: 'running', targetIds: ['worker'] }))

  await assert.rejects(app.request('/api/groups'), /登录状态已失效/)

  assert.equal(app.authenticated.value, false)
  assert.equal(app.jobs.value.length, 0)
  assert.equal(cleared.at(-1), 1)
  app.authenticated.value = true
  assert.equal(app.navigate('/logs'), true)
})

test('an old request returning unauthorized after another login preserves the new session', async () => {
  let rejectOldRequest
  const app = componentState('App.vue', 'authenticated, request', {
    fetch: path => path === '/api/groups'
      ? new Promise(resolve => { rejectOldRequest = resolve })
      : Promise.resolve(jsonResponse({}, 401)),
  })
  app.authenticated.value = true
  const oldRequest = assert.rejects(app.request('/api/groups'), /登录状态已失效/)
  await assert.rejects(app.request('/api/services/worker/launch-args'), /登录状态已失效/)
  assert.equal(app.authenticated.value, false)
  app.authenticated.value = true

  rejectOldRequest(jsonResponse({}, 401))
  await oldRequest
  assert.equal(app.authenticated.value, true)
})

test('switching a legacy service updates its registration and refreshes the list', async () => {
  const calls = []
  const app = componentState('App.vue', 'authenticated, askForAction, confirmAction, groups, jobs, pendingAction', {
    fetch: async (path, options) => {
      calls.push([path, options.method ?? 'GET'])
      if (path === '/api/services/worker/use-builtin') return new Response(null, { status: 204 })
      return jsonResponse({ groups: [{ services: [{ id: 'worker', managementMode: 'builtin' }] }] })
    },
  })
  app.authenticated.value = true
  app.askForAction('use-builtin', { scope: 'service', service: { id: 'worker', managementMode: 'script' } })
  await app.confirmAction()
  assert.deepEqual(calls, [['/api/services/worker/use-builtin', 'POST'], ['/api/groups', 'GET']])
  assert.equal(app.groups.value[0].services[0].managementMode, 'builtin')
  assert.equal(app.jobs.value.length, 0)
  assert.equal(app.pendingAction.value, null)
})

test('editing group settings saves the full reordered list without mutating the displayed group', async () => {
  const calls = []
  const app = componentState('App.vue', 'authenticated, groupDraft, openGroupSettings, moveGroupService, submitForm', {
    fetch: async (path, options) => {
      if (options.method === 'PUT') {
        calls.push([path, JSON.parse(options.body)])
        return new Response(null, { status: 204 })
      }
      return jsonResponse({ groups: [] })
    },
  })
  const group = { id: 'orders', name: 'Orders', startMode: 'sequential', services: [{ id: 'worker' }, { id: 'api' }] }
  app.authenticated.value = true
  app.openGroupSettings(group)
  app.moveGroupService(1, -1)
  app.groupDraft.value.startMode = 'parallel'
  assert.deepEqual(group.services.map(service => service.id), ['worker', 'api'])
  await app.submitForm()
  assert.deepEqual(calls, [['/api/groups/orders/settings', { startMode: 'parallel', serviceIds: ['api', 'worker'] }]])
})

test('job polling recovers after one failed request', async () => {
  let polls = 0
  const app = componentState('App.vue', 'authenticated, isBusy, jobs, monitorJob', {
    fetch: async path => {
      if (path === '/api/groups') return jsonResponse({ groups: [] })
      if (++polls === 1) throw new Error('network unavailable')
      return jsonResponse({ status: 'succeeded' })
    },
  })
  app.authenticated.value = true
  const job = reactive({ id: 'job', status: 'queued', targetIds: ['worker'] })
  app.jobs.value.push(job)
  await app.monitorJob(job)
  assert.equal(polls, 2)
  assert.equal(job.status, 'succeeded')
  assert.equal(app.isBusy('worker'), false)
})

test('repeated job polling errors release the local busy indicator', async () => {
  let polls = 0
  const app = componentState('App.vue', 'authenticated, isBusy, jobs, monitorJob', {
    fetch: async path => {
      if (path === '/api/groups') return jsonResponse({ groups: [] })
      polls++
      throw new Error('network unavailable')
    },
  })
  app.authenticated.value = true
  const job = reactive({ id: 'job', status: 'queued', targetIds: ['worker'] })
  app.jobs.value.push(job)
  await app.monitorJob(job)
  assert.equal(polls, 3)
  assert.equal(job.status, 'monitor_error')
  assert.equal(app.isBusy('worker'), false)
})

test('a removed application is dropped from the log selection', () => {
  const page = componentState('LogsPage.vue', 'ids, pruneMissing, selected', {
    defineProps: () => ({
      groups: [{ name: '订单', services: [{ id: 'worker', name: '订单 API' }] }],
      request: async () => ({}),
    }),
    window: {
      location: { search: '?app=worker&app=removed', href: 'http://127.0.0.1/logs?app=worker&app=removed' },
      history: { replaceState() {} },
      clearInterval() {},
      setTimeout: callback => callback(),
    },
  })
  assert.equal(page.ids.value.join(','), 'worker,removed')
  page.pruneMissing()
  assert.equal(page.ids.value.join(','), 'worker')
  assert.equal(page.selected.value.map(service => service.id).join(','), 'worker')
})

test('session expiry keeps the shared log address for the next login', async () => {
  const navigations = []
  const app = componentState('App.vue', 'authenticated, currentPage, request', {
    fetch: async () => jsonResponse({}, 401),
    window: { location:{ pathname:'/logs', search:'?app=a&app=b' }, history:{ pushState: (_state,_title,path) => navigations.push(path) }, clearInterval() {} },
  })
  app.authenticated.value = true
  await assert.rejects(app.request('/api/groups'), /登录状态已失效/)
  assert.equal(app.currentPage.value, 'logs')
  assert.deepEqual(navigations, [])
})

test('operation records have a page and leaving files respects unsaved changes', () => {
  const paths = []
  let confirmLeave = false
  const app = componentState('App.vue', 'currentPage, fileDirty, navigate', {
    window: {
      location: { pathname: '/apps/worker/files', search: '' },
      history: { pushState: (_state, _title, path) => paths.push(path) },
      confirm: () => confirmLeave,
    },
  })
  app.fileDirty.value = true
  assert.equal(app.navigate('/'), false)
  assert.equal(app.currentPage.value, 'files')
  confirmLeave = true
  assert.equal(app.navigate('/'), true)
  assert.equal(app.currentPage.value, 'apps')
  app.navigate('/activity')
  assert.equal(app.currentPage.value, 'activity')
  assert.deepEqual(paths, ['/', '/activity'])
})

test('leaving launch settings preserves an unsaved draft when confirmation is declined', () => {
  const app = componentState('App.vue', 'settingsDirty, navigate, currentPage', {
    window: { location: { pathname: '/apps/worker/settings', search: '' }, confirm: () => false, history: { pushState() { throw new Error('unexpected navigation') } } },
  })
  app.settingsDirty.value = true
  assert.equal(app.navigate('/'), false)
  assert.equal(app.currentPage.value, 'settings')
})

test('sign out preserves an unsaved launch draft when confirmation is declined', async () => {
  const app = componentState('App.vue', 'authenticated, settingsDirty, signOut', {
    window: { confirm: () => false, clearInterval() {} },
    fetch: async () => { throw new Error('logout must not be requested') },
  })
  app.authenticated.value = true
  app.settingsDirty.value = true
  await app.signOut()
  assert.equal(app.authenticated.value, true)
  assert.equal(app.settingsDirty.value, true)
})

test('job polling retains timing and storage warnings from the server', async () => {
  const app = componentState('App.vue', 'authenticated, monitorJob', {
    fetch: async path => jsonResponse(path === '/api/groups' ? { groups: [] } : {
      status: 'succeeded', startedAt: '2026-11-11T00:00:00Z', finishedAt: '2026-11-11T00:00:05Z', error: '记录写入异常', steps: [],
    }),
  })
  app.authenticated.value = true
  const job = reactive({ id: 'job', status: 'queued' })
  await app.monitorJob(job)
  assert.equal(job.error, '记录写入异常')
  assert.equal(job.startedAt, '2026-11-11T00:00:00Z')
  assert.equal(job.finishedAt, '2026-11-11T00:00:05Z')
})
