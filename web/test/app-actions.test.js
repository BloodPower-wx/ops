import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, defineAsyncComponent, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'

function windowDouble(overrides = {}) {
  return {
    location: { pathname: '/', search: '' },
    history: { pushState() {} },
    confirm: () => true,
    setInterval: () => 1,
    clearInterval() {},
    setTimeout: callback => callback(),
    ...overrides,
  }
}

// Runs App.vue's <script setup> in a VM so the row-action helpers can be tested
// without mounting the component or loading a DOM implementation.
function appState(bindings, { fetch, window = windowDouble(), document = { hidden: false } } = {}) {
  const source = readFileSync(new URL('../src/App.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ ${bindings} })`, {
    ...domain,
    computed,
    defineAsyncComponent,
    reactive,
    ref,
    Error,
    AbortController,
    URLSearchParams,
    nextTick: callback => callback(),
    fetch,
    document,
    onMounted() {},
    onBeforeUnmount() {},
    window,
  })
}

test('an unknown status row explains why its lifecycle actions are disabled', () => {
  const app = appState('actionDisabledReason, canRunServiceAction, rowBlockedReason, rowBlockedReasonId')
  const service = { id: 'worker', name: '订单 API' }

  assert.equal(app.rowBlockedReason(service), '状态未知，请刷新并检查应用')
  assert.equal(app.rowBlockedReasonId(service), 'app-blocked-worker')
  for (const action of ['start', 'stop', 'restart']) {
    assert.equal(app.canRunServiceAction(service, action), false, `${action} should be disabled`)
    assert.match(app.actionDisabledReason(service, action), /^状态未知/)
  }
})

test('a row with an active job reports the busy reason for every lifecycle action', () => {
  const app = appState('actionDisabledReason, canRunServiceAction, isBusy, jobs, rowBlockedReason')
  app.jobs.value.push(reactive({ id: 'job-1', status: 'running', targetIds: ['worker'] }))
  const service = { id: 'worker', name: '订单 API', status: 'running' }

  assert.equal(app.isBusy('worker'), true)
  assert.equal(app.rowBlockedReason(service), '应用正在执行任务')
  for (const action of ['start', 'stop', 'restart']) {
    assert.equal(app.canRunServiceAction(service, action), false, `${action} should be disabled`)
    assert.equal(app.actionDisabledReason(service, action), '应用正在执行任务')
  }
})

test('running and stopped rows keep their actions enabled without a blocked hint', () => {
  const app = appState('actionDisabledReason, canRunServiceAction, rowBlockedReason, rowBlockedReasonId')
  const running = { id: 'api', status: 'running' }
  const stopped = { id: 'api', status: 'stopped' }

  assert.equal(app.rowBlockedReason(running), '')
  assert.equal(app.rowBlockedReasonId(running), null)
  assert.equal(app.canRunServiceAction(running, 'stop'), true)
  assert.equal(app.canRunServiceAction(running, 'restart'), true)
  assert.equal(app.canRunServiceAction(running, 'start'), false)
  assert.equal(app.actionDisabledReason(running, 'start'), '应用已运行')

  assert.equal(app.rowBlockedReason(stopped), '')
  assert.equal(app.canRunServiceAction(stopped, 'start'), true)
  assert.equal(app.canRunServiceAction(stopped, 'stop'), false)
  assert.equal(app.actionDisabledReason(stopped, 'stop'), '应用未运行')
})

test('application rows feature only the applicable start or stop action', () => {
  const app = appState('primaryServiceAction, jobs')
  const running = { id: 'api', status: 'running' }
  const stopped = { id: 'worker', status: 'stopped' }

  assert.equal(app.primaryServiceAction(running)?.id, 'stop')
  assert.equal(app.primaryServiceAction(stopped)?.id, 'start')
  assert.equal(app.primaryServiceAction({ id: 'unknown', status: 'unknown' }), undefined)

  app.jobs.value.push({ id: 'job-1', status: 'running', targetIds: [running.id, stopped.id] })
  assert.equal(app.primaryServiceAction(running), undefined)
  assert.equal(app.primaryServiceAction(stopped), undefined)
})

