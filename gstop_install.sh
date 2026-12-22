#!/bin/bash

# commands to check
commands=("pidstat" "iostat" "nproc" "uptime" "lsblk")

for cmd in "${commands[@]}"; do
    if ! type "${cmd}" &>/dev/null; then
        echo "Command '${cmd}' not exists"
        exit 1
    fi
done

# install rpm package
LIB_DIR=""
RPM_DIR=""
ARCH=$(uname -m)
if [[ "$ARCH" == "x86_64" ]]; then
    LIB_DIR="./dependencies/x86"
    RPM_DIR="./lib/x86"
elif [[ "$ARCH" == "aarch64" ]] || [[ "$ARCH" == "arm64" ]]; then
    LIB_DIR="./dependencies/arm"
    RPM_DIR="./lib/arm"
else
    echo "Unknown arch: $ARCH"
    exit 1
fi

if [[ ! -d "$RPM_DIR" ]]; then
    echo "$RPM_DIR not exists"
    exit 1
fi

for dir in "$RPM_DIR"/*/; do
    [ -d "$dir" ] || continue
    rpm_name=$(basename "$dir")
    if ! rpm -q "$rpm_name" &>/dev/null; then
        rpm_files=("$dir"/*.rpm)
        rpm -Uvh "${rpm_files[@]}"
        if [[ $? -eq 0 ]]; then
            echo "Install $rpm_name success"
        else
            echo "Install $rpm_name failed"
            exit 1
        fi
    fi
done

REQ_FILE="requirements.txt"

if [[ ! -f "$REQ_FILE" ]]; then
    echo "Can not find $REQ_FILE"
    exit 1
fi

while IFS= read -r package || [[ -n "$package" ]]; do
    [[ -z "$package" || "$package" =~ ^# ]] && continue
    if ! pip3 show "$package" > /dev/null 2>&1; then
        pip3 install "$package" --find-links=$LIB_DIR --no-index
        if [[ $? -ne 0 ]]; then
            echo "Install '$package' failed"
            exit 1
        else
            echo "Install '$package' success"
        fi
    fi
done < "$REQ_FILE"

INSTALL_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
SOURCE_SCRIPT="${INSTALL_DIR}/run_gstop.sh"
GSTOP_MANAGE_SCRIPT="${INSTALL_DIR}/gstop_manage.sh"
INSTALL_DIR="$HOME/.local/bin"
TARGET_LINK="$INSTALL_DIR/gstop"

mkdir -p "$INSTALL_DIR"
ln -sf "$SOURCE_SCRIPT" "$TARGET_LINK"

echo "export PATH=$PATH:$INSTALL_DIR" >> ~/.bashrc
export PATH="$PATH:$INSTALL_DIR"
source ~/.bashrc
chmod +x "${SOURCE_SCRIPT}"
chmod +x "${GSTOP_MANAGE_SCRIPT}"

echo "Install finished"
