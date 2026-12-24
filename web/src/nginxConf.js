// nginx 配置文件的纯函数工具：大纲解析、格式化、常用片段、新增站点生成与插入。
// 这些函数不依赖 Vue 或 CodeMirror，便于直接用 node --test 覆盖。

function isSpace(ch) {
  return ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n'
}

// 把 nginx 配置切分成 word / symbol / comment 三类 token，并记录行列与偏移。
// word 会保留引号内容、转义、${变量} 以及正则量词 {m,n}，避免把正则里的花括号当成块。
export function tokenizeNginx(text) {
  const tokens = []
  const n = text.length
  let i = 0
  let line = 1
  let newlines = 0
  const push = (type, value, start, end, startLine) => {
    tokens.push({ type, value, start, end, line: startLine, newlines })
    newlines = 0
  }
  while (i < n) {
    const ch = text[i]
    if (ch === '\n') { line++; newlines++; i++; continue }
    if (ch === ' ' || ch === '\t' || ch === '\r') { i++; continue }
    if (ch === '#') {
      const start = i
      const startLine = line
      while (i < n && text[i] !== '\n') i++
      push('comment', text.slice(start, i), start, i, startLine)
      continue
    }
    if (ch === ';' || ch === '{' || ch === '}') {
      push('symbol', ch, i, i + 1, line)
      i++
      continue
    }
    const start = i
    const startLine = line
    let value = ''
    while (i < n) {
      const c = text[i]
      if (c === ' ' || c === '\t' || c === '\r' || c === '\n' || c === ';' || c === '#' || c === '}') break
      if (c === '{') {
        const prev = i > 0 ? text[i - 1] : ''
        const next = text[i + 1] || ''
        if (prev === '$' || /\d/.test(next)) {
          value += c
          i++
          while (i < n && text[i] !== '}' && text[i] !== '\n') { value += text[i]; i++ }
          if (i < n && text[i] === '}') { value += text[i]; i++ }
          continue
        }
        break
      }
      if (c === '"' || c === "'") {
        const quote = c
        value += c
        i++
        while (i < n) {
          const q = text[i]
          value += q
          if (q === '\\' && i + 1 < n) { value += text[i + 1]; i += 2; continue }
          i++
          if (q === quote) break
          if (q === '\n') line++
        }
        continue
      }
      if (c === '\\' && i + 1 < n) {
        value += c + text[i + 1]
        i += 2
        continue
      }
      value += c
      i++
    }
    if (value) push('word', value, start, i, startLine)
    else i++
  }
  return tokens
}

// 按花括号层级重新缩进，每条指令一行。只调整空白，保留注释、引号和正则内容。
export function formatNginx(text) {
  const tokens = tokenizeNginx(text)
  const lines = []
  let depth = 0
  let parts = []
  const indent = (level) => '  '.repeat(Math.max(0, level))
  const pushLine = (value) => lines.push(value.replace(/\s+$/, ''))
  for (const token of tokens) {
    if (token.newlines >= 2 && parts.length === 0 && lines.length && lines[lines.length - 1] !== '') lines.push('')
    if (token.type === 'comment') {
      if (parts.length === 0 && token.newlines === 0 && lines.length && lines[lines.length - 1] !== '') {
        lines[lines.length - 1] += ' ' + token.value
      } else {
        pushLine(indent(depth) + token.value)
      }
      continue
    }
    if (token.type === 'word') {
      parts.push(token.value)
      continue
    }
    if (token.value === ';') {
      if (parts.length) pushLine(indent(depth) + parts.join(' ') + ';')
      parts = []
    } else if (token.value === '{') {
      pushLine(indent(depth) + (parts.length ? parts.join(' ') + ' {' : '{'))
      parts = []
      depth++
    } else if (token.value === '}') {
      if (parts.length) {
        pushLine(indent(depth) + parts.join(' ') + ';')
        parts = []
      }
      depth = Math.max(0, depth - 1)
      pushLine(indent(depth) + '}')
    }
  }
  if (parts.length) pushLine(indent(depth) + parts.join(' '))
  const result = []
  for (const line of lines) {
    if (line === '' && (result.length === 0 || result[result.length - 1] === '')) continue
    result.push(line)
  }
  while (result.length && result[result.length - 1] === '') result.pop()
  return result.length ? result.join('\n') + '\n' : ''
}

