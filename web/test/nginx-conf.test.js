import assert from 'node:assert/strict'
import test from 'node:test'
import {
  NGINX_SNIPPETS,
  blockSnippetEdit,
  breadcrumbAt,
  buildServerBlock,
  formatNginx,
  insertServerBlock,
  parseOutline,
  tokenizeNginx,
} from '../src/nginxConf.js'

test('formatNginx indents blocks, keeps comments, quotes, variables and regex quantifiers', () => {
  const messy = `events{}
http {  # main
include       mime.types;
  server {
listen 80;
server_name  example.com   www.example.com;
  location ~ ^/a{1,2}$ { proxy_pass http://127.0.0.1:8080; }  # api
location = /health { return 200 "ok"; }
add_header X-Test "\${host}";  }
gzip on; }
`
  const formatted = formatNginx(messy)
  assert.equal(formatted, `events {
}
http { # main
  include mime.types;
  server {
    listen 80;
    server_name example.com www.example.com;
    location ~ ^/a{1,2}$ {
      proxy_pass http://127.0.0.1:8080;
    } # api
    location = /health {
      return 200 "ok";
    }
    add_header X-Test "\${host}";
  }
  gzip on;
}
`)
  assert.equal(formatNginx(formatted), formatted, 'formatting must be idempotent')
})

test('formatNginx keeps comments with escaped quotes and empty input', () => {
  assert.equal(formatNginx(''), '')
  assert.equal(formatNginx('# only a comment\n'), '# only a comment\n')
  const input = 'server {\n  # note\n  add_header X-A "a#b";\n}\n'
  assert.equal(formatNginx(input), input)
})

test('tokenizeNginx does not split regex braces or nginx variables', () => {
  const tokens = tokenizeNginx('location ~ ^/a{1,2}$ { set $x "${host}"; }\n')
  const words = tokens.filter(token => token.type === 'word').map(token => token.value)
  assert.deepEqual(words, ['location', '~', '^/a{1,2}$', 'set', '$x', '"${host}"'])
})

test('parseOutline summarizes server, location and upstream blocks with line ranges', () => {
  const config = `http {
    upstream backend {
        server 127.0.0.1:8080;
    }
    server {
        listen 80;
        listen 443;
        server_name ojbek.me www.ojbek.me;
        location /api {
            proxy_pass http://127.0.0.1:9003;
        }
        location / {
            proxy_pass http://127.0.0.1:443;
        }
    }
}
`
  const outline = parseOutline(config)
  const http = outline[0]
  assert.equal(http.type, 'http')
  assert.equal(http.line, 1)
  assert.equal(http.endLine, 16)
  assert.equal(http.depth, 0)

  const upstream = outline.find(item => item.type === 'upstream')
  assert.equal(upstream.label, 'upstream backend')
  assert.equal(upstream.detail, '→ 127.0.0.1:8080')
  assert.equal(upstream.depth, 1)

  const server = outline.find(item => item.type === 'server')
  assert.equal(server.label, 'server ojbek.me')
  assert.equal(server.detail, '监听 80, 443 · 共 2 个域名')
  assert.equal(server.line, 5)
  assert.equal(server.endLine, 15)

  const locations = outline.filter(item => item.type === 'location')
  assert.equal(locations.length, 2)
  assert.equal(locations[0].label, 'location /api')
  assert.equal(locations[0].detail, 'http://127.0.0.1:9003')
  assert.equal(locations[0].line, 9)
  assert.equal(locations[0].endLine, 11)
  assert.equal(locations[0].depth, 2)
})

test('breadcrumbAt returns the block chain for the cursor line', () => {
  const config = `http {
    server {
        listen 80;
        location /api {
            proxy_pass http://127.0.0.1:9003;
        }
    }
}
`
  const outline = parseOutline(config)
  assert.deepEqual(breadcrumbAt(outline, 1), ['http'])
  assert.deepEqual(breadcrumbAt(outline, 4), ['http', 'server 端口 80', 'location /api'])
  assert.deepEqual(breadcrumbAt(outline, 5), ['http', 'server 端口 80', 'location /api'])
  assert.deepEqual(breadcrumbAt(outline, 99), [])
})

test('parseOutline labels unnamed port-based servers by listen port with root directory summary', () => {
  const config = `http {
    server {
        listen 7000;
        location / { root /home/kxzt/dsjszyy-a; }
    }
    server {
        listen 7001;
        location / { root /home/kxzt/dsjszyy-b; }
    }
    server {
        listen 11001;
        proxy_pass http://127.0.0.1:18080;
    }
}
`
  const servers = parseOutline(config).filter(item => item.type === 'server')
  assert.deepEqual(servers.map(s => [s.label, s.detail]), [
    ['server 端口 7000', '/home/kxzt/dsjszyy-a'],
    ['server 端口 7001', '/home/kxzt/dsjszyy-b'],
    ['server 端口 11001', 'http://127.0.0.1:18080'],
  ])
})

