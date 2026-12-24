#!/usr/bin/env bash
set -euo pipefail
umask 077

die() {
    printf '%s\n' "$*" >&2
    exit 1
}

case "${1:-}" in
    start|stop|restart|status) ;;
    -h|--help|help)
        printf '用法: %s {start|stop|restart|status}\n' "$0"
        exit 0
        ;;
    *) die "用法: $0 {start|stop|restart|status}" ;;
esac

cd -P -- "$(dirname -- "${BASH_SOURCE[0]}")"
base_dir="$PWD"
binary="$base_dir/jar-ops"
config="$base_dir/config.yaml"
pid_file="$base_dir/jar-ops.pid"
log_file="$base_dir/jar-ops.log"

[[ -r /proc/sys/kernel/random/boot_id ]] || die "请在 Linux 上运行此脚本"
boot_id="$(< /proc/sys/kernel/random/boot_id)"
command -v flock >/dev/null || die "请先安装 flock"
exec 9>"$base_dir/.jar-ops.lock"
flock -n 9 || die "正在进行其他面板操作，请稍后重试"

process_start() {
    local stat_line
    local -a fields
    if ! IFS= read -r stat_line 2>/dev/null < "/proc/$1/stat"; then
        [[ ! -d "/proc/$1" ]] && return 1
        return 2
    fi
    # Skip the PID and parenthesized command name. The remaining fields begin
    # at field 3 (state), so field 22 (start time) is at index 19.
    read -r -a fields <<< "${stat_line##*) }"
    case "${fields[0]:-}" in Z|X) return 1 ;; esac
    [[ "${fields[19]:-}" =~ ^[0-9]+$ ]] || return 2
    printf '%s\n' "${fields[19]}"
}

panel_process() {
    local executable
    executable="$(readlink "/proc/$1/exe" 2>/dev/null)" || return 1
    [[ "$executable" == "$binary" || "$executable" == "$binary (deleted)" ]] &&
        [[ "/proc/$1/cwd" -ef "$base_dir" ]]
}

read_state() {
    local saved_start saved_boot extra
    state=stopped
    [[ -e "$pid_file" ]] || return 0
    if ! read -r pid saved_start saved_boot extra < "$pid_file" ||
        [[ ! "$pid" =~ ^[1-9][0-9]*$ || -n "$extra" ]]; then
        state=unknown
        return
    fi
    if [[ -n "$saved_start" || -n "$saved_boot" ]]; then
        if [[ ! "$saved_start" =~ ^[0-9]+$ || -z "$saved_boot" ]]; then
            state=unknown
            return
        fi
        [[ "$saved_boot" == "$boot_id" ]] || return 0
    fi
    if start_time="$(process_start "$pid")"; then
        [[ -z "$saved_start" || "$start_time" == "$saved_start" ]] || return 0
        if [[ -n "$saved_start" ]]; then
            state=running
        elif panel_process "$pid"; then
            state=running
        else
            state=unknown
        fi
    elif [[ "$?" == 2 ]]; then
        state=unknown
    fi
}

start() {
    read_state
    case "$state" in
        running) printf 'Ops 面板已在运行（PID %s）\n' "$pid"; return ;;
        unknown) die "无法核实 $pid_file 对应的面板进程，请先检查 PID 文件" ;;
    esac
    [[ -x "$binary" ]] || die "未找到可执行的 $binary"
    [[ -r "$config" ]] || die "请先复制 config.example.yaml 为 config.yaml 并填写配置"
    rm -f -- "$pid_file"

    local new_record
    new_record="$(mktemp "$base_dir/.jar-ops.pid.XXXXXX")"
    nohup "$binary" -config "$config" </dev/null >>"$log_file" 2>&1 9>&- &
    pid=$!
    sleep 1
    if ! start_time="$(process_start "$pid")" || ! panel_process "$pid"; then
        rm -f -- "$new_record"
        die "面板启动失败，请查看 $log_file"
    fi
    if ! printf '%s %s %s\n' "$pid" "$start_time" "$boot_id" > "$new_record" ||
        ! mv -f -- "$new_record" "$pid_file"; then
        if panel_process "$pid" && [[ "$(process_start "$pid")" == "$start_time" ]]; then
            kill -TERM "$pid" 2>/dev/null || true
        fi
        rm -f -- "$new_record"
        die "无法保存面板 PID 文件，请检查部署目录权限"
    fi
    printf 'Ops 面板进程已启动（PID %s）\n日志 %s\n' "$pid" "$log_file"
}

panel_exited() {
    local observed_start
    if observed_start="$(process_start "$pid")"; then
        [[ "$observed_start" != "$start_time" ]]
    else
        [[ "$?" == 1 ]]
    fi
}

stop() {
    read_state
    case "$state" in
        stopped) rm -f -- "$pid_file"; printf 'Ops 面板已停止\n'; return ;;
        unknown) die "无法核实 $pid_file 对应的面板进程，请先检查 PID 文件" ;;
    esac
    if ! kill -TERM "$pid" 2>/dev/null && ! panel_exited; then
        die "无法停止 Ops 面板（PID $pid）"
    fi
    local i
    for ((i=0; i<15; i++)); do
        if panel_exited; then break; fi
        sleep 1
    done
    panel_exited || die "等待面板关闭超时，请查看 $log_file"
    rm -f -- "$pid_file"
    printf 'Ops 面板已停止\n'
}

case "$1" in
    start) start ;;
    stop) stop ;;
    restart) stop; start ;;
    status)
        read_state
        case "$state" in
            running) printf 'Ops 面板正在运行（PID %s）\n' "$pid" ;;
            stopped) printf 'Ops 面板已停止\n'; exit 3 ;;
            unknown) die "无法核实 $pid_file 对应的面板进程，请先检查 PID 文件" ;;
        esac
        ;;
esac