function truncate(value, limit) {
  return value.length > limit ? value.slice(0, limit - 1) + '…' : value
}

const SERVER_TARGET_DIRECTIVES = new Set(['proxy_pass', 'fastcgi_pass', 'uwsgi_pass', 'scgi_pass', 'grpc_pass', 'root', 'alias', 'return'])

// 解析配置里的块结构，生成可读大纲。每项包含 label / detail / 行范围 / 缩进层级。
export function parseOutline(text) {
  const tokens = tokenizeNginx(text)
  const items = []
  const stack = []
  let parts = []
  for (const token of tokens) {
    if (token.type === 'comment') continue
    if (token.type === 'word') {
      parts.push(token.value)
      continue
    }
    if (token.value === ';') {
      const name = parts[0] ?? ''
      const args = parts.slice(1)
      const top = stack[stack.length - 1]?.item
      if (top) {
        if (top.type === 'server') {
          if (name === 'listen' && args[0]) top.listens.push(args[0].replace(/;$/, ''))
          if (name === 'server_name') top.serverNames.push(...args)
          if (!top.target && SERVER_TARGET_DIRECTIVES.has(name) && args.length) top.target = args.join(' ')
        } else if (top.type === 'location' && !top.target && SERVER_TARGET_DIRECTIVES.has(name) && args.length) {
          top.target = args.join(' ')
        } else if (top.type === 'upstream' && name === 'server' && args[0] && !top.target) {
          top.target = args[0]
        }
      }
      parts = []
      continue
    }
    if (token.value === '{') {
      const type = parts[0] || 'block'
      const args = parts.slice(1).join(' ')
      const item = {
        type,
        args,
        label: '',
        detail: '',
        line: token.line,
        endLine: token.line,
        depth: stack.length,
        serverNames: [],
        listens: [],
        target: '',
      }
      items.push(item)
      stack.push({ item })
      parts = []
      continue
    }
    if (token.value === '}') {
      const top = stack.pop()
      if (top) top.item.endLine = token.line
      parts = []
    }
  }
  for (const item of items) {
    if (item.type === 'server') {
      const realNames = item.serverNames.filter(value => value && value !== '_' && !value.startsWith('~'))
      const listens = item.listens.filter(Boolean)
      if (realNames.length) {
        const extra = realNames.length > 1 ? `共 ${item.serverNames.length} 个域名` : ''
        item.label = truncate(`server ${realNames[0]}`, 52)
        item.detail = [listens.length ? `监听 ${listens.join(', ')}` : '', extra, item.target ? truncate(item.target, 36) : ''].filter(Boolean).join(' · ')
      } else {
        // 未写 server_name 的端口型站点不再统一叫「未命名站点」，直接以端口作主标签；
        // 副标题优先展示 server 自身的 root/proxy_pass，没有则取第一个直接子 location 的目录/后端，方便区分不同业务目录。
        const childTarget = item.target || (items.find(child => child.type === 'location' && child.depth === item.depth + 1 && child.line >= item.line && child.endLine <= item.endLine && child.target)?.target || '')
        item.label = listens.length ? truncate(`server 端口 ${listens.join(' / ')}`, 52) : 'server（未指定端口）'
        item.detail = childTarget ? truncate(childTarget, 48) : (listens.length ? `监听 ${listens.join(', ')}` : '')
      }
    } else if (item.type === 'location') {
      item.label = truncate(`location ${item.args}`.trim(), 48)
      item.detail = item.target ? truncate(item.target, 42) : ''
    } else if (item.type === 'upstream') {
      item.label = truncate(`upstream ${item.args}`.trim(), 48)
      item.detail = item.target ? `→ ${truncate(item.target, 36)}` : ''
    } else {
      item.label = truncate(`${item.type}${item.args ? ' ' + item.args : ''}`, 48)
      item.detail = ''
    }
  }
  return items.map(({ type, label, detail, line, endLine, depth }) => ({ type, label, detail, line, endLine, depth }))
}

