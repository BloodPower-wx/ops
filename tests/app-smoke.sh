#!/usr/bin/env bash
set -Eeuo pipefail

repo_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
test_dir="$(mktemp -d)"
stop_pid=""
started_pid_file="${test_dir}/started.pid"
health_pid_file="${test_dir}/health.pid"

cleanup() {
    if [[ -n "${stop_pid}" ]]; then
        kill -9 "${stop_pid}" 2>/dev/null || true
        wait "${stop_pid}" 2>/dev/null || true
    fi
    if [[ -f "${started_pid_file}" ]]; then
        kill -9 "$(cat "${started_pid_file}")" 2>/dev/null || true
    fi
    if [[ -f "${health_pid_file}" ]]; then
        kill -9 "$(cat "${health_pid_file}")" 2>/dev/null || true
    fi
    rm -rf "${test_dir}"
}
trap cleanup EXIT

service_dir="${test_dir}/orders"
mkdir -p "${service_dir}/config" "${service_dir}/bin" "${service_dir}/logs" "${service_dir}/run" "${test_dir}/mock-bin"
cp "${repo_dir}/app.sh" "${service_dir}/app.sh"
touch "${service_dir}/app.jar"
touch "${service_dir}/config/application.yml"

cat > "${service_dir}/bin/java" <<'JAVA'
#!/usr/bin/env bash
echo "$$" > "$STARTED_PID_FILE"
exec /bin/sleep 30
JAVA
chmod +x "${service_dir}/bin/java"

cat > "${test_dir}/mock-bin/ps" <<'PS'
#!/usr/bin/env bash
if [[ "$1" == "-p" && "$3" == "-o" && "$4" == "args=" ]]; then
    if [[ "$2" == "$MOCK_STOP_PID" ]]; then
        echo "java -jar app.jar"
        exit 0
    fi
    if [[ -f "$STARTED_PID_FILE" && "$2" == "$(cat "$STARTED_PID_FILE")" ]]; then
        echo "java -Dspring.cloud.bootstrap.location=config -jar app.jar"
        exit 0
    fi
    if [[ -n "$HEALTH_PID_FILE" ]]; then
        for attempt in {1..20}; do
            if [[ -f "$HEALTH_PID_FILE" && "$2" == "$(head -n 1 "$HEALTH_PID_FILE")" ]]; then
                echo "java -Xms32m -Xmx64m -jar app.jar"
                exit 0
            fi
            /bin/sleep 0.05
        done
    fi
fi
exec /bin/ps "$@"
PS
chmod +x "${test_dir}/mock-bin/ps"

cat > "${test_dir}/mock-bin/pgrep" <<'PGREP'
#!/usr/bin/env bash
[[ "${MOCK_NO_PGREP:-false}" == "true" ]] && exit 1
if [[ "$1" == "-f" && "$2" == "java" ]]; then
    echo "$MOCK_STOP_PID"
    exit 0
fi
exit 1
PGREP
chmod +x "${test_dir}/mock-bin/pgrep"

cat > "${test_dir}/mock-bin/flock" <<'FLOCK'
#!/usr/bin/env bash
[[ "$1" == "-o" ]] && shift
[[ "$1" == "-n" ]] && shift
shift
exec "$@"
FLOCK
chmod +x "${test_dir}/mock-bin/flock"

(
    trap '' TERM
    while :; do
        /bin/sleep 1
    done
) &
stop_pid=$!
echo "${stop_pid}" > "${service_dir}/run/app.pid"
proc_root="${test_dir}/proc"
mkdir -p "${proc_root}/${stop_pid}"
printf 'java\0-jar\0app.jar\0' > "${proc_root}/${stop_pid}/cmdline"
ln -s "${service_dir}" "${proc_root}/${stop_pid}/cwd"

restart_output_file="${test_dir}/relative-restart.out"
if (cd "${test_dir}" && env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_STOP_PID="${stop_pid}" \
    STARTED_PID_FILE="${started_pid_file}" \
    APP_PROC_ROOT="${proc_root}" \
    JAVA_HOME="${service_dir}" \
    APP_JAR="app.jar" \
    STOP_WAIT_SECONDS=0 \
    FORCE_KILL=false \
    ENABLE_PORT_CHECK=false \
    START_WAIT_SECONDS=1 \
    /bin/bash orders/app.sh restart > "${restart_output_file}" 2>&1); then
    echo "FAIL: restart succeeded after stop failed"
    exit 1
fi

if [[ -e "${started_pid_file}" ]]; then
    echo "FAIL: restart started the app after stop failed"
    exit 1
