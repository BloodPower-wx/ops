import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { once } from 'node:events'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { chromium } from 'playwright'

// Two small ZIPs with different Implementation-Version entries in the manifest.
const jars = [
  'UEsDBBQAAAAAAAAAIQAKq7ALNAAAADQAAAAUAAAATUVUQS1JTkYvTUFOSUZFU1QuTUZNYW5pZmVzdC1WZXJzaW9uOiAxLjANCkltcGxlbWVudGF0aW9uLVZlcnNpb246IDENCg0KUEsBAhQDFAAAAAAAAAAhAAqrsAs0AAAANAAAABQAAAAAAAAAAAAAAIABAAAAAE1FVEEtSU5GL01BTklGRVNULk1GUEsFBgAAAAABAAEAQgAAAGYAAAAAAA==',
  'UEsDBBQAAAAAAAAAIQDa0RBMNAAAADQAAAAUAAAATUVUQS1JTkYvTUFOSUZFU1QuTUZNYW5pZmVzdC1WZXJzaW9uOiAxLjANCkltcGxlbWVudGF0aW9uLVZlcnNpb246IDINCg0KUEsBAhQDFAAAAAAAAAAhANrREEw0AAAANAAAABQAAAAAAAAAAAAAAIABAAAAAE1FVEEtSU5GL01BTklGRVNULk1GUEsFBgAAAAABAAEAQgAAAGYAAAAAAA==',
].map(jar => Buffer.from(jar, 'base64'))

const password = 'browser-fixture-only'
const fixtureLog = 'ERROR 启动失败样例：测试端口已占用'

async function localPort() {
  const socket = createServer()
  socket.listen(0, '127.0.0.1')
  await once(socket, 'listening')
  const { port } = socket.address()
  const closed = once(socket, 'close')
  socket.close()
  await closed
  return port
}

