#!/usr/bin/env sh
# Install the takt binary on Linux (amd64, arm64) or macOS (amd64, arm64).
# On the machine that runs the coordinator, follow it with takt setup.
# Other machines join with the line takt join-command prints on the
# coordinator, which serves its own installer; this script is not for them.
#
# Usage:
#   curl -fsSL https://takt.now/install | sh
#   curl -fsSL https://takt.now/install | TAKT_VERSION=0.1.0 sh
#   curl -fsSL https://takt.now/install | TAKT_RELEASE_URL=http://mirror/takt sh
#   TAKT_FROM_DIR=./dist sh install.sh
set -eu

case "${1:-}" in
  ""|coordinator) ;;
  worker)
    # The old worker mode set up SSH for takt add. v2 has no SSH: a
    # machine joins by running the coordinator's own join line.
    echo "takt install: worker mode is gone. On the coordinator, run: takt join-command" >&2
    echo "then run the line it prints on this machine (or: ssh <this-host> '<line>')." >&2
    exit 2
    ;;
  *) echo "takt install: unknown argument $1 (usage: sh install.sh)" >&2; exit 2 ;;
esac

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

# The installer only installs the binary: setting up the coordinator
# (services, slices, skills) is takt setup's job, and the person decides
# which machine runs it.
TAKT="${INSTALL_DIR}/takt"
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) TAKT=takt ;;
  *) echo "Note: ${INSTALL_DIR} is not on your PATH; add it, or run ${INSTALL_DIR}/takt." ;;
esac
echo ""
echo "Next:"
echo "  On the machine that will run the coordinator: ${TAKT} setup"
echo "  To join this machine to a coordinator instead: run takt join-command there,"
echo "  then run the line it prints here."
