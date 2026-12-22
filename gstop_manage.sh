#!/bin/bash

ALARM_FILE="/var/log/abcsys.log"
LOG_THRESHOLD=1
CPU_THRESHOLD=90
MEM_THRESHOLD=1024
EMERGENCY_LOGS_SAVE_DAYS=7

HOSTNAME=$(hostname)
INSTALL_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
GSTOP_RUN_SCRIPT="${INSTALL_DIR}/run_gstop.sh"
GSTOP_MANAGE_SCRIPT="${INSTALL_DIR}/gstop_manage.sh"
GSTOP_MANAGE_LOG_FILE="${INSTALL_DIR}/gstop_manage.log"
GSTOP_CONFIG_FILE="${INSTALL_DIR}/gstop.cfg"

GSTOP_PIDS=$(ps aux | grep tool.gstop | grep -v grep | grep -E "d|daemon" | awk '{print $2}')
PIDS=($GSTOP_PIDS)
PIDS_NUM=${#PIDS[@]}

function log()
{
    local msg=$1
    echo "[$(date "+%Y-%m-%d %H:%M:%S")] ${msg}" | tee -a "${GSTOP_MANAGE_LOG_FILE}"
}

function send_alarm()
{
    local msg=$1
    echo "[ALARM][$(date "+%Y-%m-%d %H:%M:%S")][${HOSTNAME}]${msg}" >> ${ALARM_FILE}
}

function show_gausstop_daemon()
{
    if [ "${PIDS_NUM}" -eq 0 ]; then
        log "the gausstop daemon has exited"
        return
    fi

    for PID in "${PIDS[@]}"; do
        log "find gausstop daemon, pid: ${PID}"
    done
}

function start_gausstop_daemon()
{
    if [ "${PIDS_NUM}" -ne 0 ]; then
        log "the gausstop daemon has been started"
        return
    fi

    if [ -f "/home/Ruby/gauss_env_file" ]; then
        log "start gausstop daemon"
        source "/home/Ruby/gauss_env_file"
        nohup "${GSTOP_RUN_SCRIPT}" -d &>/dev/null &
    fi
}

function stop_gausstop_daemon()
{
    if [ "${PIDS_NUM}" -eq 0 ]; then
        log "the gausstop daemon has exited"
        return
    fi

    for PID in "${PIDS[@]}"; do
        log "stop gausstop daemon, pid: ${PID}"
        kill -9 "${PID}"
    done
}

function restart_gausstop_daemon()
{
    log "restart gausstop daemon"

    for PID in "${PIDS[@]}"; do
        log "stop gausstop daemon, pid: ${PID}"
        kill -9 "${PID}"
    done

    if [ -f "/home/Ruby/gauss_env_file" ]; then
        source "/home/Ruby/gauss_env_file"
        nohup "${GSTOP_RUN_SCRIPT}" -d &>/dev/null &
    fi
}

function check_pids()
{
    if [ "${PIDS_NUM}" -eq 0 ]; then
        send_alarm "Unable to find the PID of the gausstop daemon process"
        return 1
    elif [ "${PIDS_NUM}" -gt 1 ]; then
        send_alarm "Too many gausstop daemon processes: ${PIDS_NUM}"
        return 2
    fi
    return 0
}

function check_log_modification()
{
    local log_dir=$(grep "persist_file_base_dir" "${GSTOP_CONFIG_FILE}" | awk -F'"' '{print $2}')
    local log_abs_dir="${INSTALL_DIR}/${log_dir}"

    local latest_log_file
    local latest_mod_time
    local current_time
    local time_diff_seconds

    latest_log_file=$(find "${log_abs_dir}" -name "*.log" -type f -printf "%T@ %p\n" 2>/dev/null | sort -nr | head -1 | awk '{print $2}')
    if [ -z "$latest_log_file" ]; then
        return 0
    fi

    if [ -f "$latest_log_file" ]; then
        latest_mod_time=$(stat -c %Y "$latest_log_file" 2>/dev/null)
        if [ -z "$latest_mod_time" ]; then
            latest_mod_time=$(ls -l --time-style=+%s "$latest_log_file" | awk '{print $6}')
        fi

        current_time=$(date +%s)
        time_diff_seconds=$((current_time - latest_mod_time))

        local threshold_seconds=$((LOG_THRESHOLD * 60))
        if [ "$time_diff_seconds" -gt "$threshold_seconds" ]; then
            local time_diff_minutes=$((time_diff_seconds / 60))
            send_alarm "Gausstop's log file has not been updated for more than ${time_diff_minutes} minutes (threshold: ${LOG_THRESHOLD} minutes)"
            return 1
        fi
    fi
    return 0
}

function delete_logs_of_emergency()
{
    local emergency_logs_dir=$(grep "emergency_log_base_dir" "${GSTOP_CONFIG_FILE}" | awk -F'"' '{print $2}')
    if [ -z "$emergency_logs_dir" ]; then
        return
    fi

    local emergency_logs_abs_dir="${INSTALL_DIR}/${emergency_logs_dir}"
    find "${emergency_logs_abs_dir}" -type f -mtime +"${EMERGENCY_LOGS_SAVE_DAYS}" -delete
}

function check_resource_usage()
{
    for PID in "${PIDS[@]}"; do
        TOP_DATA=$(top -b -n 1 -p "${PID}")

        cpu=$(echo "${TOP_DATA}" | awk -v pid="${PID}" '
        NR>7 && $1 == pid {
            printf "%s", $9
        }')

        if [ -n "$cpu" ]; then
            if [ "$(echo "$cpu > ${CPU_THRESHOLD}" | bc)" = "1" ]; then
                send_alarm "Gausstop's CPU usage is too high: PID $PID - CPU: ${cpu}%"
                kill -9 "${PID}"
                log "stop gausstop daemon because of high CPU usage, pid: ${PID}"
                return
            fi
        fi

        mem_mb=$(echo "${TOP_DATA}" | awk -v pid="${PID}" '
        NR>7 && $1 == pid {
            mem_kb = $6
            if (mem_kb ~ /[tT]$/) mem_kb = mem_kb * 1024 * 1024 * 1024
            else if (mem_kb ~ /[gG]$/) mem_kb = mem_kb * 1024 * 1024
            else if (mem_kb ~ /[mM]$/) mem_kb = mem_kb * 1024
            printf "%.2f", mem_kb / 1024
        }')

        if [ -n "$mem_mb" ]; then
            if [ "$(echo "$mem_mb > ${MEM_THRESHOLD}" | bc)" = "1" ]; then
                send_alarm "Gausstop's MEM usage is too high: PID $PID - MEM: ${mem_mb}MB"
                kill -9 "${PID}"
                log "stop gausstop daemon because of high MEM usage, pid: ${PID}"
                return
            fi
        fi
    done
}

function check_gausstop_daemon()
{
    check_pids
    if [[ $? -eq 1 ]]; then  # no daemon process, need start one process
        start_gausstop_daemon
        return
    fi

    check_log_modification
    if [[ $? -eq 1 ]]; then  # gausstop maybe hang, restart
        restart_gausstop_daemon
        return
    fi

    check_resource_usage
}

function register_gausstop_monitor()
{
    # need root
    if [[ $EUID -ne 0 ]]; then
        echo "need root privilege"
        return
    fi

    local CRONTAB_DATA=$(crontab -u Ruby -l 2>/dev/null)
    echo "${CRONTAB_DATA}" | grep -w "${GSTOP_MANAGE_SCRIPT}" &> /dev/null
    if [[ $? -eq 0 ]]; then
        log "gausstop monitor has been registered"
        return
    fi

    # register
    local CRONTAB_JOB="*/10 * * * * ${GSTOP_MANAGE_SCRIPT} check"
    (crontab -u Ruby -l 2>/dev/null; echo "$CRONTAB_JOB") | crontab -u Ruby -

    log "gausstop monitor registered successfully"
    return
}

function unregister_gausstop_monitor()
{
    # need root
    if [[ $EUID -ne 0 ]]; then
        echo "need root privilege"
        return
    fi

    local CRONTAB_DATA=$(crontab -u Ruby -l 2>/dev/null)
    echo "${CRONTAB_DATA}" | grep -w "${GSTOP_MANAGE_SCRIPT}" &> /dev/null
    if [[ $? -ne 0 ]]; then
        log "gausstop monitor has not been registered"
        return
    fi

    # unregister
    (crontab -u Ruby -l 2>/dev/null | grep -v "${GSTOP_MANAGE_SCRIPT}") | crontab -u Ruby -

    log "gausstop monitor unregistered successfully"
    return
}

show_usage() {
    cat << EOF
Usage: $0 <command> [option]

command:
    status         show gausstop daemon pid
    start          start gausstop daemon
    stop           stop gausstop daemon
    register       register gausstop daemon monitor script (need root privilege)
    unregister     unregister gausstop daemon monitor script (need root privilege)
    check          check gausstop daemon status
    help           show help

option:
    -h, --help     show help
EOF
}

main() {
    local command=""

    while [[ $# -gt 0 ]]; do
        case $1 in
            status|start|stop|register|unregister|check)
                command="$1"
                shift
                ;;
            -h|--help|help)
                show_usage
                exit 0
                ;;
            *)
                echo "Unknown parameter: $1"
                show_usage
                exit 1
                ;;
        esac
    done

    case "$command" in
        status)
            show_gausstop_daemon
            ;;
        start)
            start_gausstop_daemon
            ;;
        stop)
            stop_gausstop_daemon
            ;;
        register)
            register_gausstop_monitor
            ;;
        unregister)
            unregister_gausstop_monitor
            ;;
        check)
            check_gausstop_daemon
            delete_logs_of_emergency
            ;;
        *)
            echo "Unknown command: $command"
            show_usage
            exit 1
            ;;
    esac
}

main "$@"
