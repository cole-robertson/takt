#!/usr/bin/env sh
# Install takt on Linux, macOS or Windows (in Git Bash), amd64 or arm64,
# into your user's directory, with no administrator, and put it on your
# PATH; then a short wizard on the terminal joins this machine to a fleet
# it finds on the network (the fleet approves it by a code), or starts a
# new fleet here. The wizard installs Takt for the whole machine (its
# services start at boot, as an account of their own), asking for an
# administrator once; --user keeps it for you alone, with no administrator.
#
# Usage:
#   curl -fsSL https://takt.now/install | sh
#   curl -fsSL https://takt.now/install | sh -s -- --join <code>      # from takt join-command
#   curl -fsSL https://takt.now/install | sh -s -- --coordinator --yes  # a new fleet, defaults
#   curl -fsSL https://takt.now/install | sh -s -- --fleet <name> --yes # join the fleet found here (approve it there)
#   curl -fsSL https://takt.now/install | sh -s -- --user ...           # for you alone, no administrator
#   curl -fsSL https://takt.now/install | sh -s -- --whole-machine ...  # a Mac for the whole machine (Linux jobs only)
#   curl -fsSL https://takt.now/install | sh -s -- --no-wizard          # just install
#   curl -fsSL https://takt.now/install | sh -s -- --dry-run            # say what it would set up; change nothing
#   --no-agents: don't install Takt's skill and MCP server for this machine's coding agents
#   TAKT_VERSION, TAKT_RELEASE_URL, TAKT_FROM_DIR choose what to install.
#
# Everything runs from main, called on the last line: a download cut short
# defines nothing it runs, and any step that fails stops the installer with
# a non-zero exit.
set -eu

# sq quotes a value for the shell, for the wizard's command line.
sq() { printf "'%s'" "$(printf %s "$1" | sed "s/'/'\\\\''/g")"; }

main() {
WIZARD_ARGS=""
NO_WIZARD=${TAKT_NO_WIZARD:-}
DRY_RUN=""
ANSWERED=""
while [ $# -gt 0 ]; do
  case "$1" in
    --join | --fleet | --name | --jobs | --auto-sleep | --interactive)
      [ $# -ge 2 ] || { echo "takt install: $1 needs a value" >&2; exit 2; }
      WIZARD_ARGS="$WIZARD_ARGS $1 $(sq "$2")"
      case $1 in --join | --fleet) ANSWERED=1 ;; esac
      shift 2 ;;
    --user | --whole-machine)
      WIZARD_ARGS="$WIZARD_ARGS $1"; shift ;;
    --coordinator | --yes | --no-agents)
      WIZARD_ARGS="$WIZARD_ARGS $1"; ANSWERED=1; shift ;;
    --no-wizard) NO_WIZARD=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    coordinator) WIZARD_ARGS="$WIZARD_ARGS --coordinator"; ANSWERED=1; shift ;; # an older spelling
    *) echo "takt install: unknown argument $1 (--join <code>, --coordinator, --yes, --name <name>, --user, --whole-machine, --no-wizard, --dry-run)" >&2; exit 2 ;;
  esac
done
[ -n "${TAKT_JOIN:-}${TAKT_FLEET:-}${TAKT_COORDINATOR:-}${TAKT_YES:-}" ] && ANSWERED=1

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
mkdir -p "$TMPDIR/x"
[ -n "$DRY_RUN" ] || mkdir -p "$INSTALL_DIR"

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

# verify refuses an archive whose SHA-256 isn't the one its checksums
# file names for it.
verify() {
  EXPECTED=$(awk -v f="$ARCHIVE" '$2 == f || $2 == "*" f {print $1; exit}' "$2")
  if [ -z "$EXPECTED" ]; then
    echo "takt install: the release's checksums.txt has no line for ${ARCHIVE}, so it can't be verified; nothing was installed." >&2
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL=$(sha256sum "$1" | awk '{print $1}')
  else
    ACTUAL=$(shasum -a 256 "$1" | awk '{print $1}')
  fi
  if [ "$ACTUAL" != "$EXPECTED" ]; then
    echo "takt install: ${ARCHIVE} doesn't match the release's checksum (expected ${EXPECTED}, got ${ACTUAL}); nothing was installed. Download it again, and report it at https://github.com/crmne/takt/issues if it keeps happening." >&2
    exit 1
  fi
}

