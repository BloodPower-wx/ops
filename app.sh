#!/usr/bin/env bash
set -Eeuo pipefail

# ==============================
# Java 应用管理脚本（可落地 v2.1）
#
# 用法:
#   ./app.sh start
#   ./app.sh stop
#   ./app.sh restart
#   ./app.sh status
#   ./app.sh logs [n]
#   ./app.sh help
#
# 说明:
#   1. .env 仅支持简单 KEY=value
#   2. 不支持 shell 表达式 / 命令替换 / export / 行尾注释
#   3. JAVA_OPTS 按空格分词，不支持参数值中带空格
#   4. 兼容较老 bash，不使用 local -n
# ==============================

# ---------- 基础路径 ----------
SCRIPT_PATH="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
SHARED_APP_DIR=""
if [[ "${1:-}" == "--app-dir" ]]; then
    if [[ "${2:-}" != /* || ! -d "${2}" ]]; then
        echo "应用目录必须是存在的绝对路径" >&2
        exit 1
    fi
    SHARED_APP_DIR="$(cd -P -- "${2}" && pwd)"
    shift 2
fi
BASE_DIR="${SHARED_APP_DIR:-$(dirname "${SCRIPT_PATH}")}"
cd "${BASE_DIR}"

CONFIG_DIR="${BASE_DIR}/config"
LOG_DIR="${BASE_DIR}/logs"
RUN_DIR="${BASE_DIR}/run"
LIFECYCLE_LOCK="run/.jar-ops-lifecycle.lock"

# ---------- 默认配置 ----------
APP_NAME=""
JAR_FILE=""
PID_FILE=""
LOG_FILE=""

JAVA_CMD="java"
JAVA_HOME="${JAVA_HOME:-}"
JAVA_OPTS_STRING="${JAVA_OPTS:-}"
SPRING_PROFILE="${SPRING_PROFILE:-}"
APP_PORT="${APP_PORT:-}"
START_WAIT_SECONDS="${START_WAIT_SECONDS:-15}"
STOP_WAIT_SECONDS="${STOP_WAIT_SECONDS:-30}"
FORCE_KILL="${FORCE_KILL:-true}"
ENABLE_PORT_CHECK="${ENABLE_PORT_CHECK:-true}"
APP_JAR="${APP_JAR:-}"
HEALTHCHECK_URL="${HEALTHCHECK_URL:-}"

# 日志轮转阈值，默认 1GB
LOG_ROTATE_SIZE="${LOG_ROTATE_SIZE:-1073741824}"
LOG_ROTATION_MODE="${LOG_ROTATION_MODE:-startup-size}"

# 启动命令数组
CMD_ARR=()
LAUNCH_OVERRIDE=false
PANEL_JVM_ARGS=()
PANEL_APP_ARGS=()
EXPECTED_JAR_PATH=""
EXPECTED_JAR_SHA256=""

# ---------- 通用输出 ----------
timestamp() {
    date '+%Y-%m-%d %H:%M:%S'
}

log() {
    echo "[$(timestamp)] $*"
}

warn() {
    echo "[$(timestamp)] [WARN] $*" >&2
}

err() {
    echo "[$(timestamp)] [ERROR] $*" >&2
}

die() {
    err "$*"
    exit 1
}

usage() {
    cat <<EOF
用法: $0 [--app-dir <绝对路径>] {start|stop|restart|status|check|logs|log-path|help}

命令:
  start       启动应用
  stop        停止应用
  restart     重启应用
  status      查看状态
  check       检查 JAR 和配置文件
  logs [n]    查看日志，默认最后100行并持续跟踪
  log-path    输出当前 JAR 的日志路径（以 NUL 结束）
  help        显示帮助

目录约定:
  JAR所在目录: ${BASE_DIR}（根目录没有 JAR 时查找 lib/）
  配置目录   : ${CONFIG_DIR}
  日志目录   : ${LOG_DIR}
  运行目录   : ${RUN_DIR}

支持的配置文件:
  ${CONFIG_DIR}/application.yml
  ${CONFIG_DIR}/application.yaml
  ${CONFIG_DIR}/application.properties
  ${CONFIG_DIR}/bootstrap.yml
  ${CONFIG_DIR}/bootstrap.yaml

支持的 .env 文件:
  ${CONFIG_DIR}/.env

.env 规则:
  - 仅支持 KEY=value
  - 支持空行
  - 支持整行注释: # comment
  - 不支持 export KEY=value
  - 不支持 shell 表达式
  - 不支持行尾注释
  - 不支持多行值
  - JAVA_OPTS 按空格切分，不支持参数值中带空格

.env 示例:
  APP_JAR=app.jar
  JAVA_HOME=/usr/local/jdk
  JAVA_OPTS=-Xms512m -Xmx1024m -XX:+UseG1GC -Dfile.encoding=UTF-8
  SPRING_PROFILE=prod
  APP_PORT=8080
  START_WAIT_SECONDS=20
  STOP_WAIT_SECONDS=40
  FORCE_KILL=true
  ENABLE_PORT_CHECK=true
  HEALTHCHECK_URL=http://127.0.0.1:8080/actuator/health
  LOG_ROTATE_SIZE=1073741824
  LOG_ROTATION_MODE=startup-size
EOF
}

# ---------- 布尔值规范化 ----------
normalize_bool() {
    local val="${1:-}"
    case "$(printf '%s' "${val}" | tr '[:upper:]' '[:lower:]')" in
        true|1|yes|y|on) echo "true" ;;
        false|0|no|n|off) echo "false" ;;
        *) echo "${val}" ;;
    esac
}

# ---------- 安全加载 .env ----------
load_env() {
    local env_file="${CONFIG_DIR}/.env"
    [[ -f "${env_file}" ]] || return 0

    if [[ "${1:-}" != "quiet" ]]; then
        log "加载环境配置: ${env_file}"
    fi

    local line var_name var_value line_no
    line_no=0

    while IFS= read -r line || [[ -n "${line}" ]]; do
        line_no=$((line_no + 1))

        # 去除首尾空白
        line="$(printf '%s' "${line}" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')"

        [[ -z "${line}" ]] && continue
        [[ "${line}" =~ ^# ]] && continue

        if [[ ! "${line}" =~ ^[a-zA-Z_][a-zA-Z0-9_]*=.*$ ]]; then
            warn ".env 第 ${line_no} 行格式无效，已跳过: ${line}"
            continue
        fi

        var_name="${line%%=*}"
        var_value="${line#*=}"

        if [[ -n "${SHARED_APP_DIR}" ]]; then
            # Shared mode takes its working paths from the command line.
            case "${var_name}" in
                APP_JAR|JAVA_HOME|JAVA_OPTS|SPRING_PROFILE|APP_PORT|HEALTHCHECK_URL|\
                START_WAIT_SECONDS|STOP_WAIT_SECONDS|FORCE_KILL|ENABLE_PORT_CHECK|\
                LOG_ROTATE_SIZE|LOG_ROTATION_MODE) ;;
                *) continue ;;
            esac
        fi

        # 仅去掉整体包裹的单/双引号
        if [[ "${var_value}" =~ ^\".*\"$ ]]; then
            var_value="${var_value#\"}"
            var_value="${var_value%\"}"
        elif [[ "${var_value}" =~ ^\'.*\'$ ]]; then
            var_value="${var_value#\'}"
            var_value="${var_value%\'}"
        fi

        printf -v "${var_name}" '%s' "${var_value}"
    done < "${env_file}"
}

# ---------- 参数规范化 ----------
normalize_config() {
    if [[ -n "${JAVA_HOME}" ]]; then
        JAVA_CMD="${JAVA_HOME}/bin/java"
    fi

    FORCE_KILL="$(normalize_bool "${FORCE_KILL}")"
    ENABLE_PORT_CHECK="$(normalize_bool "${ENABLE_PORT_CHECK}")"

    [[ "${START_WAIT_SECONDS}" =~ ^[0-9]+$ ]] || die "START_WAIT_SECONDS 必须为数字"
    [[ "${STOP_WAIT_SECONDS}" =~ ^[0-9]+$ ]] || die "STOP_WAIT_SECONDS 必须为数字"
    [[ "${LOG_ROTATE_SIZE}" =~ ^[0-9]+$ ]] || die "LOG_ROTATE_SIZE 必须为数字"
    case "${LOG_ROTATION_MODE}" in
        startup-size|external) ;;
        *) die "LOG_ROTATION_MODE 必须是 startup-size 或 external" ;;
    esac

    if [[ -n "${APP_PORT}" ]]; then
        [[ "${APP_PORT}" =~ ^[0-9]+$ ]] || die "APP_PORT 必须为数字"
        (( APP_PORT >= 1 && APP_PORT <= 65535 )) || die "APP_PORT 超出范围: ${APP_PORT}"
    fi
}

# ---------- 检查命令 ----------
check_dependencies() {
    command -v "${JAVA_CMD}" >/dev/null 2>&1 || die "未找到 Java 可执行文件: ${JAVA_CMD}"

    if [[ -n "${HEALTHCHECK_URL}" ]]; then
        command -v curl >/dev/null 2>&1 || warn "未找到 curl，健康检查 URL 将不可用"
    fi

    if [[ "${ENABLE_PORT_CHECK}" == "true" ]] && [[ -n "${APP_PORT}" ]]; then
        if ! command -v ss >/dev/null 2>&1 && ! command -v netstat >/dev/null 2>&1; then
            warn "未找到 ss/netstat，将跳过端口检查"
            ENABLE_PORT_CHECK="false"
        fi
    fi
}

# ---------- 检查配置文件 ----------
check_config() {
    if [[ ! -f "${CONFIG_DIR}/application.yml" ]] && \
       [[ ! -f "${CONFIG_DIR}/application.yaml" ]] && \
       [[ ! -f "${CONFIG_DIR}/application.properties" ]] && \
       [[ ! -f "${CONFIG_DIR}/bootstrap.yml" ]] && \
       [[ ! -f "${CONFIG_DIR}/bootstrap.yaml" ]]; then
        die "未找到配置文件，请将 application.yml / application.yaml / application.properties / bootstrap.yml / bootstrap.yaml 放到 ${CONFIG_DIR}"
    fi
}

# ---------- 检测 jar ----------
detect_jar() {
    if [[ -n "${APP_JAR}" ]]; then
        if [[ -n "${SHARED_APP_DIR}" ]] && [[ "${APP_JAR}" == /* || "/${APP_JAR}/" == */../* || "${APP_JAR}" != *.[jJ][aA][rR] ]]; then
            die "APP_JAR 必须是应用目录内的相对 .jar 路径"
        fi
        [[ -f "${BASE_DIR}/${APP_JAR}" ]] || die "指定的 APP_JAR 不存在: ${BASE_DIR}/${APP_JAR}"
        JAR_FILE="${APP_JAR}"
    else
        local f jar_glob='*.jar'
        local -a jars=()
        if [[ -n "${SHARED_APP_DIR}" ]]; then jar_glob='*.[jJ][aA][rR]'; fi
        shopt -s nullglob
        for f in "${BASE_DIR}"/${jar_glob}; do
            if [[ -f "$f" ]]; then jars+=("$f"); fi
        done
        if [[ ${#jars[@]} -eq 0 ]]; then
            for f in "${BASE_DIR}"/lib/${jar_glob}; do
                if [[ -f "$f" ]]; then jars+=("$f"); fi
            done
        fi
        shopt -u nullglob

        if [[ ${#jars[@]} -eq 0 ]]; then
            die "应用目录及其 lib/ 中均未找到 .jar 文件: ${BASE_DIR}"
        elif [[ ${#jars[@]} -gt 1 ]]; then
            err "找到多个 .jar 文件，请通过 config/.env 中 APP_JAR 指定相对路径："
            for f in "${jars[@]}"; do
                echo "  - ${f#"${BASE_DIR}/"}"
            done
            exit 1
        else
            JAR_FILE="${jars[0]#"${BASE_DIR}/"}"
        fi
    fi

    if [[ -n "${SHARED_APP_DIR}" && ( ! -f "${JAR_FILE}" || ! -r "${JAR_FILE}" ) ]]; then
        die "JAR 文件不可读取: ${JAR_FILE}"
    fi

    if [[ -n "${SHARED_APP_DIR}" ]]; then
        APP_NAME="${JAR_FILE##*/}"
        if [[ "${APP_NAME}" == ?*.[jJ][aA][rR] ]]; then APP_NAME="${APP_NAME%.[jJ][aA][rR]}"; fi
    else
        APP_NAME="$(basename "${JAR_FILE}" .jar)"
    fi
    PID_FILE="${RUN_DIR}/${APP_NAME}.pid"
    LOG_FILE="${LOG_DIR}/${APP_NAME}.log"

    if [[ "${1:-}" != "quiet" ]]; then
        log "应用名: ${APP_NAME}"
        log "JAR文件: ${JAR_FILE}"
        log "PID文件: ${PID_FILE}"
        log "日志文件: ${LOG_FILE}"
    fi
}

