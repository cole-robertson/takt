# Install the takt binary on Windows (amd64 or arm64).
# The coordinator runs on Linux or macOS. This installs the binary only: a
# Windows machine joins as a worker with the PowerShell line takt
# join-command prints on the coordinator.
# Usage:
#   irm https://takt.now/install.ps1 | iex
#   $env:TAKT_FROM_DIR = "C:\path\to\dist"; .\install.ps1
$ErrorActionPreference = "Stop"

if ($env:TAKT_WORKER -eq "1") {
  # The old worker mode set up OpenSSH for takt add; v2 has no SSH.
  # return, not exit: under irm | iex, exit would close the person's shell.
  Write-Warning "takt install: worker mode is gone. Machines join with the line takt join-command prints on the coordinator (the PowerShell one on Windows)."
  return
}

$Version = if ($env:TAKT_VERSION) { $env:TAKT_VERSION } else { "0.1.0" }
$Arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture) {
  "Arm64" { "arm64" }
  default { "amd64" }
}
$Archive = "takt_${Version}_windows_${Arch}.zip"
$InstallDir = if ($env:TAKT_INSTALL_DIR) { $env:TAKT_INSTALL_DIR } else { Join-Path $env:USERPROFILE ".local\bin" }
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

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
  Expand-Archive -Path $ZipPath -DestinationPath $TmpDir -Force
  Copy-Item (Join-Path $TmpDir "takt.exe") (Join-Path $InstallDir "takt.exe") -Force
} finally {
  Remove-Item -Recurse -Force $TmpDir -ErrorAction SilentlyContinue
}

$UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not ($UserPath -split ";" | Where-Object { $_ -eq $InstallDir })) {
  [Environment]::SetEnvironmentVariable("Path", "$InstallDir;$UserPath", "User")
  Write-Host "Added $InstallDir to user PATH."
}
Write-Host "Installed takt $Version to $(Join-Path $InstallDir 'takt.exe')"

Write-Host ""
Write-Host "Takt's coordinator runs on Linux or macOS. To make this machine a worker, run the"
Write-Host "PowerShell line takt join-command prints on the coordinator instead."