test('the row file link navigates to files and the row log link goes straight to the log center', () => {
  const pushes = []
  const app = appState('openServiceFiles, openServiceLogs, dockOpen, groups, routePath, routeSearch', {
    window: windowDouble({ history: { pushState: (state, title, path) => pushes.push(path) } }),
  })
  app.groups.value = [{ id: 'g1', name: '后台管理', services: [{ id: 'worker', name: 'Worker' }] }]

  app.openServiceLogs({ id: 'worker' })
  assert.equal(app.dockOpen.value, false)
  assert.equal(app.routePath.value, '/logs')
  assert.equal(app.routeSearch.value, '?group=g1&app=worker')
  app.openServiceFiles({ id: 'order api' })
  assert.deepEqual(pushes, ['/logs?group=g1&app=worker', '/apps/order%20api/files'])
})

test('unknown and running registrations can be deleted via the red delete item in More unless busy', async () => {
  const calls = []
  const app = appState('askDeleteService, canRemoveService, confirmAction, jobs, pendingAction', {
    fetch: async (path, options) => {
      calls.push([path, options?.method ?? 'GET'])
      if (options?.method === 'DELETE') return new Response(null, { status: 204 })
      return Response.json({ groups: [] })
    },
  })

  for (const status of ['stopped', 'running', 'unknown']) {
    const service = { id: 'worker', name: '订单 API', status }
    assert.equal(app.canRemoveService(service), true, `${status} should be removable`)
    app.askDeleteService(service)
    assert.equal(app.pendingAction.value.action, 'delete')
    await app.confirmAction()
    assert.equal(app.pendingAction.value, null)
  }
  assert.deepEqual(calls.filter(([, method]) => method === 'DELETE'), [
    ['/api/services/worker', 'DELETE'],
    ['/api/services/worker', 'DELETE'],
    ['/api/services/worker', 'DELETE'],
  ])

  app.jobs.value.push(reactive({ id: 'job-9', status: 'running', targetIds: ['worker'] }))
  assert.equal(app.canRemoveService({ id: 'worker', status: 'unknown' }), false)

  const template = readFileSync(new URL('../src/App.vue', import.meta.url), 'utf8')
  assert.match(template, /<DropdownMenuItem destructive class="delete-action"/)
  assert.ok(template.includes('>删除</DropdownMenuItem>'))
  assert.ok(template.indexOf('<DropdownMenu>') < template.indexOf('>删除</DropdownMenuItem>'))
  assert.ok(template.indexOf('>删除</DropdownMenuItem>') < template.indexOf('</DropdownMenu>'))
  assert.equal(template.includes('>删除</Button>'), false)
  assert.ok(template.includes('确认删除'))
  assert.equal(template.includes('移除登记'), false)
})

test('the runtime dock remains available for lifecycle jobs while the log center menu item is merged into row logs', () => {
  const app = appState('openRuntimeDock, dockOpen, dockJobId, dockAppIds')
  app.openRuntimeDock(['api'], 'job-1')
  assert.equal(app.dockOpen.value, true)
  assert.equal(app.dockJobId.value, 'job-1')
  assert.deepEqual(Array.from(app.dockAppIds.value), ['api'])
  const template = readFileSync(new URL('../src/App.vue', import.meta.url), 'utf8')
  assert.equal(template.includes('在日志中心打开</DropdownMenuItem>'), false)
})

test('signing out clears the job list and stops polling', async () => {
  const fetches = []
  const cleared = []
  let intervalCallback
  let timer = 41
  const app = appState('authenticated, jobs, scheduleRefresh, signOut', {
    fetch: async path => {
      fetches.push(path)
      return new Response(null, { status: 204 })
    },
    window: windowDouble({
      setInterval: callback => {
        intervalCallback = callback
        return ++timer
      },
      clearInterval: id => cleared.push(id),
    }),
  })
  app.authenticated.value = true
  app.jobs.value.push(reactive({ id: 'job-1', status: 'running', targetIds: ['worker'] }))
  app.scheduleRefresh()
  assert.equal(typeof intervalCallback, 'function')

  await app.signOut()

  assert.equal(app.authenticated.value, false)
  assert.equal(app.jobs.value.length, 0)
  assert.equal(cleared.at(-1), 42)
  intervalCallback()
  await Promise.resolve()
  assert.deepEqual(fetches, ['/api/logout'])
})


