export const ALL_GROUPS = '__all__'
export const MAX_TRACKED_IDS = 8
export const MAX_BACKGROUND_TRACKS = 4

export function layoutCapacity(layout) {
  return ({ single: 1, dual: 2, grid: 4 })[layout] ?? 1
}

export function uniqueIds(values, limit = 100) {
  if (!Array.isArray(values)) return []
  return [...new Set(values.filter(value => typeof value === 'string' && value))].slice(0, limit)
}

export function logGroupSelection(search) {
  return new URLSearchParams(search).get('group') || ''
}

export function logTabSelection(search) {
  return uniqueIds(new URLSearchParams(search).getAll('tab'))
}

export function normalizeView(value, capacity = 1) {
  const visibleIds = uniqueIds(value?.visibleIds).slice(0, capacity)
  const active = value?.activeId
  return { visibleIds, activeId: visibleIds.includes(active) ? active : (visibleIds[0] || '') }
}

// Places an open tab into the visible panes. When full, replaces the focused slot
// so clicking a tab always brings its log on screen immediately.
export function placeInView(view, id, capacity = 1) {
  if (!id) return view
  if (!view.visibleIds.includes(id)) {
    if (view.visibleIds.length < capacity) view.visibleIds.push(id)
    else {
      const index = view.visibleIds.indexOf(view.activeId)
      view.visibleIds.splice(index >= 0 ? index : 0, 1, id)
    }
  }
  view.activeId = id
  return view
}

export function closeFromView(view, id, capacity = 1, candidates = []) {
  view.visibleIds = view.visibleIds.filter(visibleId => visibleId !== id)
  for (const candidate of candidates) {
    if (view.visibleIds.length >= capacity) break
    if (!view.visibleIds.includes(candidate)) view.visibleIds.push(candidate)
  }
  if (!view.visibleIds.includes(view.activeId)) view.activeId = view.visibleIds[0] || ''
  return view
}

export function fitView(view, capacity, candidates = []) {
  if (view.visibleIds.length > capacity) {
    const active = view.activeId
    view.visibleIds = view.visibleIds.slice(0, capacity)
    if (active && !view.visibleIds.includes(active)) view.visibleIds[capacity - 1] = active
  } else {
    for (const candidate of candidates) {
      if (view.visibleIds.length >= capacity) break
      if (candidate && !view.visibleIds.includes(candidate)) view.visibleIds.push(candidate)
    }
  }
  if (!view.visibleIds.includes(view.activeId)) view.activeId = view.visibleIds[0] || ''
  return view
}

export function chunkIds(ids, size = 4) {
  const chunks = []
  for (let index = 0; index < ids.length; index += size) chunks.push(ids.slice(index, index + size))
  return chunks
}

// Initial snapshots populate an empty pane. Reconnect snapshots append lines that follow
// the cached tail when they overlap, so switching projects never wipes what the user read.
export function mergeSnapshotLines(currentLines, snapshotLines, maxLines = 2000) {
  if (!currentLines.length) return { lines: snapshotLines.slice(-maxLines), stale: false }
  const limit = Math.min(currentLines.length, snapshotLines.length, 500)
  for (let size = limit; size >= 1; size--) {
    let match = true
    for (let offset = 0; offset < size; offset++) {
      if (currentLines[currentLines.length - size + offset] !== snapshotLines[offset]) { match = false; break }
    }
    if (match) return { lines: [...currentLines, ...snapshotLines.slice(size)].slice(-maxLines), stale: false }
  }
  return { lines: currentLines, stale: true }
}
