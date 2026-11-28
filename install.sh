#!/usr/bin/env sh
# Install Takt on Linux (amd64, arm64) or macOS (amd64, arm64).
#
# Usage:
#   curl -fsSL https://takt.now/install | sh
#   curl -fsSL https://takt.now/install | sh -s worker
#   TAKT_PUBKEY="ssh-ed25519 ..." curl -fsSL https://takt.now/install | sh -s worker
#   TAKT_VERSION=0.1.0 curl -fsSL https://takt.now/install | sh
#   TAKT_FROM_DIR=./dist sh install.sh [worker]
set -eu

MODE="${1:-coordinator}"
PUBKEY="${TAKT_PUBKEY:-${2:-}}"

OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64) ARCH=amd64 ;;
  arm64|aarch64) ARCH=arm64 ;;
  *) echo "takt install: unsupported architecture: $ARCH" >&2; exit 1 ;;
esac
case "$OS" in
  linux|darwin|freebsd) ;;
  *) echo "takt install: unsupported OS: $OS (use install.ps1 on Windows)" >&2; exit 1 ;;
esac

INSTALL_DIR="${TAKT_INSTALL_DIR:-$HOME/.local/bin}"
VERSION="${TAKT_VERSION:-0.1.0}"
ARCHIVE="takt_${VERSION}_${OS}_${ARCH}.tar.gz"
RAW_BIN="takt-${OS}-${ARCH}"
TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT

mkdir -p "$INSTALL_DIR"

if [ -n "${TAKT_FROM_DIR:-}" ]; then
  if [ -f "${TAKT_FROM_DIR}/${ARCHIVE}" ]; then
    tar -xzf "${TAKT_FROM_DIR}/${ARCHIVE}" -C "$TMPDIR"
    cp "${TMPDIR}/takt" "${INSTALL_DIR}/takt.new"
  elif [ -f "${TAKT_FROM_DIR}/${RAW_BIN}" ]; then
    cp "${TAKT_FROM_DIR}/${RAW_BIN}" "${INSTALL_DIR}/takt.new"
  else
    echo "takt install: neither ${ARCHIVE} nor ${RAW_BIN} found in ${TAKT_FROM_DIR}" >&2
    exit 1
  fi
else
  BASE_URL="${TAKT_RELEASE_URL:-https://github.com/crmne/takt/releases/download/v${VERSION}}"
  echo "Downloading ${BASE_URL}/${ARCHIVE}..."
  curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMPDIR}/${ARCHIVE}"
  if curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMPDIR}/checksums.txt" 2>/dev/null; then
    EXPECTED=$(awk -v f="$ARCHIVE" '$2 == f {print $1}' "${TMPDIR}/checksums.txt")
    if [ -n "$EXPECTED" ]; then
      if command -v sha256sum >/dev/null 2>&1; then
        ACTUAL=$(sha256sum "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
      else
        ACTUAL=$(shasum -a 256 "${TMPDIR}/${ARCHIVE}" | awk '{print $1}')
      fi
      [ "$ACTUAL" = "$EXPECTED" ] || { echo "takt install: checksum mismatch for ${ARCHIVE}" >&2; exit 1; }
    fi
  fi
  tar -xzf "${TMPDIR}/${ARCHIVE}" -C "$TMPDIR"
  cp "${TMPDIR}/takt" "${INSTALL_DIR}/takt.new"
fi

chmod 755 "${INSTALL_DIR}/takt.new"
mv "${INSTALL_DIR}/takt.new" "${INSTALL_DIR}/takt"
echo "Installed takt ${VERSION} to ${INSTALL_DIR}/takt"

if [ "$MODE" = "worker" ]; then
  # Enable SSH server if not already active.
  case "$OS" in
    darwin)
      if ! launchctl list 2>/dev/null | grep -q com.openssh.sshd; then
        sudo -n systemsetup -setremotelogin on 2>/dev/null || echo "Note: enable Remote Login in System Settings -> General -> Sharing -> Remote Login (or run: sudo systemsetup -setremotelogin on)"
      fi
      ;;
    linux)
      if command -v systemctl >/dev/null 2>&1; then
        if ! systemctl is-active --quiet sshd 2>/dev/null && ! systemctl is-active --quiet ssh 2>/dev/null; then
          sudo -n systemctl enable --now sshd 2>/dev/null || sudo -n systemctl enable --now ssh 2>/dev/null || echo "Note: enable SSH server with: sudo systemctl enable --now sshd"
        fi
      fi
      ;;
  esac

  if [ -n "$PUBKEY" ]; then
    mkdir -p "$HOME/.ssh"
    chmod 700 "$HOME/.ssh"
    touch "$HOME/.ssh/authorized_keys"
    chmod 600 "$HOME/.ssh/authorized_keys"
    if ! grep -Fq "$PUBKEY" "$HOME/.ssh/authorized_keys"; then
      printf '%s\n' "$PUBKEY" >> "$HOME/.ssh/authorized_keys"
      echo "Added coordinator public key to $HOME/.ssh/authorized_keys"
    fi
  fi

  # Initialize worker X25519 keypair for sealed Takt secrets.
  "${INSTALL_DIR}/takt" worker probe >/dev/null 2>&1 || true

  HOST_SHORT=$(hostname -s 2>/dev/null || hostname)
  USER_NAME=$(id -un)
  echo ""
  echo "Worker ready. Run this on your coordinator:"
  echo "  takt add --name ${HOST_SHORT} ${USER_NAME}@${HOST_SHORT}.local"
  exit 0
fi

if [ "${TAKT_SKIP_INIT:-0}" != "1" ]; then
  "${INSTALL_DIR}/takt" init
fi
