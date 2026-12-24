import test from 'node:test'
import assert from 'node:assert/strict'
import {
  aggregateStatus,
  canDeleteService,
  formatStatus,
  formatLaunchCommand,
  hasAuthenticatedSession,
  isTerminalJobState,
  normalizeLogEvent,
  serviceRegistrationPayload,
  serviceUpdatePayload,
  splitLaunchArgument,
} from '../src/domain.js'

test('aggregateStatus reports the state shared by every service', () => {
  assert.equal(aggregateStatus([{ status: 'running' }, { status: 'running' }]), 'running')
  assert.equal(aggregateStatus([{ status: 'stopped' }, { status: 'stopped' }]), 'stopped')
})

test('aggregateStatus reports mixed or missing service states as unknown', () => {
  assert.equal(aggregateStatus([{ status: 'running' }, { status: 'stopped' }]), 'unknown')
  assert.equal(aggregateStatus([]), 'unknown')
  assert.equal(aggregateStatus([{ status: 'starting' }]), 'unknown')
})

test('formatStatus gives every supported and fallback state readable text', () => {
  assert.equal(formatStatus('running'), '运行中')
  assert.equal(formatStatus('stopped'), '已停止')
  assert.equal(formatStatus('unknown'), '未知')
  assert.equal(formatStatus('starting'), '未知')
})

test('hasAuthenticatedSession trusts only an explicit authenticated session response', () => {
  assert.equal(hasAuthenticatedSession({ authenticated: true }), true)
  assert.equal(hasAuthenticatedSession({ authenticated: false }), false)
  assert.equal(hasAuthenticatedSession({}), false)
})

test('isTerminalJobState keeps active jobs observable and recognizes completed outcomes', () => {
  assert.equal(isTerminalJobState('queued'), false)
  assert.equal(isTerminalJobState('running'), false)
  assert.equal(isTerminalJobState('succeeded'), true)
  assert.equal(isTerminalJobState('failed'), true)
})

test('canDeleteService allows only stopped services without active jobs', () => {
  assert.equal(canDeleteService({ status: 'stopped' }, false), true)
  assert.equal(canDeleteService({ status: 'stopped' }, true), false)
  assert.equal(canDeleteService({ status: 'running' }, false), false)
  assert.equal(canDeleteService({ status: 'unknown' }, false), false)
})

test('serviceRegistrationPayload trims required fields and omits an empty rotation marker', () => {
  const draft = { id: ' worker ', name: ' Worker ', groupId: 'jobs', appDir: ' /srv/worker ', log: ' /srv/worker/app.log ', rotationMarker: '  ' }
  assert.deepEqual(serviceRegistrationPayload(draft), {
    id: 'worker',
    name: 'Worker',
    groupId: 'jobs',
    appDir: '/srv/worker',
    log: '/srv/worker/app.log',
  })
})

test('normalizeLogEvent accepts text and JSON snapshot or line event shapes', () => {
  assert.deepEqual(normalizeLogEvent('snapshot', '{"lines":["first", "second"]}'), ['first', 'second'])
  assert.deepEqual(normalizeLogEvent('snapshot', 'plain line'), ['plain line'])
  assert.deepEqual(normalizeLogEvent('line', '{"line":"new line"}'), ['new line'])
  assert.deepEqual(normalizeLogEvent('line', 'raw line'), ['raw line'])
  assert.deepEqual(normalizeLogEvent('other', 'ignored'), [])
})

test('launch argument labels separate values without treating positional arguments as options', () => {
  assert.deepEqual(splitLaunchArgument('-Xmx512m'), { name: '-Xmx', value: '512m' })
  assert.deepEqual(splitLaunchArgument('-Dmessage=first=second'), { name: '-Dmessage', value: 'first=second' })
  assert.deepEqual(splitLaunchArgument('--spring.profiles.active='), { name: '--spring.profiles.active', value: '' })
  assert.deepEqual(splitLaunchArgument('-XX:+UseG1GC'), { name: '-XX:+UseG1GC', value: null })
  assert.deepEqual(splitLaunchArgument('first=second'), { name: 'first=second', value: null })
})

