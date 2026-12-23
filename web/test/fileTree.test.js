import test from 'node:test'
import assert from 'node:assert/strict'
import { flattenTree } from '../src/fileTree.js'

function entry(name, extra = {}) {
  return { name, directory: false, size: 0, modified: '', available: true, ...extra }
}

function sample() {
  return {
    folders: {
      '': [
        entry('config', { directory: true }),
        entry('lib', { directory: true }),
        entry('app.jar', { size: 2048 }),
        entry('.env', { size: 12, available: false }),
      ],
      config: [
        entry('application.yml', { size: 96 }),
        entry('nested', { directory: true }),
      ],
      'config/nested': [entry('deep.yml', { size: 8 })],
      lib: [],
    },
    expanded: { '': true, config: true },
  }
}

test('flattenTree lists the root entries at depth zero in API order', () => {
  const { folders } = sample()
  const rows = flattenTree(folders, { '': true })
  assert.deepEqual(rows.map(row => row.path), ['config', 'lib', 'app.jar', '.env'])
  assert.deepEqual(rows.map(row => row.depth), [0, 0, 0, 0])
  assert.deepEqual(rows.map(row => row.directory), [true, true, false, false])
  assert.equal(rows[2].size, 2048)
})

test('flattenTree indents children of an expanded directory directly below it', () => {
  const { folders, expanded } = sample()
  const rows = flattenTree(folders, expanded)
  assert.deepEqual(rows.map(row => [row.path, row.depth, row.directory]), [
    ['config', 0, true],
    ['config/application.yml', 1, false],
    ['config/nested', 1, true],
    ['lib', 0, true],
    ['app.jar', 0, false],
    ['.env', 0, false],
  ])
})

test('flattenTree nests grandchildren under their parent depth', () => {
  const { folders, expanded } = sample()
  const rows = flattenTree(folders, { ...expanded, 'config/nested': true })
  assert.deepEqual(rows.map(row => [row.path, row.depth]), [
    ['config', 0],
    ['config/application.yml', 1],
    ['config/nested', 1],
    ['config/nested/deep.yml', 2],
    ['lib', 0],
    ['app.jar', 0],
    ['.env', 0],
  ])
})

test('flattenTree hides every descendant of a collapsed directory', () => {
  const { folders, expanded } = sample()
  const collapsed = flattenTree(folders, { ...expanded, config: false, 'config/nested': true })
  const paths = collapsed.map(row => row.path)
  assert.deepEqual(paths, ['config', 'lib', 'app.jar', '.env'])
  for (const hidden of ['config/application.yml', 'config/nested', 'config/nested/deep.yml']) {
    assert.equal(paths.includes(hidden), false, `${hidden} must stay hidden`)
  }
})

test('flattenTree keeps unavailable entries with their name but marks them unavailable', () => {
  const { folders, expanded } = sample()
  const rows = flattenTree(folders, expanded)
  const env = rows.find(row => row.path === '.env')
  assert.ok(env)
  assert.equal(env.name, '.env')
  assert.equal(env.available, false)
  assert.equal(env.depth, 0)
  assert.equal(rows.filter(row => row.available === false).length, 1)
})

test('flattenTree joins paths without a leading slash', () => {
  const { folders, expanded } = sample()
  const rows = flattenTree(folders, { ...expanded, 'config/nested': true })
  for (const row of rows) {
    assert.equal(row.path.startsWith('/'), false, `${row.path} must not start with a slash`)
    assert.equal(row.path.includes('//'), false, `${row.path} must not contain an empty segment`)
  }
  assert.equal(rows.find(row => row.name === 'application.yml').path, 'config/application.yml')
  assert.equal(rows.find(row => row.name === 'deep.yml').path, 'config/nested/deep.yml')
})

test('flattenTree only renders cached listings and tolerates a missing root listing', () => {
  const folders = { '': [entry('config', { directory: true })], config: [entry('application.yml')] }
  assert.deepEqual(flattenTree(folders, { '': true }).map(row => row.path), ['config'])
  assert.deepEqual(flattenTree({}, { '': true }), [])
  assert.deepEqual(flattenTree(undefined, undefined), [])
})