# ---------- 日志轮转 ----------
rotate_log() {
    [[ "${LOG_ROTATION_MODE}" == "external" ]] && return 0
    [[ -f "${LOG_FILE}" ]] || return 0

    local size
    size="$(stat -c%s "${LOG_FILE}" 2>/dev/null || stat -f%z "${LOG_FILE}" 2>/dev/null || echo "0")"

    if [[ "${size}" =~ ^[0-9]+$ ]] && [[ "${size}" -gt "${LOG_ROTATE_SIZE}" ]]; then
        local backup="${LOG_FILE}.$(date +%Y%m%d%H%M%S).bak"
        mv "${LOG_FILE}" "${backup}"
        log "日志已轮转: ${backup}"
    fi
}

# ---------- 读取 PID ----------
read_pid() {
    [[ -f "${PID_FILE}" ]] || return 1

    local pid
    pid="$(tr -d '[:space:]' < "${PID_FILE}")"
    [[ -n "${pid}" ]] || return 1
    [[ "${pid}" =~ ^[0-9]+$ ]] || return 1

    echo "${pid}"
}

# ---------- 获取进程命令行 ----------
get_pid_args() {
    local pid="$1"
    ps -p "${pid}" -o args= 2>/dev/null || true
}

# ---------- 判断 PID 是否属于目标应用 ----------
is_target_pid() {
    local pid="$1"
    [[ -n "${pid}" ]] || return 1
    [[ "${pid}" =~ ^[0-9]+$ ]] || return 1

    kill -0 "${pid}" 2>/dev/null || return 1

    local proc_root proc_dir executable jar_arg working_dir target_dir process_dir target_path process_path args
    proc_root="${APP_PROC_ROOT:-/proc}"
    proc_dir="${proc_root}/${pid}"

    if [[ -r "${proc_dir}/cmdline" && -e "${proc_dir}/cwd" ]]; then
        executable="$(tr '\0' '\n' < "${proc_dir}/cmdline" | sed -n '1p')"
        jar_arg="$(tr '\0' '\n' < "${proc_dir}/cmdline" | awk '$0 == "-jar" { getline; print; exit }')"
        [[ -n "${executable}" && -n "${jar_arg}" ]] || return 1
        [[ "$(basename "${executable}")" == "java" ]] || return 1

        if [[ "${jar_arg}" == /* ]]; then
            process_path="${jar_arg}"
        else
            working_dir="$(cd -P "${proc_dir}/cwd" 2>/dev/null && pwd)" || return 1
            process_path="${working_dir}/${jar_arg}"
        fi

        if [[ "${JAR_FILE}" == /* ]]; then
            target_path="${JAR_FILE}"
        else
            target_path="${BASE_DIR}/${JAR_FILE}"
        fi

        target_dir="$(cd -P "$(dirname "${target_path}")" 2>/dev/null && pwd)" || return 1
        process_dir="$(cd -P "$(dirname "${process_path}")" 2>/dev/null && pwd)" || return 1
        target_path="${target_dir}/$(basename "${target_path}")"
        process_path="${process_dir}/$(basename "${process_path}")"
        [[ "${process_path}" == "${target_path}" ]] || return 1

        return 0
    fi

    # Command-line matching cannot prove which working directory a relative
    # JAR path came from. Treat the process as unverified instead of risking
    # management of a different application with the same JAR name.
    return 1
}

# ---------- 根据命令行搜索进程 ----------
find_running_pids() {
    local pid found
    found=0

    while IFS= read -r pid; do
        [[ -n "${pid}" ]] || continue

        if is_target_pid "${pid}"; then
            echo "${pid}"
            found=1
        fi
    done < <(pgrep -f java 2>/dev/null || true)

    if [[ "${found}" -eq 1 ]]; then
        return 0
    fi
    return 1
}

# ---------- 端口是否监听 ----------
is_port_listening() {
    local port="$1"
    local -a command

    if command -v ss >/dev/null 2>&1; then
        command=(ss -lnt)
    elif command -v netstat >/dev/null 2>&1; then
        command=(netstat -lnt)
    else
        return 2
    fi

    # Let grep drain the whole pipe so an early match cannot cause SIGPIPE.
    "${command[@]}" 2>/dev/null | awk '{print $4}' | grep -E "(^|[:])${port}$" >/dev/null
    local -a result=("${PIPESTATUS[@]}")
    if (( result[0] != 0 || result[1] != 0 )); then
        return 2
    fi
    return "${result[2]}"
}

# ---------- 健康检查 ----------
healthcheck_ok() {
    [[ -n "${HEALTHCHECK_URL}" ]] || return 1
    command -v curl >/dev/null 2>&1 || return 1

    curl -fsS --max-time 3 "${HEALTHCHECK_URL}" >/dev/null 2>&1
}

# ---------- 构建命令数组 ----------
load_launch_args() {
    LAUNCH_OVERRIDE=true
    # The empty argument separates JVM flags from arguments passed to the JAR.
    while (( $# > 0 )) && [[ -n "$1" ]]; do
        PANEL_JVM_ARGS+=( "$1" )
        shift
    done
    (( $# > 0 )) || die "启动参数缺少 JVM 与应用参数的分隔项"
    shift
    PANEL_APP_ARGS=( "$@" )
}

build_cmd() {
    CMD_ARR=( "${JAVA_CMD}" )

    if [[ "${LAUNCH_OVERRIDE}" == "true" ]]; then
        CMD_ARR+=( ${PANEL_JVM_ARGS[@]+"${PANEL_JVM_ARGS[@]}"} -jar "${JAR_FILE}" ${PANEL_APP_ARGS[@]+"${PANEL_APP_ARGS[@]}"} )
        return
    fi

    if [[ -n "${JAVA_OPTS_STRING}" ]]; then
        local opt
        local -a opts_arr
        opts_arr=()

        read -r -a opts_arr <<< "${JAVA_OPTS_STRING}"

        for opt in "${opts_arr[@]}"; do
            CMD_ARR+=( "${opt}" )
        done
    fi

    CMD_ARR+=( "-Dspring.cloud.bootstrap.location=${CONFIG_DIR}/" )
    JAR_OPTION_INDEX="${#CMD_ARR[@]}"
    CMD_ARR+=( -jar "${JAR_FILE}" )
    CMD_ARR+=( "--spring.config.additional-location=${CONFIG_DIR}/" )

    if [[ -n "${SPRING_PROFILE}" ]]; then
        CMD_ARR+=( "--spring.profiles.active=${SPRING_PROFILE}" )
    fi
}

describe_launch() {
    build_cmd
    printf '%s\0' "${JAR_OPTION_INDEX}" "${CMD_ARR[@]}"
}

# ---------- 等待启动 ----------
wait_for_startup() {
    local pid="$1"
    local i

    for ((i=1; i<=START_WAIT_SECONDS; i++)); do
        if ! is_target_pid "${pid}"; then
            if kill -0 "${pid}" 2>/dev/null; then
                # The process may have been forked but its /proc entry is not
                # fully observable yet. Keep waiting and fail closed later.
                sleep 1
                continue
            fi
            return 1
        fi

        if [[ -n "${HEALTHCHECK_URL}" ]]; then
            if healthcheck_ok; then
                return 0
            fi
        elif [[ "${ENABLE_PORT_CHECK}" == "true" ]] && [[ -n "${APP_PORT}" ]]; then
            if is_port_listening "${APP_PORT}"; then
                return 0
            fi
        fi

        sleep 1
    done

    # 如果既没健康检查也没端口检查，则只要进程在等待期内未退出，认为启动成功
    if [[ -z "${HEALTHCHECK_URL}" ]] && { [[ "${ENABLE_PORT_CHECK}" != "true" ]] || [[ -z "${APP_PORT}" ]]; }; then
        if is_target_pid "${pid}"; then
            return 0
        fi
    fi

    return 1
}

# ---------- 启动 ----------
verify_expected_jar() {
    [[ -n "${EXPECTED_JAR_PATH}" ]] || return 0
    local jar_path="/${JAR_FILE}/" digest slash="/"
    while [[ "${jar_path}" == *//* || "${jar_path}" == */./* ]]; do
        jar_path="${jar_path//\/\//${slash}}"
        jar_path="${jar_path//\/.\//${slash}}"
    done
    jar_path="${jar_path#/}"
    [[ "${jar_path%/}" == "${EXPECTED_JAR_PATH}" ]] || die "启动 JAR 路径已变化，请重新核对"
    if command -v sha256sum >/dev/null 2>&1; then
        digest="$(sha256sum < "${JAR_FILE}")" || die "无法核对启动 JAR 的 SHA-256"
    else
        digest="$(shasum -a 256 < "${JAR_FILE}")" || die "无法核对启动 JAR 的 SHA-256"
    fi
    [[ "${digest%% *}" == "${EXPECTED_JAR_SHA256}" ]] || die "启动 JAR 的 SHA-256 已变化，请重新核对"
}

start() {
    local pid running_pids

    if pid="$(read_pid)" && is_target_pid "${pid}"; then
        [[ -z "${EXPECTED_JAR_PATH}" ]] || die "应用已重新运行，未启动目标 JAR"
        if wait_for_startup "${pid}"; then
            log "应用已在运行，PID: ${pid}"
            return 0
        fi

        err "应用进程仍在运行，但健康检查未通过，PID: ${pid}"
        return 1
    fi

    if pid="$(read_pid)" && kill -0 "${pid}" 2>/dev/null; then
        err "PID ${pid} 仍在运行，但无法确认属于当前应用，拒绝重复启动"
        return 1
    fi

    mkdir -p "${LOG_DIR}" "${RUN_DIR}"

    if [[ -f "${PID_FILE}" ]]; then
        warn "发现无效 PID 文件，自动清理: ${PID_FILE}"
        rm -f "${PID_FILE}"
    fi

    running_pids="$(find_running_pids || true)"
    if [[ -n "${running_pids}" ]]; then
        err "发现未登记的目标进程，拒绝重复启动:"
        echo "${running_pids}" | sed 's/^/  /' >&2
        return 1
    fi

    check_config
    check_dependencies

    if [[ "${ENABLE_PORT_CHECK}" == "true" ]] && [[ -n "${APP_PORT}" ]]; then
        if is_port_listening "${APP_PORT}"; then
            die "端口 ${APP_PORT} 已被占用，拒绝启动"
        fi
    fi

    rotate_log

    log "正在启动 ${APP_NAME} ..."

    build_cmd
    verify_expected_jar

    nohup "${CMD_ARR[@]}" >> "${LOG_FILE}" 2>&1 &
    pid=$!
    echo "${pid}" > "${PID_FILE}"

    if wait_for_startup "${pid}"; then
        log "启动成功，PID: ${pid}"
        [[ -n "${APP_PORT}" ]] && log "监听端口: ${APP_PORT}"
        [[ -n "${HEALTHCHECK_URL}" ]] && log "健康检查: ${HEALTHCHECK_URL}"
        log "日志文件: ${LOG_FILE}"
    else
        err "启动失败，请检查日志: ${LOG_FILE}"
        if ! kill -0 "${pid}" 2>/dev/null; then
            rm -f "${PID_FILE}"
        fi
        return 1
    fi
}

# ---------- 停止 ----------
pid_has_exited() {
    local pid="$1" state
    if ! kill -0 "${pid}" 2>/dev/null && [[ ! -d "/proc/${pid}" ]]; then
        return 0
    fi

    # A zombie still answers kill -0, but can no longer run the application.
    state="$(ps -p "${pid}" -o stat= 2>/dev/null || true)"
    [[ "${state}" =~ ^[[:space:]]*[ZX] ]]
}

stop() {
    local pid

    if pid="$(read_pid)" && is_target_pid "${pid}"; then
        log "正在停止 ${APP_NAME} (PID: ${pid}) ..."
        kill "${pid}" 2>/dev/null || true

        local i stopped_message="应用已停止"
        for ((i=1; i<=STOP_WAIT_SECONDS; i++)); do
            # A process can lose its command line before it has finished exiting.
            if pid_has_exited "${pid}"; then
                break
            fi
            sleep 1
        done

        if [[ "${FORCE_KILL}" == "true" ]] && is_target_pid "${pid}"; then
            if kill -9 "${pid}" 2>/dev/null; then
                warn "优雅停止超时，已发送强制终止信号 PID=${pid}"
                stopped_message="应用已强制停止"
                sleep 1
            fi
        fi

        if pid_has_exited "${pid}"; then
            rm -f "${PID_FILE}"
            log "${stopped_message}"
            return 0
        fi

        if ! is_target_pid "${pid}"; then
            err "PID ${pid} 仍在运行，但无法确认属于当前应用，保留 PID 文件"
        else
            err "停止失败，请手动检查进程 PID=${pid}"
        fi
        return 1
    fi

    if pid="$(read_pid)" && kill -0 "${pid}" 2>/dev/null; then
        err "PID ${pid} 仍在运行，但无法确认属于当前应用；为避免误杀，未发送信号"
        return 1
    fi

    if [[ -f "${PID_FILE}" ]]; then
        warn "PID文件存在但进程无效，已清理: ${PID_FILE}"
        rm -f "${PID_FILE}"
    fi

    local pids
    pids="$(find_running_pids || true)"
    if [[ -n "${pids}" ]]; then
        warn "未发现有效PID文件，但检测到相关进程:"
        echo "${pids}" | sed 's/^/  /'
        warn "为避免误杀，脚本不自动处理这些进程，请人工确认后停止。"
        return 1
    fi

    log "应用未运行"
    return 0
}

# ---------- 状态 ----------
status() {
    local pid

    if pid="$(read_pid)" && is_target_pid "${pid}"; then
        echo "应用状态: RUNNING"
        echo "应用名称: ${APP_NAME}"
        echo "进程PID: ${pid}"
        echo "JAR文件 : ${JAR_FILE}"
        echo "日志文件: ${LOG_FILE}"
        echo "运行时长: $(ps -p "${pid}" -o etime= 2>/dev/null | xargs || echo "未知")"

        local rss
        rss="$(ps -p "${pid}" -o rss= 2>/dev/null | xargs || true)"
        if [[ -n "${rss}" && "${rss}" =~ ^[0-9]+$ ]]; then
            echo "内存使用: $(awk -v rss="${rss}" 'BEGIN {printf "%.2f MB", rss/1024}')"
        else
            echo "内存使用: 未知"
        fi

        local cpu
        cpu="$(ps -p "${pid}" -o %cpu= 2>/dev/null | xargs || true)"
        [[ -n "${cpu}" ]] && echo "CPU使用 : ${cpu}%"

        if [[ -n "${APP_PORT}" ]]; then
            if is_port_listening "${APP_PORT}"; then
                echo "端口状态: LISTENING (${APP_PORT})"
            else
                echo "端口状态: NOT LISTENING (${APP_PORT})"
            fi
        fi

        if [[ -n "${HEALTHCHECK_URL}" ]]; then
            if healthcheck_ok; then
                echo "健康检查: OK (${HEALTHCHECK_URL})"
            else
                echo "健康检查: FAIL (${HEALTHCHECK_URL})"
            fi
        fi

        return 0
    fi

    if pid="$(read_pid)" && kill -0 "${pid}" 2>/dev/null; then
        echo "应用状态: UNKNOWN (PID ${pid} 存活但无法确认进程身份)"
        return 1
    fi

    if [[ -f "${PID_FILE}" ]]; then
        echo "应用状态: STOPPED (PID文件存在但进程不存在)"
        rm -f "${PID_FILE}"
        return 1
    fi

    local pids
    pids="$(find_running_pids || true)"
    if [[ -n "${pids}" ]]; then
        echo "应用状态: UNKNOWN"
        echo "发现疑似相关进程，但不是由当前 PID 文件管理:"
        echo "${pids}" | sed 's/^/  /'
        return 1
    fi

    echo "应用状态: STOPPED"
    return 0
}

# ---------- JSON 状态 ----------
probe_readiness() {
    local exit_code
    if [[ -n "${HEALTHCHECK_URL}" ]]; then
        if ! command -v curl >/dev/null 2>&1; then
            printf '%s' missing_curl
        elif curl -q -fsS --globoff --proto '=http,https' --max-time 3 --url "${HEALTHCHECK_URL}" >/dev/null 2>&1; then
            printf '%s' ready
        else
            exit_code=$?
            case "${exit_code}" in
                1|3) printf '%s' invalid_url ;;
                22) printf '%s' http_error ;;
                28) printf '%s' http_timeout ;;
                *) printf '%s' http_unreachable ;;
            esac
        fi
    elif is_port_listening "${APP_PORT}"; then
        printf '%s' ready
    else
        exit_code=$?
        if [[ "${exit_code}" == 1 ]]; then
            printf '%s' port_closed
        else
            printf '%s' port_unavailable
        fi
    fi
}

status_json() {
    local mode="${1:-}" expected_key="${2:-}" pid state reason='' probe='' probe_key=''
    state="stopped"
    pid="null"

    if pid="$(read_pid)"; then
        if is_target_pid "${pid}"; then
            state="running"
        elif kill -0 "${pid}" 2>/dev/null; then
            state="unknown"
            reason="unverified_pid"
        fi
    fi

    if [[ "${state}" == "stopped" ]] && find_running_pids >/dev/null; then
        state="unknown"
        reason="unmanaged_process"
    fi

    if [[ "${mode}" == "--readiness-state" || "${mode}" == "--readiness" ]] &&
        { [[ -n "${HEALTHCHECK_URL}" ]] || [[ "${ENABLE_PORT_CHECK}" == "true" && -n "${APP_PORT}" ]]; }; then
        case "${state}" in
            stopped) probe=process_stopped ;;
            unknown) probe=process_unknown ;;
            running)
                probe=pending
                # The panel uses this key only to match its last probe to the
                # current process and check configuration. The URL stays here.
                probe_key="$(printf '%s\0' "${pid}" "${JAR_FILE}" "${HEALTHCHECK_URL}" "${APP_PORT}" "${ENABLE_PORT_CHECK}" | cksum)"
                if [[ "${mode}" == "--readiness" && ( -z "${expected_key}" || "${probe_key}" == "${expected_key}" ) ]]; then
                    probe="$(probe_readiness)"
                fi
                ;;
        esac
    fi
    if [[ "${state}" != "running" ]]; then
        pid="null"
    fi
    printf '{"status":"%s","pid":%s' "${state}" "${pid}"
    if [[ -n "${APP_PORT}" ]]; then
        printf ',"port":"%s"' "${APP_PORT}"
    fi
    if [[ -n "${reason}" && -n "${mode}" ]]; then
        printf ',"reason":"%s"' "${reason}"
    fi
    if [[ -n "${probe}" ]]; then
        printf ',"probe":"%s"' "${probe}"
    fi
    if [[ -n "${probe_key}" ]]; then
        printf ',"probeKey":"%s"' "${probe_key}"
    fi
    printf '}\n'
}

# ---------- 日志 ----------
logs() {
    local n="${1:-100}"
    [[ "${n}" =~ ^[0-9]+$ ]] || die "logs 参数必须是数字"

    if [[ -f "${LOG_FILE}" ]]; then
        tail -n "${n}" -f "${LOG_FILE}"
    else
        die "日志文件不存在: ${LOG_FILE}"
    fi
}

# ---------- 重启 ----------
restart() {
    if ! stop; then
        err "应用停止失败，取消重启"
        return 1
    fi

    sleep 2
    start
}

# ---------- 单应用操作锁 ----------
run_locked() {
    local operation="$1"
    shift
    local -a command=(/bin/bash "${SCRIPT_PATH}")
    if [[ -n "${SHARED_APP_DIR}" ]]; then
        command+=(--app-dir "${SHARED_APP_DIR}")
    fi
    mkdir -p "${RUN_DIR}"
    command -v flock >/dev/null 2>&1 || die "未找到 flock，无法安全执行并发操作"
    local legacy_lock="run/${APP_NAME}.lock"
    if [[ "${legacy_lock}" != "${LIFECYCLE_LOCK}" ]]; then
        # Share the basename lock with already deployed copies of this script.
        command=(flock -o -n "${BASE_DIR}/${legacy_lock}" "${command[@]}")
    fi
    flock -o -n "${BASE_DIR}/${LIFECYCLE_LOCK}" "${command[@]}" "${operation}" --locked --lock-path "${legacy_lock}" "$@"
}

check_locked_path() {
    if [[ "${1:-}" == "--lock-path" && "${2:-}" != "run/${APP_NAME}.lock" ]]; then
        die "JAR 配置已变化，应用锁已变化，请重新提交操作"
    fi
}

# ---------- 主流程 ----------
main() {
    local json_mode="false"
    if [[ "${1:-}" == "check" || "${1:-}" == "describe-launch" || "${1:-}" == "describe-readiness" || "${1:-}" == "log-path" || "${1:-}" == "lock-path" || ( "${1:-}" == "status" && "${2:-}" == "--json" ) ]]; then
        json_mode="true"
        load_env quiet
    else
        load_env
    fi
    JAVA_OPTS_STRING="${JAVA_OPTS:-${JAVA_OPTS_STRING}}"
    normalize_config
    if [[ "${1:-}" == "lock-path" ]]; then
        # The directory lock is available even when the launch JAR is missing.
        printf '%s\0' "${LIFECYCLE_LOCK}"
        local legacy_lock
        if legacy_lock="$( { detect_jar quiet && printf '%s' "run/${APP_NAME}.lock"; } 2>/dev/null )" &&
            [[ "${legacy_lock}" != "${LIFECYCLE_LOCK}" ]]; then
            printf '%s\0' "${legacy_lock}"
        fi
        return
    fi
    if [[ "${json_mode}" == "true" ]]; then
        detect_jar quiet
    else
        detect_jar
    fi

    case "${1:-}" in
        start|restart)
            local operation="$1"
            shift
            if [[ "${1:-}" == "--locked" ]]; then
                shift
                if [[ "${1:-}" == "--lock-path" ]]; then
                    check_locked_path "$@"
                    shift 2
                fi
                if [[ "${1:-}" == "--expect-jar" ]]; then
                    [[ -n "${2:-}" && "${3:-}" =~ ^[0-9a-f]{64}$ ]] || die "启动 JAR 路径或 SHA-256 无效"
                    EXPECTED_JAR_PATH="$2"
                    EXPECTED_JAR_SHA256="$3"
                    shift 3
                fi
                if [[ "${1:-}" == "--launch-args" ]]; then
                    shift
                    load_launch_args "$@"
                fi
                "${operation}"
            else
                run_locked "${operation}" "$@"
            fi
            ;;
        stop)
            if [[ "${2:-}" == "--locked" ]]; then
                check_locked_path "${@:3}"
                stop
            else
                run_locked stop
            fi
            ;;
        describe-launch)
            describe_launch
            ;;
        describe-readiness)
            local jar_configured=false
            if [[ -n "${APP_JAR}" ]]; then jar_configured=true; fi
            printf '%s\0%s\0%s\0%s\0' "${HEALTHCHECK_URL}" "${APP_PORT}" "${ENABLE_PORT_CHECK}" "${jar_configured}"
            ;;
        status)
            if [[ "${2:-}" == "--json" ]]; then
                status_json "${3:-}" "${4:-}"
            else
                status
            fi
            ;;
        check)
            check_config
            ;;
        logs)
            logs "${2:-100}"
            ;;
        log-path)
            printf '%s\0' "${LOG_FILE}"
            ;;
        help|-h|--help)
            usage
            ;;
        *)
            usage
            exit 1
            ;;
    esac
}

main "$@"
