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

// Matches the event-header format recognized by internal/ops/logparse.go, so live
// log filtering and historical anomaly search agree on what counts as a log event.
const LOG_TIMESTAMP_HEAD = /^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+(.*)$/
const LOG_LEVEL_HEAD = /^(?:(?:\d+|\[[^\]]*\])\s+)*(TRACE|DEBUG|INFO|WARN|ERROR|FATAL)\b/
const LOG_LEVEL_WORD = /\b(FATAL|ERROR|WARN|DEBUG|TRACE)\b/
const LOG_LEVELS = new Set(['TRACE', 'DEBUG', 'INFO', 'WARN', 'ERROR', 'FATAL'])
const WARN_LEVELS = new Set(['WARN', 'ERROR', 'FATAL'])
const ERROR_LEVELS = new Set(['ERROR', 'FATAL'])

export function parseLogHeader(line) {
  if (line.startsWith('{')) {
    try {
      const entry = JSON.parse(line)
      const raw = entry?.level ?? entry?.['log.level']
      const level = typeof raw === 'string' ? raw.toUpperCase() : ''
      return LOG_LEVELS.has(level) ? level : ''
    } catch {
      return ''
    }
  }
  const match = LOG_TIMESTAMP_HEAD.exec(line)
  if (!match) return ''
  const levelMatch = LOG_LEVEL_HEAD.exec(match[1])
  return levelMatch ? levelMatch[1] : ''
}

export function isLogContinuation(line) {
  return !parseLogHeader(line)
}

export function matchesLogLevel(level, mode) {
  if (mode === 'error') return ERROR_LEVELS.has(level)
  if (mode === 'warn' || mode === true) return WARN_LEVELS.has(level)
  return false
}

// Groups log lines into events so filtering by level keeps stack traces and
// "Caused by" continuations attached to the header that produced them.
export function groupLogEvents(lines) {
  const events = []
  let ambiguous = null
  for (const line of lines) {
    const level = parseLogHeader(line)
    if (level) {
      events.push({ level, lines: [line] })
      ambiguous = null
    } else if (events.length) {
      events[events.length - 1].lines.push(line)
      ambiguous = null
    } else if (ambiguous) {
      ambiguous.lines.push(line)
    } else {
      const word = LOG_LEVEL_WORD.exec(line)?.[1] ?? 'UNKNOWN'
      ambiguous = { level: word, lines: [line] }
      events.push(ambiguous)
    }
  }
  return events
}

export function selectLogEvents(lines, levelMode = '') {
  return levelMode ? groupLogEvents(lines).filter(event => matchesLogLevel(event.level, levelMode)) : []
}

export function filterLogLines(lines, levelMode = '', keyword = '') {
  let result = levelMode ? selectLogEvents(lines, levelMode).flatMap(event => event.lines) : lines
  if (keyword) {
    const needle = keyword.toLowerCase()
    result = result.filter(line => line.toLowerCase().includes(needle))
  }
  return result
}