fi

if ! grep -qF -- "应用停止失败，取消重启" "${restart_output_file}"; then
    echo "FAIL: relative script invocation did not re-enter the full restart flow"
    cat "${restart_output_file}"
    exit 1
fi

echo "PASS: restart reports failure when stop fails"

rm -f "${service_dir}/run/app.pid"
missing_pid_output="${test_dir}/missing-pid.out"
if env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_STOP_PID="${stop_pid}" \
    STARTED_PID_FILE="${started_pid_file}" \
    APP_PROC_ROOT="${proc_root}" \
    JAVA_HOME="${service_dir}" \
    APP_JAR=app.jar \
    STOP_WAIT_SECONDS=0 \
    FORCE_KILL=false \
    ENABLE_PORT_CHECK=false \
    START_WAIT_SECONDS=1 \
    /bin/bash "${service_dir}/app.sh" start > "${missing_pid_output}" 2>&1; then
    echo "FAIL: start launched a duplicate when the PID file was missing"
    cat "${missing_pid_output}"
    exit 1
fi

if [[ -e "${started_pid_file}" ]]; then
    echo "FAIL: start ignored a matching process without a PID file"
    exit 1
fi

echo "PASS: start blocks duplicates when the PID file is missing"
echo "${stop_pid}" > "${service_dir}/run/app.pid"

running_output="$(env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_STOP_PID="${stop_pid}" \
    STARTED_PID_FILE="${started_pid_file}" \
    APP_PROC_ROOT="${proc_root}" \
    JAVA_HOME="${service_dir}" \
    APP_JAR=app.jar \
    /bin/bash "${service_dir}/app.sh" status --json 2>/dev/null)"
if [[ "${running_output}" != "{\"status\":\"running\",\"pid\":${stop_pid}}" ]]; then
    echo "FAIL: status --json did not return the running state"
    echo "Got: ${running_output}"
    exit 1
fi
echo "PASS: status --json returns a verified running PID"

status_dir="${test_dir}/status-check"
mkdir -p "${status_dir}"
cp "${repo_dir}/app.sh" "${status_dir}/app.sh"
touch "${status_dir}/app.jar"

status_output="$(APP_JAR=app.jar /bin/bash "${status_dir}/app.sh" status --json 2>/dev/null)"
if [[ "${status_output}" != '{"status":"stopped","pid":null}' ]]; then
    echo "FAIL: status --json did not return the stopped state"
    echo "Got: ${status_output}"
    exit 1
fi

if [[ -e "${status_dir}/run" || -e "${status_dir}/logs" ]]; then
    echo "FAIL: status --json created runtime directories"
    exit 1
fi

echo "PASS: status --json is quiet and read-only for a stopped app"

same_name_dir="${test_dir}/same-name"
same_name_proc="${test_dir}/same-name-proc"
mkdir -p "${same_name_dir}/run" "${same_name_dir}/config" "${same_name_proc}/${stop_pid}"
touch "${same_name_dir}/app.jar"
echo "${stop_pid}" > "${same_name_dir}/run/app.pid"
printf 'java\0-jar\0app.jar\0' > "${same_name_proc}/${stop_pid}/cmdline"
ln -s "${same_name_dir}" "${same_name_proc}/${stop_pid}/cwd"

same_name_output="$(APP_JAR=app.jar APP_PROC_ROOT="${same_name_proc}" /bin/bash "${same_name_dir}/../orders/app.sh" status --json 2>/dev/null)"
if [[ "${same_name_output}" != '{"status":"unknown","pid":null}' ]]; then
    echo "FAIL: same-named JAR in another directory was treated as this app"
    echo "Got: ${same_name_output}"
    exit 1
fi

echo "PASS: process identity includes the JAR directory"

unverified_output="$(env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_STOP_PID="${stop_pid}" \
    APP_PROC_ROOT="${test_dir}/missing-proc" \
    JAVA_HOME="${service_dir}" \
    APP_JAR=app.jar \
    /bin/bash "${service_dir}/app.sh" status --json 2>/dev/null)"
if [[ "${unverified_output}" != '{"status":"unknown","pid":null}' ]]; then
    echo "FAIL: status --json trusted a basename when process cwd was unavailable"
    echo "Got: ${unverified_output}"
    exit 1
fi
echo "PASS: process identity stays unknown without readable proc data"