test('group refresh pauses while hidden and resumes when visible', async () => {
  const calls = []
  let tick
  const document = { hidden: true }
  const app = appState('authenticated, scheduleRefresh, onVisibilityChange', {
    document,
    fetch: async path => { calls.push(path); return new Response(JSON.stringify({ groups: [] }), { headers: { 'content-type': 'application/json' } }) },
    window: windowDouble({ setInterval: callback => { tick = callback; return 1 } }),
  })
  app.authenticated.value = true
  app.scheduleRefresh()
  tick()
  await Promise.resolve()
  assert.deepEqual(calls, [])
  document.hidden = false
  app.onVisibilityChange()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.deepEqual(calls, ['/api/groups', '/api/jobs'])
})

test('returning to an application file page revalidates a history request started before the tab was hidden', async () => {
  const requests = []
  const document = { hidden: false }
  const app = appState('authenticated, restoreJobs, onVisibilityChange, onWindowFocus, serviceJarChangeKey', {
    document,
    window: windowDouble({ location: { pathname: '/apps/worker/files', search: '' } }),
    fetch: path => path === '/api/jobs'
      ? new Promise(resolve => requests.push(resolve))
      : Promise.resolve(Response.json({ groups: [] })),
  })
  app.authenticated.value = true
  const previous = app.restoreJobs()
  document.hidden = true
  app.onVisibilityChange()
  document.hidden = false
  app.onVisibilityChange()
  app.onWindowFocus()
  requests[0](Response.json({ jobs: [] }))
  await previous
  assert.equal(requests.length, 2)
  requests[1](Response.json({
    jobs: [{ id: 'replaced-jar', status: 'succeeded', finishedAt: '2026-11-18T00:00:00Z', steps: [{ serviceId: 'worker' }] }],
  }))
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(app.serviceJarChangeKey('worker'), 'replaced-jar')
  assert.equal(requests.length, 2)
})

test('restarting from the upload result sends the reviewed path and digest and opens the log dock', async () => {
  const calls = []
  const pushes = []
  const app = appState('restartUploadedJar, selectedJobId, currentPage, dockOpen, dockAppIds, dockJobId', {
    window: windowDouble({
      location: { pathname: '/apps/worker/files', search: '' },
      history: { pushState: (state, title, path) => pushes.push(path) },
    }),
    fetch: async (path, options) => {
      calls.push([path, options.body ? JSON.parse(options.body) : null])
      return Response.json({ jobId: 'restart-verified' }, { status: 202 })
    },
  })
  const jar = { path: 'lib/worker.jar', sha256: 'ab'.repeat(32) }
  await app.restartUploadedJar({ id: 'worker', name: 'Worker' }, jar)
  assert.deepEqual(calls[0], ['/api/services/worker/actions', { action: 'restart', jar }])
  assert.equal(app.currentPage.value, 'files')
  assert.equal(app.selectedJobId.value, '')
  assert.equal(app.dockOpen.value, true)
  assert.equal(app.dockJobId.value, 'restart-verified')
  assert.deepEqual(Array.from(app.dockAppIds.value), ['worker'])
  assert.deepEqual(pushes, [])
})

test('confirming start or restart stays on the application list and opens the runtime dock', async () => {
  const pushes = []
  const app = appState('askForAction, confirmAction, pendingAction, currentPage, dockOpen, dockAppIds, dockJobId', {
    fetch: async () => Response.json({ jobId: 'job-1' }, { status: 202 }),
    window: windowDouble({ history: { pushState: (state, title, path) => pushes.push(path) } }),
  })

  app.askForAction('start', { scope: 'service', service: { id: 'orders api', name: '订单 API' } })
  await app.confirmAction()
  app.askForAction('restart', { scope: 'group', group: { id: 'orders', name: '订单', services: [{ id: 'api' }, { id: 'worker' }] } })
  await app.confirmAction()

  assert.equal(app.currentPage.value, 'apps')
  assert.equal(app.dockOpen.value, true)
  assert.equal(app.dockJobId.value, 'job-1')
  assert.deepEqual(Array.from(app.dockAppIds.value).slice(0, 2), ['api', 'worker'])
  assert.deepEqual(pushes, [])
  assert.equal(app.pendingAction.value, null)
})

