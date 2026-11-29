#!/usr/bin/env bash
set -euo pipefail

REPO="pamungkasandono/toaster"
VERSION=""
FORCE_UNIT=0
TMP_DIR=""

usage() {
    cat <<'EOF'
Usage: install.sh [options]

Install or upgrade toaster binary and systemd service on Linux.

Options:
  --repo <owner/repo>   GitHub repository (default: pamungkasandono/toaster)
  --version <vX.Y.Z>    Install a specific release tag (default: latest)
  --force-unit          Overwrite existing /etc/systemd/system/toaster.service (saves .bak)
  -h, --help            Show this help message
EOF
}

cleanup() {
    if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
        rm -rf "$TMP_DIR"
    fi
}
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
    case "$1" in
        --repo)
            REPO="${2:?missing value for --repo}"
            shift 2
            ;;
        --version)
            VERSION="${2:?missing value for --version}"
            shift 2
            ;;
        --force-unit)
            FORCE_UNIT=1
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

case "$(uname -m)" in
    x86_64|amd64)
        ARCH="amd64"
        ;;
    aarch64|arm64)
        ARCH="arm64"
        ;;
    *)
        echo "error: unsupported CPU architecture: $(uname -m)" >&2
        exit 1
        ;;
esac

resolve_latest_tag() {
    local api_url="https://api.github.com/repos/${REPO}/releases/latest"
    local tag=""

    tag="$(curl -fsSL -H 'User-Agent: toaster-installer' "$api_url" 2>/dev/null \
        | sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 || true)"
    if [[ -n "$tag" ]]; then
        echo "$tag"
        return 0
    fi

    local final_url=""
    final_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' -A 'toaster-installer' \
        "https://github.com/${REPO}/releases/latest" || true)"
    if [[ "$final_url" == *"/tag/"* ]]; then
        echo "${final_url##*/tag/}"
        return 0
    fi

    echo "error: could not resolve latest release tag from github.com/${REPO}" >&2
    return 1
}

SCRIPT_DIR=""
if [[ -n "${BASH_SOURCE[0]:-}" && -f "${BASH_SOURCE[0]}" ]]; then
    SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fi

BIN_SRC=""
UNIT_SRC=""

if [[ -f "./toaster" && -f "./deploy/toaster.service" ]]; then
    BIN_SRC="./toaster"
    UNIT_SRC="./deploy/toaster.service"
elif [[ -n "$SCRIPT_DIR" && -f "${SCRIPT_DIR}/../toaster" && -f "${SCRIPT_DIR}/toaster.service" ]]; then
    BIN_SRC="${SCRIPT_DIR}/../toaster"
    UNIT_SRC="${SCRIPT_DIR}/toaster.service"
fi

if [[ -z "$BIN_SRC" ]]; then
    if [[ -z "$VERSION" ]]; then
        VERSION="$(resolve_latest_tag)"
    fi
    if [[ "$VERSION" != v* ]]; then
        VERSION="v${VERSION}"
    fi

    ASSET="toaster-linux-${ARCH}.tar.gz"
    BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
    TMP_DIR="$(mktemp -d)"

    echo "Downloading toaster ${VERSION} (${ARCH}) from ${REPO}..."
    curl -fsSL "${BASE_URL}/${ASSET}" -o "${TMP_DIR}/${ASSET}"
    curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

    echo "Verifying SHA-256 checksum..."
    (
        cd "$TMP_DIR"
        grep -F "  ${ASSET}" checksums.txt | sha256sum -c -
        tar -xzf "${ASSET}"
    )

    BIN_SRC="${TMP_DIR}/toaster"
    UNIT_SRC="${TMP_DIR}/deploy/toaster.service"
fi

if [[ ! -f "$BIN_SRC" || ! -f "$UNIT_SRC" ]]; then
    echo "error: missing binary or unit file after staging" >&2
    exit 1
fi

if ! getent group toaster >/dev/null 2>&1; then
    groupadd --system toaster
    echo "Created system group: toaster"
fi

install -m 0755 "$BIN_SRC" /usr/local/bin/toaster.new
mv -f /usr/local/bin/toaster.new /usr/local/bin/toaster
echo "Installed binary: /usr/local/bin/toaster"

UNIT_DST="/etc/systemd/system/toaster.service"
if [[ ! -f "$UNIT_DST" ]]; then
    install -m 0644 "$UNIT_SRC" "$UNIT_DST"
    echo "Installed systemd unit: ${UNIT_DST}"
elif [[ "$FORCE_UNIT" -eq 1 ]]; then
    cp -a "$UNIT_DST" "${UNIT_DST}.bak"
    install -m 0644 "$UNIT_SRC" "$UNIT_DST"
    echo "Updated systemd unit (backup saved to ${UNIT_DST}.bak)"
else
    echo "Kept existing systemd unit: ${UNIT_DST} (use --force-unit to overwrite)"
fi

systemctl daemon-reload

if systemctl is-active --quiet toaster; then
    systemctl restart toaster
    echo "Restarted toaster.service"
elif [[ -f /etc/ssh-telegram-alert.conf ]]; then
    systemctl enable --now toaster
    echo "Enabled and started toaster.service"
else
    systemctl enable toaster
    echo "Enabled toaster.service (not started: /etc/ssh-telegram-alert.conf is missing)"
    echo "Create /etc/ssh-telegram-alert.conf with BOT_TOKEN and CHAT_ID, then run: systemctl start toaster"
fi

/usr/local/bin/toaster -v
