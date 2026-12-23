import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, ref } from 'vue'

test('monitor settings save a TCP address and interval, and pausing only changes the enabled flag', async () => {
  const source = readFileSync(new URL('../src/TCPMonitorsPage.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const calls = []
  const state = runInNewContext(`${setup}\n;({ openForm, draft, save, setEnabled })`, {
    ref, computed, AbortController,
    defineProps: () => ({ request: async (path, options) => {
      calls.push([path, options?.method, options?.body && JSON.parse(options.body)])
      return { monitors: [] }
    } }),
    onMounted() {}, onBeforeUnmount() {},
  })
  state.openForm()
  assert.equal(state.draft.value.intervalSeconds, 60)
  state.draft.value.name = 'Redis'
  state.draft.value.address = 'redis.internal:6379'
  state.draft.value.intervalSeconds = 120
  await state.save()
  await state.setEnabled({ id: '1', enabled: true })
  assert.deepEqual(calls.filter(([, method]) => method), [
    ['/api/tcp-monitors', 'POST', { name: 'Redis', address: 'redis.internal:6379', intervalSeconds: 120 }],
    ['/api/tcp-monitors/1', 'PATCH', { enabled: false }],
  ])
})