async function fixture(t) {
  const binary = process.env.JAROPS_BROWSER_BINARY
  assert.ok(binary, 'Set JAROPS_BROWSER_BINARY to a native panel binary built after the frontend')
  const root = await mkdtemp(join(tmpdir(), 'jar-ops-browser-'))
  let browser
  let panel
  let panelLog = ''
  let startupError
  t.after(async () => {
    try {
      await browser?.close()
    } finally {
      if (panel?.pid && panel.exitCode === null && panel.signalCode === null) {
        const exited = once(panel, 'exit')
        panel.kill('SIGTERM')
        const deadline = setTimeout(() => panel.kill('SIGKILL'), 5000)
        try { await exited } finally { clearTimeout(deadline) }
      }
      await rm(root, { recursive: true, force: true })
    }
  })

  const port = await localPort()
  const origin = `http://127.0.0.1:${port}`
  const config = join(root, 'config.yaml')
  await writeFile(config, `server:\n  listen: 127.0.0.1:${port}\n  password: '${password}'\n  db_path: ./data/fixture.db\n`, { mode: 0o600 })
  panel = spawn(resolve(binary), ['-config', config], { cwd: root, stdio: ['ignore', 'pipe', 'pipe'] })
  panel.on('error', error => { startupError = error })
  for (const stream of [panel.stdout, panel.stderr]) {
    stream.on('data', data => { panelLog = (panelLog + data.toString()).slice(-4000) })
  }
  const deadline = Date.now() + 8000
  let started = false
  while (!started && !startupError && panel.exitCode === null && Date.now() < deadline) {
    const response = await fetch(origin + '/api/session', { signal: AbortSignal.timeout(1000) }).catch(() => null)
    if (response) await response.arrayBuffer()
    started = response?.ok
    if (!started) await delay(75)
  }
  assert.ok(started, `Panel did not start: ${startupError ?? panelLog}`)

  browser = await chromium.launch()
  const context = await browser.newContext({ baseURL: origin, viewport: { width: 1280, height: 900 } })
  context.setDefaultTimeout(8000)
  const page = await context.newPage()
  await page.goto('/')
  await page.getByLabel('管理员密码').fill(password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByRole('heading', { name: '应用管理' }).waitFor()
  return { page, context, root }
}

async function post(page, path, data) {
  const response = await page.request.post(path, { data })
  assert.ok(response.ok(), `${path}: ${response.status()} ${await response.text()}`)
  return response.json()
}

async function uploadOn(page, jar) {
  await page.getByRole('button', { name: '上传 JAR', exact: true }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('选择文件').setInputFiles({ name: 'app.jar', mimeType: 'application/java-archive', buffer: jar })
  await dialog.getByRole('button', { name: '上传', exact: true }).click()
  const link = dialog.getByRole('link', { name: '查看上传记录' })
  await link.waitFor()
  return { dialog, uploadPath: await link.getAttribute('href') }
}

test('task sync, failure logs, launch settings, and restart of a reviewed JAR', { timeout: 60000 }, async t => {
  const { page, context, root } = await fixture(t)
  await post(page, '/api/groups', { id: 'demo', name: '测试业务组', startMode: 'sequential' })
  for (const [id, name, command] of [
    ['fail', '启动失败样例', "printf '测试端口已占用\\n'; exit 1"],
    ['ok', '正常操作样例', "printf '测试操作已完成\\n'"],
  ]) {
    const dir = join(root, id)
    const script = join(dir, 'app.sh')
    const log = join(dir, 'fixture.log')
    await mkdir(dir)
    await writeFile(script, `#!/bin/bash\ncase "$1" in\n  status) printf '{"status":"stopped","pid":null}\\n' ;;\n  start) ${command} ;;\nesac\n`)
    await writeFile(log, fixtureLog + '\n')
    await post(page, '/api/services', { id, name, groupId: 'demo', script, log })
  }
  const appDir = join(root, 'jar')
  await mkdir(join(appDir, 'config'), { recursive: true })
  await writeFile(join(appDir, 'config', 'application.yml'), 'server:\n  port: 8081\n')
  await writeFile(join(appDir, 'app.jar'), jars[0])
  await post(page, '/api/services', { id: 'jar', name: 'JAR 版本样例', groupId: 'demo', appDir })
  await post(page, '/api/services/ok/actions', { action: 'start' })

  const second = await context.newPage()
  await second.goto('/activity')
  const secondJobs = second.locator('.job-list')
  await secondJobs.getByText('正常操作样例', { exact: true }).waitFor()
  assert.equal(await secondJobs.getByText('启动失败样例', { exact: true }).count(), 0)

  await page.bringToFront()
  await page.getByRole('button', { name: '刷新应用状态' }).click()
  const failedRow = page.getByRole('row').filter({ hasText: '启动失败样例' })
  await failedRow.getByRole('button', { name: '启动', exact: true }).click()
  await page.getByRole('button', { name: '确认启动' }).click()
  const dock = page.locator('.runtime-dock')
  await dock.locator('.runtime-log-output').getByText(fixtureLog, { exact: true }).waitFor()
  assert.equal(new URL(page.url()).pathname, '/')
  await dock.getByRole('button', { name: /在日志中心打开/ }).click()
  await page.locator('.logs-pane').first().waitFor()
  const logUrl = new URL(page.url())
  assert.equal(logUrl.pathname, '/logs')
  assert.equal(logUrl.searchParams.get('app'), 'fail')
  assert.equal(await page.locator('.logs-pane').count(), 1)
  await page.getByRole('navigation', { name: '工作区' }).getByRole('link', { name: '应用管理' }).click()
  await failedRow.waitFor()
  await page.waitForTimeout(300)
  assert.equal(await failedRow.getByRole('link', { name: /最近操作/ }).count(), 0)

  await second.bringToFront()
  await secondJobs.getByText('启动失败样例', { exact: true }).waitFor()
  await second.getByLabel('按应用筛选').selectOption('fail')
  await second.getByLabel('按结果筛选').selectOption('failed')
  const jobUrl = new URL(await second.getByRole('link', { name: '查看任务' }).getAttribute('href'), page.url())
  assert.equal(jobUrl.pathname, '/activity')
  assert.ok(jobUrl.searchParams.get('job'))
  assert.equal(await secondJobs.getByText('正常操作样例', { exact: true }).count(), 0)
  assert.equal(await second.getByRole('link', { name: '查看任务' }).getAttribute('href'), jobUrl.pathname + jobUrl.search)
  await second.getByRole('link', { name: '查看任务' }).click()
  await second.getByRole('heading', { name: '任务详情' }).waitFor()
  await second.reload()
  await second.getByRole('link', { name: '查看该应用日志' }).click()
  await second.locator('.logs-output').first().getByText(fixtureLog, { exact: true }).waitFor()
  await second.goBack()
  await second.getByRole('heading', { name: '任务详情' }).waitFor()

  await page.goto('/apps/jar/settings')
  await page.getByRole('button', { name: '512m / 1024m' }).click()
  await page.getByRole('button', { name: '审阅并保存' }).click()
  await page.getByRole('button', { name: '确认保存' }).click()
  await page.getByText('启动参数已保存，下次启动或重启时生效。', { exact: true }).waitFor()
  assert.equal(new URL(page.url()).pathname, '/')

  await page.goto('/apps/jar/settings')
  await page.getByRole('button', { name: '256m / 512m' }).click()
  await page.getByRole('button', { name: '审阅并保存' }).click()
  await page.route('**/api/services/jar/launch-args', route => route.request().method() === 'PUT'
    ? route.fulfill({ status: 401, json: { error: 'expired' } })
    : route.continue())
  await page.getByRole('button', { name: '确认保存' }).click()
  await page.getByLabel('管理员密码').fill(password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByRole('heading', { name: '启动配置' }).waitFor()
  await page.getByRole('navigation', { name: '工作区' }).getByRole('link', { name: '应用管理' }).click()
  await page.getByRole('heading', { name: '应用管理' }).waitFor()
  await page.unroute('**/api/services/jar/launch-args')

  await page.getByRole('row').filter({ hasText: 'JAR 版本样例' }).getByRole('link', { name: '文件', exact: true }).click()
  const sha256 = jar => createHash('sha256').update(jar).digest('hex')
  await page.locator(`.jar-version-panel [title="${sha256(jars[0])}"]`).waitFor()
  const { dialog, uploadPath } = await uploadOn(page, jars[1])
  await second.goto('/apps/jar/files')
  await second.locator(`.jar-version-panel [title="${sha256(jars[1])}"]`).waitFor()
  const replacement = await uploadOn(second, jars[0])
  await replacement.dialog.getByRole('button', { name: '稍后' }).click()
  await second.reload()
  await second.locator(`.jar-version-panel [title="${sha256(jars[0])}"]`).waitFor()
  await page.bringToFront()
  await dialog.getByRole('button', { name: '立即重启' }).click()
  await page.locator('.runtime-dock').waitFor()
  await page.locator('.runtime-dock .runtime-job-side').getByText(/SHA-256/).first().waitFor()
  assert.equal(new URL(page.url()).pathname, '/apps/jar/files')
  await page.goto(uploadPath)
  await page.getByRole('heading', { name: '任务详情' }).waitFor()
  await page.getByText(sha256(jars[1]), { exact: true }).waitFor()
})

test('time-based anomaly search preserves stacks and context', { timeout: 30000 }, async t => {
  const { page, root } = await fixture(t)
  await post(page, '/api/groups', { id: 'search', name: '日志检索测试', startMode: 'sequential' })
  const dir = join(root, 'search'); await mkdir(dir)
  const script = join(dir, 'app.sh'), log = join(dir, 'app.log')
  await writeFile(script, '#!/bin/bash\nprintf \'{"status":"stopped","pid":null}\\n\'\n')
  const now = Date.now()
  await writeFile(log, `${new Date(now - 3000).toISOString()} INFO before-request\n${new Date(now - 2000).toISOString()} ERROR fixture-failure\n at example.Main.run(Main.java:1)\nCaused by: fixture-root-cause\n${new Date(now - 1000).toISOString()} INFO after-request\n`)
  await post(page, '/api/services', { id: 'search', name: '检索样例', groupId: 'search', script, log })
  await page.goto('/logs?app=search')
  await page.getByRole('button', { name: '异常检索', exact: true }).click()
  await page.getByRole('button', { name: '查询', exact: true }).click()
  const entry = page.locator('.log-search-entry')
  await entry.locator('summary').first().waitFor()
  assert.equal(await entry.count(), 1)
  await entry.locator('summary').first().click()
  await entry.getByText(/Caused by: fixture-root-cause/).waitFor()
  assert.match(await entry.textContent(), /before-request/)
  assert.match(await entry.textContent(), /after-request/)
  await page.getByRole('button', { name: '实时日志', exact: true }).click()
  await page.locator('.logs-output').getByText(/fixture-failure/).waitFor()
})

test('log center switches projects and sidebar business groups in place', { timeout: 30000 }, async t => {
  const { page, root } = await fixture(t)
  for (const [gid, groupName, sid, appName, marker] of [
    ['project-a', '项目甲', 'svc-a', '甲应用', 'marker-from-project-a'],
    ['project-b', '项目乙', 'svc-b', '乙应用', 'marker-from-project-b'],
  ]) {
    await post(page, '/api/groups', { id: gid, name: groupName, startMode: 'sequential' })
    const dir = join(root, sid); await mkdir(dir)
    const script = join(dir, 'app.sh'), log = join(dir, 'app.log')
    await writeFile(script, '#!/bin/bash\nprintf \'{"status":"stopped","pid":null}\\n\'\n')
    await writeFile(log, `${new Date().toISOString()} INFO ${marker}\n`)
    await post(page, '/api/services', { id: sid, name: appName, groupId: gid, script, log })
  }

  await page.goto('/logs?group=project-a')
  await page.locator('.logs-output').getByText(/marker-from-project-a/).waitFor()
  await page.locator('.logs-project-tab').filter({ hasText: '项目乙' }).click()
  assert.equal(new URL(page.url()).pathname, '/logs')
  assert.equal(new URL(page.url()).searchParams.get('group'), 'project-b')
  await page.locator('.logs-output').getByText(/marker-from-project-b/).waitFor()

  await page.getByRole('navigation', { name: '业务组' }).getByRole('button', { name: /项目甲/ }).click()
  assert.equal(new URL(page.url()).pathname, '/logs')
  await page.locator('.logs-output').getByText(/marker-from-project-a/).waitFor()

  await page.getByRole('navigation', { name: '业务组' }).getByRole('button', { name: /项目乙/ }).click()
  assert.equal(new URL(page.url()).pathname, '/logs')
  assert.equal(new URL(page.url()).searchParams.get('group'), 'project-b')
})
