#!/usr/bin/env bash
set -Eeuo pipefail

# 验收「只修改堆大小时，不丢原有 Spring 配置路径或带空格的参数」：
# 用面板实际使用的 --locked 入口直接调用 app.sh，假 java 记录 argv 后逐项比对。
# 走 --locked 分支是为了不依赖 flock，便于在开发机上运行。
# 通过锁的完整路径、以及参数不被 shell 解释，由 tests/app-smoke.sh 覆盖。

repo_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
test_dir="$(mktemp -d)"
app_dir="${test_dir}/app"
capture="${test_dir}/argv.txt"
pid_file="${app_dir}/run/x.pid"

cleanup() {
    if [[ -f "${pid_file}" ]]; then
        local pid
        pid="$(cat "${pid_file}")"
        pkill -P "${pid}" 2>/dev/null || true
        kill -9 "${pid}" 2>/dev/null || true
    fi
    rm -rf "${test_dir}"
}
trap cleanup EXIT

mkdir -p "${app_dir}/config" "${app_dir}/lib" "${app_dir}/bin"
printf 'server:\n  port: 8080\n' > "${app_dir}/config/application.yml"
: > "${app_dir}/lib/x.jar"
cp "${repo_dir}/app.sh" "${app_dir}/app.sh"

cat > "${app_dir}/bin/java" <<'FAKE_JAVA'
#!/usr/bin/env bash
printf '%s\n' "$@" > "${CAPTURE}"
sleep 2
FAKE_JAVA
chmod +x "${app_dir}/bin/java"

expected="${test_dir}/expected.txt"
cat > "${expected}" <<EOF
-Xms256m
-Dspring.cloud.bootstrap.location=${app_dir}/config/
-jar
lib/x.jar
--spring.config.additional-location=${app_dir}/config/
--spring.profiles.active=prod
--my.arg=hello world
EOF

(
    cd "${app_dir}"
    PATH="${app_dir}/bin:${PATH}" CAPTURE="${capture}" START_WAIT_SECONDS=1 \
        bash app.sh start --locked --launch-args \
            -Xms256m "-Dspring.cloud.bootstrap.location=${app_dir}/config/" \
            "" \
            "--spring.config.additional-location=${app_dir}/config/" \
            --spring.profiles.active=prod "--my.arg=hello world" \
            >/dev/null 2>&1 || true
)

for _ in $(seq 1 50); do
    [[ -s "${capture}" ]] && break
    sleep 0.1
done

if [[ ! -s "${capture}" ]]; then
    printf 'FAIL: java 未被调用，无法核对启动参数\n' >&2
    exit 1
fi
if ! diff -u "${expected}" "${capture}"; then
    printf 'FAIL: 启动参数顺序改变或含空格的参数被拆开\n' >&2
    exit 1
fi
printf 'OK: 启动参数按序保留，含空格的参数未被拆开\n'

# Uploaded JAR extensions are case-insensitive for built-in apps.
mv "${app_dir}/lib/x.jar" "${app_dir}/lib/x.JAR"
: > "${app_dir}/.jarops-upload-test.tmp"
launch="$(bash "${repo_dir}/app.sh" --app-dir "${app_dir}" describe-launch | tr '\0' '\n')"
[[ "${launch}" == *'lib/x.JAR'* ]]
printf 'APP_JAR=lib/x.JAR\n' > "${app_dir}/config/.env"
log_path="$(bash "${repo_dir}/app.sh" --app-dir "${app_dir}" log-path | tr -d '\0')"
[[ "${log_path}" == "${app_dir}/logs/x.log" ]]
printf 'OK: 内置脚本能识别大写 JAR 扩展名，并跳过上传临时文件\n'