test('switching business groups from the logs page stays in logs and updates group query', () => {
  const pushes = []
  const app = appState('selectGroup, currentPage, routePath', {
    window: windowDouble({ location: { pathname: '/logs', search: '?group=a' }, history: { pushState: (state, title, path) => { pushes.push(path) } } }),
  })

  app.selectGroup('project b')
  assert.equal(app.currentPage.value, 'logs')
  assert.deepEqual(pushes, ['/logs?group=project%20b'])

  app.selectGroup('')
  assert.equal(app.currentPage.value, 'logs')
  assert.deepEqual(pushes, ['/logs?group=project%20b', '/logs'])
})

test('confirming stop stays on the application list', async () => {
  const pushes = []
  const app = appState('askForAction, confirmAction, pendingAction, currentPage', {
    fetch: async () => Response.json({ jobId: 'job-2' }, { status: 202 }),
    window: windowDouble({ history: { pushState: (state, title, path) => pushes.push(path) } }),
  })

  app.askForAction('stop', { scope: 'service', service: { id: 'worker', name: '订单 API' } })
  await app.confirmAction()

  assert.equal(app.currentPage.value, 'apps')
  assert.deepEqual(pushes, [])
})

test('confirming a JAR restore submits the reviewed backup and opens the log dock instead of activity', async () => {
  const calls = []
  const pushes = []
  const app = appState('askForJarRestore, confirmAction, pendingAction, currentPage, jobs, selectedJobId, dockOpen, dockAppIds, dockJobId, fileDirty', {
    fetch: async (path, options) => {
      calls.push([path, options.body ? JSON.parse(options.body) : null])
      return new Response(JSON.stringify({ jobId: 'restore-1' }), {
        status: 202, headers: { 'content-type': 'application/json' },
      })
    },
    window: windowDouble({
      location: { pathname: '/apps/worker/files', search: '' },
      history: { pushState: (state, title, path) => pushes.push(path) },
    }),
  })
  const sha256 = 'ab'.repeat(32)
  app.askForJarRestore({ id: 'worker', name: 'Worker' }, { path: 'lib/app.jar', backup: { sha256 } })
  assert.equal(calls.length, 0)
  // 即使项目文件页有未保存草稿，就地弹运行现场（不跳页）也必须生效。
  app.fileDirty.value = true
  await app.confirmAction()
  assert.deepEqual(calls[0], ['/api/services/worker/jar/restore', { path: 'lib/app.jar', sha256 }])
  assert.equal(app.pendingAction.value, null)
  assert.equal(app.currentPage.value, 'files')
  assert.equal(app.selectedJobId.value, '')
  assert.equal(app.dockOpen.value, true)
  assert.equal(app.dockJobId.value, 'restore-1')
  assert.deepEqual(Array.from(app.dockAppIds.value), ['worker'])
  assert.deepEqual(pushes, [])
  assert.equal(app.jobs.value[0].action, 'restore-jar')
})

test('entering operation records loads jobs created in another tab', async () => {
  const calls = []
  const app = appState('authenticated, navigate, jobs', {
    fetch: async path => {
      calls.push(path)
      return Response.json({ jobs: [{ id: 'other-tab', status: 'failed', steps: [{ serviceId: 'worker', action: 'start' }] }] })
    },
  })
  app.authenticated.value = true
  app.navigate('/activity')
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.deepEqual(calls, ['/api/jobs'])
  assert.equal(app.jobs.value[0]?.id, 'other-tab')
})

