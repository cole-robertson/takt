#!/usr/bin/env sh
# Install takt on Linux, macOS or Windows (in Git Bash), amd64 or arm64,
# into your user's directory, with no administrator, and put it on your
# PATH. Then run takt setup on the machine that will run the coordinator;
# other machines join with the line takt join-command prints there.
#
# Usage:
#   curl -fsSL https://takt.now/install | sh
#   curl -fsSL https://takt.now/install | TAKT_VERSION=0.1.0 sh
#   curl -fsSL https://takt.now/install | TAKT_RELEASE_URL=http://mirror/takt sh
#   TAKT_FROM_DIR=./dist sh install.sh
set -eu

case "${1:-}" in
  ""|coordinator) ;;
  *) echo "takt install: unknown argument $1 (usage: sh install.sh)" >&2; exit 2 ;;
esac

case "$(uname -s)" in
  Linux) OS=linux ;;
  Darwin) OS=darwin ;;
  MINGW*|MSYS*|CYGWIN*) OS=windows ;;
  *) echo "takt install: Takt runs on Linux, macOS and Windows, not $(uname -s)" >&2; exit 1 ;;
esac
ARCH=$(uname -m)
if [ "$OS" = windows ]; then
  # Git Bash may itself run emulated: ask Windows what the machine is.
  ARCH=${PROCESSOR_ARCHITEW6432:-${PROCESSOR_ARCHITECTURE:-$ARCH}}
fi
case "$ARCH" in
  x86_64|amd64|AMD64) ARCH=amd64 ;;
  arm64|aarch64|ARM64) ARCH=arm64 ;;
  *) echo "takt install: unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

VERSION="${TAKT_VERSION:-0.1.0}"
if [ "$OS" = windows ]; then
  INSTALL_DIR="${TAKT_INSTALL_DIR:-$(cygpath -u "$LOCALAPPDATA")/takt/bin}"
  ARCHIVE="takt_${VERSION}_${OS}_${ARCH}.zip"
  RAW_BIN="takt-${OS}-${ARCH}.exe"
  EXE=takt.exe
else
  INSTALL_DIR="${TAKT_INSTALL_DIR:-$HOME/.local/bin}"
  ARCHIVE="takt_${VERSION}_${OS}_${ARCH}.tar.gz"
  RAW_BIN="takt-${OS}-${ARCH}"
  EXE=takt
fi
TMPDIR=$(mktemp -d)
trap 'rm -rf "$TMPDIR"' EXIT
mkdir -p "$INSTALL_DIR" "$TMPDIR/x"

# winpath is a path as PowerShell reads it in single quotes.
winpath() { cygpath -w "$1" | sed "s/'/''/g"; }

# unpack puts the archive's files in $TMPDIR/x: Git Bash's tar reads no
# zip, so Windows' own PowerShell unpacks it.
unpack() {
  if [ "$OS" = windows ]; then
    powershell.exe -NoProfile -Command "Expand-Archive -LiteralPath '$(winpath "$1")' -DestinationPath '$(winpath "$TMPDIR/x")' -Force"
  else
    tar -xzf "$1" -C "$TMPDIR/x"
  fi
}

if [ -n "${TAKT_FROM_DIR:-}" ]; then
  if [ -f "${TAKT_FROM_DIR}/${ARCHIVE}" ]; then
    unpack "${TAKT_FROM_DIR}/${ARCHIVE}"
  elif [ -f "${TAKT_FROM_DIR}/${RAW_BIN}" ]; then
    cp "${TAKT_FROM_DIR}/${RAW_BIN}" "$TMPDIR/x/$EXE"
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
  unpack "${TMPDIR}/${ARCHIVE}"
fi

# place puts a program in the install dir. Windows won't overwrite one
# that runs (an upgrade while the coordinator runs), but lets it be
# renamed aside first.
place() {
  [ -f "$TMPDIR/x/$1" ] || return 0
  chmod 755 "$TMPDIR/x/$1"
  rm -f "$INSTALL_DIR/$1.old"
  if ! cp "$TMPDIR/x/$1" "$INSTALL_DIR/$1.new" 2>/dev/null || ! mv -f "$INSTALL_DIR/$1.new" "$INSTALL_DIR/$1" 2>/dev/null; then
    mv -f "$INSTALL_DIR/$1" "$INSTALL_DIR/$1.old"
    mv -f "$INSTALL_DIR/$1.new" "$INSTALL_DIR/$1"
  fi
}
place "$EXE"
place takt-worker.exe # Windows: the windowless build Takt's Scheduled Tasks run
echo "Installed takt ${VERSION} to ${INSTALL_DIR}/${EXE}"

# On your PATH: on Windows in your user's PATH (for every new window,
# Git Bash or not), elsewhere a line for your shell to add.
TAKT="${INSTALL_DIR}/${EXE}"
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) TAKT=takt ;;
  *)
    if [ "$OS" = windows ]; then
      WIN_DIR=$(winpath "$INSTALL_DIR")
      # Read and written as the registry keeps it, so %VARS% in it stay.
      powershell.exe -NoProfile -Command "\$k = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', \$true); \$p = [string]\$k.GetValue('Path', '', 'DoNotExpandEnvironmentNames'); if (-not ((\$p -split ';') -contains '$WIN_DIR')) { \$k.SetValue('Path', (@('$WIN_DIR') + @(\$p -split ';' | Where-Object { \$_ })) -join ';', 'ExpandString'); [Environment]::SetEnvironmentVariable('TAKT_PATH_CHANGED', \$null, 'User') }; \$k.Close()"
      echo "Added $(cygpath -w "$INSTALL_DIR") to your PATH: new windows find takt."
    else
      echo "Note: ${INSTALL_DIR} is not on your PATH; add it (export PATH=\"${INSTALL_DIR}:\$PATH\"), or run ${INSTALL_DIR}/takt."
    fi
    ;;
esac

# The installer only installs the program: setting up the coordinator
# (services, slices, skills) is takt setup's job, and you decide which
# machine runs it.
echo ""
echo "Next:"
echo "  On the machine that will run the coordinator: ${TAKT} setup"
echo "  To join this machine to a coordinator instead: run takt join-command there,"
echo "  then run the line it prints here."