stale_dir="${test_dir}/stale-pid"
mkdir -p "${stale_dir}/run"
cp "${repo_dir}/app.sh" "${stale_dir}/app.sh"
touch "${stale_dir}/app.jar"
printf '99999999\n' > "${stale_dir}/run/app.pid"
stale_pid_output="$(env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_NO_PGREP=true \
    APP_PROC_ROOT="${test_dir}/missing-proc" \
    APP_JAR=app.jar \
    /bin/bash "${stale_dir}/app.sh" status --json 2>/dev/null)"
if [[ "${stale_pid_output}" != '{"status":"stopped","pid":null}' ]]; then
    echo "FAIL: status --json did not classify a dead PID as stopped"
    echo "Got: ${stale_pid_output}"
    exit 1
fi
if [[ "$(cat "${stale_dir}/run/app.pid")" != 99999999 ]]; then
    echo "FAIL: status --json rewrote the stale PID file"
    exit 1
fi
echo "PASS: dead PID is reported stopped without rewriting the PID file"

health_dir="${test_dir}/health-check"
mkdir -p "${health_dir}/config" "${health_dir}/bin" "${health_dir}/logs" "${health_dir}/run" "${test_dir}/health-proc"
cp "${repo_dir}/app.sh" "${health_dir}/app.sh"
touch "${health_dir}/app.jar" "${health_dir}/config/application.yml"
cat > "${health_dir}/config/.env" <<ENV
APP_JAR=app.jar
JAVA_HOME=${health_dir}
JAVA_OPTS=-Xms32m -Xmx64m
HEALTHCHECK_URL=http://127.0.0.1:1/actuator/health
START_WAIT_SECONDS=1
STOP_WAIT_SECONDS=0
FORCE_KILL=false
ENABLE_PORT_CHECK=false
LOG_ROTATION_MODE=external
LOG_ROTATE_SIZE=1
ENV
printf 'previous log entry\n' > "${health_dir}/logs/app.log"

cat > "${health_dir}/bin/java" <<'JAVA'
#!/usr/bin/env bash
echo "$$" >> "$HEALTH_PID_FILE"
mkdir -p "$APP_PROC_ROOT/$$"
printf 'java\0' > "$APP_PROC_ROOT/$$/cmdline"
for arg in "$@"; do
    printf '%s\0' "$arg" >> "$APP_PROC_ROOT/$$/cmdline"
done
ln -s "$PWD" "$APP_PROC_ROOT/$$/cwd"
echo "$*" >> "$JAVA_ARGS_FILE"
exec /bin/sleep 30
JAVA
chmod +x "${health_dir}/bin/java"

start_output_file="${test_dir}/health-start.out"
if env \
    HEALTH_PID_FILE="${health_pid_file}" \
    JAVA_ARGS_FILE="${test_dir}/java-args.txt" \
    APP_PROC_ROOT="${test_dir}/health-proc" \
    PATH="${test_dir}/mock-bin:${PATH}" \
    /bin/bash "${health_dir}/app.sh" start > "${start_output_file}" 2>&1; then
    echo "FAIL: start succeeded when the health check stayed down"
    exit 1
fi

if [[ ! -f "${health_dir}/run/app.pid" ]]; then
    echo "FAIL: start returned before writing a PID"
    cat "${start_output_file}"
    cat "${health_dir}/logs/app.log"
    cat "${health_pid_file}" 2>/dev/null || true
    exit 1
fi

saved_pid="$(cat "${health_dir}/run/app.pid")"
if [[ "${saved_pid}" != "$(head -n 1 "${health_pid_file}")" ]]; then
    echo "FAIL: startup timeout discarded the still-running process PID"
    exit 1
fi

if env \
    HEALTH_PID_FILE="${health_pid_file}" \
    JAVA_ARGS_FILE="${test_dir}/java-args.txt" \
    APP_PROC_ROOT="${test_dir}/health-proc" \
    PATH="${test_dir}/mock-bin:${PATH}" \
    /bin/bash "${health_dir}/app.sh" start > "${test_dir}/health-retry.out" 2>&1; then
    echo "FAIL: start retry treated an unhealthy process as ready"
    exit 1
fi

if [[ "$(wc -l < "${health_pid_file}" | tr -d '[:space:]')" != "1" ]]; then
    echo "FAIL: start retry launched a duplicate process"
    exit 1
fi

if ! grep -qF -- '-Xms32m -Xmx64m' "${test_dir}/java-args.txt"; then
    echo "FAIL: JAVA_OPTS from .env was not passed to Java"
    exit 1
fi

if [[ ! -f "${health_dir}/logs/app.log" ]] || ! grep -qF -- "previous log entry" "${health_dir}/logs/app.log" || compgen -G "${health_dir}/logs/app.log.*.bak" >/dev/null; then
    echo "FAIL: external daily rotation conflicted with app.sh startup rotation"
    exit 1
