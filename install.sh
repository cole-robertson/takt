#!/usr/bin/env sh
# Install Takt on Linux or macOS.
#
# Usage:
#   curl -fsSL https://takt.now/install | sh
#   TAKT_FROM_DIR=./dist sh install.sh
set -eu

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64) ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) echo "takt install: unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
case "$OS" in
  linux|darwin) ;;
  *) echo "takt install: unsupported OS: $OS (Windows planned later)" >&2; exit 1 ;;
esac

INSTALL_DIR="${TAKT_INSTALL_DIR:-$HOME/.local/bin}"
BIN_NAME="takt-${OS}-${ARCH}"
mkdir -p "$INSTALL_DIR"

if [ -n "${TAKT_FROM_DIR:-}" ]; then
  SRC="${TAKT_FROM_DIR}/${BIN_NAME}"
  [ -f "$SRC" ] || { echo "takt install: missing local binary $SRC" >&2; exit 1; }
  cp "$SRC" "${INSTALL_DIR}/takt.new"
else
  BASE_URL="${TAKT_RELEASE_URL:-https://github.com/crmne/takt/releases/latest/download}"
  URL="${BASE_URL}/${BIN_NAME}"
  echo "Downloading ${URL}..."
  curl -fsSL "$URL" -o "${INSTALL_DIR}/takt.new"
fi

chmod 755 "${INSTALL_DIR}/takt.new"
mv "${INSTALL_DIR}/takt.new" "${INSTALL_DIR}/takt"
echo "Installed takt to ${INSTALL_DIR}/takt"

if [ "${TAKT_SKIP_INIT:-0}" != "1" ]; then
  "${INSTALL_DIR}/takt" init
fi