test('launch preview preserves token order, spaces, quotes and literal shell characters', () => {
  const settings = { java: '/opt/jdk 17/bin/java', jar: 'lib/app.jar' }
  const args = { jvmArgs: ['-Xmx512m', "-Dname=O'Reilly"], appArgs: ['--message=$(date)', 'two words'] }
  assert.equal(formatLaunchCommand(settings, args, '/srv/my app'),
    `cd -- '/srv/my app' && '/opt/jdk 17/bin/java' -Xmx512m '-Dname=O'"'"'Reilly' -jar lib/app.jar '--message=$(date)' 'two words'`)
})

test('lifecycle actions follow service state and busy status', async () => {
  const { canRunAction } = await import('../src/domain.js')
  assert.equal(canRunAction('stopped', 'start', false), true)
  assert.equal(canRunAction('running', 'start', false), false)
  assert.equal(canRunAction('running', 'stop', false), true)
  assert.equal(canRunAction('running', 'restart', true), false)
  assert.equal(canRunAction('unknown', 'start', false), false)
})

test('updating a common JVM option preserves unrelated argument order and values', async () => {
  const { setLaunchOption } = await import('../src/domain.js')
  assert.deepEqual(setLaunchOption(['-Dkey=hello world', '-Xmx512m', '-Xss1m'], '-Xmx', '1024m'), ['-Dkey=hello world', '-Xmx1024m', '-Xss1m'])
  assert.deepEqual(setLaunchOption(['-Dkey=hello world'], '-Xms', ''), ['-Dkey=hello world'])
})

test('serviceUpdatePayload sends editable fields with blanks so values can be cleared', () => {
  const draft = { id: 'api', name: ' API ', groupId: 'g', appDir: ' /srv/api ', log: ' /srv/api/app.log ', rotationMarker: ' ', port: ' ' }
  assert.deepEqual(serviceUpdatePayload(draft), {
    name: 'API',
    groupId: 'g',
    appDir: '/srv/api',
    log: '/srv/api/app.log',
    rotationMarker: '',
    port: '',
    accessUrl: '',
  })
})

test('serviceRegistrationPayload includes an optional port when provided', () => {
  const draft = { id: 'api', name: 'API', groupId: 'g', appDir: '/srv/api', log: '/srv/api/app.log', port: ' 8080 ' }
  const payload = serviceRegistrationPayload(draft)
  assert.equal(payload.port, '8080')
  assert.equal(serviceRegistrationPayload({ ...draft, port: '  ' }).port, undefined)
})