fi

echo "PASS: startup timeout keeps the PID and retry avoids duplicate launch"
echo "PASS: JAVA_OPTS from .env reaches the Java command"

pid_reuse_bin="${test_dir}/pid-reuse-bin"
mkdir -p "${pid_reuse_bin}"
cat > "${pid_reuse_bin}/sleep" <<'SLEEP'
#!/usr/bin/env bash
printf 'unrelated-process\0' > "${MOCK_CMDLINE}"
SLEEP
chmod +x "${pid_reuse_bin}/sleep"

if env \
    PATH="${pid_reuse_bin}:${test_dir}/mock-bin:${PATH}" \
    APP_PROC_ROOT="${proc_root}" \
    MOCK_CMDLINE="${proc_root}/${stop_pid}/cmdline" \
    STOP_WAIT_SECONDS=1 \
    FORCE_KILL=true \
    /bin/bash "${service_dir}/app.sh" stop > "${test_dir}/pid-reuse.out" 2>&1; then
    echo "FAIL: stop reported success after losing the PID's identity"
    cat "${test_dir}/pid-reuse.out"
    exit 1
fi
if ! kill -0 "${stop_pid}" 2>/dev/null || [[ "$(cat "${service_dir}/run/app.pid")" != "${stop_pid}" ]]; then
    echo "FAIL: stop killed an unverified process or discarded its PID"
    exit 1
fi
echo "PASS: stop preserves a live PID whose identity changes before SIGKILL"

exit_bin="${test_dir}/exiting-bin"
exit_state="${test_dir}/exiting-state"
mkdir -p "${exit_bin}"
printf 'java\0-jar\0app.jar\0' > "${proc_root}/${stop_pid}/cmdline"
printf 'R\n' > "${exit_state}"
cat > "${exit_bin}/sleep" <<'SLEEP'
#!/usr/bin/env bash
if [[ -s "$MOCK_CMDLINE" ]]; then
    : > "$MOCK_CMDLINE"
else
    printf 'Z\n' > "$MOCK_EXIT_STATE"
fi
SLEEP
cat > "${exit_bin}/ps" <<'PS'
#!/usr/bin/env bash
if [[ "$1" == "-p" && "$2" == "$MOCK_STOP_PID" && "$4" == "stat=" ]]; then
    cat "$MOCK_EXIT_STATE"
else
    exec /bin/ps "$@"
fi
PS
chmod +x "${exit_bin}/sleep" "${exit_bin}/ps"

if ! env \
    PATH="${exit_bin}:${test_dir}/mock-bin:${PATH}" \
    APP_PROC_ROOT="${proc_root}" \
    MOCK_STOP_PID="${stop_pid}" \
    MOCK_CMDLINE="${proc_root}/${stop_pid}/cmdline" \
    MOCK_EXIT_STATE="${exit_state}" \
    STOP_WAIT_SECONDS=3 \
    FORCE_KILL=false \
    /bin/bash "${service_dir}/app.sh" stop > "${test_dir}/exiting-stop.out" 2>&1; then
    echo "FAIL: stop stopped waiting when the exiting process lost its command line"
    cat "${test_dir}/exiting-stop.out"
    exit 1
fi
if [[ -e "${service_dir}/run/app.pid" || "$(cat "${exit_state}")" != "Z" ]]; then
    echo "FAIL: stop did not wait for confirmed exit before removing the PID file"
    exit 1
fi
echo "PASS: stop waits for confirmed exit when the command line disappears first"

cat > "${test_dir}/mock-bin/ss" <<'SS'
#!/usr/bin/env bash
printf 'LISTEN 0 128 0.0.0.0:18080 0.0.0.0:*\n'
awk 'BEGIN { for (i = 0; i < 100000; i++) print "LISTEN 0 128 0.0.0.0:18081 0.0.0.0:*" }'
SS
chmod +x "${test_dir}/mock-bin/ss"
mkdir -p "${status_dir}/config"
touch "${status_dir}/config/application.yml"

if env \
    PATH="${test_dir}/mock-bin:${PATH}" \
    JAVA_HOME="${service_dir}" \
    STARTED_PID_FILE="${started_pid_file}" \
    MOCK_NO_PGREP=true \
    APP_PROC_ROOT="${test_dir}/missing-proc" \
    APP_PORT=18080 \
    ENABLE_PORT_CHECK=true \
    START_WAIT_SECONDS=1 \
    /bin/bash "${status_dir}/app.sh" start > "${test_dir}/occupied-port.out" 2>&1; then
    echo "FAIL: start succeeded with an occupied port"
    exit 1
