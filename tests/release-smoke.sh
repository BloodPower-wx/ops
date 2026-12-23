#!/usr/bin/env bash
set -euo pipefail
umask 077

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

[[ "$#" == 2 ]] || fail "用法: bash tests/release-smoke.sh <发布包路径> <amd64|arm64>"
archive="$1"
arch="$2"
case "$arch" in
    amd64) machine=x86_64 ;;
    arm64) machine=aarch64 ;;
    *) fail "不支持的架构 $arch" ;;
esac
[[ "$(uname -s)" == Linux && "$(uname -m)" == "$machine" ]] || fail "请在原生 Linux $arch 上运行"
(( EUID != 0 )) || fail "请用非 root 账号运行"

work_dir="$(mktemp -d)"
package_dir="$work_dir/jar-ops-linux-$arch"
cleanup() {
    local result=$?
    if (( result != 0 )) && [[ -f "$package_dir/jar-ops.log" ]]; then
        cat "$package_dir/jar-ops.log" >&2 || true
    fi
    if [[ -f "$package_dir/jar-ops.pid" ]]; then
        "$package_dir/ops.sh" stop || true
    fi
    rm -rf -- "$work_dir"
}
trap cleanup EXIT

tar -xzf "$archive" -C "$work_dir"
cd "$package_dir"
[[ -x ./jar-ops && -x ./ops.sh && -f config.example.yaml ]] || fail "发布包缺少可执行文件或配置示例"
[[ ! -e config.yaml ]] || fail "发布包包含本地配置文件"

port="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
origin="http://127.0.0.1:$port"
password='jar-ops-release-smoke'
sed -e "s/^  listen:.*/  listen: 127.0.0.1:$port/" \
    -e "s/^  password:.*/  password: '$password'/" config.example.yaml > config.yaml
grep -Fxq "  listen: 127.0.0.1:$port" config.yaml || fail "无法设置本地监听地址"

./ops.sh start
./ops.sh status

request=(curl --noproxy '*' --silent --show-error --fail --max-time 5)
"${request[@]}" --retry 5 --retry-connrefused --retry-max-time 15 "$origin/" > "$work_dir/index.html"
entry="$(sed -nE 's@.*<script[^>]* src="(/assets/[^"/]+\.js)".*@\1@p' "$work_dir/index.html")"
[[ -n "$entry" ]] || fail "首页缺少前端入口"
media_type="$("${request[@]}" --output "$work_dir/entry.js" --write-out '%{content_type}' "$origin$entry")"
[[ "$media_type" == *javascript* && -s "$work_dir/entry.js" ]] || fail "无法读取内置前端资源"

"${request[@]}" --cookie-jar "$work_dir/session.cookies" \
    --header "Origin: $origin" --header 'Content-Type: application/json' \
    --data "{\"password\":\"$password\"}" "$origin/api/login" >/dev/null
"${request[@]}" --cookie "$work_dir/session.cookies" "$origin/api/groups" |
    python3 -c 'import json, sys; sys.exit(0 if json.load(sys.stdin) == {"groups": []} else "预期获取空的应用分组列表")'
[[ -s data/jar-ops.db ]] || fail "未创建 SQLite 数据库"
runtime_scripts=(data/.jar-ops-runtime/app-*.sh)
[[ "${#runtime_scripts[@]}" == 1 && -s "${runtime_scripts[0]}" ]] || fail "未安装内置启停脚本"
bash -n "${runtime_scripts[0]}"

./ops.sh stop
if ./ops.sh status; then
    fail "停止后面板仍在运行"
else
    [[ "$?" == 3 && ! -e jar-ops.pid ]] || fail "停止后面板状态异常"
fi
printf 'OK: Linux %s 发布包通过启停、前端资源、登录及数据目录检查\n' "$arch"