test('access URL payloads and helpers trim, validate and format links', async () => {
  const { cleanAccessUrl, accessUrlLabel } = await import('../src/domain.js')
  assert.equal(serviceRegistrationPayload({ id: 'a', name: 'A', groupId: 'g', appDir: '/a', log: '/a/app.log', accessUrl: ' http://example.com:8080 ' }).accessUrl, 'http://example.com:8080')
  assert.equal(serviceRegistrationPayload({ id: 'a', name: 'A', groupId: 'g', appDir: '/a', log: '/a/app.log', accessUrl: ' ' }).accessUrl, undefined)
  assert.equal(cleanAccessUrl('  https://ops.example/admin?tab=1  '), 'https://ops.example/admin?tab=1')
  assert.equal(cleanAccessUrl(''), '')
  assert.throws(() => cleanAccessUrl('javascript:alert(1)'), /http:\/\//)
  assert.throws(() => cleanAccessUrl('192.168.1.1:8080'), /http:\/\//)
  assert.equal(accessUrlLabel('http://192.168.1.20:8080/admin/'), '192.168.1.20:8080/admin')
  assert.equal(accessUrlLabel('https://example.com/'), 'example.com')
})

test('log workspace query selects distinct applications up to four', async () => {
 const { logSelection } = await import('../src/domain.js')
 assert.deepEqual(logSelection('?app=a&app=a&app=b&app=c&app=d&app=e'), ['a', 'b', 'c', 'd'])
})

test('configuration diff identifies added, removed, and unchanged lines', async () => {
 const { diffLines } = await import('../src/domain.js')
 assert.deepEqual(diffLines('one\ntwo\nthree', 'one\nnew\nthree').map(item => [item.type, item.text]), [['same','one'], ['remove','two'], ['add','new'], ['same','three']])
})

test('side-by-side diff pairs changed lines with character-level inline highlights', async () => {
 const { sideBySideDiff } = await import('../src/domain.js')
 const before = 'user root;\n#error_log  logs/error.log  notice;\n#pid        logs/nginx.pid;\nevents {}'
 const after = 'user root;\n#error_log  logs/error.log;\n#pid        logs/nginx.pid;\nevents {}'
 const rows = sideBySideDiff(before, after)
 assert.deepEqual(rows.map(row => row.type), ['same', 'change', 'same', 'same'])
 assert.deepEqual(rows.map(row => [row.left.num, row.right.num]), [[1, 1], [2, 2], [3, 3], [4, 4]])
 const changed = rows[1]
 assert.equal(changed.left.segments.map(part => part.text).join(''), '#error_log  logs/error.log  notice;')
 assert.equal(changed.right.segments.map(part => part.text).join(''), '#error_log  logs/error.log;')
 assert.ok(changed.left.segments.some(part => part.changed && part.text.includes('notice')), 'removed text is highlighted on the left')
 assert.ok(changed.right.segments.every(part => !part.changed), 'right keeps only the unchanged prefix and suffix')
})

test('side-by-side diff keeps unpaired removals and additions on their own side', async () => {
 const { sideBySideDiff } = await import('../src/domain.js')
 const rows = sideBySideDiff('a\nb\nc', 'a\nX\nY\nc')
 assert.deepEqual(rows.map(row => row.type), ['same', 'change', 'add', 'same'])
 assert.equal(rows[1].left.segments.map(part => part.text).join(''), 'b')
 assert.equal(rows[1].right.segments.map(part => part.text).join(''), 'X')
 assert.equal(rows[2].left.num, '')
 assert.equal(rows[2].right.num, 3)
 assert.equal(rows[2].right.segments[0].text, 'Y')
 assert.deepEqual(sideBySideDiff('', '').map(row => row.type), [])
})

test('lifecycle log links open distinct applications in order and cap at four panes', async () => {
  const { logsPathForServices } = await import('../src/domain.js')
  assert.equal(logsPathForServices(['a', 'a', 'b']), '/logs?app=a&app=b')
  assert.equal(logsPathForServices(['a', 'b', 'c', 'd', 'e']), '/logs?app=a&app=b&app=c&app=d')
  assert.equal(logsPathForServices(['order api']), '/logs?app=order%20api')
  assert.equal(logsPathForServices([]), '/logs')
})

test('formatBytes scales byte counts into compact units', async () => {
  const { formatBytes } = await import('../src/domain.js')
  assert.equal(formatBytes(0), '0 B')
  assert.equal(formatBytes(-1), '0 B')
  assert.equal(formatBytes(undefined), '0 B')
  assert.equal(formatBytes(1023), '1023 B')
  assert.equal(formatBytes(1024), '1 KiB')
  assert.equal(formatBytes(45.3 * 1024 * 1024), '45.3 MiB')
  assert.equal(formatBytes(512 * 1024 * 1024), '512 MiB')
  assert.equal(formatBytes(1.5 * 1024 ** 3), '1.5 GiB')
  assert.equal(formatBytes(8 * 1024 ** 3), '8 GiB')
})
