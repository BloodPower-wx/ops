import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'
import * as logWorkspace from '../src/logWorkspace.js'
import { logSelection } from '../src/domain.js'

// Runs the real `<script setup>` block of LogsPage.vue without a browser. The shared
// EventSource is replaced by an inert stub because these tests never open a stream.
function componentState(file, bindings, { props, ...overrides } = {}) {
  const source = readFileSync(new URL(`../src/${file}`, import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ ${bindings} })`, {
    ...domain,
    ...logWorkspace,
    computed,
    reactive,
    ref,
    nextTick: callback => callback(),
    watch() {},
    Error,
    AbortController,
    URL,
    URLSearchParams,
    EventSource: class {
      addEventListener() {}
      close() {}
    },
    defineProps: () => props,
    defineEmits: () => () => {},
    onMounted() {},
    onBeforeUnmount() {},
    requestAnimationFrame() {},
    window: { clearInterval() {}, setTimeout: callback => callback() },
    ...overrides,
  })
}

function logsPage(groups, { search = '', href = `http://127.0.0.1/logs${search}` } = {}) {
  const calls = []
  const props = reactive({ groups, request: async () => ({}) })
  const state = componentState('LogsPage.vue', 'ids, validIds, selected, openIds, openServices, pruneMissing, toggle, updateURL, pane, openApp, closeOpenTab, selectProject, setLayout, activeGroupId, streamTargetIds, trackIds, toggleTrack, applyDefaultRoute', {
    props,
    window: {
      location: { search, href, pathname: '/logs' },
      history: { replaceState: (_state, _title, url) => calls.push(url) },
      clearInterval() {},
      setTimeout: callback => callback(),
    },
  })
  return { page: state, props, calls }
}

const service = id => ({ id, name: id.toUpperCase() })

test('an initial connection failure does not claim previously received logs were lost', () => {
  let stream
  class FakeEventSource {
    constructor() { this.handlers = {}; stream = this }
    addEventListener(type, callback) { this.handlers[type] = callback }
    close() {}
  }
  const page = componentState('LogsPage.vue', 'connect, pane', {
    props: { groups: [{ name: '订单', services: [service('a')] }], request: async () => ({}) },
    EventSource: FakeEventSource,
    window: { location: { search: '?app=a' } },
  })
  page.connect()
  stream.handlers.error()
  assert.equal(page.pane('a').state, 'reconnecting')
  assert.equal(page.pane('a').gap, false)
  stream.handlers.open()
  stream.handlers.error()
  assert.equal(page.pane('a').gap, true)
})

test('the shared log address keeps application order, removes duplicates and caps the panes at four', () => {
  assert.deepEqual(logSelection('?app=b&app=a&app=b&app=c&app=d&app=e'), ['b', 'a', 'c', 'd'])
  assert.deepEqual(logSelection('?app=&app=worker&app='), ['worker'])
  assert.deepEqual(logSelection('?app=order%20api&app=order+api'), ['order api'])
  assert.deepEqual(logSelection(''), [])
})

test('validIds and selected keep only registered applications in address order', () => {
  const { page } = logsPage([{ name: '订单', services: [service('worker'), service('api')] }], {
    search: '?app=api&app=removed&app=worker',
  })
  assert.deepEqual([...page.ids.value], ['api', 'removed', 'worker'])
  assert.deepEqual([...page.validIds.value], ['api', 'worker'])
  assert.deepEqual(Array.from(page.selected.value, entry => entry.id), ['api', 'worker'])

  page.pruneMissing()
  assert.deepEqual([...page.ids.value], ['api', 'worker'])
  assert.deepEqual(Array.from(page.selected.value, entry => entry.id), ['api', 'worker'])
})

test('refresh and share addresses are rebuilt from the surviving selection in order', () => {
  const { page, calls } = logsPage([{ name: '订单', services: [service('worker'), service('api')] }], {
    search: '?app=api&app=removed&app=worker',
  })
  page.pruneMissing()
  page.updateURL()

  assert.equal(calls.length, 1)
  const shared = new URL(calls[0])
  assert.equal(shared.pathname, '/logs')
  assert.deepEqual(shared.searchParams.getAll('app'), ['api', 'worker'])
})