test('opening a newly uploaded task during an older list request revalidates the detail', async () => {
  const requests = []
  const app = appState('authenticated, restoreJobs, navigate, jobs, jobsLoading', {
    fetch: () => new Promise(resolve => requests.push(resolve)),
  })
  app.authenticated.value = true
  const previous = app.restoreJobs()
  app.navigate('/activity?job=new-upload')
  requests[0](Response.json({ jobs: [] }))
  await previous
  assert.equal(requests.length, 2)
  assert.equal(app.jobsLoading.value, true)
  requests[1](Response.json({ jobs: [{ id: 'new-upload', status: 'succeeded', steps: [] }] }))
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(app.jobs.value[0]?.id, 'new-upload')
})

test('job links and browser back use the selected server task', () => {
  const window = windowDouble({ location: { pathname: '/activity', search: '?job=from-link' } })
  const app = appState('navigate, onNavigation, selectedJobId', { window })
  assert.equal(app.selectedJobId.value, 'from-link')
  app.navigate('/activity?job=another')
  assert.equal(app.selectedJobId.value, 'another')
  app.onNavigation()
  assert.equal(app.selectedJobId.value, 'from-link')
})

test('server job synchronization can recover a locally unconfirmed result without dropping a submission', async () => {
  const app = appState('authenticated, restoreJobs, jobs', {
    fetch: async () => Response.json({
      jobs: [{ id: 'job-1', status: 'succeeded', action: 'upload-jar', targetName: 'Original worker name', steps: [{ serviceId: 'worker', action: 'upload-jar' }] }],
    }),
  })
  app.authenticated.value = true
  app.jobs.value = [
    { localId: 'submitting', status: 'submitting' },
    { id: 'job-1', localId: 'original-row', status: 'monitor_error' },
  ]
  await app.restoreJobs()
  assert.equal(app.jobs.value.find(job => job.id === 'job-1')?.status, 'succeeded')
  assert.equal(app.jobs.value.find(job => job.id === 'job-1')?.targetName, 'Original worker name')
  assert.equal(app.jobs.value.find(job => job.id === 'job-1')?.localId, 'original-row')
  assert.equal(app.jobs.value.filter(job => job.localId === 'submitting').length, 1)
})

test('local submission failures do not remove any of the 50 server records', async () => {
  const jobs = Array.from({ length: 50 }, (_, index) => ({ id: 'server-' + index, status: 'succeeded' }))
  const app = appState('authenticated, restoreJobs, jobs', { fetch: async () => Response.json({ jobs }) })
  app.authenticated.value = true
  app.jobs.value = [{ localId: 'submission', status: 'failed', createdAt: '2026-11-18T00:00:00Z' }]
  await app.restoreJobs()
  assert.equal(app.jobs.value.filter(job => job.id).length, 50)
  assert.equal(app.jobs.value.some(job => job.id === 'server-49'), true)
})

test('editing an application opens the prefilled form and saves changes with PUT', async () => {
  const calls = []
  const app = appState('openEditService, submitForm, serviceDraft, editingService, formDialog, formError', {
    fetch: async (path, options) => {
      calls.push([path, options.method, JSON.parse(options.body)])
      return new Response(null, { status: 204 })
    },
  })
  app.openEditService({
    id: 'cnt-auth', name: '认证', managementMode: 'builtin', appDir: '/data/auth',
    log: '/data/auth/logs/app.log', rotationMarker: '', port: '8080, 9090', configuredPort: '8080',
    accessUrl: 'http://192.168.1.20:8080/',
  }, { id: 'cnt-platform' })

  assert.equal(app.formDialog.value, 'service')
  assert.equal(app.editingService.value.id, 'cnt-auth')
  assert.deepEqual(JSON.parse(JSON.stringify(app.serviceDraft.value)), {
    id: 'cnt-auth', name: '认证', groupId: 'cnt-platform', appDir: '/data/auth',
    log: '/data/auth/logs/app.log', rotationMarker: '', port: '8080', accessUrl: 'http://192.168.1.20:8080/',
  })

  app.serviceDraft.value.name = ' 认证服务 '
  app.serviceDraft.value.port = ''
  app.serviceDraft.value.rotationMarker = '/data/auth/rotate.done'
  app.serviceDraft.value.accessUrl = ' http://192.168.1.20:8080/admin '
  await app.submitForm()

  assert.deepEqual(calls, [['/api/services/cnt-auth', 'PUT', {
    name: '认证服务', groupId: 'cnt-platform', appDir: '/data/auth',
    log: '/data/auth/logs/app.log', rotationMarker: '/data/auth/rotate.done', port: '', accessUrl: 'http://192.168.1.20:8080/admin',
  }]])
  assert.equal(app.formDialog.value, null)
  assert.equal(app.editingService.value, null)
  assert.equal(app.formError.value, '')
})