// 光标所在行对应的块路径，用于编辑器顶部的面包屑。
export function breadcrumbAt(outline, line) {
  const enclosing = outline.filter(item => line >= item.line && line <= item.endLine)
  if (!enclosing.length) return []
  let deepest = enclosing[0]
  for (const item of enclosing) {
    if (item.depth > deepest.depth || (item.depth === deepest.depth && item.line >= deepest.line)) deepest = item
  }
  const chain = enclosing.filter(item => item.depth < deepest.depth && item.line <= deepest.line && item.endLine >= deepest.endLine)
  chain.sort((a, b) => a.depth - b.depth)
  const seen = new Set()
  const ordered = [...chain, deepest].filter(item => {
    const key = `${item.depth}:${item.line}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
  return ordered.map(item => item.label)
}

export const NGINX_SNIPPETS = [
  {
    id: 'proxy',
    label: '反向代理 location',
    description: '把某个路径转发到后端服务',
    text: `location /api/ {\n    proxy_pass http://127.0.0.1:8080/;\n    proxy_set_header Host $host;\n    proxy_set_header X-Real-IP $remote_addr;\n    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;\n}\n`,
  },
  {
    id: 'static',
    label: '静态资源 location',
    description: '直接由 nginx 返回目录里的文件',
    text: `location /static/ {\n    alias /data/www/static/;\n    expires 7d;\n    access_log off;\n}\n`,
  },
  {
    id: 'upstream',
    label: 'upstream 负载均衡',
    description: '把多台后端聚合为一个地址',
    text: `upstream backend {\n    server 127.0.0.1:8080;\n    # server 127.0.0.1:8081;\n    keepalive 16;\n}\n`,
  },
  {
    id: 'websocket',
    label: 'WebSocket 代理',
    description: '转发 Upgrade 头的长连接 location',
    text: `location /ws/ {\n    proxy_pass http://127.0.0.1:8080/;\n    proxy_http_version 1.1;\n    proxy_set_header Upgrade $http_upgrade;\n    proxy_set_header Connection "upgrade";\n    proxy_read_timeout 3600s;\n}\n`,
  },
  {
    id: 'gzip',
    label: 'gzip 压缩',
    description: '放在 http 块内，压缩文本类响应',
    text: `gzip on;\ngzip_min_length 1k;\ngzip_comp_level 5;\ngzip_types text/plain text/css application/json application/javascript application/xml image/svg+xml;\ngzip_vary on;\n`,
  },
  {
    id: 'body',
    label: '上传大小限制',
    description: '放在 server 或 location 块内',
    text: `client_max_body_size 50m;\n`,
  },
]

// 根据表单向导生成一段 server 配置。只生成文本，用户仍需在编辑器里确认后保存。
export function buildServerBlock(form) {
  const serverName = String(form?.serverName ?? '').trim().replace(/\s+/g, ' ')
  if (!serverName) throw new Error('请填写域名，例如 example.com')
  if (/[;{}"'#`]/.test(serverName)) throw new Error('域名包含不支持的字符（不能包含 ; { } " \' # 等符号）')
  const listen = String(form?.listen ?? '80').trim() || '80'
  if (!/^\d{1,5}$/.test(listen) || Number(listen) < 1 || Number(listen) > 65535) throw new Error('端口需为 1-65535 的数字')
  const mode = form?.mode === 'static' ? 'static' : 'proxy'
  const lines = []
  const comment = String(form?.comment ?? '').trim()
  if (comment) lines.push(`# ${comment.replace(/\s*\n\s*/g, ' ')}`)
  lines.push('server {')
  lines.push(`    listen ${listen};`)
  lines.push(`    server_name ${serverName};`)
  const bodySize = String(form?.clientMaxBodySize ?? '').trim()
  if (bodySize) {
    if (!/^\d+[kKmMgG]?$/.test(bodySize)) throw new Error('上传大小限制格式示例：50m、1g 或留空')
    lines.push(`    client_max_body_size ${bodySize};`)
  }
  lines.push('')
  if (mode === 'proxy') {
    let target = String(form?.proxyTarget ?? '').trim()
    if (!target) throw new Error('请填写后端地址，例如 127.0.0.1:8080')
    if (!/^https?:\/\//i.test(target)) target = 'http://' + target
    if (!/^https?:\/\/[^\s;{}]+$/i.test(target)) throw new Error('后端地址格式不正确')
    lines.push('    location / {')
    lines.push(`        proxy_pass ${target};`)
    lines.push('        proxy_set_header Host $host;')
    lines.push('        proxy_set_header X-Real-IP $remote_addr;')
    lines.push('        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;')
    lines.push('        proxy_set_header X-Forwarded-Proto $scheme;')
    if (form?.websocket) {
      lines.push('        proxy_http_version 1.1;')
      lines.push('        proxy_set_header Upgrade $http_upgrade;')
      lines.push('        proxy_set_header Connection "upgrade";')
    }
    lines.push('    }')
  } else {
    const root = String(form?.staticRoot ?? '').trim()
    if (!root) throw new Error('请填写静态目录，例如 /data/www/example')
    if (!root.startsWith('/')) throw new Error('静态目录需填写服务器上的绝对路径')
    if (/[;{}\s]/.test(root)) throw new Error('静态目录不能包含空格或特殊字符')
    const index = String(form?.index ?? 'index.html').trim() || 'index.html'
    if (/[;{}"'#`]/.test(index)) throw new Error('默认首页包含不支持的字符（不能包含 ; { } " \' # 等符号）')
    const fallback = index.split(/\s+/)[0]
    lines.push(`    root ${root};`)
    lines.push(`    index ${index};`)
    lines.push('')
    lines.push('    location / {')
    lines.push(`        try_files $uri $uri/ /${fallback};`)
    lines.push('    }')
  }
  lines.push('}')
  return lines.join('\n') + '\n'
}

// 计算把块片段插入到指定行下方的字符替换区间：沿用该行缩进，绝不劈开当前行；空白行直接填充。
export function blockSnippetEdit(text, lineNumber, snippet) {
  const source = String(text ?? '')
  const lines = source.split('\n')
  const target = Math.min(Math.max(1, Number(lineNumber) || 1), lines.length)
  let lineStart = 0
  for (let i = 0; i < target - 1; i++) lineStart += lines[i].length + 1
  const line = lines[target - 1] ?? ''
  const lineEnd = lineStart + line.length
  const clean = String(snippet ?? '').replace(/\s+$/, '')
  if (!clean) return { from: lineEnd, to: lineEnd, insert: '' }
  const indent = (/^[ \t]*/.exec(line) || [''])[0]
  const block = clean.split('\n').map(row => (row.trim() ? indent + row : '')).join('\n')
  if (!line.trim()) return { from: lineStart, to: lineEnd, insert: block }
  return { from: lineEnd, to: lineEnd, insert: '\n' + block }
}

// 把生成的 server 块插入草稿：主配置插入 http 块末尾，其他文件追加到末尾。
export function insertServerBlock(text, block, { main = false } = {}) {
  const cleanBlock = String(block ?? '').trim()
  const appendAtEnd = () => {
    const base = String(text ?? '').replace(/\s+$/, '')
    return { text: base ? `${base}\n\n${cleanBlock}\n` : `${cleanBlock}\n`, placement: 'end' }
  }
  if (!main) return appendAtEnd()
  const source = String(text ?? '')
  const tokens = tokenizeNginx(source)
  let httpOpen = null
  let httpClose = null
  let depth = 0
  let httpDepth = -1
  let parts = []
  for (const token of tokens) {
    if (token.type === 'comment') continue
    if (token.type === 'word') { parts.push(token.value); continue }
    if (token.value === ';') { parts = []; continue }
    if (token.value === '{') {
      const name = parts[0]
      parts = []
      if (name === 'http' && httpOpen === null) {
        httpOpen = token
        httpDepth = depth
      }
      depth++
      continue
    }
    if (token.value === '}') {
      depth = Math.max(0, depth - 1)
      parts = []
      if (httpOpen !== null && httpClose === null && depth === httpDepth) httpClose = token
    }
  }
  if (!httpOpen || !httpClose) return appendAtEnd()
  const lineStart = source.lastIndexOf('\n', httpClose.start - 1) + 1
  const closeIndent = /^[ \t]*/.exec(source.slice(lineStart))[0]
  const blockIndent = closeIndent + '    '
  const indented = cleanBlock.split('\n').map(line => (line.trim() === '' ? '' : blockIndent + line)).join('\n')
  const before = source.slice(0, lineStart).replace(/\s+$/, '')
  const after = source.slice(lineStart)
  return { text: `${before}\n\n${indented}\n${after}`, placement: 'http' }
}