if [ -n "${TAKT_FROM_DIR:-}" ]; then
  if [ -f "${TAKT_FROM_DIR}/${ARCHIVE}" ]; then
    # Local files are yours; a checksums.txt beside them is checked too.
    [ -f "${TAKT_FROM_DIR}/checksums.txt" ] && verify "${TAKT_FROM_DIR}/${ARCHIVE}" "${TAKT_FROM_DIR}/checksums.txt"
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
  if ! CODE=$(curl -fsSL -w '%{http_code}' "${BASE_URL}/${ARCHIVE}" -o "${TMPDIR}/${ARCHIVE}"); then
    # A missing release won't appear in a moment: say it isn't published.
    if [ "$CODE" = 404 ] && [ -n "${TAKT_VERSION:-}" ]; then
      echo "takt install: takt ${VERSION} isn't published for ${OS}/${ARCH} (${BASE_URL}/${ARCHIVE} isn't there); nothing was installed. Leave out TAKT_VERSION to install the current version." >&2
    elif [ "$CODE" = 404 ]; then
      echo "takt install: takt ${VERSION} isn't published for ${OS}/${ARCH} (${BASE_URL}/${ARCHIVE} isn't there); nothing was installed. Report it at https://github.com/crmne/takt/issues." >&2
    else
      echo "takt install: couldn't download ${BASE_URL}/${ARCHIVE}; nothing was installed. Try again in a moment." >&2
    fi
    exit 1
  fi
  # The release's checksums.txt vouches for the download: without it, or
  # without a matching line in it, nothing is installed.
  if ! curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMPDIR}/checksums.txt"; then
    echo "takt install: couldn't download ${BASE_URL}/checksums.txt, so ${ARCHIVE} can't be verified; nothing was installed. Try again in a moment." >&2
    exit 1
  fi
  verify "${TMPDIR}/${ARCHIVE}" "${TMPDIR}/checksums.txt"
  unpack "${TMPDIR}/${ARCHIVE}"
fi

# A dry run installs nothing: it says where takt would go, and the wizard,
# run from the download, says what it would set up.
if [ -n "$DRY_RUN" ]; then
  echo "Would install takt ${VERSION} to ${INSTALL_DIR}/${EXE}"
  case ":${PATH}:" in
    *":${INSTALL_DIR}:"*) ;;
    *) echo "Would add ${INSTALL_DIR} to your PATH" ;;
  esac
  if [ -n "$NO_WIZARD" ]; then
    echo "Nothing changed."
    exit 0
  fi
  chmod 755 "$TMPDIR/x/$EXE"
  echo ""
  eval "\"\$TMPDIR/x/\$EXE\" install-wizard --dry-run $WIZARD_ARGS" </dev/null
  exit $?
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
# Run again over an install, the wizard updates it: it says from which
# version.
if [ -x "$INSTALL_DIR/$EXE" ]; then
  FROM=$("$INSTALL_DIR/$EXE" version 2>/dev/null || true)
  [ -n "$FROM" ] && WIZARD_ARGS="$WIZARD_ARGS --from $(sq "$FROM")"
fi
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
    elif [ "$OS" = darwin ] && [ -z "$NO_WIZARD" ]; then
      : # the wizard adds it to your shell's PATH as it ends, and says what to type in this window
    else
      PATH_NOTE=1
    fi
    ;;
esac
# path_note says how to reach takt, once the wizard is done and only when
# no takt is on the PATH: a whole-machine install puts it in
# /usr/local/bin, which is.
path_note() {
  if [ -n "${PATH_NOTE:-}" ] && ! command -v takt >/dev/null 2>&1; then
    echo ""
    echo "Note: ${INSTALL_DIR} is not on your PATH; add it (export PATH=\"${INSTALL_DIR}:\$PATH\"), or run ${INSTALL_DIR}/takt."
  fi
}

# The wizard: join a fleet or start one. It reads the terminal even when
# this script comes through a pipe; with no terminal (an agent, a script)
# it runs only when told what to do (--join, --coordinator, --yes).
BIN="${INSTALL_DIR}/${EXE}"
run_wizard() {
  if [ -n "$ANSWERED" ]; then
    eval "\"\$BIN\" install-wizard $WIZARD_ARGS \"\$@\"" </dev/null
  else
    eval "\"\$BIN\" install-wizard $WIZARD_ARGS \"\$@\"" </dev/tty
  fi
}
if [ -n "$NO_WIZARD" ] || { [ -z "$ANSWERED" ] && ! (: </dev/tty) 2>/dev/null; }; then
  echo ""
  echo "Next: run ${TAKT} install-wizard on a terminal to join a fleet or start one;"
  echo "or, from an agent: curl -fsSL https://takt.now/install | sh -s -- --join <code> (takt join-command prints one)."
  path_note
  exit 0
fi
if [ "$OS" = windows ]; then
  # takt.exe registers no Scheduled Task itself: it writes the PowerShell
  # that does, and a new fleet takes a second step once its coordinator runs.
  SCRIPT="$TMPDIR/tasks.ps1"
  # run_tasks runs what the wizard wrote; when it fails, Takt isn't set
  # up, and the installer says so and stops.
  run_tasks() {
    [ -s "$SCRIPT" ] || return 0
    if ! powershell.exe -NoProfile -ExecutionPolicy Bypass -File "$(cygpath -w "$SCRIPT")"; then
      echo "takt install: setting up Takt's services didn't finish (what went wrong is above); run takt install-wizard to try again" >&2
      exit 1
    fi
  }
  rc=0
  run_wizard --script "$(cygpath -w "$SCRIPT")" || rc=$?
  run_tasks
  if [ "$rc" = 10 ]; then
    rm -f "$SCRIPT"
    run_wizard --continue --script "$(cygpath -w "$SCRIPT")"
    run_tasks
  elif [ "$rc" != 0 ]; then
    exit "$rc"
  fi
  exit 0
fi
rc=0
run_wizard || rc=$?
[ "$rc" != 0 ] || path_note
exit "$rc"
}

main "$@"