test('a stale application list does not erase the selection before it has loaded', () => {
  const { page, calls } = logsPage([], { search: '?app=worker&app=api' })
  page.pruneMissing()
  assert.deepEqual([...page.ids.value], ['worker', 'api'])
  page.updateURL()
  assert.deepEqual(calls, [])
})

test('an application list that arrives later prunes stale ids and keeps valid ones', () => {
  const { page, props } = logsPage([], { search: '?app=worker&app=removed' })
  page.pruneMissing()
  assert.deepEqual([...page.ids.value], ['worker', 'removed'])

  props.groups = [{ name: '订单', services: [service('worker')] }]
  assert.deepEqual([...page.validIds.value], ['worker'])
  page.pruneMissing()
  assert.deepEqual([...page.ids.value], ['worker'])
  assert.deepEqual(Array.from(page.selected.value, entry => entry.id), ['worker'])
})

test('open log tabs can exceed four while visible live panes stay within the layout capacity', () => {
  const services = ['a', 'b', 'c', 'd', 'e', 'f'].map(service)
  const { page } = logsPage([{ name: '订单', services }], { search: '?layout=grid&app=a&app=b&app=c&app=d' })

  page.openApp('e')
  assert.deepEqual([...page.openIds.value], ['a', 'b', 'c', 'd', 'e'])
  assert.equal(page.ids.value.length, 4)
  assert.ok(page.ids.value.includes('e'))

  page.openApp('f')
  assert.equal(page.openIds.value.length, 6)
  assert.equal(page.ids.value.length, 4)
  assert.ok(page.ids.value.includes('f'))

  page.setLayout('single')
  assert.deepEqual([...page.ids.value], ['f'])
  assert.equal(page.openIds.value.length, 6)
})

test('each pane keeps its own archive, pause, wrap, search and problem state', () => {
  const { page } = logsPage([{ name: '订单', services: [service('a'), service('b')] }], { search: '?app=a&app=b' })
  page.pane('a').problem = '日志文件不存在'
  page.pane('a').archive = '2026-11-01'
  page.pane('a').paused = true
  page.pane('a').wrap = true
  page.pane('a').filter = 'ERROR'

  assert.equal(page.pane('b').problem, '')
  assert.equal(page.pane('b').archive, '')
  assert.equal(page.pane('b').paused, false)
  assert.equal(page.pane('b').wrap, false)
  assert.equal(page.pane('b').filter, '')
  assert.equal(page.pane('a').problem, '日志文件不存在')
})

test('pausing one pane freezes its view while the other continues to receive lines', () => {
  let current
  class Source {
    constructor() { current = this; this.listeners = {} }
    addEventListener(name, callback) { this.listeners[name] = callback }
    close() {}
    emit(name, payload) { this.listeners[name]?.({ data: JSON.stringify(payload) }) }
  }
  const props = reactive({ groups: [{ name:'group', services:[service('a'), service('b')] }], request: async () => ({}) })
  const page = componentState('LogsPage.vue', 'pane, connect, pause, display', {
    props, EventSource:Source, nextTick: callback => callback(),
    window:{ location:{ search:'?app=a&app=b' }, history:{ replaceState() {} } },
  })
  page.connect()
  current.emit('snapshot', {serviceId:'a', lines:['a1']})
  current.emit('snapshot', {serviceId:'b', lines:['b1']})
  page.pause('a')
  current.emit('line', {serviceId:'a', line:'a2'})
  current.emit('line', {serviceId:'b', line:'b2'})
  assert.deepEqual([...page.display('a')], ['a1'])
  assert.deepEqual([...page.display('b')], ['b1', 'b2'])
  page.pause('a')
  assert.deepEqual([...page.display('a')], ['a1', 'a2'])
})

