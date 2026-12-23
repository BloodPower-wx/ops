import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'
import { logSelection } from '../src/domain.js'

// Runs the real `<script setup>` block of LogsPage.vue without a browser. The shared
// EventSource is replaced by an inert stub because these tests never open a stream.
function componentState(file, bindings, { props, ...overrides } = {}) {
  const source = readFileSync(new URL(`../src/${file}`, import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ ${bindings} })`, {
    ...domain,
    computed,
    reactive,
    ref,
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
  const state = componentState('LogsPage.vue', 'ids, validIds, selected, pruneMissing, toggle, updateURL, pane', {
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
  assert.deepEqual(page.ids.value, ['api', 'removed', 'worker'])
  assert.deepEqual(page.validIds.value, ['api', 'worker'])
  assert.deepEqual(page.selected.value.map(entry => entry.id), ['api', 'worker'])

  page.pruneMissing()
  assert.deepEqual(page.ids.value, ['api', 'worker'])
  assert.deepEqual(page.selected.value.map(entry => entry.id), ['api', 'worker'])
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
  assert.deepEqual(page.ids.value, ['worker', 'api'])
  page.updateURL()
  assert.deepEqual(calls, [])
})

test('an application list that arrives later prunes stale ids and keeps valid ones', () => {
  const { page, props } = logsPage([], { search: '?app=worker&app=removed' })
  page.pruneMissing()
  assert.deepEqual(page.ids.value, ['worker', 'removed'])

  props.groups = [{ name: '订单', services: [service('worker')] }]
  assert.deepEqual(page.validIds.value, ['worker'])
  page.pruneMissing()
  assert.deepEqual(page.ids.value, ['worker'])
  assert.deepEqual(page.selected.value.map(entry => entry.id), ['worker'])
})

test('a stale id cannot occupy one of the four pane slots', () => {
  const services = ['a', 'b', 'c', 'd', 'e'].map(service)
  const { page } = logsPage([{ name: '订单', services }], { search: '?app=a&app=b&app=c&app=removed' })
  page.pruneMissing()
  assert.deepEqual([...page.ids.value], ['a', 'b', 'c'])

  page.toggle('d')
  assert.deepEqual([...page.ids.value], ['a', 'b', 'c', 'd'])
  page.toggle('e')
  assert.deepEqual([...page.ids.value], ['a', 'b', 'c', 'd'])
  page.toggle('a')
  assert.deepEqual([...page.ids.value], ['b', 'c', 'd'])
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

test('live log retention evicts oldest lines at the size limit and resets on snapshot', () => {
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
  stream.emit('snapshot', { serviceId: 'a', lines: ['fresh'] })
  stream.emit('line', { serviceId: 'a', line: 'after' })
  assert.deepEqual([...page.pane('a').lines], ['fresh', 'after'])
  assert.equal(page.pane('a').lineBytes, ('fresh'.length + 'after'.length) * 2)
})
