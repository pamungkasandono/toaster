#!/usr/bin/env bash
set -euo pipefail

PURGE=0

usage() {
    cat <<'EOF'
Usage: uninstall.sh [options]

Stop and remove the toaster systemd service and binary from Linux.
Keeps /etc/ssh-telegram-alert.conf intact.

Options:
  --purge       Also remove the 'toaster' system group
  -h, --help    Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --purge)
            PURGE=1
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "error: unknown option: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
    echo "error: please run as root (e.g. sudo $0)" >&2
    exit 1
fi

if systemctl is-active --quiet toaster 2>/dev/null; then
    systemctl stop toaster
    echo "Stopped toaster.service"
fi

if systemctl is-enabled --quiet toaster 2>/dev/null; then
    systemctl disable toaster
    echo "Disabled toaster.service"
fi

UNIT_DST="/etc/systemd/system/toaster.service"
if [[ -f "$UNIT_DST" || -L "$UNIT_DST" ]]; then
    rm -f "$UNIT_DST"
    systemctl daemon-reload
    echo "Removed ${UNIT_DST}"
fi

if [[ -f /usr/local/bin/toaster ]]; then
    rm -f /usr/local/bin/toaster
    echo "Removed /usr/local/bin/toaster"
fi

if [[ -d /run/toaster ]]; then
    rm -rf /run/toaster
    echo "Removed /run/toaster"
fi

if [[ "$PURGE" -eq 1 ]] && getent group toaster >/dev/null 2>&1; then
    groupdel toaster
    echo "Removed system group: toaster"
fi

echo "Done. Kept /etc/ssh-telegram-alert.conf intact."