test('a successful archive selection clears a previous archive error', async () => {
  let fail = true
  const props = reactive({ groups:[{ name:'group', services:[service('a')] }], request:async () => { if (fail) throw new Error('archive missing'); return {lines:['restored'],truncated:false} } })
  const page = componentState('LogsPage.vue', 'pane, changeArchive, display', { props, window:{ location:{ search:'?app=a' } } })
  await page.changeArchive('a', '2026-11-01')
  assert.equal(page.pane('a').archiveError, 'archive missing')
  fail = false
  await page.changeArchive('a', '2026-11-02')
  assert.deepEqual([...page.display('a')], ['restored'])
  assert.equal(page.pane('a').archiveError, '')
})

test('an older archive list cannot overwrite the list for a changed log path', async () => {
  const pending = []
  const props = reactive({ groups:[{ name:'group', services:[service('a')] }], request:() => new Promise(resolve => pending.push(resolve)) })
  const page = componentState('LogsPage.vue', 'pane, loadDates', { props, window:{ location:{ search:'?app=a' } } })
  const older = page.loadDates('a')
  const newer = page.loadDates('a')
  pending[1]({dates:['2026-11-02']})
  await newer
  pending[0]({dates:['2026-11-01']})
  await older
  assert.deepEqual([...page.pane('a').dates], ['2026-11-02'])
})

test('archive preview and live file errors remain separate', async () => {
  const props = reactive({ groups:[{ name:'group', services:[service('a')] }], request:async () => ({lines:['archive'],truncated:false}) })
  const page = componentState('LogsPage.vue', 'pane, changeArchive, paneState', { props, window:{ location:{ search:'?app=a' } } })
  page.pane('a').problem = '日志文件不存在'
  await page.changeArchive('a', '2026-11-01')
  assert.equal(page.paneState('a'), '归档预览')
  assert.equal(page.pane('a').problem, '日志文件不存在')
  await page.changeArchive('a', '')
  assert.equal(page.paneState('a'), '读取异常')
})

test('an older archive response cannot overwrite a newer request for the same date', async () => {
  const pending = []
  const props = reactive({ groups:[{ name:'group', services:[service('a')] }], request:() => new Promise(resolve => pending.push(resolve)) })
  const page = componentState('LogsPage.vue', 'pane, changeArchive, display', { props, window:{ location:{ search:'?app=a' } } })
  const old = page.changeArchive('a', '2026-11-01')
  const other = page.changeArchive('a', '2026-11-02')
  const newer = page.changeArchive('a', '2026-11-01')
  pending[2]({lines:['newer'],truncated:false}); await newer
  pending[0]({lines:['older'],truncated:false}); await old
  pending[1]({lines:['other'],truncated:false}); await other
  assert.deepEqual([...page.display('a')], ['newer'])
})

test('saving a log path invalidates an in-flight archive response', async () => {
  let completeArchive
  const props = reactive({ groups:[{ name:'group', services:[service('a')] }], request:async path => {
    if (path.includes('/log-archives/')) return new Promise(resolve => { completeArchive = resolve })
    return {dates:[]}
  } })
  const page = componentState('LogsPage.vue', 'pane, changeArchive, saveSettings', {
    props,
    window:{ location:{ search:'?app=a' } },
  })
  const old = page.changeArchive('a', '2026-11-01')
  await page.saveSettings(service('a'))
  completeArchive({lines:['old path'],truncated:true}); await old
  assert.equal(page.pane('a').archive, '')
  assert.deepEqual([...page.pane('a').archiveLines], [])
  assert.equal(page.pane('a').truncated, false)
})

