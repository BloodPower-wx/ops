import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, nextTick, reactive, ref, watch } from 'vue'
import * as domain from '../src/domain.js'

// Runs the real `<script setup>` block of a component without a browser, following the same
// approach as components.test.js. Styles and the template are not evaluated.
function componentState(file, bindings, { props, ...overrides } = {}) {
  const source = readFileSync(new URL(`../src/${file}`, import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  return runInNewContext(`${setup}\n;({ ${bindings} })`, {
    ...domain,
    computed,
    nextTick,
    reactive,
    ref,
    watch() {},
    Error,
    AbortController,
    URL,
    URLSearchParams,
    defineProps: () => ({ service: { id: 'worker', name: 'Worker', appDir: '/srv/worker' }, request: async () => ({}), ...props }),
    defineEmits: () => () => {},
    onMounted() {},
    onBeforeUnmount() {},
    onBeforeUnmount() {},
    requestAnimationFrame() {},
    document: { getElementById: () => null },
    navigator: {},
    window: { clearInterval() {}, setTimeout: callback => callback() },
    ...overrides,
  })
}

function rows(...values) {
  return values.map((value, index) => ({ id: index + 1, value }))
}

function values(rows_) {
  return rows_.map(row => row.value)
}

function launchSettings(overrides = {}) {
  return {
    java: '/opt/java/bin/java',
    jar: 'lib/app.jar',
    defaults: { jvmArgs: ['-Xms256m', '-Xmx256m'], appArgs: ['--spring.profiles.active=prod'] },
    args: {
      jvmArgs: ['-Xmx1024m', '-Dspring.cloud.bootstrap.location=/srv/custom'],
      appArgs: ['--spring.profiles.active=dev'],
    },
    customized: true,
    check: { url: 'http://127.0.0.1:8080/health', port: '8080', portEnabled: true },
    ...overrides,
  }
}

test('changing only the maximum heap keeps every other argument, its order, spaces and quotes', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, updateCommon, mode')
  panel.draft.value.jvmArgs = rows(
    '-Xms256m',
    '-Dspring.cloud.bootstrap.location=/srv/订单 系统/bootstrap.yml',
    '-Xmx512m',
    '-Dlabel="订单 系统"',
    '-Xss1m',
  )
  panel.draft.value.appArgs = rows(
    '--spring.config.additional-location=file:/etc/订单 系统/',
    '--spring.profiles.active=prod',
    '--server.port=8080',
  )
  const maximumHeap = panel.commonFields.find(field => field.name === '-Xmx')
  panel.updateCommon(maximumHeap, '1024m')

  assert.deepEqual(values(panel.draft.value.jvmArgs), [
    '-Xms256m',
    '-Dspring.cloud.bootstrap.location=/srv/订单 系统/bootstrap.yml',
    '-Xmx1024m',
    '-Dlabel="订单 系统"',
    '-Xss1m',
  ])
  // Untouched rows keep their identity, so an open inline editor cannot jump to another row.
  assert.deepEqual(panel.draft.value.jvmArgs.map(row => row.id), [1, 2, 3, 4, 5])
  assert.deepEqual(values(panel.draft.value.appArgs), [
    '--spring.config.additional-location=file:/etc/订单 系统/',
    '--spring.profiles.active=prod',
    '--server.port=8080',
  ])
  assert.deepEqual(panel.draft.value.appArgs.map(row => row.id), [1, 2, 3])
  assert.equal(panel.mode.value, 'custom')
})

test('common fields use the final duplicate and editing consolidates only that option', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, commonValue, updateCommon')
  panel.draft.value.jvmArgs = rows('-Xmx64m', '-Dlabel=orders', '-Xmx128m', '-Xss1m')
  const field = panel.commonFields.find(field => field.name === '-Xmx')
  assert.equal(panel.commonValue(field), '128m')
  panel.updateCommon(field, '256m')
  assert.deepEqual(values(panel.draft.value.jvmArgs), ['-Dlabel=orders', '-Xmx256m', '-Xss1m'])
  panel.updateCommon(field, '')
  assert.deepEqual(values(panel.draft.value.jvmArgs), ['-Dlabel=orders', '-Xss1m'])
})

