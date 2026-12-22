#!/bin/bash
# Launch gstop from a validated single-architecture v1.6.6 package. Resolve
# symlinks first so ~/.local/bin/gstop still finds the package root.
set -euo pipefail

SOURCE="${BASH_SOURCE[0]}"
while [ -L "$SOURCE" ]; do
    DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
    SOURCE="$(readlink "$SOURCE")"
    [[ "$SOURCE" != /* ]] && SOURCE="$DIR/$SOURCE"
done
SCRIPT_DIR="$(cd -P "$(dirname "$SOURCE")" && pwd)"
PACKAGE_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
GSTOP_BIN="$PACKAGE_ROOT/bin/gstop"
GSTOP_CONFIG="${GSTOP_CONFIG_FILE:-${GSTOP_CONFIG:-$PACKAGE_ROOT/configs/gstop.cfg}}"
# Resolve CLI configuration paths before changing to the writable state directory.
# Keep flag order/last-value precedence while forwarding all other arguments.
RUN_ARGS=()
while (( $# > 0 )); do
    case "$1" in
        -c|--c)
            if (( $# < 2 )); then
                echo "missing configuration path after $1" >&2
                exit 1
            fi
            GSTOP_CONFIG="$2"
            shift 2
            ;;
        -c=*|--c=*) GSTOP_CONFIG="${1#*=}"; shift ;;
        --) RUN_ARGS+=("$@"); break ;;
        *) RUN_ARGS+=("$1"); shift ;;
    esac
done
[[ "$GSTOP_CONFIG" = /* ]] || GSTOP_CONFIG="$PWD/$GSTOP_CONFIG"
GSTOP_WORK_DIR="${GSTOP_WORK_DIR:-${GSTOP_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/gstop}}"

if [[ ! -x "$GSTOP_BIN" ]]; then
    echo "安装包版本/目录结构不匹配: 文件不存在或不可执行: $GSTOP_BIN" >&2
    exit 1
fi
if [[ ! -f "$GSTOP_CONFIG" ]]; then
    echo "安装包版本/目录结构不匹配: 缺少配置文件: $GSTOP_CONFIG" >&2
    exit 1
fi

umask 077
mkdir -p -- "$GSTOP_WORK_DIR"
cd "$GSTOP_WORK_DIR"
exec "$GSTOP_BIN" -c "$GSTOP_CONFIG" "${RUN_ARGS[@]}"
