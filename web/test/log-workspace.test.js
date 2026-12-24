import assert from 'node:assert/strict'
import test from 'node:test'
import {
  MAX_BACKGROUND_TRACKS, chunkIds, closeFromView, fitView, layoutCapacity, logGroupSelection, logTabSelection,
  mergeSnapshotLines, normalizeView, placeInView, uniqueIds,
} from '../src/logWorkspace.js'

test('layout capacities map single, dual and 2x2 modes to 1, 2 and 4 live panes', () => {
  assert.equal(layoutCapacity('single'), 1)
  assert.equal(layoutCapacity('dual'), 2)
  assert.equal(layoutCapacity('grid'), 4)
})

test('placing many open tabs never blocks apps and rotates the focused visible pane when full', () => {
  const view = normalizeView({ visibleIds: ['a', 'b'], activeId: 'b' }, 2)
  placeInView(view, 'c', 2)
  placeInView(view, 'd', 2)

  assert.deepEqual(view.visibleIds.length, 2)
  assert.ok(view.visibleIds.includes('d'))
  assert.equal(view.activeId, 'd')
})

test('closing a visible tab promotes from global open list and keeps active state valid', () => {
  const view = { visibleIds: ['a', 'b'], activeId: 'a' }
  closeFromView(view, 'a', 2, ['b', 'c', 'd'])
  assert.deepEqual(view.visibleIds, ['b', 'c'])
  assert.equal(view.activeId, 'b')
})

test('fitting layout fills spare panes from candidates without losing project memory', () => {
  const view = { visibleIds: ['a'], activeId: 'a' }
  fitView(view, 4, ['a', 'b', 'c', 'd'])
  assert.deepEqual(view.visibleIds, ['a', 'b', 'c', 'd'])

  fitView(view, 1, ['a', 'b', 'c', 'd'])
  assert.equal(view.visibleIds.length, 1)
})

test('normalizeView drops invalid active ids safely and limits open arrays to unique non-empty strings', () => {
  const view = normalizeView({ visibleIds: ['b'], activeId: 'removed' }, 2)
  assert.equal(view.activeId, 'b')
  assert.deepEqual(uniqueIds(['a', '', null, 'a', 'b']), ['a', 'b'])
})

test('log URLs separate current project, visible apps and all open tabs', () => {
  const search = '?group=orders&app=a&app=b&tab=a&tab=b&tab=c&tab=c'
  assert.equal(logGroupSelection(search), 'orders')
  assert.deepEqual(logTabSelection(search), ['a', 'b', 'c'])
})

test('stream budgets allow 4 visible plus 4 background tracked apps within chunked streams', () => {
  assert.equal(MAX_BACKGROUND_TRACKS, 4)
  const chunks = chunkIds(['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'], 4)
  assert.deepEqual(chunks, [['a', 'b', 'c', 'd'], ['e', 'f', 'g', 'h']])
  assert.ok(chunks.every(chunk => chunk.length <= 4))
})

test('snapshot merge appends only non-overlapping tail lines and flags unrelated snapshots', () => {
  const initial = mergeSnapshotLines([], ['one', 'two'])
  assert.deepEqual(initial, { lines: ['one', 'two'], stale: false })

  const overlap = mergeSnapshotLines(['one', 'two', 'three'], ['two', 'three', 'four', 'five'])
  assert.deepEqual(overlap, { lines: ['one', 'two', 'three', 'four', 'five'], stale: false })

  const unrelated = mergeSnapshotLines(['one', 'two'], ['other'])
  assert.deepEqual(unrelated, { lines: ['one', 'two'], stale: true })
})