test('live log retention evicts oldest lines and reconnect snapshots extend cache instead of wiping it', () => {
  let stream
  class Source {
    constructor() { stream = this; this.listeners = {} }
    addEventListener(name, callback) { this.listeners[name] = callback }
    close() {}
    emit(name, payload) { this.listeners[name]?.({ data: JSON.stringify(payload) }) }
  }
  const page = componentState('LogsPage.vue', 'pane, connect', {
    props: { groups: [{ name: 'group', services: [service('a')] }], request: async () => ({}) },
    EventSource: Source, nextTick: callback => callback(),
    window: { location: { search: '?app=a' } },
  })
  page.connect()
  stream.emit('snapshot', { serviceId: 'a', lines: Array.from({ length: 2000 }, (_, i) => String(i)) })
  stream.emit('line', { serviceId: 'a', line: 'new' })
  assert.equal(page.pane('a').lines.length, 2000)
  assert.equal(page.pane('a').lines[0], '1')

  const tail = [...page.pane('a').lines.slice(-5), 'fresh-1', 'fresh-2']
  stream.emit('snapshot', { serviceId: 'a', lines: tail })
  stream.emit('line', { serviceId: 'a', line: 'after' })
  assert.equal(page.pane('a').lines.length, 2000)
  assert.equal(page.pane('a').lines.at(-1), 'after')
  assert.ok(page.pane('a').lines.includes('fresh-2'))

  const before = [...page.pane('a').lines]
  stream.emit('snapshot', { serviceId: 'a', lines: ['unrelated-snapshot'] })
  assert.deepEqual([...page.pane('a').lines], before)
  assert.equal(page.pane('a').gap, true)
})

test('switching projects keeps global open tabs while each project remembers its panes', () => {
  const groups = [
    { id: 'g1', name: '项目一', services: [service('a'), service('b')] },
    { id: 'g2', name: '项目二', services: [service('c'), service('d')] },
  ]
  const { page } = logsPage(groups, { search: '?group=g1&layout=dual&app=a&app=b&tab=a&tab=b' })
  page.pane('a').filter = 'ERROR'
  assert.deepEqual([...page.ids.value], ['a', 'b'])

  page.selectProject('g2')
  assert.equal(page.activeGroupId.value, 'g2')
  assert.deepEqual([...page.ids.value], ['c', 'd'])
  assert.deepEqual([...page.openIds.value], ['a', 'b', 'c', 'd'])

  page.selectProject('g1')
  assert.equal(page.activeGroupId.value, 'g1')
  assert.deepEqual([...page.ids.value], ['a', 'b'])
  assert.equal(page.pane('a').filter, 'ERROR')
})

test('background tracking adds up to four tracked apps beyond the four visible panes', () => {
  const services = Array.from({ length: 12 }, (_, index) => service('app-' + index))
  const { page } = logsPage([{ name: '订单', services }], { search: '?layout=grid' })
  for (const item of services) page.openApp(item.id)
  assert.equal(page.ids.value.length, 4)
  assert.equal(page.streamTargetIds.value.length, 4)
  for (const item of services.slice(4, 9)) page.toggleTrack(item.id)
  assert.equal(page.trackIds.value.length, 4)
  assert.equal(page.streamTargetIds.value.length, 8)
})

test('a saved project that was deleted falls back to a registered project', () => {
  const groups = [{ id: 'g1', name: '项目一', services: [service('a')] }]
  const props = reactive({ groups, request: async () => ({}) })
  const storage = { getItem: () => JSON.stringify({ groupId: 'removed', sessions: {} }) }
  const page = componentState('LogsPage.vue', 'activeGroupId', {
    props,
    window: { location: { search: '', href: 'http://127.0.0.1/logs', pathname: '/logs' }, history: { replaceState() {} }, sessionStorage: storage },
  })
  assert.equal(page.activeGroupId.value, 'g1')
})

test('returning to a bare log address resets a stale project and rewrites the address', () => {
  const groups = [
    { id: 'g1', name: '项目一', services: [service('a')] },
    { id: 'g2', name: '项目二', services: [service('b')] },
  ]
  const { page, calls } = logsPage(groups, { search: '?group=g2&app=b' })
  assert.equal(page.activeGroupId.value, 'g2')

  page.applyDefaultRoute()
  assert.equal(page.activeGroupId.value, 'g1')
  assert.deepEqual([...page.ids.value], ['a'])
  assert.ok(page.openIds.value.includes('a'))
  page.updateURL()
  assert.equal(new URL(calls.at(-1)).searchParams.get('group'), 'g1')
})