test('launch drafts notify the page when edited and clear dirty state after saving', async () => {
  const emitted = []
  const panel = componentState('LaunchArgsPanel.vue', 'load, save, updateCommon, commonFields', {
    props: { request: async (_path, options) => options ? {} : launchSettings() },
    defineEmits: () => (...args) => emitted.push(args),
    onBeforeUnmount() {}, watch,
  })
  await panel.load()
  await nextTick()
  panel.updateCommon(panel.commonFields[1], '2048m')
  await nextTick()
  assert.ok(emitted.some(([event, dirty]) => event === 'dirty-change' && dirty === true))
  await panel.save()
  await panel.save()
  const savedIndex = emitted.findIndex(([event]) => event === 'saved')
  assert.ok(savedIndex > 0)
  assert.deepEqual(emitted[savedIndex - 1], ['dirty-change', false])
})

test('unsubmitted bulk arguments protect the draft and must be added before saving', async () => {
  const panel = componentState('LaunchArgsPanel.vue', 'bulk, load, hasChanges, save, error', {
    props: { request: async () => launchSettings() },
  })
  await panel.load()
  panel.bulk.value.jvmArgs = '-Dlabel=orders'
  assert.equal(panel.hasChanges.value, true)
  await panel.save()
  assert.match(panel.error.value, /批量/)
})

test('updating a common app argument leaves the heap arguments and every other argument intact', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, updateCommon')
  panel.draft.value.jvmArgs = rows('-Xmx512m', '-Dspring.cloud.bootstrap.location=/srv/订单 系统', '-Xms256m')
  panel.draft.value.appArgs = rows(
    '--spring.config.additional-location=/etc/订单 系统/',
    '--spring.profiles.active=prod',
    '--server.port=8080',
  )
  const profile = panel.commonFields.find(field => field.name === '--spring.profiles.active')
  panel.updateCommon(profile, 'staging')

  assert.deepEqual(values(panel.draft.value.jvmArgs), ['-Xmx512m', '-Dspring.cloud.bootstrap.location=/srv/订单 系统', '-Xms256m'])
  assert.deepEqual(values(panel.draft.value.appArgs), [
    '--spring.config.additional-location=/etc/订单 系统/',
    '--spring.profiles.active=staging',
    '--server.port=8080',
  ])
})

test('clearing one common field removes only that argument', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, updateCommon')
  panel.draft.value.jvmArgs = rows('-Xms256m', '-Dfile.encoding=GBK', '-Xmx512m')
  const encoding = panel.commonFields.find(field => field.name === '-Dfile.encoding')
  panel.updateCommon(encoding, '   ')

  assert.deepEqual(values(panel.draft.value.jvmArgs), ['-Xms256m', '-Xmx512m'])
  assert.deepEqual(panel.draft.value.jvmArgs.map(row => row.id), [1, 3])

  panel.draft.value.appArgs = rows('--spring.profiles.active=prod', '--server.port=8080')
  const profile = panel.commonFields.find(field => field.name === '--spring.profiles.active')
  panel.updateCommon(profile, '')
  assert.deepEqual(values(panel.draft.value.appArgs), ['--server.port=8080'])
})

test('an unset common field is added at the end without reordering existing arguments', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, updateCommon')
  panel.draft.value.appArgs = rows('--spring.profiles.active=prod')
  const port = panel.commonFields.find(field => field.name === '--server.port')
  panel.updateCommon(port, '9090')

  assert.deepEqual(values(panel.draft.value.appArgs), ['--spring.profiles.active=prod', '--server.port=9090'])
})

test('an unset common field shows its fallback text as visible text, not only as a placeholder', () => {
  const panel = componentState('LaunchArgsPanel.vue', 'draft, commonFields, commonValue')
  const source = readFileSync(new URL('../src/LaunchArgsPanel.vue', import.meta.url), 'utf8')
  const template = source.match(/<template>([\s\S]*)<\/template>/)[1]

  // The value stays in the input; the fallback is repeated in a visible <small> element.
  assert.match(template, /:value="commonValue\(field\)"/)
  assert.match(template, /<small v-if="!commonValue\(field\)"[^>]*>\{\{ field\.emptyText \}\}<\/small>/)

  panel.draft.value.jvmArgs = rows('-Xmx512m')
  const field = name => panel.commonFields.find(entry => entry.name === name)
  for (const name of ['-Xms', '-Xmx', '-Xss', '-Dfile.encoding']) {
    assert.equal(field(name).emptyText, '由 JVM 决定')
  }
  assert.equal(field('--spring.profiles.active').emptyText, '未设置')
  assert.equal(field('--server.port').emptyText, '由应用决定')

  // Already filled values are displayed unchanged.
  assert.equal(panel.commonValue(field('-Xmx')), '512m')
  assert.equal(panel.commonValue(field('-Xms')), '')
})

