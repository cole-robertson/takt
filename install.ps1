# Install takt on Windows (amd64 or arm64) where Git isn't installed; with
# Git, curl -fsSL https://takt.now/install | sh in Git Bash does the same.
# It installs into %LOCALAPPDATA%\takt\bin with no administrator and puts
# it on your PATH. Then run takt setup on the machine that will run the
# coordinator; other machines join with the line takt join-command prints.
# Usage:
#   irm https://takt.now/install.ps1 | iex
#   $env:TAKT_FROM_DIR = "C:\path\to\dist"; .\install.ps1
$ErrorActionPreference = "Stop"

$Version = if ($env:TAKT_VERSION) { $env:TAKT_VERSION } else { "0.1.0" }
$Arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture) {
  "Arm64" { "arm64" }
  default { "amd64" }
}
$Archive = "takt_${Version}_windows_${Arch}.zip"
$InstallDir = if ($env:TAKT_INSTALL_DIR) { $env:TAKT_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA "takt\bin" }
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
  $Unpacked = Join-Path $TmpDir "x"
  Expand-Archive -Path $ZipPath -DestinationPath $Unpacked -Force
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

Write-Host ""
Write-Host "Next:"
Write-Host "  On the machine that will run the coordinator: takt setup"
Write-Host "  To join this machine to a coordinator instead: run takt join-command there,"
Write-Host "  then run the PowerShell line it prints here."