test('a new stream initial failure is not treated as a reconnect just because another stream was live before', () => {
  const streams = []
  class Source {
    constructor(url) { this.url = url; this.listeners = {}; this.closed = false; streams.push(this) }
    addEventListener(name, callback) { this.listeners[name] = callback }
    emit(name, payload = {}) { this.listeners[name]?.({ data: JSON.stringify(payload) }) }
    close() { this.closed = true }
  }
  const page = componentState('LogsPage.vue', 'connect, pane', {
    props: { groups: [{ name: 'g', services: [service('a')] }], request: async () => ({}) },
    EventSource: Source, nextTick: callback => callback(),
    window: { location: { search: '?layout=single&app=a' } },
  })
  page.connect()
  streams[0].emit('open')
  streams[0].emit('snapshot', { serviceId: 'a', lines: ['line-1'] })
  page.connect()
  streams[1].emit('error')
  assert.equal(page.pane('a').state, 'reconnecting')
  assert.equal(page.pane('a').gap, false)
})

test('closing a visible tab does not backfill the slot with tabs from another project', () => {
  const groups = [
    { id: 'g1', name: '项目一', services: [service('a'), service('b')] },
    { id: 'g2', name: '项目二', services: [service('c')] },
  ]
  const { page } = logsPage(groups, { search: '?group=g1&layout=dual&app=a&app=b' })
  page.selectProject('g2')
  page.openApp('c')
  page.selectProject('g1')
  assert.deepEqual(Array.from(page.ids.value), ['a', 'b'])

  page.closeOpenTab('a')
  assert.deepEqual(Array.from(page.ids.value), ['b'])
  page.closeOpenTab('b')
  assert.deepEqual(Array.from(page.ids.value), [])
  assert.ok(page.openIds.value.includes('c'))
})

test('reloading one pane log does not wipe another pane cached history in the same stream', () => {
  const streams = []
  class Source {
    constructor(url) { this.url = url; this.listeners = {}; streams.push(this) }
    addEventListener(name, callback) { this.listeners[name] = callback }
    emit(name, payload) { this.listeners[name]?.({ data: JSON.stringify(payload) }) }
    close() {}
  }
  const page = componentState('LogsPage.vue', 'connect, pane, reloadLog', {
    props: { groups: [{ name: 'g', services: [service('a'), service('b')] }], request: async () => ({}) },
    EventSource: Source, nextTick: callback => callback(),
    window: { location: { search: '?layout=dual&app=a&app=b' } },
  })
  page.connect()
  streams[0].emit('snapshot', { serviceId: 'a', lines: ['a1'] })
  streams[0].emit('snapshot', { serviceId: 'b', lines: ['b1', 'b2'] })
  streams[0].emit('line', { serviceId: 'b', line: 'b3' })
  assert.equal(page.pane('a').state, 'live')

  page.reloadLog('a')
  assert.equal(streams.length, 2)
  streams[1].emit('snapshot', { serviceId: 'a', lines: ['a-fresh-1', 'a-fresh-2'] })
  streams[1].emit('snapshot', { serviceId: 'b', lines: ['b2', 'b3', 'b4'] })
  assert.deepEqual(Array.from(page.pane('a').lines), ['a-fresh-1', 'a-fresh-2'])
  assert.deepEqual(Array.from(page.pane('b').lines), ['b1', 'b2', 'b3', 'b4'])
})