test('inline access URL editor saves and clears links via PUT without changing listening ports', async () => {
  const calls = []
  const app = appState('accessUrlEditingId, accessUrlInput, accessUrlError, saveAccessUrl', {
    fetch: async (path, options) => {
      calls.push([path, options.method, JSON.parse(options.body)])
      return new Response(null, { status: 204 })
    },
  })
  const service = { id: 'cnt-auth', name: '认证', appDir: '/data/auth', log: '/data/auth/logs/app.log', port: '8739, 19202', configuredPort: '8080', accessUrl: '' }
  app.accessUrlInput.value = ' http://10.0.0.5:8080/login '
  await app.saveAccessUrl(service, { id: 'cnt-platform' })
  assert.equal(service.accessUrl, 'http://10.0.0.5:8080/login')
  assert.equal(app.accessUrlEditingId.value, null)
  assert.equal(calls[0][2].accessUrl, 'http://10.0.0.5:8080/login')
  assert.equal(calls[0][2].port, '8080')

  app.accessUrlInput.value = 'not-a-url'
  await app.saveAccessUrl(service, { id: 'cnt-platform' })
  assert.equal(app.accessUrlError.value.length > 0, true)
  assert.equal(calls.length, 1)

  app.accessUrlInput.value = ''
  await app.saveAccessUrl(service, { id: 'cnt-platform' })
  assert.equal(service.accessUrl, '')
  assert.equal(calls[1][2].accessUrl, '')
})

test('application rows do not render any recent job link', () => {
  const template = readFileSync(new URL('../src/App.vue', import.meta.url), 'utf8').split('<template>')[1]
  assert.equal(template.includes('app-job-link'), false)
  assert.equal(template.includes('最近操作'), false)
})

test('unknown process status displays the diagnostic without weakening lifecycle guards', () => {
  const app = appState('rowBlockedReason, canRunServiceAction')
  const service = { id: 'worker', status: 'unknown', statusReason: '状态脚本超时，请检查应用目录和脚本。' }
  assert.equal(app.rowBlockedReason(service), service.statusReason)
  assert.equal(app.canRunServiceAction(service, 'stop'), false)
})

test('a persisted JAR restore retains its label after reload', async () => {
  const app = appState('authenticated, restoreJobs, jobs, actionLabel', {
    fetch: async () => new Response(JSON.stringify({
      jobs: [{ id: 'restore-1', status: 'succeeded', steps: ['verify-jar', 'stop', 'restore-jar', 'start'].map(action => ({ serviceId: 'worker', action })) }],
    }), { headers: { 'content-type': 'application/json' } }),
  })
  app.authenticated.value = true
  await app.restoreJobs()
  assert.equal(app.actionLabel(app.jobs.value[0].action), '恢复上一版 JAR')
})

test('frontend zip upload blocks route leave unless confirmed and resets on session clear', () => {
  let allow = false
  const prompts = []
  const app = appState('authenticated, canLeavePage, clearSession, frontendUploading, navigate, routePath', {
    window: windowDouble({
      confirm: message => { prompts.push(message); return allow },
      history: { pushState() {} },
    }),
  })
  app.frontendUploading.value = true
  assert.equal(app.navigate('/logs'), false)
  assert.equal(app.routePath.value, '/')
  assert.match(prompts[0], /前端 ZIP 发布或历史版本还原仍在进行/)

  allow = true
  assert.equal(app.navigate('/logs'), true)
  assert.equal(app.routePath.value, '/logs')

  app.frontendUploading.value = true
  app.clearSession()
  assert.equal(app.frontendUploading.value, false)
})
