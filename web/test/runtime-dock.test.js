import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'
import * as logWorkspace from '../src/logWorkspace.js'

function dockState({ jobs = [], storedHeight = null } = {}) {
  const source = readFileSync(new URL('../src/RuntimeDock.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const storage = new Map()
  if (storedHeight !== null) storage.set('jarops.runtimeDock.height', String(storedHeight))
  const listeners = {}
  const windowMock = {
    innerHeight: 1000,
    localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, String(value)) },
    addEventListener: (type, fn) => { (listeners[type] ??= new Set()).add(fn) },
    removeEventListener: (type, fn) => { listeners[type]?.delete(fn) },
    setInterval: () => 1,
    clearInterval() {},
  }
  const state = runInNewContext(`${setup}\n;({ heightPx, appTaskGroups, startResize })`, {
    ...domain,
    ...logWorkspace,
    computed,
    reactive,
    ref,
    watch() {},
    nextTick: callback => callback(),
    onMounted() {},
    onBeforeUnmount() {},
    window: windowMock,
    document: { documentElement: { style: { setProperty() {}, removeProperty() {} } } },
    defineProps: () => ({ groups: [{ name: '组', services: [{ id: 'a', name: '应用A' }, { id: 'b', name: '应用B' }] }], jobs, appIds: [], open: false, active: false }),
    defineEmits: () => () => {},
  })
  return { state, storage, emit(type, event) { for (const fn of [...(listeners[type] || [])]) fn(event) }, listenerCount: type => listeners[type]?.size || 0 }
}

test('dock height defaults to 32vh, restores saved height and persists drag adjustments', () => {
  const fresh = dockState()
  assert.equal(fresh.state.heightPx.value, 320)

  const saved = dockState({ storedHeight: 410 })
  assert.equal(saved.state.heightPx.value, 410)

  let prevented = false
  saved.state.startResize({ clientY: 700, preventDefault: () => { prevented = true } })
  assert.equal(prevented, true)
  saved.emit('pointermove', { clientY: 600 })
  assert.equal(saved.state.heightPx.value, 510)
  saved.emit('pointerup', {})
  assert.equal(saved.storage.get('jarops.runtimeDock.height'), '510')
  assert.equal(saved.listenerCount('pointermove'), 0)
})

test('dock height is clamped to keep the panel usable on smaller screens', () => {
  const saved = dockState({ storedHeight: 5000 })
  assert.equal(saved.state.heightPx.value, 880)
  saved.state.startResize({ clientY: 500, preventDefault() {} })
  saved.emit('pointermove', { clientY: 6000 })
  assert.equal(saved.state.heightPx.value, 230)
  saved.emit('pointercancel', {})
  assert.equal(saved.listenerCount('pointermove'), 0)
})

test('job steps aggregate per application with failed applications placed first', () => {
  const jobs = [{
    id: 'job-1',
    status: 'running',
    targetIds: ['a', 'b'],
    steps: [
      { serviceId: 'a', action: 'stop', status: 'succeeded', startedAt: '2026-12-24T08:00:00Z' },
      { serviceId: 'b', action: 'stop', status: 'succeeded', startedAt: '2026-12-24T08:00:00Z' },
      { serviceId: 'b', action: 'start', status: 'failed', error: '端口被占用', startedAt: '2026-12-24T08:00:03Z' },
      { serviceId: 'a', action: 'start', status: 'running', startedAt: '2026-12-24T08:00:05Z' },
    ],
  }]
  const { state } = dockState({ jobs })
  const groups = state.appTaskGroups.value
  assert.deepEqual(Array.from(groups, group => group.serviceId), ['b', 'a'])
  assert.equal(groups[0].name, '应用B')
  assert.equal(groups[0].state, 'failed')
  assert.equal(groups[0].stateText, '1 步失败')
  assert.equal(groups[1].name, '应用A')
  assert.equal(groups[1].state, 'running')
  assert.equal(groups[1].steps.length, 2)
})
