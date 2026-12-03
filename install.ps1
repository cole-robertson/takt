# Install takt on Windows (amd64 or arm64) where Git isn't installed; with
# Git, curl -fsSL https://takt.now/install | sh in Git Bash does the same.
# It installs into %LOCALAPPDATA%\takt\bin with no administrator and puts
# it on your PATH; then a short wizard joins this machine to a fleet it
# finds on the network (the fleet approves it by a code), or starts one.
# Usage:
#   irm https://takt.now/install.ps1 | iex
#   $env:TAKT_FROM_DIR = "C:\path\to\dist"; .\install.ps1
#   $env:TAKT_DRY_RUN = "1"; irm https://takt.now/install.ps1 | iex   # say what it would set up; change nothing
$ErrorActionPreference = "Stop"
$DryRun = $env:TAKT_DRY_RUN -eq "1"

$Version = if ($env:TAKT_VERSION) { $env:TAKT_VERSION } else { "0.1.0" }
$Arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture) {
  "Arm64" { "arm64" }
  default { "amd64" }
}
$Archive = "takt_${Version}_windows_${Arch}.zip"
$InstallDir = if ($env:TAKT_INSTALL_DIR) { $env:TAKT_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "takt\bin" }
if (-not $DryRun) { New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null }

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("takt-install-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null

try {
  $ZipPath = Join-Path $TmpDir $Archive
  if ($env:TAKT_FROM_DIR) {
    $LocalZip = Join-Path $env:TAKT_FROM_DIR $Archive
    if (-not (Test-Path $LocalZip)) { throw "Missing $LocalZip" }
    Copy-Item $LocalZip $ZipPath
  } else {
    $BaseUrl = if ($env:TAKT_RELEASE_URL) { $env:TAKT_RELEASE_URL } else { "https://github.com/crmne/takt/releases/download/v${Version}" }
    Write-Host "Downloading ${BaseUrl}/${Archive}..."
    Invoke-WebRequest -Uri "${BaseUrl}/${Archive}" -OutFile $ZipPath
  }
  $Unpacked = Join-Path $TmpDir "x"
  Expand-Archive -Path $ZipPath -DestinationPath $Unpacked -Force
  if ($DryRun) {
    # Nothing installed: the wizard, run from the download, says what it
    # would set up.
    Write-Host "Would install takt $Version to $(Join-Path $InstallDir 'takt.exe')"
    if (-not (($env:Path -split ";") -contains $InstallDir)) { Write-Host "Would add $InstallDir to your PATH" }
    Write-Host ""
    & (Join-Path $Unpacked "takt.exe") install-wizard --dry-run
    return
  }
  # takt.exe, and takt-worker.exe, the windowless build Takt's Scheduled
  # Tasks run. Windows won't overwrite a program that runs (an upgrade
  # while the coordinator runs), but lets it be renamed aside first.
  foreach ($name in @("takt.exe", "takt-worker.exe")) {
    $src = Join-Path $Unpacked $name
    if (-not (Test-Path $src)) { continue }
    $dst = Join-Path $InstallDir $name
    Remove-Item "$dst.old" -Force -ErrorAction SilentlyContinue
    try { Copy-Item $src $dst -Force }
    catch {
      Move-Item $dst "$dst.old" -Force
      Copy-Item $src $dst -Force
    }
  }
} finally {
  Remove-Item -Recurse -Force $TmpDir -ErrorAction SilentlyContinue
}

# Read and written as the registry keeps it, so %VARS% in it stay.
$EnvKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey("Environment", $true)
$UserPath = [string]$EnvKey.GetValue("Path", "", "DoNotExpandEnvironmentNames")
if (-not (($UserPath -split ";") -contains $InstallDir)) {
  $EnvKey.SetValue("Path", ((@($InstallDir) + @($UserPath -split ";" | Where-Object { $_ })) -join ";"), "ExpandString")
  # Setting a variable through .NET tells Windows the environment changed.
  [Environment]::SetEnvironmentVariable("TAKT_PATH_CHANGED", $null, "User")
  Write-Host "Added $InstallDir to your PATH: new windows find takt."
}
$EnvKey.Close()
if (-not (($env:Path -split ";") -contains $InstallDir)) { $env:Path = "$InstallDir;$env:Path" }
Write-Host "Installed takt $Version to $(Join-Path $InstallDir 'takt.exe')"

# The wizard: join a fleet found on the network (it approves this machine
# by a code), or start a new fleet here. TAKT_JOIN=<code>, TAKT_COORDINATOR=1,
# TAKT_YES=1 and TAKT_NAME answer it; TAKT_NO_WIZARD=1 skips it. It installs
# Takt for the whole machine (Windows services, one User Account Control
# prompt); TAKT_USER=1 keeps it for you alone, with no administrator.
# takt.exe registers no Scheduled Task itself: it writes the PowerShell that
# does, which runs here, and a new fleet takes a second step once its
# coordinator runs (the wizard exits with 10 for it).
$answered = $env:TAKT_JOIN -or $env:TAKT_FLEET -or $env:TAKT_COORDINATOR -or $env:TAKT_YES
if ($env:TAKT_NO_WIZARD -eq "1" -or (-not $answered -and [Console]::IsInputRedirected)) {
  Write-Host ""
  Write-Host "Next: run takt install-wizard to join a fleet or start one."
  return
}
$Exe = Join-Path $InstallDir "takt.exe"
$Tasks = Join-Path ([System.IO.Path]::GetTempPath()) ("takt-tasks-" + [System.Guid]::NewGuid().ToString("N") + ".ps1")
& $Exe install-wizard --script $Tasks
$rc = $LASTEXITCODE
if (Test-Path $Tasks) { & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $Tasks; Remove-Item $Tasks -Force }
if ($rc -eq 10) {
  & $Exe install-wizard --continue --script $Tasks
  $rc = $LASTEXITCODE
  if (Test-Path $Tasks) { & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $Tasks; Remove-Item $Tasks -Force }
}
if ($rc -ne 0) { Write-Host "takt: the wizard stopped (exit $rc); run takt install-wizard to try again" }
