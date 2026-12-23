import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, reactive, ref } from 'vue'
import * as domain from '../src/domain.js'
import { flattenTree } from '../src/fileTree.js'

function filesPage(request, service = { id: 'worker' }) {
  const source = readFileSync(new URL('../src/FilesPage.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ open, restore, currentPath, draft, busy, refreshJarVersion, jarVersion, jarVersionError })`, {
    ...domain, flattenTree, computed, reactive, ref, watch() {},
    AbortController,
    defineProps: () => ({ service, request }), defineEmits: () => () => {},
    onMounted() {}, onBeforeUnmount() {}, window: { confirm: () => true },
  })
}

test('opening another file cannot race an unfinished file read', async () => {
  const pending = []
  const page = filesPage(path => new Promise(resolve => pending.push({path, resolve})))
  const first = page.open('config/a.yml')
  const second = page.open('config/b.yml')
  const count = pending.length
  for (const request of pending) request.resolve({preview:true, content:'a: 1\n'})
  await Promise.all([first, second])
  assert.equal(count, 1)
  assert.equal(page.currentPath.value, 'config/a.yml')
})

test('JAR versions keep the latest disk and launch data after overlapping refreshes', async () => {
  const pending = []
  const page = filesPage((path, options) => new Promise(resolve => pending.push({ path, options, resolve })), {
    id: 'worker', managementMode: 'builtin',
  })
  const first = page.refreshJarVersion()
  const second = page.refreshJarVersion()
  const newer = { disk: { path: 'lib/app.jar', sha256: 'new' }, lastLaunch: { sha256: 'old' }, activation: 'pending' }
  assert.equal(pending[0].path, '/api/services/worker/jar')
  assert.equal(pending[0].options.signal.aborted, true)
  pending[1].resolve(newer)
  await second
  pending[0].resolve({ disk: { sha256: 'old' }, activation: 'current' })
  await first
  assert.deepEqual(page.jarVersion.value, newer)
  assert.equal(page.jarVersionError.value, '')
})

test('loading a previous version blocks opening another file until the draft is ready', async () => {
  let resolvePrevious
  const page = filesPage(path => path.includes('/previous?') ? new Promise(resolve => {resolvePrevious = resolve}) : Promise.resolve({preview:true, content:'a: 1\n'}))
  await page.open('config/a.yml')
  const restoring = page.restore()
  await page.open('config/b.yml')
  resolvePrevious({content:'old: 1\n'})
  await restoring
  assert.equal(page.currentPath.value, 'config/a.yml')
  assert.equal(page.draft.value, 'old: 1\n')
})
