const STATUS_LABELS = {
  running: '运行中',
  stopped: '已停止',
  unknown: '未知',
}

export function formatStatus(status) {
  return STATUS_LABELS[status] ?? '未知'
}

export function hasAuthenticatedSession(session) {
  return session?.authenticated === true
}

export function isTerminalJobState(status) {
  return ['succeeded', 'success', 'complete', 'completed', 'failed', 'canceled', 'monitor_error'].includes(status)
}

export function canDeleteService(_service, hasActiveJob) {
  // 只删除面板登记（不停进程、不删服务器文件），状态未知或运行中也允许删除；
  // 有进行中任务时仍需等待，避免与启停、上传等操作竞争。
  return !hasActiveJob
}

export function canRunAction(status, action, busy) {
  return !busy && (action === 'start' ? status === 'stopped' : ['stop', 'restart'].includes(action) && status === 'running')
}

export function logSelection(search) {
  return [...new Set(new URLSearchParams(search).getAll('app').filter(Boolean))].slice(0, 4)
}

export function serviceRegistrationPayload(draft) {
  const payload = {
    id: draft.id.trim(),
    name: draft.name.trim(),
    groupId: draft.groupId,
    appDir: draft.appDir.trim(),
    log: draft.log.trim(),
  }
  const rotationMarker = draft.rotationMarker?.trim()
  if (rotationMarker) payload.rotationMarker = rotationMarker
  const port = draft.port?.trim()
  if (port) payload.port = port
  const accessUrl = draft.accessUrl?.trim()
  if (accessUrl) payload.accessUrl = accessUrl
  return payload
}

export function serviceUpdatePayload(draft) {
  return {
    name: draft.name.trim(),
    groupId: draft.groupId,
    appDir: draft.appDir?.trim() ?? '',
    log: draft.log?.trim() ?? '',
    rotationMarker: draft.rotationMarker?.trim() ?? '',
    port: draft.port?.trim() ?? '',
    accessUrl: draft.accessUrl?.trim() ?? '',
  }
}

export function cleanAccessUrl(value) {
  const trimmed = (value ?? '').trim()
  if (!trimmed) return ''
  if (trimmed.length > 2048 || /\s/.test(trimmed)) throw new Error('访问地址格式不正确，请勿包含空格或换行。')
  let parsed
  try {
    parsed = new URL(trimmed)
  } catch {
    throw new Error('请填写完整的访问链接，例如 http://192.168.1.10:8080')
  }
  if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.hostname) {
    throw new Error('访问地址需以 http:// 或 https:// 开头')
  }
  return trimmed
}

export function accessUrlLabel(raw) {
  try {
    const url = new URL(raw)
    const path = url.pathname !== '/' ? url.pathname.replace(/\/$/, '') : ''
    return url.host + path + url.search + url.hash || url.host
  } catch {
    return raw
  }
}

export function aggregateStatus(services) {
  if (!services.length) return 'unknown'
  const firstStatus = services[0].status
  if (!['running', 'stopped'].includes(firstStatus)) return 'unknown'
  return services.every((service) => service.status === firstStatus) ? firstStatus : 'unknown'
}

export function normalizeLogEvent(eventName, rawData) {
  if (eventName !== 'snapshot' && eventName !== 'line') return []

  let payload = rawData
  try {
    payload = JSON.parse(rawData)
  } catch {
    // Text events are also supported for simple SSE servers.
  }

  if (eventName === 'snapshot') {
    const lines = Array.isArray(payload) ? payload : payload?.lines
    if (Array.isArray(lines)) return lines.map(String)
  }

  if (eventName === 'line') {
    const line = typeof payload === 'object' && payload !== null ? payload.line : payload
    if (line !== undefined && line !== null) return [String(line)]
  }

  return typeof payload === 'string' ? [payload] : []
}

export function splitLaunchArgument(argument) {
  const memory = /^(-Xm[sx]|-Xss)(\d+[kKmMgGtT]?)$/.exec(argument)
  if (memory) return { name: memory[1], value: memory[2] }

  const equals = argument.indexOf('=')
  if (argument.startsWith('-') && equals > 0) {
    return { name: argument.slice(0, equals), value: argument.slice(equals + 1) }
  }
  return { name: argument, value: null }
}

export function setLaunchOption(args, name, value) {
  const index = args.findIndex(arg => splitLaunchArgument(arg).name === name)
  const result = [...args]
  const argument = name.startsWith('-Xm') || name === '-Xss' ? name + value : name + '=' + value
  if (index >= 0) {
    if (value) result[index] = argument
    else result.splice(index, 1)
  } else if (value) result.push(argument)
  return result
}

function quoteShellArgument(argument) {
  return /^[\w./:+,-]+$/.test(argument) ? argument : `'${argument.replaceAll("'", "'\"'\"'")}'`
}

export function formatLaunchCommand({ java, jar }, args, appDir) {
  const command = [java, ...args.jvmArgs, '-jar', jar, ...args.appArgs].map(quoteShellArgument).join(' ')
  return appDir ? `cd -- ${quoteShellArgument(appDir)} && ${command}` : command
}

