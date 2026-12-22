#!/bin/bash
# Manage only the daemon launched by this installation for the current user.
# Linux /proc supplies the executable, UID, arguments and PID start identity.
set -uo pipefail
umask 077

SOURCE="${BASH_SOURCE[0]}"
while [[ -L "$SOURCE" ]]; do
    DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
    SOURCE="$(readlink "$SOURCE")"
    [[ "$SOURCE" != /* ]] && SOURCE="$DIR/$SOURCE"
done
SCRIPT_DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
PACKAGE_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
GSTOP_BIN="$PACKAGE_ROOT/bin/gstop"
GSTOP_RUN_SCRIPT="$SCRIPT_DIR/run.sh"
GSTOP_CONFIG_FILE="${GSTOP_CONFIG_FILE:-$PACKAGE_ROOT/configs/gstop.cfg}"
GSTOP_STATE_DIR="${GSTOP_STATE_DIR:-${XDG_STATE_HOME:-${HOME:?HOME is required}/.local/state}/gstop}"
# Cron must retain the same PID record after login-session directories vanish.
GSTOP_RUNTIME_DIR="${GSTOP_RUNTIME_DIR:-$GSTOP_STATE_DIR/run}"
GSTOP_WORK_DIR="${GSTOP_WORK_DIR:-$GSTOP_STATE_DIR}"
START_TIMEOUT="${GSTOP_START_TIMEOUT:-30}"
STOP_TIMEOUT="${GSTOP_STOP_TIMEOUT:-10}"

usage() {
    cat <<USAGE
Usage: $0 <start|stop|restart|status|check|register|unregister|help>

Manages the current user's daemon only. register installs a current-user cron
check; run this command as the account that should own the daemon.
Optional environment: GSTOP_ENV_FILE, GSTOP_CONFIG_FILE, GSTOP_STATE_DIR,
GSTOP_RUNTIME_DIR, GSTOP_WORK_DIR, GSTOP_START_TIMEOUT, GSTOP_STOP_TIMEOUT.
PID and lock files default to the persistent GSTOP_STATE_DIR/run directory.
A custom GSTOP_RUNTIME_DIR must remain available and writable to cron after logout.
Relative data/alarm/emergency log paths resolve from GSTOP_WORK_DIR.
USAGE
}

fail() { printf 'gstop manager: %s\n' "$*" >&2; return 1; }
log() { printf '[%s] %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*" | tee -a "$MANAGER_LOG"; }

private_dir() {
    local path="$1"
    [[ "$path" == /* && "$path" != *$'\n'* ]] || { fail "use an absolute directory path: $path"; return 1; }
    if [[ ! -e "$path" && ! -L "$path" ]]; then
        mkdir -p -- "$path" || { fail "cannot create directory: $path"; return 1; }
    fi
    [[ -d "$path" && ! -L "$path" && -O "$path" ]] || { fail "directory must be owned by the current user and not a symlink: $path"; return 1; }
    chmod 700 "$path" || return 1
}

config_value() {
    awk -v section="$1" -v key="$2" '
        function trim(s) { sub(/^[[:space:]]+/, "", s); sub(/[[:space:]]+$/, "", s); return s }
        /^[[:space:]]*[#;]/ { next }
        { line=trim($0) }
        line ~ /^\[.*\]$/ { current=trim(substr(line,2,length(line)-2)); next }
        current == section && match(line, /[=:]/) {
            name=tolower(trim(substr(line,1,RSTART-1)))
            if (name != key) next
            value=trim(substr(line,RSTART+1))
            first=substr(value,1,1); last=substr(value,length(value),1)
            if (length(value)>=2 && first==last && (first=="\"" || first==sprintf("%c",39))) value=substr(value,2,length(value)-2)
            found=value
        }
        END { print found }
    ' "$GSTOP_CONFIG_FILE"
}

resolve_log_path() {
    if [[ "$1" == /* ]]; then printf '%s\n' "$1"; else printf '%s/%s\n' "$GSTOP_WORK_DIR" "$1"; fi
}

prepare() {
    if [[ -n "${GSTOP_USER:-}" && "$GSTOP_USER" != "$(id -un)" ]]; then
        fail "run as GSTOP_USER=$GSTOP_USER (for example, sudo -u '$GSTOP_USER' $0 $ACTION)"; return 1
    fi
    [[ "$START_TIMEOUT" =~ ^[1-9][0-9]*$ && "$STOP_TIMEOUT" =~ ^[1-9][0-9]*$ ]] || { fail 'startup/stop timeout must be positive seconds'; return 1; }
    private_dir "$GSTOP_STATE_DIR" && private_dir "$GSTOP_RUNTIME_DIR" || return 1
    [[ "$GSTOP_WORK_DIR" == /* && "$GSTOP_WORK_DIR" != *$'\n'* ]] || { fail 'GSTOP_WORK_DIR must be an absolute path'; return 1; }
    mkdir -p -- "$GSTOP_WORK_DIR" || return 1
    [[ -d "$GSTOP_WORK_DIR" && -w "$GSTOP_WORK_DIR" ]] || { fail "working directory is not writable: $GSTOP_WORK_DIR"; return 1; }
    GSTOP_WORK_DIR="$(cd -P "$GSTOP_WORK_DIR" && pwd)"
    PID_FILE="$GSTOP_RUNTIME_DIR/gstop.pid"
    LOCK_DIR="$GSTOP_RUNTIME_DIR/manage.lock"
    MANAGER_LOG="$GSTOP_STATE_DIR/gstop-manage.log"
    DAEMON_LOG="$GSTOP_STATE_DIR/gstop-daemon.log"
    for file in "$MANAGER_LOG" "$DAEMON_LOG"; do
        [[ ! -L "$file" && ( ! -e "$file" || ( -f "$file" && -O "$file" ) ) ]] || { fail "unsafe manager log path: $file"; return 1; }
        touch "$file" || { fail "cannot write manager log: $file"; return 1; }
    done
    [[ -f "$GSTOP_CONFIG_FILE" && -r "$GSTOP_CONFIG_FILE" ]] || { fail "configuration is missing or unreadable: $GSTOP_CONFIG_FILE"; return 1; }
    GSTOP_CONFIG_FILE="$(cd -P "$(dirname "$GSTOP_CONFIG_FILE")" && pwd)/$(basename "$GSTOP_CONFIG_FILE")"
    if [[ -n "${GSTOP_ENV_FILE:-}" ]]; then
        [[ -f "$GSTOP_ENV_FILE" && -r "$GSTOP_ENV_FILE" ]] || { fail "GSTOP_ENV_FILE is not readable: $GSTOP_ENV_FILE"; return 1; }
        GSTOP_ENV_FILE="$(cd -P "$(dirname "$GSTOP_ENV_FILE")" && pwd)/$(basename "$GSTOP_ENV_FILE")"
        export GSTOP_ENV_FILE
    fi
    local value
    value="$(config_value main persist_file_base_dir)" || return 1
    LOG_DIR="$(resolve_log_path "${value:-logs}")"
    LOG_INTERVAL="$(config_value main log_interval)" || return 1
    [[ "$LOG_INTERVAL" =~ ^[0-9]+$ ]] || LOG_INTERVAL=0
    LOG_INTERVAL=$((10#$LOG_INTERVAL))
    (( LOG_INTERVAL > 0 )) || LOG_INTERVAL=3
    LOG_STALE_SECONDS=$((LOG_INTERVAL * 3))
    (( LOG_STALE_SECONDS >= 60 )) || LOG_STALE_SECONDS=60
    value="$(config_value alarm alarm_file)" || return 1
    ALARM_FILE=""
    [[ -z "$value" ]] || ALARM_FILE="$(resolve_log_path "$value")"
    export GSTOP_STATE_DIR GSTOP_RUNTIME_DIR GSTOP_WORK_DIR GSTOP_CONFIG_FILE
}

acquire_lock() {
    mkdir "$LOCK_DIR" 2>/dev/null || {
        fail "another manager operation is in progress ($LOCK_DIR); if its process has exited, remove this stale lock directory before retrying"
        return 1
    }
    printf '%s\n' "$$" > "$LOCK_DIR/owner"
    trap 'rm -f -- "$LOCK_DIR/owner" "$LOCK_DIR/startup" "$LOCK_DIR/cron-error"; rmdir -- "$LOCK_DIR" 2>/dev/null || true' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
}

# Metadata is data, never shell input. Its private directory and owner are
# validated before parsing. The start counter prevents adopting a reused PID.
read_pid() {
    [[ -e "$PID_FILE" || -L "$PID_FILE" ]] || return 1
    [[ -f "$PID_FILE" && ! -L "$PID_FILE" && -O "$PID_FILE" ]] || { fail "unsafe PID file: $PID_FILE"; return 2; }
    local mode extra
    mode="$(stat -c '%a' "$PID_FILE" 2>/dev/null)" || mode="$(stat -f '%Lp' "$PID_FILE" 2>/dev/null)" || return 2
    [[ "$mode" =~ ^[0-7]+$ ]] && (( (8#$mode & 077) == 0 )) || { fail "PID file must be private: $PID_FILE"; return 2; }
    {
        IFS= read -r PID && IFS= read -r PID_UID && IFS= read -r PID_START &&
        IFS= read -r PID_EXE && IFS= read -r PID_CONFIG && IFS= read -r PID_WORK &&
        IFS= read -r PID_ARGS && ! IFS= read -r extra
    } < "$PID_FILE" || { fail "invalid PID metadata: $PID_FILE"; return 2; }
    [[ "$PID" =~ ^[1-9][0-9]*$ && "$PID" -gt 1 && "$PID_START" =~ ^[0-9]+$ &&
       "$PID_UID" == "$EUID" && "$PID_EXE" == "$GSTOP_BIN" &&
       "$PID_CONFIG" == "$GSTOP_CONFIG_FILE" && "$PID_WORK" == "$GSTOP_WORK_DIR" &&
       "$PID_ARGS" =~ ^[0-9]+\ [0-9]+$ ]] || { fail "PID metadata does not belong to this user/installation: $PID_FILE"; return 2; }
}

process_alive() {
    local state
    state="$(ps -p "$1" -o stat= 2>/dev/null)" || return 1
    [[ -n "$state" && "$state" != *Z* && "$state" != *X* ]]
}

process_identity() {
    local pid="$1" stat_line tail uid_line arg daemon=false skip=false start_after
    local -a fields argv
    stat_line="$(cat "/proc/$pid/stat" 2>/dev/null)" || return 1
    tail="${stat_line##*) }"
    read -r -a fields <<< "$tail"
    [[ ${#fields[@]} -ge 20 && "${fields[0]}" != Z && "${fields[0]}" != X ]] || return 1
    PROC_START="${fields[19]}"
    [[ "$PROC_START" =~ ^[0-9]+$ ]] || return 1
    uid_line="$(cat "/proc/$pid/status" 2>/dev/null | awk '/^Uid:/ { print $2, $3, $4, $5 }')" || return 1
    [[ "$uid_line" == "$EUID $EUID $EUID $EUID" ]] || return 1
    [[ "$(readlink "/proc/$pid/exe" 2>/dev/null)" == "$GSTOP_BIN" ]] || return 1
    argv=()
    while IFS= read -r -d '' arg; do argv+=("$arg"); done < <(cat "/proc/$pid/cmdline" 2>/dev/null)
    [[ ${#argv[@]} -ge 2 && "${argv[0]}" == "$GSTOP_BIN" ]] || return 1
    for arg in "${argv[@]:1}"; do
        if $skip; then skip=false; continue; fi
        case "$arg" in
            -c|-l|-i|-u|-p) skip=true ;;
            --) break ;;
            -d|--d|-daemon|--daemon|-d=true|--d=true|-daemon=true|--daemon=true) daemon=true ;;
            -d=false|--d=false|-daemon=false|--daemon=false) daemon=false ;;
        esac
    done
    $daemon || return 1
    PROC_ARGS="$(cat "/proc/$pid/cmdline" 2>/dev/null | cksum)" || return 1
    # Re-read the start counter after collecting the other identity fields.
    stat_line="$(cat "/proc/$pid/stat" 2>/dev/null)" || return 1
    tail="${stat_line##*) }"; read -r -a fields <<< "$tail"
    [[ ${#fields[@]} -ge 20 && "${fields[19]}" == "$PROC_START" && "${fields[0]}" != Z && "${fields[0]}" != X ]]
}

managed_alive() {
    process_identity "$PID" && [[ "$PROC_START" == "$PID_START" && "$PROC_ARGS" == "$PID_ARGS" ]]
}

write_pid() {
    local tmp
    tmp="$(mktemp "$GSTOP_RUNTIME_DIR/gstop.pid.XXXXXX")" || return 1
    if ! printf '%s\n' "$PID" "$EUID" "$PROC_START" "$GSTOP_BIN" "$GSTOP_CONFIG_FILE" "$GSTOP_WORK_DIR" "$PROC_ARGS" > "$tmp" || ! mv -f -- "$tmp" "$PID_FILE"; then
        rm -f -- "$tmp"; return 1
    fi
    PID_UID="$EUID"; PID_START="$PROC_START"; PID_EXE="$GSTOP_BIN"; PID_ARGS="$PROC_ARGS"
}

stop_daemon() {
    read_pid; local result=$?
    if (( result == 1 )); then log 'daemon is not running'; return 0; fi
    (( result == 0 )) || return "$result"
    if ! managed_alive; then
        if process_alive "$PID"; then fail "PID $PID has a different or unverifiable identity; no signal sent"; return 1; fi
        rm -f -- "$PID_FILE"; log 'daemon has exited'; return 0
    fi
    log "stopping daemon PID $PID (TERM)"
    # Every signal is preceded by full identity validation, including after the
    # bounded grace period. A stale PID record never authorizes a signal.
    managed_alive && kill -TERM "$PID" || return 1
    local deadline=$((SECONDS + STOP_TIMEOUT))
    while managed_alive && (( SECONDS < deadline )); do sleep 0.1; done
    if managed_alive; then
        log "daemon PID $PID did not exit within ${STOP_TIMEOUT}s (KILL)"
        managed_alive && kill -KILL "$PID" || return 1
        deadline=$((SECONDS + 2))
        while managed_alive && (( SECONDS < deadline )); do sleep 0.1; done
        if managed_alive; then fail "daemon PID $PID did not stop"; return 1; fi
    fi
    rm -f -- "$PID_FILE"
    log 'daemon stopped'
}

fresh_start_log() {
    [[ -d "$LOG_DIR" ]] || return 1
    local found
    found="$(find "$LOG_DIR" -type f -name 'gstoplog_*.log' -size +0c -newer "$LOCK_DIR/startup" -print -quit 2>/dev/null)" || return 1
    [[ -n "$found" ]]
}

start_daemon() {
    [[ "$(uname -s)" == Linux ]] || { fail 'daemon management requires Linux /proc process identity support'; return 1; }
    read_pid; local result=$?
    if (( result == 0 )); then
        if managed_alive; then log "daemon is running, PID $PID"; return 0; fi
        if process_alive "$PID"; then fail "PID $PID has a different or unverifiable identity; remove stale metadata only after investigating $PID_FILE"; return 1; fi
        rm -f -- "$PID_FILE"
    elif (( result != 1 )); then return "$result"; fi
    [[ -x "$GSTOP_BIN" && -x "$GSTOP_RUN_SCRIPT" ]] || { fail "missing executable: $GSTOP_BIN or $GSTOP_RUN_SCRIPT"; return 1; }
    if [[ -n "${GSTOP_ENV_FILE:-}" && ! -r "$GSTOP_ENV_FILE" ]]; then fail "GSTOP_ENV_FILE is not readable: $GSTOP_ENV_FILE"; return 1; fi
    mkdir -p -- "$LOG_DIR" || { fail "cannot create data log directory: $LOG_DIR"; return 1; }
    [[ -w "$LOG_DIR" ]] || { fail "data log directory is not writable: $LOG_DIR"; return 1; }
    touch "$LOCK_DIR/startup" || return 1
    (
        if [[ -n "${GSTOP_ENV_FILE:-}" ]]; then
            set +u
            source "$GSTOP_ENV_FILE" || { fail "could not load GSTOP_ENV_FILE: $GSTOP_ENV_FILE"; exit 1; }
            set -u
        fi
        cd "$GSTOP_WORK_DIR" || exit 1
        exec nohup "$GSTOP_RUN_SCRIPT" -d -l "$LOG_INTERVAL"
    ) >> "$DAEMON_LOG" 2>&1 < /dev/null &
    PID=$!
    local deadline=$((SECONDS + START_TIMEOUT)) recorded=false
    while (( SECONDS < deadline )); do
        if ! process_alive "$PID"; then break; fi
        if ! $recorded && process_identity "$PID"; then
            write_pid || { fail "cannot record daemon identity: $PID_FILE"; return 1; }
            recorded=true
        fi
        if $recorded && managed_alive && fresh_start_log; then
            log "daemon started, PID $PID; data logs: $LOG_DIR"
            return 0
        fi
        sleep 0.1
    done
    log "daemon startup failed or did not write data within ${START_TIMEOUT}s; inspect $DAEMON_LOG and $LOG_DIR"
    if $recorded; then stop_daemon || return 1; fi
    return 1
}

status_daemon() {
    read_pid || { fail "no valid managed daemon PID file: $PID_FILE"; return 1; }
    managed_alive || { fail "managed daemon is not running or its identity changed (PID $PID)"; return 1; }
    log "daemon is running, PID $PID"
}

send_alarm() {
    log "$*"
    [[ -n "$ALARM_FILE" ]] || return 0
    mkdir -p -- "$(dirname "$ALARM_FILE")" && printf '[ALARM][%s][%s]%s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$(hostname)" "$*" >> "$ALARM_FILE" || {
        fail "cannot write alarm file: $ALARM_FILE"; return 1
    }
}

healthy_log() {
    [[ -d "$LOG_DIR" && -r "$LOG_DIR" ]] || return 1
    local file mtime now found=false
    now="$(date +%s)"
    # Only monitoring data counts as health; app/manager/alarm logs cannot mask
    # a failed persistence writer. NUL separation preserves spaces in paths.
    while IFS= read -r -d '' file; do
        mtime="$(stat -c '%Y' "$file" 2>/dev/null)" || mtime="$(stat -f '%m' "$file" 2>/dev/null)" || continue
        [[ "$mtime" =~ ^[0-9]+$ ]] || continue
        if (( now >= mtime && now - mtime <= LOG_STALE_SECONDS )); then found=true; break; fi
    done < <(find "$LOG_DIR" -type f -name 'gstoplog_*.log' -size +0c -print0 2>/dev/null)
    $found
}

check_daemon() {
    read_pid; local result=$?
    if (( result == 1 )); then start_daemon; return $?; fi
    (( result == 0 )) || return "$result"
    if ! managed_alive; then
        if process_alive "$PID"; then fail "PID $PID identity changed; no signal sent"; return 1; fi
        rm -f -- "$PID_FILE"; start_daemon; return $?
    fi
    if ! healthy_log; then
        send_alarm "daemon data log missing, unreadable or stale: $LOG_DIR" || return 1
        stop_daemon && start_daemon; return $?
    fi
    local usage cpu rss
    usage="$(ps -p "$PID" -o %cpu= -o rss= 2>/dev/null)" || { fail "cannot inspect daemon resource use: PID $PID"; return 1; }
    read -r cpu rss <<< "$usage"
    if awk -v cpu="$cpu" -v rss="$rss" 'BEGIN { exit !(cpu+0 > 90 || rss+0 > 1048576) }'; then
        send_alarm "daemon resource limit exceeded: PID $PID CPU ${cpu}% RSS ${rss}KB" || return 1
        stop_daemon && start_daemon; return $?
    fi
}

prune_emergency_logs() {
    local value path
    value="$(config_value emergency emergency_log_base_dir)" || return 1
    [[ -n "$value" ]] || return 0
    path="$(resolve_log_path "$value")"
    [[ -d "$path" ]] || return 0
    # Restrict pruning to gstop's own snapshot naming convention.
    find "$path" -type f -name 'gstop_emergency_*.log*' -mtime +7 -delete
}

cron_entry() {
    # crontab uses /bin/sh; single-quote values rather than bash-only %q output.
    local name value quoted line='*/10 * * * * '
    for name in GSTOP_STATE_DIR GSTOP_RUNTIME_DIR GSTOP_WORK_DIR GSTOP_CONFIG_FILE GSTOP_ENV_FILE; do
        value="${!name:-}"
        [[ "$value" != *$'\n'* && "$value" != *%* ]] || { fail 'cron paths cannot contain newlines or percent signs'; return 1; }
        quoted="${value//\'/\'\\\'\'}"
        line+="$name='$quoted' "
    done
    value="$SCRIPT_DIR/gstop-manage.sh"
    [[ "$value" != *$'\n'* && "$value" != *%* ]] || { fail 'cron script path cannot contain newlines or percent signs'; return 1; }
    quoted="${value//\'/\'\\\'\'}"
    printf "%s'%s' check # gstop-managed:%s\n" "$line" "$quoted" "$GSTOP_RUNTIME_DIR"
}

manage_cron() {
    command -v crontab >/dev/null 2>&1 || { fail 'crontab is unavailable; install cron or schedule the check command yourself'; return 1; }
    local existing filtered entry error line
    if ! existing="$(LC_ALL=C crontab -l 2> "$LOCK_DIR/cron-error")"; then
        error="$(cat "$LOCK_DIR/cron-error")"
        if [[ "$error" != *'no crontab for'* ]]; then
            fail "cannot read current-user crontab: ${error:-crontab -l failed}"; return 1
        fi
        existing=''
    fi
    filtered="$(while IFS= read -r line; do
        [[ "$line" == *" # gstop-managed:$GSTOP_RUNTIME_DIR" ]] || printf '%s\n' "$line"
    done <<< "$existing")"
    if [[ "$ACTION" == register ]]; then
        entry="$(cron_entry)" || return 1
        { [[ -z "$filtered" ]] || printf '%s\n' "$filtered"; printf '%s\n' "$entry"; } | crontab - || { fail 'could not register cron for the current user'; return 1; }
        log "monitor registered for $(id -un)"
    else
        printf '%s\n' "$filtered" | crontab - || { fail 'could not unregister cron for the current user'; return 1; }
        log "monitor unregistered for $(id -un)"
    fi
}

ACTION="${1:-help}"
case "$ACTION" in
    help|-h|--help) usage; exit 0 ;;
    start|stop|restart|status|check|register|unregister) ;;
    *) usage; exit 1 ;;
esac
prepare || exit 1
case "$ACTION" in
    status) status_daemon ;;
    *)
        acquire_lock || exit 1
        case "$ACTION" in
            start) start_daemon ;;
            stop) stop_daemon ;;
            restart) stop_daemon && start_daemon ;;
            check) check_daemon && prune_emergency_logs ;;
            register|unregister) manage_cron ;;
        esac
        ;;
esac