fi
if [[ -e "${started_pid_file}" ]] || ! grep -qF -- '端口 18080 已被占用' "${test_dir}/occupied-port.out"; then
    echo "FAIL: start missed a listening port in a large socket list"
    cat "${test_dir}/occupied-port.out"
    exit 1
fi
echo "PASS: start detects a listening port in a large socket list"

shared_dir="${test_dir}/shared script"
shared_apps="${test_dir}/shared apps"
mkdir -p "${shared_dir}" "${shared_apps}/api/config" "${shared_apps}/worker/config"
cp "${repo_dir}/app.sh" "${shared_dir}/app.sh"
touch "${shared_apps}/api/app.jar" "${shared_apps}/worker/app.jar" \
    "${shared_apps}/api/config/application.yml" "${shared_apps}/worker/config/application.yml"
for directory in "${shared_apps}/api" "${shared_apps}/worker"; do
    if ! /bin/bash "${shared_dir}/app.sh" --app-dir "${directory}" check; then
        echo "FAIL: shared script did not check the application directory"
        exit 1
    fi
done
echo "PASS: shared script validates both application directories"

lib_app="${shared_apps}/lib-only"
mkdir -p "${lib_app}/lib" "${lib_app}/config" "${lib_app}/run"
touch "${lib_app}/lib/app.jar" "${lib_app}/config/application.yml"
if ! /bin/bash "${shared_dir}/app.sh" --app-dir "${lib_app}" check; then
    echo "FAIL: shared script did not find a JAR in lib/"
    exit 1
fi

lib_proc="${test_dir}/lib-proc"
mkdir -p "${lib_proc}/${stop_pid}"
printf 'java\0-jar\0lib/app.jar\0' > "${lib_proc}/${stop_pid}/cmdline"
ln -s "${lib_app}" "${lib_proc}/${stop_pid}/cwd"
printf '%s\n' "${stop_pid}" > "${lib_app}/run/app.pid"
lib_status="$(APP_PROC_ROOT="${lib_proc}" /bin/bash "${shared_dir}/app.sh" --app-dir "${lib_app}" status --json)"
[[ "${lib_status}" == "{\"status\":\"running\",\"pid\":${stop_pid}}" ]]

touch "${lib_app}/lib/worker.jar" "${lib_app}/root.jar"
/bin/bash "${shared_dir}/app.sh" --app-dir "${lib_app}" check
rm "${lib_app}/root.jar"
if /bin/bash "${shared_dir}/app.sh" --app-dir "${lib_app}" check >"${test_dir}/lib-check.out" 2>&1; then
    echo "FAIL: shared script guessed a JAR when lib/ had multiple candidates"
    exit 1
fi
grep -qF -- 'lib/worker.jar' "${test_dir}/lib-check.out"
printf 'APP_JAR=lib/app.jar\n' > "${lib_app}/config/.env"
touch "${lib_app}/root.jar"
lib_status="$(APP_PROC_ROOT="${lib_proc}" /bin/bash "${shared_dir}/app.sh" --app-dir "${lib_app}" status --json)"
[[ "${lib_status}" == "{\"status\":\"running\",\"pid\":${stop_pid}}" ]]
echo "PASS: lib/ fallback preserves process identity, root priority and explicit JAR selection"

env PATH="${test_dir}/mock-bin:${PATH}" \
    MOCK_NO_PGREP=true \
    HEALTH_PID_FILE="${started_pid_file}" \
    JAVA_ARGS_FILE="${test_dir}/override-args.txt" \
    APP_PROC_ROOT="${test_dir}/health-proc" \
    JAVA_HOME="${health_dir}" \
    JAVA_OPTS=-Xmx64m \
    START_WAIT_SECONDS=2 \
    /bin/bash "${shared_dir}/app.sh" --app-dir "${shared_apps}/api" start \
    --launch-args '-Dlabel=Orders API' '' '--server.port=18084' '--message=$(touch should-not-exist)'
override_pid="$(cat "${started_pid_file}")"
printf '%s\0' java '-Dlabel=Orders API' -jar app.jar '--server.port=18084' '--message=$(touch should-not-exist)' > "${test_dir}/expected-args"
cmp "${test_dir}/expected-args" "${test_dir}/health-proc/${override_pid}/cmdline"
[[ ! -e "${shared_apps}/api/should-not-exist" ]]
echo "PASS: managed launch arguments replace defaults and reach Java as literal tokens through the operation lock"