// Bounded line diff: large files use a conservative changed block instead of a quadratic matrix.
export function diffLines(before, after) {
  const a = before.split('\n'), b = after.split('\n')
  if (a.length * b.length > 1000000) {
    let prefix = 0, suffix = 0
    while (prefix < Math.min(a.length, b.length) && a[prefix] === b[prefix]) prefix++
    while (suffix < Math.min(a.length, b.length) - prefix && a[a.length - 1 - suffix] === b[b.length - 1 - suffix]) suffix++
    return [...a.slice(0, prefix).map(text => ({ type: 'same', text })), ...a.slice(prefix, a.length - suffix).map(text => ({ type: 'remove', text })), ...b.slice(prefix, b.length - suffix).map(text => ({ type: 'add', text })), ...a.slice(a.length - suffix).map(text => ({ type: 'same', text }))]
  }
  const rows = Array.from({ length: a.length + 1 }, () => new Uint32Array(b.length + 1))
  for (let i = a.length - 1; i >= 0; i--) for (let j = b.length - 1; j >= 0; j--) rows[i][j] = a[i] === b[j] ? rows[i+1][j+1] + 1 : Math.max(rows[i+1][j], rows[i][j+1])
  const result = []; let i = 0, j = 0
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i] === b[j]) { result.push({ type: 'same', text: a[i] }); i++; j++ }
    else if (i < a.length && (j === b.length || rows[i+1][j] >= rows[i][j+1])) result.push({ type: 'remove', text: a[i++] })
    else result.push({ type: 'add', text: b[j++] })
  }
  return result
}

// Inline diff for one paired changed line: keeps the common prefix and suffix,
// highlights the differing middle as one contiguous block on each side.
function inlineSegments(a, b) {
  if (a === b) return { left: textParts(a), right: textParts(b) }
  let prefix = 0
  while (prefix < a.length && prefix < b.length && a[prefix] === b[prefix]) prefix++
  let suffix = 0
  while (suffix < a.length - prefix && suffix < b.length - prefix && a[a.length - 1 - suffix] === b[b.length - 1 - suffix]) suffix++
  const split = (text, changed) => {
    const parts = []
    if (prefix) parts.push({ text: text.slice(0, prefix), changed: false })
    const middle = text.slice(prefix, text.length - suffix)
    if (middle) parts.push({ text: middle, changed: true })
    if (suffix) parts.push({ text: text.slice(text.length - suffix), changed: false })
    return parts
  }
  return { left: split(a), right: split(b) }
}
function textParts(text) { return text ? [{ text, changed: false }] : [] }

// Side-by-side diff: groups consecutive remove/add runs into paired change rows with
// inline highlights, keeping unpaired removals/additions on their own side.
export function sideBySideDiff(before, after) {
  if (before === after) return []
  const ops = diffLines(before, after)
  const plain = text => [{ text, changed: false }]
  const rows = []
  let left = 0, right = 0, i = 0
  while (i < ops.length) {
    if (ops[i].type === 'same') {
      left++; right++
      rows.push({ type: 'same', left: { num: left, segments: plain(ops[i].text) }, right: { num: right, segments: plain(ops[i].text) } })
      i++
      continue
    }
    const removed = [], added = []
    while (i < ops.length && ops[i].type !== 'same') {
      if (ops[i].type === 'remove') removed.push(ops[i].text)
      else added.push(ops[i].text)
      i++
    }
    const paired = Math.min(removed.length, added.length)
    for (let k = 0; k < paired; k++) {
      left++; right++
      const inline = inlineSegments(removed[k], added[k])
      rows.push({ type: 'change', left: { num: left, segments: inline.left }, right: { num: right, segments: inline.right } })
    }
    for (let k = paired; k < removed.length; k++) {
      left++
      rows.push({ type: 'remove', left: { num: left, segments: plain(removed[k]) }, right: { num: '', segments: [] } })
    }
    for (let k = paired; k < added.length; k++) {
      right++
      rows.push({ type: 'add', left: { num: '', segments: [] }, right: { num: right, segments: plain(added[k]) } })
    }
  }
  return rows
}

export function actionLabel(action) {
  return {
    start: '启动', stop: '停止', restart: '重启', 'use-builtin': '切换为内置管理',
    'verify-jar': '校验备份', 'restore-jar': '恢复上一版 JAR', 'upload-jar': '上传 JAR',
  }[action] ?? action
}

export function isJobResultUnconfirmed(job) {
  return job.status === 'monitor_error' || job.resultUnconfirmed === true ||
    (job.status === 'failed' && job.error?.startsWith('面板已重启，任务结果未确认'))
}

export function jobStateLabel(status, unconfirmed = false) {
  if (unconfirmed) return '结果未确认'
  const labels = {
    queued: '等待执行',
    pending: '等待执行',
    running: '执行中',
    succeeded: '已完成',
    success: '已完成',
    complete: '已完成',
    completed: '已完成',
    failed: '失败',
    canceled: '已取消',
    monitor_error: '连接异常',
    submitting: '正在提交',
  }
  return labels[status] ?? formatStatus(status)
}

export function formatJobTime(value) {
  if (!value) return '刚刚'
  const date = new Date(value)
  if (Number.isNaN(date.valueOf())) return String(value)
  return new Intl.DateTimeFormat('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' }).format(date)
}

export function activityJobPath(id) {
  return '/activity?job=' + encodeURIComponent(id)
}

export function logsPathForServices(ids) {
  const unique = [...new Set((ids ?? []).filter(Boolean))].slice(0, 4)
  if (!unique.length) return '/logs'
  return '/logs?' + unique.map(id => 'app=' + encodeURIComponent(id)).join('&')
}

export function formatBytes(bytes) {
  const value = Number(bytes)
  if (!Number.isFinite(value) || value <= 0) return '0 B'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let size = value
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) {
    size /= 1024
    unit += 1
  }
  const digits = unit === 0 || size >= 100 ? 0 : 1
  return `${size.toFixed(digits).replace(/\.0$/, '')} ${units[unit]}`
}