test('buildServerBlock generates reverse proxy and static server blocks', () => {
  const proxy = buildServerBlock({
    serverName: 'example.com www.example.com',
    listen: '80',
    mode: 'proxy',
    proxyTarget: '127.0.0.1:8080',
    websocket: true,
    clientMaxBodySize: '50m',
    comment: '示例站点',
  })
  assert.match(proxy, /^# 示例站点\nserver \{\n    listen 80;\n    server_name example\.com www\.example\.com;\n    client_max_body_size 50m;\n/)
  assert.match(proxy, /proxy_pass http:\/\/127\.0\.0\.1:8080;/)
  assert.match(proxy, /proxy_http_version 1\.1;/)
  assert.match(proxy, /Connection "upgrade";/)

  const staticBlock = buildServerBlock({ serverName: 'static.example.com', listen: '8080', mode: 'static', staticRoot: '/data/www/static', index: 'home.html' })
  assert.match(staticBlock, /root \/data\/www\/static;/)
  assert.match(staticBlock, /try_files \$uri \$uri\/ \/home\.html;/)

  assert.throws(() => buildServerBlock({ serverName: '', mode: 'proxy', proxyTarget: '127.0.0.1:80' }), /请填写域名/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com', listen: '70000', mode: 'proxy', proxyTarget: '127.0.0.1:80' }), /端口/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com', mode: 'proxy', proxyTarget: '' }), /后端地址/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com', mode: 'static', staticRoot: 'relative/dir' }), /绝对路径/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com', mode: 'proxy', proxyTarget: '127.0.0.1:80', clientMaxBodySize: '50MB' }), /上传大小限制/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com # bad', mode: 'proxy', proxyTarget: '127.0.0.1:80' }), /不支持的字符/)
  assert.throws(() => buildServerBlock({ serverName: 'a.com', mode: 'static', staticRoot: '/data/www', index: 'index.html#x' }), /不支持的字符/)
  assert.match(buildServerBlock({ serverName: 'a.com', mode: 'proxy', proxyTarget: '127.0.0.1:80', clientMaxBodySize: '0' }), /client_max_body_size 0;/)
})

test('insertServerBlock puts a site inside http for the main config and appends otherwise', () => {
  const main = `worker_processes auto;
events {
    worker_connections 1024;
}
http {
    include mime.types;
    include conf.d/*.conf;

    server {
        listen 80;
    }
}
`
  const block = 'server {\n    listen 81;\n    server_name new.example.com;\n}\n'
  const result = insertServerBlock(main, block, { main: true })
  assert.equal(result.placement, 'http')
  assert.match(result.text, / {4}server \{\n {8}listen 80;\n {4}\}\n\n {4}server \{\n {8}listen 81;\n {8}server_name new\.example\.com;\n {4}\}\n\}\n$/)
  assert.equal(formatNginx(formatNginx(result.text)), formatNginx(result.text))

  const fragment = 'server {\n    listen 80;\n}\n'
  const appended = insertServerBlock(fragment, block)
  assert.equal(appended.placement, 'end')
  assert.equal(appended.text, `${fragment}\n${block}`)
  const withoutHttp = insertServerBlock('worker_processes auto;\n', block, { main: true })
  assert.equal(withoutHttp.placement, 'end')
})

test('built-in snippets are unique and non-empty', () => {
  const ids = new Set()
  for (const snippet of NGINX_SNIPPETS) {
    assert.ok(snippet.label && snippet.text)
    assert.ok(!ids.has(snippet.id))
    ids.add(snippet.id)
  }
  assert.ok(ids.has('proxy') && ids.has('websocket'))
})

test('blockSnippetEdit inserts below current line with matching indent without splitting statements', () => {
  const doc = 'http {\n    server {\n        server_name example.com;\n        # next\n    }\n}\n'
  // 光标在 server_name 中间（第 3 行），片段应插到该行下方而不是替换光标位置。
  const edit = blockSnippetEdit(doc, 3, 'location /api/ {\n    proxy_pass http://127.0.0.1:8080;\n}\n')
  assert.equal(edit.from, edit.to)
  const next = doc.slice(0, edit.from) + edit.insert + doc.slice(edit.to)
  assert.match(next, /        server_name example\.com;\n        location \/api\/ \{\n            proxy_pass http:\/\/127\.0\.0\.1:8080;\n        \}\n        # next/)

  // 空白行直接填充该缩进。
  const blankDoc = 'server {\n    \n}\n'
  const blankEdit = blockSnippetEdit(blankDoc, 2, 'listen 80;\n')
  const filled = blankDoc.slice(0, blankEdit.from) + blankEdit.insert + blankDoc.slice(blankEdit.to)
  assert.equal(filled, 'server {\n    listen 80;\n}\n')
})