test('the follow and custom modes take their draft from different sources', async () => {
  const settings = launchSettings()
  const panel = componentState('LaunchArgsPanel.vue', 'settings, draft, mode, selectMode, load, customSnapshot', {
    props: { request: async () => settings },
  })
  await panel.load()
  assert.equal(panel.mode.value, 'custom')
  assert.deepEqual(values(panel.draft.value.jvmArgs), settings.args.jvmArgs)

  panel.selectMode('follow')
  assert.equal(panel.mode.value, 'follow')
  assert.deepEqual(values(panel.draft.value.jvmArgs), settings.defaults.jvmArgs)
  assert.deepEqual(values(panel.draft.value.appArgs), settings.defaults.appArgs)
  assert.ok(panel.customSnapshot.value, 'the panel draft is kept while following the server')

  panel.selectMode('custom')
  assert.equal(panel.mode.value, 'custom')
  assert.deepEqual(values(panel.draft.value.jvmArgs), settings.args.jvmArgs)
  assert.deepEqual(values(panel.draft.value.appArgs), settings.args.appArgs)
})

test('changing the parameter source is a change even when argument values match', async () => {
  const defaults = { jvmArgs: ['-Xmx256m'], appArgs: [] }
  const panel = componentState('LaunchArgsPanel.vue', 'load, selectMode, hasChanges', {
    props: { request: async () => launchSettings({ customized: true, defaults, args: defaults }) },
  })
  await panel.load()
  assert.equal(panel.hasChanges.value, false)
  panel.selectMode('follow')
  assert.equal(panel.hasChanges.value, true)
})

test('an application without panel overrides starts in follow mode with the script defaults', async () => {
  const settings = launchSettings({
    customized: false,
    args: { jvmArgs: ['-Xms256m', '-Xmx256m'], appArgs: ['--spring.profiles.active=prod'] },
  })
  const panel = componentState('LaunchArgsPanel.vue', 'draft, mode, selectMode, load', {
    props: { request: async () => settings },
  })
  await panel.load()
  assert.equal(panel.mode.value, 'follow')
  assert.deepEqual(values(panel.draft.value.jvmArgs), settings.defaults.jvmArgs)

  panel.selectMode('custom')
  assert.equal(panel.mode.value, 'custom')
  assert.deepEqual(values(panel.draft.value.jvmArgs), settings.args.jvmArgs)
})

test('saving sends DELETE while following the server and PUT for a panel draft', async () => {
  const calls = []
  const settings = launchSettings()
  const panel = componentState('LaunchArgsPanel.vue', 'load, save, selectMode', {
    props: {
      request: async (path, options = {}) => {
        if (!options.method) return settings
        calls.push([options.method, options.body ? JSON.parse(options.body) : null])
        return {}
      },
    },
  })
  await panel.load()
  assert.equal(calls.length, 0)
  await panel.save()
  await panel.save()
  assert.deepEqual(calls.map(call => call[0]), ['PUT'])

  panel.selectMode('follow')
  await panel.save()
  await panel.save()
  assert.deepEqual(calls.map(call => call[0]), ['PUT', 'DELETE'])
})

test('save releases the editor navigation lock before emitting success', async () => {
  const emitted = []
  const panel = componentState('LaunchArgsPanel.vue', 'load, save, updateCommon, commonFields', {
    props: { request: async (_path, options) => options ? {} : launchSettings() },
    defineEmits: () => (...args) => emitted.push(args),
    watch,
  })
  await panel.load()
  panel.updateCommon(panel.commonFields[1], '2048m')
  await nextTick()
  await panel.save()
  await panel.save()
  assert.deepEqual(emitted.filter(([event]) => event === 'saved' || event === 'saving-change'), [
    ['saving-change', true], ['saving-change', false], ['saved'],
  ])
})

test('changing an argument after the review requires a fresh confirmation', async () => {
  const panel = componentState('LaunchArgsPanel.vue', 'reviewing, draft, commonFields, updateCommon, load', {
    props: { request: async () => launchSettings() },
    watch,
  })
  await panel.load()
  await nextTick()
  panel.reviewing.value = true
  panel.updateCommon(panel.commonFields.find(field => field.name === '-Xmx'), '2048m')
  await nextTick()
  assert.equal(panel.reviewing.value, false)
})
