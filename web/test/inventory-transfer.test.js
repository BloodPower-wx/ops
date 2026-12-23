import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { computed, ref } from 'vue'

function transfer(request, groups = []) {
  const source = readFileSync(new URL('../src/InventoryTransfer.vue', import.meta.url), 'utf8')
  const setup = source.match(/<script setup>([\s\S]*?)<\/script>/)[1].replace(/^import .*$/gm, '')
  const emitted = []
  const state = runInNewContext(setup + '\n;({ readFile, confirmImport, preview, error, documentData, openExport, previewExport, exportData, selectedGroupIds, setGroupSelected, exportOpen, skipConflicts })', {
    computed, ref, URLSearchParams, defineProps: () => ({ request, groups }), defineEmits: () => (...args) => emitted.push(args),
  })
  return { ...state, emitted }
}
const documentData = { format: 'jar-ops-inventory', version: 1, groups: [{ id: 'g', name: 'Group', services: [] }] }
const file = data => ({ target: { files: [{ size: 100, name: 'apps.json', text: async () => JSON.stringify(data) }] } })

test('import requires a successful server preview and submits the reviewed document', async () => {
  const calls = []
  const page = transfer(async (path, options) => { calls.push([path, JSON.parse(options.body)]); return { addedGroups: 1, addedServices: 0 } })
  await page.confirmImport()
  assert.equal(calls.length, 0)
  const selection = file(documentData)
  await page.readFile(selection)
  assert.equal(selection.target.value, '')
  assert.equal(page.preview.value.addedGroups, 1)
  await page.confirmImport()
  assert.equal(calls[1][0], '/api/inventory/import')
  assert.deepEqual(calls[0][1], calls[1][1])
  assert.equal(page.emitted[0][0], 'imported')
})

test('a rejected new file clears a previously approved preview', async () => {
  const page = transfer(async () => ({ addedGroups: 1 }))
  await page.readFile(file(documentData))
  await page.readFile({ target: { files: [{ size: 20, name: 'broken.json', text: async () => '{broken' }] } })
  assert.equal(page.preview.value, null)
  assert.equal(page.documentData.value, null)
  assert.ok(page.error.value)
})


test('export opens group selection and only previews the chosen groups', async () => {
  const calls = []
  const page = transfer(async path => { calls.push(path); return documentData }, [{id:'g',name:'Group'}, {id:'other',name:'Other'}])
  page.openExport()
  assert.equal(page.exportOpen.value, true)
  assert.equal(calls.length, 0)
  page.setGroupSelected('other', false)
  await page.previewExport()
  assert.equal(calls[0], '/api/inventory/export?group=g')
  assert.equal(page.exportData.value.groups.length, 1)
  page.setGroupSelected('other', true)
  assert.equal(page.exportData.value, null)
})

test('conflicting imports require choosing to skip conflicts', async () => {
  const calls = []
  const page = transfer(async path => { calls.push(path); return { addedGroups: 0, addedServices: 1, conflicts: [{kind:'service',id:'existing',reason:'配置不同'}] } })
  await page.readFile(file(documentData))
  await page.confirmImport()
  assert.equal(calls.length, 1)
  page.skipConflicts.value = true
  await page.confirmImport()
  assert.equal(calls[1], '/api/inventory/import?onConflict=skip')
})