test('auto-wrap toggle sits before pause and is removed from the more menu', () => {
  const page = readFileSync(new URL('../src/LogsPage.vue', import.meta.url), 'utf8')
  const tools = page.match(/<div class="logs-pane-head-tools">([\s\S]*?)<\/div>/)[1]
  const wrap = tools.match(/<Button[^>]*@click="pane\(service\.id\)\.wrap = !pane\(service\.id\)\.wrap"[^>]*>自动换行<\/Button>/)
  assert.ok(wrap, 'auto-wrap toggle should be a toolbar button')
  assert.match(wrap[0], /:aria-pressed="pane\(service\.id\)\.wrap"/)
  assert.match(wrap[0], /:class="{ 'is-active': pane\(service\.id\)\.wrap }"/)
  assert.ok(tools.indexOf('>自动换行</Button>') < tools.indexOf("{{ pane(service.id).paused ? '继续' : '暂停' }}"), 'auto-wrap should precede pause')
  assert.doesNotMatch(page, /logs-more-check/)
  assert.doesNotMatch(page, /type="checkbox"\s*\/>自动换行/)
})

test('ERROR/WARN filtering cycles through warn, error-only and all while keeping stack traces', () => {
  const lines = [
    '2026-12-28 16:53:10.699 ERROR 35344 --- [scheduling-1] com.app.Job : 流程扫描归属任务执行失败',
    'org.mybatis.spring.MyBatisSystemException: nested exception is org.apache.ibatis.exceptions.PersistenceException',
    '### Cause: java.sql.SQLException',
    '\tat com.app.ErrorTranslator.translate(ERROR.java:92) ~[classes!/:1.0]',
    '2026-12-28 16:53:25.041 WARN 35344 --- [Thread-81] c.n.h.HttpClient : Start destroying common HttpClient',
    '2026-12-28 16:53:26.000 INFO 35344 --- [main] c.app.App : Started App',
  ]
  const props = reactive({ groups: [{ name: 'g', services: [service('a')] }], request: async () => ({}) })
  const page = componentState('LogsPage.vue', 'pane, display, displayCount, cycleLevelOnly, levelOnlyLabel, levelOnlyTitle', {
    props,
    window: { location: { search: '?app=a' } },
  })
  page.pane('a').lines = lines
  assert.equal(page.levelOnlyLabel('a'), 'ERROR/WARN')
  assert.equal(page.displayCount('a'), '6 行')

  page.cycleLevelOnly('a')
  assert.equal(page.pane('a').levelOnly, 'warn')
  assert.deepEqual([...page.display('a')], lines.slice(0, 5))
  assert.equal(page.displayCount('a'), '2 处异常 · 5 行')
  assert.match(page.levelOnlyTitle('a'), /完整堆栈/)

  page.cycleLevelOnly('a')
  assert.equal(page.pane('a').levelOnly, 'error')
  assert.equal(page.levelOnlyLabel('a'), '仅 ERROR')
  assert.deepEqual([...page.display('a')], lines.slice(0, 4))
  assert.equal(page.displayCount('a'), '1 处异常 · 4 行')
  page.pane('a').filter = 'at com.app'
  assert.deepEqual([...page.display('a')], [lines[3]])

  page.pane('a').filter = ''
  page.cycleLevelOnly('a')
  assert.equal(page.pane('a').levelOnly, '')
  assert.deepEqual([...page.display('a')], lines)
})

test('the level filter button cycles modes and reports anomaly count in the pane header', () => {
  const page = readFileSync(new URL('../src/LogsPage.vue', import.meta.url), 'utf8')
  const tools = page.match(/<div class="logs-pane-head-tools">([\s\S]*?)<\/div>/)[1]
  const button = tools.match(/<Button[^>]*@click="cycleLevelOnly\(service\.id\)"[^>]*>\{\{ levelOnlyLabel\(service\.id\) \}\}<\/Button>/)
  assert.ok(button, 'level filter button should cycle modes')
  assert.match(button[0], /:aria-pressed="!!pane\(service\.id\)\.levelOnly"/)
  assert.match(button[0], /:title="levelOnlyTitle\(service\.id\)"/)
  assert.match(page, /\{\{ displayCount\(service\.id\) \}\}/)
})
